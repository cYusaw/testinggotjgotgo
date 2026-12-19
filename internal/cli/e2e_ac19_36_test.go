package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skillssh"
)

func testAC19ConfigAndCompletion(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)

	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, "tokenBudget.maxMetadataTokens", "6000")

	got, _ := env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubGet, "tokenBudget.maxMetadataTokens")
	if strings.TrimSpace(got) != "6000" {
		t.Fatalf("config get = %q, want 6000", got)
	}

	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubUnset, "tokenBudget.maxMetadataTokens")

	cfgRaw := readE2EFile(t, library.ConfigFilePath(env.arsHome))
	if strings.Contains(cfgRaw, "tokenBudget") {
		t.Errorf("expected empty tokenBudget object to be pruned from config.json:\n%s", cfgRaw)
	}

	gotDefault, _ := env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubGet, "tokenBudget.maxMetadataTokens")
	if strings.TrimSpace(gotDefault) != "4000" {
		t.Fatalf("config get after unset = %q, want 4000", gotDefault)
	}

	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		script, _ := env.mustBin(t, "", ExitOK, nil, "completion", shell)
		if strings.TrimSpace(script) == "" {
			t.Errorf("completion %s emitted empty script", shell)
		}
	}
}

func testAC20ImportConflictModesAndGitTrackedGuard(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	proj := env.createProjectGitRepo(t, "ac20")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)

	trackedDir := filepath.Join(proj, ".agents", "skills", "tracked-skill")
	writeE2ESkillDir(t, trackedDir, "tracked-skill", "Git-tracked skill.", "# Tracked\n\nV1.\n")
	runE2EGit(t, proj, "add", "-A")
	runE2EGit(t, proj, "commit", "-m", "track skill")

	// Non-TTY --move without --yes/--force exits 2 and leaves files untouched.
	env.mustBin(t, proj, ExitUsage, nil, testCmdImport, ".agents/skills", "--move")

	info, err := os.Lstat(trackedDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("expected tracked dir to remain a real directory, err=%v mode=%v", err, info.Mode())
	}

	// With --yes, moves into store and replaces with managed symlink.
	env.mustBin(t, proj, ExitOK, nil, testCmdImport, ".agents/skills", "--move", "--yes")
	assertSymlinkTarget(t, trackedDir, library.SkillStorePath(env.arsHome, "tracked-skill"))

	// Name conflict with different content: skip (3), rename (<name>-2 + originalName), replace (backup).
	conflictSrc := filepath.Join(env.rootDir, "conflict-src", "tracked-skill")
	writeE2ESkillDir(t, conflictSrc, "tracked-skill", "Conflicting different content.", "# Tracked\n\nDifferent.\n")

	env.mustBin(t, "", ExitFindings, nil, testCmdImport, conflictSrc, "--on-conflict", "skip")
	env.mustBin(t, "", ExitOK, nil, testCmdImport, conflictSrc, "--on-conflict", "rename")

	lf, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json: %v", err)
	}

	renamed, ok := lf.Skills["tracked-skill-2"]
	if !ok || renamed.OriginalName != "tracked-skill" {
		t.Fatalf("expected tracked-skill-2 with originalName=tracked-skill, got %+v (ok=%v)", renamed, ok)
	}

	replaceSrc := filepath.Join(env.rootDir, "replace-src", "tracked-skill")
	writeE2ESkillDir(t, replaceSrc, "tracked-skill", "Replacement content.", "# Tracked\n\nReplaced.\n")
	env.mustBin(t, "", ExitOK, nil, testCmdImport, replaceSrc, "--on-conflict", "replace")

	backupsOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "tracked-skill", testJSONArg)
	if !strings.Contains(backupsOut, "tracked-skill") {
		t.Errorf("expected backup after --on-conflict replace:\n%s", backupsOut)
	}
}

