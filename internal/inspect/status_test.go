package inspect_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/inspect"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

func setupSyncedProject(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	writeTestSkill(t, homeDir, testSkillAlpha, "Alpha skill", "Body")

	lf := schema.NewLockFile()
	lf.Skills[testSkillAlpha] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS1}
	saveTestLock(t, homeDir, lf)

	cfg := schema.NewConfig()
	saveTestConfig(t, homeDir, cfg)

	mode := "none"
	m := schema.NewManifest()
	m.IgnoreMode = &mode
	m.Targets = []string{testTargetDir}
	m.Enabled = []string{testSkillAlpha}
	saveTestManifest(t, homeDir, projRoot, m)

	if _, err := project.LinkSkillsToTargets(projRoot, homeDir, m.Targets, []string{testSkillAlpha}, false); err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	return homeDir, projRoot
}

func assertStatusNextAction(t *testing.T, homeDir, projRoot, want string) inspect.StatusResult {
	t.Helper()

	res, err := inspect.Status(t.Context(), inspect.StatusOptions{HomeDir: homeDir, ProjectRoot: projRoot})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	if res.NextAction != want {
		t.Fatalf("NextAction = %q, want %q", res.NextAction, want)
	}

	return res
}

func TestStatusInSyncBoundaryAndInformationalDrift(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	gitDir := writeTestSkill(t, homeDir, testSkillAlpha, "Alpha skill", "Body")

	origHash, err := fsx.HashSkillDir(gitDir)
	if err != nil {
		t.Fatalf("HashSkillDir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(gitDir, "SKILL.md"), []byte("---\nname: alpha\ndescription: Alpha skill\n---\n\nEdited\n"), 0o600); err != nil {
		t.Fatalf("edit skill: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills[testSkillAlpha] = schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      testRepoURL,
		Ref:         "main",
		Commit:      "1234567890abcdef1234567890abcdef12345678",
		ContentHash: origHash,
		InstalledAt: testTS1,
	}
	saveTestLock(t, homeDir, lf)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testProfileCore: {testSkillAlpha}}
	saveTestConfig(t, homeDir, cfg)

	mode := "gitignore"
	m := schema.NewManifest()
	m.IgnoreMode = &mode
	m.Targets = []string{testTargetDir}
	m.Profiles = []string{testProfileCore}
	m.ProfileSnapshots = map[string][]string{testProfileCore: {}}
	saveTestManifest(t, homeDir, projRoot, m)

	if _, err := project.LinkSkillsToTargets(projRoot, homeDir, m.Targets, []string{testSkillAlpha}, false); err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	res := assertStatusNextAction(t, homeDir, projRoot, "ars doctor --fix")

	if !res.Drift.InSync || !res.Drift.GitHygieneStale {
		t.Fatalf("InSync=%v GitHygieneStale=%v, want true/true", res.Drift.InSync, res.Drift.GitHygieneStale)
	}

	if !slices.Equal(res.Drift.LocallyEdited, []string{testSkillAlpha}) {
		t.Fatalf("LocallyEdited = %v, want [alpha]", res.Drift.LocallyEdited)
	}

	if len(res.Profiles) != 1 || !res.Profiles[0].Drifted || !slices.Equal(res.Profiles[0].Added, []string{testSkillAlpha}) {
		t.Fatalf("Profiles = %+v, want drifted with added [alpha]", res.Profiles)
	}
}

func TestStatusNextActionTiers1To4(t *testing.T) {
	t.Parallel()

	t.Run("tier-1-conflict", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		writeTestSkill(t, homeDir, "beta", "Beta", "Body")

		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Enabled = []string{testSkillAlpha, "beta"}
		saveTestManifest(t, homeDir, projRoot, m)

		if err := os.MkdirAll(filepath.Join(projRoot, ".agents", "skills", "beta"), 0o750); err != nil {
			t.Fatalf("mkdir conflict: %v", err)
		}

		assertStatusNextAction(t, homeDir, projRoot, "ars import .agents/skills/beta --move --on-conflict replace")
	})

	t.Run("tier-2-fetchable-and-stale", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Enabled = []string{testRemoteSkill}
		m.Sources = map[string]schema.SourceEntry{testRemoteSkill: {Source: testRepoURL}}
		saveTestManifest(t, homeDir, projRoot, m)

		assertStatusNextAction(t, homeDir, projRoot, "ars sync --apply")
	})

	t.Run("tier-3-fetchable-only", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Enabled = []string{testSkillAlpha, testRemoteSkill}
		m.Sources = map[string]schema.SourceEntry{testRemoteSkill: {Source: testRepoURL}}
		saveTestManifest(t, homeDir, projRoot, m)

		assertStatusNextAction(t, homeDir, projRoot, "ars sync --fetch")
	})

	t.Run("tier-4-unfetchable-missing", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Enabled = []string{testSkillAlpha, "local-missing"}
		saveTestManifest(t, homeDir, projRoot, m)

		assertStatusNextAction(t, homeDir, projRoot, "ars add <source>")
	})
}

func TestStatusNextActionTiers5To8(t *testing.T) {
	t.Parallel()

	t.Run("tier-5-stale-symlink", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Enabled = []string{}
		saveTestManifest(t, homeDir, projRoot, m)

		assertStatusNextAction(t, homeDir, projRoot, "ars sync --prune")
	})

	t.Run("tier-6-mispointed-symlink", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		writeTestSkill(t, homeDir, "other", "Other", "Body")

		linkPath := filepath.Join(projRoot, ".agents", "skills", testSkillAlpha)
		if err := os.Remove(linkPath); err != nil {
			t.Fatalf("remove symlink: %v", err)
		}

		canonStore, err := project.CanonicalStoreDir(homeDir)
		if err != nil {
			t.Fatalf("CanonicalStoreDir: %v", err)
		}

		if err := os.Symlink(filepath.Join(canonStore, "other"), linkPath); err != nil {
			t.Fatalf("symlink mispointed: %v", err)
		}

		res := assertStatusNextAction(t, homeDir, projRoot, "ars sync")
		if res.Drift.InSync {
			t.Fatalf("expected InSync=false for mispointed symlink")
		}
	})

	t.Run("tier-6-missing-symlink", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		if err := os.Remove(filepath.Join(projRoot, ".agents", "skills", testSkillAlpha)); err != nil {
			t.Fatalf("remove symlink: %v", err)
		}

		assertStatusNextAction(t, homeDir, projRoot, "ars sync")
	})

	t.Run("tier-8-drifted-snapshot", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		cfg := schema.NewConfig()
		cfg.Profiles = map[string][]string{testProfileCore: {testSkillAlpha}}
		saveTestConfig(t, homeDir, cfg)

		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Profiles = []string{testProfileCore}
		m.ProfileSnapshots = map[string][]string{testProfileCore: {}}
		saveTestManifest(t, homeDir, projRoot, m)

		res := assertStatusNextAction(t, homeDir, projRoot, "ars sync --refresh-snapshots")
		if !res.Drift.InSync {
			t.Fatalf("expected InSync=true")
		}
	})
}
