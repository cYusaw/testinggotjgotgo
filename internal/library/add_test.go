package library

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

func TestAdd_LocalSingleAndNormalization(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcRoot := t.TempDir()
	skillDir := filepath.Join(srcRoot, "PR_Review")
	writeTestSkill(t, skillDir, "PR_Review", "Review pull requests carefully.")

	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	res, err := Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: skillDir,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Add(local): %v", err)
	}

	if len(res.Skills) != 1 || res.Skills[0].Skill != "pr-review" || res.Skills[0].OriginalName != "PR_Review" {
		t.Fatalf("unexpected skill result: %+v", res.Skills)
	}

	assertLocalLockEntry(t, homeDir, skillDir, "pr-review", "PR_Review")

	// Re-adding identical local source is an idempotent no-op.
	res2, err := Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: skillDir,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("second Add(local): %v", err)
	}

	if len(res2.Skills) != 1 || res2.Skills[0].Status != addStatusNoop {
		t.Fatalf("expected noop on identical re-add, got %+v", res2.Skills)
	}
}

func assertLocalLockEntry(t *testing.T, homeDir, skillDir, storeName, origName string) {
	t.Helper()

	canonSkillDir, err := project.CanonicalRoot(skillDir)
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	entry, ok := lf.Skills[storeName]
	if !ok {
		t.Fatalf("%s missing from lock.json", storeName)
	}

	if entry.Kind != schema.KindLocal || entry.SourcePath != canonSkillDir || entry.OriginalName != origName {
		t.Fatalf("unexpected lock entry: %+v", entry)
	}
}

func TestAdd_MultiSkillDiscoveryAndSelectors(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcRoot := t.TempDir()

	writeTestSkill(t, filepath.Join(srcRoot, "alpha"), "alpha", "Alpha skill.")
	// Nested example inside alpha must not be discovered (stop descent at SKILL.md).
	writeTestSkill(t, filepath.Join(srcRoot, "alpha", "examples", "nested"), "nested", "Nested example.")
	writeTestSkill(t, filepath.Join(srcRoot, "team", "beta"), "custom-beta", "Beta skill.")
	// Ignored directories must be skipped.
	writeTestSkill(t, filepath.Join(srcRoot, ".git", "ignored-git"), "ignored-git", "Ignored.")
	writeTestSkill(t, filepath.Join(srcRoot, "node_modules", "ignored-nm"), "ignored-nm", "Ignored.")
	writeTestSkill(t, filepath.Join(srcRoot, ".venv", "ignored-venv"), "ignored-venv", "Ignored.")

	if _, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: srcRoot}); err == nil {
		t.Fatalf("expected SelectorRequiredError")
	} else if _, ok := errors.AsType[*SelectorRequiredError](err); !ok {
		t.Fatalf("Add(multi without selector) err = %v, want *SelectorRequiredError", err)
	}

	if _, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: srcRoot, Skills: []string{"alpha"}, All: true}); err == nil {
		t.Fatalf("expected SelectorFlagConflictError")
	} else if _, ok := errors.AsType[*SelectorFlagConflictError](err); !ok {
		t.Fatalf("Add(--skill + --all) err = %v, want *SelectorFlagConflictError", err)
	}

	if _, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: srcRoot, All: true, NameOverride: "only-one"}); err == nil {
		t.Fatalf("expected NameOverrideMultipleError")
	} else if _, ok := errors.AsType[*NameOverrideMultipleError](err); !ok {
		t.Fatalf("Add(--all --name) err = %v, want *NameOverrideMultipleError", err)
	}

	res, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: srcRoot, Skills: []string{"custom-beta"}})
	if err != nil {
		t.Fatalf("Add(--skill custom-beta): %v", err)
	}

	if len(res.Skills) != 1 || res.Skills[0].Skill != "beta" {
		t.Fatalf("expected beta selected by frontmatter name, got %+v", res.Skills)
	}

	singleDir := filepath.Join(srcRoot, "alpha")

	_, err = Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: singleDir, Skills: []string{"nonexistent"}})
	if _, ok := errors.AsType[*SkillSelectorError](err); !ok {
		t.Fatalf("Add(single with wrong --skill) err = %v, want *SkillSelectorError", err)
	}
}

