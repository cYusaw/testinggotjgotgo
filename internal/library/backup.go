// File backup.go implements skill backup directory allocation, inspection,
// newest-first sorting, selector resolution, retention auto-pruning, and
// user-invoked pruning under <homeDir>/backups/skills/.

package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

const (
	// DefaultBackupRetention is the default number of backups retained per skill.
	DefaultBackupRetention = 5
)

// BackupRecord describes a single saved skill backup under
// <homeDir>/backups/skills/<skill>-<timestamp>/.
type BackupRecord struct {
	Skill      string
	Timestamp  string
	DirName    string
	DirPath    string
	Reason     schema.BackupReason
	Kind       schema.SkillKind
	Ref        string
	BackedUpAt string
	FileCount  int
	SizeBytes  int64
	Entry      schema.LockEntry
}

// PruneOptions configures PruneBackups.
type PruneOptions struct {
	HomeDir string
	Skill   string
	Keep    int
	KeepSet bool
	All     bool
	DryRun  bool
}

// PruneResult summarizes a completed or dry-run backup prune operation.
type PruneResult struct {
	DryRun        bool
	DeletedCount  int
	FreedBytes    int64
	Actions       []Action
	Warnings      []string
	EffectiveKeep int
}

// ParseBackupDirName splits a skill backup directory name of the form
// "<skill>-<YYYYMMDDTHHMMSSZ>[-<N>]" into validated skill name and timestamp.
func ParseBackupDirName(dirName string) (string, string, bool) {
	matches := naming.BackupDirNameRE.FindStringSubmatch(dirName)
	if matches == nil {
		return "", "", false
	}

	skill := matches[1]
	ts := matches[2]

	if err := naming.ValidateSkillName(skill); err != nil {
		return "", "", false
	}

	if _, _, err := naming.ParseBackupTimestamp(ts); err != nil {
		return "", "", false
	}

	return skill, ts, true
}

// AllocateBackupDir atomically creates a new non-colliding backup directory
// under <homeDir>/backups/skills/<skill>-<YYYYMMDDTHHMMSSZ>[-N], appending
// "-2", "-3", ... on same-second collisions.
func AllocateBackupDir(homeDir, skill string, now time.Time) (string, string, error) {
	if homeDir == "" {
		return "", "", errors.New("library home directory must not be empty")
	}

	if err := naming.ValidateSkillName(skill); err != nil {
		return "", "", &InvalidSkillNameError{Name: skill, Err: err}
	}

	if err := ensureSubdirNoSymlinks(homeDir, backupsDirName, skillsDirName); err != nil {
		return "", "", err
	}

	backupsDir := SkillBackupsDir(homeDir)

	if now.IsZero() {
		now = time.Now().UTC()
	}

	baseTS := now.UTC().Format(naming.BackupTimeLayout)

	for attempt := 1; ; attempt++ {
		ts := baseTS
		if attempt > 1 {
			ts = fmt.Sprintf("%s-%d", baseTS, attempt)
		}

		dirPath := filepath.Join(backupsDir, skill+"-"+ts)

		err := os.Mkdir(dirPath, libraryDirPerm)
		if err == nil {
			return dirPath, ts, nil
		}

		if errors.Is(err, os.ErrExist) {
			continue
		}

		return "", "", fmt.Errorf("create backup directory %q: %w", dirPath, err)
	}
}

// ListBackups enumerates saved skill backups under <homeDir>/backups/skills/
// sorted newest-first by (backedUpAt, numericSuffix) descending. It never
// inspects <homeDir>/backups/migrations/.
func ListBackups(homeDir, skillFilter string) ([]BackupRecord, int64, error) {
	return listBackups(homeDir, skillFilter, true)
}

// listBackups enumerates saved skill backups under <homeDir>/backups/skills/
// sorted newest-first. When measureSizes is false, recursive measureDir walks
// over backup content directories are skipped so callers that ignore byte
// totals (such as auto-pruning) avoid heavy I/O under the library lock.
func listBackups(homeDir, skillFilter string, measureSizes bool) ([]BackupRecord, int64, error) {
	if skillFilter != "" {
		if err := naming.ValidateSkillName(skillFilter); err != nil {
			return nil, 0, &InvalidSkillNameError{Name: skillFilter, Err: err}
		}
	}

	if err := verifySubdirNoSymlinks(homeDir, backupsDirName, skillsDirName); err != nil {
		return nil, 0, err
	}

	backupsDir := SkillBackupsDir(homeDir)

	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []BackupRecord{}, 0, nil
		}

		return nil, 0, fmt.Errorf("read skill backups directory %q: %w", backupsDir, err)
	}

	records := make([]BackupRecord, 0, len(entries))

	var totalSize int64

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		skill, ts, ok := ParseBackupDirName(entry.Name())
		if !ok {
			continue
		}

		if skillFilter != "" && skill != skillFilter {
			continue
		}

		dirPath := filepath.Join(backupsDir, entry.Name())

		rec, err := loadBackupRecord(dirPath, entry.Name(), skill, ts, measureSizes)
		if err != nil {
			return nil, 0, err
		}

		records = append(records, rec)
		totalSize += rec.SizeBytes
	}

	sortBackupRecords(records)

	return records, totalSize, nil
}

