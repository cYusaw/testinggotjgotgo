// File swap.go implements the two-step same-filesystem store swap with
// automatic rollback and retention pruning.

package library

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

// SwapRequest describes a store replacement to execute while holding the
// library advisory lock.
type SwapRequest struct {
	HomeDir       string
	Skill         string
	StagedDir     string
	LinkTarget    string
	TargetKind    schema.SkillKind
	BackupReason  schema.BackupReason
	ExistingEntry *schema.LockEntry
	NewEntry      schema.LockEntry
	Now           time.Time
}

// DeferredCleanup holds temporary swap-aside and excess backup directory paths
// whose recursive removal is deferred until after the caller releases the
// library advisory lock.
type DeferredCleanup struct {
	tempAsidePath string
	pruneSkill    string
	prunePaths    []string
}

// Cleanup removes any deferred temporary swap-aside directory and excess
// backup directories. Callers must invoke Cleanup after releasing ~/.ars/.lock.
// Non-fatal backup removal errors are returned as warning strings.
func (d DeferredCleanup) Cleanup() []string {
	if d.tempAsidePath != "" {
		_ = os.RemoveAll(d.tempAsidePath)
	}

	if len(d.prunePaths) == 0 {
		return nil
	}

	var warnings []string

	for _, dirPath := range d.prunePaths {
		if err := os.RemoveAll(dirPath); err != nil {
			warnings = append(
				warnings,
				fmt.Sprintf("auto-prune backups for %q failed: remove backup %q: %v", d.pruneSkill, dirPath, err),
			)

			break
		}
	}

	return warnings
}

// CleanupDeferred runs Cleanup on every entry in cleanups and returns any
// non-fatal warning strings. Callers must invoke it after releasing ~/.ars/.lock.
func CleanupDeferred(cleanups []DeferredCleanup) []string {
	var warnings []string

	for _, d := range cleanups {
		warnings = append(warnings, d.Cleanup()...)
	}

	return warnings
}

// SwapResult reports the backup created, any excess backups scheduled for
// pruning, and deferred filesystem cleanup to run after releasing the lock.
type SwapResult struct {
	BackupDir       string
	BackupTimestamp string
	PrunedBackups   []string
	Warnings        []string
	Deferred        DeferredCleanup
}

// vacatedStore records how an existing store entry was moved aside in step 1 so
// rollback can restore it cleanly if step 2 or lock.json commit fails.
type vacatedStore struct {
	existed       bool
	wasSymlink    bool
	oldLinkTarget string
	movedTo       string
	tempAside     bool
	backupDir     string
	backupTS      string
}

