// File staging.go implements the stage-then-lock coordinator: per-operation
// staging directories guarded by sibling advisory locks, library lock
// acquisition, and post-lock precondition verification for concurrent drift.

package library

import (
	"errors"
	"fmt"
	"os"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	libraryDirPerm = 0o700
	stagingPrefix  = "stage-"
)

// StageDir represents a temporary per-operation staging directory under
// <homeDir>/.staging/<tmp> guarded by a sibling advisory lock file
// <homeDir>/.staging/<tmp>.lock so concurrent doctor --fix runs skip it.
type StageDir struct {
	Path     string
	lockPath string
	lock     *fsx.Lock
	cleaned  bool
}

// NewStageDir creates a unique staging directory on the same filesystem as the
// library store and acquires its sibling advisory lock. Callers must defer
// Cleanup to remove any leftover files and release the staging lock.
func NewStageDir(homeDir string) (*StageDir, error) {
	if err := ensureSubdirNoSymlinks(homeDir, stagingDirName); err != nil {
		return nil, err
	}

	root := StagingRootDir(homeDir)

	dir, err := os.MkdirTemp(root, stagingPrefix+"*")
	if err != nil {
		return nil, fmt.Errorf("create staging directory under %q: %w", root, err)
	}

	lockPath := dir + ".lock"

	lock, acquired, err := fsx.TryLock(lockPath)
	if err != nil {
		_ = os.RemoveAll(dir)

		return nil, fmt.Errorf("lock staging directory %q: %w", dir, err)
	}

	if !acquired {
		_ = os.RemoveAll(dir)

		return nil, fmt.Errorf("staging lock %q is unexpectedly busy", lockPath)
	}

	return &StageDir{
		Path:     dir,
		lockPath: lockPath,
		lock:     lock,
	}, nil
}

// LockPath returns the path to the sibling advisory lock file guarding this
// staging directory.
func (s *StageDir) LockPath() string {
	if s == nil {
		return ""
	}

	return s.lockPath
}

// Cleanup removes the staging directory (if still present), releases its
// advisory lock, and removes the sibling lock file. It is idempotent and
// nil-safe.
func (s *StageDir) Cleanup() error {
	if s == nil || s.cleaned {
		return nil
	}

	s.cleaned = true

	var errs []error

	if s.Path != "" {
		if err := os.RemoveAll(s.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove staging dir %q: %w", s.Path, err))
		}
	}

	if s.lock != nil {
		if err := s.lock.Unlock(); err != nil {
			errs = append(errs, fmt.Errorf("unlock staging dir %q: %w", s.lockPath, err))
		}

		s.lock = nil
	}

	if s.lockPath != "" {
		if err := os.Remove(s.lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove staging lock %q: %w", s.lockPath, err))
		}
	}

	return errors.Join(errs...)
}

// StoreSnapshot captures pre-lock lockfile and filesystem state for a single
// skill so post-lock verification can detect concurrent drift.
type StoreSnapshot struct {
	Skill         string
	InLock        bool
	LockEntry     schema.LockEntry
	OnDisk        bool
	IsDir         bool
	IsSymlink     bool
	LinkTarget    string
	DiskHash      string
	CheckDiskHash bool
}

// CaptureStoreSnapshot inspects lock.json and <homeDir>/store/<skill> outside
// the library lock to build a baseline for post-lock drift verification.
func CaptureStoreSnapshot(homeDir, skill string, lf *schema.LockFile, hashDisk bool) (StoreSnapshot, error) {
	if err := naming.ValidateSkillName(skill); err != nil {
		return StoreSnapshot{}, &InvalidSkillNameError{Name: skill, Err: err}
	}

	snap := StoreSnapshot{
		Skill:         skill,
		CheckDiskHash: hashDisk,
	}

	if lf != nil {
		if entry, ok := lf.Skills[skill]; ok {
			snap.InLock = true
			snap.LockEntry = entry
		}
	}

	if err := verifySubdirNoSymlinks(homeDir, storeDirName); err != nil {
		return StoreSnapshot{}, err
	}

	storePath := SkillStorePath(homeDir, skill)

	info, err := os.Lstat(storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return snap, nil
		}

		return StoreSnapshot{}, fmt.Errorf("stat store entry %q: %w", storePath, err)
	}

	snap.OnDisk = true
	snap.IsDir = info.IsDir()
	snap.IsSymlink = info.Mode()&os.ModeSymlink != 0

	if snap.IsSymlink {
		target, readErr := os.Readlink(storePath)
		if readErr != nil {
			return StoreSnapshot{}, fmt.Errorf("read store symlink %q: %w", storePath, readErr)
		}

		snap.LinkTarget = target

		return snap, nil
	}

	if hashDisk && info.IsDir() {
		h, hashErr := fsx.HashSkillDir(storePath)
		if hashErr != nil {
			return StoreSnapshot{}, fmt.Errorf("hash store directory %q: %w", storePath, hashErr)
		}

		snap.DiskHash = h
	}

	return snap, nil
}