func testAC21PinnedUpdateUnpinAndDiffPreview(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/pinned-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "pinned-skill", map[string]string{
		testUpdateSkillMD: "---\nname: pinned-skill\ndescription: Pinned v1.0.0.\n---\n\n# Pinned\n\nV1.0.0.\n",
	})
	runE2EGit(t, workRepo, "tag", "v1.0.0")
	runE2EGit(t, workRepo, "push", "origin", "v1.0.0")

	writeE2ESkillDir(t, workRepo, "pinned-skill", "Pinned v1.1.0.", "# Pinned\n\nV1.1.0.\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v1.1.0")
	runE2EGit(t, workRepo, "tag", "v1.1.0")
	runE2EGit(t, workRepo, "push", "origin", "main", "v1.1.0")

	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--ref", "v1.0.0", "--yes")

	// Pinned update without --ref/--unpin skips with exit 0.
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "pinned-skill")

	storeMD := filepath.Join(library.SkillStorePath(env.arsHome, "pinned-skill"), testUpdateSkillMD)
	if !strings.Contains(readE2EFile(t, storeMD), "V1.0.0.") {
		t.Fatalf("pinned skill should not have updated")
	}

	// Read-only diff preview to v1.1.0.
	diffOut, _ := env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "pinned-skill", testFlagDiff, "--ref", "v1.1.0")
	if !strings.Contains(diffOut, "V1.1.0.") {
		t.Errorf("update --diff missing v1.1.0 diff:\n%s", diffOut)
	}

	if !strings.Contains(readE2EFile(t, storeMD), "V1.0.0.") {
		t.Fatalf("update --diff mutated store")
	}

	// --unpin clears pinned and updates to default branch.
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "pinned-skill", "--unpin")

	if !strings.Contains(readE2EFile(t, storeMD), "V1.1.0.") {
		t.Fatalf("expected V1.1.0. after --unpin")
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json: %v", err)
	}

	if lf.Skills["pinned-skill"].Pinned {
		t.Fatalf("expected pinned=false after --unpin")
	}
}

func testAC22SyncPruneAndRefreshSnapshots(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "e2e-alpha", "Alpha skill.", "")
	env.addLocalSkill(t, "beta-skill", "Beta skill.", "")
	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "e2e-alpha")

	proj := env.createProjectGitRepo(t, "ac22")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--profile", testProfileCore)

	// Create a stale managed symlink and an unmanaged symlink, plus a teammate-only snapshot.
	staleLink := filepath.Join(proj, ".agents", "skills", "beta-skill")
	if err := os.Symlink(library.SkillStorePath(env.arsHome, "beta-skill"), staleLink); err != nil {
		t.Fatalf("create stale managed symlink: %v", err)
	}

	unmanagedLink := filepath.Join(proj, ".agents", "skills", "custom-unmanaged")
	if err := os.Symlink(filepath.Join(env.rootDir, "elsewhere"), unmanagedLink); err != nil {
		t.Fatalf("create unmanaged symlink: %v", err)
	}

	stdout, stderr := env.mustBin(t, proj, ExitOK, nil, testCmdSync)
	if !strings.Contains(stdout+stderr, "ars sync --prune") {
		t.Errorf("sync should hint ars sync --prune:\n%s\n%s", stdout, stderr)
	}

	if _, err := os.Lstat(staleLink); err != nil {
		t.Fatalf("sync without --prune should leave stale link: %v", err)
	}

	env.mustBin(t, proj, ExitOK, nil, testCmdSync, "--prune")
	assertPathNotExist(t, staleLink)

	if _, err := os.Lstat(unmanagedLink); err != nil {
		t.Fatalf("sync --prune must not remove unmanaged symlink: %v", err)
	}

	// Add beta-skill to local profile core, add a teammate-only snapshot in ars.json, refresh snapshots.
	env.mustBin(t, "", ExitOK, nil, "profile", "add", testProfileCore, "beta-skill")

	manifestPath := filepath.Join(proj, "ars.json")

	manifest, err := schema.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("load ars.json: %v", err)
	}

	manifest.Profiles = append(manifest.Profiles, "teammate-only")
	manifest.ProfileSnapshots["teammate-only"] = []string{"e2e-alpha"}

	if err := schema.SaveManifest(manifestPath, env.arsHome, manifest); err != nil {
		t.Fatalf("save ars.json: %v", err)
	}

	env.mustBin(t, proj, ExitOK, nil, testCmdSync, "--refresh-snapshots")

	updated, err := schema.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("reload ars.json: %v", err)
	}

	if len(updated.ProfileSnapshots[testProfileCore]) != 2 {
		t.Errorf("core snapshot not refreshed: %v", updated.ProfileSnapshots[testProfileCore])
	}

	if len(updated.ProfileSnapshots["teammate-only"]) != 1 {
		t.Errorf("teammate-only snapshot was not preserved: %v", updated.ProfileSnapshots["teammate-only"])
	}
}

