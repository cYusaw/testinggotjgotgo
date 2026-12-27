package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/schema"
)

// seedBackup creates a synthetic skill backup directory with lock-entry.json
// and optional content/ files.
func seedBackup(
	t *testing.T,
	homeDir, skill string,
	now time.Time,
	reason schema.BackupReason,
	entry schema.LockEntry,
	body string,
) (string, string) {
	t.Helper()

	dirPath, ts, err := AllocateBackupDir(homeDir, skill, now)
	if err != nil {
		t.Fatalf("AllocateBackupDir: %v", err)
	}

	be := &schema.BackupEntry{
		SchemaVersion: schema.CurrentSchemaVersion,
		Skill:         skill,
		Reason:        reason,
		BackedUpAt:    now.UTC().Format(time.RFC3339),
		Entry:         entry,
	}

	if err := schema.SaveBackupEntry(filepath.Join(dirPath, lockEntryName), homeDir, be); err != nil {
		t.Fatalf("SaveBackupEntry: %v", err)
	}

	if entry.Kind != schema.KindLinked {
		writeTestSkillDir(t, filepath.Join(dirPath, backupContent), skill, body)
	}

	return dirPath, ts
}

func TestAllocateBackupDir_SameSecondCollisionsAndSorting(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	fixedNow := time.Date(2026, 12, 17, 10, 15, 0, 0, time.UTC)

	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: fixedNow.Format(time.RFC3339),
		UpdatedAt:   fixedNow.Format(time.RFC3339),
	}

	// Create 10 backups within the same UTC second: base, -2, ..., -10.
	createdTS := make([]string, 0, 10)

	for range 10 {
		_, ts := seedBackup(t, homeDir, "pr-review", fixedNow, schema.ReasonUpdate, entry, "body")
		createdTS = append(createdTS, ts)
	}

	if createdTS[0] != "20261217T101500Z" || createdTS[1] != "20261217T101500Z-2" || createdTS[9] != "20261217T101500Z-10" {
		t.Fatalf("unexpected collision timestamps: %v", createdTS)
	}

	records, _, err := ListBackups(homeDir, "pr-review")
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}

	if len(records) != 10 {
		t.Fatalf("expected 10 backups, got %d", len(records))
	}

	// -10 must sort newer than -2, and base timestamp must sort last.
	if records[0].Timestamp != "20261217T101500Z-10" {
		t.Fatalf("expected newest to be -10, got %q", records[0].Timestamp)
	}

	if records[8].Timestamp != "20261217T101500Z-2" {
		t.Fatalf("expected -2 at index 8, got %q", records[8].Timestamp)
	}

	if records[9].Timestamp != "20261217T101500Z" {
		t.Fatalf("expected base timestamp last, got %q", records[9].Timestamp)
	}

	latest, err := SelectBackup(homeDir, "pr-review", "latest")
	if err != nil {
		t.Fatalf("SelectBackup latest: %v", err)
	}

	if latest.Timestamp != "20261217T101500Z-10" {
		t.Fatalf("expected latest to pick -10, got %q", latest.Timestamp)
	}
}

