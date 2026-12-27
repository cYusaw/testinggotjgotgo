package gitx_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
)

func emptyEnv(string) string { return "" }

func testCtx(t *testing.T) context.Context {
	t.Helper()

	return gitx.WithEnvLookup(t.Context(), emptyEnv)
}

func TestGitTimeout(t *testing.T) {
	t.Parallel()

	t.Run("default when unset", func(t *testing.T) {
		t.Parallel()

		got, err := gitx.GitTimeout(emptyEnv)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got != gitx.DefaultGitTimeout {
			t.Errorf("GitTimeout(emptyEnv) = %v, want %v", got, gitx.DefaultGitTimeout)
		}
	})

	t.Run("valid custom duration", func(t *testing.T) {
		t.Parallel()

		got, err := gitx.GitTimeout(func(key string) string {
			if key == gitx.EnvGitTimeout {
				return "15s"
			}

			return ""
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got != 15*time.Second {
			t.Errorf("GitTimeout(getenv) = %v, want 15s", got)
		}
	})

	for _, bad := range []string{"0s", "-5s", "not-a-duration"} {
		t.Run("invalid_"+bad, func(t *testing.T) {
			t.Parallel()

			_, err := gitx.GitTimeout(func(key string) string {
				if key == gitx.EnvGitTimeout {
					return bad
				}

				return ""
			})
			if !errors.Is(err, gitx.ErrInvalidTimeout) {
				t.Fatalf("GitTimeout(%q) err = %v, want ErrInvalidTimeout", bad, err)
			}
		})
	}
}

func TestRunGit_ActualTimeout(t *testing.T) {
	fakeBinDir := t.TempDir()
	fakeGit := filepath.Join(fakeBinDir, "git")
	script := "#!/bin/sh\nsleep 5\n"

	//nolint:gosec // executable test stub inside t.TempDir()
	if err := os.WriteFile(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake git: %v", err)
	}

	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx := gitx.WithEnvLookup(t.Context(), func(key string) string {
		if key == gitx.EnvGitTimeout {
			return "150ms"
		}

		return ""
	})

	_, _, err := gitx.Fetch(
		ctx,
		t.TempDir(),
		"",
		filepath.Join(t.TempDir(), "out"),
	)
	if !errors.Is(err, gitx.ErrGitFailed) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Fetch timeout err = %v, want ErrGitFailed wrapping context.DeadlineExceeded", err)
	}
}

func TestRunGit_IsolatesGitDirEnv(t *testing.T) {
	otherRepo := createTestWorkingRepo(t)
	targetRepo := createTestWorkingRepo(t)

	t.Setenv("GIT_DIR", filepath.Join(otherRepo, ".git"))
	t.Setenv("GIT_WORK_TREE", otherRepo)

	root, ok := gitx.RepoRoot(testCtx(t), targetRepo)
	if !ok || evalClean(t, root) != evalClean(t, targetRepo) {
		t.Fatalf(
			"RepoRoot with inherited GIT_DIR = (%q, %v), want (%q, true)",
			root,
			ok,
			targetRepo,
		)
	}

	excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), targetRepo)
	wantExclude := filepath.Join(
		evalClean(t, targetRepo),
		".git",
		"info",
		"exclude",
	)
	excludeOK := err == nil && inGit && !isLinked && evalClean(t, excludePath) == wantExclude

	if !excludeOK {
		t.Fatalf(
			"ExcludeInfo with inherited GIT_DIR = (%q, linked=%v, inGit=%v, err=%v), want %q",
			excludePath,
			isLinked,
			inGit,
			err,
			wantExclude,
		)
	}
}

func TestDefaultBranch(t *testing.T) {
	t.Parallel()

	bareDir, _ := createTestBareRepo(t, testMainBranch)

	branch, ok := gitx.DefaultBranch(testCtx(t), bareDir)
	if !ok || branch != testMainBranch {
		t.Fatalf(
			"DefaultBranch() = (%q, %v), want (%q, true)",
			branch,
			ok,
			testMainBranch,
		)
	}

	trunkBare, _ := createTestBareRepo(t, "trunk")

	branch, ok = gitx.DefaultBranch(testCtx(t), trunkBare)
	if !ok || branch != "trunk" {
		t.Fatalf(
			"DefaultBranch(trunk) = (%q, %v), want (%q, true)",
			branch,
			ok,
			"trunk",
		)
	}

	if got, found := gitx.DefaultBranch(testCtx(t), filepath.Join(t.TempDir(), "missing.git")); found || got != "" {
		t.Errorf("DefaultBranch(missing) = (%q, %v), want (\"\", false)", got, found)
	}
}

func TestFetch_BranchAndTag(t *testing.T) {
	t.Parallel()

	bareDir, commits := createTestBareRepo(t, testMainBranch)

	tests := []struct {
		name       string
		ref        string
		wantRef    string
		wantCommit string
	}{
		{
			name:       "default branch shallow clone",
			ref:        "",
			wantRef:    testMainBranch,
			wantCommit: commits.mainTip,
		},
		{
			name:       "named branch shallow clone",
			ref:        "feature",
			wantRef:    "feature",
			wantCommit: commits.featureTip,
		},
		{
			name:       "tag shallow clone",
			ref:        testTagV100,
			wantRef:    testTagV100,
			wantCommit: commits.firstCommit,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dest := filepath.Join(t.TempDir(), "clone")

			ref, sha, err := gitx.Fetch(
				testCtx(t),
				bareDir,
				tt.ref,
				dest,
			)
			if err != nil {
				t.Fatalf("Fetch(%q) error: %v", tt.ref, err)
			}

			if ref != tt.wantRef || sha != tt.wantCommit {
				t.Errorf(
					"got (%q, %q), want (%q, %q)",
					ref,
					sha,
					tt.wantRef,
					tt.wantCommit,
				)
			}
		})
	}
}

func TestFetch_CommitSHA(t *testing.T) {
	t.Parallel()

	t.Run("direct shallow SHA fetch", func(t *testing.T) {
		t.Parallel()

		bareDir, commits := createTestBareRepo(t, testMainBranch)
		runTestGit(
			t,
			bareDir,
			"config",
			"uploadpack.allowAnySHA1InWant",
			"true",
		)

		dest := filepath.Join(t.TempDir(), "sha-direct")

		ref, sha, err := gitx.Fetch(
			testCtx(t),
			bareDir,
			commits.firstCommit,
			dest,
		)
		if err != nil {
			t.Fatalf("Fetch direct SHA error: %v", err)
		}

		if ref != commits.firstCommit || sha != commits.firstCommit {
			t.Errorf(
				"got (%q, %q), want (%q, %q)",
				ref,
				sha,
				commits.firstCommit,
				commits.firstCommit,
			)
		}
	})

	t.Run("rejects non-empty destination directory", func(t *testing.T) {
		t.Parallel()

		bareDir, commits := createTestBareRepo(t, testMainBranch)
		dest := t.TempDir()

		if err := os.WriteFile(filepath.Join(dest, "existing.txt"), []byte("x"), 0o600); err != nil {
			t.Fatalf("write existing.txt: %v", err)
		}

		_, _, err := gitx.Fetch(
			testCtx(t),
			bareDir,
			commits.firstCommit,
			dest,
		)
		if !errors.Is(err, gitx.ErrGitFailed) {
			t.Fatalf("Fetch(non-empty dest) err = %v, want ErrGitFailed", err)
		}
	})
}

