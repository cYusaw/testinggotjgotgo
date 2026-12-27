package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/schema"
)

// updateTestRepo holds a local bare Git repository and a working clone used
// for offline update tests.
type updateTestRepo struct {
	bareDir string
	workDir string
}

func newUpdateTestRepo(t *testing.T, files map[string]string, execFiles map[string]string) updateTestRepo {
	t.Helper()

	bareDir := filepath.Join(t.TempDir(), "remote.git")
	workDir := filepath.Join(t.TempDir(), "work")

	runGitTest(t, "", "init", "--bare", "-b", "main", bareDir)
	runGitTest(t, "", "clone", bareDir, workDir)
	runGitTest(t, workDir, "config", "user.email", "test@example.com")
	runGitTest(t, workDir, "config", "user.name", "Test User")

	repo := updateTestRepo{bareDir: bareDir, workDir: workDir}
	repo.commitFiles(t, "initial commit", files, execFiles)

	return repo
}

func (r updateTestRepo) commitFiles(t *testing.T, msg string, files map[string]string, execFiles map[string]string) string {
	t.Helper()

	for rel, content := range files {
		full := filepath.Join(r.workDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}

		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}

	for rel, content := range execFiles {
		full := filepath.Join(r.workDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}

		if err := os.WriteFile(full, []byte(content), 0o700); err != nil { //nolint:gosec // test fixture requires executable file
			t.Fatalf("write exec %s: %v", full, err)
		}

		if err := os.Chmod(full, 0o755); err != nil { //nolint:gosec // test fixture requires 0755 executable bit
			t.Fatalf("chmod exec %s: %v", full, err)
		}
	}

	runGitTest(t, r.workDir, "add", "-A")
	runGitTest(t, r.workDir, "commit", "-m", msg)
	runGitTest(t, r.workDir, "push", "origin", "HEAD:main")

	return strings.TrimSpace(runGitTest(t, r.workDir, "rev-parse", "HEAD"))
}

func (r updateTestRepo) tag(t *testing.T, name string) {
	t.Helper()

	runGitTest(t, r.workDir, "tag", name)
	runGitTest(t, r.workDir, "push", "origin", name)
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(testCtx(t), "git", args...) //nolint:gosec // offline test helper invokes git with test-controlled args
	if dir != "" {
		cmd.Dir = dir
	}

	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}

	return string(out)
}

// installGitSkillFixture installs a skill directly from a local bare repo into
// homeDir so tests remain offline and parallel-safe.
func installGitSkillFixture(
	t *testing.T,
	homeDir, skillName, repoURL, subpath, ref string,
	pinned bool,
	commit string,
	srcDir string,
) {
	t.Helper()

	storePath := SkillStorePath(homeDir, skillName)
	if err := os.MkdirAll(filepath.Dir(storePath), 0o750); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	if err := fsx.CopyDirContained(srcDir, storePath); err != nil {
		t.Fatalf("copy fixture skill: %v", err)
	}

	hash, err := fsx.HashSkillDir(storePath)
	if err != nil {
		t.Fatalf("hash fixture skill: %v", err)
	}

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}

	ts := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	lf.Skills[skillName] = schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      repoURL,
		Subpath:     subpath,
		Ref:         ref,
		Pinned:      pinned,
		Commit:      commit,
		ContentHash: hash,
		InstalledAt: ts,
		UpdatedAt:   ts,
	}

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}
}

func mapRepoFetch(repoByURL map[string]string, calls *atomic.Int32) FetchFunc {
	return func(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
		if calls != nil {
			calls.Add(1)
		}

		localBare, ok := repoByURL[repoURL]
		if !ok {
			localBare = repoURL
		}

		return gitx.Fetch(ctx, localBare, ref, destDir)
	}
}

func mustUpdate(t *testing.T, opts UpdateOptions) UpdateResult {
	t.Helper()

	res, err := Update(testCtx(t), opts)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	return res
}

func assertSingleItemStatus(t *testing.T, res UpdateResult, wantOutcome UpdateOutcome, wantStatus UpdateStatus) UpdatedSkillItem {
	t.Helper()

	if res.Outcome != wantOutcome || len(res.Items) != 1 || res.Items[0].Status != wantStatus {
		t.Fatalf("got outcome=%q items=%+v, want outcome=%q status=%s", res.Outcome, res.Items, wantOutcome, wantStatus)
	}

	return res.Items[0]
}

func assertBackupReason(t *testing.T, homeDir, skill string, want schema.BackupReason) {
	t.Helper()

	backups, _, err := ListBackups(homeDir, skill)
	if err != nil || len(backups) == 0 || backups[0].Reason != want {
		t.Fatalf("backups(%s) = %+v, err = %v; want reason=%s", skill, backups, err, want)
	}
}

func TestUpdate_CleanGitUpdateBackupAndProjects(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	repo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: alpha\ndescription: Alpha v1.\n---\n\n# Alpha v1\n",
	}, nil)

	const fakeURL = "https://github.com/example/alpha.git"

	c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))
	installGitSkillFixture(t, homeDir, "alpha", fakeURL, "", "main", false, c1, repo.workDir)

	_ = initTestProjectWithSkill(t, homeDir, "alpha")

	c2 := repo.commitFiles(t, "v2", map[string]string{
		skillMDFilename: "---\nname: alpha\ndescription: Alpha v2.\n---\n\n# Alpha v2\n",
	}, nil)

	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	fetchFn := mapRepoFetch(map[string]string{fakeURL: repo.bareDir}, nil)

	res := mustUpdate(t, UpdateOptions{
		HomeDir:   homeDir,
		Now:       func() time.Time { return now },
		FetchFunc: fetchFn,
	})
	item := assertSingleItemStatus(t, res, UpdateOutcomeOK, UpdateStatusUpdated)

	if item.NewCommit != c2 || item.BackupTimestamp == "" {
		t.Fatalf("unexpected updated item: %+v", item)
	}

	assertBackupReason(t, homeDir, "alpha", schema.ReasonUpdate)

	res2 := mustUpdate(t, UpdateOptions{HomeDir: homeDir, FetchFunc: fetchFn})
	assertSingleItemStatus(t, res2, UpdateOutcomeOK, UpdateStatusUpToDate)
}

func TestUpdate_LocalEditGuardAndForceBackup(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	repo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: edited\ndescription: Edited v1.\n---\n\n# v1\n",
	}, nil)

	const fakeURL = "https://github.com/example/edited.git"

	c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))
	installGitSkillFixture(t, homeDir, "edited", fakeURL, "", "main", false, c1, repo.workDir)

	storeSkillMD := filepath.Join(SkillStorePath(homeDir, "edited"), skillMDFilename)
	if err := os.WriteFile(storeSkillMD, []byte("---\nname: edited\ndescription: Local edit.\n---\n\n# local\n"), 0o600); err != nil {
		t.Fatalf("local edit: %v", err)
	}

	repo.commitFiles(t, "v2", map[string]string{
		skillMDFilename: "---\nname: edited\ndescription: Upstream v2.\n---\n\n# v2\n",
	}, nil)

	fetchFn := mapRepoFetch(map[string]string{fakeURL: repo.bareDir}, nil)

	res := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"edited"}, FetchFunc: fetchFn})
	item := assertSingleItemStatus(t, res, UpdateOutcomeFindings, UpdateStatusSkippedEdited)

	if !strings.Contains(item.Hint, "--diff") || !strings.Contains(item.Hint, "--force") {
		t.Fatalf("missing --diff/--force hints in %q", item.Hint)
	}

	resForce := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"edited"}, Force: true, FetchFunc: fetchFn})
	assertSingleItemStatus(t, resForce, UpdateOutcomeOK, UpdateStatusUpdated)
	assertBackupReason(t, homeDir, "edited", schema.ReasonUpdateForce)
}