func TestSelectBackup_PrefixAmbiguityAndInvalidSelectors(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 15, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 17, 10, 16, 0, 0, time.UTC)

	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}

	seedBackup(t, homeDir, "pr-review", t1, schema.ReasonUpdate, entry, "v1")
	seedBackup(t, homeDir, "pr-review", t2, schema.ReasonUpdate, entry, "v2")

	// Unambiguous prefix matches exact backup.
	rec, err := SelectBackup(homeDir, "pr-review", "20261217T1015")
	if err != nil {
		t.Fatalf("unambiguous prefix failed: %v", err)
	}

	if rec.Timestamp != "20261217T101500Z" {
		t.Fatalf("got timestamp %q, want 20261217T101500Z", rec.Timestamp)
	}

	// Ambiguous prefix returns AmbiguousBackupError listing both candidates.
	_, err = SelectBackup(homeDir, "pr-review", "20261217T101")

	ambErr, ok := errors.AsType[*AmbiguousBackupError](err)
	if !ok {
		t.Fatalf("expected *AmbiguousBackupError, got %v", err)
	}

	if len(ambErr.Candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %v", ambErr.Candidates)
	}

	// Traversal and invalid selectors fail with InvalidBackupSelectorError.
	for _, bad := range []string{"../other", "2026/12", `2026\12`, "not-a-ts"} {
		_, err := SelectBackup(homeDir, "pr-review", bad)
		if _, ok := errors.AsType[*InvalidBackupSelectorError](err); !ok {
			t.Fatalf("selector %q: expected *InvalidBackupSelectorError, got %v", bad, err)
		}
	}

	// Unknown skill returns NoBackupsError with fuzzy suggestions.
	_, err = SelectBackup(homeDir, "pr-revew", "latest")

	noBakErr, ok := errors.AsType[*NoBackupsError](err)
	if !ok {
		t.Fatalf("expected *NoBackupsError, got %v", err)
	}

	if !slices.Contains(noBakErr.Suggestions, "pr-review") {
		t.Fatalf("expected fuzzy suggestion 'pr-review', got %v", noBakErr.Suggestions)
	}
}

func TestBackups_MigrationsIsolation(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	// Seed a migration backup under backups/migrations/.
	migrationsDir := filepath.Join(homeDir, "backups", "migrations")
	if err := os.MkdirAll(migrationsDir, 0o700); err != nil {
		t.Fatalf("mkdir migrations: %v", err)
	}

	migFile := filepath.Join(migrationsDir, "lock-v0-20261217T100000Z.json")
	if err := os.WriteFile(migFile, []byte(`{"schemaVersion":0}`+"\n"), 0o600); err != nil {
		t.Fatalf("write migration backup: %v", err)
	}

	// Seed skill backups under backups/skills/.
	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: now.Format(time.RFC3339),
		UpdatedAt:   now.Format(time.RFC3339),
	}
	seedBackup(t, homeDir, "alpha", now, schema.ReasonUpdate, entry, "v1")
	seedBackup(t, homeDir, "beta", now.Add(time.Minute), schema.ReasonUpdate, entry, "v1")

	records, _, err := ListBackups(homeDir, "")
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}

	if len(records) != 2 {
		t.Fatalf("expected 2 skill backups (excluding migrations), got %d", len(records))
	}

	// Prune --all must empty backups/skills/ while leaving backups/migrations/ untouched.
	res, err := PruneBackups(testCtx(t), PruneOptions{
		HomeDir: homeDir,
		All:     true,
	})
	if err != nil {
		t.Fatalf("PruneBackups --all: %v", err)
	}

	if res.DeletedCount != 2 {
		t.Fatalf("expected 2 deleted backups, got %d", res.DeletedCount)
	}

	if _, err := os.Stat(migFile); err != nil {
		t.Fatalf("migration backup was unexpectedly removed: %v", err)
	}

	remaining, _, err := ListBackups(homeDir, "")
	if err != nil {
		t.Fatalf("ListBackups after prune: %v", err)
	}

	if len(remaining) != 0 {
		t.Fatalf("expected 0 remaining skill backups, got %d", len(remaining))
	}
}

