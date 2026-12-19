// File adopt.go implements "ars init --adopt" and the interactive TTY adoption
// offer by coordinating manifest preflight, unmanaged skill discovery, combined
// Git-tracking confirmation, store import, and unified project initialization.

// Package syncer orchestrates project adoption (init --adopt) and target sync.
package syncer

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// OnConflictWithoutAdoptError is returned when --on-conflict is supplied to
// init without --adopt.
type OnConflictWithoutAdoptError struct{}

// Error implements the error interface.
func (e *OnConflictWithoutAdoptError) Error() string {
	return "--on-conflict requires --adopt"
}

// InitAdoptOptions configures InitWithAdopt.
type InitAdoptOptions struct {
	HomeDir           string
	WorkDir           string
	DirFlag           string
	Targets           []string
	Profiles          []string
	IgnoreMode        string
	Adopt             bool
	Yes               bool
	Force             bool
	DryRun            bool
	OnConflict        library.ConflictMode
	Now               func() time.Time
	OfferAdopt        func(count int, targets []string) (bool, error)
	ConfirmGitTracked func(trackedPaths []string) error
	ResolveConflict   library.ConflictResolverFunc
}

// InitAdoptResult reports the combined outcome of project initialization and
// optional skill adoption.
type InitAdoptResult struct {
	Init          project.InitResult
	Adopted       bool
	DeclinedOffer bool
	ImportResults []library.ImportSkillResult
	SkippedCount  int
	ImportActions []library.Action
	Warnings      []string
	Errors        []string
}