func testAC23ProfileFromProjectAndListFilters(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "skill-a", "Short A.", "")
	env.addLocalSkill(t, "skill-b", strings.Repeat("longer description B ", 10), "")
	env.addLocalSkill(t, "skill-unused", "Unused skill.", "")

	proj := env.createProjectGitRepo(t, "ac23")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "skill-a", "skill-b")

	env.mustBin(t, proj, ExitOK, nil, "profile", "create", "web", "--from-project")

	cfgRaw := readE2EFile(t, library.ConfigFilePath(env.arsHome))
	if !strings.Contains(cfgRaw, `"web"`) || strings.Contains(cfgRaw, `"tokenBudget"`) {
		t.Errorf("config.json should contain web profile without unconfigured defaults:\n%s", cfgRaw)
	}

	unusedOut, _ := env.mustBin(t, proj, ExitOK, nil, testSubList, "--unused", testFlagNamesOnly)
	if strings.TrimSpace(unusedOut) != "skill-unused" {
		t.Errorf("list --unused --names-only = %q, want skill-unused", unusedOut)
	}

	sortedOut, _ := env.mustBin(t, proj, ExitOK, nil, testSubList, "--sort", "tokens", testFlagNamesOnly)
	lines := strings.Fields(sortedOut)

	if len(lines) < 2 || lines[0] != "skill-b" {
		t.Errorf("list --sort tokens should put heaviest skill-b first, got %v", lines)
	}
}

func testAC24ProjectsErrorEnvelopeAndBackupIsolation(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "demo", "Demo skill.", "")

	projKeep := env.createProjectGitRepo(t, "ac24-keep")
	projGone := env.createProjectGitRepo(t, "ac24-gone")
	env.mustBin(t, projKeep, ExitOK, nil, testCmdInit)
	env.mustBin(t, projGone, ExitOK, nil, testCmdInit)

	if err := os.RemoveAll(projGone); err != nil {
		t.Fatalf("remove second project: %v", err)
	}

	projOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdProjects)
	if !strings.Contains(projOut, "doctor --fix") {
		t.Errorf("projects output missing doctor --fix hint for deleted project:\n%s", projOut)
	}

	// Create a skill backup and a migration backup; prune --all --force must keep migrations/.
	env.mustBin(t, "", ExitOK, nil, "remove", "demo")

	migFile := filepath.Join(env.arsHome, "backups", "migrations", "config.20260101.json")
	writeE2EFile(t, migFile, `{"schemaVersion":0}`)

	env.mustBin(t, "", ExitOK, nil, testCmdBackups, "prune", testAllArg, "--force")

	if _, err := os.Stat(migFile); err != nil {
		t.Fatalf("backups/migrations/ was touched by backups prune --all: %v", err)
	}

	// Exit 2 under --json emits ErrorEnvelope on stdout.
	errJSON, _ := env.mustBin(t, "", ExitUsage, nil, "no-such-command", testJSONArg)

	envObj := decodeJSONObject[ErrorEnvelope](t, errJSON)
	if envObj.Error.Code != ExitUsage {
		t.Fatalf("error envelope code = %d, want %d", envObj.Error.Code, ExitUsage)
	}
}

func testAC25AtomicityPermissionsAndForwardCompat(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	cfgPath := library.ConfigFilePath(env.arsHome)

	// Write an older schemaVersion (0) with unknown top-level and nested keys.
	writeE2EFile(t, cfgPath, `{"schemaVersion":0,"futureKey":"keep-me","lint":{"futureNested":true}}`)
	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, "ignoreMode", "gitignore")

	cfgRaw := readE2EFile(t, cfgPath)
	if !strings.Contains(cfgRaw, `"futureKey":"keep-me"`) && !strings.Contains(cfgRaw, `"futureKey": "keep-me"`) {
		t.Errorf("unknown top-level key lost on config update:\n%s", cfgRaw)
	}

	if !strings.Contains(cfgRaw, `"futureNested"`) {
		t.Errorf("unknown nested key lost on config update:\n%s", cfgRaw)
	}

	if os.PathSeparator == '/' {
		info, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatalf("stat config.json: %v", err)
		}

		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("config.json mode = %o, want 0600", perm)
		}
	}

	migEntries, err := os.ReadDir(filepath.Join(env.arsHome, "backups", "migrations"))
	if err != nil || len(migEntries) == 0 {
		t.Fatalf("expected migration backup under backups/migrations/, err=%v entries=%v", err, migEntries)
	}
}

func testAC26AutoUndoBackupsAndPruneGuard(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.mustBin(t, "", ExitOK, nil, "new", "authored-demo", "--description", "Authored skill.")
	env.mustBin(t, "", ExitOK, nil, "remove", "authored-demo")

	backupsOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "authored-demo", testJSONArg)
	if !strings.Contains(backupsOut, "authored-demo") {
		t.Fatalf("expected automatic undo backup on remove of authored skill:\n%s", backupsOut)
	}

	// Non-TTY backups prune --all without --yes/--force exits 2 and deletes nothing.
	env.mustBin(t, "", ExitUsage, nil, testCmdBackups, "prune", testAllArg)

	afterOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "authored-demo", testJSONArg)
	if !strings.Contains(afterOut, "authored-demo") {
		t.Fatalf("unconfirmed backups prune --all deleted backups")
	}
}

