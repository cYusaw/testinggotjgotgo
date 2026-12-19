// File restore.go implements skill backup diffing and restoration, including
// stage-then-lock verification, pre-restore backup creation, linked-skill
// safety, affected project reporting, and non-blocking post-restore lint checks.

package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// RestoreOptions configures a Restore operation.
type RestoreOptions struct {
	HomeDir        string
	Skill          string
	BackupSelector string
	DiffOnly       bool
	DryRun         bool
	Now            func() time.Time

	// ConfirmOverwrite, when non-nil and neither DiffOnly nor DryRun is set,
	// runs after selecting the backup and capturing the pre-lock store
	// snapshot, but before staging or acquiring the library lock. Returning an
	// error aborts the restore cleanly without mutating disk.
	ConfirmOverwrite func(skill string, storeExists bool) error

	// BeforeLockHook, when non-nil, runs after pre-lock snapshotting and
	// staging but immediately before acquiring the library lock. Tests use it
	// to simulate concurrent lock drift deterministically.
	BeforeLockHook func() error
}

// RestoreResult summarizes a completed, diff-only, or dry-run restore.
type RestoreResult struct {
	Skill            string
	BackupTimestamp  string
	BackupKind       schema.SkillKind
	DryRun           bool
	DiffOnly         bool
	DiffText         string
	PreRestoreBackup string
	AffectedProjects []string
	Warnings         []string
	Actions          []Action
}

// Restore previews (--diff / --dry-run) or applies a skill backup restoration.
//
// For --diff, it computes a read-only unified diff (or symlink target summary
// when either side is linked) without prompting or writing to disk. For normal
// restores, it validates config/registry metadata, stages backup content under
// <homeDir>/.staging/<tmp> outside the library lock, acquires <homeDir>/.lock,
// re-verifies preconditions against concurrent drift, creates a pre-restore
// backup when the store entry exists, swaps the restored entry into place,
// commits lock.json, reports affected registered projects, and emits a
// non-blocking lint warning on lint errors.
func Restore(ctx context.Context, opts RestoreOptions) (RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}

	if opts.HomeDir == "" {
		return RestoreResult{}, errors.New("library home directory must not be empty")
	}

	selected, err := SelectBackup(opts.HomeDir, opts.Skill, opts.BackupSelector)
	if err != nil {
		return RestoreResult{}, err
	}

	if err := validateRestoreTarget(selected); err != nil {
		return RestoreResult{}, err
	}

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return RestoreResult{}, fmt.Errorf("load lock.json: %w", err)
	}

	preSnap, err := CaptureStoreSnapshot(opts.HomeDir, opts.Skill, lf, !opts.DiffOnly && !opts.DryRun)
	if err != nil {
		return RestoreResult{}, err
	}

	if opts.DiffOnly {
		return buildRestoreDiff(opts.HomeDir, selected, preSnap)
	}

	cfg, err := preflightRestore(opts.HomeDir)
	if err != nil {
		return RestoreResult{}, err
	}

	if opts.DryRun {
		return buildRestoreDryRun(opts.HomeDir, selected, preSnap, cfg)
	}

	if opts.ConfirmOverwrite != nil {
		if err := opts.ConfirmOverwrite(selected.Skill, preSnap.OnDisk); err != nil {
			return RestoreResult{}, err
		}
	}

	return executeRestore(ctx, opts, selected, preSnap, cfg)
}

// preflightRestore validates config.json and projects.json before dry-run
// reporting or mutating the store so corrupt JSON or unsupported schemaVersion
// fails fast.
func preflightRestore(homeDir string) (*schema.Config, error) {
	cfg, err := schema.LoadConfig(ConfigFilePath(homeDir))
	if err != nil {
		return nil, fmt.Errorf("load config.json: %w", err)
	}

	if err := project.PreflightRegistry(homeDir); err != nil {
		return nil, fmt.Errorf("validate projects.json: %w", err)
	}

	return cfg, nil
}

// validateRestoreTarget verifies that a linked backup specifies a valid
// absolute target path before previewing or mutating the store.
func validateRestoreTarget(selected BackupRecord) error {
	if selected.Kind == schema.KindLinked {
		if selected.Entry.Path == "" || !filepath.IsAbs(selected.Entry.Path) {
			return fmt.Errorf(
				"linked backup %s for %q has invalid target path %q",
				selected.Timestamp,
				selected.Skill,
				selected.Entry.Path,
			)
		}
	}

	return nil
}

