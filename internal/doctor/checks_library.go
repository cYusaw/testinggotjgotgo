// File checks_library.go implements library-wide and registry health checks
// that run both inside and outside initialized projects.

package doctor

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// runLibraryChecks executes all library-level and registry-level health checks.
func runLibraryChecks(ctx context.Context, st *runState) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	storeEntries, err := readStoreEntries(st.storeDir)
	if err != nil {
		return err
	}

	if err := checkBrokenLinkedSkills(st, storeEntries); err != nil {
		return err
	}

	checkLockStoreMismatch(st, storeEntries)

	if err := checkLocallyEditedGitSkills(ctx, st, storeEntries); err != nil {
		return err
	}

	if err := checkOrphanedStaging(st); err != nil {
		return err
	}

	checkRegisteredProjects(st)

	return checkUnattachedProfileSkills(st)
}

// readStoreEntries returns a map of non-hidden entry names in storeDir to
// their os.DirEntry metadata. A missing store directory yields an empty map.
func readStoreEntries(storeDir string) (map[string]os.DirEntry, error) {
	entries, err := os.ReadDir(storeDir)
	if err != nil {
		if isNotExist(err) {
			return map[string]os.DirEntry{}, nil
		}

		return nil, fmt.Errorf("read store directory %s: %w", storeDir, err)
	}

	out := make(map[string]os.DirEntry, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}

		out[name] = entry
	}

	return out, nil
}

// checkBrokenLinkedSkills detects linked skills in the store whose external
// directory no longer exists.
func checkBrokenLinkedSkills(st *runState, storeEntries map[string]os.DirEntry) error {
	if st.isIgnored(CheckBrokenLinkedSkill) {
		return nil
	}

	for _, name := range slices.Sorted(maps.Keys(storeEntries)) {
		entry, ok := st.lockFile.Skills[name]
		if !ok || entry.Kind != schema.KindLinked {
			continue
		}

		storePath := filepath.Join(st.storeDir, name)

		info, err := os.Lstat(storePath)
		if err != nil {
			if isNotExist(err) {
				continue
			}

			return fmt.Errorf("lstat store entry %s: %w", storePath, err)
		}

		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}

		targetInfo, statErr := os.Stat(storePath)
		if statErr == nil && targetInfo.IsDir() {
			continue
		}

		if statErr != nil && !isNotExist(statErr) {
			return fmt.Errorf("stat linked skill %s: %w", storePath, statErr)
		}

		target, _ := os.Readlink(storePath)
		msg := formatBrokenLinkedMessage(name, target, statErr == nil)

		st.addFinding(CheckFinding{
			Check:    CheckBrokenLinkedSkill,
			Severity: SeverityError,
			Message:  msg,
			Hint:     fmt.Sprintf("Run 'ars remove %s' or restore the external directory.", name),
		}, nil)
	}

	return nil
}

// formatBrokenLinkedMessage formats a clear diagnostic for a broken linked skill.
func formatBrokenLinkedMessage(name, target string, targetExistsNonDir bool) string {
	if targetExistsNonDir {
		if target != "" {
			return fmt.Sprintf("linked skill %q points to non-directory %s", name, target)
		}

		return fmt.Sprintf("linked skill %q does not point to a directory", name)
	}

	if target != "" {
		return fmt.Sprintf("linked skill %q points to missing directory %s", name, target)
	}

	return fmt.Sprintf("linked skill %q points to a missing directory", name)
}

// checkLockStoreMismatch detects lockfile entries missing from the store and
// store entries missing from lock.json.
func checkLockStoreMismatch(st *runState, storeEntries map[string]os.DirEntry) {
	if st.isIgnored(CheckLockStoreMismatch) {
		return
	}

	for _, name := range slices.Sorted(maps.Keys(st.lockFile.Skills)) {
		if _, ok := storeEntries[name]; ok {
			continue
		}

		st.addFinding(CheckFinding{
			Check:    CheckLockStoreMismatch,
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("skill %q is recorded in lock.json but missing from %s", name, st.storeDir),
			Hint:     fmt.Sprintf("Run 'ars remove %s' to clear the stale lock entry or reinstall with 'ars add'.", name),
		}, nil)
	}

	for _, name := range slices.Sorted(maps.Keys(storeEntries)) {
		if _, ok := st.lockFile.Skills[name]; ok {
			continue
		}

		storePath := filepath.Join(st.storeDir, name)
		st.addFinding(CheckFinding{
			Check:    CheckLockStoreMismatch,
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("store entry %q has no corresponding entry in lock.json", name),
			Hint:     fmt.Sprintf("Run 'ars import %s' to register it or remove %s manually.", storePath, storePath),
		}, nil)
	}
}

