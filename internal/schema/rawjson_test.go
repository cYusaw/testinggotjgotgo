package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testTargetCursor = ".cursor/skills"

func mustReadFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // test fixture path inside t.TempDir()
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return string(data)
}

func mustWriteFile(t *testing.T, path, content string, perm fs.FileMode) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func assertFileMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}

	if perm := info.Mode().Perm(); perm != want {
		t.Fatalf("%s mode = %o, want %o", path, perm, want)
	}
}

func assertContainsAll(t *testing.T, text string, wants ...string) {
	t.Helper()

	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q:\n%s", want, text)
		}
	}
}

func assertContainsNone(t *testing.T, text string, forbidden ...string) {
	t.Helper()

	for _, item := range forbidden {
		if strings.Contains(text, item) {
			t.Errorf("text unexpectedly contains %q:\n%s", item, text)
		}
	}
}

func TestBackupBeforeMigrationLibraryFile(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")
	content := "{\n  \"schemaVersion\": 0\n}\n"

	mustWriteFile(t, cfgPath, content, 0o600)

	now := time.Date(2026, 12, 17, 10, 15, 30, 0, time.UTC)

	backupPath, err := BackupBeforeMigration(homeDir, cfgPath, 0, "", now)
	if err != nil {
		t.Fatalf("BackupBeforeMigration: %v", err)
	}

	wantPath := filepath.Join(homeDir, "backups", "migrations", "config-v0-20261217T101530Z.json")
	if backupPath != wantPath {
		t.Fatalf("backupPath = %q, want %q", backupPath, wantPath)
	}

	if got := mustReadFile(t, backupPath); got != content {
		t.Fatalf("backup content = %q, want %q", got, content)
	}

	assertFileMode(t, backupPath, 0o600)
}

func TestBackupBeforeMigrationManifestPrefix(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projA := filepath.Join(t.TempDir(), "proj-a")
	projB := filepath.Join(t.TempDir(), "proj-b")

	for _, dir := range []string{projA, projB} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	manifestA := filepath.Join(projA, "ars.json")
	manifestB := filepath.Join(projB, "ars.json")
	raw := "{\"schemaVersion\": 0}\n"

	mustWriteFile(t, manifestA, raw, 0o644)
	mustWriteFile(t, manifestB, raw, 0o644)

	now := time.Date(2026, 12, 17, 10, 15, 30, 0, time.UTC)

	bA, err := BackupBeforeMigration(homeDir, manifestA, 0, projA, now)
	if err != nil {
		t.Fatalf("backup A: %v", err)
	}

	bB, err := BackupBeforeMigration(homeDir, manifestB, 0, projB, now)
	if err != nil {
		t.Fatalf("backup B: %v", err)
	}

	if bA == bB {
		t.Fatalf("expected distinct migration backup names for different projects, both got %q", bA)
	}

	canonA := canonicalizePath(projA)
	sumA := sha256.Sum256([]byte(canonA))
	wantPrefix := hex.EncodeToString(sumA[:4]) + "-ars-v0-20261217T101530Z.json"

	if filepath.Base(bA) != wantPrefix {
		t.Fatalf("base(bA) = %q, want %q", filepath.Base(bA), wantPrefix)
	}
}

func TestUnsupportedVersionErrorFormatting(t *testing.T) {
	t.Parallel()

	err := &UnsupportedVersionError{
		Path:         "/tmp/config.json",
		Found:        99,
		MaxSupported: CurrentSchemaVersion,
	}

	if !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatal("expected errors.Is(err, ErrUnsupportedSchemaVersion) to be true")
	}

	assertContainsAll(t, err.Error(), "/tmp/config.json", "99", "1", "ars --version")
}

func TestDecodeJSONObjectRejectsInvalidInputs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "whitespace", raw: "   \n"},
		{name: "array", raw: "[]"},
		{name: "null", raw: "null"},
		{name: "truncated", raw: `{"schemaVersion": 1`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := decodeJSONObject("test.json", []byte(tc.raw)); !errors.Is(err, ErrCorruptJSON) {
				t.Fatalf("got err %v, want ErrCorruptJSON", err)
			}
		})
	}
}
