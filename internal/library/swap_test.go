package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testLibSkillAlpha = "alpha"
	testLibHashABC    = "sha256:abc"
	testLibTimeStr    = "2026-12-17T10:00:00Z"
)

// writeTestSkillDir creates a minimal valid skill directory with SKILL.md and
// optional extra files for library tests.
func writeTestSkillDir(t *testing.T, dir, name, body string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}

	content := "---\nname: " + name + "\ndescription: Test skill for " + name + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func TestNewStageDir_LocksAndCleansUp(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	stage, err := NewStageDir(homeDir)
	if err != nil {
		t.Fatalf("NewStageDir: %v", err)
	}

	if _, err := os.Stat(stage.Path); err != nil {
		t.Fatalf("staging dir missing: %v", err)
	}

	// Sibling lock must prevent a concurrent non-blocking TryLock (e.g. doctor --fix).
	otherLock, acquired, err := fsx.TryLock(stage.LockPath())
	if err != nil {
		t.Fatalf("TryLock on active staging lock: %v", err)
	}

	if acquired {
		_ = otherLock.Unlock()

		t.Fatalf("expected active staging lock %q to be busy", stage.LockPath())
	}

	if err := stage.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}

	// Idempotent second Cleanup must succeed.
	if err := stage.Cleanup(); err != nil {
		t.Fatalf("second Cleanup: %v", err)
	}

	if _, err := os.Stat(stage.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected staging dir removed, got err=%v", err)
	}

	if _, err := os.Stat(stage.LockPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected staging lock removed, got err=%v", err)
	}
}

func TestVerifyStoreSnapshot_DetectsConcurrentDrift(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	storePath := SkillStorePath(homeDir, skill)
	writeTestSkillDir(t, storePath, skill, "v1")

	h1, err := fsx.HashSkillDir(storePath)
	if err != nil {
		t.Fatalf("HashSkillDir: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills[skill] = schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: h1,
		InstalledAt: testLibTimeStr,
		UpdatedAt:   testLibTimeStr,
	}

	snap, err := CaptureStoreSnapshot(homeDir, skill, lf, true)
	if err != nil {
		t.Fatalf("CaptureStoreSnapshot: %v", err)
	}

	if err := VerifyStoreSnapshot(homeDir, lf, snap); err != nil {
		t.Fatalf("expected clean verification, got: %v", err)
	}

	t.Run("lock entry modified", func(t *testing.T) {
		t.Parallel()

		driftedLF := schema.NewLockFile()
		entry := lf.Skills[skill]
		entry.ContentHash = "sha256:deadbeef"
		driftedLF.Skills[skill] = entry

		err := VerifyStoreSnapshot(homeDir, driftedLF, snap)
		if !errors.Is(err, ErrLockDrift) {
			t.Fatalf("expected ErrLockDrift, got %v", err)
		}
	})

	t.Run("lock entry removed", func(t *testing.T) {
		t.Parallel()

		emptyLF := schema.NewLockFile()

		err := VerifyStoreSnapshot(homeDir, emptyLF, snap)
		if !errors.Is(err, ErrLockDrift) {
			t.Fatalf("expected ErrLockDrift, got %v", err)
		}
	})

	t.Run("disk content modified", func(t *testing.T) {
		t.Parallel()

		dir2 := t.TempDir()
		sPath := SkillStorePath(dir2, skill)
		writeTestSkillDir(t, sPath, skill, "v1")

		lf2 := schema.NewLockFile()
		lf2.Skills[skill] = lf.Skills[skill]

		snap2, err := CaptureStoreSnapshot(dir2, skill, lf2, true)
		if err != nil {
			t.Fatalf("CaptureStoreSnapshot: %v", err)
		}

		writeTestSkillDir(t, sPath, skill, "v2-concurrent-edit")

		err = VerifyStoreSnapshot(dir2, lf2, snap2)
		if !errors.Is(err, ErrLockDrift) {
			t.Fatalf("expected ErrLockDrift on disk change, got %v", err)
		}
	})
}

func TestSwapStoreEntry_RollbackOnInstallFailure(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	storePath := SkillStorePath(homeDir, skill)
	writeTestSkillDir(t, storePath, skill, "original-body")

	lf := schema.NewLockFile()
	origEntry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: "sha256:orig",
		InstalledAt: testLibTimeStr,
		UpdatedAt:   testLibTimeStr,
	}
	lf.Skills[skill] = origEntry

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	// Pass a non-existent StagedDir so step 2 fails after step 1 moves storePath to backup.
	_, err := SwapStoreEntry(SwapRequest{
		HomeDir:       homeDir,
		Skill:         skill,
		StagedDir:     filepath.Join(homeDir, ".staging", "does-not-exist"),
		TargetKind:    schema.KindAuthored,
		BackupReason:  schema.ReasonPreRestore,
		ExistingEntry: &origEntry,
		NewEntry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: "sha256:new",
			InstalledAt: testLibTimeStr,
			UpdatedAt:   "2026-12-17T11:00:00Z",
		},
		Now: time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC),
	}, lf)
	if err == nil {
		t.Fatalf("expected SwapStoreEntry to fail on missing staged dir")
	}

	// Step 1 must be rolled back: original SKILL.md still in store and no leftover backup.
	data, readErr := fsx.ReadFileContained(storePath, "SKILL.md")
	if readErr != nil {
		t.Fatalf("original store dir was not rolled back: %v", readErr)
	}

	if !strings.Contains(string(data), "original-body") {
		t.Fatalf("unexpected rolled-back content: %q", string(data))
	}

	backups, _, listErr := ListBackups(homeDir, skill)
	if listErr != nil {
		t.Fatalf("ListBackups: %v", listErr)
	}

	if len(backups) != 0 {
		t.Fatalf("expected rolled-back backup removed, found %d", len(backups))
	}
}