func TestFetch_CommitSHA_Fallback(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		pickSHA     func(testRepoCommits) string
		fileName    string
		wantContent string
	}{
		{
			name:        "tag-only SHA",
			pickSHA:     func(c testRepoCommits) string { return c.tagOnlyCommit },
			fileName:    "tagonly.txt",
			wantContent: "tag-only",
		},
		{
			name:        "untagged non-tip ancestor SHA",
			pickSHA:     func(c testRepoCommits) string { return c.middleCommit },
			fileName:    "middle.txt",
			wantContent: "middle",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			bareDir, commits := createTestBareRepo(t, testMainBranch)
			runTestGit(
				t,
				bareDir,
				"config",
				"uploadpack.allowAnySHA1InWant",
				"false",
			)
			runTestGit(
				t,
				bareDir,
				"config",
				"uploadpack.allowReachableSHA1InWant",
				"false",
			)

			wantSHA := tc.pickSHA(commits)
			dest := filepath.Join(t.TempDir(), "sha-fallback")

			ref, sha, err := gitx.Fetch(
				testCtx(t),
				bareDir,
				wantSHA,
				dest,
			)
			if err != nil {
				t.Fatalf("Fetch fallback SHA error: %v", err)
			}

			if ref != wantSHA || sha != wantSHA {
				t.Errorf(
					"got (%q, %q), want (%q, %q)",
					ref,
					sha,
					wantSHA,
					wantSHA,
				)
			}

			targetFile := filepath.Join(dest, tc.fileName)

			data, err := os.ReadFile(targetFile) //nolint:gosec // test reads file inside t.TempDir()
			if err != nil {
				t.Fatalf("read %s: %v", tc.fileName, err)
			}

			if strings.TrimSpace(string(data)) != tc.wantContent {
				t.Errorf(
					"%s = %q, want %q",
					tc.fileName,
					string(data),
					tc.wantContent,
				)
			}
		})
	}
}

func TestFetch_CommitSHA_UnshallowedFallback(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up git: %v", err)
	}

	bareDir, commits := createTestBareRepo(t, testMainBranch)

	fakeBinDir := t.TempDir()
	fakeGit := filepath.Join(fakeBinDir, "git")
	script := fmt.Sprintf(
		`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "--depth" ]; then
    echo "server rejects unadvertised object" >&2
    exit 128
  fi
done
exec %q "$@"
`,
		realGit,
	)

	//nolint:gosec // executable test wrapper inside t.TempDir()
	if err := os.WriteFile(fakeGit, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake git wrapper: %v", err)
	}

	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	dest := filepath.Join(t.TempDir(), "sha-unshallowed")

	ref, sha, err := gitx.Fetch(
		testCtx(t),
		bareDir,
		commits.middleCommit,
		dest,
	)
	if err != nil {
		t.Fatalf("Fetch unshallowed fallback error: %v", err)
	}

	if ref != commits.middleCommit || sha != commits.middleCommit {
		t.Errorf(
			"got (%q, %q), want (%q, %q)",
			ref,
			sha,
			commits.middleCommit,
			commits.middleCommit,
		)
	}

	data, err := os.ReadFile(filepath.Join(dest, "middle.txt")) //nolint:gosec // test reads file inside t.TempDir()
	if err != nil {
		t.Fatalf("read middle.txt: %v", err)
	}

	if strings.TrimSpace(string(data)) != "middle" {
		t.Errorf("middle.txt = %q, want middle", string(data))
	}
}

func TestFetch_AllowsCompressedIPv6URLValidation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(testCtx(t))
	cancel()

	_, _, err := gitx.Fetch(
		ctx,
		"https://[::1]/team/repo.git",
		"",
		filepath.Join(t.TempDir(), "ipv6"),
	)
	if errors.Is(err, gitx.ErrInvalidSource) {
		t.Fatalf("Fetch(compressed IPv6 URL) should not fail validation with ErrInvalidSource, got: %v", err)
	}
}

func TestFetch_RejectsUnsafeArguments(t *testing.T) {
	t.Parallel()

	bareDir, _ := createTestBareRepo(t, testMainBranch)

	cases := []struct {
		name string
		repo string
		ref  string
		dest string
	}{
		{name: "leading hyphen repo", repo: "--upload-pack=id", dest: t.TempDir()},
		{name: "ext transport", repo: "ext::sh -c id", dest: t.TempDir()},
		{name: "arbitrary remote helper", repo: "fd::17/foo", dest: t.TempDir()},
		{name: "skills.sh host blocked", repo: "https://skills.sh/acme/repo", dest: t.TempDir()},
		{name: "git+ssh scheme bypass", repo: "git+ssh://-oProxyCommand=id/acme/repo", dest: t.TempDir()},
		{name: "ssh+git scheme bypass", repo: "ssh+git://-oProxyCommand=id/acme/repo", dest: t.TempDir()},
		{name: "http scheme", repo: "http://github.com/acme/repo.git", dest: t.TempDir()},
		{name: "file scheme", repo: "file:///tmp/repo.git", dest: t.TempDir()},
		{name: "scp option injection", repo: "git@-oProxyCommand=id:acme/repo.git", dest: t.TempDir()},
		{name: "non-git SCP option injection", repo: "alice@-oProxyCommand=id:acme/repo.git", dest: t.TempDir()},
		{name: "uppercase SCP option injection", repo: "GIT@-oProxyCommand=id:acme/repo.git", dest: t.TempDir()},
		{name: "leading hyphen ref", repo: bareDir, ref: "--branch=main", dest: t.TempDir()},
		{name: "leading hyphen dest", repo: bareDir, ref: testMainBranch, dest: "-bad-dest"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, _, err := gitx.Fetch(
				testCtx(t),
				tc.repo,
				tc.ref,
				tc.dest,
			)
			if !errors.Is(err, gitx.ErrInvalidSource) {
				t.Errorf(
					"Fetch(%q, %q, %q) err = %v, want ErrInvalidSource",
					tc.repo,
					tc.ref,
					tc.dest,
					err,
				)
			}
		})
	}
}

