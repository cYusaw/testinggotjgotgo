package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/gitx"
)

const (
	testTargetAgents  = ".agents/skills"
	testTargetClaude  = ".claude/skills"
	testSkillAlpha    = "alpha"
	testSkillBeta     = "beta"
	testSkillPRReview = "pr-review"
	testProfileCore   = "core"
	testRepoURL       = "https://github.com/acme/skills.git"
)

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()

	if err := os.MkdirAll(path, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // test helper reads files under t.TempDir()
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return string(data)
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()

	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func mustReadlink(t *testing.T, link string) string {
	t.Helper()

	dest, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("readlink %s: %v", link, err)
	}

	return dest
}

func createTestStoreSkill(t *testing.T, homeDir, name string) string {
	t.Helper()

	skillDir := filepath.Join(homeDir, StoreDirName, name)
	mustMkdirAll(t, skillDir)

	skillMD := "---\nname: " + name + "\ndescription: test skill\n---\n\nBody.\n"
	mustWriteFile(t, filepath.Join(skillDir, "SKILL.md"), skillMD)

	return skillDir
}

func runGitForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(testCtx(t), "git", args...) //nolint:gosec // test helper runs git with static test args
	cmd.Dir = dir

	cmd.Env = append(
		os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}

	return strings.TrimSpace(string(out))
}

func initGitRepoForTest(t *testing.T, dir string) {
	t.Helper()

	runGitForTest(t, dir, "init")
	mustWriteFile(t, filepath.Join(dir, "README.md"), "hello\n")
	runGitForTest(t, dir, "add", "README.md")
	runGitForTest(t, dir, "commit", "-m", "initial")
}

func testCtx(t *testing.T) context.Context {
	t.Helper()

	return gitx.WithEnvLookup(t.Context(), func(string) string { return "" })
}
