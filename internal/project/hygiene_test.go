package project

import (
	"ars/internal/fsx"
	"ars/internal/schema"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefreshGitHygiene_NormalRepoAndModeSwitching(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	initGitRepoForTest(t, repoDir)

	gitignorePath := filepath.Join(repoDir, ".gitignore")
	mustWriteFile(t, gitignorePath, "*.log\n")

	targets := []string{testTargetAgents}
	skills := []string{testSkillAlpha, testSkillBeta}
	excludePath := filepath.Join(repoDir, ".git", "info", "exclude")
	wantBlock := "# >>> ars managed (root: .) >>>\n/.agents/skills/alpha\n/.agents/skills/beta\n# <<< ars managed (root: .) <<<\n"

	res, err := RefreshGitHygiene(t.Context(), repoDir, targets, skills, schema.IgnoreModeExclude, false)
	if err != nil {
		t.Fatalf("RefreshGitHygiene exclude: %v", err)
	}

	if res.WorktreeWarning != "" {
		t.Fatalf("unexpected worktree warning: %q", res.WorktreeWarning)
	}

	if got := mustReadFile(t, excludePath); !strings.Contains(got, wantBlock) {
		t.Fatalf("info/exclude missing expected block:\n%s", got)
	}

	m := schema.NewManifest()
	m.Targets = targets

	if stale, reason, staleErr := IsGitHygieneStale(t.Context(), repoDir, m, skills, schema.IgnoreModeExclude); staleErr != nil || stale {
		t.Fatalf("IsGitHygieneStale = (%v, %q, %v), want (false, \"\", nil)", stale, reason, staleErr)
	}

	assertHygieneModeSwitches(t, repoDir, excludePath, gitignorePath, targets, skills, wantBlock)
}

func assertHygieneModeSwitches(
	t *testing.T,
	repoDir, excludePath, gitignorePath string,
	targets, skills []string,
	wantBlock string,
) {
	t.Helper()

	if _, err := RefreshGitHygiene(t.Context(), repoDir, targets, skills, schema.IgnoreModeGitignore, false); err != nil {
		t.Fatalf("RefreshGitHygiene gitignore: %v", err)
	}

	if got := mustReadFile(t, excludePath); strings.Contains(got, "ars managed") {
		t.Fatalf("info/exclude should have been cleaned:\n%s", got)
	}

	if got := mustReadFile(t, gitignorePath); !strings.Contains(got, "*.log\n") || !strings.Contains(got, wantBlock) {
		t.Fatalf(".gitignore missing user content or managed block:\n%s", got)
	}

	if _, err := RefreshGitHygiene(t.Context(), repoDir, targets, skills, schema.IgnoreModeNone, false); err != nil {
		t.Fatalf("RefreshGitHygiene none: %v", err)
	}

	if got := mustReadFile(t, gitignorePath); got != "*.log\n" {
		t.Fatalf(".gitignore after none = %q, want %q", got, "*.log\n")
	}
}

func TestRefreshGitHygiene_NestedMonorepoAndLinkedWorktree(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	initGitRepoForTest(t, repoDir)

	pkgA := filepath.Join(repoDir, "packages", "api")
	pkgB := filepath.Join(repoDir, "packages", "web")

	mustMkdirAll(t, pkgA)
	mustMkdirAll(t, pkgB)

	targets := []string{testTargetAgents}

	if _, err := RefreshGitHygiene(t.Context(), pkgA, targets, []string{testSkillPRReview}, schema.IgnoreModeExclude, false); err != nil {
		t.Fatalf("RefreshGitHygiene pkgA: %v", err)
	}

	if _, err := RefreshGitHygiene(t.Context(), pkgB, targets, []string{"ui-kit"}, schema.IgnoreModeExclude, false); err != nil {
		t.Fatalf("RefreshGitHygiene pkgB: %v", err)
	}

	text := mustReadFile(t, filepath.Join(repoDir, ".git", "info", "exclude"))
	if !strings.Contains(text, "# >>> ars managed (root: packages/api) >>>\n/packages/api/.agents/skills/pr-review\n# <<< ars managed (root: packages/api) <<<") {
		t.Fatalf("missing packages/api block in info/exclude:\n%s", text)
	}

	if !strings.Contains(text, "# >>> ars managed (root: packages/web) >>>\n/packages/web/.agents/skills/ui-kit\n# <<< ars managed (root: packages/web) <<<") {
		t.Fatalf("missing packages/web block in info/exclude:\n%s", text)
	}

	wtDir := filepath.Join(t.TempDir(), "wt")
	runGitForTest(t, repoDir, "worktree", "add", "-b", "wt-branch", wtDir)

	wtRes, err := RefreshGitHygiene(t.Context(), wtDir, targets, []string{testSkillPRReview}, schema.IgnoreModeExclude, false)
	if err != nil {
		t.Fatalf("RefreshGitHygiene worktree: %v", err)
	}

	if !strings.Contains(wtRes.WorktreeWarning, "ars config --project set ignoreMode gitignore") {
		t.Fatalf("WorktreeWarning = %q, want gitignore suggestion", wtRes.WorktreeWarning)
	}
}

func TestRefreshGitHygiene_NonGitDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	res, err := RefreshGitHygiene(t.Context(), dir, []string{testTargetAgents}, []string{testSkillAlpha}, schema.IgnoreModeExclude, false)
	if err != nil {
		t.Fatalf("RefreshGitHygiene non-git exclude: %v", err)
	}

	if res.InGit || len(res.Actions) != 0 {
		t.Fatalf("expected silent no-op outside git repo, got %+v", res)
	}

	resGI, err := RefreshGitHygiene(t.Context(), dir, []string{testTargetAgents}, []string{testSkillAlpha}, schema.IgnoreModeGitignore, false)
	if err != nil {
		t.Fatalf("RefreshGitHygiene non-git gitignore: %v", err)
	}

	if len(resGI.Actions) != 1 {
		t.Fatalf("expected 1 action for non-git gitignore mode, got %+v", resGI.Actions)
	}

	if got := mustReadFile(t, filepath.Join(dir, ".gitignore")); !strings.Contains(got, "/.agents/skills/alpha\n") {
		t.Fatalf(".gitignore = %q, want /.agents/skills/alpha", got)
	}
}