func TestAdd_DuplicateNormalizedNamesAndAmbiguousSelector(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcRoot := t.TempDir()
	writeTestSkill(t, filepath.Join(srcRoot, "a", "My_Skill"), "my-skill", "First.")
	writeTestSkill(t, filepath.Join(srcRoot, "b", "my-skill"), "my-skill", "Second.")

	_, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: srcRoot, All: true})
	if _, ok := errors.AsType[*DuplicateStoreNameError](err); !ok {
		t.Fatalf("Add(duplicate normalized) err = %v, want *DuplicateStoreNameError", err)
	}

	_, err = Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: srcRoot, Skills: []string{"my-skill"}})

	selErr, ok := errors.AsType[*SkillSelectorError](err)
	if !ok || len(selErr.Matches) != 2 {
		t.Fatalf("Add(ambiguous --skill) err = %v, want *SkillSelectorError with 2 matches", err)
	}
}

//nolint:paralleltest // uses t.Setenv for GIT_CONFIG_GLOBAL offline repo redirect
func TestAdd_GitRepo_ReviewAndDryRun(t *testing.T) {
	bareDir := createBareGitSkillRepo(t, "cool-skill", "v1 body", true)
	repoURL := "https://github.com/acme/cool-skill.git"
	configureOfflineGitRedirects(t, map[string]string{repoURL: bareDir})

	// 1. Dry-run on remote skips review and leaves ~/.ars completely untouched.
	dryHome := filepath.Join(t.TempDir(), "fresh-home")

	dryRes, err := Add(t.Context(), AddOptions{HomeDir: dryHome, RawSource: repoURL, DryRun: true})
	if err != nil {
		t.Fatalf("Add(remote --dry-run): %v", err)
	}

	if !dryRes.DryRun || len(dryRes.Skills) != 1 || dryRes.Skills[0].Skill != "cool-skill" {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}

	if _, statErr := os.Stat(dryHome); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("dry-run created homeDir %s (err=%v)", dryHome, statErr)
	}

	homeDir := t.TempDir()

	// 2. Non-TTY without --yes -> RemoteReviewRequiredError.
	_, err = Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: repoURL})
	if _, ok := errors.AsType[*RemoteReviewRequiredError](err); !ok {
		t.Fatalf("Add(remote non-TTY no --yes) err = %v, want *RemoteReviewRequiredError", err)
	}

	// 3. Review callback receives single-batch summary including executable file.
	var reviewed RemoteReviewSummary

	declineErr := errors.New("user declined")

	_, err = Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: repoURL,
		ReviewRemote: func(r RemoteReviewSummary) error {
			reviewed = r

			return declineErr
		},
	})
	if !errors.Is(err, declineErr) {
		t.Fatalf("Add(review declined) err = %v, want %v", err, declineErr)
	}

	if len(reviewed.Skills) != 1 || !slices.Contains(reviewed.Skills[0].ExecutableFiles, "scripts/run.sh") {
		t.Fatalf("expected executable scripts/run.sh in review summary, got %+v", reviewed)
	}
}