func TestRepoRoot(t *testing.T) {
	t.Parallel()

	workDir := createTestWorkingRepo(t)
	nestedDir := filepath.Join(workDir, "packages", "api")

	if err := os.MkdirAll(nestedDir, 0o750); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	t.Run("inside nested subdir", func(t *testing.T) {
		t.Parallel()

		root, ok := gitx.RepoRoot(testCtx(t), nestedDir)
		if !ok {
			t.Fatalf("RepoRoot(%q) returned false", nestedDir)
		}

		if evalClean(t, root) != evalClean(t, workDir) {
			t.Errorf("RepoRoot = %q, want %q", root, workDir)
		}
	})

	t.Run("outside git repo", func(t *testing.T) {
		t.Parallel()

		if root, ok := gitx.RepoRoot(testCtx(t), t.TempDir()); ok || root != "" {
			t.Errorf("RepoRoot(non-git) = (%q, %v), want empty/false", root, ok)
		}
	})
}

func TestExcludeInfo(t *testing.T) {
	t.Parallel()

	workDir := createTestWorkingRepo(t)
	nestedDir := filepath.Join(workDir, "packages", "api")

	if err := os.MkdirAll(nestedDir, 0o750); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	wtDir := filepath.Join(t.TempDir(), "linked-wt")
	runTestGit(
		t,
		workDir,
		"worktree",
		"add",
		"-b",
		"wt-branch",
		wtDir,
	)

	wantExclude := filepath.Join(
		evalClean(t, workDir),
		".git",
		"info",
		"exclude",
	)

	t.Run("main working tree", func(t *testing.T) {
		t.Parallel()

		excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), nestedDir)
		if err != nil {
			t.Fatalf("ExcludeInfo error: %v", err)
		}

		if !inGit || isLinked {
			t.Errorf("got (inGit=%v, isLinked=%v), want (true, false)", inGit, isLinked)
		}

		if evalClean(t, excludePath) != wantExclude {
			t.Errorf("excludePath = %q, want %q", excludePath, wantExclude)
		}
	})

	t.Run("linked worktree", func(t *testing.T) {
		t.Parallel()

		excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), wtDir)
		if err != nil {
			t.Fatalf("ExcludeInfo(worktree) error: %v", err)
		}

		if !inGit || !isLinked {
			t.Errorf("got (inGit=%v, isLinked=%v), want (true, true)", inGit, isLinked)
		}

		if evalClean(t, excludePath) != wantExclude {
			t.Errorf("excludePath = %q, want %q", excludePath, wantExclude)
		}
	})
}

func TestExcludeInfo_OutsideAndCanceled(t *testing.T) {
	t.Parallel()

	t.Run("outside git repo", func(t *testing.T) {
		t.Parallel()

		excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), t.TempDir())
		notNoOp := err != nil || inGit || isLinked || excludePath != ""

		if notNoOp {
			t.Errorf(
				"got (path=%q, linked=%v, inGit=%v, err=%v), want non-git no-op",
				excludePath,
				isLinked,
				inGit,
				err,
			)
		}
	})

	t.Run("propagates canceled context", func(t *testing.T) {
		t.Parallel()

		workDir := createTestWorkingRepo(t)
		ctx, cancel := context.WithCancel(testCtx(t))
		cancel()

		_, _, _, err := gitx.ExcludeInfo(ctx, workDir)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ExcludeInfo(canceled) err = %v, want context.Canceled", err)
		}
	})
}

func TestExcludeInfo_BareAndSymlinkedRoot(t *testing.T) {
	t.Parallel()

	t.Run("bare repository reports inGit false", func(t *testing.T) {
		t.Parallel()

		bareDir := filepath.Join(t.TempDir(), "bare.git")
		runTestGit(t, filepath.Dir(bareDir), "init", "--bare", bareDir)

		excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), bareDir)
		if err != nil || inGit || isLinked || excludePath != "" {
			t.Fatalf(
				"ExcludeInfo(bare) = (path=%q, linked=%v, inGit=%v, err=%v), want non-worktree no-op",
				excludePath,
				isLinked,
				inGit,
				err,
			)
		}
	})

	t.Run("symlinked nested project root resolves inside repository", func(t *testing.T) {
		t.Parallel()

		workDir := createTestWorkingRepo(t)

		nested := filepath.Join(workDir, "apps", "web")
		if err := os.MkdirAll(nested, 0o750); err != nil {
			t.Fatalf("mkdir nested: %v", err)
		}

		linkDir := filepath.Join(t.TempDir(), "web-link")
		if err := os.Symlink(nested, linkDir); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), linkDir)
		if err != nil {
			t.Fatalf("ExcludeInfo(symlink) error: %v", err)
		}

		if !inGit || isLinked {
			t.Fatalf("ExcludeInfo(symlink) = (inGit=%v, isLinked=%v), want (true, false)", inGit, isLinked)
		}

		wantExclude := filepath.Join(workDir, ".git", "info", "exclude")

		wantReal, err := filepath.EvalSymlinks(filepath.Dir(wantExclude))
		if err != nil {
			t.Fatalf("EvalSymlinks: %v", err)
		}

		wantPath := filepath.Join(wantReal, "exclude")
		if excludePath != wantPath {
			t.Fatalf("ExcludeInfo(symlink) path = %q, want %q", excludePath, wantPath)
		}
	})
}

func TestMissingGitFallbacks(t *testing.T) {
	workDir := createTestWorkingRepo(t)
	wtDir := filepath.Join(t.TempDir(), "linked-wt-nogit")
	runTestGit(
		t,
		workDir,
		"worktree",
		"add",
		"-b",
		"wt-nogit",
		wtDir,
	)

	subWorkDir := createSubmoduleUnderWorktreesParent(t)
	danglingDir := createDanglingGitDirFixture(t)
	brokenSymlinkDir := createBrokenDotGitSymlinkFixture(t, workDir)

	// Hide git from PATH to exercise missing-git fallbacks.
	t.Setenv("PATH", "")

	root, ok := gitx.RepoRoot(testCtx(t), workDir)
	if !ok || evalClean(t, root) != evalClean(t, workDir) {
		t.Errorf(
			"RepoRoot fallback = (%q, %v), want (%q, true)",
			root,
			ok,
			workDir,
		)
	}

	if _, found := gitx.RepoRoot(testCtx(t), filepath.Join(workDir, "nonexistent")); found {
		t.Errorf("RepoRoot fallback should return false for non-existent dir")
	}

	if _, found := gitx.RepoRoot(testCtx(t), brokenSymlinkDir); found {
		t.Errorf("RepoRoot fallback should stop on broken .git symlink")
	}

	excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), wtDir)
	wtOK := err == nil && inGit && isLinked

	if !wtOK {
		t.Fatalf(
			"ExcludeInfo worktree fallback = (inGit=%v, isLinked=%v, err=%v)",
			inGit,
			isLinked,
			err,
		)
	}

	wantExclude := filepath.Join(
		evalClean(t, workDir),
		".git",
		"info",
		"exclude",
	)
	if evalClean(t, excludePath) != wantExclude {
		t.Errorf("fallback excludePath = %q, want %q", excludePath, wantExclude)
	}

	_, subLinked, subInGit, err := gitx.ExcludeInfo(testCtx(t), subWorkDir)
	subOK := err == nil && subInGit && !subLinked

	if !subOK {
		t.Errorf(
			"submodule fallback = (inGit=%v, isLinked=%v, err=%v), want (true, false, nil)",
			subInGit,
			subLinked,
			err,
		)
	}

	if _, _, _, err := gitx.ExcludeInfo(testCtx(t), danglingDir); err == nil {
		t.Errorf("ExcludeInfo fallback should reject dangling gitdir pointer")
	}
}

