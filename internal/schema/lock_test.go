package schema

import (
	"errors"
	"os"
	"path/filepath"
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
