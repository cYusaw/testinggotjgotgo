package project

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/schema"
)

const testFutureSkill = "future-skill"

func mustCreateProfile(t *testing.T, opts CreateProfileOptions) ProfileMutationResult {
	t.Helper()

	res, err := CreateProfile(opts)
	if err != nil {
		t.Fatalf("CreateProfile(%+v): %v", opts, err)
	}

	return res
}

func assertProfileShowCore(t *testing.T, homeDir string) {
	t.Helper()

	show, err := ShowProfile(homeDir, testProfileCore)
	if err != nil {
		t.Fatalf("ShowProfile: %v", err)
	}

	if len(show.Skills) != 2 {
		t.Fatalf("expected 2 skills in ShowProfile, got %+v", show.Skills)
	}

	if !show.Skills[0].Installed || show.Skills[1].Installed {
		t.Fatalf("unexpected ShowProfile installed flags: %+v", show.Skills)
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
		Now:      time.Unix(1797595200, 0).UTC(),
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}

	list, err := ListProfiles(homeDir)
	if err != nil {
		t.Fatalf("ListProfiles: %v", err)
	}

	if len(list) != 2 {
		t.Fatalf("expected 2 profiles, got %+v", list)
	}

	if list[0].Name != testProfileCore || list[1].Name != "zeta" {
		t.Fatalf("unexpected ListProfiles order: %+v", list)
	}

	assertProfileShowCore(t, homeDir)

	_, err = ShowProfile(homeDir, "cor")

	unkErr, ok := errors.AsType[*UnknownProfileError](err)
	if !ok || !slices.Contains(unkErr.Suggestions, testProfileCore) {
		t.Fatalf("expected *UnknownProfileError suggesting core, got %v", err)
	}
}

func TestProfileCreateFromProjectSparseConfig(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha, testSkillBeta},
	})

	res := mustCreateProfile(t, CreateProfileOptions{
		HomeDir:     homeDir,
		Name:        "backend",
		FromProject: true,
		ProjectRoot: projDir,
	})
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
	_, err := CreateProfile(CreateProfileOptions{
		HomeDir: homeDir,
		Name:    "backend",
		Skills:  []string{testSkillAlpha},
	})
	if _, ok := errors.AsType[*ProfileExistsError](err); !ok {
		t.Fatalf("expected *ProfileExistsError, got %v", err)
	}
}

func TestProfileAddIdempotentAndNoOp(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	mustCreateProfile(t, CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha},
	})
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	addRes, err := AddProfileSkills(ProfileSkillsOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha, testFutureSkill},
	})
	if err != nil {
		t.Fatalf("AddProfileSkills: %v", err)
	}

	if !slices.Equal(addRes.Added, []string{testFutureSkill}) {
		t.Fatalf("addRes.Added = %v, want [%s]", addRes.Added, testFutureSkill)
	}

	if !slices.Equal(addRes.AlreadyPresent, []string{testSkillAlpha}) {
		t.Fatalf("addRes.AlreadyPresent = %v, want [%s]", addRes.AlreadyPresent, testSkillAlpha)
	}

	if !slices.Equal(addRes.UninstalledNotes, []string{testFutureSkill}) || len(addRes.AffectedProjects) != 1 {
		t.Fatalf("unexpected AddProfileSkills notes/affected: %+v", addRes)
	}

	// Pure no-op add (all skills already present) must NOT report affected projects.
	noopAdd, err := AddProfileSkills(ProfileSkillsOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha},
	})
	if err != nil {
		t.Fatalf("no-op AddProfileSkills: %v", err)
	}

	if len(noopAdd.Added) != 0 || len(noopAdd.AffectedProjects) != 0 {
		t.Fatalf("expected no-op add with zero affected projects, got %+v", noopAdd)
	}
}

