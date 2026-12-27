// File remove.go implements library skill removal with reference guards,
// automatic undo backups (including edited git skills), linked-skill symlink
// safety, and partial-failure reporting.

package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

const (
	actionKindRemove = "remove"
	actionKindUnlink = "unlink"
)

// RemoveOptions configures removing one or more skills from the library store.
type RemoveOptions struct {
	HomeDir        string
	Skills         []string
	Force          bool
	NoBackup       bool
	DryRun         bool
	Now            func() time.Time
	BeforeLockHook func() error
}

// UnknownRemoveItem reports a requested skill that does not exist in the store.
type UnknownRemoveItem struct {
	Name        string
	Suggestions []string
}

// BlockedRemoveItem reports a skill whose removal was refused because active
// registered projects or profiles still reference it.
type BlockedRemoveItem struct {
	Skill    string
	Projects []string
	Profiles []string
	Hints    []string
}

// RemovedSkillItem reports one removed (or dry-run removable) skill.
type RemovedSkillItem struct {
	Skill            string
	Kind             schema.SkillKind
	StorePath        string
	BackupDir        string
	BackupTimestamp  string
	BackupReason     schema.BackupReason
	AffectedProjects []string
	AffectedProfiles []string
}

// RemoveResult summarizes a completed or dry-run Remove operation.
type RemoveResult struct {
	DryRun        bool
	Removed       []RemovedSkillItem
	Blocked       []BlockedRemoveItem
	Unknown       []UnknownRemoveItem
	StaleProjects []string
	Actions       []Action
	Warnings      []string
	Errors        []string
}

// HasFindings reports whether any requested skills were blocked, unknown, or
// failed during removal.
func (r RemoveResult) HasFindings() bool {
	return len(r.Blocked) > 0 || len(r.Unknown) > 0 || len(r.Errors) > 0
}

// PlannedRemoveItem holds pre-lock state and backup plan for one skill.
type PlannedRemoveItem struct {
	Skill            string
	Kind             schema.SkillKind
	PreSnap          StoreSnapshot
	BackupReason     schema.BackupReason
	AffectedProjects []string
	AffectedProfiles []string
}

// PreparedRemove holds validated pre-lock removal inputs for cross-domain
// coordinators.
type PreparedRemove struct {
	Config  *schema.Config
	Items   []PlannedRemoveItem
	Unknown []UnknownRemoveItem
}

// Remove deletes one or more skills from <homeDir>/store and lock.json.
// Active project and profile references block removal unless Force is true.
// Authored, local, and locally edited git skills are automatically backed up
// before deletion unless NoBackup is true. Linked skills unlink only the store
// symlink and never modify the external target directory.
func Remove(ctx context.Context, opts RemoveOptions) (RemoveResult, error) {
	prep, err := PrepareRemove(ctx, opts)
	if err != nil {
		return RemoveResult{}, err
	}

	res := RemoveResult{
		DryRun:        opts.DryRun,
		Removed:       []RemovedSkillItem{},
		Blocked:       []BlockedRemoveItem{},
		Unknown:       prep.Unknown,
		StaleProjects: []string{},
		Actions:       []Action{},
		Warnings:      []string{},
		Errors:        []string{},
	}

	toRemove := make([]PlannedRemoveItem, 0, len(prep.Items))
	for _, item := range prep.Items {
		refProfiles := ProfilesContainingSkill(prep.Config, item.Skill)
		if len(refProfiles) > 0 && !opts.Force {
			res.Blocked = append(res.Blocked, BlockedRemoveItem{
				Skill:    item.Skill,
				Projects: []string{},
				Profiles: refProfiles,
				Hints:    BuildDetachHints(item.Skill, nil, refProfiles),
			})

			continue
		}

		item.AffectedProjects = []string{}
		item.AffectedProfiles = refProfiles
		toRemove = append(toRemove, item)
	}

	if len(toRemove) == 0 && len(res.Blocked) == 0 && len(res.Unknown) > 0 {
		return RemoveResult{}, &AllUnknownRemoveError{Unknown: res.Unknown}
	}

	if opts.DryRun || len(toRemove) == 0 {
		PopulateDryRunRemovals(opts.HomeDir, toRemove, &res)

		return res, nil
	}

	if opts.BeforeLockHook != nil {
		if err := opts.BeforeLockHook(); err != nil {
			return RemoveResult{}, err
		}
	}

	if err := executeRemovals(ctx, opts, toRemove, &res); err != nil {
		return RemoveResult{}, err
	}

	return res, nil
}

