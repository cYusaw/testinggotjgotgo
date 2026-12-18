// Package library implements the core ars skill library coordinator, including
// stage-then-lock store swaps with rollback, skill backup retention and
// pruning, and backup inspection and restoration.
package library

import "path/filepath"

const (
	storeDirName    = "store"
	stagingDirName  = ".staging"
	backupsDirName  = "backups"
	skillsDirName   = "skills"
	lockFilename    = "lock.json"
	configFilename  = "config.json"
	libraryLockName = ".lock"
	lockEntryName   = "lock-entry.json"
	backupContent   = "content"
)

// StoreDir returns the library store directory (<homeDir>/store).
func StoreDir(homeDir string) string {
	return filepath.Join(homeDir, storeDirName)
}

// SkillStorePath returns the store path for a single skill (<homeDir>/store/<skill>).
func SkillStorePath(homeDir, skill string) string {
	return filepath.Join(homeDir, storeDirName, skill)
}

// LockFilePath returns the path to the library lockfile (<homeDir>/lock.json).
func LockFilePath(homeDir string) string {
	return filepath.Join(homeDir, lockFilename)
}

// ConfigFilePath returns the path to the global config file (<homeDir>/config.json).
func ConfigFilePath(homeDir string) string {
	return filepath.Join(homeDir, configFilename)
}

// LockPath returns the path to the global library advisory lock (<homeDir>/.lock).
func LockPath(homeDir string) string {
	return filepath.Join(homeDir, libraryLockName)
}

// StagingRootDir returns the parent directory for active staging directories (<homeDir>/.staging).
func StagingRootDir(homeDir string) string {
	return filepath.Join(homeDir, stagingDirName)
}

// SkillBackupsDir returns the skill backup directory (<homeDir>/backups/skills).
// Migration backups live separately under <homeDir>/backups/migrations and are
// never accessed through this path.
func SkillBackupsDir(homeDir string) string {
	return filepath.Join(homeDir, backupsDirName, skillsDirName)
}