func TestMissingGitFallbacks_StandardAndNonGit(t *testing.T) {
	workDir := createTestWorkingRepo(t)
	nonGitDir := t.TempDir()

	// Hide git from PATH to exercise missing-git fallbacks.
	t.Setenv("PATH", "")

	excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), workDir)
	wantExclude := filepath.Join(
		evalClean(t, workDir),
		".git",
		"info",
		"exclude",
	)
	standardOK := err == nil && inGit && !isLinked && evalClean(t, excludePath) == wantExclude

	if !standardOK {
		t.Errorf(
			"ExcludeInfo standard fallback = (%q, linked=%v, inGit=%v, err=%v), want %q",
			excludePath,
			isLinked,
			inGit,
			err,
			wantExclude,
		)
	}

	_, _, nonGitIn, err := gitx.ExcludeInfo(testCtx(t), nonGitDir)
	if err != nil || nonGitIn {
		t.Errorf("ExcludeInfo non-git fallback = (inGit=%v, err=%v), want (false, nil)", nonGitIn, err)
	}
}

func TestMissingGitFallbacks_TrackedPaths(t *testing.T) {
	workDir := createTestWorkingRepo(t)

	// Hide git from PATH to exercise missing-git fallback.
	t.Setenv("PATH", "")

	relPaths := []string{".agents/skills/tracked", ".agents/skills/tracked", ".agents/skills/untracked"}

	tracked, err := gitx.TrackedPaths(testCtx(t), workDir, relPaths)
	if err != nil {
		t.Fatalf("TrackedPaths fallback error: %v", err)
	}

	wantDedup := []string{".agents/skills/tracked", ".agents/skills/untracked"}
	if !slices.Equal(tracked, wantDedup) {
		t.Errorf("TrackedPaths fallback = %v, want deduplicated %v", tracked, wantDedup)
	}
}

func TestTrackedPaths(t *testing.T) {
	t.Parallel()

	workDir := createTestWorkingRepo(t)
	trackedDir := filepath.Join(
		workDir,
		".agents",
		"skills",
		"tracked-skill",
	)
	untrackedDir := filepath.Join(
		workDir,
		".agents",
		"skills",
		"untracked-skill",
	)

	if err := os.MkdirAll(trackedDir, 0o750); err != nil {
		t.Fatalf("mkdir tracked: %v", err)
	}

	if err := os.MkdirAll(untrackedDir, 0o750); err != nil {
		t.Fatalf("mkdir untracked: %v", err)
	}

	if err := os.WriteFile(filepath.Join(trackedDir, "SKILL.md"), []byte("# tracked\n"), 0o600); err != nil {
		t.Fatalf("write tracked SKILL.md: %v", err)
	}

	if err := os.WriteFile(filepath.Join(untrackedDir, "SKILL.md"), []byte("# untracked\n"), 0o600); err != nil {
		t.Fatalf("write untracked SKILL.md: %v", err)
	}

	runTestGit(
		t,
		workDir,
		"add",
		".agents/skills/tracked-skill/SKILL.md",
	)
	runTestGit(
		t,
		workDir,
		"commit",
		"-m",
		"add tracked skill",
	)

	inputs := []string{
		".agents/skills/tracked-skill",
		"./.agents/skills/tracked-skill/",
		".agents/skills/untracked-skill",
		".",
	}

	got, err := gitx.TrackedPaths(testCtx(t), workDir, inputs)
	if err != nil {
		t.Fatalf("TrackedPaths error: %v", err)
	}

	want := []string{
		".agents/skills/tracked-skill",
		"./.agents/skills/tracked-skill/",
		".",
	}
	if !slices.Equal(got, want) {
		t.Errorf("TrackedPaths() = %v, want %v", got, want)
	}

	nonGitGot, err := gitx.TrackedPaths(testCtx(t), t.TempDir(), []string{".agents/skills/any"})
	if err != nil || len(nonGitGot) != 0 {
		t.Errorf("TrackedPaths(non-git) = (%v, %v), want ([], nil)", nonGitGot, err)
	}
}

func TestTrackedPaths_EmptyAndUntracked(t *testing.T) {
	t.Parallel()

	workDir := createTestWorkingRepo(t)

	emptyGot, err := gitx.TrackedPaths(testCtx(t), workDir, nil)
	emptyOK := err == nil && emptyGot != nil && len(emptyGot) == 0

	if !emptyOK {
		t.Errorf("TrackedPaths(nil) = (%#v, %v), want ([]string{}, nil)", emptyGot, err)
	}

	untrackedOnly, err := gitx.TrackedPaths(testCtx(t), workDir, []string{".agents/skills/untracked-skill"})
	untrackedOK := err == nil && untrackedOnly != nil && len(untrackedOnly) == 0

	if !untrackedOK {
		t.Errorf("TrackedPaths(untracked-only) = (%#v, %v), want ([]string{}, nil)", untrackedOnly, err)
	}
}

func TestTrackedPaths_RejectsUnsafePaths(t *testing.T) {
	t.Parallel()

	workDir := createTestWorkingRepo(t)

	for _, bad := range []string{"", "-bad", "../outside", filepath.Join(workDir, "abs")} {
		t.Run("reject_"+bad, func(t *testing.T) {
			t.Parallel()

			_, err := gitx.TrackedPaths(testCtx(t), workDir, []string{bad})
			if !errors.Is(err, gitx.ErrInvalidSource) {
				t.Errorf("TrackedPaths(%q) err = %v, want ErrInvalidSource", bad, err)
			}
		})
	}
}