func TestUpdate_PinnedSkipDiffRefAndUnpin(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	repo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: pinned-skill\ndescription: Pinned v1.\n---\n\n# v1.0.0\n",
	}, nil)
	repo.tag(t, "v1.0.0")

	c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))

	const fakeURL = "https://github.com/example/pinned.git"

	installGitSkillFixture(t, homeDir, "pinned-skill", fakeURL, "", "v1.0.0", true, c1, repo.workDir)

	repo.commitFiles(t, "v1.1.0", map[string]string{
		skillMDFilename: "---\nname: pinned-skill\ndescription: Pinned v1.1.\n---\n\n# v1.1.0\n",
	}, nil)
	repo.tag(t, "v1.1.0")

	cMain := repo.commitFiles(t, "main-latest", map[string]string{
		skillMDFilename: "---\nname: pinned-skill\ndescription: Main latest.\n---\n\n# main\n",
	}, nil)

	fetchFn := mapRepoFetch(map[string]string{fakeURL: repo.bareDir}, nil)

	// 1. Bare update skips pinned skill with exit 0.
	resSkip := mustUpdate(t, UpdateOptions{HomeDir: homeDir, FetchFunc: fetchFn})
	assertSingleItemStatus(t, resSkip, UpdateOutcomeOK, UpdateStatusPinned)

	// 2. --diff --ref v1.1.0 prints unified diff without modifying store or lock.json.
	resDiff := mustUpdate(t, UpdateOptions{
		HomeDir:   homeDir,
		Skills:    []string{"pinned-skill"},
		Ref:       "v1.1.0",
		Diff:      true,
		FetchFunc: fetchFn,
	})
	diffItem := assertSingleItemStatus(t, resDiff, UpdateOutcomeOK, UpdateStatusUpdated)

	if !resDiff.DryRun || !strings.Contains(diffItem.Diff, "+# v1.1.0") {
		t.Fatalf("expected read-only diff with v1.1.0, got dryRun=%v diff=%q", resDiff.DryRun, diffItem.Diff)
	}

	assertLockEntryRefPinned(t, homeDir, "pinned-skill", "v1.0.0", true, c1)

	// 3. --unpin clears pinned and updates to default branch (main).
	resUnpin := mustUpdate(t, UpdateOptions{
		HomeDir:   homeDir,
		Skills:    []string{"pinned-skill"},
		Unpin:     true,
		FetchFunc: fetchFn,
	})
	assertSingleItemStatus(t, resUnpin, UpdateOutcomeOK, UpdateStatusUpdated)
	assertLockEntryRefPinned(t, homeDir, "pinned-skill", "main", false, cMain)
}

func assertLockEntryRefPinned(t *testing.T, homeDir, skill, wantRef string, wantPinned bool, wantCommit string) {
	t.Helper()

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	entry := lf.Skills[skill]
	if entry.Ref != wantRef || entry.Pinned != wantPinned || entry.Commit != wantCommit {
		t.Fatalf("lock entry[%s] = %+v, want ref=%s pinned=%v commit=%s", skill, entry, wantRef, wantPinned, wantCommit)
	}
}

func TestUpdate_MonorepoSingleFetchAndMixedRepoReject(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	mono := newUpdateTestRepo(t, map[string]string{
		"skills/a/" + skillMDFilename: "---\nname: skill-a\ndescription: A v1.\n---\n\n# A v1\n",
		"skills/b/" + skillMDFilename: "---\nname: skill-b\ndescription: B v1.\n---\n\n# B v1\n",
		"skills/c/" + skillMDFilename: "---\nname: skill-c\ndescription: C v1.\n---\n\n# C v1\n",
	}, nil)
	mono.tag(t, "v1.0.0")

	c1 := strings.TrimSpace(runGitTest(t, mono.workDir, "rev-parse", "HEAD"))

	const monoURL = "https://github.com/example/monorepo.git"

	installGitSkillFixture(t, homeDir, "skill-a", monoURL, "skills/a", "v1.0.0", true, c1, filepath.Join(mono.workDir, "skills/a"))
	installGitSkillFixture(t, homeDir, "skill-b", monoURL, "skills/b", "v1.0.0", true, c1, filepath.Join(mono.workDir, "skills/b"))
	installGitSkillFixture(t, homeDir, "skill-c", monoURL, "skills/c", "v1.0.0", true, c1, filepath.Join(mono.workDir, "skills/c"))

	other := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: other\ndescription: Other.\n---\n\n# Other\n",
	}, nil)
	cOther := strings.TrimSpace(runGitTest(t, other.workDir, "rev-parse", "HEAD"))
	installGitSkillFixture(t, homeDir, "other", "https://github.com/example/other.git", "", "main", false, cOther, other.workDir)

	mono.commitFiles(t, "v1.1.0", map[string]string{
		"skills/a/" + skillMDFilename: "---\nname: skill-a\ndescription: A v1.1.\n---\n\n# A v1.1\n",
		"skills/b/" + skillMDFilename: "---\nname: skill-b\ndescription: B v1.1.\n---\n\n# B v1.1\n",
		"skills/c/" + skillMDFilename: "---\nname: skill-c\ndescription: C v1.1.\n---\n\n# C v1.1\n",
	}, nil)
	mono.tag(t, "v1.1.0")

	var fetchCalls atomic.Int32

	res := mustUpdate(t, UpdateOptions{
		HomeDir:   homeDir,
		Skills:    []string{"skill-a", "skill-b", "skill-c"},
		Ref:       "v1.1.0",
		FetchFunc: mapRepoFetch(map[string]string{monoURL: mono.bareDir}, &fetchCalls),
	})

	if res.Outcome != UpdateOutcomeOK || len(res.Items) != 3 {
		t.Fatalf("unexpected result: outcome=%q items=%+v", res.Outcome, res.Items)
	}

	if got := fetchCalls.Load(); got != 1 {
		t.Fatalf("expected 1 deduplicated git fetch for 3 monorepo skills, got %d", got)
	}

	_, err := Update(testCtx(t), UpdateOptions{
		HomeDir: homeDir,
		Skills:  []string{"skill-a", "other"},
		Ref:     "v1.1.0",
	})
	if _, ok := errors.AsType[*UpdateUsageError](err); !ok {
		t.Fatalf("mixed-repo --ref err = %v, want *UpdateUsageError", err)
	}
}