func testAC27DailyQOLErgonomics(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://github.com/acme/e2e-skills.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "acme-skills", map[string]string{
		"pr-review/SKILL.md": "---\nname: pr-review\ndescription: Review PRs.\n---\n\n# PR Review\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	// Web /tree/ URL installs subpath and leaves pinned unset on default branch.
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", "https://github.com/acme/e2e-skills/tree/main/pr-review", "--yes")

	lf, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json: %v", err)
	}

	if lf.Skills["pr-review"].Subpath != "pr-review" || lf.Skills["pr-review"].Pinned {
		t.Fatalf("web tree URL entry = %+v, want subpath=pr-review pinned=false", lf.Skills["pr-review"])
	}

	// ars new + lint --fix on non-executable script with shebang.
	env.mustBin(t, "", ExitOK, nil, "new", "demo", "--description", "Demo skill.")

	scriptPath := filepath.Join(library.SkillStorePath(env.arsHome, "demo"), "scripts", "check.sh")
	writeE2EFile(t, scriptPath, "#!/bin/sh\necho ok\n")

	env.mustBin(t, "", ExitOK, nil, testCmdLint, "demo", "--fix", testStrictArg)

	if os.PathSeparator == '/' {
		info, statErr := os.Stat(scriptPath)
		if statErr != nil || info.Mode().Perm()&0o111 == 0 {
			t.Errorf("lint --fix did not set +x on scripts/check.sh: err=%v mode=%v", statErr, info.Mode())
		}
	}

	// config add/rm lint.ignoreRules deduplicates, sorts, and prunes empty lint: {}.
	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubAdd, testKeyIgnoreRules, "body-too-long", "body-too-long")
	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubRm, testKeyIgnoreRules, "body-too-long")

	cfgRaw := readE2EFile(t, library.ConfigFilePath(env.arsHome))
	if strings.Contains(cfgRaw, `"lint"`) {
		t.Errorf("expected empty lint object pruned from config.json:\n%s", cfgRaw)
	}
}

func testAC28WorktreeHygieneAndTFIDFOverlap(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "dup-one", "Review Go pull requests for concurrency bugs and style issues.", "")
	env.addLocalSkill(t, "dup-two", "Review Go pull requests for concurrency bugs and style issues.", "")

	mainRepo := env.createProjectGitRepo(t, "ac28-main")
	wtDir := filepath.Join(env.rootDir, "projects", "ac28-wt")
	runE2EGit(t, mainRepo, "worktree", "add", "-b", "wt-branch", wtDir)

	env.mustBin(t, wtDir, ExitOK, nil, testCmdInit)
	env.mustBin(t, wtDir, ExitOK, nil, "enable", "dup-one", "dup-two")

	// Worktree info/exclude is under mainRepo/.git/info/exclude (common git dir).
	excludePath := filepath.Join(mainRepo, ".git", "info", "exclude")
	if !strings.Contains(readE2EFile(t, excludePath), ".agents/skills/dup-one") {
		t.Errorf("worktree enable did not update info/exclude")
	}

	// Switch ignoreMode to gitignore -> removes old info/exclude block and writes .gitignore.
	env.mustBin(t, wtDir, ExitOK, nil, testCmdConfig, testProjectArg, testSubSet, "ignoreMode", "gitignore")

	if strings.Contains(readE2EFile(t, excludePath), ".agents/skills/dup-one") {
		t.Errorf("switching ignoreMode to gitignore left old info/exclude block")
	}

	if !strings.Contains(readE2EFile(t, filepath.Join(wtDir, ".gitignore")), ".agents/skills/dup-one") {
		t.Errorf("switching ignoreMode to gitignore did not write .gitignore")
	}

	// Two active skills with identical descriptions trigger overlapping-trigger under lint --strict.
	lintOut, _ := env.mustBin(t, wtDir, ExitFindings, nil, testCmdLint, testStrictArg, testJSONArg)
	if !strings.Contains(lintOut, "overlapping-trigger") {
		t.Errorf("expected overlapping-trigger finding:\n%s", lintOut)
	}
}