// SkillsWithBackups returns the sorted unique list of skill names that have at
// least one valid backup directory under <homeDir>/backups/skills/.
func SkillsWithBackups(homeDir string) ([]string, error) {
	if err := verifySubdirNoSymlinks(homeDir, backupsDirName, skillsDirName); err != nil {
		return nil, err
	}

	backupsDir := SkillBackupsDir(homeDir)

	entries, err := os.ReadDir(backupsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []string{}, nil
		}

		return nil, fmt.Errorf("read skill backups directory %q: %w", backupsDir, err)
	}

	seen := make(map[string]struct{})

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		skill, _, ok := ParseBackupDirName(entry.Name())
		if !ok {
			continue
		}

		seen[skill] = struct{}{}
	}

	skills := slices.Sorted(maps.Keys(seen))
	if skills == nil {
		return []string{}, nil
	}

	return skills, nil
}

// SelectBackup resolves a backup for skill matching selector ("", "latest", a
// full timestamp, or an unambiguous timestamp prefix).
func SelectBackup(homeDir, skill, selector string) (BackupRecord, error) {
	if err := naming.ValidateSkillName(skill); err != nil {
		return BackupRecord{}, &InvalidSkillNameError{Name: skill, Err: err}
	}

	if err := validateBackupSelector(skill, selector); err != nil {
		return BackupRecord{}, err
	}

	records, _, err := ListBackups(homeDir, skill)
	if err != nil {
		return BackupRecord{}, err
	}

	if len(records) == 0 {
		allSkills, listErr := SkillsWithBackups(homeDir)
		if listErr != nil {
			return BackupRecord{}, listErr
		}

		return BackupRecord{}, &NoBackupsError{
			Skill:       skill,
			Suggestions: naming.Suggest(skill, allSkills, 3),
		}
	}

	return matchBackupSelector(skill, selector, records)
}

// matchBackupSelector resolves selector against a non-empty newest-first list
// of backups for skill.
func matchBackupSelector(skill, selector string, records []BackupRecord) (BackupRecord, error) {
	if selector == "" || selector == "latest" {
		return records[0], nil
	}

	for _, rec := range records {
		if rec.Timestamp == selector {
			return rec, nil
		}
	}

	matches := make([]BackupRecord, 0, len(records))
	for _, rec := range records {
		if strings.HasPrefix(rec.Timestamp, selector) {
			matches = append(matches, rec)
		}
	}

	switch len(matches) {
	case 0:
		return BackupRecord{}, &InvalidBackupSelectorError{
			Skill:    skill,
			Selector: selector,
		}
	case 1:
		return matches[0], nil
	default:
		candidates := make([]string, 0, len(matches))
		for _, m := range matches {
			candidates = append(candidates, m.Timestamp)
		}

		return BackupRecord{}, &AmbiguousBackupError{
			Skill:      skill,
			Selector:   selector,
			Candidates: candidates,
		}
	}
}

// PruneBackups deletes excess skill backups beyond the configured retention
// count. It never touches <homeDir>/backups/migrations/.
func PruneBackups(ctx context.Context, opts PruneOptions) (PruneResult, error) {
	if err := ctx.Err(); err != nil {
		return PruneResult{}, err
	}

	if opts.HomeDir == "" {
		return PruneResult{}, errors.New("library home directory must not be empty")
	}

	keep, err := resolveKeepCount(opts)
	if err != nil {
		return PruneResult{}, err
	}

	if opts.Skill != "" {
		if err := naming.ValidateSkillName(opts.Skill); err != nil {
			return PruneResult{}, &InvalidSkillNameError{Name: opts.Skill, Err: err}
		}
	}

	if opts.DryRun {
		return planPruneBackups(opts.HomeDir, opts.Skill, keep)
	}

	lock, err := storelock.Acquire(ctx, opts.HomeDir, "backups prune")
	if err != nil {
		return PruneResult{}, err
	}

	res, execErr := executePruneBackupsLocked(ctx, opts.HomeDir, opts.Skill, keep)
	unlockErr := lock.Unlock()

	if execErr != nil {
		return res, errors.Join(execErr, unlockErr)
	}

	if unlockErr != nil {
		return res, fmt.Errorf("release library lock: %w", unlockErr)
	}

	return res, nil
}