func TestUpdate_LocalSourcePathRefreshGuardAndBareSkip(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "local-skill")
	writeTestSkill(t, srcDir, "local-skill", "Local v1.")

	if _, err := Add(testCtx(t), AddOptions{HomeDir: homeDir, RawSource: srcDir}); err != nil {
		t.Fatalf("Add local: %v", err)
	}

	// Bare update skips local skill with hint and exit 0.
	resBare := mustUpdate(t, UpdateOptions{HomeDir: homeDir})
	bareItem := assertSingleItemStatus(t, resBare, UpdateOutcomeOK, UpdateStatusSkippedNonGit)

	if !strings.Contains(bareItem.Hint, "ars update local-skill") {
		t.Fatalf("expected local refresh hint, got %q", bareItem.Hint)
	}

	// Explicit update refreshes cleanly with backup.
	writeTestSkill(t, srcDir, "local-skill", "Local v2.")

	resClean := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"local-skill"}})
	cleanItem := assertSingleItemStatus(t, resClean, UpdateOutcomeOK, UpdateStatusUpdated)

	if cleanItem.BackupTimestamp == "" {
		t.Fatalf("expected backup timestamp on local refresh")
	}

	// Locally edit store copy (preserving lock.json contentHash like ars edit).
	storeSkillMD := filepath.Join(SkillStorePath(homeDir, "local-skill"), skillMDFilename)
	if err := os.WriteFile(storeSkillMD, []byte("---\nname: local-skill\ndescription: Store edit.\n---\n"), 0o600); err != nil {
		t.Fatalf("edit store: %v", err)
	}

	writeTestSkill(t, srcDir, "local-skill", "Local v3.")

	resEdited := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"local-skill"}})
	assertSingleItemStatus(t, resEdited, UpdateOutcomeFindings, UpdateStatusSkippedEdited)

	// Missing sourceDir yields exit 3 skip.
	if err := os.RemoveAll(srcDir); err != nil {
		t.Fatalf("remove sourceDir: %v", err)
	}

	resMissing := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"local-skill"}, Force: true})
	assertSingleItemStatus(t, resMissing, UpdateOutcomeFindings, UpdateStatusSkippedError)
}

func TestUpdate_BatchExecChangeGate(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	docRepo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: doc-skill\ndescription: Doc v1.\n---\n\n# v1\n",
	}, nil)
	execRepo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: exec-skill\ndescription: Exec v1.\n---\n\n# v1\n",
	}, nil)

	const (
		docURL  = "https://github.com/example/doc.git"
		execURL = "https://github.com/example/exec.git"
	)

	cDoc1 := strings.TrimSpace(runGitTest(t, docRepo.workDir, "rev-parse", "HEAD"))
	cExec1 := strings.TrimSpace(runGitTest(t, execRepo.workDir, "rev-parse", "HEAD"))
	installGitSkillFixture(t, homeDir, "doc-skill", docURL, "", "main", false, cDoc1, docRepo.workDir)
	installGitSkillFixture(t, homeDir, "exec-skill", execURL, "", "main", false, cExec1, execRepo.workDir)

	docRepo.commitFiles(t, "doc v2", map[string]string{
		skillMDFilename: "---\nname: doc-skill\ndescription: Doc v2.\n---\n\n# v2\n",
	}, nil)
	execRepo.commitFiles(t, "exec v2", map[string]string{
		skillMDFilename: "---\nname: exec-skill\ndescription: Exec v2.\n---\n\n# v2\n",
	}, map[string]string{
		"scripts/run.sh": "#!/bin/sh\necho hi\n",
	})

	fetchFn := mapRepoFetch(map[string]string{
		docURL:  docRepo.bareDir,
		execURL: execRepo.bareDir,
	}, nil)

	// 1. Non-TTY without --yes/--force: *ExecChangeApprovalError with zero store mutations.
	_, err := Update(testCtx(t), UpdateOptions{HomeDir: homeDir, FetchFunc: fetchFn})
	if execErr, ok := errors.AsType[*ExecChangeApprovalError](err); !ok || len(execErr.Items) != 1 || execErr.Items[0].Skill != "exec-skill" {
		t.Fatalf("non-TTY exec gate err = %v, want *ExecChangeApprovalError for exec-skill", err)
	}

	assertLockEntryRefPinned(t, homeDir, "doc-skill", "main", false, cDoc1)
	assertLockEntryRefPinned(t, homeDir, "exec-skill", "main", false, cExec1)

	// 2. Interactive decline skips exec-skill (exit 3) and commits doc-skill.
	resDecline := mustUpdate(t, UpdateOptions{
		HomeDir:   homeDir,
		FetchFunc: fetchFn,
		ConfirmExecChanges: func(_ []ExecChangeItem) (bool, error) {
			return false, nil
		},
	})

	assertBatchStatuses(t, resDecline, UpdateOutcomeFindings, map[string]UpdateStatus{
		"doc-skill":  UpdateStatusUpdated,
		"exec-skill": UpdateStatusSkippedExec,
	})

	// 3. --yes approves exec-skill and succeeds with exit 0.
	resYes := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Yes: true, FetchFunc: fetchFn})
	assertBatchStatuses(t, resYes, UpdateOutcomeOK, map[string]UpdateStatus{
		"doc-skill":  UpdateStatusUpToDate,
		"exec-skill": UpdateStatusUpdated,
	})
}

func assertBatchStatuses(t *testing.T, res UpdateResult, wantOutcome UpdateOutcome, want map[string]UpdateStatus) {
	t.Helper()

	if res.Outcome != wantOutcome {
		t.Fatalf("outcome = %q, want %q", res.Outcome, wantOutcome)
	}

	got := make(map[string]UpdateStatus, len(res.Items))
	for _, it := range res.Items {
		got[it.Skill] = it.Status
	}

	for skill, wantStatus := range want {
		if got[skill] != wantStatus {
			t.Fatalf("status[%s] = %s, want %s (all: %+v)", skill, got[skill], wantStatus, got)
		}
	}
}

func TestUpdate_ConcurrentLockDrift(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	repo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: drift-skill\ndescription: v1.\n---\n\n# v1\n",
	}, nil)

	const fakeURL = "https://github.com/example/drift.git"

	c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))
	installGitSkillFixture(t, homeDir, "drift-skill", fakeURL, "", "main", false, c1, repo.workDir)

	repo.commitFiles(t, "v2", map[string]string{
		skillMDFilename: "---\nname: drift-skill\ndescription: v2.\n---\n\n# v2\n",
	}, nil)

	res := mustUpdate(t, UpdateOptions{
		HomeDir:   homeDir,
		Skills:    []string{"drift-skill"},
		FetchFunc: mapRepoFetch(map[string]string{fakeURL: repo.bareDir}, nil),
		BeforeLockHook: func() error {
			return os.WriteFile(
				filepath.Join(SkillStorePath(homeDir, "drift-skill"), skillMDFilename),
				[]byte("---\nname: drift-skill\ndescription: concurrent.\n---\n"),
				0o600,
			)
		},
	})
	assertSingleItemStatus(t, res, UpdateOutcomeFindings, UpdateStatusSkippedDrift)
}