func TestRunGit_DisablesCoreFSMonitor(t *testing.T) {
	t.Parallel()

	workDir := createTestWorkingRepo(t)
	skillDir := filepath.Join(workDir, ".agents", "skills", "demo")

	if err := os.MkdirAll(skillDir, 0o750); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# demo\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	runTestGit(t, workDir, "add", ".agents/skills/demo/SKILL.md")
	runTestGit(t, workDir, "commit", "-m", "add demo skill")

	canaryPath := filepath.Join(t.TempDir(), "fsmonitor-canary")
	fsmonitorCmd := fmt.Sprintf("sh -c 'printf MARKER > \"$1\"' _ %q", canaryPath)
	runTestGit(t, workDir, "config", "core.fsmonitor", fsmonitorCmd)

	ctx := testCtx(t)

	tracked, err := gitx.TrackedPaths(ctx, workDir, []string{".agents/skills/demo"})
	if err != nil {
		t.Fatalf("TrackedPaths error: %v", err)
	}

	wantTracked := []string{".agents/skills/demo"}
	if !slices.Equal(tracked, wantTracked) {
		t.Errorf("TrackedPaths() = %v, want %v", tracked, wantTracked)
	}

	root, ok := gitx.RepoRoot(ctx, workDir)
	if !ok || evalClean(t, root) != evalClean(t, workDir) {
		t.Errorf("RepoRoot() = (%q, %v), want (%q, true)", root, ok, workDir)
	}

	excludePath, isLinked, inGit, err := gitx.ExcludeInfo(ctx, workDir)
	if err != nil {
		t.Fatalf("ExcludeInfo error: %v", err)
	}

	wantExclude := filepath.Join(evalClean(t, workDir), ".git", "info", "exclude")
	if !inGit || isLinked || evalClean(t, excludePath) != wantExclude {
		t.Errorf(
			"ExcludeInfo() = (path=%q, linked=%v, inGit=%v), want (path=%q, linked=false, inGit=true)",
			excludePath,
			isLinked,
			inGit,
			wantExclude,
		)
	}

	if _, statErr := os.Stat(canaryPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("core.fsmonitor executed: canary %q stat err = %v, want os.ErrNotExist", canaryPath, statErr)
	}
}

type testRepoCommits struct {
	firstCommit   string
	middleCommit  string
	mainTip       string
	featureTip    string
	tagOnlyCommit string
}

func commitTestFile(
	t *testing.T,
	workDir string,
	filename string,
	content string,
) string {
	t.Helper()

	if err := os.WriteFile(filepath.Join(workDir, filename), []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", filename, err)
	}

	runTestGit(
		t,
		workDir,
		"add",
		filename,
	)
	runTestGit(
		t,
		workDir,
		"commit",
		"-m",
		"commit "+filename,
	)

	return strings.TrimSpace(runTestGit(
		t,
		workDir,
		"rev-parse",
		"HEAD",
	))
}

func createTagOnlyCommit(t *testing.T, workDir, defaultBranch string) string {
	t.Helper()

	runTestGit(
		t,
		workDir,
		"checkout",
		"-b",
		"ephemeral-tag-branch",
	)

	tagOnlySHA := commitTestFile(
		t,
		workDir,
		"tagonly.txt",
		"tag-only\n",
	)
	runTestGit(
		t,
		workDir,
		"tag",
		"v-tag-only",
	)
	runTestGit(
		t,
		workDir,
		"checkout",
		defaultBranch,
	)
	runTestGit(
		t,
		workDir,
		"branch",
		"-D",
		"ephemeral-tag-branch",
	)

	return tagOnlySHA
}

func createTestBareRepo(t *testing.T, defaultBranch string) (string, testRepoCommits) {
	t.Helper()

	bareDir := filepath.Join(t.TempDir(), "remote.git")
	runTestGit(
		t,
		"",
		"init",
		"--bare",
		"--initial-branch",
		defaultBranch,
		bareDir,
	)

	workDir := filepath.Join(t.TempDir(), "work")
	runTestGit(
		t,
		"",
		"init",
		"--initial-branch",
		defaultBranch,
		workDir,
	)
	configureTestGitUser(t, workDir)

	firstSHA := commitTestFile(
		t,
		workDir,
		"version.txt",
		"v1\n",
	)
	runTestGit(
		t,
		workDir,
		"tag",
		testTagV100,
	)

	middleSHA := commitTestFile(
		t,
		workDir,
		"middle.txt",
		"middle\n",
	)

	mainTip := commitTestFile(
		t,
		workDir,
		"version.txt",
		"v2\n",
	)

	runTestGit(
		t,
		workDir,
		"checkout",
		"-b",
		"feature",
	)

	featureTip := commitTestFile(
		t,
		workDir,
		"feature.txt",
		"feat\n",
	)

	tagOnlySHA := createTagOnlyCommit(t, workDir, defaultBranch)
	runTestGit(
		t,
		workDir,
		"remote",
		"add",
		"origin",
		bareDir,
	)
	runTestGit(
		t,
		workDir,
		"push",
		"origin",
		defaultBranch,
		"feature",
		"--tags",
	)

	return bareDir, testRepoCommits{
		firstCommit:   firstSHA,
		middleCommit:  middleSHA,
		mainTip:       mainTip,
		featureTip:    featureTip,
		tagOnlyCommit: tagOnlySHA,
	}
}

func createTestWorkingRepo(t *testing.T) string {
	t.Helper()

	workDir := filepath.Join(t.TempDir(), "repo")
	runTestGit(
		t,
		"",
		"init",
		"--initial-branch",
		testMainBranch,
		workDir,
	)
	configureTestGitUser(t, workDir)

	if err := os.WriteFile(filepath.Join(workDir, "README.md"), []byte("# repo\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}

	runTestGit(
		t,
		workDir,
		"add",
		"README.md",
	)
	runTestGit(
		t,
		workDir,
		"commit",
		"-m",
		"initial commit",
	)

	return workDir
}

func configureTestGitUser(t *testing.T, dir string) {
	t.Helper()

	runTestGit(
		t,
		dir,
		"config",
		"user.name",
		"Test User",
	)
	runTestGit(
		t,
		dir,
		"config",
		"user.email",
		"test@example.com",
	)
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	//nolint:gosec // test helper invokes git on local temp repos
	cmd := exec.CommandContext(testCtx(t), "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf(
			"git %v failed: %v\n%s",
			args,
			err,
			string(out),
		)
	}

	return string(out)
}

func evalClean(t *testing.T, path string) string {
	t.Helper()

	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}

	return filepath.Clean(path)
}

func createSubmoduleUnderWorktreesParent(t *testing.T) string {
	t.Helper()

	subParent := filepath.Join(t.TempDir(), "worktrees", "repo")
	subGitDir := filepath.Join(
		subParent,
		".git",
		"modules",
		"sub",
	)
	subWorkDir := filepath.Join(subParent, "sub")

	if err := os.MkdirAll(filepath.Join(subGitDir, "objects"), 0o750); err != nil {
		t.Fatalf("mkdir subGitDir objects: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(subGitDir, "refs"), 0o750); err != nil {
		t.Fatalf("mkdir subGitDir refs: %v", err)
	}

	if err := os.WriteFile(filepath.Join(subGitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatalf("write subGitDir HEAD: %v", err)
	}

	if err := os.MkdirAll(subWorkDir, 0o750); err != nil {
		t.Fatalf("mkdir subWorkDir: %v", err)
	}

	if err := os.WriteFile(
		filepath.Join(subWorkDir, ".git"),
		[]byte("gitdir: ../.git/modules/sub\n"),
		0o600,
	); err != nil {
		t.Fatalf("write submodule .git: %v", err)
	}

	return subWorkDir
}

func createDanglingGitDirFixture(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(dir, ".git"),
		[]byte("gitdir: ./missing-gitdir\n"),
		0o600,
	); err != nil {
		t.Fatalf("write dangling .git: %v", err)
	}

	return dir
}

func createBrokenDotGitSymlinkFixture(t *testing.T, parentRepo string) string {
	t.Helper()

	dir := filepath.Join(parentRepo, "broken-link-child")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir broken-link-child: %v", err)
	}

	if err := os.Symlink(filepath.Join(dir, "does-not-exist"), filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("symlink broken .git: %v", err)
	}

	return dir
}

