// Tests for projects.json persistence, unknown-key preservation, and
// schemaVersion migration backups.

package schema

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectsFileRoundTripAndUnknownKeys(t *testing.T) {
	t.Parallel()

	projPath := filepath.Join(t.TempDir(), "projects.json")

	pf, err := LoadProjectsFile(projPath)
	if err != nil {
		t.Fatalf("LoadProjectsFile missing: %v", err)
	}

	if err := SaveProjectsFile(projPath, pf); err != nil {
		t.Fatalf("SaveProjectsFile empty: %v", err)
	}

	assertContainsAll(t, mustReadFile(t, projPath), `"projects": {}`)

	raw := `{
  "schemaVersion": 1,
  "futureTop": 123,
  "projects": {
    "/workspace/app": {
      "lastSynced": "2026-12-17T10:00:00Z",
      "futureProjKey": "kept"
    }
  }
}
`

	mustWriteFile(t, projPath, raw, 0o600)

	loaded, err := LoadProjectsFile(projPath)
	if err != nil {
		t.Fatalf("LoadProjectsFile: %v", err)
	}

	if loaded.Projects["/workspace/app"].LastSynced != "2026-12-17T10:00:00Z" {
		t.Fatalf("unexpected project entry: %+v", loaded.Projects["/workspace/app"])
	}

	if err := SaveProjectsFile(projPath, loaded); err != nil {
		t.Fatalf("SaveProjectsFile: %v", err)
	}

	assertContainsAll(t, mustReadFile(t, projPath), `"futureTop": 123`, `"futureProjKey": "kept"`)
	assertFileMode(t, projPath, 0o600)
}

func TestProjectsFileMigratesOlderVersionWithBackup(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projPath := filepath.Join(homeDir, "projects.json")
	mustWriteFile(t, projPath, `{"schemaVersion": 0, "projects": {}}`+"\n", 0o600)

	pf, err := LoadProjectsFile(projPath)
	if err != nil {
		t.Fatalf("LoadProjectsFile v0: %v", err)
	}

	if err := SaveProjectsFile(projPath, pf); err != nil {
		t.Fatalf("SaveProjectsFile v0->v1: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(homeDir, "backups", "migrations"))
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "projects-v0-") {
		t.Fatalf("unexpected projects migration backups: %v (err=%v)", entries, err)
	}
}