func TestUpdate_ValidationErrors(t *testing.T) {
	t.Parallel()

	const localSkill = "loc"

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), localSkill)
	writeTestSkill(t, srcDir, localSkill, "Local skill.")

	if _, err := Add(testCtx(t), AddOptions{HomeDir: homeDir, RawSource: srcDir}); err != nil {
		t.Fatalf("Add local: %v", err)
	}

	cases := []struct {
		name string
		opts UpdateOptions
	}{
		{
			name: "ref and unpin mutually exclusive",
			opts: UpdateOptions{HomeDir: homeDir, Skills: []string{localSkill}, Ref: "v1", Unpin: true},
		},
		{
			name: "ref without skills",
			opts: UpdateOptions{HomeDir: homeDir, Ref: "v1"},
		},
		{
			name: "unpin without skills",
			opts: UpdateOptions{HomeDir: homeDir, Unpin: true},
		},
		{
			name: "ref on non-git skill",
			opts: UpdateOptions{HomeDir: homeDir, Skills: []string{localSkill}, Ref: "v1"},
		},
		{
			name: "unpin on non-git skill",
			opts: UpdateOptions{HomeDir: homeDir, Skills: []string{localSkill}, Unpin: true},
		},
		{
			name: "leading dash ref",
			opts: UpdateOptions{HomeDir: homeDir, Skills: []string{localSkill}, Ref: "--upload-pack=evil"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := Update(testCtx(t), tc.opts)
			if _, ok := errors.AsType[*UpdateUsageError](err); !ok {
				t.Fatalf("Update(%s) err = %v, want *UpdateUsageError", tc.name, err)
			}
		})
	}

	_, err := Update(testCtx(t), UpdateOptions{HomeDir: homeDir, Skills: []string{"locc"}})
	if notFound, ok := errors.AsType[*SkillNotFoundError](err); !ok {
		t.Fatalf("unknown skill err = %v, want *SkillNotFoundError", err)
	} else if len(notFound.Suggestions) == 0 || notFound.Suggestions[0] != localSkill {
		t.Fatalf("expected fuzzy suggestion %q, got %v", localSkill, notFound.Suggestions)
	}
}

func TestUpdate_LocalSourcePathEdgeCases(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "local-edge")
	writeTestSkill(t, srcDir, "local-edge", "v1.")

	if _, err := Add(testCtx(t), AddOptions{HomeDir: homeDir, RawSource: srcDir}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Symlink pointing inside ~/.ars/store/ must be rejected with exit 3.
	storeLink := filepath.Join(t.TempDir(), "store-link")
	if err := os.Symlink(SkillStorePath(homeDir, "local-edge"), storeLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Regular file (not a directory) must be rejected with exit 3.
	notDir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(notDir, []byte("file"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	// Directory missing SKILL.md must be rejected with exit 3.
	noManifest := t.TempDir()

	for _, tc := range []struct {
		name       string
		sourcePath string
	}{
		{name: "unset sourcePath", sourcePath: ""},
		{name: "symlink inside store", sourcePath: storeLink},
		{name: "not a directory", sourcePath: notDir},
		{name: "missing SKILL.md", sourcePath: noManifest},
	} {
		setLocalSourcePathForTest(t, homeDir, "local-edge", tc.sourcePath)

		res := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"local-edge"}})
		assertSingleItemStatus(t, res, UpdateOutcomeFindings, UpdateStatusSkippedError)
	}
}

func setLocalSourcePathForTest(t *testing.T, homeDir, skill, sourcePath string) {
	t.Helper()

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	e := lf.Skills[skill]
	e.SourcePath = sourcePath
	lf.Skills[skill] = e

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}
}

func TestUpdate_ContainmentRejectsEscapingSymlink(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "escape-skill")
	writeTestSkill(t, srcDir, "escape-skill", "v1.")

	if _, err := Add(testCtx(t), AddOptions{HomeDir: homeDir, RawSource: srcDir}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	if err := os.Symlink(outside, filepath.Join(srcDir, "leak.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	res := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"escape-skill"}})
	assertSingleItemStatus(t, res, UpdateOutcomeFindings, UpdateStatusSkippedError)
}

func TestUpdate_DiffOnLocallyEditedAndZeroWrites(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "diff-edited")
	writeTestSkill(t, srcDir, "diff-edited", "v1.")

	if _, err := Add(testCtx(t), AddOptions{HomeDir: homeDir, RawSource: srcDir}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Remove .staging created by Add so we can verify --diff/--dry-run create zero files under ~/.ars/.
	_ = os.RemoveAll(StagingRootDir(homeDir))

	storeMD := filepath.Join(SkillStorePath(homeDir, "diff-edited"), skillMDFilename)
	if err := os.WriteFile(storeMD, []byte("---\nname: diff-edited\ndescription: local edit.\n---\n"), 0o600); err != nil {
		t.Fatalf("local edit: %v", err)
	}

	writeTestSkill(t, srcDir, "diff-edited", "v2.")

	resDiff := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"diff-edited"}, Diff: true})
	item := assertSingleItemStatus(t, resDiff, UpdateOutcomeOK, UpdateStatusUpdated)

	if !strings.Contains(item.Diff, "v2.") || !strings.Contains(item.Hint, "--force") {
		t.Fatalf("expected diff and --force hint, got diff=%q hint=%q", item.Diff, item.Hint)
	}

	if _, err := os.Stat(StagingRootDir(homeDir)); !os.IsNotExist(err) {
		t.Fatalf(".staging should not be created during --diff")
	}

	if _, err := os.Stat(SkillBackupsDir(homeDir)); !os.IsNotExist(err) {
		t.Fatalf("backups dir should not be created during --diff")
	}
}

func TestUpdate_ExitPrecedenceFetchErrorOverExecGateAndLockJSONDrift(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	execRepo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: exec-a\ndescription: v1.\n---\n",
	}, nil)

	const (
		execURL   = "https://github.com/example/exec-a.git"
		brokenURL = "https://github.com/example/broken.git"
	)

	c1 := strings.TrimSpace(runGitTest(t, execRepo.workDir, "rev-parse", "HEAD"))
	installGitSkillFixture(t, homeDir, "exec-a", execURL, "", "main", false, c1, execRepo.workDir)
	installGitSkillFixture(t, homeDir, "broken-b", brokenURL, "", "main", false, c1, execRepo.workDir)

	execRepo.commitFiles(t, "add script", map[string]string{
		skillMDFilename: "---\nname: exec-a\ndescription: v2.\n---\n",
	}, map[string]string{
		"run.sh": "#!/bin/sh\necho hi\n",
	})

	fetchFn := func(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
		if repoURL == brokenURL {
			return "", "", errors.New("simulated network failure")
		}

		return gitx.Fetch(ctx, execRepo.bareDir, ref, destDir)
	}

	// Non-TTY batch with fetch error (exit 1) + exec gate (exit 2) must exit 1 with zero store mutations.
	res := mustUpdate(t, UpdateOptions{HomeDir: homeDir, FetchFunc: fetchFn})
	if res.Outcome != UpdateOutcomeRuntime {
		t.Fatalf("exit = %q, want 1 (precedence 1 > 2)", res.Outcome)
	}

	assertLockEntryRefPinned(t, homeDir, "exec-a", "main", false, c1)

	// Concurrent lock.json mutation triggers drift (exit 3).
	resDrift := mustUpdate(t, UpdateOptions{
		HomeDir:   homeDir,
		Skills:    []string{"exec-a"},
		Yes:       true,
		FetchFunc: fetchFn,
		BeforeLockHook: func() error {
			lf, err := schema.LoadLockFile(LockFilePath(homeDir))
			if err != nil {
				return err
			}

			e := lf.Skills["exec-a"]
			e.Ref = "other-branch"
			lf.Skills["exec-a"] = e

			return schema.SaveLockFile(LockFilePath(homeDir), lf)
		},
	})
	assertSingleItemStatus(t, resDrift, UpdateOutcomeFindings, UpdateStatusSkippedDrift)
}