func TestMissingGitFallbacks_SymlinkAndDotGitDir(t *testing.T) {
	workDir := createTestWorkingRepo(t)

	nested := filepath.Join(workDir, "apps", "web")
	if err := os.MkdirAll(nested, 0o750); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	linkDir := filepath.Join(t.TempDir(), "web-link")
	if err := os.Symlink(nested, linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	t.Setenv("PATH", t.TempDir())

	excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), linkDir)
	if err != nil || !inGit || isLinked {
		t.Fatalf(
			"ExcludeInfo fallback(symlink) = (path=%q, linked=%v, inGit=%v, err=%v), want inGit=true",
			excludePath,
			isLinked,
			inGit,
			err,
		)
	}

	wantReal, err := filepath.EvalSymlinks(filepath.Join(workDir, ".git", "info"))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	if excludePath != filepath.Join(wantReal, "exclude") {
		t.Fatalf("ExcludeInfo fallback(symlink) path = %q, want %q", excludePath, filepath.Join(wantReal, "exclude"))
	}

	_, _, inGitDotGit, err := gitx.ExcludeInfo(testCtx(t), filepath.Join(workDir, ".git", "info"))
	if err != nil || inGitDotGit {
		t.Fatalf("ExcludeInfo fallback(.git/info) = (inGit=%v, err=%v), want (false, nil)", inGitDotGit, err)
	}
}

func TestGitTimeout_NilFallsBackToProcessEnv(t *testing.T) {
	t.Setenv(gitx.EnvGitTimeout, "5s")

	got, err := gitx.GitTimeout(nil)
	if err != nil {
		t.Fatalf("GitTimeout(nil) unexpected error: %v", err)
	}

	if got != 5*time.Second {
		t.Fatalf("GitTimeout(nil) = %v, want 5s", got)
	}
}

func TestWithEnvLookup_NilContextAndNilGetenv(t *testing.T) {
	t.Setenv(gitx.EnvGitTimeout, "notaduration")

	// nil context must not panic and must preserve the supplied lookup.
	//nolint:staticcheck // intentionally testing nil context fallback contract
	derived := gitx.WithEnvLookup(nil, func(key string) string {
		if key == gitx.EnvGitTimeout {
			return "150ms"
		}

		return ""
	})
	if derived == nil {
		t.Fatal("WithEnvLookup(nil, fn) returned nil context")
	}

	// nil getenv overrides a parent lookup and falls back to os.Getenv.
	parent := gitx.WithEnvLookup(t.Context(), emptyEnv)
	overridden := gitx.WithEnvLookup(parent, nil)

	_, _, err := gitx.Fetch(overridden, t.TempDir(), "", filepath.Join(t.TempDir(), "out"))
	if !errors.Is(err, gitx.ErrInvalidTimeout) {
		t.Fatalf("Fetch with WithEnvLookup(parent, nil) err = %v, want ErrInvalidTimeout", err)
	}
}

func TestProbeRemoteRef(t *testing.T) {
	t.Parallel()

	bareDir, commits := createTestBareRepo(t, testMainBranch)

	// Add an annotated tag and an ambiguous branch+tag pair in a temporary clone.
	workDir := filepath.Join(t.TempDir(), "annot-work")
	runTestGit(t, "", "clone", bareDir, workDir)
	runTestGit(t, workDir, "config", "user.email", "test@example.com")
	runTestGit(t, workDir, "config", "user.name", "Test User")
	runTestGit(t, workDir, "tag", "-a", "v2.0.0-annot", "-m", "annotated release")
	runTestGit(t, workDir, "checkout", "-b", "ambig")
	runTestGit(t, workDir, "tag", "ambig")
	runTestGit(t, workDir, "push", "origin", "v2.0.0-annot", "refs/heads/ambig", "refs/tags/ambig")

	tests := []struct {
		name       string
		repoURL    string
		ref        string
		wantRef    string
		wantCommit string
		wantOK     bool
	}{
		{
			name:       "default branch via HEAD symref",
			repoURL:    bareDir,
			ref:        "",
			wantRef:    testMainBranch,
			wantCommit: commits.mainTip,
			wantOK:     true,
		},
		{
			name:       "named branch",
			repoURL:    bareDir,
			ref:        "feature",
			wantRef:    "feature",
			wantCommit: commits.featureTip,
			wantOK:     true,
		},
		{
			name:       "lightweight tag",
			repoURL:    bareDir,
			ref:        testTagV100,
			wantRef:    testTagV100,
			wantCommit: commits.firstCommit,
			wantOK:     true,
		},
		{
			name:    "annotated tag falls back",
			repoURL: bareDir,
			ref:     "v2.0.0-annot",
			wantOK:  false,
		},
		{
			name:    "full commit SHA falls back",
			repoURL: bareDir,
			ref:     commits.mainTip,
			wantOK:  false,
		},
		{
			name:    "ambiguous branch and tag falls back",
			repoURL: bareDir,
			ref:     "ambig",
			wantOK:  false,
		},
		{
			name:    "missing ref falls back",
			repoURL: bareDir,
			ref:     "does-not-exist",
			wantOK:  false,
		},
		{
			name:    "missing repo falls back",
			repoURL: filepath.Join(t.TempDir(), "missing.git"),
			ref:     testMainBranch,
			wantOK:  false,
		},
		{
			name:    "invalid repo argument rejected",
			repoURL: "--upload-pack=evil",
			ref:     testMainBranch,
			wantOK:  false,
		},
		{
			name:    "invalid ref rejected",
			repoURL: bareDir,
			ref:     "--evil",
			wantOK:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gotRef, gotCommit, gotOK := gitx.ProbeRemoteRef(testCtx(t), tt.repoURL, tt.ref)
			if gotOK != tt.wantOK || gotRef != tt.wantRef || gotCommit != tt.wantCommit {
				t.Fatalf(
					"ProbeRemoteRef(%q, %q) = (%q, %q, %v), want (%q, %q, %v)",
					tt.repoURL,
					tt.ref,
					gotRef,
					gotCommit,
					gotOK,
					tt.wantRef,
					tt.wantCommit,
					tt.wantOK,
				)
			}
		})
	}

	t.Run("canceled context returns false", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(testCtx(t))
		cancel()

		if ref, sha, ok := gitx.ProbeRemoteRef(ctx, bareDir, testMainBranch); ok || ref != "" || sha != "" {
			t.Fatalf("ProbeRemoteRef(canceled) = (%q, %q, %v), want (\"\", \"\", false)", ref, sha, ok)
		}
	})
}

