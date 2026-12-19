package inspect_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/not-lucky/ars/internal/inspect"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

func TestProjectsExistingDeletedAndCorrupt(t *testing.T) {
	t.Parallel()

	homeDir, syncedProj := setupSyncedProject(t)

	outOfSyncProj := t.TempDir()
	m := schema.NewManifest()
	m.Targets = []string{testTargetDir}
	m.Enabled = []string{testSkillAlpha}
	saveTestManifest(t, homeDir, outOfSyncProj, m)

	corruptProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptProj, project.ManifestFilename), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt ars.json: %v", err)
	}

	deletedProj := filepath.Join(t.TempDir(), "removed-project")

	pf := schema.NewProjectsFile()
	pf.Projects[syncedProj] = schema.ProjectEntry{LastSynced: testTS1}
	pf.Projects[outOfSyncProj] = schema.ProjectEntry{LastSynced: testTS2}
	pf.Projects[corruptProj] = schema.ProjectEntry{LastSynced: testTS3}
	pf.Projects[deletedProj] = schema.ProjectEntry{LastSynced: testTS4}
	saveTestProjects(t, homeDir, pf)

	res, err := inspect.Projects(t.Context(), homeDir)
	if err != nil {
		t.Fatalf("Projects must not fail on deleted/corrupt entries: %v", err)
	}

	if !res.HasStale {
		t.Fatalf("HasStale = false, want true")
	}

	byPath := make(map[string]inspect.ProjectStatus, len(res.Projects))
	for _, p := range res.Projects {
		byPath[p.Path] = p
	}

	assertProjectStatus(t, byPath[syncedProj], true, true, 1, true)
	assertProjectStatus(t, byPath[outOfSyncProj], true, true, 1, false)
	assertProjectStatus(t, byPath[corruptProj], true, false, 0, false)
	assertProjectStatus(t, byPath[deletedProj], false, false, 0, false)
}

func assertProjectStatus(t *testing.T, p inspect.ProjectStatus, exists, valid bool, active int, inSync bool) {
	t.Helper()

	if p.Exists != exists || p.Valid != valid || p.ActiveCount != active || p.InSync != inSync {
		t.Fatalf("project %s = %+v, want exists=%v valid=%v active=%d inSync=%v", p.Path, p, exists, valid, active, inSync)
	}
}
