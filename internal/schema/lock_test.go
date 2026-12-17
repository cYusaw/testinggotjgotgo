// Tests for lock.json and backup lock-entry.json persistence, enum
// validation, unknown-key preservation, and migration backups.

package schema

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockFileMissingAndEmptySerialization(t *testing.T) {
	t.Parallel()

	lockPath := filepath.Join(t.TempDir(), "lock.json")

	empty, err := LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("LoadLockFile missing: %v", err)
	}

	if len(empty.Skills) != 0 {
		t.Fatalf("expected empty skills map, got %v", empty.Skills)
	}

	if err := SaveLockFile(lockPath, empty); err != nil {
		t.Fatalf("SaveLockFile empty: %v", err)
	}

	text := mustReadFile(t, lockPath)
	assertContainsAll(t, text, `"skills": {}`)
	assertContainsNone(t, text, "null")
	assertFileMode(t, lockPath, 0o600)
}

func TestLockFileRoundTripAndUnknownKeyPreservation(t *testing.T) {
	t.Parallel()

	lockPath := filepath.Join(t.TempDir(), "lock.json")
	raw := `{
  "schemaVersion": 1,
  "futureTop": "ok",
  "skills": {
    "pr-review": {
      "kind": "git",
      "source": "https://github.com/acme/skills.git",
      "subpath": "pr-review",
      "ref": "v1.0.0",
      "pinned": true,
      "commit": "0123456789abcdef0123456789abcdef01234567",
      "contentHash": "sha256:deadbeef",
      "installedAt": "2026-12-17T10:00:00Z",
      "updatedAt": "2026-12-17T10:00:00Z",
      "futureSkillField": 7
    }
  }
}
`

	mustWriteFile(t, lockPath, raw, 0o600)

	lf, err := LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	entry := lf.Skills["pr-review"]
	if entry.Kind != KindGit || !entry.Pinned || entry.Subpath != "pr-review" {
		t.Fatalf("unexpected entry: %+v", entry)
	}

	if err := SaveLockFile(lockPath, lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	saved := mustReadFile(t, lockPath)
	assertContainsAll(t, saved, `"futureTop": "ok"`, `"futureSkillField": 7`, `"pinned": true`)
	assertFileMode(t, lockPath, 0o600)
}

func TestBackupEntryRoundTripAndUnknownKeys(t *testing.T) {
	t.Parallel()

	entryPath := filepath.Join(t.TempDir(), "lock-entry.json")
	raw := `{
  "schemaVersion": 1,
  "skill": "pr-review",
  "reason": "update",
  "backedUpAt": "2026-12-17T10:15:00Z",
  "futureBackupKey": true,
  "entry": {
    "kind": "local",
    "sourcePath": "/tmp/src",
    "originalName": "PR_Review",
    "contentHash": "sha256:abc",
    "installedAt": "2026-12-17T09:00:00Z",
    "updatedAt": "2026-12-17T09:00:00Z",
    "futureNested": "yes"
  }
}
`

	mustWriteFile(t, entryPath, raw, 0o600)

	be, err := LoadBackupEntry(entryPath)
	if err != nil {
		t.Fatalf("LoadBackupEntry: %v", err)
	}

	if be.Skill != "pr-review" || be.Reason != ReasonUpdate || be.Entry.OriginalName != "PR_Review" {
		t.Fatalf("unexpected backup entry: %+v", be)
	}

	if err := SaveBackupEntry(entryPath, be); err != nil {
		t.Fatalf("SaveBackupEntry: %v", err)
	}

	saved := mustReadFile(t, entryPath)
	assertContainsAll(t, saved, `"futureBackupKey": true`, `"futureNested": "yes"`)

	if _, err := LoadBackupEntry(filepath.Join(t.TempDir(), "missing.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected ErrNotExist for missing backup entry, got %v", err)
	}
}

func TestLockFileAndBackupEntryValidationAndMigration(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	lockPath := filepath.Join(homeDir, "lock.json")

	mustWriteFile(t, lockPath, `{"schemaVersion": 1, "skills": {"a": {"kind": "bogus"}}}`+"\n", 0o600)

	if _, err := LoadLockFile(lockPath); !errors.Is(err, ErrCorruptJSON) {
		t.Fatalf("LoadLockFile invalid kind err = %v, want ErrCorruptJSON", err)
	}

	// LockFile v0 -> v1 migration backup.
	mustWriteFile(t, lockPath, `{"schemaVersion": 0, "skills": {}}`+"\n", 0o600)

	lf, err := LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("LoadLockFile v0: %v", err)
	}

	if err := SaveLockFile(lockPath, lf); err != nil {
		t.Fatalf("SaveLockFile v0->v1: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(homeDir, "backups", "migrations"))
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "lock-v0-") {
		t.Fatalf("unexpected lock migration backups: %v (err=%v)", entries, err)
	}
}

func TestBackupEntryValidationAndMigration(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// BackupEntry validation.
	invalidBackups := []struct {
		name string
		raw  string
	}{
		{name: "invalid reason", raw: `{"schemaVersion":1,"skill":"a","reason":"bogus","backedUpAt":"2026-12-17T10:00:00Z","entry":{"kind":"git"}}`},
		{name: "missing skill", raw: `{"schemaVersion":1,"reason":"update","backedUpAt":"2026-12-17T10:00:00Z","entry":{"kind":"git"}}`},
		{name: "missing backedUpAt", raw: `{"schemaVersion":1,"skill":"a","reason":"update","entry":{"kind":"git"}}`},
		{name: "missing entry", raw: `{"schemaVersion":1,"skill":"a","reason":"update","backedUpAt":"2026-12-17T10:00:00Z"}`},
	}

	for _, tc := range invalidBackups {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bp := filepath.Join(t.TempDir(), "lock-entry.json")
			mustWriteFile(t, bp, tc.raw+"\n", 0o600)

			if _, err := LoadBackupEntry(bp); !errors.Is(err, ErrCorruptJSON) {
				t.Fatalf("LoadBackupEntry(%s) err = %v, want ErrCorruptJSON", tc.name, err)
			}
		})
	}

	// BackupEntry v0 -> v1 migration backup under <homeDir>/backups/migrations/.
	bePath := filepath.Join(homeDir, "backups", "skills", "a-20261217T100000Z", "lock-entry.json")
	if err := os.MkdirAll(filepath.Dir(bePath), 0o700); err != nil {
		t.Fatalf("mkdir backup skill dir: %v", err)
	}

	mustWriteFile(
		t,
		bePath,
		`{"schemaVersion":0,"skill":"a","reason":"update","backedUpAt":"2026-12-17T10:00:00Z","entry":{"kind":"git"}}`+"\n",
		0o600,
	)

	be, err := LoadBackupEntry(bePath)
	if err != nil {
		t.Fatalf("LoadBackupEntry v0: %v", err)
	}

	if err := SaveBackupEntry(bePath, be); err != nil {
		t.Fatalf("SaveBackupEntry v0->v1: %v", err)
	}

	migEntries, err := os.ReadDir(filepath.Join(homeDir, "backups", "migrations"))
	if err != nil || len(migEntries) != 1 || !strings.HasPrefix(migEntries[0].Name(), "lock-entry-v0-") {
		t.Fatalf("expected 1 lock-entry migration backup, got %v (err=%v)", migEntries, err)
	}
}