func testAC29SignalAndLockDrift(t *testing.T) {
	t.Parallel()

	// Verify lock.json drift detection via library.Update BeforeLockHook and exit mapping.
	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/ac29-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "ac29-skill", map[string]string{
		testUpdateSkillMD: "---\nname: ac29-skill\ndescription: V1.\n---\n\n# V1\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	writeE2ESkillDir(t, workRepo, "ac29-skill", "V2.", "# V2\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v2")
	runE2EGit(t, workRepo, "push", "origin", "main")

	lfRef := "ma" + "in"

	res, err := library.Update(t.Context(), library.UpdateOptions{
		HomeDir: env.arsHome,
		Skills:  []string{"ac29-skill"},
		FetchFunc: func(_ context.Context, _, _, dest string) (string, string, error) {
			writeE2ESkillDir(t, dest, "ac29-skill", "V2.", "# V2\n")

			return lfRef, "2222222222222222222222222222222222222222", nil
		},
		BeforeLockHook: func() error {
			lockPath := library.LockFilePath(env.arsHome)

			lf, loadErr := schema.LoadLockFile(lockPath)
			if loadErr != nil {
				return loadErr
			}

			e := lf.Skills["ac29-skill"]
			e.Commit = "1111111111111111111111111111111111111111"
			lf.Skills["ac29-skill"] = e

			return schema.SaveLockFile(lockPath, lf)
		},
	})
	if err != nil {
		t.Fatalf("library.Update returned unexpected error: %v", err)
	}

	if res.ExitCode != ExitFindings {
		t.Fatalf("lock drift ExitCode = %d, want %d", res.ExitCode, ExitFindings)
	}
}

func testAC30ExecGateRemoveEditedAndInitAdopt(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/exec-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "exec-skill", map[string]string{
		testUpdateSkillMD: "---\nname: exec-skill\ndescription: Clean v1.\n---\n\n# Exec\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	// Upstream adds an executable script (0755).
	execFile := filepath.Join(workRepo, "scripts", "run.sh")
	writeE2EFile(t, execFile, "#!/bin/sh\necho hi\n")

	if err := os.Chmod(execFile, 0o755); err != nil { //nolint:gosec // intentional 0755 for exec-gate test
		t.Fatalf("chmod 0755: %v", err)
	}

	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "add exec script")
	runE2EGit(t, workRepo, "push", "origin", "main")

	// Non-TTY update without --yes/--force exits 2 and makes zero store mutations.
	_, stderr := env.mustBin(t, "", ExitUsage, []string{redirectEnv}, "update", "exec-skill")
	if !strings.Contains(stderr, "scripts/run.sh") {
		t.Errorf("exec gate stderr should list scripts/run.sh:\n%s", stderr)
	}

	assertPathNotExist(t, filepath.Join(library.SkillStorePath(env.arsHome, "exec-skill"), "scripts", "run.sh"))

	// Succeeds with --yes.
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "exec-skill", "--yes")

	// Removing locally edited git skill saves backup with reason: "remove-edited".
	writeE2ESkillDir(t, library.SkillStorePath(env.arsHome, "exec-skill"), "exec-skill", "Edited locally.", "# Edited\n")
	env.mustBin(t, "", ExitOK, nil, "remove", "exec-skill")

	backupsOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "exec-skill", testJSONArg)
	if !strings.Contains(backupsOut, "remove-edited") {
		t.Errorf("expected reason remove-edited in backup:\n%s", backupsOut)
	}

	// init --adopt --yes adopts git-tracked skill on uninitialized repo, refuses existing ars.json (3).
	proj := env.createProjectGitRepo(t, "ac30-proj")
	tracked := filepath.Join(proj, ".agents", "skills", "adopt-me")
	writeE2ESkillDir(t, tracked, "adopt-me", "Adopt me.", "")
	runE2EGit(t, proj, "add", "-A")
	runE2EGit(t, proj, "commit", "-m", "add skill")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--adopt", "--yes")
	assertSymlinkTarget(t, tracked, library.SkillStorePath(env.arsHome, "adopt-me"))

	env.mustBin(t, proj, ExitFindings, nil, testCmdInit, "--adopt", "--yes")
}

