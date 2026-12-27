package inspect_test

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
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

	res, err := inspect.Projects(testCtx(t), homeDir)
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

	emptyRes, err := inspect.Projects(testCtx(t), emptyHome)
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

	cleanRes, err := inspect.Projects(testCtx(t), homeDir)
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

	corruptRes, err := inspect.Projects(testCtx(t), homeDir)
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

func TestProjectsSkipsGitHygieneAndSkillHashing(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	syncedRepo := initTestGitRepo(t)
	outOfSyncRepo := initTestGitRepo(t)

	skillDir := writeTestSkill(t, homeDir, testSkillAlpha, "Alpha git skill", "Body")

	origHash, err := fsx.HashSkillDir(skillDir)
	if err != nil {
		t.Fatalf("HashSkillDir: %v", err)
	}

	// Add an unreadable file inside the active git skill directory: any attempt
	// to hash the directory via fsx.HashSkillDir will fail, while symlink-only
	// sync evaluation (os.Lstat + ClassifyTargetEntry) will succeed.
	unreadableFile := filepath.Join(skillDir, "unreadable.txt")
	if err := os.WriteFile(unreadableFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write unreadable fixture: %v", err)
	}

	if err := os.Chmod(unreadableFile, 0o000); err != nil {
		t.Fatalf("chmod 0000: %v", err)
	}

	t.Cleanup(func() {
		_ = os.Chmod(unreadableFile, 0o600)
	})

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
	saveTestConfig(t, homeDir, schema.NewConfig())

	for _, repo := range []string{syncedRepo, outOfSyncRepo} {
		m := schema.NewManifest()
		m.Targets = []string{testTargetDir}
		m.Enabled = []string{testSkillAlpha}
		saveTestManifest(t, homeDir, repo, m)
	}

	if _, err := project.LinkSkillsToTargets(syncedRepo, homeDir, []string{testTargetDir}, []string{testSkillAlpha}, false); err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	pf := schema.NewProjectsFile()
	pf.Projects[syncedRepo] = schema.ProjectEntry{LastSynced: testTS1}
	pf.Projects[outOfSyncRepo] = schema.ProjectEntry{LastSynced: testTS2}
	saveTestProjects(t, homeDir, pf)

	var gitLookups atomic.Int64

	ctx := gitx.WithEnvLookup(t.Context(), func(string) string {
		gitLookups.Add(1)

		return ""
	})

	res, err := inspect.Projects(ctx, homeDir)
	if err != nil {
		t.Fatalf("Projects: %v", err)
	}

	if got := gitLookups.Load(); got != 0 {
		t.Fatalf("Projects triggered %d git subprocess env lookup(s), want 0", got)
	}

	byPath := make(map[string]inspect.ProjectStatus, len(res.Projects))
	for _, p := range res.Projects {
		byPath[p.Path] = p
	}

	assertProjectStatus(t, byPath[syncedRepo], true, true, 1, true)
	assertProjectStatus(t, byPath[outOfSyncRepo], true, true, 1, false)
}

func BenchmarkProjects(b *testing.B) {
	for _, filesPerSkill := range []int{5, 100} {
		b.Run(fmt.Sprintf("projects=8/skills=4/files=%d", filesPerSkill), func(b *testing.B) {
			homeDir := setupMultiProjectGitBenchFixture(b, 8, 4, filesPerSkill)
			ctx := gitx.WithEnvLookup(b.Context(), func(string) string { return "" })

			b.ResetTimer()

			for b.Loop() {
				res, err := inspect.Projects(ctx, homeDir)
				if err != nil {
					b.Fatalf("Projects: %v", err)
				}

				if len(res.Projects) != 8 {
					b.Fatalf("got %d projects, want 8", len(res.Projects))
				}
			}
		})
	}
}

func initTestGitRepo(tb testing.TB) string {
	tb.Helper()

	repoDir := tb.TempDir()

	//nolint:gosec // test helper invokes local git binary with controlled temp directory
	cmd := exec.CommandContext(tb.Context(), "git", "init", "--quiet", repoDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		tb.Fatalf("git init %s: %v\n%s", repoDir, err, string(out))
	}

	return repoDir
}

func setupBenchGitSkills(tb testing.TB, homeDir string, numSkills, filesPerSkill int) ([]string, *schema.LockFile) {
	tb.Helper()

	lf := schema.NewLockFile()
	activeSkills := make([]string, 0, numSkills)

	for s := range numSkills {
		name := fmt.Sprintf("git-skill-%02d", s)
		activeSkills = append(activeSkills, name)

		skillDir := filepath.Join(homeDir, project.StoreDirName, name)
		if err := os.MkdirAll(skillDir, 0o750); err != nil {
			tb.Fatalf("mkdir skill dir: %v", err)
		}

		skillMD := fmt.Sprintf("---\nname: %s\ndescription: Benchmark skill %d\n---\n\nBody\n", name, s)
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o600); err != nil {
			tb.Fatalf("write SKILL.md: %v", err)
		}

		for f := range filesPerSkill {
			refPath := filepath.Join(skillDir, fmt.Sprintf("ref-%03d.md", f))
			if err := os.WriteFile(refPath, []byte("benchmark reference content for hashing\n"), 0o600); err != nil {
				tb.Fatalf("write ref file: %v", err)
			}
		}

		hash, err := fsx.HashSkillDir(skillDir)
		if err != nil {
			tb.Fatalf("HashSkillDir(%s): %v", name, err)
		}

		lf.Skills[name] = schema.LockEntry{
			Kind:        schema.KindGit,
			Source:      testRepoURL,
			Ref:         "main",
			Commit:      "1234567890abcdef1234567890abcdef12345678",
			ContentHash: hash,
			InstalledAt: testTS1,
		}
	}

	return activeSkills, lf
}

func setupMultiProjectGitBenchFixture(tb testing.TB, numProjects, numSkills, filesPerSkill int) string {
	tb.Helper()

	homeDir := tb.TempDir()
	activeSkills, lf := setupBenchGitSkills(tb, homeDir, numSkills, filesPerSkill)

	if err := schema.SaveLockFile(filepath.Join(homeDir, schema.LockFilename), lf); err != nil {
		tb.Fatalf("save lockfile: %v", err)
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, schema.ConfigFilename), schema.NewConfig()); err != nil {
		tb.Fatalf("save config: %v", err)
	}

	pf := schema.NewProjectsFile()

	for range numProjects {
		repoDir := initTestGitRepo(tb)

		m := schema.NewManifest()
		m.Targets = []string{testTargetDir}
		m.Enabled = activeSkills

		if err := schema.SaveManifest(filepath.Join(repoDir, project.ManifestFilename), homeDir, m); err != nil {
			tb.Fatalf("save manifest: %v", err)
		}

		if _, err := project.LinkSkillsToTargets(repoDir, homeDir, m.Targets, activeSkills, false); err != nil {
			tb.Fatalf("LinkSkillsToTargets: %v", err)
		}

		pf.Projects[repoDir] = schema.ProjectEntry{LastSynced: testTS1}
	}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		tb.Fatalf("save projects.json: %v", err)
	}

	return homeDir
}