func TestProfileRemoveIdempotentAndNoOp(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	mustCreateProfile(t, CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha, testFutureSkill},
	})
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	rmRes, err := RemoveProfileSkills(ProfileSkillsOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testFutureSkill, "not-in-profile"},
	})
	if err != nil {
		t.Fatalf("RemoveProfileSkills: %v", err)
	}

	if !slices.Equal(rmRes.Removed, []string{testFutureSkill}) {
		t.Fatalf("rmRes.Removed = %v, want [%s]", rmRes.Removed, testFutureSkill)
	}

	if !slices.Equal(rmRes.NotMember, []string{"not-in-profile"}) || len(rmRes.AffectedProjects) != 1 {
		t.Fatalf("unexpected RemoveProfileSkills result: %+v", rmRes)
	}

	// Pure no-op remove (all skills not members) must NOT report affected projects.
	noopRm, err := RemoveProfileSkills(ProfileSkillsOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{"not-in-profile"},
	})
	if err != nil {
		t.Fatalf("no-op RemoveProfileSkills: %v", err)
	}

	if len(noopRm.Removed) != 0 || len(noopRm.AffectedProjects) != 0 {
		t.Fatalf("expected no-op remove with zero affected projects, got %+v", noopRm)
	}
}

func TestProfileDeleteReferenceGuardAndStaleManifest(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	mustCreateProfile(t, CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha},
	})
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	// Referenced by existing project -> refuse without --force.
	_, err := DeleteProfile(DeleteProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
	})
	if inUse, ok := errors.AsType[*ProfileInUseError](err); !ok || len(inUse.Projects) != 1 {
		t.Fatalf("expected *ProfileInUseError with 1 project, got %v", err)
	}

	// Remove only ars.json while keeping projDir -> treated as stale and does not block delete.
	if err := os.Remove(filepath.Join(projDir, ManifestFilename)); err != nil {
		t.Fatalf("Remove ars.json: %v", err)
	}

	delRes, err := DeleteProfile(DeleteProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
	})
	if err != nil {
		t.Fatalf("DeleteProfile with missing ars.json should succeed: %v", err)
	}

	if len(delRes.StaleProjects) != 1 {
		t.Fatalf("expected 1 stale project reported for missing ars.json, got %+v", delRes.StaleProjects)
	}
}

func TestProfileDeleteStaleDirAndForceOverride(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	mustCreateProfile(t, CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha},
	})
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	if err := os.RemoveAll(projDir); err != nil {
		t.Fatalf("RemoveAll projDir: %v", err)
	}

	delRes, err := DeleteProfile(DeleteProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
	})
	if err != nil {
		t.Fatalf("DeleteProfile with removed dir should succeed: %v", err)
	}

	if len(delRes.StaleProjects) != 1 {
		t.Fatalf("expected 1 stale project reported for removed dir, got %+v", delRes.StaleProjects)
	}

	// Recreate and verify --force overrides active reference.
	proj2 := t.TempDir()
	mustCreateProfile(t, CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha},
	})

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

func TestProfileCreateFromProjectUsesEffectiveActiveSkills(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	mustCreateProfile(t, CreateProfileOptions{
		HomeDir: homeDir,
		Name:    testProfileCore,
		Skills:  []string{testSkillAlpha, testSkillPRReview},
	})

	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
		Skills:      []string{testSkillBeta},
	})

	// Mute pr-review so effective active set is [alpha, beta].
	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillPRReview},
	})

	res := mustCreateProfile(t, CreateProfileOptions{
		HomeDir:     homeDir,
		Name:        "snapshot-effective",
		FromProject: true,
		ProjectRoot: projDir,
	})

	if !slices.Equal(res.Added, []string{testSkillAlpha, testSkillBeta}) {
		t.Fatalf(
			"res.Added = %v, want [%s %s]",
			res.Added,
			testSkillAlpha,
			testSkillBeta,
		)
	}
}

func TestIsSkillInstalledRejectsInvalidNames(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	for _, name := range []string{"", "../outside", "a/b", "Bad_Name"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			installed, err := IsSkillInstalled(homeDir, name)
			if err == nil {
				t.Fatalf("IsSkillInstalled(%q) = (%v, nil), want error", name, installed)
			}

			if installed {
				t.Fatalf("IsSkillInstalled(%q) returned true on error", name)
			}
		})
	}
}