func TestSwapStoreEntry_LinkedStoreNeverTouchesExternalTarget(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	externalDir := filepath.Join(t.TempDir(), "external-skill")
	writeTestSkillDir(t, externalDir, "linked-skill", "precious-external-content")

	skill := "linked-skill"
	storePath := SkillStorePath(homeDir, skill)

	if err := os.MkdirAll(StoreDir(homeDir), 0o700); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	if err := os.Symlink(externalDir, storePath); err != nil {
		t.Fatalf("symlink store: %v", err)
	}

	stage, err := NewStageDir(homeDir)
	if err != nil {
		t.Fatalf("NewStageDir: %v", err)
	}

	defer func() { _ = stage.Cleanup() }()

	stagedSkill := filepath.Join(stage.Path, "skill")
	writeTestSkillDir(t, stagedSkill, skill, "restored-regular-copy")

	lf := schema.NewLockFile()
	existing := schema.LockEntry{
		Kind:        schema.KindLinked,
		Path:        externalDir,
		InstalledAt: "2026-12-17T09:00:00Z",
	}
	lf.Skills[skill] = existing

	res, err := SwapStoreEntry(SwapRequest{
		HomeDir:       homeDir,
		Skill:         skill,
		StagedDir:     stagedSkill,
		TargetKind:    schema.KindAuthored,
		BackupReason:  schema.ReasonPreRestore,
		ExistingEntry: &existing,
		NewEntry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: "sha256:restored",
			InstalledAt: testLibTimeStr,
			UpdatedAt:   testLibTimeStr,
		},
		Now: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
	}, lf)
	if err != nil {
		t.Fatalf("SwapStoreEntry: %v", err)
	}

	// External working directory must remain completely untouched.
	extData, err := fsx.ReadFileContained(externalDir, "SKILL.md")
	if err != nil {
		t.Fatalf("external target was damaged: %v", err)
	}

	if !strings.Contains(string(extData), "precious-external-content") {
		t.Fatalf("external SKILL.md unexpectedly empty")
	}

	// Linked backup must omit content/.
	if _, err := os.Stat(filepath.Join(res.BackupDir, backupContent)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("linked backup should omit content/, got err=%v", err)
	}

	// Store entry must now be a real directory, not a symlink.
	info, err := os.Lstat(storePath)
	if err != nil {
		t.Fatalf("lstat store: %v", err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Fatalf("expected regular directory at store path, got mode %v", info.Mode())
	}
}