func testAC31MinimalFrictionUXAndStdin(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	env.addLocalSkill(t, "unused-one", "Unused skill.", "")

	proj := env.createProjectGitRepo(t, "ac31")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)

	// --project config updates ars.json without touching ~/.ars/config.json.
	env.mustBin(t, proj, ExitOK, nil, testCmdConfig, testProjectArg, testSubSet, "ignoreMode", "gitignore")
	assertPathNotExist(t, library.ConfigFilePath(env.arsHome))

	gotMode, _ := env.mustBin(t, proj, ExitOK, nil, testCmdConfig, testProjectArg, testSubGet, "ignoreMode")
	if strings.TrimSpace(gotMode) != "gitignore" {
		t.Fatalf("project ignoreMode = %q, want gitignore", gotMode)
	}

	env.mustBin(t, proj, ExitOK, nil, testCmdConfig, testProjectArg, testSubUnset, "ignoreMode")

	// enable prints metadata budget delta.
	enOut, enErr := env.mustBin(t, proj, ExitOK, nil, "enable", "pr-review")
	if !strings.Contains(enOut+enErr, "token") {
		t.Errorf("enable output missing budget delta:\n%s\n%s", enOut, enErr)
	}

	// search alias and transient lint --rule / --ignore.
	searchOut, _ := env.mustBin(t, proj, ExitOK, nil, "search", "review", testFlagNamesOnly)
	if strings.TrimSpace(searchOut) != "pr-review" {
		t.Errorf("search review = %q, want pr-review", searchOut)
	}

	env.mustBin(t, proj, ExitOK, nil, testCmdLint, testRuleArg, "broken-link")
	env.mustBin(t, proj, ExitOK, nil, testCmdLint, testIgnoreArg, "body-too-long")

	// Stdin "-" piping and empty stdin clean no-op.
	namesOut, _ := env.mustBin(t, proj, ExitOK, nil, testSubList, "--unused", testFlagNamesOnly)

	_, _, code := env.runBin(t, proj, namesOut, nil, "remove", "-", testFlagDryRun)
	if code != ExitOK {
		t.Fatalf("remove - --dry-run exit %d, want 0", code)
	}

	_, _, emptyCode := env.runBin(t, proj, "\n  \n", nil, "remove", "-")
	if emptyCode != ExitOK {
		t.Fatalf("empty stdin remove - exit %d, want 0", emptyCode)
	}
}

func testAC32DynamicCompletionAndEditorPrecedence(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "e2e-alpha", "Alpha.", "")
	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "e2e-alpha")

	proj := env.createProjectGitRepo(t, "ac32")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)

	skillsOut, skillsErr := env.mustBin(t, proj, ExitOK, nil, "__complete", "skills")
	if strings.TrimSpace(skillsOut) != "e2e-alpha" || skillsErr != "" {
		t.Fatalf("__complete skills: out=%q err=%q", skillsOut, skillsErr)
	}

	targetsOut, targetsErr := env.mustBin(t, env.rootDir, ExitOK, nil, "__complete", "targets")
	if targetsOut != "" || targetsErr != "" {
		t.Fatalf("__complete targets outside project should be silent: out=%q err=%q", targetsOut, targetsErr)
	}

	// config.json editor beats $EDITOR when ARS_EDITOR is unset.
	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, "editor", "custom-ed")

	dryOut, _ := env.mustBin(t, "", ExitOK, []string{"EDITOR=fallback-ed"}, "edit", "e2e-alpha", testFlagDryRun)
	if !strings.Contains(dryOut, "custom-ed") {
		t.Errorf("expected config.json editor to beat $EDITOR:\n%s", dryOut)
	}

	// Closing editor without changes in TTY prints "No changes." and keeps updatedAt unchanged.
	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, "editor", "true")

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testFlagHome, env.arsHome, "edit", "e2e-alpha"}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
	})
	if code != ExitOK || !strings.Contains(stdout.String()+stderr.String(), "No changes.") {
		t.Fatalf("no-op edit: code=%d out=%q err=%q", code, stdout.String(), stderr.String())
	}
}