// checkLocallyEditedGitSkills compares each git-installed skill's on-disk
// content hash against lock.json to detect local edits.
func checkLocallyEditedGitSkills(ctx context.Context, st *runState, storeEntries map[string]os.DirEntry) error {
	if st.isIgnored(CheckLocallyEditedGitSkill) {
		return nil
	}

	for _, name := range slices.Sorted(maps.Keys(st.lockFile.Skills)) {
		if err := ctx.Err(); err != nil {
			return err
		}

		entry := st.lockFile.Skills[name]
		if entry.Kind != schema.KindGit || entry.ContentHash == "" {
			continue
		}

		if _, ok := storeEntries[name]; !ok {
			continue
		}

		storePath := filepath.Join(st.storeDir, name)

		info, err := os.Lstat(storePath)
		if err != nil {
			if isNotExist(err) {
				continue
			}

			return fmt.Errorf("lstat git skill %s: %w", storePath, err)
		}

		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}

		actualHash, err := fsx.HashSkillDir(storePath)
		if err != nil {
			return fmt.Errorf("hash git skill %q: %w", name, err)
		}

		if actualHash != entry.ContentHash {
			st.addFinding(CheckFinding{
				Check:    CheckLocallyEditedGitSkill,
				Severity: SeverityInfo,
				Message:  fmt.Sprintf("git skill %q has local edits differing from lock.json", name),
				Hint:     fmt.Sprintf("Review edits in %s or run 'ars update %s --force' to reset from upstream.", storePath, name),
			}, nil)
		}
	}

	return nil
}

// checkOrphanedStaging inspects ~/.ars/.staging/* for directories whose
// sibling .lock file is not actively held.
func checkOrphanedStaging(st *runState) error {
	if st.isIgnored(CheckOrphanedStaging) {
		return nil
	}

	stagingRoot := filepath.Join(st.homeDir, stagingDirName)

	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		if isNotExist(err) {
			return nil
		}

		return fmt.Errorf("read staging directory %s: %w", stagingRoot, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, stagingLockExt) || !entry.IsDir() {
			continue
		}

		dirPath := filepath.Join(stagingRoot, name)
		lockPath := dirPath + stagingLockExt

		held, probeErr := isStagingLockHeld(lockPath)
		if probeErr != nil {
			return probeErr
		}

		if held {
			continue
		}

		st.addFinding(CheckFinding{
			Check:    CheckOrphanedStaging,
			Severity: SeverityInfo,
			Message:  "orphaned staging directory " + dirPath,
			Hint:     "Run 'ars doctor --fix' to remove unlocked staging directories.",
		}, &pendingFix{
			kind:        fixRemoveOrphanedStaging,
			path:        dirPath,
			stagingLock: lockPath,
			description: "remove orphaned staging directory " + dirPath,
		})
	}

	return nil
}

// isStagingLockHeld reports whether an existing per-staging lock file is
// currently locked by another process without creating new files on disk.
func isStagingLockHeld(lockPath string) (bool, error) {
	if _, err := os.Lstat(lockPath); err != nil {
		if isNotExist(err) {
			return false, nil
		}

		return false, fmt.Errorf("lstat staging lock %s: %w", lockPath, err)
	}

	lk, acquired, err := fsx.TryLockExisting(lockPath)
	if err != nil {
		return false, fmt.Errorf("probe staging lock %s: %w", lockPath, err)
	}

	if !acquired {
		return true, nil
	}

	if err := lk.Unlock(); err != nil {
		return false, fmt.Errorf("release staging lock probe %s: %w", lockPath, err)
	}

	return false, nil
}

