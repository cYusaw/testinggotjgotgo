// File restore.go implements skill backup diffing and restoration, including
// stage-then-lock verification, pre-restore backup creation, linked-skill
// safety, affected project reporting, and non-blocking post-restore lint checks.

package library

import (
	"ars/internal/fsx"
	"ars/internal/lint"
	"ars/internal/naming"
	"ars/internal/project"
	"ars/internal/schema"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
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

// StoreEntryExists reports whether <homeDir>/store/<skill> currently exists on
// disk (as a directory, symlink, or file). Used before interactive prompts so
// confirmation happens outside the library lock.
func StoreEntryExists(homeDir, skill string) (bool, error) {
	if err := naming.ValidateSkillName(skill); err != nil {
		return false, &InvalidSkillNameError{Name: skill, Err: err}
	}

	storePath := SkillStorePath(homeDir, skill)
	if _, err := os.Lstat(storePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("stat store entry %q: %w", storePath, err)
	}

	return true, nil
}

// Restore previews (--diff / --dry-run) or applies a skill backup restoration.
//
// For --diff, it computes a read-only unified diff (or symlink target summary
// when either side is linked) without prompting or writing to disk. For normal
// restores, it stages backup content under <homeDir>/.staging/<tmp> outside
// the library lock, acquires <homeDir>/.lock, re-verifies preconditions against
// concurrent drift, creates a pre-restore backup when the store entry exists,
// swaps the restored entry into place, commits lock.json, reports affected
// registered projects, and emits a non-blocking lint warning on lint errors.
func Restore(ctx context.Context, opts RestoreOptions) (RestoreResult, error) {
	selected, err := SelectBackup(opts.HomeDir, opts.Skill, opts.BackupSelector)
	if err != nil {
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

	if opts.DryRun {
		return buildRestoreDryRun(opts.HomeDir, selected, preSnap)
	}

	if opts.ConfirmOverwrite != nil {
		if err := opts.ConfirmOverwrite(selected.Skill, preSnap.OnDisk); err != nil {
			return RestoreResult{}, err
		}
	}

	return executeRestore(ctx, opts, selected, preSnap)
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
		return formatLinkedDiffSummary(cur, curIsLinked, selected, bakIsLinked), nil
	}

	backupContentDir := filepath.Join(selected.DirPath, backupContent)
	if _, err := os.Stat(backupContentDir); err != nil {
		return "", fmt.Errorf("backup content directory %q: %w", backupContentDir, err)
	}

	oldDir := SkillStorePath(homeDir, selected.Skill)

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
	curIsLinked bool,
	selected BackupRecord,
	bakIsLinked bool,
) string {
	curDesc := "(absent)"

	if cur.OnDisk {
		if curIsLinked {
			target := cur.LinkTarget
			if target == "" {
				target = cur.LockEntry.Path
			}

			curDesc = "symlink -> " + target
		} else {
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
func buildRestoreDryRun(homeDir string, selected BackupRecord, cur StoreSnapshot) (RestoreResult, error) {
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
		Detail: fmt.Sprintf("would restore %s from backup %s (%s)", selected.Skill, selected.Timestamp, selected.Kind),
	})

	if selected.Kind == schema.KindLinked {
		if _, err := os.Stat(selected.Entry.Path); err != nil {
			warnings = append(warnings, missingLinkedTargetWarning(selected.Skill, selected.Entry.Path))
		}
	}

	affected := affectedProjectsBestEffort(homeDir, selected.Skill)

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

// executeRestore performs the stage-then-lock restoration, pre-restore backup,
// two-step swap, lock commit, affected project count, and post-restore lint.
func executeRestore(
	ctx context.Context,
	opts RestoreOptions,
	selected BackupRecord,
	preSnap StoreSnapshot,
) (RestoreResult, error) {
	stagedSkillDir, cleanupStage, err := stageRestoreContent(opts.HomeDir, selected)
	if err != nil {
		return RestoreResult{}, err
	}

	defer cleanupStage()

	if opts.BeforeLockHook != nil {
		if err := opts.BeforeLockHook(); err != nil {
			return RestoreResult{}, err
		}
	}

	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "restore")
	if err != nil {
		return RestoreResult{}, err
	}

	swapRes, lf, warnings, err := commitRestoreLocked(opts, selected, preSnap, stagedSkillDir)
	unlockErr := lock.Unlock()

	if err != nil {
		return RestoreResult{}, errors.Join(err, unlockErr)
	}

	if unlockErr != nil {
		return RestoreResult{}, fmt.Errorf("release library lock: %w", unlockErr)
	}

	if lintWarn := postRestoreLintWarning(ctx, opts.HomeDir, selected.Skill, lf); lintWarn != "" {
		warnings = append(warnings, lintWarn)
	}

	affected := affectedProjectsBestEffort(opts.HomeDir, selected.Skill)
	actions := buildAppliedRestoreActions(selected, swapRes)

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
func stageRestoreContent(homeDir string, selected BackupRecord) (string, func(), error) {
	noop := func() {}
	if selected.Kind == schema.KindLinked {
		return "", noop, nil
	}

	backupContentDir := filepath.Join(selected.DirPath, backupContent)
	if _, err := os.Stat(backupContentDir); err != nil {
		return "", noop, fmt.Errorf("backup content directory %q: %w", backupContentDir, err)
	}

	stage, err := NewStageDir(homeDir)
	if err != nil {
		return "", noop, err
	}

	stagedSkillDir := filepath.Join(stage.Path, "skill")
	if err := fsx.CopyDirContained(backupContentDir, stagedSkillDir); err != nil {
		_ = stage.Cleanup()

		return "", noop, fmt.Errorf("stage backup content for %q: %w", selected.Skill, err)
	}

	return stagedSkillDir, func() { _ = stage.Cleanup() }, nil
}

// commitRestoreLocked re-verifies preconditions under lock and performs the
// two-step store swap and lock.json commit.
func commitRestoreLocked(
	opts RestoreOptions,
	selected BackupRecord,
	preSnap StoreSnapshot,
	stagedSkillDir string,
) (SwapResult, *schema.LockFile, []string, error) {
	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return SwapResult{}, nil, nil, fmt.Errorf("reload lock.json under lock: %w", err)
	}

	if err := VerifyStoreSnapshot(opts.HomeDir, lf, preSnap); err != nil {
		return SwapResult{}, nil, nil, err
	}

	if _, err := os.Stat(selected.DirPath); err != nil {
		return SwapResult{}, nil, nil, &LockDriftError{
			Skill:  selected.Skill,
			Detail: fmt.Sprintf("backup %s disappeared while waiting for lock", selected.Timestamp),
		}
	}

	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}

	req := SwapRequest{
		HomeDir:    opts.HomeDir,
		Skill:      selected.Skill,
		StagedDir:  stagedSkillDir,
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

	warnings := append([]string{}, swapRes.Warnings...)

	if selected.Kind == schema.KindLinked {
		if _, statErr := os.Stat(selected.Entry.Path); statErr != nil {
			warnings = append(warnings, missingLinkedTargetWarning(selected.Skill, selected.Entry.Path))
		}
	}

	return swapRes, lf, warnings, nil
}

// buildAppliedRestoreActions constructs the Action list for a completed restore.
func buildAppliedRestoreActions(selected BackupRecord, swapRes SwapResult) []Action {
	actions := make([]Action, 0, 2)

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
		Detail: fmt.Sprintf("restored %s from backup %s (%s)", selected.Skill, selected.Timestamp, selected.Kind),
	})

	return actions
}

// affectedProjectsBestEffort returns registered projects referencing skill,
// gracefully falling back to an empty slice if config/projects cannot be read.
func affectedProjectsBestEffort(homeDir, skill string) []string {
	cfg, err := schema.LoadConfig(ConfigFilePath(homeDir))
	if err != nil {
		cfg = schema.NewConfig()
	}

	roots, err := project.ReferencingProjects(homeDir, skill, cfg)
	if err != nil {
		return []string{}
	}

	if roots == nil {
		return []string{}
	}

	return roots
}

// postRestoreLintWarning runs single-skill lint on the restored skill and
// returns a non-blocking one-line warning when lint errors are found.
func postRestoreLintWarning(ctx context.Context, homeDir, skill string, lf *schema.LockFile) string {
	cfg, err := schema.LoadConfig(ConfigFilePath(homeDir))
	if err != nil {
		cfg = schema.NewConfig()
	}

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

// missingLinkedTargetWarning formats the non-blocking warning emitted when a
// restored linked skill points to a path that no longer exists on disk.
func missingLinkedTargetWarning(skill, targetPath string) string {
	return fmt.Sprintf(
		"linked skill %q points to missing path %q; run 'ars doctor' to inspect",
		skill,
		targetPath,
	)
}