// PrepareRemove validates remove options, loads config.json and lock.json,
// captures pre-lock store snapshots, and separates unknown skills from
// removable candidates with their computed backup reasons.
func PrepareRemove(ctx context.Context, opts RemoveOptions) (PreparedRemove, error) {
	skills, cfg, lf, knownNames, err := preflightRemove(ctx, opts)
	if err != nil {
		return PreparedRemove{}, err
	}

	unknown := []UnknownRemoveItem{}
	items := make([]PlannedRemoveItem, 0, len(skills))

	for _, name := range skills {
		snap, snapErr := CaptureStoreSnapshot(opts.HomeDir, name, lf, false)
		if snapErr != nil {
			return PreparedRemove{}, snapErr
		}

		if !snap.OnDisk && !snap.InLock {
			unknown = append(unknown, UnknownRemoveItem{
				Name:        name,
				Suggestions: suggestOtherSkills(name, knownNames),
			})

			continue
		}

		reason, liveHash, reasonErr := resolveRemoveBackupReason(opts.HomeDir, opts.NoBackup, snap)
		if reasonErr != nil {
			return PreparedRemove{}, reasonErr
		}

		if liveHash != "" {
			snap.CheckDiskHash = true
			snap.DiskHash = liveHash
		}

		items = append(items, PlannedRemoveItem{
			Skill:            name,
			Kind:             effectiveRemoveKind(snap),
			PreSnap:          snap,
			BackupReason:     reason,
			AffectedProjects: []string{},
			AffectedProfiles: []string{},
		})
	}

	return PreparedRemove{
		Config:  cfg,
		Items:   items,
		Unknown: unknown,
	}, nil
}

// preflightRemove validates remove options and loads config, lockfile, and
// known store skill names before inspecting references.
func preflightRemove(
	ctx context.Context,
	opts RemoveOptions,
) ([]string, *schema.Config, *schema.LockFile, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, nil, err
	}

	if opts.HomeDir == "" {
		return nil, nil, nil, nil, errors.New("library home directory must not be empty")
	}

	skills, err := validateAndDedupeSkillNames(opts.Skills)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	cfg, err := preflightLibraryConfig(opts.HomeDir)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("load lock.json: %w", err)
	}

	knownNames, err := StoreSkillNames(opts.HomeDir)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	return skills, cfg, lf, knownNames, nil
}

// validateAndDedupeSkillNames validates all requested skill names and removes
// duplicates while preserving first-seen order.
func validateAndDedupeSkillNames(raw []string) ([]string, error) {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))

	for _, name := range raw {
		if err := naming.ValidateSkillName(name); err != nil {
			return nil, &InvalidSkillNameError{Name: name, Err: err}
		}

		if _, dup := seen[name]; dup {
			continue
		}

		seen[name] = struct{}{}
		out = append(out, name)
	}

	return out, nil
}

// ProfilesContainingSkill returns the sorted names of profiles in cfg that
// contain skill.
func ProfilesContainingSkill(cfg *schema.Config, skill string) []string {
	if cfg == nil || len(cfg.Profiles) == 0 {
		return []string{}
	}

	out := make([]string, 0)

	for _, prof := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		if slices.Contains(cfg.Profiles[prof], skill) {
			out = append(out, prof)
		}
	}

	return out
}

// BuildDetachHints builds concrete detach commands for each referencing
// project and profile.
func BuildDetachHints(skill string, projects, profiles []string) []string {
	hints := make([]string, 0, len(projects)+len(profiles))
	for _, p := range projects {
		hints = append(hints, fmt.Sprintf("ars -C %s disable %s", ShellQuoteArg(p), skill))
	}

	for _, prof := range profiles {
		hints = append(hints, fmt.Sprintf("ars profile rm %s %s", prof, skill))
	}

	return hints
}

// resolveRemoveBackupReason determines whether removing snap requires an
// automatic undo backup (authored/local -> "remove", edited git ->
// "remove-edited", linked -> none).
func resolveRemoveBackupReason(homeDir string, noBackup bool, snap StoreSnapshot) (schema.BackupReason, string, error) {
	if noBackup || !snap.OnDisk || snap.IsSymlink {
		return "", "", nil
	}

	if !snap.InLock {
		return schema.ReasonRemove, "", nil
	}

	switch snap.LockEntry.Kind {
	case schema.KindAuthored, schema.KindLocal:
		return schema.ReasonRemove, "", nil
	case schema.KindGit:
		if !snap.IsDir {
			return "", "", nil
		}

		liveHash, err := fsx.HashSkillDir(SkillStorePath(homeDir, snap.Skill))
		if err != nil {
			return "", "", fmt.Errorf("hash store dir for %q: %w", snap.Skill, err)
		}

		if liveHash != snap.LockEntry.ContentHash {
			return schema.ReasonRemoveEdited, liveHash, nil
		}

		return "", liveHash, nil
	case schema.KindLinked:
		return "", "", nil
	default:
		return schema.ReasonRemove, "", nil
	}
}