func TestPruneBackups_DryRunKeepAndValidation(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: base.Format(time.RFC3339),
		UpdatedAt:   base.Format(time.RFC3339),
	}

	for i := range 4 {
		seedBackup(t, homeDir, "alpha", base.Add(time.Duration(i)*time.Minute), schema.ReasonUpdate, entry, "v")
	}

	// --keep + --all conflict.
	if _, err := PruneBackups(testCtx(t), PruneOptions{
		HomeDir: homeDir,
		Keep:    2,
		KeepSet: true,
		All:     true,
	}); err == nil {
		t.Fatalf("expected conflict error")
	} else if _, ok := errors.AsType[*PruneFlagConflictError](err); !ok {
		t.Fatalf("expected *PruneFlagConflictError, got %v", err)
	}

	// Negative --keep.
	if _, err := PruneBackups(testCtx(t), PruneOptions{
		HomeDir: homeDir,
		Keep:    -1,
		KeepSet: true,
	}); err == nil {
		t.Fatalf("expected error for negative --keep")
	} else if _, ok := errors.AsType[*InvalidKeepError](err); !ok {
		t.Fatalf("expected *InvalidKeepError, got %v", err)
	}

	// Dry-run keep=2 reports 2 deletions without touching disk.
	dryRes, err := PruneBackups(testCtx(t), PruneOptions{
		HomeDir: homeDir,
		Keep:    2,
		KeepSet: true,
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("dry-run PruneBackups: %v", err)
	}

	if !dryRes.DryRun || dryRes.DeletedCount != 2 || dryRes.FreedBytes == 0 {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}

	afterDry, _, err := ListBackups(homeDir, "alpha")
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}

	if len(afterDry) != 4 {
		t.Fatalf("dry-run mutated backups: expected 4, got %d", len(afterDry))
	}
}

func TestPruneBackups_CanceledContext(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	canceledCtx, cancel := context.WithCancel(testCtx(t))
	cancel()

	if _, err := PruneBackups(canceledCtx, PruneOptions{HomeDir: homeDir, DryRun: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on dry-run prune, got %v", err)
	}
}

func TestBackups_RejectsSymlinkedAncestorDir(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	outside := t.TempDir()

	if err := os.MkdirAll(filepath.Join(homeDir, backupsDirName), 0o700); err != nil {
		t.Fatalf("mkdir backups: %v", err)
	}

	if err := os.Symlink(outside, SkillBackupsDir(homeDir)); err != nil {
		t.Fatalf("symlink skills backups dir: %v", err)
	}

	if _, _, err := ListBackups(homeDir, ""); err == nil || !strings.Contains(err.Error(), "must be a real directory") {
		t.Fatalf("expected ListBackups to reject symlinked ancestor, got %v", err)
	}

	if _, _, err := AllocateBackupDir(homeDir, testLibSkillAlpha, time.Now().UTC()); err == nil || !strings.Contains(err.Error(), "must be a real directory") {
		t.Fatalf("expected AllocateBackupDir to reject symlinked ancestor, got %v", err)
	}

	if _, err := PruneBackups(testCtx(t), PruneOptions{HomeDir: homeDir, All: true}); err == nil || !strings.Contains(err.Error(), "must be a real directory") {
		t.Fatalf("expected PruneBackups to reject symlinked ancestor, got %v", err)
	}
}

func TestBackups_RejectsCorruptContentSymlinkedMetaAndSkillMismatch(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
	}

	// Missing content/ on non-linked backup.
	home1 := t.TempDir()
	dir1, _ := seedBackup(t, home1, testLibSkillAlpha, t1, schema.ReasonUpdate, entry, "body")

	if err := os.RemoveAll(filepath.Join(dir1, backupContent)); err != nil {
		t.Fatalf("remove content: %v", err)
	}

	if _, _, err := ListBackups(home1, testLibSkillAlpha); err == nil {
		t.Fatalf("expected ListBackups error when non-linked backup lacks content/")
	}

	// Symlinked lock-entry.json.
	home2 := t.TempDir()
	dir2, _ := seedBackup(t, home2, testLibSkillAlpha, t1, schema.ReasonUpdate, entry, "body")
	extMeta := filepath.Join(t.TempDir(), "ext-meta.json")

	if err := os.Rename(filepath.Join(dir2, lockEntryName), extMeta); err != nil {
		t.Fatalf("move meta: %v", err)
	}

	if err := os.Symlink(extMeta, filepath.Join(dir2, lockEntryName)); err != nil {
		t.Fatalf("symlink meta: %v", err)
	}

	if _, _, err := ListBackups(home2, testLibSkillAlpha); err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("expected symlinked lock-entry.json rejection, got %v", err)
	}

	// Mismatched be.Skill vs directory name.
	home3 := t.TempDir()
	dir3, _ := seedBackup(t, home3, testLibSkillAlpha, t1, schema.ReasonUpdate, entry, "body")

	be := &schema.BackupEntry{
		SchemaVersion: schema.CurrentSchemaVersion,
		Skill:         "beta",
		Reason:        schema.ReasonUpdate,
		BackedUpAt:    t1.Format(time.RFC3339),
		Entry:         entry,
	}
	if err := schema.SaveBackupEntry(filepath.Join(dir3, lockEntryName), home3, be); err != nil {
		t.Fatalf("save mismatched meta: %v", err)
	}

	if _, _, err := ListBackups(home3, testLibSkillAlpha); err == nil || !strings.Contains(err.Error(), "does not match directory skill") {
		t.Fatalf("expected skill mismatch rejection, got %v", err)
	}
}