// verifyBackupDirContained checks via Lstat that dir is a real directory (not
// a symlink) so backup reads cannot follow symlinks outside ~/.ars/backups/.
func verifyBackupDirContained(dir, label string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%s %q: %w", label, dir, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s %q must be a real directory (not a symlink)", label, dir)
	}

	return nil
}

// buildRestoreDiff computes a read-only diff between the current store state
// and the selected backup without mutating disk or acquiring locks.
func buildRestoreDiff(homeDir string, selected BackupRecord, cur StoreSnapshot) (RestoreResult, error) {
	diffText, err := computeRestoreDiffText(homeDir, selected, cur)
	if err != nil {
		return RestoreResult{}, err
	}

	return RestoreResult{
		Skill:            selected.Skill,
		BackupTimestamp:  selected.Timestamp,
		BackupKind:       selected.Kind,
		DryRun:           true,
		DiffOnly:         true,
		DiffText:         diffText,
		AffectedProjects: []string{},
		Warnings:         []string{},
		Actions: []Action{
			{
				Kind:   "diff",
				Target: selected.Skill,
				Detail: "diff current store against backup " + selected.Timestamp,
				Diff:   diffText,
			},
		},
	}, nil
}

// computeRestoreDiffText renders either a symlink target summary (when either
// side is linked) or a unified directory diff via fsx.DiffDirs.
func computeRestoreDiffText(homeDir string, selected BackupRecord, cur StoreSnapshot) (string, error) {
	curIsLinked := cur.IsSymlink || (cur.InLock && cur.LockEntry.Kind == schema.KindLinked)
	bakIsLinked := selected.Kind == schema.KindLinked

	if curIsLinked || bakIsLinked {
		return formatLinkedDiffSummary(cur, selected, bakIsLinked), nil
	}

	backupContentDir := filepath.Join(selected.DirPath, backupContent)
	if err := verifyBackupDirContained(backupContentDir, "backup content directory"); err != nil {
		return "", err
	}

	oldDir := SkillStorePath(homeDir, selected.Skill)

	if cur.OnDisk && !cur.IsDir {
		return "", fmt.Errorf(
			"store entry %q is not a directory; run 'ars doctor' to inspect",
			oldDir,
		)
	}

	if !cur.OnDisk {
		// Use OS temp dir (never ~/.ars/) so --diff leaves the library untouched.
		emptyDir, err := os.MkdirTemp("", "ars-restore-diff-*")
		if err != nil {
			return "", fmt.Errorf("create temp diff dir: %w", err)
		}

		defer func() {
			_ = os.RemoveAll(emptyDir)
		}()

		oldDir = emptyDir
	}

	_, unified, err := fsx.DiffDirs(oldDir, backupContentDir)
	if err != nil {
		return "", fmt.Errorf("diff store against backup %s: %w", selected.Timestamp, err)
	}

	return unified, nil
}

// formatLinkedDiffSummary formats a human-readable target path change summary
// when either the current store entry or the selected backup is linked.
func formatLinkedDiffSummary(
	cur StoreSnapshot,
	selected BackupRecord,
	bakIsLinked bool,
) string {
	if cur.OnDisk && cur.IsSymlink && bakIsLinked && cur.LinkTarget == selected.Entry.Path {
		return ""
	}

	curDesc := "(absent)"

	if cur.OnDisk {
		switch {
		case cur.IsSymlink:
			target := cmp.Or(cur.LinkTarget, cur.LockEntry.Path)
			curDesc = "symlink -> " + target
		case cur.InLock && cur.LockEntry.Kind == schema.KindLinked:
			curDesc = "directory (store copy; lock.json expects symlink -> " + cur.LockEntry.Path + ")"
		default:
			curDesc = "directory (store copy)"
		}
	}

	bakDesc := "directory (backup copy)"
	if bakIsLinked {
		bakDesc = "symlink -> " + selected.Entry.Path
	}

	return fmt.Sprintf("linked skill change for %s:\n  current: %s\n  backup:  %s\n", selected.Skill, curDesc, bakDesc)
}