func TestSwapStoreEntry_AutoPrunesBeyondRetention5(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	storePath := SkillStorePath(homeDir, skill)
	writeTestSkillDir(t, storePath, skill, "v0")

	lf := schema.NewLockFile()
	lf.Skills[skill] = schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: "sha256:v0",
		InstalledAt: testLibTimeStr,
		UpdatedAt:   testLibTimeStr,
	}

	baseTime := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	var allPruned []string

	for i := range 7 {
		stage, err := NewStageDir(homeDir)
		if err != nil {
			t.Fatalf("NewStageDir %d: %v", i, err)
		}

		stagedSkill := filepath.Join(stage.Path, "skill")
		writeTestSkillDir(t, stagedSkill, skill, "v-next")

		existing := lf.Skills[skill]

		res, err := SwapStoreEntry(SwapRequest{
			HomeDir:       homeDir,
			Skill:         skill,
			StagedDir:     stagedSkill,
			TargetKind:    schema.KindAuthored,
			BackupReason:  schema.ReasonUpdate,
			ExistingEntry: &existing,
			NewEntry: schema.LockEntry{
				Kind:        schema.KindAuthored,
				ContentHash: "sha256:v-next",
				InstalledAt: testLibTimeStr,
				UpdatedAt:   baseTime.Add(time.Duration(i+1) * time.Minute).Format(time.RFC3339),
			},
			Now: baseTime.Add(time.Duration(i+1) * time.Minute),
		}, lf)
		_ = stage.Cleanup()

		if err != nil {
			t.Fatalf("SwapStoreEntry %d: %v", i, err)
		}

		// Excess backups must remain on disk until Deferred.Cleanup() runs outside the lock.
		if len(res.PrunedBackups) > 0 {
			victimDir := filepath.Join(SkillBackupsDir(homeDir), res.PrunedBackups[0])
			if _, statErr := os.Stat(victimDir); statErr != nil {
				t.Fatalf("expected excess backup %s to remain until Deferred.Cleanup(), stat err: %v", victimDir, statErr)
			}
		}

		if warns := res.Deferred.Cleanup(); len(warns) != 0 {
			t.Fatalf("Deferred.Cleanup %d warnings: %v", i, warns)
		}

		allPruned = append(allPruned, res.PrunedBackups...)
	}

	if len(allPruned) != 2 {
		t.Fatalf("expected 2 auto-pruned backups across 7 swaps, got %v", allPruned)
	}

	backups, _, err := ListBackups(homeDir, skill)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}

	if len(backups) != DefaultBackupRetention {
		t.Fatalf("expected %d retained backups after auto-prune, got %d", DefaultBackupRetention, len(backups))
	}

	if backups[0].Timestamp != "20261217T100700Z" || backups[len(backups)-1].Timestamp != "20261217T100300Z" {
		t.Fatalf("unexpected retained backup window: newest=%s oldest=%s", backups[0].Timestamp, backups[len(backups)-1].Timestamp)
	}
}

func TestSwapStoreEntry_ClockSkewPreservesNewBackup(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	storePath := SkillStorePath(homeDir, skill)
	writeTestSkillDir(t, storePath, skill, "current-body")

	// Seed 5 backups with timestamps in the future relative to the swap time.
	futureBase := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	for i := range DefaultBackupRetention {
		seedBackup(t, homeDir, skill, futureBase.Add(time.Duration(i)*time.Minute), schema.ReasonUpdate, schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: testLibHashABC,
			InstalledAt: testLibTimeStr,
			UpdatedAt:   testLibTimeStr,
		}, "future")
	}

	stage, err := NewStageDir(homeDir)
	if err != nil {
		t.Fatalf("NewStageDir: %v", err)
	}

	defer func() { _ = stage.Cleanup() }()

	stagedSkill := filepath.Join(stage.Path, "skill")
	writeTestSkillDir(t, stagedSkill, skill, "new-body")

	lf := schema.NewLockFile()
	existing := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
		UpdatedAt:   testLibTimeStr,
	}
	lf.Skills[skill] = existing

	// Swap with an older clock timestamp; the newly created backup must NOT be self-pruned.
	olderNow := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	res, err := SwapStoreEntry(SwapRequest{
		HomeDir:       homeDir,
		Skill:         skill,
		StagedDir:     stagedSkill,
		TargetKind:    schema.KindAuthored,
		BackupReason:  schema.ReasonPreRestore,
		ExistingEntry: &existing,
		NewEntry:      existing,
		Now:           olderNow,
	}, lf)
	if err != nil {
		t.Fatalf("SwapStoreEntry: %v", err)
	}

	if warns := res.Deferred.Cleanup(); len(warns) != 0 {
		t.Fatalf("Deferred.Cleanup warnings: %v", warns)
	}

	if _, err := os.Stat(res.BackupDir); err != nil {
		t.Fatalf("newly created backup was self-pruned under clock skew: %v", err)
	}

	backups, _, err := ListBackups(homeDir, skill)
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}

	if len(backups) != DefaultBackupRetention {
		t.Fatalf("expected exactly %d retained backups under clock skew, got %d", DefaultBackupRetention, len(backups))
	}
}

