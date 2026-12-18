package project

import (
	"ars/internal/schema"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const testFutureSkill = "future-skill"

func assertProfileShowCore(t *testing.T, homeDir string) {
	t.Helper()

	show, err := ShowProfile(homeDir, testProfileCore)
	if err != nil {
		t.Fatalf("ShowProfile: %v", err)
	}

	if len(show.Skills) != 2 || !show.Skills[0].Installed || show.Skills[1].Installed {
		t.Fatalf("unexpected ShowProfile skills: %+v", show.Skills)
	}

	if show.TotalMetadataTokens <= 0 || len(show.Projects) != 1 {
		t.Fatalf("unexpected ShowProfile totals/projects: %+v", show)
	}
}

func TestProfileListAndShow(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	createTestStoreSkill(t, homeDir, testSkillAlpha)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		"zeta":          {testSkillAlpha},
		testProfileCore: {testSkillAlpha, "uninstalled-skill"},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	if _, err := Init(t.Context(), InitOptions{
		HomeDir:  homeDir,
		WorkDir:  projDir,
		Profiles: []string{testProfileCore},
		Now:      time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}

	list, err := ListProfiles(homeDir)
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}

	if len(list) != 2 || list[0].Name != testProfileCore || list[1].Name != "zeta" {
		t.Fatalf("unexpected ListProfiles: %+v", list)
	}

	assertProfileShowCore(t, homeDir)

	_, err = ShowProfile(homeDir, "cor")
	if unkErr, ok := errors.AsType[*UnknownProfileError](err); !ok || !slices.Contains(unkErr.Suggestions, testProfileCore) {
		t.Fatalf("expected *UnknownProfileError suggesting core, got %v", err)
	}
}

func TestProfileCreateFromProjectSparseConfig(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	if _, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha, testSkillBeta},
	}); err != nil {
		t.Fatalf("Enable: %v", err)
	}

	res, err := CreateProfile(CreateProfileOptions{
		HomeDir:     homeDir,
		Name:        "backend",
		FromProject: true,
		ProjectRoot: projDir,
	})
	if err != nil {
		t.Fatalf("CreateProfile --from-project: %v", err)
	}

	if !slices.Equal(res.Added, []string{testSkillAlpha, testSkillBeta}) {
		t.Fatalf("res.Added = %v, want [alpha beta]", res.Added)
	}

	// Sparse config check: unconfigured defaults must not be materialized.
	rawCfg := mustReadFile(t, filepath.Join(homeDir, "config.json"))
	for _, forbidden := range []string{"defaultTargets", "ignoreMode", "tokenBudget", "lint", "editor"} {
		if strings.Contains(rawCfg, forbidden) {
			t.Fatalf("sparse config.json materialized %q:\n%s", forbidden, rawCfg)
		}
	}

	// Creating duplicate profile must fail with *ProfileExistsError.
	_, err = CreateProfile(CreateProfileOptions{
		HomeDir: homeDir,
		Name:    "backend",
		Skills:  []string{testSkillAlpha},
	})
	if _, ok := errors.AsType[*ProfileExistsError](err); !ok {
		t.Fatalf("expected *ProfileExistsError, got %v", err)
	}
}

func TestProfileAddAndRemoveIdempotent(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	if _, err := CreateProfile(CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha},
	}); err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}

	if _, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	}); err != nil {
		t.Fatalf("Enable -p core: %v", err)
	}

	// Add existing + new uninstalled skill.
	addRes, err := AddProfileSkills(ProfileSkillsOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha, testFutureSkill},
	})
	if err != nil {
		t.Fatalf("AddProfileSkills: %v", err)
	}

	if !slices.Equal(addRes.Added, []string{testFutureSkill}) ||
		!slices.Equal(addRes.AlreadyPresent, []string{testSkillAlpha}) ||
		!slices.Equal(addRes.UninstalledNotes, []string{testFutureSkill}) ||
		len(addRes.AffectedProjects) != 1 {
		t.Fatalf("unexpected AddProfileSkills result: %+v", addRes)
	}

	// Remove member + non-member (idempotent no-op for non-member).
	rmRes, err := RemoveProfileSkills(ProfileSkillsOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testFutureSkill, "not-in-profile"},
	})
	if err != nil {
		t.Fatalf("RemoveProfileSkills: %v", err)
	}

	if !slices.Equal(rmRes.Removed, []string{testFutureSkill}) ||
		!slices.Equal(rmRes.NotMember, []string{"not-in-profile"}) ||
		len(rmRes.AffectedProjects) != 1 {
		t.Fatalf("unexpected RemoveProfileSkills result: %+v", rmRes)
	}
}

func TestProfileDeleteReferenceGuardAndStaleProjects(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	if _, err := CreateProfile(CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha},
	}); err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}

	if _, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	}); err != nil {
		t.Fatalf("Enable -p core: %v", err)
	}

	// Referenced by existing project -> refuse without --force.
	_, err := DeleteProfile(DeleteProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
	})
	if inUse, ok := errors.AsType[*ProfileInUseError](err); !ok || len(inUse.Projects) != 1 {
		t.Fatalf("expected *ProfileInUseError with 1 project, got %v", err)
	}

	// Delete the project directory so the projects.json entry becomes stale.
	if err := os.RemoveAll(projDir); err != nil {
		t.Fatalf("RemoveAll projDir: %v", err)
	}

	// Stale entry must NOT block deletion, and must be reported in StaleProjects.
	delRes, err := DeleteProfile(DeleteProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
	})
	if err != nil {
		t.Fatalf("DeleteProfile with only stale project should succeed: %v", err)
	}

	if len(delRes.StaleProjects) != 1 {
		t.Fatalf("expected 1 stale project reported, got %+v", delRes.StaleProjects)
	}

	// Recreate and verify --force overrides active reference.
	proj2 := t.TempDir()
	if _, err := CreateProfile(CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha},
	}); err != nil {
		t.Fatalf("CreateProfile 2: %v", err)
	}

	if _, err := Init(t.Context(), InitOptions{
		HomeDir:  homeDir,
		WorkDir:  proj2,
		Profiles: []string{testProfileCore},
	}); err != nil {
		t.Fatalf("Init proj2: %v", err)
	}

	if _, err := DeleteProfile(DeleteProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Force:   true,
	}); err != nil {
		t.Fatalf("DeleteProfile --force failed: %v", err)
	}
}
