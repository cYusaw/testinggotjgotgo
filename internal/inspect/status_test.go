package inspect_test

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/not-lucky/ars/internal/gitx"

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

	res, err := inspect.Status(testCtx(t), inspect.StatusOptions{HomeDir: homeDir, ProjectRoot: projRoot})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	if res.NextAction != want {
		t.Fatalf("NextAction = %q, want %q", res.NextAction, want)
	}

	return res
}

func TestStatusCleanJSONSchemaAndLibrarySummary(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupSyncedProject(t)
	writeTestSkill(t, homeDir, "muted-one", "Muted skill", "Body")

	lf, err := schema.LoadLockFile(filepath.Join(homeDir, "lock.json"))
	if err != nil {
		t.Fatalf("load lock: %v", err)
	}

	lf.Skills["muted-one"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS1}
	saveTestLock(t, homeDir, lf)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testProfileCore: {testSkillAlpha}}
	saveTestConfig(t, homeDir, cfg)

	m, err := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	m.Disabled = []string{"muted-one"}
	saveTestManifest(t, homeDir, projRoot, m)

	skills, profiles, err := inspect.LibrarySummary(homeDir)
	if err != nil || skills != 2 || profiles != 1 {
		t.Fatalf("LibrarySummary = (%d, %d, %v), want (2, 1, nil)", skills, profiles, err)
	}

	res := assertStatusNextAction(t, homeDir, projRoot, "")
	if !res.Drift.InSync || res.ActiveCount != 1 || res.MutedCount != 1 || res.Budget.MetadataTokens == 0 {
		t.Fatalf("unexpected clean status: %+v", res)
	}

	assertCleanStatusJSON(t, res)
}

