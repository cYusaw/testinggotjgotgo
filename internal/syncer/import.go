package syncer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

// Import coordinates library.Import with project-aware --move activation and
// post-replace affected-project reporting under a single library lock.
func Import(ctx context.Context, opts library.ImportOptions) (library.ImportResult, error) {
	if err := library.ValidateImportOptions(opts); err != nil {
		return library.ImportResult{}, err
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	absPath, err := library.ResolveImportInputPath(opts.Path, opts.Cwd)
	if err != nil {
		return library.ImportResult{}, err
	}

	var manifestPath string

	if opts.Move && !opts.SkipProjectUpdate {
		moveTargets, mPath, err := prepareMoveTargets(opts, absPath)
		if err != nil {
			return library.ImportResult{}, err
		}

		opts.MoveTargets = moveTargets
		manifestPath = mPath
	}

	prep, err := library.PrepareImport(ctx, opts)
	if err != nil {
		return library.ImportResult{}, err
	}

	defer prep.Cleanup()

	if prep.Done() {
		return prep.Result(), nil
	}

	return executeImportLocked(ctx, opts, manifestPath, prep, nowFn())
}

// executeImportLocked acquires the library lock, preflights --move project
// writability, commits staged store entries, enriches replaced-skill project
// impact, and activates moved skills in the project.
func executeImportLocked(
	ctx context.Context,
	opts library.ImportOptions,
	manifestPath string,
	prep *library.PreparedImport,
	now time.Time,
) (library.ImportResult, error) {
	lock, err := storelock.Acquire(ctx, opts.HomeDir, "import")
	if err != nil {
		return library.ImportResult{}, err
	}

	unlocked := false

	defer func() {
		if !unlocked {
			_ = lock.Unlock()
		}
	}()

	moveActive := opts.Move && opts.MoveTargets != nil && !opts.SkipProjectUpdate
	if moveActive && prep.HasNonSkipped() {
		if err := preflightMoveWritableAndSymlinks(manifestPath, opts.MoveTargets.ProjectRoot); err != nil {
			return library.ImportResult{}, err
		}
	}

	res, importedNames, err := library.CommitImportLocked(prep, now)
	if err != nil {
		return library.ImportResult{}, err
	}

	enrichReplacedImportProjects(opts.HomeDir, &res)

	if moveActive && len(importedNames) > 0 {
		err := applyImportMoveUpdates(
			ctx,
			opts.HomeDir,
			opts.MoveTargets.ProjectRoot,
			manifestPath,
			prep.MovedSources(),
			importedNames,
			&res,
			now,
		)
		if err != nil {
			return library.ImportResult{}, err
		}
	}

	if err := lock.Unlock(); err != nil {
		return library.ImportResult{}, fmt.Errorf("unlock library: %w", err)
	}

	unlocked = true

	res.Warnings = append(res.Warnings, prep.RunDeferredCleanups()...)

	return res, nil
}

// prepareMoveTargets resolves the enclosing project root and validated target
// directories for --move imports.
func prepareMoveTargets(opts library.ImportOptions, absPath string) (*library.ImportMoveTargets, string, error) {
	root, err := resolveMoveProjectRoot(opts)
	if err != nil {
		return nil, "", err
	}

	manifestPath := filepath.Join(root, schema.ManifestFilename)

	manifest, err := schema.LoadManifest(manifestPath)
	if err != nil {
		return nil, "", fmt.Errorf("load manifest: %w", err)
	}

	targetDirs := make(map[string]string, len(manifest.Targets))
	for _, t := range manifest.Targets {
		norm, absTarget, err := project.ResolveContainedTargetDir(root, t)
		if err != nil {
			return nil, "", err
		}

		targetDirs[norm] = fsx.CanonicalPath(absTarget)
	}

	moveTargets := &library.ImportMoveTargets{
		ProjectRoot: root,
		Targets:     slices.Clone(manifest.Targets),
		TargetDirs:  targetDirs,
	}

	if _, ok := library.MatchPathInTargets(absPath, targetDirs); !ok {
		return nil, "", &library.ImportMoveOutsideTargetError{
			Path:      opts.Path,
			InProject: true,
			Targets:   moveTargets.Targets,
		}
	}

	return moveTargets, manifestPath, nil
}

// resolveMoveProjectRoot finds the enclosing project root for --move imports.
func resolveMoveProjectRoot(opts library.ImportOptions) (string, error) {
	if opts.ProjectRoot != "" {
		return opts.ProjectRoot, nil
	}

	base := opts.Cwd
	if base == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get working directory: %w", err)
		}

		base = wd
	}

	found, err := project.FindProjectRoot(base)
	if err != nil {
		if errors.Is(err, project.ErrNotInProject) {
			return "", &library.ImportMoveOutsideTargetError{Path: opts.Path, InProject: false}
		}

		return "", err
	}

	return found, nil
}

