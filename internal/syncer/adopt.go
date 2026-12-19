// File adopt.go implements "ars init --adopt" and the interactive TTY adoption
// offer by coordinating manifest preflight, unmanaged skill discovery, combined
// Git-tracking confirmation, store import, and unified project initialization.

// Package syncer orchestrates project adoption (init --adopt) and target sync.
package syncer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/library"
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

// executeInitWithAdoption runs the combined Git-tracking check, imports all
// discovered unmanaged skills into the store, removes adopted originals, and
// runs project.Init in one unified pass.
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

	res := InitAdoptResult{
		Adopted:       true,
		ImportResults: make([]library.ImportSkillResult, 0, len(unmanaged)),
		ImportActions: make([]library.Action, 0, len(unmanaged)),
		Warnings:      make([]string, 0),
		Errors:        make([]string, 0),
	}

	adoptedNames, adoptedPaths, err := importAdoptedSkills(ctx, opts, unmanaged, nowFn, &res)
	if err != nil {
		return InitAdoptResult{}, err
	}

	initRes, err := runLockedProjectInit(ctx, opts, adoptedNames, nowFn())
	if err != nil {
		return InitAdoptResult{}, err
	}

	if opts.DryRun && len(adoptedPaths) > 0 {
		initRes.Conflicts = filterDryRunAdoptedConflicts(initRes.Conflicts, adoptedPaths)
		initRes.UnmanagedCount = 0
		initRes.UnmanagedTargets = make([]string, 0)
	}

	res.Init = initRes

	return res, nil
}

// adoptDedupKey groups identical unmanaged skill copies discovered across
// multiple targets so --on-conflict rename creates a single store entry.
type adoptDedupKey struct {
	name        string
	contentHash string
}

// importAdoptedSkills imports all discovered unmanaged skills into the store,
// deduplicating identical (name, contentHash) copies across targets.
func importAdoptedSkills(
	ctx context.Context,
	opts InitAdoptOptions,
	unmanaged []project.UnmanagedSkill,
	nowFn func() time.Time,
	res *InitAdoptResult,
) ([]string, map[string]struct{}, error) {
	adoptedNames := make([]string, 0, len(unmanaged))
	adoptedPaths := make(map[string]struct{}, len(unmanaged))
	seenInBatch := make(map[adoptDedupKey]string, len(unmanaged))

	for _, u := range unmanaged {
		hash := hashUnmanagedSkillBestEffort(u.AbsPath)
		key := adoptDedupKey{name: u.Name, contentHash: hash}

		if existingName, dup := seenInBatch[key]; hash != "" && dup {
			adoptedNames = append(adoptedNames, existingName)
			adoptedPaths[filepath.Clean(u.AbsPath)] = struct{}{}
			res.ImportResults = append(res.ImportResults, library.ImportSkillResult{
				Skill:       existingName,
				SourceDir:   u.AbsPath,
				Target:      u.Target,
				Kind:        schema.KindLocal,
				Status:      library.ImportStatusDeduplicated,
				ContentHash: hash,
			})

			if !opts.DryRun {
				if err := removeAdoptedOriginal(u); err != nil {
					return nil, nil, err
				}
			}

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
			return nil, nil, err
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
				seenInBatch[key] = s.Skill
			}

			adoptedNames = append(adoptedNames, s.Skill)
			adoptedPaths[filepath.Clean(u.AbsPath)] = struct{}{}

			if !opts.DryRun {
				if err := removeAdoptedOriginal(u); err != nil {
					return nil, nil, err
				}
			}
		}
	}

	return adoptedNames, adoptedPaths, nil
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

// removeAdoptedOriginal removes the original unmanaged directory or unlinks an
// unmanaged symlink without deleting through a symlink.
func removeAdoptedOriginal(u project.UnmanagedSkill) error {
	if u.EntryKind == fsx.EntryUnmanagedSymlink {
		if err := fsx.UnlinkOnly(u.AbsPath); err != nil {
			return fmt.Errorf("unlink adopted symlink %q: %w", u.AbsPath, err)
		}

		return nil
	}

	if err := os.RemoveAll(u.AbsPath); err != nil {
		return fmt.Errorf("remove adopted skill directory %q: %w", u.AbsPath, err)
	}

	return nil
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