// InitWithAdopt runs project initialization with optional in-target skill
// adoption (--adopt or interactive TTY offer). Existing-manifest refusal runs
// before any adoption discovery or prompts, and the combined Git-tracking check
// runs before any manifest or filesystem mutations.
func InitWithAdopt(ctx context.Context, opts InitAdoptOptions) (InitAdoptResult, error) {
	if err := validateInitAdoptOptions(opts); err != nil {
		return InitAdoptResult{}, err
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	projectRoot, err := project.ResolveInitRoot(ctx, opts.WorkDir, opts.DirFlag)
	if err != nil {
		return InitAdoptResult{}, err
	}

	// Refuse overwriting an existing ars.json BEFORE any adoption discovery or
	// interactive prompts (--yes never authorizes overwriting ars.json).
	manifestPath := filepath.Join(projectRoot, project.ManifestFilename)
	if err := project.PreflightInitManifest(manifestPath, opts.Force); err != nil {
		return InitAdoptResult{}, err
	}

	if err := project.PreflightInitProfiles(opts.HomeDir, opts.Profiles); err != nil {
		return InitAdoptResult{}, err
	}

	cfg, err := schema.LoadConfig(library.ConfigFilePath(opts.HomeDir))
	if err != nil {
		return InitAdoptResult{}, fmt.Errorf("load config: %w", err)
	}

	targets, err := project.ResolveInitTargets(opts.Targets, cfg)
	if err != nil {
		return InitAdoptResult{}, err
	}

	unmanaged, err := project.ListUnmanagedSkills(projectRoot, opts.HomeDir, targets)
	if err != nil {
		return InitAdoptResult{}, err
	}

	doAdopt, declinedOffer, err := resolveAdoptDecision(opts, unmanaged)
	if err != nil {
		return InitAdoptResult{}, err
	}

	if !doAdopt {
		initRes, err := runLockedProjectInit(ctx, opts, nil, nowFn())
		if err != nil {
			return InitAdoptResult{}, err
		}

		return InitAdoptResult{
			Init:          initRes,
			DeclinedOffer: declinedOffer,
			ImportResults: make([]library.ImportSkillResult, 0),
			ImportActions: make([]library.Action, 0),
			Warnings:      make([]string, 0),
			Errors:        make([]string, 0),
		}, nil
	}

	if err := preflightAdoptProjectState(ctx, opts, cfg, projectRoot, targets); err != nil {
		return InitAdoptResult{}, err
	}

	return executeInitWithAdoption(ctx, opts, projectRoot, unmanaged, nowFn)
}

// preflightAdoptProjectState verifies target containment, symlink capability,
// Git hygiene, and registry health before adoption mutates the store or targets.
func preflightAdoptProjectState(
	ctx context.Context,
	opts InitAdoptOptions,
	cfg *schema.Config,
	projectRoot string,
	targets []string,
) error {
	m := schema.NewManifest()
	m.Targets = targets

	if opts.IgnoreMode != "" {
		m.IgnoreMode = new(opts.IgnoreMode)
	}

	effectiveMode, _ := project.ResolveIgnoreMode(m, cfg)
	initOpts := project.InitOptions{
		HomeDir:    opts.HomeDir,
		WorkDir:    opts.WorkDir,
		DirFlag:    opts.DirFlag,
		Targets:    targets,
		Profiles:   opts.Profiles,
		IgnoreMode: opts.IgnoreMode,
		Force:      opts.Force,
		DryRun:     opts.DryRun,
	}

	return project.PreflightInitState(ctx, initOpts, projectRoot, targets, []string{"preflight"}, effectiveMode)
}

// validateInitAdoptOptions checks upfront flag rules for InitWithAdopt.
func validateInitAdoptOptions(opts InitAdoptOptions) error {
	if opts.OnConflict != library.ConflictModeUnset {
		if !opts.Adopt {
			return &OnConflictWithoutAdoptError{}
		}

		if !library.IsValidConflictMode(string(opts.OnConflict)) {
			return &library.InvalidConflictModeError{Mode: string(opts.OnConflict)}
		}
	}

	if opts.IgnoreMode != "" && !schema.IsValidIgnoreMode(opts.IgnoreMode) {
		return fmt.Errorf("invalid ignoreMode %q (must be exclude, gitignore, or none)", opts.IgnoreMode)
	}

	return nil
}

// resolveAdoptDecision determines whether to chain into adoption based on
// --adopt and the optional interactive TTY offer callback.
func resolveAdoptDecision(opts InitAdoptOptions, unmanaged []project.UnmanagedSkill) (bool, bool, error) {
	if opts.Adopt {
		return true, false, nil
	}

	if len(unmanaged) == 0 || opts.OfferAdopt == nil || opts.DryRun || opts.Yes {
		return false, false, nil
	}

	foundTargets := collectUnmanagedTargets(unmanaged)

	accepted, err := opts.OfferAdopt(len(unmanaged), foundTargets)
	if err != nil {
		return false, false, err
	}

	return accepted, !accepted, nil
}

// collectUnmanagedTargets returns the unique sorted target paths represented in
// unmanaged.
func collectUnmanagedTargets(unmanaged []project.UnmanagedSkill) []string {
	seen := make(map[string]struct{}, len(unmanaged))
	out := make([]string, 0, len(unmanaged))

	for _, u := range unmanaged {
		if _, ok := seen[u.Target]; !ok {
			seen[u.Target] = struct{}{}
			out = append(out, u.Target)
		}
	}

	slices.Sort(out)

	return out
}

// executeInitWithAdoption runs the combined Git-tracking check, pre-validates
// all discovered unmanaged skill trees, imports them into the store, reversibly
// moves adopted originals aside, and runs project.Init in one unified pass.
func executeInitWithAdoption(
	ctx context.Context,
	opts InitAdoptOptions,
	projectRoot string,
	unmanaged []project.UnmanagedSkill,
	nowFn func() time.Time,
) (InitAdoptResult, error) {
	if err := confirmAdoptGitTracked(ctx, opts, projectRoot, unmanaged); err != nil {
		return InitAdoptResult{}, err
	}

	if err := prevalidateUnmanagedSkills(unmanaged); err != nil {
		return InitAdoptResult{}, err
	}

	res := InitAdoptResult{
		Adopted:       true,
		ImportResults: make([]library.ImportSkillResult, 0, len(unmanaged)),
		ImportActions: make([]library.Action, 0, len(unmanaged)),
		Warnings:      make([]string, 0),
		Errors:        make([]string, 0),
	}

	adoptedNames, adoptedPaths, toRemove, err := importAdoptedSkills(ctx, opts, unmanaged, nowFn, &res)
	if err != nil {
		return InitAdoptResult{}, err
	}

	var stashed []stashedAdoptedOriginal

	if !opts.DryRun && len(toRemove) > 0 {
		stashed, err = stashAdoptedOriginals(toRemove)
		if err != nil {
			return InitAdoptResult{}, err
		}
	}

	committed := false

	defer func() {
		if !committed && len(stashed) > 0 {
			restoreAdoptedOriginals(stashed)
		}
	}()

	initRes, err := runLockedProjectInit(ctx, opts, adoptedNames, nowFn())
	if err != nil {
		return InitAdoptResult{}, err
	}

	committed = true

	res.Warnings = append(res.Warnings, cleanupAdoptedOriginals(stashed)...)

	if opts.DryRun && len(adoptedPaths) > 0 {
		initRes.Conflicts = filterDryRunAdoptedConflicts(initRes.Conflicts, adoptedPaths)
		remaining := filterRemainingUnmanaged(unmanaged, adoptedPaths)
		initRes.UnmanagedCount = len(remaining)
		initRes.UnmanagedTargets = collectUnmanagedTargets(remaining)
	}

	res.Init = initRes

	return res, nil
}

// prevalidateUnmanagedSkills validates every discovered unmanaged skill tree
// before any store writes or original deletions occur.
func prevalidateUnmanagedSkills(unmanaged []project.UnmanagedSkill) error {
	for _, u := range unmanaged {
		realDir, err := filepath.EvalSymlinks(u.AbsPath)
		if err != nil {
			return fmt.Errorf("resolve unmanaged skill %q: %w", u.AbsPath, err)
		}

		if err := fsx.ValidateSkillTree(realDir); err != nil {
			return fmt.Errorf("validate unmanaged skill %q: %w", u.Name, err)
		}
	}

	return nil
}

// adoptDedupKey groups identical unmanaged skill copies discovered across
// multiple targets so --on-conflict rename creates a single store entry.
type adoptDedupKey struct {
	name        string
	contentHash string
}

// importAdoptedSkills imports all discovered unmanaged skills into the store,
// deduplicating identical (name, contentHash) copies across targets and
// returning the originals to remove once the full batch succeeds.
func importAdoptedSkills(
	ctx context.Context,
	opts InitAdoptOptions,
	unmanaged []project.UnmanagedSkill,
	nowFn func() time.Time,
	res *InitAdoptResult,
) ([]string, map[string]struct{}, []project.UnmanagedSkill, error) {
	adoptedNames := make([]string, 0, len(unmanaged))
	adoptedPaths := make(map[string]struct{}, len(unmanaged))
	toRemove := make([]project.UnmanagedSkill, 0, len(unmanaged))
	seenInBatch := make(map[adoptDedupKey]string, len(unmanaged))
	dryRunNames := make(map[string]string, len(unmanaged))
	dryRunReserved := loadDryRunReservedStoreNames(opts.HomeDir, opts.DryRun)

	for _, u := range unmanaged {
		hash := hashUnmanagedSkillBestEffort(u.AbsPath)
		key := adoptDedupKey{name: u.Name, contentHash: hash}

		if existingName, dup := seenInBatch[key]; hash != "" && dup {
			adoptedNames = append(adoptedNames, existingName)
			adoptedPaths[filepath.Clean(u.AbsPath)] = struct{}{}
			toRemove = append(toRemove, u)
			res.ImportResults = append(res.ImportResults, library.ImportSkillResult{
				Skill:       existingName,
				SourceDir:   u.AbsPath,
				Target:      u.Target,
				Kind:        schema.KindLocal,
				Status:      library.ImportStatusDeduplicated,
				ContentHash: hash,
			})

			continue
		}

		if opts.DryRun && handleDryRunIntraBatchConflict(opts, u, key, seenInBatch, dryRunNames, dryRunReserved, &adoptedNames, adoptedPaths, res) {
			continue
		}

		impRes, err := library.Import(ctx, library.ImportOptions{
			HomeDir:           opts.HomeDir,
			Path:              u.AbsPath,
			Move:              true,
			Yes:               true,
			DryRun:            opts.DryRun,
			OnConflict:        opts.OnConflict,
			OmitSourcePath:    true,
			SkipProjectUpdate: true,
			Now:               nowFn,
			ResolveConflict:   opts.ResolveConflict,
		})
		if err != nil {
			return nil, nil, nil, err
		}

		res.ImportResults = append(res.ImportResults, impRes.Skills...)
		res.SkippedCount += impRes.SkippedCount
		res.ImportActions = append(res.ImportActions, impRes.Actions...)
		res.Warnings = append(res.Warnings, impRes.Warnings...)
		res.Errors = append(res.Errors, impRes.Errors...)

		for _, s := range impRes.Skills {
			if s.Status == library.ImportStatusSkipped {
				continue
			}

			if hash != "" {
				if s.Status == library.ImportStatusReplaced {
					maps.DeleteFunc(seenInBatch, func(k adoptDedupKey, v string) bool {
						return v == s.Skill && k != key
					})
				}

				seenInBatch[key] = s.Skill
				dryRunNames[u.Name] = hash
				dryRunNames[s.Skill] = hash
				dryRunReserved[s.Skill] = struct{}{}
			}

			adoptedNames = append(adoptedNames, s.Skill)
			adoptedPaths[filepath.Clean(u.AbsPath)] = struct{}{}
			toRemove = append(toRemove, u)
		}
	}

	return adoptedNames, adoptedPaths, toRemove, nil
}

// handleDryRunIntraBatchConflict simulates store-name collision handling during
// --dry-run when an earlier skill in the same adoption batch claimed u.Name
// with different content.
func handleDryRunIntraBatchConflict(
	opts InitAdoptOptions,
	u project.UnmanagedSkill,
	key adoptDedupKey,
	seenInBatch map[adoptDedupKey]string,
	dryRunNames map[string]string,
	dryRunReserved map[string]struct{},
	adoptedNames *[]string,
	adoptedPaths map[string]struct{},
	res *InitAdoptResult,
) bool {
	hash := key.contentHash

	prevHash, occupied := dryRunNames[u.Name]
	if !occupied || prevHash == hash {
		return false
	}

	mode := opts.OnConflict
	if mode == library.ConflictModeUnset {
		mode = library.ConflictSkip
	}

	switch mode {
	case library.ConflictSkip, library.ConflictModeUnset:
		res.SkippedCount++
		res.ImportResults = append(res.ImportResults, library.ImportSkillResult{
			Skill:       u.Name,
			SourceDir:   u.AbsPath,
			Target:      u.Target,
			Kind:        schema.KindLocal,
			Status:      library.ImportStatusSkipped,
			ContentHash: hash,
		})
		res.Warnings = append(
			res.Warnings,
			fmt.Sprintf("Skipped %q (already exists in store; use --on-conflict rename|replace)", u.Name),
		)

		return true

	case library.ConflictRename:
		renamed := nextDryRunRename(u.Name, dryRunReserved)
		dryRunReserved[renamed] = struct{}{}
		dryRunNames[renamed] = hash

		if hash != "" {
			seenInBatch[key] = renamed
		}

		*adoptedNames = append(*adoptedNames, renamed)
		adoptedPaths[filepath.Clean(u.AbsPath)] = struct{}{}
		res.ImportResults = append(res.ImportResults, library.ImportSkillResult{
			Skill:        renamed,
			OriginalName: u.Name,
			SourceDir:    u.AbsPath,
			Target:       u.Target,
			Kind:         schema.KindLocal,
			Status:       library.ImportStatusRenamed,
			ContentHash:  hash,
		})
		res.ImportActions = append(res.ImportActions, library.Action{
			Kind:   "import-rename",
			Target: renamed,
			Detail: fmt.Sprintf("imported %q as %q from %s", u.Name, renamed, u.AbsPath),
		})

		return true

	case library.ConflictReplace:
		dryRunNames[u.Name] = hash

		if hash != "" {
			maps.DeleteFunc(seenInBatch, func(k adoptDedupKey, v string) bool {
				return v == u.Name && k != key
			})
			seenInBatch[key] = u.Name
		}

		*adoptedNames = append(*adoptedNames, u.Name)
		adoptedPaths[filepath.Clean(u.AbsPath)] = struct{}{}
		res.ImportResults = append(res.ImportResults, library.ImportSkillResult{
			Skill:       u.Name,
			SourceDir:   u.AbsPath,
			Target:      u.Target,
			Kind:        schema.KindLocal,
			Status:      library.ImportStatusReplaced,
			ContentHash: hash,
		})
		res.ImportActions = append(res.ImportActions, library.Action{
			Kind:   "import-replace",
			Target: u.Name,
			Detail: fmt.Sprintf("replaced store skill %q from %s", u.Name, u.AbsPath),
		})

		return true
	}

	return false
}

// nextDryRunRename picks the first free valid <base>-N suffix not in reserved,
// truncating base as needed to stay within the 64-character store-name limit.
func nextDryRunRename(base string, reserved map[string]struct{}) string {
	for n := 2; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		prefix := base

		if len(prefix)+len(suffix) > naming.MaxIdentifierLength {
			prefix = strings.TrimRight(prefix[:naming.MaxIdentifierLength-len(suffix)], "-")
		}

		cand := prefix + suffix
		if _, taken := reserved[cand]; !taken && naming.ValidateSkillName(cand) == nil {
			return cand
		}
	}
}

