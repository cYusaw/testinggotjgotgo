// Tests for lock.json and backup lock-entry.json persistence, enum
// validation, unknown-key preservation, and migration backups.

package schema

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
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

	if err := SaveBackupEntry(entryPath, filepath.Dir(entryPath), be); err != nil {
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

	if err := SaveBackupEntry(bePath, homeDir, be); err != nil {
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

func TestLockEntry_Equal(t *testing.T) {
	t.Parallel()

	base := LockEntry{
		Kind:        KindGit,
		Source:      "https://example.com/repo.git",
		Ref:         "main",
		ContentHash: "sha256:abc",
		InstalledAt: "2026-12-17T10:00:00Z",
	}

	same := base
	if !base.Equal(same) {
		t.Fatalf("expected identical LockEntry to be equal")
	}

	diffKind := base

	diffKind.Kind = KindLocal
	if base.Equal(diffKind) {
		t.Fatalf("expected different Kind to be unequal")
	}

	// Canonical JSON equality for unknown extra fields (whitespace + key order).
	dir := t.TempDir()
	p1 := filepath.Join(dir, "lock1.json")
	p2 := filepath.Join(dir, "lock2.json")
	p3 := filepath.Join(dir, "lock3.json")

	raw1 := `{"schemaVersion":1,"skills":{"alpha":{"kind":"authored","installedAt":"2026-12-17T10:00:00Z","meta":{"a":1,"b":2}}}}` + "\n"
	raw2 := `{"schemaVersion":1,"skills":{"alpha":{"kind":"authored","installedAt":"2026-12-17T10:00:00Z","meta":{ "b" : 2 , "a" : 1 }}}}` + "\n"
	raw3 := `{"schemaVersion":1,"skills":{"alpha":{"kind":"authored","installedAt":"2026-12-17T10:00:00Z","meta":{"a":1,"b":3}}}}` + "\n"

	for path, body := range map[string]string{p1: raw1, p2: raw2, p3: raw3} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	lf1, err := LoadLockFile(p1)
	if err != nil {
		t.Fatalf("load lock1: %v", err)
	}

	lf2, err := LoadLockFile(p2)
	if err != nil {
		t.Fatalf("load lock2: %v", err)
	}

	lf3, err := LoadLockFile(p3)
	if err != nil {
		t.Fatalf("load lock3: %v", err)
	}

	if !lf1.Skills["alpha"].Equal(lf2.Skills["alpha"]) {
		t.Fatalf("expected reformatted JSON extra field to be equal")
	}

	if lf1.Skills["alpha"].Equal(lf3.Skills["alpha"]) {
		t.Fatalf("expected modified JSON extra field to be unequal")
	}
}

func TestLoadBackupEntryRejectsSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	target := filepath.Join(dir, "real.json")
	if err := os.WriteFile(target, []byte(`{"schemaVersion":1}`), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}

	link := filepath.Join(dir, "lock-entry.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	if _, err := LoadBackupEntry(link); err == nil {
		t.Fatal("LoadBackupEntry(symlink) = nil error, want non-regular file error")
	}
}

func TestLoadLockFileStreamingCorruptInputs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "whitespace", raw: "   \n\t "},
		{name: "top-level array", raw: `[]`},
		{name: "top-level null", raw: `null`},
		{name: "missing schemaVersion", raw: `{"skills":{}}`},
		{name: "null schemaVersion", raw: `{"schemaVersion":null,"skills":{}}`},
		{name: "negative schemaVersion", raw: `{"schemaVersion":-1,"skills":{}}`},
		{name: "string schemaVersion", raw: `{"schemaVersion":"1","skills":{}}`},
		{name: "null skills", raw: `{"schemaVersion":1,"skills":null}`},
		{name: "array skills", raw: `{"schemaVersion":1,"skills":[]}`},
		{name: "non-object skill entry", raw: `{"schemaVersion":1,"skills":{"alpha":"git"}}`},
		{name: "null skill entry", raw: `{"schemaVersion":1,"skills":{"alpha":null}}`},
		{name: "null kind", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":null}}}`},
		{name: "null source", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":"git","source":null}}}`},
		{name: "null pinned", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":"git","pinned":null}}}`},
		{name: "wrong type kind", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":123}}}`},
		{name: "wrong type source number", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":"git","source":123}}}`},
		{name: "wrong type source object", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":"git","source":{}}}}`},
		{name: "wrong type pinned string", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":"git","pinned":"true"}}}`},
		{name: "duplicate top-level key", raw: `{"schemaVersion":1,"schemaVersion":1,"skills":{}}`},
		{name: "duplicate skill key", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":"git"},"alpha":{"kind":"local"}}}`},
		{name: "duplicate entry field", raw: `{"schemaVersion":1,"skills":{"alpha":{"kind":"git","ref":"a","ref":"b"}}}`},
		{name: "trailing object", raw: `{"schemaVersion":1,"skills":{}} {}`},
		{name: "trailing garbage", raw: `{"schemaVersion":1,"skills":{}} trailing`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			lockPath := filepath.Join(t.TempDir(), "lock.json")
			mustWriteFile(t, lockPath, tc.raw, 0o600)

			if _, err := LoadLockFile(lockPath); !errors.Is(err, ErrCorruptJSON) {
				t.Fatalf("LoadLockFile(%s) err = %v, want ErrCorruptJSON", tc.name, err)
			}
		})
	}
}

func TestLoadLockFileNewerSchemaVersionAndFieldOrdering(t *testing.T) {
	t.Parallel()

	newerCases := []struct {
		name string
		raw  string
	}{
		{name: "empty skills", raw: `{"schemaVersion":2,"skills":{}}`},
		{name: "future kind after version", raw: `{"schemaVersion":2,"skills":{"alpha":{"kind":"oci"}}}`},
		{name: "version after skills", raw: `{"skills":{"alpha":{"kind":"git"}},"schemaVersion":2}`},
	}

	for _, tc := range newerCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			lockPath := filepath.Join(t.TempDir(), "lock.json")
			mustWriteFile(t, lockPath, tc.raw+"\n", 0o600)

			_, err := LoadLockFile(lockPath)

			verErr, ok := errors.AsType[*UnsupportedVersionError](err)
			if !ok || verErr.Found != 2 {
				t.Fatalf("LoadLockFile(%s) err = %v, want *UnsupportedVersionError(Found=2)", tc.name, err)
			}
		})
	}

	t.Run("valid version after skills", func(t *testing.T) {
		t.Parallel()

		lockPath := filepath.Join(t.TempDir(), "lock.json")
		mustWriteFile(t, lockPath, `{"skills":{"alpha":{"kind":"git","source":"https://example.com/repo.git","pinned":true}},"schemaVersion":1}`+"\n", 0o600)

		lf, err := LoadLockFile(lockPath)
		if err != nil {
			t.Fatalf("LoadLockFile: %v", err)
		}

		entry, ok := lf.Skills["alpha"]
		if !ok || entry.Kind != KindGit || entry.Source != "https://example.com/repo.git" || !entry.Pinned {
			t.Fatalf("unexpected entry: %+v (ok=%v)", entry, ok)
		}
	})

	t.Run("absent skills key returns empty map", func(t *testing.T) {
		t.Parallel()

		lockPath := filepath.Join(t.TempDir(), "lock.json")
		mustWriteFile(t, lockPath, `{"schemaVersion":1}`+"\n", 0o600)

		lf, err := LoadLockFile(lockPath)
		if err != nil {
			t.Fatalf("LoadLockFile: %v", err)
		}

		if lf.Skills == nil || len(lf.Skills) != 0 {
			t.Fatalf("expected non-nil empty Skills map, got %#v", lf.Skills)
		}
	})
}

func TestLockFileZeroExtraKeysRoundTripAndEqual(t *testing.T) {
	t.Parallel()

	lockPath := filepath.Join(t.TempDir(), "lock.json")
	raw := `{
  "schemaVersion": 1,
  "skills": {
    "alpha": {
      "contentHash": "sha256:abc",
      "installedAt": "2026-12-17T10:00:00Z",
      "kind": "authored"
    }
  }
}
`
	mustWriteFile(t, lockPath, raw, 0o600)

	lf, err := LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	if lf.extra != nil {
		t.Fatalf("expected lazy nil lf.extra when no unknown top-level keys exist, got %v", lf.extra)
	}

	entry := lf.Skills["alpha"]
	if entry.extra != nil {
		t.Fatalf("expected lazy nil entry.extra when no unknown entry keys exist, got %v", entry.extra)
	}

	withEmptyExtra := LockEntry{
		Kind:        KindAuthored,
		ContentHash: "sha256:abc",
		InstalledAt: "2026-12-17T10:00:00Z",
		extra:       map[string]jsontext.Value{},
	}
	if !entry.Equal(withEmptyExtra) || !withEmptyExtra.Equal(entry) {
		t.Fatalf("expected LockEntry.Equal to treat nil and empty extra maps identically")
	}

	if err := SaveLockFile(lockPath, lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	if saved := mustReadFile(t, lockPath); saved != raw {
		t.Fatalf("round-trip mismatch:\ngot:\n%s\nwant:\n%s", saved, raw)
	}
}

func BenchmarkLoadLockFile(b *testing.B) {
	lockPath := filepath.Join(b.TempDir(), "lock.json")
	lf := NewLockFile()

	for i := range 100 {
		name := fmt.Sprintf("skill-%03d", i)
		lf.Skills[name] = LockEntry{
			Kind:        KindGit,
			Source:      "https://github.com/acme/skills.git",
			Subpath:     name,
			Ref:         "main",
			Pinned:      i%2 == 0,
			Commit:      "0123456789abcdef0123456789abcdef01234567",
			ContentHash: fmt.Sprintf("sha256:%064x", i),
			InstalledAt: "2026-12-19T12:00:00Z",
			UpdatedAt:   "2026-12-19T12:00:00Z",
		}
	}

	if err := SaveLockFile(lockPath, lf); err != nil {
		b.Fatalf("SaveLockFile: %v", err)
	}

	b.ReportAllocs()

	for b.Loop() {
		loaded, err := LoadLockFile(lockPath)
		if err != nil {
			b.Fatalf("LoadLockFile: %v", err)
		}

		if len(loaded.Skills) != 100 {
			b.Fatalf("len(loaded.Skills) = %d, want 100", len(loaded.Skills))
		}
	}
}