func TestRefreshGitHygiene_RefusesSymlinkedGitignore(t *testing.T) {
	t.Parallel()

	projDir := t.TempDir()
	secretPath := filepath.Join(t.TempDir(), "secret.txt")
	mustWriteFile(t, secretPath, "TOP_SECRET=1\n")

	giPath := filepath.Join(projDir, ".gitignore")
	mustSymlink(t, secretPath, giPath)

	_, err := RefreshGitHygiene(
		t.Context(),
		projDir,
		[]string{testTargetAgents},
		[]string{testSkillAlpha},
		schema.IgnoreModeGitignore,
		false,
	)
	if !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("RefreshGitHygiene on symlinked .gitignore err = %v, want ErrPathEscape", err)
	}

	info, lstatErr := os.Lstat(giPath)
	if lstatErr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf(".gitignore symlink should remain untouched: err=%v mode=%v", lstatErr, info.Mode())
	}
}

func TestRefreshGitHygiene_PreservesCRLFOutsideBlock(t *testing.T) {
	t.Parallel()

	projDir := t.TempDir()
	giPath := filepath.Join(projDir, ".gitignore")
	mustWriteFile(t, giPath, "node_modules/\r\ndist/\r\n")

	targets := []string{testTargetAgents}
	skills := []string{testSkillAlpha}

	if _, err := RefreshGitHygiene(
		t.Context(),
		projDir,
		targets,
		skills,
		schema.IgnoreModeGitignore,
		false,
	); err != nil {
		t.Fatalf("RefreshGitHygiene CRLF: %v", err)
	}

	got := mustReadFile(t, giPath)
	if !strings.HasPrefix(got, "node_modules/\r\ndist/\r\n") {
		t.Fatalf("CRLF lines outside managed block were modified: %q", got)
	}

	m := schema.NewManifest()
	m.Targets = targets

	stale, reason, err := IsGitHygieneStale(t.Context(), projDir, m, skills, schema.IgnoreModeGitignore)
	if err != nil || stale {
		t.Fatalf("IsGitHygieneStale on CRLF file = (%v, %q, %v), want (false, \"\", nil)", stale, reason, err)
	}
}