// enrichReplacedImportProjects populates AffectedProjects for any replaced
// skills in res, degrading registry read failures to warnings.
func enrichReplacedImportProjects(homeDir string, res *library.ImportResult) {
	hasReplaced := false

	for _, item := range res.Skills {
		if item.Status == library.ImportStatusReplaced {
			hasReplaced = true

			break
		}
	}

	if !hasReplaced {
		return
	}

	cfg, err := schema.LoadConfig(library.ConfigFilePath(homeDir))
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("Could not load config for affected-project check: %v", err))

		return
	}

	refIdx, refErr := project.LoadReferenceIndex(homeDir, cfg)
	if refErr != nil {
		for i := range res.Skills {
			if res.Skills[i].Status != library.ImportStatusReplaced {
				continue
			}

			res.Warnings = append(
				res.Warnings,
				fmt.Sprintf("Could not check projects referencing %q: %v", res.Skills[i].Skill, refErr),
			)
		}

		return
	}

	for i := range res.Skills {
		if res.Skills[i].Status != library.ImportStatusReplaced {
			continue
		}

		res.Skills[i].AffectedProjects = refIdx.ReferencingProjects(res.Skills[i].Skill)
	}
}

// applyImportMoveUpdates stashes original moved directories, activates the
// imported skills in the project, and cleans up stashed originals (or restores
// them on error) while holding ~/.ars/.lock.
func applyImportMoveUpdates(
	ctx context.Context,
	homeDir, projectRoot, manifestPath string,
	movedSources []library.ImportMovedSource,
	importedNames []string,
	res *library.ImportResult,
	now time.Time,
) error {
	cfg, lf, manifest, err := preflightMoveUpdateState(homeDir, projectRoot, manifestPath)
	if err != nil {
		return err
	}

	stashed, err := stashMovedOriginals(movedSources)
	if err != nil {
		return err
	}

	committed := false

	defer func() {
		if !committed {
			restoreStashedOriginals(stashed)
		}
	}()

	projRes, err := project.ActivateImportedSkills(
		ctx,
		projectRoot,
		manifestPath,
		homeDir,
		manifest,
		cfg,
		lf,
		importedNames,
		now,
	)
	if err != nil {
		return err
	}

	for _, a := range projRes.SymlinkActions {
		res.SymlinkActions = append(res.SymlinkActions, library.MoveSymlinkAction{
			Kind:     a.Kind,
			Target:   a.Target,
			Skill:    a.Skill,
			LinkPath: a.LinkPath,
			Detail:   a.Detail,
		})
	}

	for _, c := range projRes.Conflicts {
		res.Conflicts = append(res.Conflicts, library.MoveSymlinkConflict{
			Target:    c.Target,
			Skill:     c.Skill,
			LinkPath:  c.LinkPath,
			EntryKind: c.EntryKind,
			Hint:      c.Hint,
		})
	}

	res.Enabled = true
	res.WorktreeWarning = projRes.WorktreeWarning
	res.ExcludeSkippedNoGit = projRes.ExcludeSkippedNoGit

	committed = true

	res.Warnings = append(res.Warnings, cleanupStashedOriginals(stashed)...)

	return nil
}

