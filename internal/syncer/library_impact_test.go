package syncer_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/syncer"
)

func TestAddForcePopulatesAffectedProjectsAndPreflightsRegistry(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	if _, err := project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{schema.DefaultTarget},
	}); err != nil {
		t.Fatalf("project.Init: %v", err)
	}

	srcDir := filepath.Join(t.TempDir(), "add-impact-skill")
	writeSkillFixture(t, srcDir, "add-impact-skill", "v1 body")

	if _, err := syncer.Add(t.Context(), library.AddOptions{
		HomeDir:   homeDir,
		RawSource: srcDir,
		Yes:       true,
	}); err != nil {
		t.Fatalf("initial syncer.Add: %v", err)
	}

	if _, err := project.Enable(t.Context(), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{"add-impact-skill"},
	}); err != nil {
		t.Fatalf("project.Enable: %v", err)
	}

	writeSkillFixture(t, srcDir, "add-impact-skill", "v2 body")

	forceRes, err := syncer.Add(t.Context(), library.AddOptions{
		HomeDir:   homeDir,
		RawSource: srcDir,
		Force:     true,
		Yes:       true,
	})
	if err != nil {
		t.Fatalf("force syncer.Add: %v", err)
	}

	if len(forceRes.Skills) != 1 || !slices.Contains(forceRes.Skills[0].AffectedProjects, projDir) {
		t.Fatalf("expected AffectedProjects to contain %q, got %+v", projDir, forceRes.Skills)
	}

	// Corrupt projects.json must fail preflight before mutating the store.
	writeSkillFixture(t, srcDir, "add-impact-skill", "v3 body")

	if err := os.WriteFile(filepath.Join(homeDir, schema.ProjectsFilename), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("corrupt projects.json: %v", err)
	}

	if _, err := syncer.Add(t.Context(), library.AddOptions{
		HomeDir:   homeDir,
		RawSource: srcDir,
		Force:     true,
		Yes:       true,
	}); err == nil {
		t.Fatal("expected preflight error for corrupt projects.json on force add")
	}

	storeContent, err := os.ReadFile(filepath.Join(library.SkillStorePath(homeDir, "add-impact-skill"), "SKILL.md"))
	if err != nil {
		t.Fatalf("read store SKILL.md: %v", err)
	}

	if strings.Contains(string(storeContent), "v3 body") {
		t.Fatal("store must not be mutated when projects.json preflight fails")
	}
}

func TestLinkForcePopulatesAffectedProjectsAndPreflightsRegistry(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	if _, err := project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{schema.DefaultTarget},
	}); err != nil {
		t.Fatalf("project.Init: %v", err)
	}

	srcV1 := filepath.Join(t.TempDir(), "link-impact-skill")
	writeSkillFixture(t, srcV1, "link-impact-skill", "v1 body")

	if _, err := syncer.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: srcV1,
	}); err != nil {
		t.Fatalf("initial syncer.Link: %v", err)
	}

	if _, err := project.Enable(t.Context(), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{"link-impact-skill"},
	}); err != nil {
		t.Fatalf("project.Enable: %v", err)
	}

	srcV2 := filepath.Join(t.TempDir(), "link-impact-skill")
	writeSkillFixture(t, srcV2, "link-impact-skill", "v2 body")

	res, err := syncer.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: srcV2,
		Force:      true,
	})
	if err != nil {
		t.Fatalf("force syncer.Link: %v", err)
	}

	if !res.Replaced || !slices.Contains(res.AffectedProjects, projDir) {
		t.Fatalf("expected Replaced=true and AffectedProjects containing %q, got %+v", projDir, res)
	}

	// Corrupt projects.json must fail preflight before mutating the store.
	srcV3 := filepath.Join(t.TempDir(), "link-impact-skill")
	writeSkillFixture(t, srcV3, "link-impact-skill", "v3 body")

	if err := os.WriteFile(filepath.Join(homeDir, schema.ProjectsFilename), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("corrupt projects.json: %v", err)
	}

	if _, err := syncer.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: srcV3,
		Force:      true,
	}); err == nil {
		t.Fatal("expected preflight error for corrupt projects.json on force link")
	}

	target, err := os.Readlink(library.SkillStorePath(homeDir, "link-impact-skill"))
	if err != nil {
		t.Fatalf("readlink store entry: %v", err)
	}

	if strings.Contains(target, srcV3) {
		t.Fatal("store symlink must not be mutated when projects.json preflight fails")
	}
}