func TestUpdate_RejectsGitRevSpecMetacharacters(t *testing.T) {
	t.Parallel()

	for _, badRef := range []string{"v1..v2", "main@{0}", "foo:bar", "a~1", "b^2", "c*d"} {
		if err := ValidateUpdateRef(badRef); err == nil {
			t.Fatalf("ValidateUpdateRef(%q) = nil, want *UpdateUsageError", badRef)
		} else if _, ok := errors.AsType[*UpdateUsageError](err); !ok {
			t.Fatalf("ValidateUpdateRef(%q) err = %v, want *UpdateUsageError", badRef, err)
		}
	}
}

func TestUpdate_LocalRelativeSourcePathAndEmptyHash(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "rel-skill")
	writeTestSkill(t, srcDir, "rel-skill", "v1.")

	if _, err := Add(testCtx(t), AddOptions{HomeDir: homeDir, RawSource: srcDir}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	setLocalSourcePathForTest(t, homeDir, "rel-skill", "relative/path")
	assertSingleItemStatus(t, mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"rel-skill"}}), UpdateOutcomeFindings, UpdateStatusSkippedError)

	// Restore valid absolute sourcePath, then clear contentHash to verify local-edit guard triggers.
	setLocalSourcePathForTest(t, homeDir, "rel-skill", srcDir)

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	e := lf.Skills["rel-skill"]
	e.ContentHash = ""
	lf.Skills["rel-skill"] = e

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	writeTestSkill(t, srcDir, "rel-skill", "v2.")
	assertSingleItemStatus(t, mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"rel-skill"}}), UpdateOutcomeFindings, UpdateStatusSkippedEdited)
}

func TestUpdate_DiffOnMatchingLocalEditAndMixedURLDedupe(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "same-edit")
	writeTestSkill(t, srcDir, "same-edit", "v1.")

	if _, err := Add(testCtx(t), AddOptions{HomeDir: homeDir, RawSource: srcDir}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	e := lf.Skills["same-edit"]
	e.ContentHash = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
	lf.Skills["same-edit"] = e

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	resDiff := mustUpdate(t, UpdateOptions{HomeDir: homeDir, Skills: []string{"same-edit"}, Diff: true})
	assertSingleItemStatus(t, resDiff, UpdateOutcomeOK, UpdateStatusUpToDate)

	if len(resDiff.Warnings) == 0 || !strings.Contains(resDiff.Warnings[0], "--force") {
		t.Fatalf("expected --force warning on matching local-edit diff, got %+v", resDiff.Warnings)
	}

	mono := newUpdateTestRepo(t, map[string]string{
		"a/" + skillMDFilename: "---\nname: sa\ndescription: A v1.\n---\n",
		"b/" + skillMDFilename: "---\nname: sb\ndescription: B v1.\n---\n",
	}, nil)
	c1 := strings.TrimSpace(runGitTest(t, mono.workDir, "rev-parse", "HEAD"))

	installGitSkillFixture(t, homeDir, "sa", "https://github.com/example/mono", "a", "main", false, c1, filepath.Join(mono.workDir, "a"))
	installGitSkillFixture(t, homeDir, "sb", "git@github.com:example/mono.git", "b", "main", false, c1, filepath.Join(mono.workDir, "b"))

	mono.commitFiles(t, "v2", map[string]string{
		"a/" + skillMDFilename: "---\nname: sa\ndescription: A v2.\n---\n",
		"b/" + skillMDFilename: "---\nname: sb\ndescription: B v2.\n---\n",
	}, nil)

	var calls atomic.Int32

	resMono := mustUpdate(t, UpdateOptions{
		HomeDir: homeDir,
		Skills:  []string{"sa", "sb"},
		FetchFunc: func(ctx context.Context, _ string, ref, destDir string) (string, string, error) {
			calls.Add(1)

			return gitx.Fetch(ctx, mono.bareDir, ref, destDir)
		},
	})
	if resMono.Outcome != UpdateOutcomeOK || calls.Load() != 1 {
		t.Fatalf("expected exit=0 and 1 deduplicated fetch, got outcome=%q calls=%q", resMono.Outcome, calls.Load())
	}
}

func removeStagedSkillDir(homeDir, needle string) error {
	stagingRoot := filepath.Join(homeDir, ".staging")

	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		skillMD := filepath.Join(stagingRoot, entry.Name(), skillMDFilename)

		data, readErr := os.ReadFile(skillMD) //nolint:gosec // test staging directory path
		if readErr == nil && strings.Contains(string(data), needle) {
			return os.RemoveAll(filepath.Join(stagingRoot, entry.Name()))
		}
	}

	return nil
}

func TestUpdate_MidBatchSwapErrorPreservesOtherSkills(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	mono := newUpdateTestRepo(t, map[string]string{
		"a/" + skillMDFilename: "---\nname: sa\ndescription: A v1.\n---\n",
		"b/" + skillMDFilename: "---\nname: sb\ndescription: B v1.\n---\n",
		"c/" + skillMDFilename: "---\nname: sc\ndescription: C v1.\n---\n",
	}, nil)
	c1 := strings.TrimSpace(runGitTest(t, mono.workDir, "rev-parse", "HEAD"))

	installGitSkillFixture(t, homeDir, "sa", mono.bareDir, "a", "main", false, c1, filepath.Join(mono.workDir, "a"))
	installGitSkillFixture(t, homeDir, "sb", mono.bareDir, "b", "main", false, c1, filepath.Join(mono.workDir, "b"))
	installGitSkillFixture(t, homeDir, "sc", mono.bareDir, "c", "main", false, c1, filepath.Join(mono.workDir, "c"))

	mono.commitFiles(t, "v2", map[string]string{
		"a/" + skillMDFilename: "---\nname: sa\ndescription: A v2.\n---\n",
		"b/" + skillMDFilename: "---\nname: sb\ndescription: B v2.\n---\n",
		"c/" + skillMDFilename: "---\nname: sc\ndescription: C v2.\n---\n",
	}, nil)

	res, err := Update(testCtx(t), UpdateOptions{
		HomeDir: homeDir,
		Skills:  []string{"sa", "sb", "sc"},
		BeforeLockHook: func() error {
			return removeStagedSkillDir(homeDir, "name: sb")
		},
	})
	if err != nil {
		t.Fatalf("Update returned top-level error instead of per-item failure: %v", err)
	}

	if res.Outcome != UpdateOutcomeRuntime {
		t.Fatalf("Outcome = %q, want %q", res.Outcome, UpdateOutcomeRuntime)
	}

	if len(res.Items) != 3 {
		t.Fatalf("len(Items) = %d, want 3", len(res.Items))
	}

	if res.Items[0].Status != UpdateStatusUpdated || res.Items[1].Status != UpdateStatusSkippedError || res.Items[2].Status != UpdateStatusUpdated {
		t.Fatalf("unexpected item statuses: sa=%q sb=%q sc=%q", res.Items[0].Status, res.Items[1].Status, res.Items[2].Status)
	}

	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "sb:") {
		t.Fatalf("expected 1 error for sb, got %+v", res.Errors)
	}
}