func assertCleanStatusJSON(t *testing.T, res inspect.StatusResult) {
	t.Helper()

	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal StatusResult: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal StatusResult: %v", err)
	}

	driftMap, ok := decoded["drift"].(map[string]any)
	if !ok {
		t.Fatalf("missing drift object: %s", string(raw))
	}

	for _, arrKey := range []string{"missingSymlinks", "staleSymlinks", "conflicts", "missingStore", "locallyEdited"} {
		arr, ok := driftMap[arrKey].([]any)
		if !ok || len(arr) != 0 {
			t.Fatalf("drift.%s = %#v, want empty []", arrKey, driftMap[arrKey])
		}
	}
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

	t.Run("tier-1-conflict-lex-smallest", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		writeTestSkill(t, homeDir, "beta", "Beta", "Body")
		writeTestSkill(t, homeDir, "zeta", "Zeta", "Body")

		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Enabled = []string{testSkillAlpha, "zeta", "beta"}
		saveTestManifest(t, homeDir, projRoot, m)

		for _, name := range []string{"zeta", "beta"} {
			if err := os.MkdirAll(filepath.Join(projRoot, ".agents", "skills", name), 0o750); err != nil {
				t.Fatalf("mkdir conflict %s: %v", name, err)
			}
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

func TestStatusNextActionTiers5To9(t *testing.T) {
	t.Parallel()

	t.Run("tier-5-stale-symlink", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Enabled = []string{}
		saveTestManifest(t, homeDir, projRoot, m)

		assertStatusNextAction(t, homeDir, projRoot, "ars sync --prune")
	})

	t.Run("tier-5-dangling-managed-symlink", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)

		canonStore, err := schema.CanonicalStoreDir(homeDir)
		if err != nil {
			t.Fatalf("CanonicalStoreDir: %v", err)
		}

		if err := os.Symlink(filepath.Join(canonStore, "gone-skill"), filepath.Join(projRoot, ".agents", "skills", "gone-skill")); err != nil {
			t.Fatalf("symlink gone-skill: %v", err)
		}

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

		canonStore, err := schema.CanonicalStoreDir(homeDir)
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

	t.Run("tier-9-drifted-snapshot-added-and-removed", func(t *testing.T) {
		t.Parallel()

		homeDir, projRoot := setupSyncedProject(t)
		cfg := schema.NewConfig()
		cfg.Profiles = map[string][]string{testProfileCore: {testSkillAlpha}}
		saveTestConfig(t, homeDir, cfg)

		m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
		m.Profiles = []string{testProfileCore}
		m.ProfileSnapshots = map[string][]string{testProfileCore: {"old-removed"}}
		saveTestManifest(t, homeDir, projRoot, m)

		res := assertStatusNextAction(t, homeDir, projRoot, "ars sync --refresh-snapshots")
		if !res.Drift.InSync {
			t.Fatalf("expected InSync=true")
		}

		if len(res.Profiles) != 1 || !slices.Equal(res.Profiles[0].Added, []string{testSkillAlpha}) || !slices.Equal(res.Profiles[0].Removed, []string{"old-removed"}) {
			t.Fatalf("Profiles = %+v, want added=[alpha] removed=[old-removed]", res.Profiles)
		}
	})
}

func TestStatusNextAction_CorruptIgnoreBlock(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupSyncedProject(t)

	ignoreMode := schema.IgnoreModeGitignore
	m, _ := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
	m.IgnoreMode = &ignoreMode
	saveTestManifest(t, homeDir, projRoot, m)

	corrupt := "# >>> ars managed (root: .) >>>\n.agents/skills/alpha\n"
	if err := os.WriteFile(filepath.Join(projRoot, ".gitignore"), []byte(corrupt), 0o600); err != nil {
		t.Fatalf("write corrupt .gitignore: %v", err)
	}

	res := assertStatusNextAction(t, homeDir, projRoot, "ars doctor")
	if !res.Drift.GitHygieneStale {
		t.Fatalf("expected GitHygieneStale=true on corrupt ignore block")
	}
}

func TestStatusEdgeCasesSymlinkedAncestorsMissingTargetAndDanglingLinked(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realHome := filepath.Join(root, "real-home")
	aliasHome := filepath.Join(root, "alias-home")
	projRoot := filepath.Join(root, "project")

	if err := os.MkdirAll(realHome, 0o750); err != nil {
		t.Fatalf("mkdir realHome: %v", err)
	}

	if err := os.MkdirAll(projRoot, 0o750); err != nil {
		t.Fatalf("mkdir projRoot: %v", err)
	}

	if err := os.Symlink(realHome, aliasHome); err != nil {
		t.Fatalf("symlink aliasHome: %v", err)
	}

	writeTestSkill(t, realHome, testSkillAlpha, "Alpha skill", "Body")

	// Create a dangling linked skill whose store symlink still exists.
	storeDir := filepath.Join(realHome, project.StoreDirName)
	brokenLinkStore := filepath.Join(storeDir, "broken-linked")
	if err := os.Symlink(filepath.Join(root, "deleted-external"), brokenLinkStore); err != nil {
		t.Fatalf("symlink broken-linked in store: %v", err)
	}

	saveTestLock(t, realHome, schema.NewLockFile())
	saveTestConfig(t, realHome, schema.NewConfig())

	ignoreNone := schema.IgnoreModeNone
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreNone
	m.Targets = []string{".agents/skills", ".claude/skills"}
	m.Enabled = []string{testSkillAlpha, "broken-linked", "gone-store", "missing-conflict"}
	saveTestManifest(t, aliasHome, projRoot, m)

	// Populate only .agents/skills, leaving .claude/skills missing.
	if _, err := project.LinkSkillsToTargets(projRoot, aliasHome, []string{".agents/skills"}, []string{testSkillAlpha, "broken-linked"}, false); err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	canonStore, err := schema.CanonicalStoreDir(aliasHome)
	if err != nil {
		t.Fatalf("CanonicalStoreDir: %v", err)
	}

	// Active dangling symlink whose store entry is missing (must be marked stale).
	if err := os.Symlink(filepath.Join(canonStore, "gone-store"), filepath.Join(projRoot, ".agents", "skills", "gone-store")); err != nil {
		t.Fatalf("symlink gone-store: %v", err)
	}

	// Unmanaged conflict on a skill missing from the store.
	if err := os.MkdirAll(filepath.Join(projRoot, ".agents", "skills", "missing-conflict"), 0o750); err != nil {
		t.Fatalf("mkdir missing-conflict: %v", err)
	}

	res, err := inspect.Status(testCtx(t), inspect.StatusOptions{HomeDir: aliasHome, ProjectRoot: projRoot})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	if len(res.Targets) != 2 {
		t.Fatalf("Targets len = %d, want 2: %+v", len(res.Targets), res.Targets)
	}

	if res.Targets[0] != (inspect.StatusTarget{Path: ".agents/skills", Managed: 3, Unmanaged: 1}) {
		t.Fatalf("Targets[0] = %+v, want managed=3 unmanaged=1", res.Targets[0])
	}

	if res.Targets[1] != (inspect.StatusTarget{Path: ".claude/skills", Managed: 0, Unmanaged: 0}) {
		t.Fatalf("Targets[1] = %+v, want managed=0 unmanaged=0", res.Targets[1])
	}

	// broken-linked is NOT stale because its store symlink still exists; gone-store IS stale.
	if !slices.Equal(res.Drift.StaleSymlinks, []string{".agents/skills/gone-store"}) {
		t.Fatalf("StaleSymlinks = %v, want [.agents/skills/gone-store]", res.Drift.StaleSymlinks)
	}

	if !slices.Equal(res.Drift.Conflicts, []string{".agents/skills/missing-conflict"}) {
		t.Fatalf("Conflicts = %v, want [.agents/skills/missing-conflict]", res.Drift.Conflicts)
	}

	if !slices.Equal(res.Drift.MissingSymlinks, []string{".claude/skills/alpha", ".claude/skills/broken-linked"}) {
		t.Fatalf("MissingSymlinks = %v, want [.claude/skills/alpha .claude/skills/broken-linked]", res.Drift.MissingSymlinks)
	}

	if !slices.Equal(res.Drift.MissingStore, []string{"gone-store", "missing-conflict"}) {
		t.Fatalf("MissingStore = %v, want [gone-store missing-conflict]", res.Drift.MissingStore)
	}

	if res.NextAction != "ars import .agents/skills/missing-conflict --move --on-conflict replace" {
		t.Fatalf("NextAction = %q, want tier-1 conflict action", res.NextAction)
	}
}

func testCtx(t *testing.T) context.Context {
	t.Helper()

	return gitx.WithEnvLookup(t.Context(), func(string) string { return "" })
}