//nolint:paralleltest // uses t.Setenv for GIT_CONFIG_GLOBAL offline repo redirect
func TestAdd_GitRepo_CollisionsPinAndForceBackup(t *testing.T) {
	homeDir := t.TempDir()
	bareDir := createBareGitSkillRepo(t, "cool-skill", "v1 body", false)
	otherBareDir := createBareGitSkillRepo(t, "cool-skill", "other source body", false)

	repoURL := "https://github.com/acme/cool-skill.git"
	otherURL := "https://github.com/other/cool-skill.git"
	configureOfflineGitRedirects(t, map[string]string{
		repoURL:  bareDir,
		otherURL: otherBareDir,
	})

	res, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: repoURL, Yes: true})
	if err != nil {
		t.Fatalf("Add(remote --yes): %v", err)
	}

	if len(res.Skills) != 1 || res.Skills[0].Kind != schema.KindGit || res.Skills[0].Commit == "" {
		t.Fatalf("unexpected git add result: %+v", res)
	}

	// Same source + same content + explicit --ref updates pin in lock.json.
	pinRes, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: repoURL, Ref: "main", Yes: true})
	if err != nil {
		t.Fatalf("Add(remote pin update): %v", err)
	}

	if len(pinRes.Skills) != 1 || pinRes.Skills[0].Status != addStatusRefUpdated {
		t.Fatalf("expected ref-updated status, got %+v", pinRes.Skills)
	}

	// Different source collision is refused EVEN WITH --force.
	_, err = Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: otherURL, Force: true, Yes: true})

	colErr, ok := errors.AsType[*AddCollisionError](err)
	if !ok || colErr.SameSource {
		t.Fatalf("Add(different source --force) err = %v, want different-source *AddCollisionError", err)
	}

	// Same source + different content refused without --force, succeeds with --force + add-force backup.
	projRoot := initTestProjectWithSkill(t, homeDir, "cool-skill")
	pushCommitToBareRepo(t, bareDir, "v2 updated body")

	_, err = Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: repoURL, Yes: true})

	sameColErr, ok := errors.AsType[*AddCollisionError](err)
	if !ok || !sameColErr.SameSource {
		t.Fatalf("Add(same source changed without --force) err = %v, want same-source *AddCollisionError", err)
	}

	assertForceOverwriteBackup(t, homeDir, repoURL, "cool-skill", projRoot)
}

func assertForceOverwriteBackup(t *testing.T, homeDir, repoURL, skillName, projRoot string) {
	t.Helper()

	forceRes, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: repoURL, Force: true, Yes: true, ProjectRefs: testProjectRefs()})
	if err != nil {
		t.Fatalf("Add(same source changed --force): %v", err)
	}

	if len(forceRes.Skills) != 1 || forceRes.Skills[0].BackupTimestamp == "" {
		t.Fatalf("expected add-force backup timestamp, got %+v", forceRes.Skills)
	}

	if !slices.Contains(forceRes.Skills[0].AffectedProjects, projRoot) {
		t.Fatalf("expected affected project %s, got %v", projRoot, forceRes.Skills[0].AffectedProjects)
	}

	backups, _, err := ListBackups(homeDir, skillName)
	if err != nil || len(backups) != 1 || backups[0].Reason != schema.ReasonAddForce {
		t.Fatalf("expected 1 add-force backup, got %+v (err=%v)", backups, err)
	}
}

//nolint:paralleltest // uses t.Setenv for GIT_CONFIG_GLOBAL offline repo redirect
func TestAdd_WebURLDefaultBranchAndSkillsShSelector(t *testing.T) {
	bareDir := createBareGitMonorepo(t, "skills", []string{"skills/pr-review", "skills/go-lint"})
	createBranchOnBareRepo(t, bareDir, "release")

	configureOfflineGitRedirects(t, map[string]string{
		"https://github.com/acme/skills.git": bareDir,
	})

	homeDir := t.TempDir()

	// Web URL on default branch "main" leaves pinned=false.
	resMain, err := Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: "https://github.com/acme/skills/tree/main/skills/pr-review",
		Yes:       true,
	})
	if err != nil {
		t.Fatalf("Add(web URL main): %v", err)
	}

	if resMain.Pinned || len(resMain.Skills) != 1 || resMain.Skills[0].Skill != "pr-review" {
		t.Fatalf("expected unpinned pr-review from web URL main, got %+v", resMain)
	}

	// Web URL on non-default branch "release" sets pinned=true.
	resRel, err := Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: "https://github.com/acme/skills/tree/release/skills/go-lint",
		Yes:       true,
	})
	if err != nil {
		t.Fatalf("Add(web URL release): %v", err)
	}

	if !resRel.Pinned || len(resRel.Skills) != 1 || resRel.Skills[0].Skill != "go-lint" {
		t.Fatalf("expected pinned go-lint from web URL release, got %+v", resRel)
	}

	// 3-segment skills.sh URL installs matching skill with zero HTTP calls to skills.sh.
	homeDir2 := t.TempDir()

	resSh, err := Add(t.Context(), AddOptions{
		HomeDir:   homeDir2,
		RawSource: "https://skills.sh/acme/skills/pr-review",
		Yes:       true,
	})
	if err != nil {
		t.Fatalf("Add(skills.sh 3-segment): %v", err)
	}

	if len(resSh.Skills) != 1 || resSh.Skills[0].Skill != "pr-review" || resSh.Skills[0].Subpath != "skills/pr-review" {
		t.Fatalf("unexpected skills.sh install result: %+v", resSh.Skills)
	}
}