// planSkillBackupPrune lists backups for a single skill without walking backup
// content directories and returns the excess backups beyond keep for deferred
// deletion outside the library lock. When preserveDir is non-empty, that backup
// directory is never selected even under backward clock skew.
func planSkillBackupPrune(homeDir, skill string, keep int, preserveDir string) ([]BackupRecord, error) {
	records, _, err := listBackups(homeDir, skill, false)
	if err != nil {
		return nil, err
	}

	if keep >= len(records) {
		return nil, nil
	}

	victims := make([]BackupRecord, 0, len(records)-keep)

	maxOthers := keep
	if preserveDir != "" && keep > 0 && slices.ContainsFunc(records, func(r BackupRecord) bool {
		return r.DirPath == preserveDir
	}) {
		maxOthers = keep - 1
	}

	keptOthers := 0

	for _, rec := range records {
		if preserveDir != "" && rec.DirPath == preserveDir {
			continue
		}

		if keptOthers < maxOthers {
			keptOthers++

			continue
		}

		victims = append(victims, rec)
	}

	return victims, nil
}

// resolveKeepCount validates --keep and --all and returns the effective
// retention count.
func resolveKeepCount(opts PruneOptions) (int, error) {
	if opts.KeepSet && opts.All {
		return 0, &PruneFlagConflictError{}
	}

	if opts.All {
		return 0, nil
	}

	keep := DefaultBackupRetention
	if opts.KeepSet {
		keep = opts.Keep
	}

	if keep < 0 {
		return 0, &InvalidKeepError{Keep: keep}
	}

	return keep, nil
}

// planPruneBackups computes a read-only prune plan without acquiring locks or
// modifying disk.
func planPruneBackups(homeDir, skillFilter string, keep int) (PruneResult, error) {
	victims, err := selectPruneVictims(homeDir, skillFilter, keep)
	if err != nil {
		return PruneResult{}, err
	}

	res := PruneResult{
		DryRun:        true,
		Actions:       make([]Action, 0, len(victims)),
		Warnings:      []string{},
		EffectiveKeep: keep,
	}

	for _, rec := range victims {
		res.DeletedCount++
		res.FreedBytes += rec.SizeBytes
		res.Actions = append(res.Actions, Action{
			Kind:   "prune",
			Target: rec.DirName,
			Detail: fmt.Sprintf("would remove backup %s (%d bytes)", rec.DirName, rec.SizeBytes),
		})
	}

	return res, nil
}

// executePruneBackupsLocked deletes targeted backups while holding the library lock.
func executePruneBackupsLocked(ctx context.Context, homeDir, skillFilter string, keep int) (PruneResult, error) {
	victims, err := selectPruneVictims(homeDir, skillFilter, keep)
	if err != nil {
		return PruneResult{}, err
	}

	res := PruneResult{
		DryRun:        false,
		Actions:       make([]Action, 0, len(victims)),
		Warnings:      []string{},
		EffectiveKeep: keep,
	}

	for _, rec := range victims {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		if err := os.RemoveAll(rec.DirPath); err != nil {
			return res, fmt.Errorf("remove backup %q: %w", rec.DirPath, err)
		}

		res.DeletedCount++
		res.FreedBytes += rec.SizeBytes
		res.Actions = append(res.Actions, Action{
			Kind:   "prune",
			Target: rec.DirName,
			Detail: fmt.Sprintf("removed backup %s (%d bytes)", rec.DirName, rec.SizeBytes),
		})
	}

	return res, nil
}

// selectPruneVictims groups backups by skill (newest-first) and returns all
// backups beyond keep in deterministic order.
func selectPruneVictims(homeDir, skillFilter string, keep int) ([]BackupRecord, error) {
	records, _, err := ListBackups(homeDir, skillFilter)
	if err != nil {
		return nil, err
	}

	bySkill := make(map[string][]BackupRecord)

	for _, rec := range records {
		bySkill[rec.Skill] = append(bySkill[rec.Skill], rec)
	}

	victims := make([]BackupRecord, 0)

	for _, skill := range slices.Sorted(maps.Keys(bySkill)) {
		group := bySkill[skill]
		if keep >= len(group) {
			continue
		}

		victims = append(victims, group[keep:]...)
	}

	return victims, nil
}