// effectiveRemoveKind resolves the display SkillKind for a planned removal.
func effectiveRemoveKind(snap StoreSnapshot) schema.SkillKind {
	if snap.IsSymlink {
		return schema.KindLinked
	}

	if snap.InLock && snap.LockEntry.Kind != "" {
		return snap.LockEntry.Kind
	}

	return schema.KindLocal
}

// PopulateDryRunRemovals fills Removed and Actions for dry-run previews.
func PopulateDryRunRemovals(homeDir string, toRemove []PlannedRemoveItem, res *RemoveResult) {
	for _, p := range toRemove {
		storePath := SkillStorePath(homeDir, p.Skill)
		res.Removed = append(res.Removed, RemovedSkillItem{
			Skill:            p.Skill,
			Kind:             p.Kind,
			StorePath:        storePath,
			BackupReason:     p.BackupReason,
			AffectedProjects: slices.Clone(p.AffectedProjects),
			AffectedProfiles: slices.Clone(p.AffectedProfiles),
		})
		res.Actions = append(res.Actions, buildRemoveItemActions(homeDir, p, "", true)...)
	}
}

// executeRemovals acquires the library lock, verifies pre-lock snapshots, and
// removes each planned skill without rolling back earlier succeeded removals
// if a later skill fails.
func executeRemovals(
	ctx context.Context,
	opts RemoveOptions,
	toRemove []PlannedRemoveItem,
	res *RemoveResult,
) error {
	lock, err := storelock.Acquire(ctx, opts.HomeDir, "remove")
	if err != nil {
		return err
	}

	unlocked := false

	defer func() {
		if !unlocked {
			_ = lock.Unlock()
		}
	}()

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return fmt.Errorf("reload lock.json: %w", err)
	}

	if err := recheckRemoveProfilesLocked(opts.HomeDir, opts.Force, toRemove); err != nil {
		return err
	}

	deferred, err := CommitRemoveLocked(opts.HomeDir, lf, toRemove, opts.Now, res)
	unlockErr := lock.Unlock()
	unlocked = true

	res.Warnings = append(res.Warnings, CleanupDeferred(deferred)...)

	if err != nil {
		return errors.Join(err, unlockErr)
	}

	if unlockErr != nil {
		return fmt.Errorf("unlock library: %w", unlockErr)
	}

	return nil
}

// CommitRemoveLocked verifies every planned snapshot under the caller-held
// library lock and removes each skill without rolling back earlier succeeded
// removals if a later skill fails. Callers must run CleanupDeferred on the
// returned slice after releasing ~/.ars/.lock.
func CommitRemoveLocked(
	homeDir string,
	lf *schema.LockFile,
	toRemove []PlannedRemoveItem,
	nowFn func() time.Time,
	res *RemoveResult,
) ([]DeferredCleanup, error) {
	for _, p := range toRemove {
		if err := VerifyStoreSnapshot(homeDir, lf, p.PreSnap); err != nil {
			return nil, err
		}
	}

	now := resolveNow(nowFn)
	deferred := make([]DeferredCleanup, 0, len(toRemove))

	for _, p := range toRemove {
		item, actions, warnings, dc, rmErr := removeOneLocked(homeDir, p, now, lf)
		if rmErr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", p.Skill, rmErr))

			continue
		}

		deferred = append(deferred, dc)
		res.Removed = append(res.Removed, item)
		res.Actions = append(res.Actions, actions...)
		res.Warnings = append(res.Warnings, warnings...)
	}

	return deferred, nil
}