// loadDryRunReservedStoreNames pre-populates the reserved skill-name set from
// the store and lockfile when --dry-run is active.
func loadDryRunReservedStoreNames(homeDir string, dryRun bool) map[string]struct{} {
	reserved := make(map[string]struct{})
	if !dryRun {
		return reserved
	}

	if lf, err := schema.LoadLockFile(library.LockFilePath(homeDir)); err == nil {
		for name := range lf.Skills {
			reserved[name] = struct{}{}
		}
	}

	if entries, err := os.ReadDir(library.StoreDir(homeDir)); err == nil {
		for _, e := range entries {
			reserved[e.Name()] = struct{}{}
		}
	}

	return reserved
}

// filterRemainingUnmanaged returns unmanaged skills whose path is not in adoptedPaths.
func filterRemainingUnmanaged(
	unmanaged []project.UnmanagedSkill,
	adoptedPaths map[string]struct{},
) []project.UnmanagedSkill {
	out := make([]project.UnmanagedSkill, 0, len(unmanaged))

	for _, u := range unmanaged {
		if _, adopted := adoptedPaths[filepath.Clean(u.AbsPath)]; !adopted {
			out = append(out, u)
		}
	}

	return out
}

// hashUnmanagedSkillBestEffort returns the content hash of absPath, or empty
// string if hashing fails (which will be surfaced by library.Import validation).
func hashUnmanagedSkillBestEffort(absPath string) string {
	realDir, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return ""
	}

	h, err := fsx.HashSkillDir(realDir)
	if err != nil {
		return ""
	}

	return h
}