func TestUpdate_PrecheckSkipsCloneForUnchangedUneditedGitSkills(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	repoA := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: alpha\ndescription: Alpha v1.\n---\n\n# Alpha\n",
	}, nil)
	repoB := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: beta\ndescription: Beta v1.\n---\n\n# Beta\n",
	}, nil)

	cA := strings.TrimSpace(runGitTest(t, repoA.workDir, "rev-parse", "HEAD"))
	cB := strings.TrimSpace(runGitTest(t, repoB.workDir, "rev-parse", "HEAD"))

	installGitSkillFixture(t, homeDir, "alpha", repoA.bareDir, "", "main", false, cA, repoA.workDir)
	installGitSkillFixture(t, homeDir, "beta", repoB.bareDir, "", "main", false, cB, repoB.workDir)

	var fetchCalls atomic.Int32

	res := mustUpdate(t, UpdateOptions{
		HomeDir:            homeDir,
		ProbeRemoteRefFunc: gitx.ProbeRemoteRef,
		FetchFunc: func(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
			fetchCalls.Add(1)

			return gitx.Fetch(ctx, repoURL, ref, destDir)
		},
	})

	if res.Outcome != UpdateOutcomeOK || len(res.Items) != 2 {
		t.Fatalf("unexpected result: outcome=%q items=%+v", res.Outcome, res.Items)
	}

	for _, item := range res.Items {
		if item.Status != UpdateStatusUpToDate {
			t.Fatalf("skill %q status = %q, want %q", item.Skill, item.Status, UpdateStatusUpToDate)
		}
	}

	if got := fetchCalls.Load(); got != 0 {
		t.Fatalf("fetchCalls = %d, want 0 when remote commit and store hash are unchanged", got)
	}
}

func TestUpdate_PrecheckFallsBackOnLocalEditAndDiff(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	repo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: edited\ndescription: Upstream v1.\n---\n\n# v1\n",
	}, nil)
	c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))
	installGitSkillFixture(t, homeDir, "edited", repo.bareDir, "", "main", false, c1, repo.workDir)

	storeSkillMD := filepath.Join(SkillStorePath(homeDir, "edited"), skillMDFilename)
	if err := os.WriteFile(storeSkillMD, []byte("---\nname: edited\ndescription: Local edit.\n---\n\n# local\n"), 0o600); err != nil {
		t.Fatalf("edit store skill: %v", err)
	}

	var fetchCalls atomic.Int32

	countingFetch := func(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
		fetchCalls.Add(1)

		return gitx.Fetch(ctx, repoURL, ref, destDir)
	}

	res := mustUpdate(t, UpdateOptions{
		HomeDir:            homeDir,
		ProbeRemoteRefFunc: gitx.ProbeRemoteRef,
		FetchFunc:          countingFetch,
	})
	assertSingleItemStatus(t, res, UpdateOutcomeFindings, UpdateStatusSkippedEdited)

	if fetchCalls.Load() != 1 {
		t.Fatalf("expected fallback clone on local edit, fetchCalls = %d", fetchCalls.Load())
	}

	diffRes := mustUpdate(t, UpdateOptions{
		HomeDir:            homeDir,
		Diff:               true,
		ProbeRemoteRefFunc: gitx.ProbeRemoteRef,
		FetchFunc:          countingFetch,
	})
	if len(diffRes.Items) != 1 || diffRes.Items[0].Diff == "" {
		t.Fatalf("expected unified diff on local edit with --diff, got %+v", diffRes.Items)
	}

	if fetchCalls.Load() != 2 {
		t.Fatalf("expected fallback clone on --diff with local edit, fetchCalls = %d", fetchCalls.Load())
	}
}

func TestUpdate_PrecheckFallsBackOnMissingHashUnpinAndAnnotatedTag(t *testing.T) {
	t.Parallel()

	t.Run("missing content hash falls back", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		repo := newUpdateTestRepo(t, map[string]string{
			skillMDFilename: "---\nname: nohash\ndescription: No hash.\n---\n",
		}, nil)
		c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))
		installGitSkillFixture(t, homeDir, "nohash", repo.bareDir, "", "main", false, c1, repo.workDir)

		lf, err := schema.LoadLockFile(LockFilePath(homeDir))
		if err != nil {
			t.Fatalf("load lockfile: %v", err)
		}

		e := lf.Skills["nohash"]
		e.ContentHash = ""
		lf.Skills["nohash"] = e

		if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
			t.Fatalf("save lockfile: %v", err)
		}

		var fetchCalls atomic.Int32

		res := mustUpdate(t, UpdateOptions{
			HomeDir:            homeDir,
			ProbeRemoteRefFunc: gitx.ProbeRemoteRef,
			FetchFunc: func(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
				fetchCalls.Add(1)

				return gitx.Fetch(ctx, repoURL, ref, destDir)
			},
		})
		assertSingleItemStatus(t, res, UpdateOutcomeFindings, UpdateStatusSkippedEdited)

		if fetchCalls.Load() != 1 {
			t.Fatalf("expected fallback clone on missing ContentHash, got %d calls", fetchCalls.Load())
		}
	})

	t.Run("annotated tag falls back to fetch", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		repo := newUpdateTestRepo(t, map[string]string{
			skillMDFilename: "---\nname: tagged\ndescription: Tagged v1.\n---\n",
		}, nil)
		c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))
		runGitTest(t, repo.workDir, "tag", "-a", "v1.0.0-annot", "-m", "annotated")
		runGitTest(t, repo.workDir, "push", "origin", "v1.0.0-annot")

		installGitSkillFixture(t, homeDir, "tagged", repo.bareDir, "", "v1.0.0-annot", true, c1, repo.workDir)

		var fetchCalls atomic.Int32

		res := mustUpdate(t, UpdateOptions{
			HomeDir:            homeDir,
			Skills:             []string{"tagged"},
			Ref:                "v1.0.0-annot",
			ProbeRemoteRefFunc: gitx.ProbeRemoteRef,
			FetchFunc: func(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
				fetchCalls.Add(1)

				return gitx.Fetch(ctx, repoURL, ref, destDir)
			},
		})
		assertSingleItemStatus(t, res, UpdateOutcomeOK, UpdateStatusUpToDate)

		if fetchCalls.Load() != 1 {
			t.Fatalf("expected annotated tag to fall back to fetch, got %d calls", fetchCalls.Load())
		}
	})

	t.Run("unpin falls back even when commit matches", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		repo := newUpdateTestRepo(t, map[string]string{
			skillMDFilename: "---\nname: unpin-me\ndescription: Unpin.\n---\n",
		}, nil)
		c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))
		installGitSkillFixture(t, homeDir, "unpin-me", repo.bareDir, "", "main", true, c1, repo.workDir)

		var fetchCalls atomic.Int32

		res := mustUpdate(t, UpdateOptions{
			HomeDir:            homeDir,
			Skills:             []string{"unpin-me"},
			Unpin:              true,
			ProbeRemoteRefFunc: gitx.ProbeRemoteRef,
			FetchFunc: func(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
				fetchCalls.Add(1)

				return gitx.Fetch(ctx, repoURL, ref, destDir)
			},
		})
		assertSingleItemStatus(t, res, UpdateOutcomeOK, UpdateStatusUpdated)

		if fetchCalls.Load() != 1 {
			t.Fatalf("expected unpin to fall back to fetch, got %d calls", fetchCalls.Load())
		}
	})
}

