package project

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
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

	res, err := RefreshGitHygiene(testCtx(t), repoDir, targets, skills, schema.IgnoreModeExclude, false)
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

	if stale, reason, staleErr := IsGitHygieneStale(testCtx(t), repoDir, m, skills, schema.IgnoreModeExclude); staleErr != nil || stale {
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

	if _, err := RefreshGitHygiene(testCtx(t), repoDir, targets, skills, schema.IgnoreModeGitignore, false); err != nil {
		t.Fatalf("RefreshGitHygiene gitignore: %v", err)
	}

	if got := mustReadFile(t, excludePath); strings.Contains(got, "ars managed") {
		t.Fatalf("info/exclude should have been cleaned:\n%s", got)
	}

	if got := mustReadFile(t, gitignorePath); !strings.Contains(got, "*.log\n") || !strings.Contains(got, wantBlock) {
		t.Fatalf(".gitignore missing user content or managed block:\n%s", got)
	}

	if _, err := RefreshGitHygiene(testCtx(t), repoDir, targets, skills, schema.IgnoreModeNone, false); err != nil {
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

	if _, err := RefreshGitHygiene(testCtx(t), pkgA, targets, []string{testSkillPRReview}, schema.IgnoreModeExclude, false); err != nil {
		t.Fatalf("RefreshGitHygiene pkgA: %v", err)
	}

	if _, err := RefreshGitHygiene(testCtx(t), pkgB, targets, []string{"ui-kit"}, schema.IgnoreModeExclude, false); err != nil {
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

	wtRes, err := RefreshGitHygiene(testCtx(t), wtDir, targets, []string{testSkillPRReview}, schema.IgnoreModeExclude, false)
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

	res, err := RefreshGitHygiene(testCtx(t), dir, []string{testTargetAgents}, []string{testSkillAlpha}, schema.IgnoreModeExclude, false)
	if err != nil {
		t.Fatalf("RefreshGitHygiene non-git exclude: %v", err)
	}

	if res.InGit || len(res.Actions) != 0 {
		t.Fatalf("expected silent no-op outside git repo, got %+v", res)
	}

	resGI, err := RefreshGitHygiene(testCtx(t), dir, []string{testTargetAgents}, []string{testSkillAlpha}, schema.IgnoreModeGitignore, false)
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
		testCtx(t),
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
		testCtx(t),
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

	stale, reason, err := IsGitHygieneStale(testCtx(t), projDir, m, skills, schema.IgnoreModeGitignore)
	if err != nil || stale {
		t.Fatalf("IsGitHygieneStale on CRLF file = (%v, %q, %v), want (false, \"\", nil)", stale, reason, err)
	}
}

func TestHygiene_UnclosedAndDuplicateBlocks(t *testing.T) {
	t.Parallel()

	t.Run("unclosed block fails closed without deleting user rules", func(t *testing.T) {
		t.Parallel()

		projDir := t.TempDir()
		giPath := filepath.Join(projDir, gitignoreFilename)
		original := "# >>> ars managed (root: .) >>>\n/.agents/skills/old\n.env\nsecrets/\n"
		mustWriteFile(t, giPath, original)

		_, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeGitignore,
			false,
		)
		if !errors.Is(err, ErrCorruptIgnoreBlock) {
			t.Fatalf("RefreshGitHygiene(unclosed) err = %v, want ErrCorruptIgnoreBlock", err)
		}

		if got := mustReadFile(t, giPath); got != original {
			t.Fatalf("unclosed .gitignore was mutated: got %q, want %q", got, original)
		}
	})

	t.Run("duplicate blocks are collapsed on upsert and fully removed on none", func(t *testing.T) {
		t.Parallel()

		projDir := t.TempDir()
		giPath := filepath.Join(projDir, gitignoreFilename)
		dup := "keep-top\n\n" +
			"# >>> ars managed (root: .) >>>\n/.agents/skills/a\n# <<< ars managed (root: .) <<<\n\n" +
			"keep-mid\n\n" +
			"# >>> ars managed (root: .) >>>\n/.agents/skills/b\n# <<< ars managed (root: .) <<<\n\n" +
			"keep-bot\n"
		mustWriteFile(t, giPath, dup)

		if _, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeGitignore,
			false,
		); err != nil {
			t.Fatalf("RefreshGitHygiene(dup upsert): %v", err)
		}

		afterUpsert := mustReadFile(t, giPath)
		if strings.Count(afterUpsert, blockStartMarker(".")) != 1 {
			t.Fatalf("expected 1 managed block after upsert, got:\n%s", afterUpsert)
		}

		for _, kept := range []string{"keep-top", "keep-mid", "keep-bot"} {
			if !strings.Contains(afterUpsert, kept) {
				t.Fatalf("missing preserved user line %q in:\n%s", kept, afterUpsert)
			}
		}

		if _, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeNone,
			false,
		); err != nil {
			t.Fatalf("RefreshGitHygiene(dup remove): %v", err)
		}

		afterRemove := mustReadFile(t, giPath)
		if strings.Contains(afterRemove, "ars managed") {
			t.Fatalf("expected all managed blocks removed, got:\n%s", afterRemove)
		}
	})
}

func TestHygiene_EscapesMetacharactersAndStaleAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("escapes bracketed monorepo relRoot in info/exclude", func(t *testing.T) {
		t.Parallel()

		repoDir := t.TempDir()
		initGitRepoForTest(t, repoDir)

		appDir := filepath.Join(repoDir, "apps", "[web]")
		mustMkdirAll(t, appDir)

		if _, err := RefreshGitHygiene(
			testCtx(t),
			appDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeExclude,
			false,
		); err != nil {
			t.Fatalf("RefreshGitHygiene([web]): %v", err)
		}

		excludeText := mustReadFile(t, filepath.Join(repoDir, ".git", "info", "exclude"))

		wantLine := `/apps/\[web\]/.agents/skills/` + testSkillAlpha
		if !strings.Contains(excludeText, wantLine) {
			t.Fatalf("expected escaped pattern %q in exclude:\n%s", wantLine, excludeText)
		}
	})

	t.Run("IsGitHygieneStale detects active and inactive drift, dryRun does not write", func(t *testing.T) {
		t.Parallel()

		projDir := t.TempDir()
		initGitRepoForTest(t, projDir)

		m := schema.NewManifest()
		m.Targets = []string{testTargetAgents}

		stale, reason, err := IsGitHygieneStale(
			testCtx(t),
			projDir,
			m,
			[]string{testSkillAlpha},
			schema.IgnoreModeGitignore,
		)
		if err != nil || !stale || reason == "" {
			t.Fatalf("IsGitHygieneStale(active missing) = (%v, %q, %v), want stale=true", stale, reason, err)
		}

		// DryRun should report action without creating .gitignore.
		dryRes, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			m.Targets,
			[]string{testSkillAlpha},
			schema.IgnoreModeGitignore,
			true,
		)
		if err != nil || len(dryRes.Actions) == 0 {
			t.Fatalf("RefreshGitHygiene(dryRun) = (%+v, %v), want planned action", dryRes, err)
		}

		if _, statErr := os.Stat(filepath.Join(projDir, gitignoreFilename)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("dryRun should not create .gitignore, stat err = %v", statErr)
		}

		// Write gitignore, then check staleness under mode=none (inactive leftover).
		if _, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			m.Targets,
			[]string{testSkillAlpha},
			schema.IgnoreModeGitignore,
			false,
		); err != nil {
			t.Fatalf("RefreshGitHygiene(live): %v", err)
		}

		stale, reason, err = IsGitHygieneStale(
			testCtx(t),
			projDir,
			m,
			[]string{testSkillAlpha},
			schema.IgnoreModeNone,
		)
		if err != nil || !stale || !strings.Contains(reason, "inactive ignore file") {
			t.Fatalf("IsGitHygieneStale(inactive) = (%v, %q, %v), want inactive stale", stale, reason, err)
		}
	})
}

func TestHygiene_UnsupportedModeAndDirectoryGitignore(t *testing.T) {
	t.Parallel()

	t.Run("unsupported mode and directory gitignore fail", func(t *testing.T) {
		t.Parallel()

		projDir := t.TempDir()
		if _, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			"bogus",
			false,
		); err == nil {
			t.Fatalf("expected error for unsupported ignoreMode")
		}

		mustMkdirAll(t, filepath.Join(projDir, gitignoreFilename))

		if _, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeGitignore,
			false,
		); !errors.Is(err, fsx.ErrNotRegularFile) {
			t.Fatalf("directory .gitignore err = %v, want ErrNotRegularFile", err)
		}
	})
}

func TestHygiene_NoTrailingNewlineAndNestedStartMarker(t *testing.T) {
	t.Parallel()

	t.Run("appends managed block cleanly when existing file lacks trailing newline", func(t *testing.T) {
		t.Parallel()

		projDir := t.TempDir()
		giPath := filepath.Join(projDir, gitignoreFilename)
		mustWriteFile(t, giPath, "dist/")

		if _, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeGitignore,
			false,
		); err != nil {
			t.Fatalf("RefreshGitHygiene(no trailing newline): %v", err)
		}

		got := mustReadFile(t, giPath)
		if !strings.HasPrefix(got, "dist/\n\n# >>> ars managed (root: .) >>>\n") {
			t.Fatalf("unexpected .gitignore content:\n%q", got)
		}
	})

	t.Run("nested start marker without closing end marker returns ErrCorruptIgnoreBlock", func(t *testing.T) {
		t.Parallel()

		projDir := t.TempDir()
		giPath := filepath.Join(projDir, gitignoreFilename)
		nested := "# >>> ars managed (root: .) >>>\n# >>> ars managed (root: .) >>>\n# <<< ars managed (root: .) <<<\n"
		mustWriteFile(t, giPath, nested)

		if _, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeGitignore,
			false,
		); !errors.Is(err, ErrCorruptIgnoreBlock) {
			t.Fatalf("RefreshGitHygiene(nested start) err = %v, want ErrCorruptIgnoreBlock", err)
		}
	})
}