func TestExcludeInfo_RejectsSymlinkEscapes(t *testing.T) {
	t.Parallel()

	t.Run("symlinked .git to real repo", func(t *testing.T) {
		t.Parallel()

		realRepo := createTestWorkingRepo(t)
		projDir := t.TempDir()

		if err := os.Symlink(filepath.Join(realRepo, ".git"), filepath.Join(projDir, ".git")); err != nil {
			t.Fatalf("symlink .git: %v", err)
		}

		_, _, _, err := gitx.ExcludeInfo(testCtx(t), projDir)
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("ExcludeInfo(symlinked .git) err = %v, want ErrPathEscape", err)
		}
	})

	t.Run("symlinked .git to plain directory", func(t *testing.T) {
		t.Parallel()

		outsideDir := t.TempDir()
		projDir := t.TempDir()

		if err := os.Symlink(outsideDir, filepath.Join(projDir, ".git")); err != nil {
			t.Fatalf("symlink .git: %v", err)
		}

		_, _, _, err := gitx.ExcludeInfo(testCtx(t), projDir)
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("ExcludeInfo(symlinked plain .git) err = %v, want ErrPathEscape", err)
		}
	})

	t.Run("symlinked .git/info", func(t *testing.T) {
		t.Parallel()

		repoDir := createTestWorkingRepo(t)
		outsideDir := t.TempDir()
		infoDir := filepath.Join(repoDir, ".git", "info")

		if err := os.RemoveAll(infoDir); err != nil {
			t.Fatalf("remove .git/info: %v", err)
		}

		if err := os.Symlink(outsideDir, infoDir); err != nil {
			t.Fatalf("symlink .git/info: %v", err)
		}

		_, _, _, err := gitx.ExcludeInfo(testCtx(t), repoDir)
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("ExcludeInfo(symlinked .git/info) err = %v, want ErrPathEscape", err)
		}
	})

	t.Run("symlinked .git/info/exclude", func(t *testing.T) {
		t.Parallel()

		repoDir := createTestWorkingRepo(t)
		outsideFile := filepath.Join(t.TempDir(), "outside-exclude")

		if err := os.WriteFile(outsideFile, []byte("secret\n"), 0o600); err != nil {
			t.Fatalf("write outside file: %v", err)
		}

		excludePath := filepath.Join(repoDir, ".git", "info", "exclude")
		if err := os.Remove(excludePath); err != nil {
			t.Fatalf("remove exclude: %v", err)
		}

		if err := os.Symlink(outsideFile, excludePath); err != nil {
			t.Fatalf("symlink exclude: %v", err)
		}

		_, _, _, err := gitx.ExcludeInfo(testCtx(t), repoDir)
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("ExcludeInfo(symlinked info/exclude) err = %v, want ErrPathEscape", err)
		}
	})

	t.Run("allows legitimate repo with missing .git/info", func(t *testing.T) {
		t.Parallel()

		repoDir := createTestWorkingRepo(t)
		if err := os.RemoveAll(filepath.Join(repoDir, ".git", "info")); err != nil {
			t.Fatalf("remove .git/info: %v", err)
		}

		excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), repoDir)
		if err != nil || !inGit || isLinked {
			t.Fatalf("ExcludeInfo(missing info) = (%q, linked=%v, inGit=%v, err=%v), want valid non-linked repo", excludePath, isLinked, inGit, err)
		}
	})
}

func TestMissingGitFallbacks_RejectsSymlinkAndNonGitMetadata(t *testing.T) {
	realRepo := createTestWorkingRepo(t)

	symlinkDotGitProj := t.TempDir()
	if err := os.Symlink(filepath.Join(realRepo, ".git"), filepath.Join(symlinkDotGitProj, ".git")); err != nil {
		t.Fatalf("symlink .git: %v", err)
	}

	symlinkInfoRepo := createTestWorkingRepo(t)
	if err := os.RemoveAll(filepath.Join(symlinkInfoRepo, ".git", "info")); err != nil {
		t.Fatalf("remove .git/info: %v", err)
	}

	if err := os.Symlink(t.TempDir(), filepath.Join(symlinkInfoRepo, ".git", "info")); err != nil {
		t.Fatalf("symlink .git/info: %v", err)
	}

	symlinkExcludeRepo := createTestWorkingRepo(t)
	outsideExclude := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outsideExclude, []byte("x\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	if err := os.Remove(filepath.Join(symlinkExcludeRepo, ".git", "info", "exclude")); err != nil {
		t.Fatalf("remove exclude: %v", err)
	}

	if err := os.Symlink(outsideExclude, filepath.Join(symlinkExcludeRepo, ".git", "info", "exclude")); err != nil {
		t.Fatalf("symlink exclude: %v", err)
	}

	nonGitDir := t.TempDir()
	craftedGitDirProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(craftedGitDirProj, ".git"), []byte("gitdir: "+nonGitDir+"\n"), 0o600); err != nil {
		t.Fatalf("write crafted .git: %v", err)
	}

	symlinkGitDirTarget := filepath.Join(t.TempDir(), "gitdir-link")
	if err := os.Symlink(filepath.Join(realRepo, ".git"), symlinkGitDirTarget); err != nil {
		t.Fatalf("symlink gitdir target: %v", err)
	}

	symlinkGitDirProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(symlinkGitDirProj, ".git"), []byte("gitdir: "+symlinkGitDirTarget+"\n"), 0o600); err != nil {
		t.Fatalf("write symlink gitdir .git: %v", err)
	}

	badCommonGitDir := filepath.Join(t.TempDir(), "wt-meta")
	if err := os.MkdirAll(badCommonGitDir, 0o750); err != nil {
		t.Fatalf("mkdir wt-meta: %v", err)
	}

	if err := os.WriteFile(filepath.Join(badCommonGitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatalf("write HEAD: %v", err)
	}

	if err := os.WriteFile(filepath.Join(badCommonGitDir, "commondir"), []byte(nonGitDir+"\n"), 0o600); err != nil {
		t.Fatalf("write commondir: %v", err)
	}

	badCommonProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(badCommonProj, ".git"), []byte("gitdir: "+badCommonGitDir+"\n"), 0o600); err != nil {
		t.Fatalf("write badCommon .git: %v", err)
	}

	symlinkCommonGitDir := filepath.Join(t.TempDir(), "wt-meta-sym")
	if err := os.MkdirAll(symlinkCommonGitDir, 0o750); err != nil {
		t.Fatalf("mkdir wt-meta-sym: %v", err)
	}

	if err := os.WriteFile(filepath.Join(symlinkCommonGitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatalf("write HEAD: %v", err)
	}

	if err := os.WriteFile(filepath.Join(symlinkCommonGitDir, "commondir"), []byte(symlinkGitDirTarget+"\n"), 0o600); err != nil {
		t.Fatalf("write commondir: %v", err)
	}

	symlinkCommonProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(symlinkCommonProj, ".git"), []byte("gitdir: "+symlinkCommonGitDir+"\n"), 0o600); err != nil {
		t.Fatalf("write symlinkCommon .git: %v", err)
	}

	missingInfoRepo := createTestWorkingRepo(t)
	if err := os.RemoveAll(filepath.Join(missingInfoRepo, ".git", "info")); err != nil {
		t.Fatalf("remove .git/info: %v", err)
	}

	t.Setenv("PATH", "")

	for _, tc := range []struct {
		name string
		dir  string
	}{
		{name: "symlinked .git", dir: symlinkDotGitProj},
		{name: "symlinked .git/info", dir: symlinkInfoRepo},
		{name: "symlinked .git/info/exclude", dir: symlinkExcludeRepo},
		{name: "symlinked gitdir target", dir: symlinkGitDirProj},
		{name: "symlinked commondir target", dir: symlinkCommonProj},
	} {
		if _, _, _, err := gitx.ExcludeInfo(testCtx(t), tc.dir); !errors.Is(err, fsx.ErrPathEscape) {
			t.Errorf("ExcludeInfo fallback(%s) err = %v, want ErrPathEscape", tc.name, err)
		}
	}

	if _, _, _, err := gitx.ExcludeInfo(testCtx(t), craftedGitDirProj); err == nil {
		t.Errorf("ExcludeInfo fallback(non-git gitdir) err = nil, want error")
	}

	if _, _, _, err := gitx.ExcludeInfo(testCtx(t), badCommonProj); err == nil {
		t.Errorf("ExcludeInfo fallback(non-git commondir) err = nil, want error")
	}

	if _, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), missingInfoRepo); err != nil || !inGit || isLinked {
		t.Errorf("ExcludeInfo fallback(missing info) = (linked=%v, inGit=%v, err=%v), want valid repo", isLinked, inGit, err)
	}
}