func TestUpdate_BoundedParallelFetchAndDeterministicOrder(t *testing.T) {
	t.Parallel()

	const repoCount = 6

	homeDir := t.TempDir()
	skillNames := make([]string, 0, repoCount)
	fixtureBodyByURL := make(map[string]string, repoCount)

	for i := range repoCount {
		name := fmt.Sprintf("skill-%02d", i)
		skillNames = append(skillNames, name)
		url := fmt.Sprintf("https://github.com/example/repo-%02d.git", i)
		v1Dir := t.TempDir()

		if err := os.WriteFile(
			filepath.Join(v1Dir, skillMDFilename),
			[]byte(fmt.Sprintf("---\nname: %s\ndescription: v1\n---\n", name)),
			0o600,
		); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}

		installGitSkillFixture(t, homeDir, name, url, "", "main", false, "1111111111111111111111111111111111111111", v1Dir)
		fixtureBodyByURL[url] = fmt.Sprintf("---\nname: %s\ndescription: v2\n---\n", name)
	}

	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
		arrived     atomic.Int32
		barrierOnce sync.Once
		releaseCh   = make(chan struct{})
	)

	res := mustUpdate(t, UpdateOptions{
		HomeDir: homeDir,
		FetchFunc: func(_ context.Context, repoURL, ref, destDir string) (string, string, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}

			defer inFlight.Add(-1)

			// Wait until at least 2 workers are concurrently inside FetchFunc.
			if arrived.Add(1) >= 2 {
				barrierOnce.Do(func() { close(releaseCh) })
			} else {
				<-releaseCh
			}

			if err := os.MkdirAll(destDir, 0o750); err != nil {
				return "", "", err
			}

			if err := os.WriteFile(filepath.Join(destDir, skillMDFilename), []byte(fixtureBodyByURL[repoURL]), 0o600); err != nil {
				return "", "", err
			}

			return ref, "2222222222222222222222222222222222222222", nil
		},
	})

	if res.Outcome != UpdateOutcomeOK || len(res.Items) != repoCount {
		t.Fatalf("unexpected outcome=%q len(Items)=%d", res.Outcome, len(res.Items))
	}

	if gotMax := int(maxInFlight.Load()); gotMax < 2 || gotMax > gitx.DefaultFetchConcurrency {
		t.Fatalf("maxInFlight = %d, want between 2 and %d", gotMax, gitx.DefaultFetchConcurrency)
	}

	for i, want := range skillNames {
		if res.Items[i].Skill != want || res.Items[i].Status != UpdateStatusUpdated {
			t.Fatalf("item[%d] = (%q, %q), want (%q, %q)", i, res.Items[i].Skill, res.Items[i].Status, want, UpdateStatusUpdated)
		}
	}
}

func BenchmarkUpdate_MultiRepoSequentialVsParallel(b *testing.B) {
	const (
		repoCount    = 6
		fetchLatency = 25 * time.Millisecond
	)

	setupHome := func(tb testing.TB) (string, map[string]string) {
		tb.Helper()

		homeDir := tb.TempDir()
		bodies := make(map[string]string, repoCount)

		for i := range repoCount {
			name := fmt.Sprintf("bench-skill-%02d", i)
			url := fmt.Sprintf("https://github.com/example/bench-%02d.git", i)
			srcDir := tb.TempDir()

			if err := os.WriteFile(
				filepath.Join(srcDir, skillMDFilename),
				[]byte(fmt.Sprintf("---\nname: %s\ndescription: v1\n---\n", name)),
				0o600,
			); err != nil {
				tb.Fatalf("write fixture: %v", err)
			}

			storePath := SkillStorePath(homeDir, name)
			if err := os.MkdirAll(filepath.Dir(storePath), 0o750); err != nil {
				tb.Fatalf("mkdir store: %v", err)
			}

			if err := fsx.CopyDirContained(srcDir, storePath); err != nil {
				tb.Fatalf("copy fixture: %v", err)
			}

			hash, err := fsx.HashSkillDir(storePath)
			if err != nil {
				tb.Fatalf("hash fixture: %v", err)
			}

			lf, err := schema.LoadLockFile(LockFilePath(homeDir))
			if err != nil {
				tb.Fatalf("load lockfile: %v", err)
			}

			lf.Skills[name] = schema.LockEntry{
				Kind:        schema.KindGit,
				Source:      url,
				Ref:         "main",
				Commit:      "1111111111111111111111111111111111111111",
				ContentHash: hash,
			}

			if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
				tb.Fatalf("save lockfile: %v", err)
			}

			bodies[url] = fmt.Sprintf("---\nname: %s\ndescription: v2\n---\n", name)
		}

		return homeDir, bodies
	}

	b.Run("sequential_baseline_6_repos", func(b *testing.B) {
		for b.Loop() {
			for range repoCount {
				time.Sleep(fetchLatency)
			}
		}
	})

	b.Run("bounded_parallel_6_repos", func(b *testing.B) {
		homeDir, bodies := setupHome(b)
		ctx := gitx.WithEnvLookup(b.Context(), func(string) string { return "" })

		b.ResetTimer()

		for b.Loop() {
			_, err := Update(ctx, UpdateOptions{
				HomeDir: homeDir,
				DryRun:  true,
				FetchFunc: func(_ context.Context, repoURL, ref, destDir string) (string, string, error) {
					time.Sleep(fetchLatency)

					if err := os.MkdirAll(destDir, 0o750); err != nil {
						return "", "", err
					}

					if err := os.WriteFile(filepath.Join(destDir, skillMDFilename), []byte(bodies[repoURL]), 0o600); err != nil {
						return "", "", err
					}

					return ref, "2222222222222222222222222222222222222222", nil
				},
			})
			if err != nil {
				b.Fatalf("Update: %v", err)
			}
		}
	})

	b.Run("precheck_skip_unchanged_6_repos", func(b *testing.B) {
		homeDir, _ := setupHome(b)
		ctx := gitx.WithEnvLookup(b.Context(), func(string) string { return "" })

		b.ResetTimer()

		for b.Loop() {
			_, err := Update(ctx, UpdateOptions{
				HomeDir: homeDir,
				DryRun:  true,
				ProbeRemoteRefFunc: func(_ context.Context, _, ref string) (string, string, bool) {
					return ref, "1111111111111111111111111111111111111111", true
				},
				FetchFunc: func(_ context.Context, _, _, _ string) (string, string, error) {
					b.Fatal("FetchFunc must not be called when commit is unchanged")

					return "", "", nil
				},
			})
			if err != nil {
				b.Fatalf("Update: %v", err)
			}
		}
	})
}

