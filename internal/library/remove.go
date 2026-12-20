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
	"os"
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
	ProjectRefs    ProjectRefs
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

// plannedRemoveItem holds pre-lock state and backup plan for one skill.
type plannedRemoveItem struct {
	skill            string
	kind             schema.SkillKind
	preSnap          StoreSnapshot
	backupReason     schema.BackupReason
	affectedProjects []string
	affectedProfiles []string
}

// Remove deletes one or more skills from <homeDir>/store and lock.json.
// Active project and profile references block removal unless Force is true.
// Authored, local, and locally edited git skills are automatically backed up
// before deletion unless NoBackup is true. Linked skills unlink only the store
// symlink and never modify the external target directory.
func Remove(ctx context.Context, opts RemoveOptions) (RemoveResult, error) {
	skills, cfg, lf, knownNames, err := preflightRemove(ctx, opts)
	if err != nil {
		return RemoveResult{}, err
	}

	res := RemoveResult{
		DryRun:        opts.DryRun,
		Removed:       []RemovedSkillItem{},
		Blocked:       []BlockedRemoveItem{},
		Unknown:       []UnknownRemoveItem{},
		StaleProjects: []string{},
		Actions:       []Action{},
		Warnings:      []string{},
		Errors:        []string{},
	}

	toRemove, staleSet, err := planRemovals(opts, skills, knownNames, cfg, lf, &res)
	if err != nil {
		return RemoveResult{}, err
	}

	res.StaleProjects = slices.Sorted(maps.Keys(staleSet))

	if len(toRemove) == 0 && len(res.Blocked) == 0 && len(res.Unknown) > 0 {
		return RemoveResult{}, &AllUnknownRemoveError{Unknown: res.Unknown}
	}

	if opts.DryRun || len(toRemove) == 0 {
		populateDryRunRemovals(opts.HomeDir, toRemove, &res)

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

	cfg, err := preflightWithRegistry(opts.HomeDir, opts.ProjectRefs)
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

// planRemovals inspects each requested skill, classifying it as unknown,
// blocked by references, or ready for removal with an optional backup reason.
func planRemovals(
	opts RemoveOptions,
	skills, knownNames []string,
	cfg *schema.Config,
	lf *schema.LockFile,
	res *RemoveResult,
) ([]plannedRemoveItem, map[string]struct{}, error) {
	staleSet := make(map[string]struct{})
	toRemove := make([]plannedRemoveItem, 0, len(skills))

	for _, name := range skills {
		snap, err := CaptureStoreSnapshot(opts.HomeDir, name, lf, false)
		if err != nil {
			return nil, nil, err
		}

		if !snap.OnDisk && !snap.InLock {
			res.Unknown = append(res.Unknown, UnknownRemoveItem{
				Name:        name,
				Suggestions: suggestOtherSkills(name, knownNames),
			})

			continue
		}

		refProjects, stale, err := opts.ProjectRefs.referencingWithStale(opts.HomeDir, name, cfg)
		if err != nil {
			return nil, nil, err
		}

		for _, s := range stale {
			staleSet[s] = struct{}{}
		}

		refProfiles := profilesContainingSkill(cfg, name)
		if (len(refProjects) > 0 || len(refProfiles) > 0) && !opts.Force {
			res.Blocked = append(res.Blocked, BlockedRemoveItem{
				Skill:    name,
				Projects: refProjects,
				Profiles: refProfiles,
				Hints:    buildDetachHints(name, refProjects, refProfiles),
			})

			continue
		}

		reason, liveHash, err := resolveRemoveBackupReason(opts.HomeDir, opts.NoBackup, snap)
		if err != nil {
			return nil, nil, err
		}

		if liveHash != "" {
			snap.CheckDiskHash = true
			snap.DiskHash = liveHash
		}

		toRemove = append(toRemove, plannedRemoveItem{
			skill:            name,
			kind:             effectiveRemoveKind(snap),
			preSnap:          snap,
			backupReason:     reason,
			affectedProjects: refProjects,
			affectedProfiles: refProfiles,
		})
	}

	return toRemove, staleSet, nil
}

// profilesContainingSkill returns the sorted names of profiles in cfg that
// contain skill.
func profilesContainingSkill(cfg *schema.Config, skill string) []string {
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

// buildDetachHints builds concrete detach commands for each referencing
// project and profile.
func buildDetachHints(skill string, projects, profiles []string) []string {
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

// populateDryRunRemovals fills Removed and Actions for dry-run previews.
func populateDryRunRemovals(homeDir string, toRemove []plannedRemoveItem, res *RemoveResult) {
	for _, p := range toRemove {
		storePath := SkillStorePath(homeDir, p.skill)
		res.Removed = append(res.Removed, RemovedSkillItem{
			Skill:            p.skill,
			Kind:             p.kind,
			StorePath:        storePath,
			BackupReason:     p.backupReason,
			AffectedProjects: slices.Clone(p.affectedProjects),
			AffectedProfiles: slices.Clone(p.affectedProfiles),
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
	toRemove []plannedRemoveItem,
	res *RemoveResult,
) error {
	lock, err := storelock.Acquire(ctx, opts.HomeDir, "remove")
	if err != nil {
		return err
	}

	defer func() {
		_ = lock.Unlock()
	}()

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return fmt.Errorf("reload lock.json: %w", err)
	}

	for _, p := range toRemove {
		if err := VerifyStoreSnapshot(opts.HomeDir, lf, p.preSnap); err != nil {
			return err
		}
	}

	if err := recheckRemoveReferencesLocked(opts.HomeDir, opts.Force, toRemove, res, opts.ProjectRefs); err != nil {
		return err
	}

	now := resolveNow(opts.Now)
	for _, p := range toRemove {
		item, actions, warnings, rmErr := removeOneLocked(opts.HomeDir, p, now, lf)
		if rmErr != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", p.skill, rmErr))

			continue
		}

		res.Removed = append(res.Removed, item)
		res.Actions = append(res.Actions, actions...)
		res.Warnings = append(res.Warnings, warnings...)
	}

	return nil
}

// removeOneLocked removes a single skill from store and lock.json while
// holding the library advisory lock, rolling back the store vacate if
// lock.json commit fails.
func removeOneLocked(
	homeDir string,
	p plannedRemoveItem,
	now time.Time,
	lf *schema.LockFile,
) (RemovedSkillItem, []Action, []string, error) {
	storePath := SkillStorePath(homeDir, p.skill)

	req := SwapRequest{
		HomeDir:      homeDir,
		Skill:        p.skill,
		BackupReason: p.backupReason,
		Now:          now,
	}
	if p.preSnap.InLock {
		existing := p.preSnap.LockEntry
		req.ExistingEntry = &existing
	}

	vacated, err := vacateExistingStore(req, storePath, now)
	if err != nil {
		return RemovedSkillItem{}, nil, nil, err
	}

	prevEntry, hadPrev := lf.Skills[p.skill]
	if hadPrev {
		delete(lf.Skills, p.skill)

		if saveErr := schema.SaveLockFile(LockFilePath(homeDir), lf); saveErr != nil {
			lf.Skills[p.skill] = prevEntry
			rbErr := rollbackVacated(storePath, vacated)

			return RemovedSkillItem{}, nil, nil, errors.Join(fmt.Errorf("commit lock.json: %w", saveErr), rbErr)
		}
	}

	if vacated.tempAside && vacated.movedTo != "" {
		_ = os.RemoveAll(vacated.movedTo)
	}

	var warnings []string

	if vacated.backupDir != "" {
		if _, _, pruneErr := pruneSkillBackupsLocked(homeDir, p.skill, DefaultBackupRetention, vacated.backupDir); pruneErr != nil {
			warnings = append(warnings, fmt.Sprintf("auto-prune backups for %q failed: %v", p.skill, pruneErr))
		}
	}

	item := RemovedSkillItem{
		Skill:            p.skill,
		Kind:             p.kind,
		StorePath:        storePath,
		BackupDir:        vacated.backupDir,
		BackupTimestamp:  vacated.backupTS,
		BackupReason:     p.backupReason,
		AffectedProjects: slices.Clone(p.affectedProjects),
		AffectedProfiles: slices.Clone(p.affectedProfiles),
	}

	return item, buildRemoveItemActions(homeDir, p, vacated.backupTS, false), warnings, nil
}

// buildRemoveItemActions builds planned or applied Action entries for one
// removed skill.
func buildRemoveItemActions(homeDir string, p plannedRemoveItem, backupTS string, dryRun bool) []Action {
	storePath := SkillStorePath(homeDir, p.skill)
	actions := make([]Action, 0, 3)

	if dryRun && p.backupReason != "" {
		actions = append(actions, Action{
			Kind:   actionKindBackup,
			Target: p.skill,
			Detail: fmt.Sprintf("back up %q (reason: %s)", p.skill, p.backupReason),
		})
	} else if backupTS != "" {
		actions = append(actions, Action{
			Kind:   actionKindBackup,
			Target: p.skill,
			Detail: fmt.Sprintf("saved %s backup %s", p.backupReason, backupTS),
		})
	}

	removeKind := actionKindRemove
	verb := "removed"

	if p.preSnap.IsSymlink {
		removeKind = actionKindUnlink
		verb = "unlinked"
	}

	if dryRun {
		if p.preSnap.IsSymlink {
			verb = "unlink"
		} else {
			verb = "remove"
		}
	}

	if p.preSnap.OnDisk {
		actions = append(actions, Action{
			Kind:   removeKind,
			Target: storePath,
			Detail: fmt.Sprintf("%s %q from store", verb, p.skill),
		})
	}

	if p.preSnap.InLock {
		lockVerb := "removed"
		if dryRun {
			lockVerb = "remove"
		}

		actions = append(actions, Action{
			Kind:   actionKindUpdate,
			Target: LockFilePath(homeDir),
			Detail: fmt.Sprintf("%s %q from lock.json", lockVerb, p.skill),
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

// recheckRemoveReferencesLocked reloads config.json under the held library
// lock and re-verifies referencing projects and profiles to close the TOCTOU
// gap between pre-lock planning and deletion.
func recheckRemoveReferencesLocked(
	homeDir string,
	force bool,
	toRemove []plannedRemoveItem,
	res *RemoveResult,
	refs ProjectRefs,
) error {
	cfg, err := schema.LoadConfig(ConfigFilePath(homeDir))
	if err != nil {
		return fmt.Errorf("reload config.json: %w", err)
	}

	staleSet := make(map[string]struct{}, len(res.StaleProjects))
	for _, s := range res.StaleProjects {
		staleSet[s] = struct{}{}
	}

	for i := range toRemove {
		refProjects, stale, refErr := refs.referencingWithStale(homeDir, toRemove[i].skill, cfg)
		if refErr != nil {
			return refErr
		}

		for _, s := range stale {
			staleSet[s] = struct{}{}
		}

		refProfiles := profilesContainingSkill(cfg, toRemove[i].skill)
		if !force && (len(refProjects) > 0 || len(refProfiles) > 0) {
			return &LockDriftError{
				Skill:  toRemove[i].skill,
				Detail: fmt.Sprintf("skill is now referenced by %d project(s) and %d profile(s)", len(refProjects), len(refProfiles)),
			}
		}

		toRemove[i].affectedProjects = refProjects
		toRemove[i].affectedProfiles = refProfiles
	}

	res.StaleProjects = slices.Sorted(maps.Keys(staleSet))

	return nil
}
