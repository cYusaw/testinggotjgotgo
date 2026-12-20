// Package library implements the core ars skill library coordinator, including
// stage-then-lock store swaps with rollback, skill backup retention and
// pruning, and backup inspection and restoration.
package library

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/not-lucky/ars/internal/schema"
)

const (
	storeDirName    = schema.StoreDirName
	stagingDirName  = schema.StagingDirName
	backupsDirName  = schema.BackupsDirName
	skillsDirName   = schema.SkillsDirName
	lockFilename    = schema.LockFilename
	configFilename  = schema.ConfigFilename
	libraryLockName = schema.LibraryLockName
	lockEntryName   = schema.LockEntryFilename
	backupContent   = schema.BackupContentDir
)

// StoreDir returns the library store directory (<homeDir>/store).
func StoreDir(homeDir string) string {
	return schema.StoreDir(homeDir)
}

// SkillStorePath returns the store path for a single skill (<homeDir>/store/<skill>).
func SkillStorePath(homeDir, skill string) string {
	return schema.SkillStorePath(homeDir, skill)
}

// LockFilePath returns the path to the library lockfile (<homeDir>/lock.json).
func LockFilePath(homeDir string) string {
	return schema.LockFilePath(homeDir)
}

// ConfigFilePath returns the path to the global config file (<homeDir>/config.json).
func ConfigFilePath(homeDir string) string {
	return schema.ConfigFilePath(homeDir)
}

// LockPath returns the path to the global library advisory lock (<homeDir>/.lock).
func LockPath(homeDir string) string {
	return schema.LibraryLockPath(homeDir)
}

// StagingRootDir returns the parent directory for active staging directories (<homeDir>/.staging).
func StagingRootDir(homeDir string) string {
	return schema.StagingRootDir(homeDir)
}

// SkillBackupsDir returns the skill backup directory (<homeDir>/backups/skills).
// Migration backups live separately under <homeDir>/backups/migrations and are
// never accessed through this path.
func SkillBackupsDir(homeDir string) string {
	return schema.SkillBackupsDir(homeDir)
}

// verifySubdirNoSymlinks checks each existing path component under baseDir via
// Lstat and rejects any symlink or non-directory component so operations cannot
// escape baseDir through symlinked ancestor directories.
func verifySubdirNoSymlinks(baseDir string, components ...string) error {
	cur := baseDir
	for _, comp := range components {
		cur = filepath.Join(cur, comp)

		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}

			return fmt.Errorf("stat directory %q: %w", cur, err)
		}

		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("library directory %q must be a real directory (not a symlink)", cur)
		}
	}

	return nil
}

// ensureSubdirNoSymlinks creates baseDir and each relative directory component
// if missing while verifying via Lstat that no existing component is a symlink
// or non-directory.
func ensureSubdirNoSymlinks(baseDir string, components ...string) error {
	if err := os.MkdirAll(baseDir, libraryDirPerm); err != nil {
		return fmt.Errorf("create library home %q: %w", baseDir, err)
	}

	cur := baseDir
	for _, comp := range components {
		cur = filepath.Join(cur, comp)
		if err := ensureSingleDirNoSymlink(cur); err != nil {
			return err
		}
	}

	return nil
}

// ensureSingleDirNoSymlink creates dir if missing and verifies via Lstat that
// any existing path is a real directory rather than a symlink.
func ensureSingleDirNoSymlink(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		mkErr := os.Mkdir(dir, libraryDirPerm)
		if mkErr == nil {
			return nil
		}

		if !errors.Is(mkErr, os.ErrExist) {
			return fmt.Errorf("create directory %q: %w", dir, mkErr)
		}

		info, err = os.Lstat(dir)
	}

	if err != nil {
		return fmt.Errorf("stat directory %q: %w", dir, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("library directory %q must be a real directory (not a symlink)", dir)
	}

	return nil
}