// preflightMoveWritableAndSymlinks checks manifest writability and symlink
// capability before mutating the store during --move.
func preflightMoveWritableAndSymlinks(manifestPath, projectRoot string) error {
	if err := schema.CheckManifestWritable(manifestPath); err != nil {
		return fmt.Errorf("check manifest writable: %w", err)
	}

	if err := fsx.CheckSymlinkCapability(projectRoot); err != nil {
		return err
	}

	return nil
}

// preflightMoveUpdateState checks manifest writability and symlink capability
// and reloads config, lockfile, and manifest before removing moved originals.
func preflightMoveUpdateState(
	homeDir, projectRoot, manifestPath string,
) (*schema.Config, *schema.LockFile, *schema.Manifest, error) {
	if err := preflightMoveWritableAndSymlinks(manifestPath, projectRoot); err != nil {
		return nil, nil, nil, err
	}

	cfg, err := schema.LoadConfig(library.ConfigFilePath(homeDir))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load config: %w", err)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load lockfile: %w", err)
	}

	manifest, err := schema.LoadManifest(manifestPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("reload manifest: %w", err)
	}

	return cfg, lf, manifest, nil
}

// stashedOriginal records a moved-aside skill directory or unlinked symlink
// so it can be restored if post-swap project updates fail.
type stashedOriginal struct {
	origPath   string
	backupPath string
	isLink     bool
	linkTarget string
}

// stashMovedOriginals moves each non-skipped original directory aside on the
// same filesystem (or records and unlinks symlinks) so failures can restore them.
func stashMovedOriginals(sources []library.ImportMovedSource) ([]stashedOriginal, error) {
	stashed := make([]stashedOriginal, 0, len(sources))

	for _, src := range sources {
		entry, err := stashSingleOriginal(src.AbsDir, src.IsLink)
		if err != nil {
			restoreStashedOriginals(stashed)

			return nil, err
		}

		stashed = append(stashed, entry)
	}

	return stashed, nil
}

// stashSingleOriginal reversibly moves aside one directory or unlinks one symlink.
func stashSingleOriginal(absDir string, isLink bool) (stashedOriginal, error) {
	if isLink {
		target, err := os.Readlink(absDir)
		if err != nil {
			return stashedOriginal{}, fmt.Errorf("read moved skill symlink %q: %w", absDir, err)
		}

		if err := fsx.UnlinkOnly(absDir); err != nil {
			return stashedOriginal{}, fmt.Errorf("unlink moved skill symlink %q: %w", absDir, err)
		}

		return stashedOriginal{origPath: absDir, isLink: true, linkTarget: target}, nil
	}

	backupDir, err := os.MkdirTemp(filepath.Dir(absDir), fsx.TempMoveBackupPrefix+"*")
	if err != nil {
		return stashedOriginal{}, fmt.Errorf("create move backup dir for %q: %w", absDir, err)
	}

	backupPath := filepath.Join(backupDir, filepath.Base(absDir))
	if err := os.Rename(absDir, backupPath); err != nil {
		_ = os.RemoveAll(backupDir)

		return stashedOriginal{}, fmt.Errorf("move aside original skill directory %q: %w", absDir, err)
	}

	return stashedOriginal{origPath: absDir, backupPath: backupPath}, nil
}

// restoreStashedOriginals best-effort restores previously stashed originals.
func restoreStashedOriginals(stashed []stashedOriginal) {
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

// cleanupStashedOriginals permanently deletes backed-up originals after commit
// and returns warnings for any backup directories that could not be removed.
func cleanupStashedOriginals(stashed []stashedOriginal) []string {
	var warnings []string

	for _, s := range stashed {
		if s.isLink || s.backupPath == "" {
			continue
		}

		bakDir := filepath.Dir(s.backupPath)
		if err := os.RemoveAll(bakDir); err != nil {
			warnings = append(warnings, fmt.Sprintf("could not remove temporary move backup %s: %v", bakDir, err))
		}
	}

	return warnings
}