// removeOneLocked removes a single skill from store and lock.json while
// holding the library advisory lock, rolling back the store vacate if
// lock.json commit fails.
func removeOneLocked(
	homeDir string,
	p PlannedRemoveItem,
	now time.Time,
	lf *schema.LockFile,
) (RemovedSkillItem, []Action, []string, DeferredCleanup, error) {
	storePath := SkillStorePath(homeDir, p.Skill)

	req := SwapRequest{
		HomeDir:      homeDir,
		Skill:        p.Skill,
		BackupReason: p.BackupReason,
		Now:          now,
	}
	if p.PreSnap.InLock {
		existing := p.PreSnap.LockEntry
		req.ExistingEntry = &existing
	}

	vacated, err := vacateExistingStore(req, storePath, now)
	if err != nil {
		return RemovedSkillItem{}, nil, nil, DeferredCleanup{}, err
	}

	prevEntry, hadPrev := lf.Skills[p.Skill]
	if hadPrev {
		delete(lf.Skills, p.Skill)

		if saveErr := schema.SaveLockFile(LockFilePath(homeDir), lf); saveErr != nil {
			lf.Skills[p.Skill] = prevEntry
			rbErr := rollbackVacated(storePath, vacated)

			return RemovedSkillItem{}, nil, nil, DeferredCleanup{}, errors.Join(fmt.Errorf("commit lock.json: %w", saveErr), rbErr)
		}
	}

	var (
		deferred DeferredCleanup
		warnings []string
	)

	if vacated.tempAside && vacated.movedTo != "" {
		deferred.tempAsidePath = vacated.movedTo
	}

	if vacated.backupDir != "" {
		victims, pruneErr := planSkillBackupPrune(homeDir, p.Skill, DefaultBackupRetention, vacated.backupDir)
		if pruneErr != nil {
			warnings = append(warnings, fmt.Sprintf("auto-prune backups for %q failed: %v", p.Skill, pruneErr))
		} else if len(victims) > 0 {
			deferred.pruneSkill = p.Skill
			deferred.prunePaths = make([]string, 0, len(victims))

			for _, v := range victims {
				deferred.prunePaths = append(deferred.prunePaths, v.DirPath)
			}
		}
	}

	item := RemovedSkillItem{
		Skill:            p.Skill,
		Kind:             p.Kind,
		StorePath:        storePath,
		BackupDir:        vacated.backupDir,
		BackupTimestamp:  vacated.backupTS,
		BackupReason:     p.BackupReason,
		AffectedProjects: slices.Clone(p.AffectedProjects),
		AffectedProfiles: slices.Clone(p.AffectedProfiles),
	}

	return item, buildRemoveItemActions(homeDir, p, vacated.backupTS, false), warnings, deferred, nil
}

// buildRemoveItemActions builds planned or applied Action entries for one
// removed skill.
func buildRemoveItemActions(homeDir string, p PlannedRemoveItem, backupTS string, dryRun bool) []Action {
	storePath := SkillStorePath(homeDir, p.Skill)
	actions := make([]Action, 0, 3)

	if dryRun && p.BackupReason != "" {
		actions = append(actions, Action{
			Kind:   actionKindBackup,
			Target: p.Skill,
			Detail: fmt.Sprintf("back up %q (reason: %s)", p.Skill, p.BackupReason),
		})
	} else if backupTS != "" {
		actions = append(actions, Action{
			Kind:   actionKindBackup,
			Target: p.Skill,
			Detail: fmt.Sprintf("saved %s backup %s", p.BackupReason, backupTS),
		})
	}

	removeKind := actionKindRemove
	verb := "removed"

	if p.PreSnap.IsSymlink {
		removeKind = actionKindUnlink
		verb = "unlinked"
	}

	if dryRun {
		if p.PreSnap.IsSymlink {
			verb = "unlink"
		} else {
			verb = "remove"
		}
	}

	if p.PreSnap.OnDisk {
		actions = append(actions, Action{
			Kind:   removeKind,
			Target: storePath,
			Detail: fmt.Sprintf("%s %q from store", verb, p.Skill),
		})
	}

	if p.PreSnap.InLock {
		lockVerb := "removed"
		if dryRun {
			lockVerb = "remove"
		}

		actions = append(actions, Action{
			Kind:   actionKindUpdate,
			Target: LockFilePath(homeDir),
			Detail: fmt.Sprintf("%s %q from lock.json", lockVerb, p.Skill),
		})
	}

	return actions
}

// BackupDisplayPath returns a readable path for a backup directory (or
// <homeDir>/backups/skills/<skill>-<ts> if BackupDir is empty).
func BackupDisplayPath(homeDir, skill, backupDir, backupTS string) string {
	if backupDir != "" {
		return backupDir
	}

	if backupTS != "" {
		return filepath.Join(SkillBackupsDir(homeDir), cmp.Or(skill, "skill")+"-"+backupTS)
	}

	return SkillBackupsDir(homeDir)
}

// recheckRemoveProfilesLocked reloads config.json under the held library lock
// and re-verifies profile references to close the TOCTOU gap.
func recheckRemoveProfilesLocked(
	homeDir string,
	force bool,
	toRemove []PlannedRemoveItem,
) error {
	cfg, err := schema.LoadConfig(ConfigFilePath(homeDir))
	if err != nil {
		return fmt.Errorf("reload config.json: %w", err)
	}

	for i := range toRemove {
		refProfiles := ProfilesContainingSkill(cfg, toRemove[i].Skill)
		if !force && len(refProfiles) > 0 {
			return &LockDriftError{
				Skill:  toRemove[i].Skill,
				Detail: fmt.Sprintf("skill is now referenced by %d profile(s)", len(refProfiles)),
			}
		}

		toRemove[i].AffectedProfiles = refProfiles
	}

	return nil
}