// confirmAdoptGitTracked performs a single combined Git-tracking check across
// all discovered unmanaged skills before any manifest or filesystem mutation.
func confirmAdoptGitTracked(
	ctx context.Context,
	opts InitAdoptOptions,
	projectRoot string,
	unmanaged []project.UnmanagedSkill,
) error {
	if len(unmanaged) == 0 || opts.DryRun || opts.Yes || opts.Force {
		return nil
	}

	repoRoot, inGit := gitx.RepoRoot(ctx, projectRoot)
	if !inGit {
		return nil
	}

	canonRepo := canonicalPath(repoRoot)
	relPaths := make([]string, 0, len(unmanaged))

	for _, u := range unmanaged {
		rel, err := filepath.Rel(canonRepo, canonicalParentPath(u.AbsPath))
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}

		relPaths = append(relPaths, filepath.ToSlash(rel))
	}

	if len(relPaths) == 0 {
		return nil
	}

	tracked, err := gitx.TrackedPaths(ctx, repoRoot, relPaths)
	if err != nil {
		return fmt.Errorf("check Git tracking: %w", err)
	}

	if len(tracked) == 0 {
		return nil
	}

	if opts.ConfirmGitTracked == nil {
		return &library.GitTrackedConfirmError{
			TrackedPaths: tracked,
			CommandHint:  "ars init --adopt --yes",
		}
	}

	return opts.ConfirmGitTracked(tracked)
}