// validateBackupSelector checks selector syntax and rejects path separators or
// traversal segments.
func validateBackupSelector(skill, selector string) error {
	if selector == "" || selector == "latest" {
		return nil
	}

	if strings.ContainsAny(selector, `/\`) || strings.Contains(selector, "..") {
		return &InvalidBackupSelectorError{
			Skill:    skill,
			Selector: selector,
			Reason:   "must not contain path separators or '..'",
		}
	}

	if !naming.BackupSelectorRE.MatchString(selector) {
		return &InvalidBackupSelectorError{
			Skill:    skill,
			Selector: selector,
			Reason:   "expected 'latest', YYYYMMDDTHHMMSSZ[-N], or a timestamp prefix",
		}
	}

	return nil
}

// loadBackupRecord reads lock-entry.json and, when measureSizes is true,
// computes file count and disk size for a single backup directory.
func loadBackupRecord(dirPath, dirName, skill, ts string, measureSizes bool) (BackupRecord, error) {
	if err := verifyBackupDirContained(dirPath, "backup directory"); err != nil {
		return BackupRecord{}, err
	}

	entryPath := filepath.Join(dirPath, lockEntryName)

	metaInfo, statErr := os.Lstat(entryPath)
	if statErr != nil {
		return BackupRecord{}, fmt.Errorf("stat backup metadata %q: %w", entryPath, statErr)
	}

	if !metaInfo.Mode().IsRegular() {
		return BackupRecord{}, fmt.Errorf("backup metadata %q must be a regular file", entryPath)
	}

	be, err := schema.LoadBackupEntry(entryPath)
	if err != nil {
		return BackupRecord{}, fmt.Errorf("load backup metadata %q: %w", entryPath, err)
	}

	if be.Skill != skill {
		return BackupRecord{}, fmt.Errorf("backup metadata %q skill %q does not match directory skill %q", entryPath, be.Skill, skill)
	}

	contentDir := filepath.Join(dirPath, backupContent)
	if be.Entry.Kind != schema.KindLinked {
		if err := verifyBackupDirContained(contentDir, "backup content directory"); err != nil {
			return BackupRecord{}, err
		}
	}

	var (
		fileCount int
		sizeBytes int64
	)

	if measureSizes {
		var contentBytes int64

		fileCount, contentBytes, err = measureDir(contentDir)
		if err != nil {
			return BackupRecord{}, err
		}

		sizeBytes = contentBytes + metaInfo.Size()
	}

	return BackupRecord{
		Skill:      skill,
		Timestamp:  ts,
		DirName:    dirName,
		DirPath:    dirPath,
		Reason:     be.Reason,
		Kind:       be.Entry.Kind,
		Ref:        be.Entry.Ref,
		BackedUpAt: be.BackedUpAt,
		FileCount:  fileCount,
		SizeBytes:  sizeBytes,
		Entry:      be.Entry,
	}, nil
}

// measureDir counts non-directory entries and sums regular file byte sizes
// under dir, returning (0, 0, nil) when dir does not exist (as in linked backups).
func measureDir(dir string) (int, int64, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, nil
		}

		return 0, 0, fmt.Errorf("stat backup content %q: %w", dir, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return 0, 0, fmt.Errorf("backup content directory %q must be a real directory (not a symlink)", dir)
	}

	var (
		count int
		total int64
	)

	err = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() {
			return nil
		}

		count++

		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}

		if info.Mode().IsRegular() {
			total += info.Size()
		}

		return nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("walk backup content %q: %w", dir, err)
	}

	return count, total, nil
}

// sortBackupRecords orders backup records newest-first by (backedUpAt,
// numericSuffix) descending, breaking ties by skill name and directory name.
func sortBackupRecords(records []BackupRecord) {
	slices.SortFunc(records, func(a, b BackupRecord) int {
		ta, dirA, suffA := backupSortKey(a)
		tb, dirB, suffB := backupSortKey(b)

		if c := compareTimesDesc(ta, tb); c != 0 {
			return c
		}

		if c := compareTimesDesc(dirA, dirB); c != 0 {
			return c
		}

		if suffA != suffB {
			return cmp.Compare(suffB, suffA)
		}

		if c := cmp.Compare(a.Skill, b.Skill); c != 0 {
			return c
		}

		return cmp.Compare(a.DirName, b.DirName)
	})
}

// compareTimesDesc orders newer instants first.
func compareTimesDesc(a, b time.Time) int {
	if a.Equal(b) {
		return 0
	}

	if a.After(b) {
		return -1
	}

	return 1
}

// backupSortKey extracts the RFC3339 backedUpAt timestamp (falling back to the
// directory timestamp), the directory timestamp, and numeric collision suffix.
func backupSortKey(rec BackupRecord) (time.Time, time.Time, int) {
	dirTime, suffix, _ := naming.ParseBackupTimestamp(rec.Timestamp)
	dirUTC := dirTime.UTC()

	if parsed, err := time.Parse(time.RFC3339, rec.BackedUpAt); err == nil {
		return parsed.UTC(), dirUTC, suffix
	}

	return dirUTC, dirUTC, suffix
}