func TestLoadLockFileRejectsPathTraversalSkillKey(t *testing.T) {
	t.Parallel()

	lockPath := filepath.Join(t.TempDir(), "lock.json")
	if err := os.WriteFile(lockPath, []byte(`{"schemaVersion":1,"skills":{"../../outside":{"kind":"authored"}}}`), 0o600); err != nil {
		t.Fatalf("write lock.json: %v", err)
	}

	if _, err := LoadLockFile(lockPath); !errors.Is(err, ErrCorruptJSON) {
		t.Errorf("LoadLockFile(traversal key) = %v, want ErrCorruptJSON", err)
	}
}

func TestSaveLockFileAndBackupEntryRejectInvalidSkillName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	lf := NewLockFile()
	lf.Skills["../../outside"] = LockEntry{Kind: KindAuthored}

	if err := SaveLockFile(filepath.Join(dir, "lock.json"), lf); !errors.Is(err, ErrCorruptJSON) {
		t.Errorf("SaveLockFile(traversal key) = %v, want ErrCorruptJSON", err)
	}

	backupPath := filepath.Join(dir, "lock-entry.json")
	raw := `{"schemaVersion":1,"skill":"../../outside","reason":"remove","backedUpAt":"2026-04-12T00:00:00Z","entry":{"kind":"authored"}}`

	if err := os.WriteFile(backupPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write lock-entry.json: %v", err)
	}

	if _, err := LoadBackupEntry(backupPath); !errors.Is(err, ErrCorruptJSON) {
		t.Errorf("LoadBackupEntry(traversal skill) = %v, want ErrCorruptJSON", err)
	}
}
