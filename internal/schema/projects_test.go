package schema

import (
	"path/filepath"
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