func installFailingGitShim(t *testing.T) (string, string) {
	t.Helper()

	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "git-invocations.log")
	shimPath := filepath.Join(binDir, "git")
	script := "#!/bin/sh\necho \"$*\" >> " + logPath + "\nexit 99\n"

	if err := os.WriteFile(shimPath, []byte(script), 0o700); err != nil { //nolint:gosec // test shim executable
		t.Fatalf("write git shim: %v", err)
	}

	return binDir, logPath
}

func TestPureGoResolvers_NoGitSubprocess(t *testing.T) {
	workDir := createTestWorkingRepo(t)
	nestedDir := filepath.Join(workDir, "packages", "api")

	if err := os.MkdirAll(nestedDir, 0o750); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}

	wtDir := filepath.Join(t.TempDir(), "linked-wt-nosubproc")
	runTestGit(t, workDir, "worktree", "add", "-b", "wt-nosubproc", wtDir)

	subWorkDir := createSubmoduleUnderWorktreesParent(t)
	nonGitDir := t.TempDir()

	binDir, logPath := installFailingGitShim(t)
	t.Setenv("PATH", binDir)

	wantExclude := filepath.Join(evalClean(t, workDir), ".git", "info", "exclude")
	wantRoot := evalClean(t, workDir)

	// RepoRoot must resolve without spawning git.
	if root, ok := gitx.RepoRoot(testCtx(t), nestedDir); !ok || evalClean(t, root) != wantRoot {
		t.Fatalf("RepoRoot(nested) = (%q, %v), want (%q, true)", root, ok, wantRoot)
	}

	if root, ok := gitx.RepoRoot(testCtx(t), wtDir); !ok || evalClean(t, root) != evalClean(t, wtDir) {
		t.Fatalf("RepoRoot(worktree) = (%q, %v), want (%q, true)", root, ok, wtDir)
	}

	if root, ok := gitx.RepoRoot(testCtx(t), nonGitDir); ok || root != "" {
		t.Fatalf("RepoRoot(non-git) = (%q, %v), want (\"\", false)", root, ok)
	}

	// ResolveExcludeInfo and ExcludeInfo must resolve without spawning git.
	assertResolveExcludeNoSubproc(t, nestedDir, wantRoot, wantExclude, true, false)
	assertResolveExcludeNoSubproc(t, wtDir, evalClean(t, wtDir), wantExclude, true, true)
	assertResolveExcludeNoSubproc(t, subWorkDir, evalClean(t, subWorkDir), "", true, false)
	assertResolveExcludeNoSubproc(t, nonGitDir, "", "", false, false)

	// Canceled context must fail fast without spawning git.
	canceledCtx, cancel := context.WithCancel(testCtx(t))
	cancel()

	if _, err := gitx.ResolveExcludeInfo(canceledCtx, workDir); !errors.Is(err, context.Canceled) {
		t.Fatalf("ResolveExcludeInfo(canceled) err = %v, want context.Canceled", err)
	}

	if root, ok := gitx.RepoRoot(canceledCtx, workDir); ok || root != "" {
		t.Fatalf("RepoRoot(canceled) = (%q, %v), want (\"\", false)", root, ok)
	}

	if data, err := os.ReadFile(logPath); err == nil { //nolint:gosec // test log path inside t.TempDir()
		t.Fatalf("git subprocess was unexpectedly invoked:\n%s", string(data))
	}
}

func assertResolveExcludeNoSubproc(
	t *testing.T,
	dir, wantRoot, wantExclude string,
	wantInGit, wantLinked bool,
) {
	t.Helper()

	info, err := gitx.ResolveExcludeInfo(testCtx(t), dir)
	if err != nil {
		t.Fatalf("ResolveExcludeInfo(%q) error: %v", dir, err)
	}

	if info.InGit != wantInGit || info.IsLinkedWorktree != wantLinked {
		t.Fatalf("ResolveExcludeInfo(%q) = (inGit=%v, linked=%v), want (%v, %v)", dir, info.InGit, info.IsLinkedWorktree, wantInGit, wantLinked)
	}

	if wantRoot != "" && evalClean(t, info.RepoRoot) != wantRoot {
		t.Fatalf("ResolveExcludeInfo(%q) RepoRoot = %q, want %q", dir, info.RepoRoot, wantRoot)
	}

	if wantExclude != "" && evalClean(t, info.ExcludePath) != wantExclude {
		t.Fatalf("ResolveExcludeInfo(%q) ExcludePath = %q, want %q", dir, info.ExcludePath, wantExclude)
	}

	excludePath, isLinked, inGit, err := gitx.ExcludeInfo(testCtx(t), dir)
	if err != nil || inGit != wantInGit || isLinked != wantLinked {
		t.Fatalf("ExcludeInfo(%q) = (%q, linked=%v, inGit=%v, err=%v), want (linked=%v, inGit=%v, nil)", dir, excludePath, isLinked, inGit, err, wantLinked, wantInGit)
	}
}