func TestBackups_SortsByBackedUpAtDescending(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	tOld := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	tNew := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)
	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
	}

	dirOlderName, _ := seedBackup(t, homeDir, testLibSkillAlpha, tOld, schema.ReasonUpdate, entry, "body1")
	seedBackup(t, homeDir, testLibSkillAlpha, tNew, schema.ReasonUpdate, entry, "body2")

	be := &schema.BackupEntry{
		SchemaVersion: schema.CurrentSchemaVersion,
		Skill:         testLibSkillAlpha,
		Reason:        schema.ReasonUpdate,
		BackedUpAt:    tNew.Add(time.Hour).Format(time.RFC3339),
		Entry:         entry,
	}
	if err := schema.SaveBackupEntry(filepath.Join(dirOlderName, lockEntryName), homeDir, be); err != nil {
		t.Fatalf("update backedUpAt: %v", err)
	}

	recs, _, err := ListBackups(homeDir, testLibSkillAlpha)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}

	if len(recs) != 2 || recs[0].Timestamp != "20261217T100000Z" {
		t.Fatalf("expected newest backedUpAt first, got %+v", recs)
	}
}

func TestSelectBackup_RejectsMalformedHyphenSelectors(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
	}
	seedBackup(t, homeDir, testLibSkillAlpha, t1, schema.ReasonUpdate, entry, "v1")
	seedBackup(t, homeDir, testLibSkillAlpha, t1, schema.ReasonUpdate, entry, "v2")

	for _, bad := range []string{"-", "---", "20261217T100000Z-", "-2"} {
		_, err := SelectBackup(homeDir, testLibSkillAlpha, bad)

		var selErr *InvalidBackupSelectorError
		if !errors.As(err, &selErr) || selErr.Reason == "" {
			t.Fatalf("selector %q: expected syntax InvalidBackupSelectorError with Reason, got %v", bad, err)
		}
	}
}

func TestPlanSkillBackupPrune_SkipsMeasureDir(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	baseTime := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
	}

	var newestDir string

	for i := range DefaultBackupRetention + 2 {
		dirPath, _ := seedBackup(
			t,
			homeDir,
			testLibSkillAlpha,
			baseTime.Add(time.Duration(i)*time.Minute),
			schema.ReasonUpdate,
			entry,
			strings.Repeat("payload-", 128),
		)
		newestDir = dirPath
	}

	victims, err := planSkillBackupPrune(homeDir, testLibSkillAlpha, DefaultBackupRetention, newestDir)
	if err != nil {
		t.Fatalf("planSkillBackupPrune: %v", err)
	}

	if len(victims) != 2 {
		t.Fatalf("len(victims) = %d, want 2", len(victims))
	}

	// planSkillBackupPrune skips measureDir, so FileCount and SizeBytes remain zero.
	for _, v := range victims {
		if v.FileCount != 0 || v.SizeBytes != 0 {
			t.Fatalf("expected measureDir to be skipped (FileCount=0, SizeBytes=0), got %+v", v)
		}
	}

	// User-invoked PruneBackups must still compute accurate FreedBytes.
	pruneRes, err := PruneBackups(testCtx(t), PruneOptions{
		HomeDir: homeDir,
		Skill:   testLibSkillAlpha,
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("PruneBackups(DryRun): %v", err)
	}

	if pruneRes.DeletedCount != 2 || pruneRes.FreedBytes <= 0 {
		t.Fatalf("expected accurate FreedBytes > 0 for 2 victims, got DeletedCount=%d FreedBytes=%d", pruneRes.DeletedCount, pruneRes.FreedBytes)
	}
}