// stashedAdoptedOriginal records a moved-aside unmanaged directory or unlinked
// symlink so it can be restored if project.Init fails after adoption.
type stashedAdoptedOriginal struct {
	origPath   string
	backupPath string
	isLink     bool
	linkTarget string
}

// stashAdoptedOriginals reversibly moves adopted directories aside on the same
// filesystem (or records and unlinks unmanaged symlinks) before project.Init.
func stashAdoptedOriginals(items []project.UnmanagedSkill) ([]stashedAdoptedOriginal, error) {
	stashed := make([]stashedAdoptedOriginal, 0, len(items))

	for _, u := range items {
		entry, err := stashSingleAdoptedOriginal(u)
		if err != nil {
			restoreAdoptedOriginals(stashed)

			return nil, err
		}

		stashed = append(stashed, entry)
	}

	return stashed, nil
}

// stashSingleAdoptedOriginal reversibly stashes one unmanaged skill entry.
func stashSingleAdoptedOriginal(u project.UnmanagedSkill) (stashedAdoptedOriginal, error) {
	if u.EntryKind == fsx.EntryUnmanagedSymlink {
		target, err := os.Readlink(u.AbsPath)
		if err != nil {
			return stashedAdoptedOriginal{}, fmt.Errorf("read adopted symlink %q: %w", u.AbsPath, err)
		}

		if err := fsx.UnlinkOnly(u.AbsPath); err != nil {
			return stashedAdoptedOriginal{}, fmt.Errorf("unlink adopted symlink %q: %w", u.AbsPath, err)
		}

		return stashedAdoptedOriginal{origPath: u.AbsPath, isLink: true, linkTarget: target}, nil
	}

	backupDir, err := os.MkdirTemp(filepath.Dir(u.AbsPath), ".ars-adopt-bak-*")
	if err != nil {
		return stashedAdoptedOriginal{}, fmt.Errorf("create adopt backup dir for %q: %w", u.AbsPath, err)
	}

	backupPath := filepath.Join(backupDir, filepath.Base(u.AbsPath))
	if err := os.Rename(u.AbsPath, backupPath); err != nil {
		_ = os.RemoveAll(backupDir)

		return stashedAdoptedOriginal{}, fmt.Errorf("move aside adopted skill directory %q: %w", u.AbsPath, err)
	}

	return stashedAdoptedOriginal{origPath: u.AbsPath, backupPath: backupPath}, nil
}