func TestRefreshGitHygiene_RejectsSymlinkedGitPaths(t *testing.T) {
	t.Parallel()

	t.Run("symlinked .git", func(t *testing.T) {
		t.Parallel()

		realRepo := t.TempDir()
		initGitRepoForTest(t, realRepo)

		projDir := t.TempDir()
		mustSymlink(t, filepath.Join(realRepo, ".git"), filepath.Join(projDir, ".git"))

		_, err := RefreshGitHygiene(
			testCtx(t),
			projDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeExclude,
			false,
		)
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("RefreshGitHygiene(symlinked .git) err = %v, want ErrPathEscape", err)
		}

		m := schema.NewManifest()
		m.Targets = []string{testTargetAgents}

		if _, _, staleErr := IsGitHygieneStale(
			testCtx(t),
			projDir,
			m,
			[]string{testSkillAlpha},
			schema.IgnoreModeExclude,
		); !errors.Is(staleErr, fsx.ErrPathEscape) {
			t.Fatalf("IsGitHygieneStale(symlinked .git) err = %v, want ErrPathEscape", staleErr)
		}
	})

	t.Run("symlinked .git/info", func(t *testing.T) {
		t.Parallel()

		repoDir := t.TempDir()
		initGitRepoForTest(t, repoDir)

		outsideDir := t.TempDir()
		infoDir := filepath.Join(repoDir, ".git", "info")

		if err := os.RemoveAll(infoDir); err != nil {
			t.Fatalf("remove .git/info: %v", err)
		}

		mustSymlink(t, outsideDir, infoDir)

		_, err := RefreshGitHygiene(
			testCtx(t),
			repoDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeExclude,
			false,
		)
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("RefreshGitHygiene(symlinked .git/info) err = %v, want ErrPathEscape", err)
		}

		if _, statErr := os.Stat(filepath.Join(outsideDir, "exclude")); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("external exclude file must not be created, stat err = %v", statErr)
		}

		m := schema.NewManifest()
		m.Targets = []string{testTargetAgents}

		if _, _, staleErr := IsGitHygieneStale(
			testCtx(t),
			repoDir,
			m,
			[]string{testSkillAlpha},
			schema.IgnoreModeExclude,
		); !errors.Is(staleErr, fsx.ErrPathEscape) {
			t.Fatalf("IsGitHygieneStale(symlinked .git/info) err = %v, want ErrPathEscape", staleErr)
		}
	})

	t.Run("symlinked .git/info/exclude", func(t *testing.T) {
		t.Parallel()

		repoDir := t.TempDir()
		initGitRepoForTest(t, repoDir)

		outsideFile := filepath.Join(t.TempDir(), "outside.txt")
		mustWriteFile(t, outsideFile, "KEEP_ME\n")

		excludePath := filepath.Join(repoDir, ".git", "info", "exclude")
		if err := os.Remove(excludePath); err != nil {
			t.Fatalf("remove exclude: %v", err)
		}

		mustSymlink(t, outsideFile, excludePath)

		_, err := RefreshGitHygiene(
			testCtx(t),
			repoDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			schema.IgnoreModeExclude,
			false,
		)
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("RefreshGitHygiene(symlinked info/exclude) err = %v, want ErrPathEscape", err)
		}

		if got := mustReadFile(t, outsideFile); got != "KEEP_ME\n" {
			t.Fatalf("external file was modified: got %q, want %q", got, "KEEP_ME\n")
		}
	})
}

func TestRefreshGitHygiene_RejectsNonGitGitDirFallback(t *testing.T) {
	projDir := t.TempDir()
	outsideDir := t.TempDir()

	mustWriteFile(t, filepath.Join(projDir, ".git"), "gitdir: "+outsideDir+"\n")

	t.Setenv("PATH", "")

	_, err := RefreshGitHygiene(
		testCtx(t),
		projDir,
		[]string{testTargetAgents},
		[]string{testSkillAlpha},
		schema.IgnoreModeExclude,
		false,
	)
	if err == nil {
		t.Fatalf("RefreshGitHygiene(non-git gitdir fallback) err = nil, want error")
	}

	if _, statErr := os.Stat(filepath.Join(outsideDir, "info", "exclude")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("external info/exclude must not be created, stat err = %v", statErr)
	}
}