func TestUpdate_SummaryParityWithoutDiff(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	repo := newUpdateTestRepo(t, map[string]string{
		skillMDFilename: "---\nname: demo\ndescription: v1.\n---\n",
	}, nil)
	c1 := strings.TrimSpace(runGitTest(t, repo.workDir, "rev-parse", "HEAD"))

	installGitSkillFixture(t, homeDir, "demo", repo.bareDir, "", "main", false, c1, repo.workDir)

	repo.commitFiles(t, "v2 with exec and extra file", map[string]string{
		skillMDFilename: "---\nname: demo\ndescription: v2.\n---\n",
		"notes.txt":     "added note\n",
	}, map[string]string{
		"run.sh": "#!/bin/sh\necho hi\n",
	})

	resNoDiff := mustUpdate(t, UpdateOptions{
		HomeDir: homeDir,
		Skills:  []string{"demo"},
		DryRun:  true,
		Diff:    false,
	})
	if resNoDiff.Outcome != UpdateOutcomeOK || len(resNoDiff.Items) != 1 {
		t.Fatalf("no-diff update failed: %+v", resNoDiff)
	}

	itemNoDiff := resNoDiff.Items[0]
	if itemNoDiff.Diff != "" {
		t.Fatalf("expected empty Diff when opts.Diff=false, got %q", itemNoDiff.Diff)
	}

	if itemNoDiff.FilesChanged != 3 {
		t.Fatalf("FilesChanged = %d, want 3", itemNoDiff.FilesChanged)
	}

	if len(itemNoDiff.ExecChanged) != 1 || itemNoDiff.ExecChanged[0] != "run.sh" {
		t.Fatalf("ExecChanged = %v, want [run.sh]", itemNoDiff.ExecChanged)
	}

	resWithDiff := mustUpdate(t, UpdateOptions{
		HomeDir: homeDir,
		Skills:  []string{"demo"},
		Diff:    true,
	})
	if resWithDiff.Outcome != UpdateOutcomeOK || len(resWithDiff.Items) != 1 {
		t.Fatalf("diff update failed: %+v", resWithDiff)
	}

	itemWithDiff := resWithDiff.Items[0]
	if itemWithDiff.FilesChanged != itemNoDiff.FilesChanged {
		t.Fatalf("FilesChanged mismatch: diff=%d noDiff=%d", itemWithDiff.FilesChanged, itemNoDiff.FilesChanged)
	}

	if len(itemWithDiff.ExecChanged) != len(itemNoDiff.ExecChanged) || itemWithDiff.ExecChanged[0] != itemNoDiff.ExecChanged[0] {
		t.Fatalf("ExecChanged mismatch: diff=%v noDiff=%v", itemWithDiff.ExecChanged, itemNoDiff.ExecChanged)
	}

	for _, want := range []string{"-description: v1.", "+description: v2.", "+added note", "new file mode 100755"} {
		if !strings.Contains(itemWithDiff.Diff, want) {
			t.Fatalf("expected unified diff to contain %q:\n%s", want, itemWithDiff.Diff)
		}
	}
}

func TestUpdate_PerSkillLockAllowsConcurrentInterleaving(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	const skillCount = 5

	skillNames := make([]string, 0, skillCount)
	v1Files := make(map[string]string, skillCount)
	v2Files := make(map[string]string, skillCount)

	for i := range skillCount {
		name := fmt.Sprintf("skill-%d", i)
		skillNames = append(skillNames, name)
		v1Files[name+"/"+skillMDFilename] = fmt.Sprintf("---\nname: %s\ndescription: %s v1.\n---\n", name, name)
		v2Files[name+"/"+skillMDFilename] = fmt.Sprintf("---\nname: %s\ndescription: %s v2.\n---\n", name, name)
	}

	mono := newUpdateTestRepo(t, v1Files, nil)
	c1 := strings.TrimSpace(runGitTest(t, mono.workDir, "rev-parse", "HEAD"))

	baseBackupTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, name := range skillNames {
		installGitSkillFixture(t, homeDir, name, mono.bareDir, name, "main", false, c1, filepath.Join(mono.workDir, name))

		// Seed DefaultBackupRetention existing backups per skill so each swap triggers
		// deferred auto-pruning outside ~/.ars/.lock.
		entry := schema.LockEntry{
			Kind:        schema.KindGit,
			ContentHash: testLibHashABC,
			InstalledAt: testLibTimeStr,
			UpdatedAt:   testLibTimeStr,
		}
		for b := range DefaultBackupRetention {
			seedBackup(t, homeDir, name, baseBackupTime.Add(time.Duration(b)*time.Minute), schema.ReasonUpdate, entry, "old-backup")
		}
	}

	mono.commitFiles(t, "v2", v2Files, nil)

	done := make(chan struct{})
	var (
		wg           sync.WaitGroup
		lockErr      error
		acquisitions int
	)

	wg.Go(func() {
		lockPath := schema.LibraryLockPath(homeDir)

		for {
			select {
			case <-done:
				return
			default:
			}

			lk, err := fsx.AcquireLock(t.Context(), lockPath, "concurrent-update-probe", 500*time.Millisecond)
			if err != nil {
				lockErr = err

				return
			}

			acquisitions++
			_ = lk.Unlock()
		}
	})

	updateNow := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	res, err := Update(testCtx(t), UpdateOptions{
		HomeDir: homeDir,
		Skills:  skillNames,
		Now:     func() time.Time { return updateNow },
	})

	close(done)
	wg.Wait()

	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	if lockErr != nil {
		t.Fatalf("concurrent lock acquisition failed during bulk Update: %v", lockErr)
	}

	if acquisitions == 0 {
		t.Fatalf("expected concurrent lock probe to acquire ~/.ars/.lock during bulk Update")
	}

	if res.Outcome != UpdateOutcomeOK {
		t.Fatalf("Outcome = %q, want %q (errors=%v)", res.Outcome, UpdateOutcomeOK, res.Errors)
	}

	for _, name := range skillNames {
		backups, _, err := ListBackups(homeDir, name)
		if err != nil {
			t.Fatalf("ListBackups(%s): %v", name, err)
		}

		if len(backups) != DefaultBackupRetention {
			t.Fatalf("skill %s retained %d backups, want %d after deferred auto-prune", name, len(backups), DefaultBackupRetention)
		}
	}
}
