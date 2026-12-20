// File paths.go centralizes canonical on-disk layout names and path helpers
// for the ars library home and project roots so packages share one source of
// truth without importing each other solely for filename literals.

package schema

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
)

// On-disk layout directory and file names under ARS_HOME and project roots.
const (
	StoreDirName      = "store"
	StagingDirName    = ".staging"
	BackupsDirName    = "backups"
	SkillsDirName     = "skills"
	LockFilename      = "lock.json"
	ConfigFilename    = "config.json"
	ProjectsFilename  = "projects.json"
	ManifestFilename  = "ars.json"
	LibraryLockName   = ".lock"
	LockEntryFilename = "lock-entry.json"
	BackupContentDir  = "content"
)

// StoreDir returns the library store directory (<homeDir>/store).
func StoreDir(homeDir string) string {
	return filepath.Join(homeDir, StoreDirName)
}

// SkillStorePath returns the store path for a single skill (<homeDir>/store/<skill>).
func SkillStorePath(homeDir, skill string) string {
	return filepath.Join(homeDir, StoreDirName, skill)
}

// LockFilePath returns the path to the library lockfile (<homeDir>/lock.json).
func LockFilePath(homeDir string) string {
	return filepath.Join(homeDir, LockFilename)
}

// ConfigFilePath returns the path to the global config file (<homeDir>/config.json).
func ConfigFilePath(homeDir string) string {
	return filepath.Join(homeDir, ConfigFilename)
}

// ProjectsFilePath returns the path to the project registry (<homeDir>/projects.json).
func ProjectsFilePath(homeDir string) string {
	return filepath.Join(homeDir, ProjectsFilename)
}

// LibraryLockPath returns the path to the global library advisory lock (<homeDir>/.lock).
func LibraryLockPath(homeDir string) string {
	return filepath.Join(homeDir, LibraryLockName)
}

// StagingRootDir returns the parent directory for active staging directories (<homeDir>/.staging).
func StagingRootDir(homeDir string) string {
	return filepath.Join(homeDir, StagingDirName)
}

// SkillBackupsDir returns the skill backup directory (<homeDir>/backups/skills).
func SkillBackupsDir(homeDir string) string {
	return filepath.Join(homeDir, BackupsDirName, SkillsDirName)
}

// CanonicalRoot returns the cleaned, absolute path to dir with symlinks
// resolved along the longest existing ancestor and any missing trailing
// components preserved verbatim.
func CanonicalRoot(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("canonical root: directory must not be empty")
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path %q: %w", dir, err)
	}

	return canonicalizeWithAncestors(filepath.Clean(absDir)), nil
}

// CanonicalStoreDir returns the canonicalized absolute path to
// <homeDir>/store without dereferencing individual skill entries.
func CanonicalStoreDir(homeDir string) (string, error) {
	return CanonicalRoot(StoreDir(homeDir))
}

// canonicalizeWithAncestors resolves symlinks along the longest existing
// ancestor of absPath and re-appends missing trailing components.
func canonicalizeWithAncestors(absPath string) string {
	cur := filepath.Clean(absPath)

	var tail []string

	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			out := filepath.Clean(resolved)
			for _, part := range slices.Backward(tail) {
				out = filepath.Join(out, part)
			}

			return filepath.Clean(out)
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(absPath)
		}

		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}