// SwapStoreEntry performs a two-step same-filesystem replacement of
// <homeDir>/store/<skill> and commits the updated lock.json entry.
//
// The caller MUST hold the library advisory lock (<homeDir>/.lock) and have
// already verified pre-lock preconditions via VerifyStoreSnapshot.
//
// Step 1 moves any existing regular store directory into its backup content/
// path via os.Rename, or unlinks an existing store symlink via fsx.UnlinkOnly
// (never touching or copying the external target). Step 2 renames StagedDir
// into place (or creates a symlink to LinkTarget when TargetKind is linked).
// Any error in step 2 or lock.json commit rolls back prior steps.
func SwapStoreEntry(req SwapRequest, lf *schema.LockFile) (SwapResult, error) {
	if err := prepareSwap(req, lf); err != nil {
		return SwapResult{}, err
	}

	now := req.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	storePath := SkillStorePath(req.HomeDir, req.Skill)

	vacated, err := vacateExistingStore(req, storePath, now)
	if err != nil {
		return SwapResult{}, err
	}

	if err := installNewStore(req, storePath); err != nil {
		rbErr := rollbackVacated(storePath, vacated)

		return SwapResult{}, errors.Join(err, rbErr)
	}

	prevEntry, hadPrev := lf.Skills[req.Skill]
	lf.Skills[req.Skill] = req.NewEntry

	if err := schema.SaveLockFile(LockFilePath(req.HomeDir), lf); err != nil {
		if hadPrev {
			lf.Skills[req.Skill] = prevEntry
		} else {
			delete(lf.Skills, req.Skill)
		}

		rbErr := rollbackInstalledAndVacated(req, storePath, vacated)

		return SwapResult{}, errors.Join(fmt.Errorf("commit lock.json: %w", err), rbErr)
	}

	res := SwapResult{
		BackupDir:       vacated.backupDir,
		BackupTimestamp: vacated.backupTS,
	}

	if vacated.tempAside && vacated.movedTo != "" {
		res.Deferred.tempAsidePath = vacated.movedTo
	}

	if vacated.backupDir != "" {
		victims, pruneErr := planSkillBackupPrune(req.HomeDir, req.Skill, DefaultBackupRetention, vacated.backupDir)
		if pruneErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("auto-prune backups for %q failed: %v", req.Skill, pruneErr))
		} else if len(victims) > 0 {
			res.Deferred.pruneSkill = req.Skill
			res.Deferred.prunePaths = make([]string, 0, len(victims))
			res.PrunedBackups = make([]string, 0, len(victims))

			for _, v := range victims {
				res.Deferred.prunePaths = append(res.Deferred.prunePaths, v.DirPath)
				res.PrunedBackups = append(res.PrunedBackups, v.DirName)
			}
		}
	}

	return res, nil
}

// prepareSwap validates swap preconditions, ensures the store directory exists,
// and checks symlink capability before vacating an existing store entry.
func prepareSwap(req SwapRequest, lf *schema.LockFile) error {
	if lf == nil {
		return errors.New("lockfile must not be nil")
	}

	if err := validateSwapRequest(req); err != nil {
		return err
	}

	if lf.Skills == nil {
		lf.Skills = make(map[string]schema.LockEntry)
	}

	if err := ensureSubdirNoSymlinks(req.HomeDir, storeDirName); err != nil {
		return err
	}

	if req.TargetKind == schema.KindLinked {
		if err := fsx.CheckSymlinkCapability(StoreDir(req.HomeDir)); err != nil {
			return err
		}
	}

	return nil
}

// validateSwapRequest performs pure non-I/O validation of SwapRequest fields
// before any filesystem directories are created.
func validateSwapRequest(req SwapRequest) error {
	if req.HomeDir == "" {
		return errors.New("library home directory must not be empty")
	}

	if err := naming.ValidateSkillName(req.Skill); err != nil {
		return &InvalidSkillNameError{Name: req.Skill, Err: err}
	}

	if !schema.IsValidSkillKind(req.NewEntry.Kind) {
		return fmt.Errorf("invalid target skill kind %q for %q", req.NewEntry.Kind, req.Skill)
	}

	if req.TargetKind != req.NewEntry.Kind {
		return fmt.Errorf("target kind %q does not match lock entry kind %q for %q", req.TargetKind, req.NewEntry.Kind, req.Skill)
	}

	if req.TargetKind == schema.KindLinked {
		if req.LinkTarget == "" || !filepath.IsAbs(req.LinkTarget) {
			return fmt.Errorf("linked target path %q for %q must be an absolute path", req.LinkTarget, req.Skill)
		}

		if req.LinkTarget != req.NewEntry.Path {
			return fmt.Errorf("linked target path %q does not match lock entry path %q for %q", req.LinkTarget, req.NewEntry.Path, req.Skill)
		}

		return nil
	}

	if req.StagedDir == "" {
		return fmt.Errorf("staged directory for %q must not be empty", req.Skill)
	}

	return nil
}