func TestUpdateAndRestorePopulateAffectedAndStaleProjects(t *testing.T) {
	t.Parallel()

	homeDir, projDir, staleDir, srcDir := seedUpdateRestoreFixture(t)

	writeSkillFixture(t, srcDir, "upd-skill", "v2 body")

	updRes, err := syncer.Update(t.Context(), library.UpdateOptions{
		HomeDir: homeDir,
		Skills:  []string{"upd-skill"},
		Yes:     true,
	})
	if err != nil {
		t.Fatalf("syncer.Update: %v", err)
	}

	if len(updRes.Items) != 1 || updRes.Items[0].Status != library.UpdateStatusUpdated {
		t.Fatalf("expected 1 updated item, got %+v", updRes.Items)
	}

	if !slices.Contains(updRes.Items[0].AffectedProjects, projDir) {
		t.Fatalf("expected AffectedProjects to contain %q, got %+v", projDir, updRes.Items[0].AffectedProjects)
	}

	if !slices.Contains(updRes.StaleProjects, staleDir) {
		t.Fatalf("expected StaleProjects to contain %q, got %+v", staleDir, updRes.StaleProjects)
	}

	assertRestoreAffectedProjects(t, homeDir, projDir, "upd-skill")
}

func seedUpdateRestoreFixture(t *testing.T) (homeDir, projDir, staleDir, srcDir string) {
	t.Helper()

	homeDir = t.TempDir()
	projDir = t.TempDir()
	staleDir = t.TempDir()
	srcDir = filepath.Join(t.TempDir(), "upd-skill")

	for _, dir := range []string{projDir, staleDir} {
		if _, err := project.Init(t.Context(), project.InitOptions{
			HomeDir: homeDir,
			WorkDir: dir,
			Targets: []string{schema.DefaultTarget},
		}); err != nil {
			t.Fatalf("project.Init %s: %v", dir, err)
		}
	}

	writeSkillFixture(t, srcDir, "upd-skill", "v1 body")

	if _, err := syncer.Add(t.Context(), library.AddOptions{
		HomeDir:   homeDir,
		RawSource: srcDir,
		Yes:       true,
	}); err != nil {
		t.Fatalf("syncer.Add: %v", err)
	}

	if _, err := project.Enable(t.Context(), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{"upd-skill"},
	}); err != nil {
		t.Fatalf("project.Enable: %v", err)
	}

	if err := os.RemoveAll(staleDir); err != nil {
		t.Fatalf("remove stale project dir: %v", err)
	}

	return homeDir, projDir, staleDir, srcDir
}

func assertRestoreAffectedProjects(t *testing.T, homeDir, projDir, skill string) {
	t.Helper()

	restRes, err := syncer.Restore(t.Context(), library.RestoreOptions{
		HomeDir: homeDir,
		Skill:   skill,
	})
	if err != nil {
		t.Fatalf("syncer.Restore: %v", err)
	}

	if !slices.Contains(restRes.AffectedProjects, projDir) {
		t.Fatalf("expected Restore AffectedProjects to contain %q, got %+v", projDir, restRes.AffectedProjects)
	}

	foundDetail := false

	for _, a := range restRes.Actions {
		if a.Kind == "restore" && strings.Contains(a.Detail, "affected projects: 1") {
			foundDetail = true

			break
		}
	}

	if !foundDetail {
		t.Fatalf("expected restore action detail to include 'affected projects: 1', got %+v", restRes.Actions)
	}
}

func writeSkillFixture(t *testing.T, dir, name, body string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}

	content := "---\nname: " + name + "\ndescription: Test skill " + name + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}