// checkRegisteredProjects checks every entry in projects.json for missing
// directories/manifests (stale-project-entry) or unreadable/corrupt manifests
// (corrupt-registered-manifest).
func checkRegisteredProjects(st *runState) {
	if st.isIgnored(CheckStaleProjectEntry) && st.isIgnored(CheckCorruptRegisteredManifest) {
		return
	}

	for _, root := range slices.Sorted(maps.Keys(st.projectsFile.Projects)) {
		inspectRegisteredProject(st, root)
	}
}

// inspectRegisteredProject checks a single projects.json entry for a missing
// root/manifest (stale-project-entry) or unreadable/corrupt ars.json
// (corrupt-registered-manifest).
func inspectRegisteredProject(st *runState, root string) {
	rootInfo, rootErr := os.Stat(root)
	if rootErr != nil {
		if isNotExist(rootErr) {
			recordStaleProjectEntry(st, root)

			return
		}

		st.addFinding(CheckFinding{
			Check:    CheckCorruptRegisteredManifest,
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("registered project %s is unreadable: %v", root, rootErr),
			Hint:     fmt.Sprintf("Fix permissions on %s.", root),
		}, nil)

		return
	}

	if !rootInfo.IsDir() {
		recordStaleProjectEntry(st, root)

		return
	}

	manifestPath := filepath.Join(root, project.ManifestFilename)
	if _, err := os.Lstat(manifestPath); err != nil {
		if isNotExist(err) {
			recordStaleProjectEntry(st, root)

			return
		}

		st.addFinding(CheckFinding{
			Check:    CheckCorruptRegisteredManifest,
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("registered project manifest %s is unreadable: %v", manifestPath, err),
			Hint:     fmt.Sprintf("Fix permissions or repair %s.", manifestPath),
		}, nil)

		return
	}

	if _, err := schema.LoadManifest(manifestPath); err != nil {
		st.addFinding(CheckFinding{
			Check:    CheckCorruptRegisteredManifest,
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("registered project manifest %s is corrupt: %v", manifestPath, err),
			Hint:     fmt.Sprintf("Inspect and repair %s.", manifestPath),
		}, nil)
	}
}

// recordStaleProjectEntry appends a fixable stale-project-entry finding.
func recordStaleProjectEntry(st *runState, root string) {
	st.addFinding(CheckFinding{
		Check:    CheckStaleProjectEntry,
		Severity: SeverityInfo,
		Message:  fmt.Sprintf("registered project %s no longer exists or has no ars.json", root),
		Hint:     "Run 'ars doctor --fix' to prune stale entries from projects.json.",
	}, &pendingFix{
		kind:        fixRemoveStaleProject,
		projectKey:  root,
		description: fmt.Sprintf("remove stale project %s from projects.json", root),
	})
}

// checkUnattachedProfileSkills checks profiles in config.json that are not
// attached to the current project for skills missing from the store (info).
func checkUnattachedProfileSkills(st *runState) error {
	if st.isIgnored(CheckMissingStoreSkill) {
		return nil
	}

	attached := make(map[string]bool)

	if st.manifest != nil {
		for _, p := range st.manifest.Profiles {
			attached[p] = true
		}
	}

	for _, profileName := range slices.Sorted(maps.Keys(st.cfg.Profiles)) {
		if attached[profileName] {
			continue
		}

		skills := slices.Clone(st.cfg.Profiles[profileName])
		slices.Sort(skills)

		for _, skillName := range slices.Compact(skills) {
			storePath := filepath.Join(st.storeDir, skillName)

			_, err := os.Lstat(storePath)
			if err == nil {
				continue
			}

			if !isNotExist(err) {
				return fmt.Errorf("lstat store skill %s: %w", storePath, err)
			}

			st.addFinding(CheckFinding{
				Check:    CheckMissingStoreSkill,
				Severity: SeverityInfo,
				Message:  fmt.Sprintf("unattached profile %q references skill %q which is missing from the store", profileName, skillName),
				Hint:     fmt.Sprintf("Run 'ars add <source>' for %q or remove it from profile %q.", skillName, profileName),
			}, nil)
		}
	}

	return nil
}