// vacateExistingStore executes step 1 of the store swap: backing up and
// vacating any existing store entry without modifying external symlink targets.
func vacateExistingStore(req SwapRequest, storePath string, now time.Time) (vacatedStore, error) {
	info, err := os.Lstat(storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return vacatedStore{}, nil
		}

		return vacatedStore{}, fmt.Errorf("stat existing store entry %q: %w", storePath, err)
	}

	state := vacatedStore{
		existed:    true,
		wasSymlink: info.Mode()&os.ModeSymlink != 0,
	}

	if !state.wasSymlink && !info.IsDir() {
		return vacatedStore{}, fmt.Errorf(
			"store entry %q is neither a directory nor a symlink (mode %v); run 'ars doctor' to inspect",
			storePath,
			info.Mode(),
		)
	}

	if state.wasSymlink {
		target, readErr := os.Readlink(storePath)
		if readErr != nil {
			return vacatedStore{}, fmt.Errorf("read existing store symlink %q: %w", storePath, readErr)
		}

		state.oldLinkTarget = target
	}

	if req.BackupReason != "" {
		return backupAndVacate(req, storePath, state, now)
	}

	if state.wasSymlink {
		if err := fsx.UnlinkOnly(storePath); err != nil {
			return vacatedStore{}, fmt.Errorf("unlink existing store symlink %q: %w", storePath, err)
		}

		return state, nil
	}

	asideDir, err := os.MkdirTemp(StoreDir(req.HomeDir), ".swap-aside-*")
	if err != nil {
		return vacatedStore{}, fmt.Errorf("create swap-aside dir: %w", err)
	}

	// Remove the empty placeholder so os.Rename can atomically move storePath there.
	if err := os.Remove(asideDir); err != nil {
		return vacatedStore{}, fmt.Errorf("prepare swap-aside path: %w", err)
	}

	if err := os.Rename(storePath, asideDir); err != nil {
		return vacatedStore{}, fmt.Errorf("move existing store dir aside: %w", err)
	}

	state.movedTo = asideDir
	state.tempAside = true

	return state, nil
}

// backupAndVacate creates the backup directory, writes lock-entry.json, and
// moves a regular directory into backup content/ or unlinks a linked symlink.
func backupAndVacate(req SwapRequest, storePath string, state vacatedStore, now time.Time) (vacatedStore, error) {
	backupDir, ts, err := AllocateBackupDir(req.HomeDir, req.Skill, now)
	if err != nil {
		return vacatedStore{}, err
	}

	entry, err := resolveBackupLockEntry(req, storePath, state, now)
	if err != nil {
		_ = os.RemoveAll(backupDir)

		return vacatedStore{}, err
	}

	be := &schema.BackupEntry{
		SchemaVersion: schema.CurrentSchemaVersion,
		Skill:         req.Skill,
		Reason:        req.BackupReason,
		BackedUpAt:    now.UTC().Format(time.RFC3339),
		Entry:         entry,
	}

	if err := schema.SaveBackupEntry(filepath.Join(backupDir, lockEntryName), req.HomeDir, be); err != nil {
		_ = os.RemoveAll(backupDir)

		return vacatedStore{}, fmt.Errorf("write backup lock-entry.json: %w", err)
	}

	state.backupDir = backupDir
	state.backupTS = ts

	if state.wasSymlink {
		// Linked backups intentionally omit content/ and only unlink the store symlink.
		if err := fsx.UnlinkOnly(storePath); err != nil {
			_ = os.RemoveAll(backupDir)

			return vacatedStore{}, fmt.Errorf("unlink existing store symlink %q: %w", storePath, err)
		}

		return state, nil
	}

	contentDst := filepath.Join(backupDir, backupContent)
	if err := os.Rename(storePath, contentDst); err != nil {
		_ = os.RemoveAll(backupDir)

		return vacatedStore{}, fmt.Errorf("move store dir %q to backup %q: %w", storePath, contentDst, err)
	}

	state.movedTo = contentDst

	return state, nil
}