func TestAdd_EscapingSymlinkRejected(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")

	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	skillDir := filepath.Join(t.TempDir(), "evil-skill")
	writeTestSkill(t, skillDir, "evil-skill", "Contains escaping symlink.")

	if err := os.Symlink(outsideFile, filepath.Join(skillDir, "leak.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	_, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: skillDir})
	if !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("Add(escaping symlink) err = %v, want fsx.ErrPathEscape", err)
	}

	if _, statErr := os.Stat(SkillStorePath(homeDir, "evil-skill")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("unsafe skill should not be written to store")
	}
}

func TestAdd_EnableInsideAndOutsideProject(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skillDir := filepath.Join(t.TempDir(), "helper-skill")
	writeTestSkill(t, skillDir, "helper-skill", "Helper skill.")

	resOut, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: skillDir, Enable: true})
	if err != nil {
		t.Fatalf("Add(--enable outside project): %v", err)
	}

	if resOut.Enabled || !strings.Contains(resOut.OutsideProjectHint, "ars init && ars enable helper-skill") {
		t.Fatalf("expected OutsideProjectHint, got %+v", resOut)
	}

	projRoot := initEmptyTestProject(t, homeDir)

	resIn, err := Add(t.Context(), AddOptions{
		HomeDir:     homeDir,
		RawSource:   skillDir,
		ProjectRoot: projRoot,
		Enable:      true,
	})
	if err != nil {
		t.Fatalf("Add(--enable inside project): %v", err)
	}

	if !resIn.Enabled || resIn.EnableResult == nil {
		t.Fatalf("expected Enabled=true inside project, got %+v", resIn)
	}

	resHint, err := Add(t.Context(), AddOptions{
		HomeDir:     homeDir,
		RawSource:   skillDir,
		ProjectRoot: projRoot,
		Enable:      false,
	})
	if err != nil {
		t.Fatalf("Add(inside project without --enable): %v", err)
	}

	if !strings.Contains(resHint.InsideProjectHint, "ars enable helper-skill") {
		t.Fatalf("expected InsideProjectHint, got %q", resHint.InsideProjectHint)
	}
}

func TestAdd_SkillsShSelectorConflict(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	_, err := Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: "https://skills.sh/acme/skills/pr-review",
		All:       true,
	})
	if !errors.Is(err, gitx.ErrInvalidSource) {
		t.Fatalf("Add(3-seg skills.sh + --all) err = %v, want ErrInvalidSource", err)
	}

	_, err = Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: "https://skills.sh/acme/skills/pr-review",
		Skills:    []string{"other"},
	})
	if !errors.Is(err, gitx.ErrInvalidSource) {
		t.Fatalf("Add(3-seg skills.sh + --skill) err = %v, want ErrInvalidSource", err)
	}
}

// --- Test helpers for add_test.go and remove_test.go ---

