package inspect_test

import (
	"encoding/json/v2"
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

	if !res.HasStale || !res.HasInvalid {
		t.Fatalf("HasStale=%v HasInvalid=%v, want true/true", res.HasStale, res.HasInvalid)
	}

	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal ProjectsResult: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal ProjectsResult: %v", err)
	}

	if _, exists := decoded["hasStale"]; exists {
		t.Fatalf("hasStale must not serialize to JSON")
	}

	if _, exists := decoded["hasInvalid"]; exists {
		t.Fatalf("hasInvalid must not serialize to JSON")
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

func TestProjectsEmpty(t *testing.T) {
	t.Parallel()

	emptyHome := t.TempDir()

	emptyRes, err := inspect.Projects(t.Context(), emptyHome)
	if err != nil {
		t.Fatalf("Projects empty: %v", err)
	}

	if len(emptyRes.Projects) != 0 || emptyRes.HasStale || emptyRes.HasInvalid {
		t.Fatalf("empty Projects = %+v, want empty/false/false", emptyRes)
	}

	rawEmpty, err := json.Marshal(emptyRes)
	if err != nil {
		t.Fatalf("marshal empty ProjectsResult: %v", err)
	}

	if string(rawEmpty) != `{"projects":[]}` {
		t.Fatalf("empty ProjectsResult JSON = %s, want {\"projects\":[]}", string(rawEmpty))
	}
}

func TestProjectsCleanAndCorruptOnly(t *testing.T) {
	t.Parallel()

	homeDir, syncedProj := setupSyncedProject(t)
	pf := schema.NewProjectsFile()
	pf.Projects[syncedProj] = schema.ProjectEntry{LastSynced: testTS1}
	saveTestProjects(t, homeDir, pf)

	cleanRes, err := inspect.Projects(t.Context(), homeDir)
	if err != nil {
		t.Fatalf("Projects clean: %v", err)
	}

	if cleanRes.HasStale || cleanRes.HasInvalid {
		t.Fatalf("clean HasStale=%v HasInvalid=%v, want false/false", cleanRes.HasStale, cleanRes.HasInvalid)
	}

	corruptProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptProj, project.ManifestFilename), []byte("{bad"), 0o600); err != nil {
		t.Fatalf("write corrupt manifest: %v", err)
	}

	pf2 := schema.NewProjectsFile()
	pf2.Projects[corruptProj] = schema.ProjectEntry{LastSynced: testTS1}
	saveTestProjects(t, homeDir, pf2)

	corruptRes, err := inspect.Projects(t.Context(), homeDir)
	if err != nil {
		t.Fatalf("Projects corrupt-only: %v", err)
	}

	if corruptRes.HasStale || !corruptRes.HasInvalid {
		t.Fatalf("corrupt-only HasStale=%v HasInvalid=%v, want false/true", corruptRes.HasStale, corruptRes.HasInvalid)
	}
}

func assertProjectStatus(t *testing.T, p inspect.ProjectStatus, exists, valid bool, active int, inSync bool) {
	t.Helper()

	if p.Exists != exists || p.Valid != valid || p.ActiveCount != active || p.InSync != inSync {
		t.Fatalf("project %s = %+v, want exists=%v valid=%v active=%d inSync=%v", p.Path, p, exists, valid, active, inSync)
	}
}