// resolveBackupLockEntry chooses the LockEntry to record in lock-entry.json,
// reconciling on-disk symlink state against lock.json so the resulting backup
// is always self-consistent and restorable.
func resolveBackupLockEntry(req SwapRequest, storePath string, state vacatedStore, now time.Time) (schema.LockEntry, error) {
	ts := now.UTC().Format(time.RFC3339)

	if state.wasSymlink {
		if req.ExistingEntry != nil && req.ExistingEntry.Kind == schema.KindLinked {
			entry := *req.ExistingEntry
			entry.Path = state.oldLinkTarget
			entry.InstalledAt = cmp.Or(entry.InstalledAt, ts)

			return entry, nil
		}

		installedAt := ts
		if req.ExistingEntry != nil {
			installedAt = cmp.Or(req.ExistingEntry.InstalledAt, ts)
		}

		return schema.LockEntry{
			Kind:        schema.KindLinked,
			Path:        state.oldLinkTarget,
			InstalledAt: installedAt,
		}, nil
	}

	hasValidCopyEntry := req.ExistingEntry != nil &&
		schema.IsValidSkillKind(req.ExistingEntry.Kind) &&
		req.ExistingEntry.Kind != schema.KindLinked
	if hasValidCopyEntry {
		return *req.ExistingEntry, nil
	}

	contentHash, err := fsx.HashSkillDir(storePath)
	if err != nil {
		return schema.LockEntry{}, fmt.Errorf("hash store directory %q for backup: %w", storePath, err)
	}

	return schema.LockEntry{
		Kind:        schema.KindLocal,
		ContentHash: contentHash,
		InstalledAt: ts,
		UpdatedAt:   ts,
	}, nil
}

// installNewStore executes step 2 of the store swap.
func installNewStore(req SwapRequest, storePath string) error {
	if req.TargetKind == schema.KindLinked {
		if req.LinkTarget == "" {
			return fmt.Errorf("linked target path for %q must not be empty", req.Skill)
		}

		if err := os.Symlink(req.LinkTarget, storePath); err != nil {
			return fmt.Errorf("create store symlink %q -> %q: %w", storePath, req.LinkTarget, err)
		}

		return nil
	}

	if req.StagedDir == "" {
		return fmt.Errorf("staged directory for %q must not be empty", req.Skill)
	}

	if err := os.Rename(req.StagedDir, storePath); err != nil {
		return fmt.Errorf("move staged dir %q to store %q: %w", req.StagedDir, storePath, err)
	}

	return nil
}

// rollbackVacated restores the store entry vacated in step 1 and cleans up the
// unused backup directory.
func rollbackVacated(storePath string, state vacatedStore) error {
	if !state.existed {
		return nil
	}

	var errs []error

	if state.wasSymlink {
		if err := os.Symlink(state.oldLinkTarget, storePath); err != nil {
			errs = append(errs, fmt.Errorf("rollback symlink %q -> %q: %w", storePath, state.oldLinkTarget, err))
		}
	} else if state.movedTo != "" {
		if err := os.Rename(state.movedTo, storePath); err != nil {
			errs = append(errs, fmt.Errorf("rollback store dir %q -> %q: %w", state.movedTo, storePath, err))
		}
	}

	if state.backupDir != "" && len(errs) == 0 {
		if err := os.RemoveAll(state.backupDir); err != nil {
			errs = append(errs, fmt.Errorf("cleanup rolled-back backup %q: %w", state.backupDir, err))
		}
	}

	return errors.Join(errs...)
}

// rollbackInstalledAndVacated reverses both step 2 and step 1 if lock.json
// commit fails after the store swap succeeded.
func rollbackInstalledAndVacated(req SwapRequest, storePath string, state vacatedStore) error {
	var errs []error

	if req.TargetKind == schema.KindLinked {
		if err := fsx.UnlinkOnly(storePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("rollback installed symlink %q: %w", storePath, err))
		}
	} else if req.StagedDir != "" {
		if err := os.Rename(storePath, req.StagedDir); err != nil {
			errs = append(errs, fmt.Errorf("rollback installed store dir %q: %w", storePath, err))
		}
	}

	if len(errs) == 0 {
		if rbErr := rollbackVacated(storePath, state); rbErr != nil {
			errs = append(errs, rbErr)
		}
	}

	return errors.Join(errs...)
}