func writeTestSkill(t *testing.T, dir, name, desc string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}

	content := "---\nname: " + name + "\ndescription: " + desc + "\n---\n# " + name + "\nBody.\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func configureOfflineGitRedirects(t *testing.T, urlToBareDir map[string]string) {
	t.Helper()

	var b strings.Builder
	for remoteURL, bareDir := range urlToBareDir {
		b.WriteString("[url \"")
		b.WriteString(bareDir)
		b.WriteString("\"]\n\tinsteadOf = ")
		b.WriteString(remoteURL)
		b.WriteString("\n")
	}

	cfgPath := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfgPath, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write gitconfig: %v", err)
	}

	t.Setenv("GIT_CONFIG_GLOBAL", cfgPath)
}

func createBareGitSkillRepo(t *testing.T, repoName, body string, withExecScript bool) string {
	t.Helper()

	base := t.TempDir()
	bareDir := filepath.Join(base, repoName+".git")
	workDir := filepath.Join(base, "work")

	runGitCmd(t, base, "init", "--bare", "--initial-branch=main", bareDir)
	runGitCmd(t, base, "init", "--initial-branch=main", workDir)
	runGitCmd(t, workDir, "config", "user.email", "test@example.com")
	runGitCmd(t, workDir, "config", "user.name", "Test User")
	runGitCmd(t, workDir, "remote", "add", "origin", bareDir)

	content := "---\nname: " + repoName + "\ndescription: Test git skill.\n---\n# " + repoName + "\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(workDir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	if withExecScript {
		scriptsDir := filepath.Join(workDir, "scripts")
		if err := os.MkdirAll(scriptsDir, 0o750); err != nil {
			t.Fatalf("mkdir scripts: %v", err)
		}

		scriptPath := filepath.Join(scriptsDir, "run.sh")
		//nolint:gosec // test fixture intentionally creates executable script inside t.TempDir()
		if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho hi\n"), 0o700); err != nil {
			t.Fatalf("write run.sh: %v", err)
		}
	}

	runGitCmd(t, workDir, "add", "-A")
	runGitCmd(t, workDir, "commit", "-m", "initial commit")
	runGitCmd(t, workDir, "push", "-u", "origin", "main")

	return bareDir
}

func createBareGitMonorepo(t *testing.T, repoName string, relDirs []string) string {
	t.Helper()

	base := t.TempDir()
	bareDir := filepath.Join(base, repoName+".git")
	workDir := filepath.Join(base, "work")

	runGitCmd(t, base, "init", "--bare", "--initial-branch=main", bareDir)
	runGitCmd(t, base, "init", "--initial-branch=main", workDir)
	runGitCmd(t, workDir, "config", "user.email", "test@example.com")
	runGitCmd(t, workDir, "config", "user.name", "Test User")
	runGitCmd(t, workDir, "remote", "add", "origin", bareDir)

	for _, rel := range relDirs {
		name := filepath.Base(rel)
		writeTestSkill(t, filepath.Join(workDir, filepath.FromSlash(rel)), name, "Monorepo skill "+name)
	}

	runGitCmd(t, workDir, "add", "-A")
	runGitCmd(t, workDir, "commit", "-m", "initial monorepo commit")
	runGitCmd(t, workDir, "push", "-u", "origin", "main")

	return bareDir
}

func pushCommitToBareRepo(t *testing.T, bareDir, newBody string) {
	t.Helper()

	workDir := filepath.Join(t.TempDir(), "update-work")
	runGitCmd(t, filepath.Dir(workDir), "clone", bareDir, workDir)
	runGitCmd(t, workDir, "config", "user.email", "test@example.com")
	runGitCmd(t, workDir, "config", "user.name", "Test User")

	content := "---\nname: updated\ndescription: Updated git skill.\n---\n# updated\n" + newBody + "\n"
	if err := os.WriteFile(filepath.Join(workDir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	runGitCmd(t, workDir, "add", "-A")
	runGitCmd(t, workDir, "commit", "-m", "update commit")
	runGitCmd(t, workDir, "push", "origin", "main")
}

func createBranchOnBareRepo(t *testing.T, bareDir, branch string) {
	t.Helper()

	workDir := filepath.Join(t.TempDir(), "branch-work")
	runGitCmd(t, filepath.Dir(workDir), "clone", bareDir, workDir)
	runGitCmd(t, workDir, "checkout", "-b", branch)
	runGitCmd(t, workDir, "push", "-u", "origin", branch)
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()

	//nolint:gosec // test helper invokes local git binary with controlled fixture arguments
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
}

func initEmptyTestProject(t *testing.T, homeDir string) string {
	t.Helper()

	projDir := t.TempDir()

	_, err := project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
	})
	if err != nil {
		t.Fatalf("project.Init: %v", err)
	}

	canon, err := project.CanonicalRoot(projDir)
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	return canon
}