func BenchmarkSwapStoreEntry_AutoPruneDeferred(b *testing.B) {
	homeDir := b.TempDir()
	skill := testLibSkillAlpha
	storePath := SkillStorePath(homeDir, skill)
	writeBenchSkillDir(b, storePath, skill, 10)

	lf := schema.NewLockFile()
	lf.Skills[skill] = schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
		UpdatedAt:   testLibTimeStr,
	}

	baseTime := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	// Pre-seed DefaultBackupRetention backups with nested files so each swap
	// triggers auto-prune planning while SwapStoreEntry is timed.
	for i := range DefaultBackupRetention {
		dirPath, _, err := AllocateBackupDir(homeDir, skill, baseTime.Add(time.Duration(i)*time.Minute))
		if err != nil {
			b.Fatalf("AllocateBackupDir: %v", err)
		}

		be := &schema.BackupEntry{
			SchemaVersion: schema.CurrentSchemaVersion,
			Skill:         skill,
			Reason:        schema.ReasonUpdate,
			BackedUpAt:    baseTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
			Entry:         lf.Skills[skill],
		}
		if err := schema.SaveBackupEntry(filepath.Join(dirPath, lockEntryName), homeDir, be); err != nil {
			b.Fatalf("SaveBackupEntry: %v", err)
		}

		writeBenchSkillDir(b, filepath.Join(dirPath, backupContent), skill, 50)
	}

	b.ResetTimer()

	for i := range b.N {
		b.StopTimer()

		stage, err := NewStageDir(homeDir)
		if err != nil {
			b.Fatalf("NewStageDir: %v", err)
		}

		stagedSkill := filepath.Join(stage.Path, "skill")
		writeBenchSkillDir(b, stagedSkill, skill, 10)
		existing := lf.Skills[skill]
		swapNow := baseTime.Add(time.Duration(DefaultBackupRetention+i+1) * time.Minute)

		b.StartTimer()

		res, err := SwapStoreEntry(SwapRequest{
			HomeDir:       homeDir,
			Skill:         skill,
			StagedDir:     stagedSkill,
			TargetKind:    schema.KindAuthored,
			BackupReason:  schema.ReasonUpdate,
			ExistingEntry: &existing,
			NewEntry:      existing,
			Now:           swapNow,
		}, lf)

		b.StopTimer()

		if err != nil {
			b.Fatalf("SwapStoreEntry: %v", err)
		}

		_ = res.Deferred.Cleanup()
		_ = stage.Cleanup()
	}
}

func writeBenchSkillDir(b *testing.B, dir, name string, extraFiles int) {
	b.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		b.Fatalf("mkdir %s: %v", dir, err)
	}

	content := "---\nname: " + name + "\ndescription: bench\n---\n"
	if err := os.WriteFile(filepath.Join(dir, skillMDFilename), []byte(content), 0o600); err != nil {
		b.Fatalf("write SKILL.md: %v", err)
	}

	for i := range extraFiles {
		p := filepath.Join(dir, fmt.Sprintf("file-%03d.txt", i))
		if err := os.WriteFile(p, []byte("benchmark payload"), 0o600); err != nil {
			b.Fatalf("write %s: %v", p, err)
		}
	}
}