func TestHygiene_MissingInfoDirReadOnlyAndWrite(t *testing.T) {
	t.Parallel()

	repoDir := t.TempDir()
	initGitRepoForTest(t, repoDir)

	infoDir := filepath.Join(repoDir, ".git", "info")
	if err := os.RemoveAll(infoDir); err != nil {
		t.Fatalf("remove .git/info: %v", err)
	}

	m := schema.NewManifest()
	m.Targets = []string{testTargetAgents}

	stale, _, err := IsGitHygieneStale(
		testCtx(t),
		repoDir,
		m,
		[]string{testSkillAlpha},
		schema.IgnoreModeExclude,
	)
	if err != nil || !stale {
		t.Fatalf("IsGitHygieneStale(missing info/) = (%v, %v), want (true, nil)", stale, err)
	}

	if _, statErr := os.Stat(infoDir); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("IsGitHygieneStale must not create .git/info, stat err = %v", statErr)
	}

	if _, err := RefreshGitHygiene(
		testCtx(t),
		repoDir,
		m.Targets,
		[]string{testSkillAlpha},
		schema.IgnoreModeExclude,
		false,
	); err != nil {
		t.Fatalf("RefreshGitHygiene(missing info/): %v", err)
	}

	got := mustReadFile(t, filepath.Join(infoDir, "exclude"))
	if !strings.Contains(got, "/.agents/skills/alpha\n") {
		t.Fatalf("info/exclude missing expected entry:\n%s", got)
	}
}

func TestBuildHygienePlan_NoGitSubprocess(t *testing.T) {
	repoDir := t.TempDir()
	initGitRepoForTest(t, repoDir)

	nestedDir := filepath.Join(repoDir, "apps", "web")
	if err := os.MkdirAll(nestedDir, 0o750); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	wtDir := filepath.Join(t.TempDir(), "linked-wt-hygiene")
	runGitForTest(t, repoDir, "worktree", "add", "-b", "wt-hygiene", wtDir)

	nonGitDir := t.TempDir()

	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "git-invocations.log")
	shimPath := filepath.Join(binDir, "git")
	script := "#!/bin/sh\necho \"$*\" >> " + logPath + "\nexit 99\n"

	if err := os.WriteFile(shimPath, []byte(script), 0o700); err != nil { //nolint:gosec // test shim executable
		t.Fatalf("write git shim: %v", err)
	}

	t.Setenv("PATH", binDir)

	targets := []string{testTargetAgents}
	skills := []string{testSkillAlpha}

	rootPlan, err := buildHygienePlan(testCtx(t), repoDir, targets, skills, schema.IgnoreModeExclude)
	if err != nil || !rootPlan.inGit || rootPlan.isLinkedWorktree || rootPlan.relRoot != "." || !rootPlan.writeExclude {
		t.Fatalf("buildHygienePlan(root) = (%+v, %v), want inGit=true relRoot=. writeExclude=true", rootPlan, err)
	}

	nestedPlan, err := buildHygienePlan(testCtx(t), nestedDir, targets, skills, schema.IgnoreModeExclude)
	if err != nil || !nestedPlan.inGit || nestedPlan.isLinkedWorktree || nestedPlan.relRoot != "apps/web" {
		t.Fatalf("buildHygienePlan(nested) = (%+v, %v), want inGit=true relRoot=apps/web", nestedPlan, err)
	}

	wtPlan, err := buildHygienePlan(testCtx(t), wtDir, targets, skills, schema.IgnoreModeExclude)
	if err != nil || !wtPlan.inGit || !wtPlan.isLinkedWorktree || !wtPlan.writeExclude {
		t.Fatalf("buildHygienePlan(worktree) = (%+v, %v), want inGit=true isLinkedWorktree=true", wtPlan, err)
	}

	nonGitPlan, err := buildHygienePlan(testCtx(t), nonGitDir, targets, skills, schema.IgnoreModeExclude)
	if err != nil || nonGitPlan.inGit || nonGitPlan.isLinkedWorktree || nonGitPlan.writeExclude || nonGitPlan.excludePath != "" {
		t.Fatalf("buildHygienePlan(non-git) = (%+v, %v), want inGit=false", nonGitPlan, err)
	}

	if data, readErr := os.ReadFile(logPath); readErr == nil { //nolint:gosec // test log path inside t.TempDir()
		t.Fatalf("git subprocess was unexpectedly invoked by buildHygienePlan:\n%s", string(data))
	}
}
