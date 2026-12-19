// Package completion generates static shell completion scripts and provides
// fast, read-only dynamic completion candidates for ars.
package completion

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	// TopicSkills completes installed skill names from lock.json.
	TopicSkills = "skills"

	// TopicProfiles completes profile names from config.json.
	TopicProfiles = "profiles"

	// TopicTargets completes configured project target paths from ars.json.
	TopicTargets = "targets"

	// TopicBackupSkills completes skill names that have saved backups.
	TopicBackupSkills = "backup-skills"
)

// backupDirNameRE matches "<skill>-<YYYYMMDDTHHMMSSZ>[-<N>]" directory names
// under <homeDir>/backups/skills/.
var backupDirNameRE = regexp.MustCompile(`^([a-z0-9]+(?:-[a-z0-9]+)*)-(\d{8}T\d{6}Z(?:-\d+)?)$`)

// CompleteTopic returns sorted, strictly validated completion candidates for
// topic without mutating disk or invoking external commands. Missing/corrupt
// files, unknown topics, or out-of-project target lookups return nil silently.
func CompleteTopic(topic, homeDir, workDir string) []string {
	switch topic {
	case TopicSkills:
		return completeSkills(homeDir)
	case TopicProfiles:
		return completeProfiles(homeDir)
	case TopicTargets:
		return completeTargets(workDir)
	case TopicBackupSkills:
		return completeBackupSkills(homeDir)
	default:
		return nil
	}
}

// completeSkills reads lock.json and returns sorted valid skill names.
func completeSkills(homeDir string) []string {
	if homeDir == "" {
		return nil
	}

	lf, err := schema.LoadLockFile(filepath.Join(homeDir, "lock.json"))
	if err != nil || lf == nil || len(lf.Skills) == 0 {
		return nil
	}

	out := make([]string, 0, len(lf.Skills))
	for name := range lf.Skills {
		if naming.ValidateSkillName(name) == nil {
			out = append(out, name)
		}
	}

	slices.Sort(out)

	return out
}

// completeProfiles reads config.json and returns sorted valid profile names.
func completeProfiles(homeDir string) []string {
	if homeDir == "" {
		return nil
	}

	cfg, err := schema.LoadConfig(filepath.Join(homeDir, "config.json"))
	if err != nil || cfg == nil || len(cfg.Profiles) == 0 {
		return nil
	}

	out := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		if naming.ValidateProfileName(name) == nil {
			out = append(out, name)
		}
	}

	slices.Sort(out)

	return out
}

// completeTargets locates the enclosing project's ars.json and returns sorted
// normalized target paths.
func completeTargets(workDir string) []string {
	root, err := project.FindProjectRoot(workDir)
	if err != nil {
		return nil
	}

	manifest, err := schema.LoadManifest(filepath.Join(root, project.ManifestFilename))
	if err != nil || manifest == nil || len(manifest.Targets) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(manifest.Targets))
	for _, raw := range manifest.Targets {
		norm, normErr := naming.NormalizeTargetPath(raw)
		if normErr != nil {
			continue
		}

		seen[norm] = struct{}{}
	}

	return slices.Sorted(maps.Keys(seen))
}

// completeBackupSkills scans <homeDir>/backups/skills/ for valid backup
// directories without traversing symlinks and returns sorted unique skill names.
func completeBackupSkills(homeDir string) []string {
	if homeDir == "" {
		return nil
	}

	backupsParent := filepath.Join(homeDir, "backups")
	if !isNonSymlinkDir(backupsParent) {
		return nil
	}

	skillsDir := filepath.Join(backupsParent, "skills")
	if !isNonSymlinkDir(skillsDir) {
		return nil
	}

	entries, err := os.ReadDir(skillsDir)
	if err != nil || len(entries) == 0 {
		return nil
	}

	seen := make(map[string]struct{})

	for _, entry := range entries {
		// os.ReadDir does not follow symlinks, so IsDir is false for symlinks.
		if !entry.IsDir() {
			continue
		}

		skill, ok := parseBackupSkillName(entry.Name())
		if !ok {
			continue
		}

		seen[skill] = struct{}{}
	}

	return slices.Sorted(maps.Keys(seen))
}

// parseBackupSkillName extracts and validates the skill name from a backup
// directory entry of the form "<skill>-<YYYYMMDDTHHMMSSZ>[-<N>]".
func parseBackupSkillName(dirName string) (string, bool) {
	matches := backupDirNameRE.FindStringSubmatch(dirName)
	if matches == nil {
		return "", false
	}

	skill := matches[1]
	ts := matches[2]

	if naming.ValidateSkillName(skill) != nil {
		return "", false
	}

	if _, _, err := naming.ParseBackupTimestamp(ts); err != nil {
		return "", false
	}

	return skill, true
}

// isNonSymlinkDir reports whether path exists as a real directory (not a symlink).
func isNonSymlinkDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}

	return info.Mode().IsDir()
}