// buildRestoreDryRun produces a read-only preview of restore actions without
// prompting, locking, or writing to disk.
func buildRestoreDryRun(
	homeDir string,
	selected BackupRecord,
	cur StoreSnapshot,
	cfg *schema.Config,
) (RestoreResult, error) {
	affected, err := affectedProjectsStrict(homeDir, selected.Skill, cfg)
	if err != nil {
		return RestoreResult{}, err
	}

	actions := make([]Action, 0, 2)
	warnings := []string{}

	if cur.OnDisk {
		actions = append(actions, Action{
			Kind:   "backup",
			Target: selected.Skill,
			Detail: "would save pre-restore backup of current " + selected.Skill,
		})
	}

	actions = append(actions, Action{
		Kind:   "restore",
		Target: selected.Skill,
		Detail: fmt.Sprintf(
			"would restore %s from backup %s (%s); affected projects: %d",
			selected.Skill,
			selected.Timestamp,
			selected.Kind,
			len(affected),
		),
	})

	if selected.Kind == schema.KindLinked {
		if warn := linkedTargetWarning(selected.Skill, selected.Entry.Path); warn != "" {
			warnings = append(warnings, warn)
		}
	}

	return RestoreResult{
		Skill:            selected.Skill,
		BackupTimestamp:  selected.Timestamp,
		BackupKind:       selected.Kind,
		DryRun:           true,
		AffectedProjects: affected,
		Warnings:         warnings,
		Actions:          actions,
	}, nil
}

// stagedRestore holds the pre-lock staged content directory and its verified
// hash so post-lock commit can detect concurrent backup mutation.
type stagedRestore struct {
	dir         string
	contentHash string
	cleanup     func()
}

// executeRestore performs the stage-then-lock restoration, pre-restore backup,
// two-step swap, lock commit, affected project count, and post-restore lint.
func executeRestore(
	ctx context.Context,
	opts RestoreOptions,
	selected BackupRecord,
	preSnap StoreSnapshot,
	cfg *schema.Config,
) (RestoreResult, error) {
	staged, err := stageRestoreContent(ctx, opts.HomeDir, selected)
	if err != nil {
		return RestoreResult{}, err
	}

	defer staged.cleanup()

	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}

	if opts.BeforeLockHook != nil {
		if err := opts.BeforeLockHook(); err != nil {
			return RestoreResult{}, err
		}
	}

	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "restore")
	if err != nil {
		return RestoreResult{}, err
	}

	swapRes, lf, warnings, err := commitRestoreLocked(ctx, opts, selected, preSnap, staged)
	unlockErr := lock.Unlock()

	if err != nil {
		return RestoreResult{}, errors.Join(err, unlockErr)
	}

	if unlockErr != nil {
		return RestoreResult{}, fmt.Errorf("release library lock: %w", unlockErr)
	}

	skipLint := selected.Kind == schema.KindLinked && linkedTargetWarning(selected.Skill, selected.Entry.Path) != ""
	if !skipLint {
		if lintWarn := postRestoreLintWarning(ctx, opts.HomeDir, selected.Skill, cfg, lf); lintWarn != "" {
			warnings = append(warnings, lintWarn)
		}
	}

	affected, projErr := affectedProjectsStrict(opts.HomeDir, selected.Skill, cfg)
	if projErr != nil {
		warnings = append(warnings, fmt.Sprintf("could not inspect registered projects: %v", projErr))
		affected = []string{}
	}

	actions := buildAppliedRestoreActions(selected, swapRes, len(affected))

	return RestoreResult{
		Skill:            selected.Skill,
		BackupTimestamp:  selected.Timestamp,
		BackupKind:       selected.Kind,
		PreRestoreBackup: swapRes.BackupTimestamp,
		AffectedProjects: affected,
		Warnings:         warnings,
		Actions:          actions,
	}, nil
}

// stageRestoreContent copies non-linked backup content into a locked staging
// directory under <homeDir>/.staging/. For linked backups, no staging is needed.
func stageRestoreContent(ctx context.Context, homeDir string, selected BackupRecord) (stagedRestore, error) {
	noop := stagedRestore{cleanup: func() {}}
	if selected.Kind == schema.KindLinked {
		return noop, nil
	}

	if err := ctx.Err(); err != nil {
		return noop, err
	}

	backupContentDir := filepath.Join(selected.DirPath, backupContent)
	if err := verifyBackupDirContained(backupContentDir, "backup content directory"); err != nil {
		return noop, err
	}

	stage, err := NewStageDir(homeDir)
	if err != nil {
		return noop, err
	}

	if err := ctx.Err(); err != nil {
		_ = stage.Cleanup()

		return noop, err
	}

	stagedSkillDir := filepath.Join(stage.Path, "skill")
	if err := fsx.CopyDirContained(backupContentDir, stagedSkillDir); err != nil {
		_ = stage.Cleanup()

		return noop, fmt.Errorf("stage backup content for %q: %w", selected.Skill, err)
	}

	contentHash, err := fsx.HashSkillDir(stagedSkillDir)
	if err != nil {
		_ = stage.Cleanup()

		return noop, fmt.Errorf("hash staged backup content for %q: %w", selected.Skill, err)
	}

	return stagedRestore{
		dir:         stagedSkillDir,
		contentHash: contentHash,
		cleanup:     func() { _ = stage.Cleanup() },
	}, nil
}

