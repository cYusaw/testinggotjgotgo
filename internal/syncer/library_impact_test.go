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

	if _, err := project.Init(testCtx(t), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{schema.DefaultTarget},
	}); err != nil {
		t.Fatalf("project.Init: %v", err)
	}

	srcDir := filepath.Join(t.TempDir(), "add-impact-skill")
	writeSkillFixture(t, srcDir, "add-impact-skill", "v1 body")

	if _, err := syncer.Add(testCtx(t), library.AddOptions{
		HomeDir:   homeDir,
		RawSource: srcDir,
		Yes:       true,
	}); err != nil {
		t.Fatalf("initial syncer.Add: %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{"add-impact-skill"},
	}); err != nil {
		t.Fatalf("project.Enable: %v", err)
	}

	writeSkillFixture(t, srcDir, "add-impact-skill", "v2 body")

	forceRes, err := syncer.Add(testCtx(t), library.AddOptions{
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

	if _, err := syncer.Add(testCtx(t), library.AddOptions{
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

	if _, err := project.Init(testCtx(t), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{schema.DefaultTarget},
	}); err != nil {
		t.Fatalf("project.Init: %v", err)
	}

	srcV1 := filepath.Join(t.TempDir(), "link-impact-skill")
	writeSkillFixture(t, srcV1, "link-impact-skill", "v1 body")

	if _, err := syncer.Link(testCtx(t), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: srcV1,
	}); err != nil {
		t.Fatalf("initial syncer.Link: %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{"link-impact-skill"},
	}); err != nil {
		t.Fatalf("project.Enable: %v", err)
	}

	srcV2 := filepath.Join(t.TempDir(), "link-impact-skill")
	writeSkillFixture(t, srcV2, "link-impact-skill", "v2 body")

	res, err := syncer.Link(testCtx(t), library.LinkOptions{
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

	if _, err := syncer.Link(testCtx(t), library.LinkOptions{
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

	updRes, err := syncer.Update(testCtx(t), library.UpdateOptions{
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
		if _, err := project.Init(testCtx(t), project.InitOptions{
			HomeDir: homeDir,
			WorkDir: dir,
			Targets: []string{schema.DefaultTarget},
		}); err != nil {
			t.Fatalf("project.Init %s: %v", dir, err)
		}
	}

	writeSkillFixture(t, srcDir, "upd-skill", "v1 body")

	if _, err := syncer.Add(testCtx(t), library.AddOptions{
		HomeDir:   homeDir,
		RawSource: srcDir,
		Yes:       true,
	}); err != nil {
		t.Fatalf("syncer.Add: %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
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

	restRes, err := syncer.Restore(testCtx(t), library.RestoreOptions{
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

func TestUpdateMultiSkill_AffectedProjectsStaleDedupAndCorruptRegistry(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projA := t.TempDir()
	projB := t.TempDir()
	staleDir := t.TempDir()

	for _, dir := range []string{projA, projB, staleDir} {
		if _, err := project.Init(testCtx(t), project.InitOptions{
			HomeDir: homeDir,
			WorkDir: dir,
			Targets: []string{schema.DefaultTarget},
		}); err != nil {
			t.Fatalf("project.Init(%s): %v", dir, err)
		}
	}

	srcRoot := t.TempDir()
	skillA := filepath.Join(srcRoot, "multi-upd-a")
	skillB := filepath.Join(srcRoot, "multi-upd-b")
	writeSkillFixture(t, skillA, "multi-upd-a", "v1")
	writeSkillFixture(t, skillB, "multi-upd-b", "v1")

	for _, src := range []string{skillA, skillB} {
		if _, err := syncer.Add(testCtx(t), library.AddOptions{
			HomeDir:   homeDir,
			RawSource: src,
			Yes:       true,
		}); err != nil {
			t.Fatalf("syncer.Add(%s): %v", src, err)
		}
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projA,
		Skills:      []string{"multi-upd-a", "multi-upd-b"},
	}); err != nil {
		t.Fatalf("project.Enable(projA): %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projB,
		Skills:      []string{"multi-upd-b"},
	}); err != nil {
		t.Fatalf("project.Enable(projB): %v", err)
	}

	if err := os.RemoveAll(staleDir); err != nil {
		t.Fatalf("remove staleDir: %v", err)
	}

	writeSkillFixture(t, skillA, "multi-upd-a", "v2")
	writeSkillFixture(t, skillB, "multi-upd-b", "v2")

	updRes, err := syncer.Update(testCtx(t), library.UpdateOptions{
		HomeDir: homeDir,
		Skills:  []string{"multi-upd-a", "multi-upd-b"},
		Yes:     true,
	})
	if err != nil {
		t.Fatalf("syncer.Update: %v", err)
	}

	wantB := []string{projA, projB}
	slices.Sort(wantB)

	bySkill := make(map[string]library.UpdatedSkillItem, len(updRes.Items))
	for _, item := range updRes.Items {
		bySkill[item.Skill] = item
	}

	if !slices.Equal(bySkill["multi-upd-a"].AffectedProjects, []string{projA}) {
		t.Fatalf("multi-upd-a AffectedProjects = %v, want [%s]", bySkill["multi-upd-a"].AffectedProjects, projA)
	}

	if !slices.Equal(bySkill["multi-upd-b"].AffectedProjects, wantB) {
		t.Fatalf("multi-upd-b AffectedProjects = %v, want %v", bySkill["multi-upd-b"].AffectedProjects, wantB)
	}

	if !slices.Equal(updRes.StaleProjects, []string{staleDir}) {
		t.Fatalf("StaleProjects = %v, want [%s]", updRes.StaleProjects, staleDir)
	}

	// Corrupt projects.json during multi-skill update emits exactly one warning.
	writeSkillFixture(t, skillA, "multi-upd-a", "v3")
	writeSkillFixture(t, skillB, "multi-upd-b", "v3")

	if err := os.WriteFile(filepath.Join(homeDir, schema.ProjectsFilename), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("corrupt projects.json: %v", err)
	}

	corruptRes, err := syncer.Update(testCtx(t), library.UpdateOptions{
		HomeDir: homeDir,
		Skills:  []string{"multi-upd-a", "multi-upd-b"},
		Yes:     true,
	})
	if err != nil {
		t.Fatalf("syncer.Update(corrupt projects.json): %v", err)
	}

	warnCount := 0
	for _, w := range corruptRes.Warnings {
		if strings.Contains(w, "could not inspect projects.json for affected-project counts:") {
			warnCount++
		}
	}

	if warnCount != 1 {
		t.Fatalf("expected 1 registry warning for corrupt projects.json, got %d (%v)", warnCount, corruptRes.Warnings)
	}
}

func TestAddForceMultiSkill_PopulatesAffectedProjects(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projA := t.TempDir()
	projB := t.TempDir()

	for _, dir := range []string{projA, projB} {
		if _, err := project.Init(testCtx(t), project.InitOptions{
			HomeDir: homeDir,
			WorkDir: dir,
			Targets: []string{schema.DefaultTarget},
		}); err != nil {
			t.Fatalf("project.Init(%s): %v", dir, err)
		}
	}

	bundleDir := t.TempDir()
	writeSkillFixture(t, filepath.Join(bundleDir, "bundle-a"), "bundle-a", "v1")
	writeSkillFixture(t, filepath.Join(bundleDir, "bundle-b"), "bundle-b", "v1")
	writeSkillFixture(t, filepath.Join(bundleDir, "bundle-c"), "bundle-c", "v1")

	if _, err := syncer.Add(testCtx(t), library.AddOptions{
		HomeDir:   homeDir,
		RawSource: bundleDir,
		All:       true,
		Yes:       true,
	}); err != nil {
		t.Fatalf("initial syncer.Add: %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projA,
		Skills:      []string{"bundle-a", "bundle-b"},
	}); err != nil {
		t.Fatalf("project.Enable(projA): %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projB,
		Skills:      []string{"bundle-b"},
	}); err != nil {
		t.Fatalf("project.Enable(projB): %v", err)
	}

	writeSkillFixture(t, filepath.Join(bundleDir, "bundle-a"), "bundle-a", "v2")
	writeSkillFixture(t, filepath.Join(bundleDir, "bundle-b"), "bundle-b", "v2")
	writeSkillFixture(t, filepath.Join(bundleDir, "bundle-c"), "bundle-c", "v2")

	res, err := syncer.Add(testCtx(t), library.AddOptions{
		HomeDir:   homeDir,
		RawSource: bundleDir,
		All:       true,
		Force:     true,
		Yes:       true,
	})
	if err != nil {
		t.Fatalf("force syncer.Add: %v", err)
	}

	wantB := []string{projA, projB}
	slices.Sort(wantB)

	bySkill := make(map[string]library.AddSkillResult, len(res.Skills))
	for _, s := range res.Skills {
		bySkill[s.Skill] = s
	}

	if !slices.Equal(bySkill["bundle-a"].AffectedProjects, []string{projA}) {
		t.Fatalf("bundle-a AffectedProjects = %v, want [%s]", bySkill["bundle-a"].AffectedProjects, projA)
	}

	if !slices.Equal(bySkill["bundle-b"].AffectedProjects, wantB) {
		t.Fatalf("bundle-b AffectedProjects = %v, want %v", bySkill["bundle-b"].AffectedProjects, wantB)
	}

	if bySkill["bundle-c"].AffectedProjects == nil || len(bySkill["bundle-c"].AffectedProjects) != 0 {
		t.Fatalf("bundle-c AffectedProjects = %#v, want non-nil empty slice", bySkill["bundle-c"].AffectedProjects)
	}
}

func TestImportReplaceMultiSkill_PopulatesAffectedProjectsAndCorruptWarning(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projA := t.TempDir()
	projB := t.TempDir()

	for _, dir := range []string{projA, projB} {
		if _, err := project.Init(testCtx(t), project.InitOptions{
			HomeDir: homeDir,
			WorkDir: dir,
			Targets: []string{schema.DefaultTarget},
		}); err != nil {
			t.Fatalf("project.Init(%s): %v", dir, err)
		}
	}

	importDir := t.TempDir()
	writeSkillFixture(t, filepath.Join(importDir, "imp-a"), "imp-a", "v1")
	writeSkillFixture(t, filepath.Join(importDir, "imp-b"), "imp-b", "v1")

	if _, err := syncer.Import(testCtx(t), library.ImportOptions{
		HomeDir: homeDir,
		Path:    importDir,
		All:     true,
	}); err != nil {
		t.Fatalf("initial syncer.Import: %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projA,
		Skills:      []string{"imp-a", "imp-b"},
	}); err != nil {
		t.Fatalf("project.Enable(projA): %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projB,
		Skills:      []string{"imp-b"},
	}); err != nil {
		t.Fatalf("project.Enable(projB): %v", err)
	}

	writeSkillFixture(t, filepath.Join(importDir, "imp-a"), "imp-a", "v2")
	writeSkillFixture(t, filepath.Join(importDir, "imp-b"), "imp-b", "v2")

	res, err := syncer.Import(testCtx(t), library.ImportOptions{
		HomeDir:    homeDir,
		Path:       importDir,
		All:        true,
		OnConflict: library.ConflictReplace,
	})
	if err != nil {
		t.Fatalf("replace syncer.Import: %v", err)
	}

	wantB := []string{projA, projB}
	slices.Sort(wantB)

	bySkill := make(map[string]library.ImportSkillResult, len(res.Skills))
	for _, s := range res.Skills {
		bySkill[s.Skill] = s
	}

	if !slices.Equal(bySkill["imp-a"].AffectedProjects, []string{projA}) {
		t.Fatalf("imp-a AffectedProjects = %v, want [%s]", bySkill["imp-a"].AffectedProjects, projA)
	}

	if !slices.Equal(bySkill["imp-b"].AffectedProjects, wantB) {
		t.Fatalf("imp-b AffectedProjects = %v, want %v", bySkill["imp-b"].AffectedProjects, wantB)
	}

	// Corrupt projects.json degrades to per-replaced-skill warnings without failing import.
	if err := os.WriteFile(filepath.Join(homeDir, schema.ProjectsFilename), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("corrupt projects.json: %v", err)
	}

	writeSkillFixture(t, filepath.Join(importDir, "imp-a"), "imp-a", "v3")
	writeSkillFixture(t, filepath.Join(importDir, "imp-b"), "imp-b", "v3")

	corruptRes, err := syncer.Import(testCtx(t), library.ImportOptions{
		HomeDir:    homeDir,
		Path:       importDir,
		All:        true,
		OnConflict: library.ConflictReplace,
	})
	if err != nil {
		t.Fatalf("replace syncer.Import(corrupt): %v", err)
	}

	joinedWarnings := strings.Join(corruptRes.Warnings, "\n")
	for _, name := range []string{"imp-a", "imp-b"} {
		wantSub := `Could not check projects referencing "` + name + `":`
		if !strings.Contains(joinedWarnings, wantSub) {
			t.Fatalf("expected warning containing %q, got %v", wantSub, corruptRes.Warnings)
		}
	}
}