func TestSwapStoreEntry_ReconcilesDriftedSymlinkBackupEntry(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	externalDir := filepath.Join(t.TempDir(), "ext-target")
	writeTestSkillDir(t, externalDir, skill, "external-content")

	if err := os.MkdirAll(StoreDir(homeDir), 0o700); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	// Store on disk is a symlink, while ExistingEntry claims authored.
	if err := os.Symlink(externalDir, SkillStorePath(homeDir, skill)); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	stage, err := NewStageDir(homeDir)
	if err != nil {
		t.Fatalf("NewStageDir: %v", err)
	}

	defer func() { _ = stage.Cleanup() }()

	stagedSkill := filepath.Join(stage.Path, "skill")
	writeTestSkillDir(t, stagedSkill, skill, "replacement")

	driftedExisting := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
		UpdatedAt:   testLibTimeStr,
	}

	lf := schema.NewLockFile()
	lf.Skills[skill] = driftedExisting

	res, err := SwapStoreEntry(SwapRequest{
		HomeDir:       homeDir,
		Skill:         skill,
		StagedDir:     stagedSkill,
		TargetKind:    schema.KindAuthored,
		BackupReason:  schema.ReasonPreRestore,
		ExistingEntry: &driftedExisting,
		NewEntry:      driftedExisting,
		Now:           time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC),
	}, lf)
	if err != nil {
		t.Fatalf("SwapStoreEntry: %v", err)
	}

	rec, err := SelectBackup(homeDir, skill, res.BackupTimestamp)
	if err != nil {
		t.Fatalf("SelectBackup: %v", err)
	}

	if rec.Kind != schema.KindLinked || rec.Entry.Path != externalDir {
		t.Fatalf("expected reconciled linked backup pointing to %q, got kind=%q path=%q", externalDir, rec.Kind, rec.Entry.Path)
	}
}