// commitRestoreLocked re-verifies preconditions under lock and performs the
// two-step store swap and lock.json commit.
func commitRestoreLocked(
	ctx context.Context,
	opts RestoreOptions,
	selected BackupRecord,
	preSnap StoreSnapshot,
	staged stagedRestore,
) (SwapResult, *schema.LockFile, []string, error) {
	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return SwapResult{}, nil, nil, fmt.Errorf("reload lock.json under lock: %w", err)
	}

	if err := VerifyStoreSnapshot(opts.HomeDir, lf, preSnap); err != nil {
		return SwapResult{}, nil, nil, err
	}

	if err := verifySelectedBackupUnderLock(opts.HomeDir, selected, staged.contentHash); err != nil {
		return SwapResult{}, nil, nil, err
	}

	if err := ctx.Err(); err != nil {
		return SwapResult{}, nil, nil, err
	}

	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}

	req := SwapRequest{
		HomeDir:    opts.HomeDir,
		Skill:      selected.Skill,
		StagedDir:  staged.dir,
		LinkTarget: selected.Entry.Path,
		TargetKind: selected.Kind,
		NewEntry:   selected.Entry,
		Now:        now,
	}

	if preSnap.OnDisk {
		req.BackupReason = schema.ReasonPreRestore

		if preSnap.InLock {
			entryCopy := preSnap.LockEntry
			req.ExistingEntry = &entryCopy
		}
	}

	swapRes, err := SwapStoreEntry(req, lf)
	if err != nil {
		return SwapResult{}, nil, nil, err
	}

	warnings := slices.Clone(swapRes.Warnings)
	if warnings == nil {
		warnings = []string{}
	}

	if selected.Kind == schema.KindLinked {
		if warn := linkedTargetWarning(selected.Skill, selected.Entry.Path); warn != "" {
			warnings = append(warnings, warn)
		}
	}

	return swapRes, lf, warnings, nil
}

// verifySelectedBackupUnderLock re-checks backup containment, lock-entry.json,
// and (for non-linked backups) content/ hash under the library lock so
// concurrent pruning or replacement fails cleanly with *LockDriftError.
func verifySelectedBackupUnderLock(homeDir string, selected BackupRecord, stagedHash string) error {
	if err := verifySubdirNoSymlinks(homeDir, backupsDirName, skillsDirName); err != nil {
		return err
	}

	if err := verifyBackupDirContained(selected.DirPath, "backup directory"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &LockDriftError{
				Skill:  selected.Skill,
				Detail: fmt.Sprintf("backup %s disappeared while waiting for lock", selected.Timestamp),
			}
		}

		return err
	}

	if err := verifyBackupMetaUnderLock(selected); err != nil {
		return err
	}

	if selected.Kind == schema.KindLinked {
		return nil
	}

	return verifyBackupContentUnderLock(selected, stagedHash)
}

// verifyBackupMetaUnderLock reloads lock-entry.json under the library lock and
// verifies it still matches the pre-lock selected backup entry.
func verifyBackupMetaUnderLock(selected BackupRecord) error {
	entryPath := filepath.Join(selected.DirPath, lockEntryName)

	metaInfo, err := os.Lstat(entryPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &LockDriftError{
				Skill:  selected.Skill,
				Detail: fmt.Sprintf("backup %s metadata disappeared while waiting for lock", selected.Timestamp),
			}
		}

		return fmt.Errorf("stat backup metadata %q: %w", entryPath, err)
	}

	if !metaInfo.Mode().IsRegular() {
		return fmt.Errorf("backup metadata %q must be a regular file", entryPath)
	}

	be, err := schema.LoadBackupEntry(entryPath)
	if err != nil {
		return fmt.Errorf("reload backup metadata %q: %w", entryPath, err)
	}

	metaChanged := be.Skill != selected.Skill ||
		be.Reason != selected.Reason ||
		be.BackedUpAt != selected.BackedUpAt ||
		!be.Entry.Equal(selected.Entry)
	if metaChanged {
		return &LockDriftError{
			Skill:  selected.Skill,
			Detail: fmt.Sprintf("backup %s metadata changed while waiting for lock", selected.Timestamp),
		}
	}

	return nil
}