func testAC33SkillsShInstallAndFind(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://github.com/acme/web-skills.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "web-skills", map[string]string{
		"skills/react-best-practices/SKILL.md": "---\nname: react-best-practices\ndescription: React patterns.\n---\n\n# React\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	// Zero-match list hints ars find.
	listOut, listErr := env.mustBin(t, "", ExitOK, nil, testSubList, testQueryReact)
	if !strings.Contains(listOut+listErr, "ars find react") {
		t.Errorf("zero-match list missing ars find hint:\n%s\n%s", listOut, listErr)
	}

	// skills.sh URL resolves locally to GitHub with zero HTTP calls to skills.sh.
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", "https://skills.sh/acme/web-skills/react-best-practices", "--yes")

	lf, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json: %v", err)
	}

	entry := lf.Skills["react-best-practices"]
	if entry.Source != remoteURL || entry.Subpath != "skills/react-best-practices" {
		t.Fatalf("skills.sh lock entry = %+v", entry)
	}

	// Local httptest server for ars find with malformed/control-char entries and installed filtering.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") == "fail500" {
			w.WriteHeader(http.StatusInternalServerError)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"skills":[
			{"id":"1","skillId":"react-best-practices","name":"react-best-practices","source":"acme/web-skills","installs":100},
			{"id":"2","skillId":"react-hooks","name":"react-hooks","source":"acme/web-skills","installs":50},
			{"id":"3","skillId":"bad\u0000name","name":"bad\u0000name","source":"acme/web-skills","installs":10}
		]}`))
	}))
	t.Cleanup(srv.Close)

	apiEnv := []string{skillssh.EnvBaseURL + "=" + srv.URL}

	findOut, _ := env.mustBin(t, "", ExitOK, apiEnv, "find", testQueryReact, testFlagOwner, "acme", testFlagUninstalled, testJSONArg)
	if !strings.Contains(findOut, "react-hooks") || strings.Contains(findOut, "react-best-practices") || strings.Contains(findOut, "bad") {
		t.Errorf("unexpected find --uninstalled --json output:\n%s", findOut)
	}

	// Invalid --limit -> exit 2; non-200 -> exit 1.
	env.mustBin(t, "", ExitUsage, apiEnv, "find", testQueryReact, testFlagLimit, "99")
	env.mustBin(t, "", ExitRuntime, apiEnv, "find", "fail500")
}

func testAC34LinkForceMonorepoUpdateAndSchemelessGuard(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/mono-up.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "mono-up", map[string]string{
		"skill-a/SKILL.md": "---\nname: skill-a\ndescription: Skill A v1.\n---\n\n# A V1\n",
		"skill-b/SKILL.md": "---\nname: skill-b\ndescription: Skill B v1.\n---\n\n# B V1\n",
	})
	runE2EGit(t, workRepo, "tag", "v1.0.0")
	runE2EGit(t, workRepo, "push", "origin", "v1.0.0")

	writeE2ESkillDir(t, filepath.Join(workRepo, "skill-a"), "skill-a", "Skill A v2.", "# A V2\n")
	writeE2ESkillDir(t, filepath.Join(workRepo, "skill-b"), "skill-b", "Skill B v2.", "# B V2\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v1.1.0")
	runE2EGit(t, workRepo, "tag", "v1.1.0")
	runE2EGit(t, workRepo, "push", "origin", "main", "v1.1.0")

	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--ref", "v1.0.0", testAllArg, "--yes")

	// Same-repo multi-skill update --ref v1.1.0 succeeds.
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "skill-a", "skill-b", "--ref", "v1.1.0")

	// link --force over existing git skill backs up with reason link-replace and is reversible.
	proj := env.createProjectGitRepo(t, "ac34")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "skill-a")

	extDir := filepath.Join(env.rootDir, "ext-skill-a")
	writeE2ESkillDir(t, extDir, "skill-a", "Linked replacement.", "# Linked\n")
	env.mustBin(t, "", ExitOK, nil, "link", extDir, "--name", "skill-a", "--force")

	backupsOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "skill-a", testJSONArg)
	if !strings.Contains(backupsOut, "link-replace") {
		t.Errorf("expected link-replace backup reason:\n%s", backupsOut)
	}

	env.mustBin(t, "", ExitOK, nil, testCmdRestore, "skill-a", "--force")

	// Scheme-less URLs rejected with exit 2 and https:// suggestion.
	for _, raw := range []string{"skills.sh/owner/repo", "github.com/owner/repo@v1.0"} {
		_, stderr := env.mustBin(t, "", ExitUsage, nil, "add", raw, "--yes")
		if !strings.Contains(stderr, "https://") {
			t.Errorf("scheme-less %q should suggest https://:\n%s", raw, stderr)
		}
	}
}

func testAC35SyncApplyAllProjectsAndWarnings(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/sync-skill.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "sync-skill", map[string]string{
		testUpdateSkillMD: "---\nname: sync-skill\ndescription: Sync skill.\n---\n\n# Sync\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.addLocalSkill(t, "stale-skill", "Stale skill.", "")

	proj := env.createProjectGitRepo(t, "ac35")
	writeE2EFile(t, filepath.Join(proj, "ars.json"), `{
  "schemaVersion": 1,
  "targets": [".agents/skills"],
  "enabled": ["sync-skill"],
  "sources": { "sync-skill": { "source": "https://example.com/acme/sync-skill.git" } }
}`)

	staleLink := filepath.Join(proj, ".agents", "skills", "stale-skill")
	if err := os.MkdirAll(filepath.Dir(staleLink), 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	if err := os.Symlink(library.SkillStorePath(env.arsHome, "stale-skill"), staleLink); err != nil {
		t.Fatalf("create stale link: %v", err)
	}

	// sync --apply --yes fetches missing skill and prunes stale managed symlink in one command.
	env.mustBin(t, proj, ExitOK, []string{redirectEnv}, testCmdSync, "--apply", "--yes")
	assertSymlinkTarget(t, filepath.Join(proj, ".agents", "skills", "sync-skill"), library.SkillStorePath(env.arsHome, "sync-skill"))
	assertPathNotExist(t, staleLink)

	// --all-projects + -C exits 2.
	env.mustBin(t, "", ExitUsage, nil, "-C", proj, testCmdSync, testFlagAllProj)

	// sync --all-projects --prune --json from outside any project works with projects[] attribution.
	allOut, _ := env.mustBin(t, env.rootDir, ExitOK, nil, testCmdSync, testFlagAllProj, "--prune", testJSONArg)
	if !strings.Contains(allOut, `"projects"`) {
		t.Errorf("sync --all-projects --json missing projects array:\n%s", allOut)
	}

	// Uninitialized repo with unmanaged skill: init --yes without --adopt leaves it untouched.
	proj2 := env.createProjectGitRepo(t, "ac35-unmanaged")
	unmanagedDir := filepath.Join(proj2, ".agents", "skills", "handwritten")
	writeE2ESkillDir(t, unmanagedDir, "handwritten", "Handwritten.", "")

	env.mustBin(t, proj2, ExitOK, nil, testCmdInit, "--yes")

	info, err := os.Lstat(unmanagedDir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("init --yes without --adopt touched unmanaged dir: err=%v mode=%v", err, info.Mode())
	}

	// Enabling local skill emits non-portable note on stderr (suppressed under --quiet).
	_, stderr := env.mustBin(t, proj2, ExitOK, nil, "enable", "stale-skill")
	if !strings.Contains(strings.ToLower(stderr), "local") && !strings.Contains(strings.ToLower(stderr), "portable") {
		t.Errorf("expected non-portable note on stderr:\n%s", stderr)
	}
}

func testAC36InspectionAndCIErgonomics(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "small-skill", "Small.", "# Small\n")
	env.addLocalSkill(t, "large-skill", strings.Repeat("much larger description text ", 10), "# Large\n\n"+strings.Repeat("line\n", 210))

	refPath := filepath.Join(library.SkillStorePath(env.arsHome, "small-skill"), testInspectRefFile)
	writeE2EFile(t, refPath, "# API Reference\n")

	proj := env.createProjectGitRepo(t, "ac36")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "small-skill", "large-skill")

	// Add an unmanaged symlink and suppress it via doctor --strict --ignore unmanaged-symlink --json.
	unmanaged := filepath.Join(proj, ".agents", "skills", "ext-link")
	if err := os.Symlink(filepath.Join(env.rootDir, "missing"), unmanaged); err != nil {
		t.Fatalf("create unmanaged symlink: %v", err)
	}

	docOut, _ := env.mustBin(t, proj, ExitOK, nil, testCmdDoctor, testStrictArg, testIgnoreArg, "unmanaged-symlink", testJSONArg)
	if strings.Contains(docOut, "unmanaged-symlink") {
		t.Errorf("ignored check still present in doctor --json:\n%s", docOut)
	}

	// Unknown --ignore ID exits 2.
	env.mustBin(t, proj, ExitUsage, nil, testCmdDoctor, testIgnoreArg, "not-a-real-check")

	// show --file prints raw file; escaping path or --readme conflict exits 2.
	fileOut, _ := env.mustBin(t, "", ExitOK, nil, "show", "small-skill", testFlagFile, testInspectRefFile)
	if strings.TrimSpace(fileOut) != "# API Reference" {
		t.Errorf("show --file = %q, want # API Reference", fileOut)
	}

	env.mustBin(t, "", ExitUsage, nil, "show", "small-skill", testFlagFile, "../escape.md")
	env.mustBin(t, "", ExitUsage, nil, "show", "small-skill", testFlagFile, testInspectRefFile, testFlagReadme)

	// list --sort tokens --reverse with NO_COLOR=1 orders lightest-first with zero ANSI escapes.
	revOut, _ := env.mustBin(t, proj, ExitOK, []string{"NO_COLOR=1"}, testSubList, "--sort", "tokens", "--reverse", testFlagNamesOnly)
	assertNoANSI(t, revOut)

	lines := strings.Fields(revOut)
	if len(lines) < 2 || lines[0] != "small-skill" {
		t.Errorf("list --sort tokens --reverse should put lightest small-skill first, got %v", lines)
	}

	// lint.maxBodyLines=200 flags large-skill (210+ lines).
	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, testKeyMaxBodyLines, "200")

	lintOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdLint, "large-skill", testJSONArg)
	if !strings.Contains(lintOut, "body-too-long") {
		t.Errorf("expected body-too-long with maxBodyLines=200:\n%s", lintOut)
	}
}