func TestSwapStoreEntry_RollbackOnSaveLockFailure(t *testing.T) {
	t.Parallel()

	t.Run("existing regular dir restored and lockfile map reverted", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		skill := testLibSkillAlpha
		storePath := SkillStorePath(homeDir, skill)
		writeTestSkillDir(t, storePath, skill, "original-regular")

		// Place a directory at lock.json so schema.SaveLockFile fails after step 2.
		if err := os.MkdirAll(LockFilePath(homeDir), 0o700); err != nil {
			t.Fatalf("mkdir lock.json blocker: %v", err)
		}

		stage, err := NewStageDir(homeDir)
		if err != nil {
			t.Fatalf("NewStageDir: %v", err)
		}

		defer func() { _ = stage.Cleanup() }()

		stagedSkill := filepath.Join(stage.Path, "skill")
		writeTestSkillDir(t, stagedSkill, skill, "replacement-body")

		origEntry := schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: testLibHashABC,
			InstalledAt: testLibTimeStr,
			UpdatedAt:   testLibTimeStr,
		}
		lf := schema.NewLockFile()
		lf.Skills[skill] = origEntry

		_, err = SwapStoreEntry(SwapRequest{
			HomeDir:       homeDir,
			Skill:         skill,
			StagedDir:     stagedSkill,
			TargetKind:    schema.KindAuthored,
			BackupReason:  schema.ReasonPreRestore,
			ExistingEntry: &origEntry,
			NewEntry: schema.LockEntry{
				Kind:        schema.KindAuthored,
				ContentHash: "sha256:new",
				InstalledAt: testLibTimeStr,
				UpdatedAt:   testLibTimeStr,
			},
		}, lf)
		if err == nil {
			t.Fatalf("expected SaveLockFile failure")
		}

		data, readErr := fsx.ReadFileContained(storePath, "SKILL.md")
		if readErr != nil || !strings.Contains(string(data), "original-regular") {
			t.Fatalf("original store dir not restored on SaveLockFile rollback: err=%v data=%q", readErr, string(data))
		}

		if lf.Skills[skill].ContentHash != testLibHashABC {
			t.Fatalf("in-memory lockfile entry not reverted: %+v", lf.Skills[skill])
		}
	})

	t.Run("new linked install removed when store was absent", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		skill := testLibSkillAlpha
		extDir := filepath.Join(t.TempDir(), "ext-skill")
		writeTestSkillDir(t, extDir, skill, "ext-body")

		if err := os.MkdirAll(LockFilePath(homeDir), 0o700); err != nil {
			t.Fatalf("mkdir lock.json blocker: %v", err)
		}

		lf := schema.NewLockFile()

		_, err := SwapStoreEntry(SwapRequest{
			HomeDir:    homeDir,
			Skill:      skill,
			LinkTarget: extDir,
			TargetKind: schema.KindLinked,
			NewEntry: schema.LockEntry{
				Kind:        schema.KindLinked,
				Path:        extDir,
				InstalledAt: testLibTimeStr,
			},
		}, lf)
		if err == nil {
			t.Fatalf("expected SaveLockFile failure")
		}

		if _, statErr := os.Lstat(SkillStorePath(homeDir, skill)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected installed symlink removed on rollback, got err=%v", statErr)
		}

		if _, exists := lf.Skills[skill]; exists {
			t.Fatalf("expected in-memory lockfile entry deleted on rollback")
		}
	})
}

func TestSwapStoreEntry_NoBackupCleansTempAside(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	storePath := SkillStorePath(homeDir, skill)
	writeTestSkillDir(t, storePath, skill, "old-version")

	stage, err := NewStageDir(homeDir)
	if err != nil {
		t.Fatalf("NewStageDir: %v", err)
	}

	defer func() { _ = stage.Cleanup() }()

	stagedSkill := filepath.Join(stage.Path, "skill")
	writeTestSkillDir(t, stagedSkill, skill, "new-version")

	lf := schema.NewLockFile()

	res, err := SwapStoreEntry(SwapRequest{
		HomeDir:    homeDir,
		Skill:      skill,
		StagedDir:  stagedSkill,
		TargetKind: schema.KindAuthored,
		NewEntry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: testLibHashABC,
			InstalledAt: testLibTimeStr,
			UpdatedAt:   testLibTimeStr,
		},
	}, lf)
	if err != nil {
		t.Fatalf("SwapStoreEntry without backup: %v", err)
	}

	if res.BackupDir != "" || res.BackupTimestamp != "" {
		t.Fatalf("expected empty backup fields, got %+v", res)
	}

	// Temp-aside directory must remain until Deferred.Cleanup() runs outside the lock.
	preEntries, err := os.ReadDir(StoreDir(homeDir))
	if err != nil {
		t.Fatalf("readdir store before cleanup: %v", err)
	}

	if len(preEntries) != 2 {
		t.Fatalf("expected store skill + deferred swap-aside before Cleanup(), got %d entries", len(preEntries))
	}

	if warns := res.Deferred.Cleanup(); len(warns) != 0 {
		t.Fatalf("Deferred.Cleanup warnings: %v", warns)
	}

	entries, err := os.ReadDir(StoreDir(homeDir))
	if err != nil {
		t.Fatalf("readdir store: %v", err)
	}

	if len(entries) != 1 || entries[0].Name() != skill {
		t.Fatalf("expected only %q in store (no leftover swap-aside), got %d entries", skill, len(entries))
	}
}

