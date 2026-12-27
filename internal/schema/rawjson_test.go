// Tests for raw-map JSON encoding/decoding, schemaVersion guards, and
// atomic non-colliding migration backups.

package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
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

	canonA := fsx.CanonicalPath(projA)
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

func TestBackupBeforeMigrationSameSecondCollision(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")
	mustWriteFile(t, cfgPath, `{"schemaVersion": 0}`+"\n", 0o600)

	now := time.Date(2026, 12, 17, 10, 15, 30, 0, time.UTC)

	first, err := BackupBeforeMigration(homeDir, cfgPath, 0, "", now)
	if err != nil {
		t.Fatalf("first backup: %v", err)
	}

	second, err := BackupBeforeMigration(homeDir, cfgPath, 0, "", now)
	if err != nil {
		t.Fatalf("second backup: %v", err)
	}

	if first == second {
		t.Fatalf("expected distinct paths on same-second collision, both got %q", first)
	}

	if filepath.Base(second) != "config-v0-20261217T101530Z-2.json" {
		t.Fatalf("second backup name = %q, want config-v0-20261217T101530Z-2.json", filepath.Base(second))
	}
}

func TestCheckSchemaVersionRejectsNullFloatStringNegative(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
	}{
		{name: "null", raw: `{"schemaVersion": null}`},
		{name: "float", raw: `{"schemaVersion": 1.5}`},
		{name: "string", raw: `{"schemaVersion": "1"}`},
		{name: "negative", raw: `{"schemaVersion": -1}`},
		{name: "missing", raw: `{}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfgPath := filepath.Join(t.TempDir(), "config.json")
			mustWriteFile(t, cfgPath, tc.raw, 0o600)

			if _, err := LoadConfig(cfgPath); !errors.Is(err, ErrCorruptJSON) {
				t.Fatalf("LoadConfig(%s) err = %v, want ErrCorruptJSON", tc.name, err)
			}
		})
	}
}

func TestLoadConfigRejectsNullTypedField(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	mustWriteFile(t, cfgPath, `{"schemaVersion": 1, "ignoreMode": null}`+"\n", 0o600)

	if _, err := LoadConfig(cfgPath); !errors.Is(err, ErrCorruptJSON) {
		t.Fatalf("LoadConfig with null ignoreMode err = %v, want ErrCorruptJSON", err)
	}
}

func TestEncodeJSONObjectSortsNestedUnknownKeys(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	initial := `{"schemaVersion": 1, "future": {"z": 1, "a": [{"b": 2, "a": 1}]}}` + "\n"
	mustWriteFile(t, cfgPath, initial, 0o600)

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	saved := mustReadFile(t, cfgPath)
	idxA := strings.Index(saved, `"a":`)
	idxZ := strings.Index(saved, `"z":`)

	if idxA < 0 || idxZ < 0 || idxA > idxZ {
		t.Fatalf("expected nested unknown keys sorted (a before z):\n%s", saved)
	}
}

func TestGuardWriteVersionFailClosed(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()

	if _, _, err := guardWriteVersion(filepath.Join(tmp, "neg.json"), -1); !errors.Is(err, ErrCorruptJSON) {
		t.Fatalf("negative version err = %v, want ErrCorruptJSON", err)
	}

	corruptPath := filepath.Join(tmp, "corrupt.json")
	mustWriteFile(t, corruptPath, "{broken", 0o600)

	if _, _, err := guardWriteVersion(corruptPath, CurrentSchemaVersion); !errors.Is(err, ErrCorruptJSON) {
		t.Fatalf("corrupt existing file err = %v, want ErrCorruptJSON", err)
	}

	target := filepath.Join(tmp, "real.json")
	mustWriteFile(t, target, `{"schemaVersion": 1}`+"\n", 0o600)

	linkPath := filepath.Join(tmp, "link.json")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if _, _, err := guardWriteVersion(linkPath, CurrentSchemaVersion); !errors.Is(err, ErrCorruptJSON) {
		t.Fatalf("symlink existing file err = %v, want ErrCorruptJSON", err)
	}
}

func TestBackupBeforeMigrationConcurrentSameSecondNoClobber(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")
	mustWriteFile(t, cfgPath, `{"schemaVersion": 0}`+"\n", 0o600)

	now := time.Date(2026, 12, 17, 10, 15, 30, 0, time.UTC)

	const workers = 6

	paths := make([]string, workers)
	errs := make([]error, workers)

	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			paths[i], errs[i] = BackupBeforeMigration(homeDir, cfgPath, 0, "", now)
		})
	}

	wg.Wait()

	seen := make(map[string]struct{}, workers)
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}

		if _, dup := seen[paths[i]]; dup {
			t.Fatalf("duplicate backup path claimed concurrently: %q", paths[i])
		}

		seen[paths[i]] = struct{}{}
	}
}

func TestSaveConfigDirectOverwriteOfV0CreatesMigrationBackup(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")
	mustWriteFile(t, cfgPath, `{"schemaVersion": 0}`+"\n", 0o600)

	// Saving a fresh Config without prior LoadConfig must still back up v0.
	if err := SaveConfig(cfgPath, NewConfig()); err != nil {
		t.Fatalf("SaveConfig direct overwrite v0: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(homeDir, "backups", "migrations"))
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "config-v0-") {
		t.Fatalf("expected direct overwrite migration backup, got %v (err=%v)", entries, err)
	}
}

func TestSaveConfigLoadedV0ToNewPathOrAlreadyMigratedSkipsBogusBackup(t *testing.T) {
	t.Parallel()

	home := t.TempDir()

	origPath := filepath.Join(home, "config.json")
	if err := os.WriteFile(origPath, []byte(`{"schemaVersion": 0, "editor": "vim"}`), 0o600); err != nil {
		t.Fatalf("write v0 config: %v", err)
	}

	cfg, err := LoadConfig(origPath)
	if err != nil {
		t.Fatalf("LoadConfig(v0) error = %v", err)
	}

	// Repro A: saving a v0-loaded config to a brand-new path must not fail with ENOENT.
	newHome := t.TempDir()

	newPath := filepath.Join(newHome, "config.json")
	if err := SaveConfig(newPath, cfg); err != nil {
		t.Fatalf("SaveConfig(newPath) error = %v", err)
	}

	// Repro B: if another process already migrated origPath to v1, saving must not
	// create a mislabeled v0 backup of the v1 file.
	if err := os.WriteFile(origPath, []byte(`{"schemaVersion": 1, "editor": "nano"}`), 0o600); err != nil {
		t.Fatalf("write v1 config: %v", err)
	}

	if err := SaveConfig(origPath, cfg); err != nil {
		t.Fatalf("SaveConfig(already-v1) error = %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(home, "backups"))
	if err == nil && len(entries) > 0 {
		t.Errorf("expected no pre-migration backup when disk is already v1, got %d entries", len(entries))
	}
}

func TestGuardWriteVersionValidationCases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		raw     string
		wantErr error
	}{
		{name: "empty", raw: "", wantErr: ErrCorruptJSON},
		{name: "whitespace", raw: "  \n\t ", wantErr: ErrCorruptJSON},
		{name: "array", raw: `[]`, wantErr: ErrCorruptJSON},
		{name: "null", raw: `null`, wantErr: ErrCorruptJSON},
		{name: "truncated", raw: `{"schemaVersion": 1, "skills": {`, wantErr: ErrCorruptJSON},
		{name: "trailing_object", raw: `{"schemaVersion": 1} {}`, wantErr: ErrCorruptJSON},
		{name: "trailing_garbage", raw: `{"schemaVersion": 1} junk`, wantErr: ErrCorruptJSON},
		{name: "duplicate_key", raw: `{"schemaVersion": 1, "schemaVersion": 1}`, wantErr: ErrCorruptJSON},
		{name: "duplicate_nested_key", raw: `{"schemaVersion": 1, "a": {"x": 1, "x": 2}}`, wantErr: ErrCorruptJSON},
		{name: "missing_version", raw: `{"skills": {}}`, wantErr: ErrCorruptJSON},
		{name: "null_version", raw: `{"schemaVersion": null}`, wantErr: ErrCorruptJSON},
		{name: "negative_version", raw: `{"schemaVersion": -1}`, wantErr: ErrCorruptJSON},
		{name: "float_version", raw: `{"schemaVersion": 1.5}`, wantErr: ErrCorruptJSON},
		{name: "string_version", raw: `{"schemaVersion": "1"}`, wantErr: ErrCorruptJSON},
		{name: "newer_version", raw: `{"schemaVersion": 2, "skills": {}}`, wantErr: ErrUnsupportedSchemaVersion},
		{name: "newer_version_corrupt_tail", raw: `{"schemaVersion": 2, "broken": `, wantErr: ErrCorruptJSON},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "doc.json")
			mustWriteFile(t, path, tc.raw, 0o600)

			_, _, err := guardWriteVersion(path, CurrentSchemaVersion)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("guardWriteVersion(%s) err = %v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestGuardWriteVersionAcceptsValidDocuments(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		raw     string
		wantVer int
	}{
		{
			name:    "v0_first_key",
			raw:     `{"schemaVersion": 0, "skills": {"alpha": {"kind": "git"}}}`,
			wantVer: 0,
		},
		{
			name:    "v1_last_key_after_nested_payload",
			raw:     `{"skills": {"alpha": {"kind": "git", "nested": [1, {"b": 2}]}}, "schemaVersion": 1}` + "\n",
			wantVer: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "doc.json")
			mustWriteFile(t, path, tc.raw, 0o600)

			gotVer, exists, err := guardWriteVersion(path, CurrentSchemaVersion)
			if err != nil {
				t.Fatalf("guardWriteVersion(%s) unexpected err = %v", tc.name, err)
			}

			if !exists {
				t.Fatalf("guardWriteVersion(%s) exists = false, want true", tc.name)
			}

			if gotVer != tc.wantVer {
				t.Fatalf("guardWriteVersion(%s) version = %d, want %d", tc.name, gotVer, tc.wantVer)
			}
		})
	}
}

func makeBenchmarkLockFile(entries int) *LockFile {
	lf := NewLockFile()
	for i := range entries {
		name := fmt.Sprintf("skill-%03d", i)
		lf.Skills[name] = LockEntry{
			Kind:         KindGit,
			Source:       fmt.Sprintf("https://github.com/acme/skills-%03d.git", i),
			Subpath:      "skills/" + name,
			Ref:          "v1.0.0",
			Pinned:       i%2 == 0,
			Commit:       "0123456789abcdef0123456789abcdef01234567",
			OriginalName: name,
			ContentHash:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			InstalledAt:  "2026-12-17T10:00:00Z",
			UpdatedAt:    "2026-12-17T10:15:30Z",
		}
	}

	return lf
}

func makeBenchmarkManifest(entries int) *Manifest {
	mode := IgnoreModeExclude
	m := NewManifest()
	m.IgnoreMode = &mode
	m.Targets = []string{".agents/skills", testTargetCursor}
	m.Profiles = []string{"core", "backend"}
	m.ProfileSnapshots = map[string][]string{
		"core":    {"skill-000", "skill-001", "skill-002"},
		"backend": {"skill-003", "skill-004", "skill-005"},
	}

	for i := range entries {
		name := fmt.Sprintf("skill-%03d", i)
		m.Enabled = append(m.Enabled, name)
		m.Sources[name] = SourceEntry{
			Source:  fmt.Sprintf("https://github.com/acme/skills-%03d.git", i),
			Subpath: "skills/" + name,
			Ref:     "v1.0.0",
		}
	}

	return m
}

func BenchmarkSaveLockFile(b *testing.B) {
	path := filepath.Join(b.TempDir(), "lock.json")
	lf := makeBenchmarkLockFile(300)

	if err := SaveLockFile(path, lf); err != nil {
		b.Fatalf("seed SaveLockFile: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		if err := SaveLockFile(path, lf); err != nil {
			b.Fatalf("SaveLockFile: %v", err)
		}
	}
}

func BenchmarkSaveManifest(b *testing.B) {
	dir := b.TempDir()
	homeDir := b.TempDir()
	path := filepath.Join(dir, "ars.json")
	m := makeBenchmarkManifest(300)

	if err := SaveManifest(path, homeDir, m); err != nil {
		b.Fatalf("seed SaveManifest: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		if err := SaveManifest(path, homeDir, m); err != nil {
			b.Fatalf("SaveManifest: %v", err)
		}
	}
}

func BenchmarkGuardWriteVersion(b *testing.B) {
	path := filepath.Join(b.TempDir(), "lock.json")
	lf := makeBenchmarkLockFile(300)

	if err := SaveLockFile(path, lf); err != nil {
		b.Fatalf("seed SaveLockFile: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		if _, _, err := guardWriteVersion(path, CurrentSchemaVersion); err != nil {
			b.Fatalf("guardWriteVersion: %v", err)
		}
	}
}