// VerifyStoreSnapshot re-checks lockfile and store state under the library lock
// against a pre-lock StoreSnapshot, returning *LockDriftError if concurrent
// modifications occurred.
func VerifyStoreSnapshot(homeDir string, lf *schema.LockFile, expected StoreSnapshot) error {
	current, err := CaptureStoreSnapshot(homeDir, expected.Skill, lf, expected.CheckDiskHash)
	if err != nil {
		return err
	}

	if current.InLock != expected.InLock {
		return &LockDriftError{
			Skill:  expected.Skill,
			Detail: "lock.json presence changed while waiting for lock",
		}
	}

	if expected.InLock && !expected.LockEntry.Equal(current.LockEntry) {
		return &LockDriftError{
			Skill:  expected.Skill,
			Detail: "lock.json entry changed while waiting for lock",
		}
	}

	diskStateChanged := current.OnDisk != expected.OnDisk ||
		current.IsDir != expected.IsDir ||
		current.IsSymlink != expected.IsSymlink
	if diskStateChanged {
		return &LockDriftError{
			Skill:  expected.Skill,
			Detail: "store entry changed on disk while waiting for lock",
		}
	}

	if expected.IsSymlink && current.LinkTarget != expected.LinkTarget {
		return &LockDriftError{
			Skill:  expected.Skill,
			Detail: "store symlink target changed while waiting for lock",
		}
	}

	if expected.CheckDiskHash && current.DiskHash != expected.DiskHash {
		return &LockDriftError{
			Skill:  expected.Skill,
			Detail: "store content hash changed on disk while waiting for lock",
		}
	}

	return nil
}

// RemoveOrphanedStaging acquires the per-staging lock non-blockingly, removes
// the staging directory, and unlinks the lock file while still holding the
// lock to avoid an unlock-then-unlink race.
func RemoveOrphanedStaging(stagingPath, lockPath string) (bool, string, error) {
	lk, acquired, err := fsx.TryLock(lockPath)
	if err != nil {
		return false, "", fmt.Errorf("lock staging directory %s: %w", stagingPath, err)
	}

	if !acquired {
		return false, fmt.Sprintf("skipped active staging directory %s (lock held)", stagingPath), nil
	}

	if removeErr := os.RemoveAll(stagingPath); removeErr != nil {
		_ = lk.Unlock()

		return false, "", fmt.Errorf("remove orphaned staging directory %s: %w", stagingPath, removeErr)
	}

	// Unlink the lock file while still holding the advisory lock on Unix to
	// avoid an unlock-then-unlink race; retry after Unlock on Windows where
	// open handles block deletion.
	lockRemoveErr := os.Remove(lockPath)
	unlockErr := lk.Unlock()

	if lockRemoveErr != nil && !errors.Is(lockRemoveErr, os.ErrNotExist) {
		lockRemoveErr = os.Remove(lockPath)
	}

	if lockRemoveErr != nil && !errors.Is(lockRemoveErr, os.ErrNotExist) {
		return false, "", fmt.Errorf("remove staging lock %s: %w", lockPath, lockRemoveErr)
	}

	if unlockErr != nil {
		return false, "", fmt.Errorf("unlock staging lock %s: %w", lockPath, unlockErr)
	}

	return true, "removed orphaned staging directory " + stagingPath, nil
}