func TestSwapStoreEntry_RejectsMismatchedKindAndRegularFileStore(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	lf := schema.NewLockFile()

	_, err := SwapStoreEntry(SwapRequest{
		HomeDir:    homeDir,
		Skill:      skill,
		LinkTarget: filepath.Join(t.TempDir(), "ext"),
		TargetKind: schema.KindLinked,
		NewEntry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			InstalledAt: testLibTimeStr,
		},
	}, lf)
	if err == nil || !strings.Contains(err.Error(), "does not match lock entry kind") {
		t.Fatalf("expected TargetKind mismatch error, got %v", err)
	}

	if err := os.MkdirAll(StoreDir(homeDir), 0o700); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	if err := os.WriteFile(SkillStorePath(homeDir, skill), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}

	stage, err := NewStageDir(homeDir)
	if err != nil {
		t.Fatalf("NewStageDir: %v", err)
	}

	defer func() { _ = stage.Cleanup() }()

	stagedSkill := filepath.Join(stage.Path, "skill")
	writeTestSkillDir(t, stagedSkill, skill, "v1")

	_, err = SwapStoreEntry(SwapRequest{
		HomeDir:    homeDir,
		Skill:      skill,
		StagedDir:  stagedSkill,
		TargetKind: schema.KindAuthored,
		NewEntry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			InstalledAt: testLibTimeStr,
		},
	}, lf)
	if err == nil || !strings.Contains(err.Error(), "neither a directory nor a symlink") {
		t.Fatalf("expected regular-file store error, got %v", err)
	}
}

func TestSwapStoreEntry_RejectsSymlinkedStoreAncestorAndRollsBackLinkedStore(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	outside := t.TempDir()

	if err := os.Symlink(outside, StoreDir(homeDir)); err != nil {
		t.Fatalf("symlink store: %v", err)
	}

	_, err := SwapStoreEntry(SwapRequest{
		HomeDir:    homeDir,
		Skill:      testLibSkillAlpha,
		LinkTarget: outside,
		TargetKind: schema.KindLinked,
		NewEntry: schema.LockEntry{
			Kind:        schema.KindLinked,
			Path:        outside,
			InstalledAt: testLibTimeStr,
		},
	}, schema.NewLockFile())
	if err == nil || !strings.Contains(err.Error(), "must be a real directory") {
		t.Fatalf("expected symlinked store rejection, got %v", err)
	}

	homeDir2 := t.TempDir()
	extDir := filepath.Join(t.TempDir(), "ext-linked")
	writeTestSkillDir(t, extDir, testLibSkillAlpha, "ext")

	if err := os.MkdirAll(StoreDir(homeDir2), 0o700); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	if err := os.Symlink(extDir, SkillStorePath(homeDir2, testLibSkillAlpha)); err != nil {
		t.Fatalf("symlink existing store: %v", err)
	}

	if err := os.MkdirAll(LockFilePath(homeDir2), 0o700); err != nil {
		t.Fatalf("mkdir lock blocker: %v", err)
	}

	stage, err := NewStageDir(homeDir2)
	if err != nil {
		t.Fatalf("NewStageDir: %v", err)
	}

	defer func() { _ = stage.Cleanup() }()

	stagedSkill := filepath.Join(stage.Path, "skill")
	writeTestSkillDir(t, stagedSkill, testLibSkillAlpha, "copied")

	_, err = SwapStoreEntry(SwapRequest{
		HomeDir:      homeDir2,
		Skill:        testLibSkillAlpha,
		StagedDir:    stagedSkill,
		TargetKind:   schema.KindAuthored,
		BackupReason: schema.ReasonPreRestore,
		NewEntry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			InstalledAt: testLibTimeStr,
		},
	}, schema.NewLockFile())
	if err == nil {
		t.Fatalf("expected SaveLockFile failure")
	}

	target, readErr := os.Readlink(SkillStorePath(homeDir2, testLibSkillAlpha))
	if readErr != nil || target != extDir {
		t.Fatalf("expected original symlink %q restored on rollback, got target=%q err=%v", extDir, target, readErr)
	}
}