// restoreAdoptedOriginals best-effort restores stashed originals on error.
func restoreAdoptedOriginals(stashed []stashedAdoptedOriginal) {
	for _, s := range slices.Backward(stashed) {
		if s.isLink {
			_ = os.Symlink(s.linkTarget, s.origPath)

			continue
		}

		if err := os.Rename(s.backupPath, s.origPath); err == nil {
			_ = os.RemoveAll(filepath.Dir(s.backupPath))
		}
	}
}

// cleanupAdoptedOriginals permanently removes backed-up originals after commit
// and returns warnings for any backup directories that could not be removed.
func cleanupAdoptedOriginals(stashed []stashedAdoptedOriginal) []string {
	var warnings []string

	for _, s := range stashed {
		if s.isLink || s.backupPath == "" {
			continue
		}

		bakDir := filepath.Dir(s.backupPath)
		if err := os.RemoveAll(bakDir); err != nil {
			warnings = append(warnings, fmt.Sprintf("could not remove temporary adopt backup %s: %v", bakDir, err))
		}
	}

	return warnings
}

// runLockedProjectInit acquires ~/.ars/.lock (unless DryRun) and runs
// project.Init with any adopted skills included in ExtraEnabled.
func runLockedProjectInit(
	ctx context.Context,
	opts InitAdoptOptions,
	extraEnabled []string,
	now time.Time,
) (project.InitResult, error) {
	var lock *fsx.Lock

	if !opts.DryRun {
		var err error

		lock, err = library.AcquireLibraryLock(ctx, opts.HomeDir, "init")
		if err != nil {
			return project.InitResult{}, err
		}

		defer func() {
			if lock != nil {
				_ = lock.Unlock()
			}
		}()
	}

	res, err := project.Init(ctx, project.InitOptions{
		HomeDir:      opts.HomeDir,
		WorkDir:      opts.WorkDir,
		DirFlag:      opts.DirFlag,
		Targets:      opts.Targets,
		Profiles:     opts.Profiles,
		ExtraEnabled: extraEnabled,
		IgnoreMode:   opts.IgnoreMode,
		Force:        opts.Force,
		DryRun:       opts.DryRun,
		Now:          now,
	})
	if err != nil {
		return project.InitResult{}, err
	}

	if lock != nil {
		if err := lock.Unlock(); err != nil {
			return project.InitResult{}, fmt.Errorf("unlock library: %w", err)
		}

		lock = nil
	}

	return res, nil
}

// filterDryRunAdoptedConflicts drops conflicts whose link path is an unmanaged
// directory scheduled to be replaced by adoption during --dry-run.
func filterDryRunAdoptedConflicts(
	conflicts []project.SymlinkConflict,
	adoptedPaths map[string]struct{},
) []project.SymlinkConflict {
	out := make([]project.SymlinkConflict, 0, len(conflicts))
	for _, c := range conflicts {
		if _, ok := adoptedPaths[filepath.Clean(c.LinkPath)]; ok {
			continue
		}

		out = append(out, c)
	}

	return out
}

// canonicalPath resolves symlinks on path when possible.
func canonicalPath(p string) string {
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}

	return cleaned
}

// canonicalParentPath resolves symlinks on path's parent directory without
// dereferencing path itself.
func canonicalParentPath(p string) string {
	cleaned := filepath.Clean(p)
	parent := filepath.Dir(cleaned)

	if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolvedParent, filepath.Base(cleaned))
	}

	return cleaned
}