func initTestProjectWithSkill(t *testing.T, homeDir, skillName string) string {
	t.Helper()

	projRoot := initEmptyTestProject(t, homeDir)

	lock, err := storelock.Acquire(t.Context(), homeDir, "test-enable")
	if err != nil {
		t.Fatalf("AcquireLibraryLock: %v", err)
	}

	defer func() { _ = lock.Unlock() }()

	if _, err := project.Enable(t.Context(), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projRoot,
		Skills:      []string{skillName},
	}); err != nil {
		t.Fatalf("project.Enable: %v", err)
	}

	return projRoot
}

func TestAdd_RejectsLocalSourceInsideStore(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if _, err := New(t.Context(), NewOptions{HomeDir: homeDir, Name: "inside-store"}); err != nil {
		t.Fatalf("New: %v", err)
	}

	_, err := Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: SkillStorePath(homeDir, "inside-store"),
	})
	if !errors.Is(err, gitx.ErrInvalidSource) {
		t.Fatalf("Add(local inside store) err = %v, want gitx.ErrInvalidSource", err)
	}
}

func TestAdd_RejectsSymlinkSubpath(t *testing.T) {
	t.Parallel()

	fetchDir := t.TempDir()
	realSub := filepath.Join(fetchDir, "real")
	writeTestSkill(t, realSub, "real", "Real skill.")

	if err := os.Symlink("real", filepath.Join(fetchDir, "link-sub")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	writeTestSkill(t, filepath.Join(realSub, "nested"), "nested", "Nested skill.")

	_, err := resolveContainedSubpath(fetchDir, "link-sub")
	if !errors.Is(err, gitx.ErrInvalidSource) {
		t.Fatalf("resolveContainedSubpath(symlink) err = %v, want gitx.ErrInvalidSource", err)
	}

	_, err = resolveContainedSubpath(fetchDir, "link-sub/nested")
	if !errors.Is(err, gitx.ErrInvalidSource) {
		t.Fatalf("resolveContainedSubpath(intermediate symlink) err = %v, want gitx.ErrInvalidSource", err)
	}
}

func TestAdd_DuplicateNormalizedNameCheckedBeforeCollision(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if _, err := New(t.Context(), NewOptions{HomeDir: homeDir, Name: "my-skill"}); err != nil {
		t.Fatalf("New: %v", err)
	}

	srcRoot := t.TempDir()
	writeTestSkill(t, filepath.Join(srcRoot, "a", "My_Skill"), "my-skill", "First.")
	writeTestSkill(t, filepath.Join(srcRoot, "b", "my-skill"), "my-skill", "Second.")

	_, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: srcRoot, All: true})
	if _, ok := errors.AsType[*DuplicateStoreNameError](err); !ok {
		t.Fatalf("expected DuplicateStoreNameError before AddCollisionError, got %v", err)
	}
}

func TestAdd_BeforeLockHookTriggersLockDrift(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skillDir := filepath.Join(t.TempDir(), "race-skill")
	writeTestSkill(t, skillDir, "race-skill", "Race skill.")

	_, err := Add(t.Context(), AddOptions{
		HomeDir:   homeDir,
		RawSource: skillDir,
		BeforeLockHook: func() error {
			_, newErr := New(t.Context(), NewOptions{HomeDir: homeDir, Name: "race-skill"})

			return newErr
		},
	})
	if !errors.Is(err, ErrLockDrift) {
		t.Fatalf("Add(BeforeLockHook drift) err = %v, want ErrLockDrift", err)
	}
}