// verifyBackupContentUnderLock re-checks that content/ is still a real
// directory with the same hash that was staged prior to lock acquisition.
func verifyBackupContentUnderLock(selected BackupRecord, stagedHash string) error {
	contentDir := filepath.Join(selected.DirPath, backupContent)
	if err := verifyBackupDirContained(contentDir, "backup content directory"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &LockDriftError{
				Skill:  selected.Skill,
				Detail: fmt.Sprintf("backup %s content disappeared while waiting for lock", selected.Timestamp),
			}
		}

		return err
	}

	curHash, err := fsx.HashSkillDir(contentDir)
	if err != nil {
		return fmt.Errorf("re-hash backup content %q: %w", contentDir, err)
	}

	if curHash != stagedHash {
		return &LockDriftError{
			Skill:  selected.Skill,
			Detail: fmt.Sprintf("backup %s content changed while waiting for lock", selected.Timestamp),
		}
	}

	return nil
}

// buildAppliedRestoreActions constructs the Action list for a completed restore.
func buildAppliedRestoreActions(selected BackupRecord, swapRes SwapResult, affectedCount int) []Action {
	actions := make([]Action, 0, 2+len(swapRes.PrunedBackups))

	if swapRes.BackupTimestamp != "" {
		actions = append(actions, Action{
			Kind:   "backup",
			Target: selected.Skill,
			Detail: "saved pre-restore backup " + swapRes.BackupTimestamp,
		})
	}

	actions = append(actions, Action{
		Kind:   "restore",
		Target: selected.Skill,
		Detail: fmt.Sprintf(
			"restored %s from backup %s (%s); affected projects: %d",
			selected.Skill,
			selected.Timestamp,
			selected.Kind,
			affectedCount,
		),
	})

	for _, prunedDir := range swapRes.PrunedBackups {
		actions = append(actions, Action{
			Kind:   "prune",
			Target: prunedDir,
			Detail: "auto-pruned excess backup " + prunedDir,
		})
	}

	return actions
}

// affectedProjectsStrict returns registered projects referencing skill,
// propagating corrupt or unsupported-version projects.json errors.
func affectedProjectsStrict(homeDir, skill string, cfg *schema.Config) ([]string, error) {
	roots, err := project.ReferencingProjects(homeDir, skill, cfg)
	if err != nil {
		return nil, fmt.Errorf("read registered projects: %w", err)
	}

	if roots == nil {
		return []string{}, nil
	}

	return roots, nil
}

// postRestoreLintWarning runs single-skill lint on the restored skill and
// returns a non-blocking one-line warning when lint errors are found.
func postRestoreLintWarning(
	ctx context.Context,
	homeDir, skill string,
	cfg *schema.Config,
	lf *schema.LockFile,
) string {
	res, err := lint.Run(ctx, lint.Options{
		HomeDir:         homeDir,
		Skills:          []string{skill},
		Config:          cfg,
		LockFile:        lf,
		SingleSkillMode: true,
	})
	if err != nil || res.ErrorCount == 0 {
		return ""
	}

	return fmt.Sprintf(
		"restored skill %q has %d lint error(s); run 'ars lint %s' for details",
		skill,
		res.ErrorCount,
		skill,
	)
}

// linkedTargetWarning inspects a linked skill's external target path and
// returns a non-blocking warning when the target is missing or inaccessible.
func linkedTargetWarning(skill, targetPath string) string {
	_, err := os.Stat(targetPath)
	if err == nil {
		return ""
	}

	if errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf(
			"linked skill %q points to missing path %q; run 'ars doctor' to inspect",
			skill,
			targetPath,
		)
	}

	return fmt.Sprintf(
		"linked skill %q cannot access target path %q: %v; run 'ars doctor' to inspect",
		skill,
		targetPath,
		err,
	)
}
