package cli

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

const testBranchMain = "main"

func TestAcceptance(t *testing.T) {
	t.Parallel()

	t.Run("enable", testEnable)
	t.Run("disable-and-restore", testDisableAndRestore)
	t.Run("profile-mute-and-clean-unmute", testProfileMuteAndCleanUnmute)
	t.Run("fresh-clone-sync-fetch", testFreshCloneSyncFetch)
	t.Run("update-guard-and-force-backup", testUpdateGuardAndForceBackup)
	t.Run("conflict-safety", testConflictSafety)
	t.Run("referenced-removal", testReferencedRemoval)
	t.Run("idempotent-sync", testIdempotentSync)
	t.Run("budget-threshold-and-strict", testBudgetThresholdAndStrict)
	t.Run("edit-once-see-everywhere-and-noise-filter", testEditOnceSeeEverywhereAndNoiseFilter)
	t.Run("status-check-and-json-purity", testStatusCheckAndJSONPurity)
	t.Run("one-step-onboarding", testOneStepOnboarding)
	t.Run("backup-restore-and-preview", testBackupRestoreAndPreview)
	t.Run("safe-doctor-fix", testSafeDoctorFix)
	t.Run("non-tty-determinism-and-rename-lint", testNonTTYDeterminismAndRenameLint)
	t.Run("link-safety-and-dry-run-zero-mutation", testLinkSafetyAndDryRunZeroMutation)
	t.Run("security-and-inert-content", testSecurityAndInertContent)
	t.Run("runtime-failure-exit-code", testRuntimeFailureExitCode)
	t.Run("config-and-completion", testConfigAndCompletion)
	t.Run("import-conflict-modes-and-git-tracked-guard", testImportConflictModesAndGitTrackedGuard)
	t.Run("pinned-update-unpin-and-diff-preview", testPinnedUpdateUnpinAndDiffPreview)
	t.Run("sync-prune-and-refresh-snapshots", testSyncPruneAndRefreshSnapshots)
	t.Run("profile-from-project-and-list-filters", testProfileFromProjectAndListFilters)
	t.Run("projects-error-envelope-and-backup-isolation", testProjectsErrorEnvelopeAndBackupIsolation)
	t.Run("atomicity-permissions-and-forward-compat", testAtomicityPermissionsAndForwardCompat)
	t.Run("auto-undo-backups-and-prune-guard", testAutoUndoBackupsAndPruneGuard)
	t.Run("daily-qol-ergonomics", testDailyQOLErgonomics)
	t.Run("worktree-hygiene-and-tfidf-overlap", testWorktreeHygieneAndTFIDFOverlap)
	t.Run("signal-and-lock-drift", testSignalAndLockDrift)
	t.Run("exec-gate-remove-edited-and-init-adopt", testExecGateRemoveEditedAndInitAdopt)
	t.Run("minimal-friction-ux-and-stdin", testMinimalFrictionUXAndStdin)
	t.Run("dynamic-completion-and-editor-precedence", testDynamicCompletionAndEditorPrecedence)
	t.Run("skills-sh-install-and-find", testSkillsShInstallAndFind)
	t.Run("link-force-monorepo-update-and-schemeless-guard", testLinkForceMonorepoUpdateAndSchemelessGuard)
	t.Run("sync-apply-all-projects-and-warnings", testSyncApplyAllProjectsAndWarnings)
	t.Run("inspection-and-ci-ergonomics", testInspectionAndCIErgonomics)
}

func testEnable(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests carefully.", "")
	proj := env.createProjectGitRepo(t, "ac01")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--targets", ".agents/skills,.claude/skills")
	env.mustBin(t, proj, ExitOK, nil, "enable", "pr-review")

	storePath := library.SkillStorePath(env.arsHome, "pr-review")
	assertSymlinkTarget(t, filepath.Join(proj, ".agents", "skills", "pr-review"), storePath)
	assertSymlinkTarget(t, filepath.Join(proj, ".claude", "skills", "pr-review"), storePath)

	manifest, err := schema.LoadManifest(filepath.Join(proj, "ars.json"))
	if err != nil {
		t.Fatalf("load ars.json: %v", err)
	}

	if len(manifest.Enabled) != 1 || manifest.Enabled[0] != "pr-review" {
		t.Fatalf("manifest.Enabled = %v, want [pr-review]", manifest.Enabled)
	}

	exclude := readE2EFile(t, filepath.Join(proj, ".git", "info", "exclude"))

	_, afterStart, hasStart := strings.Cut(exclude, "# >>> ars managed")
	block, _, hasEnd := strings.Cut(afterStart, "# <<< ars managed")

	if !hasStart || !hasEnd {
		t.Fatalf("git info/exclude missing managed ars block:\n%s", exclude)
	}

	for _, want := range []string{".agents/skills/pr-review", ".claude/skills/pr-review"} {
		if !strings.Contains(block, want) {
			t.Errorf("managed git info/exclude block missing %q:\n%s", want, block)
		}
	}
}

func testDisableAndRestore(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests carefully.", "")
	proj := env.createProjectGitRepo(t, "ac02")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "pr-review")
	env.mustBin(t, proj, ExitOK, nil, "disable", "pr-review")

	linkPath := filepath.Join(proj, ".agents", "skills", "pr-review")
	assertPathNotExist(t, linkPath)

	storePath := library.SkillStorePath(env.arsHome, "pr-review")
	if _, err := os.Stat(filepath.Join(storePath, testUpdateSkillMD)); err != nil {
		t.Fatalf("store copy missing after disable: %v", err)
	}

	env.mustBin(t, proj, ExitOK, nil, "enable", "pr-review")
	assertSymlinkTarget(t, linkPath, storePath)
}

func testProfileMuteAndCleanUnmute(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests carefully.", "")
	env.addLocalSkill(t, "git-workflow", "Standardize git branching workflow.", "")
	proj := env.createProjectGitRepo(t, "ac03")

	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "pr-review", "git-workflow")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "--profile", testProfileCore)
	env.mustBin(t, proj, ExitOK, nil, "disable", "git-workflow")

	assertSymlinkTarget(t, filepath.Join(proj, ".agents", "skills", "pr-review"), library.SkillStorePath(env.arsHome, "pr-review"))
	assertPathNotExist(t, filepath.Join(proj, ".agents", "skills", "git-workflow"))

	env.mustBin(t, proj, ExitOK, nil, testCmdSync)
	assertPathNotExist(t, filepath.Join(proj, ".agents", "skills", "git-workflow"))

	env.mustBin(t, proj, ExitOK, nil, "enable", "git-workflow")
	assertSymlinkTarget(t, filepath.Join(proj, ".agents", "skills", "git-workflow"), library.SkillStorePath(env.arsHome, "git-workflow"))

	manifest, err := schema.LoadManifest(filepath.Join(proj, "ars.json"))
	if err != nil {
		t.Fatalf("load ars.json: %v", err)
	}

	if len(manifest.Enabled) != 0 || len(manifest.Disabled) != 0 {
		t.Fatalf("after clean unmute: enabled=%v disabled=%v, want both empty", manifest.Enabled, manifest.Disabled)
	}

	env.mustBin(t, proj, ExitOK, nil, "disable", "--profile", testProfileCore)
	assertPathNotExist(t, filepath.Join(proj, ".agents", "skills", "pr-review"))
	assertPathNotExist(t, filepath.Join(proj, ".agents", "skills", "git-workflow"))
}

func testFreshCloneSyncFetch(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/mono-skills.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "mono-skills", map[string]string{
		"skills/review/SKILL.md": "---\nname: review\ndescription: Code review checklist.\n---\n\n# Review\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	proj := env.createProjectGitRepo(t, "ac04")
	manifestJSON := `{
  "schemaVersion": 1,
  "targets": [".agents/skills"],
  "enabled": ["custom-review", "manual-only"],
  "sources": {
    "custom-review": {
      "source": "https://example.com/acme/mono-skills.git",
      "subpath": "skills/review",
      "ref": "main"
    }
  }
}
`
	writeE2EFile(t, filepath.Join(proj, "ars.json"), manifestJSON)

	stdout, stderr := env.mustBin(t, proj, ExitFindings, []string{redirectEnv}, testCmdSync, "--fetch", "--yes")
	combined := stdout + "\n" + stderr

	if !strings.Contains(combined, "manual-only") {
		t.Errorf("expected output to mention unfetchable manual-only skill:\n%s", combined)
	}

	assertSymlinkTarget(t, filepath.Join(proj, ".agents", "skills", "custom-review"), library.SkillStorePath(env.arsHome, "custom-review"))

	lf, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json: %v", err)
	}

	entry, ok := lf.Skills["custom-review"]
	if !ok {
		t.Fatalf("custom-review missing from lock.json")
	}

	if entry.Subpath != "skills/review" || entry.OriginalName != "review" || entry.Ref != testBranchMain {
		t.Fatalf("lock entry = %+v, want subpath=skills/review originalName=review ref=main", entry)
	}
}

func testUpdateGuardAndForceBackup(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/guard-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "guard-skill", map[string]string{
		testUpdateSkillMD: "---\nname: guard-skill\ndescription: Version one.\n---\n\n# Guard\n\nV1.\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	storeSkillMD := filepath.Join(library.SkillStorePath(env.arsHome, "guard-skill"), testUpdateSkillMD)
	writeE2ESkillDir(t, library.SkillStorePath(env.arsHome, "guard-skill"), "guard-skill", "Locally edited.", "# Guard\n\nLocal edit.\n")

	writeE2ESkillDir(t, workRepo, "guard-skill", "Upstream v2.", "# Guard\n\nUpstream V2.\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v2")
	runE2EGit(t, workRepo, "push", "origin", "main")

	stdout, stderr := env.mustBin(t, "", ExitFindings, []string{redirectEnv}, "update", "guard-skill")
	combined := stdout + "\n" + stderr

	if !strings.Contains(combined, testFlagDiff) || !strings.Contains(combined, "--force") {
		t.Errorf("expected --diff and --force hints on skipped edited skill:\n%s", combined)
	}

	if !strings.Contains(readE2EFile(t, storeSkillMD), "Local edit.") {
		t.Fatalf("local edit was overwritten without --force")
	}

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "guard-skill", "--force")

	if !strings.Contains(readE2EFile(t, storeSkillMD), "Upstream V2.") {
		t.Fatalf("expected Upstream V2. after update --force")
	}

	backupsRoot := library.SkillBackupsDir(env.arsHome)

	entries, err := os.ReadDir(backupsRoot)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected backup under %s, err=%v entries=%v", backupsRoot, err, entries)
	}

	foundBackup := false

	for _, entry := range entries {
		if strings.Contains(entry.Name(), "guard-skill") {
			backupDir := filepath.Join(backupsRoot, entry.Name())
			meta := decodeJSONObject[struct {
				SchemaVersion int    `json:"schemaVersion"`
				Reason        string `json:"reason"`
			}](t, readE2EFile(t, filepath.Join(backupDir, "lock-entry.json")))

			if meta.SchemaVersion != 1 || meta.Reason == "" {
				t.Fatalf("unexpected backup lock-entry.json: %+v", meta)
			}

			if !strings.Contains(readE2EFile(t, filepath.Join(backupDir, "content", testUpdateSkillMD)), "Local edit.") {
				t.Fatalf("backup did not preserve locally edited SKILL.md")
			}

			foundBackup = true
		}
	}

	if !foundBackup {
		t.Fatalf("no guard-skill backup found under %s (entries=%v)", backupsRoot, entries)
	}
}

func testConflictSafety(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	proj := env.createProjectGitRepo(t, "ac06")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--targets", ".agents/skills,.claude/skills")

	realDir := filepath.Join(proj, ".agents", "skills", "pr-review")
	writeE2EFile(t, filepath.Join(realDir, testUpdateSkillMD), "handwritten local file\n")

	stdout, stderr := env.mustBin(t, proj, ExitFindings, nil, "enable", "pr-review")
	combined := stdout + "\n" + stderr

	if !strings.Contains(combined, "ars import") {
		t.Errorf("expected ars import remedy hint:\n%s", combined)
	}

	if got := readE2EFile(t, filepath.Join(realDir, testUpdateSkillMD)); got != "handwritten local file\n" {
		t.Fatalf("real directory was modified: %q", got)
	}

	assertSymlinkTarget(t, filepath.Join(proj, ".claude", "skills", "pr-review"), library.SkillStorePath(env.arsHome, "pr-review"))
}

func testReferencedRemoval(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	proj := env.createProjectGitRepo(t, "ac07")

	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "pr-review")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--profile", testProfileCore)

	_, stderr := env.mustBin(t, "", ExitFindings, nil, "remove", "pr-review")
	if !strings.Contains(stderr, filepath.Base(proj)) || !strings.Contains(strings.ToLower(stderr), "disable") {
		t.Errorf("remove refusal should name project %s and detach/disable hint:\n%s", proj, stderr)
	}

	_, stderr = env.mustBin(t, "", ExitFindings, nil, "profile", "delete", testProfileCore)
	if !strings.Contains(stderr, filepath.Base(proj)) || !strings.Contains(strings.ToLower(stderr), "disable") {
		t.Errorf("profile delete refusal should name project %s and detach/disable hint:\n%s", proj, stderr)
	}

	env.mustBin(t, "", ExitOK, nil, "remove", "pr-review", "--force")
	assertPathNotExist(t, library.SkillStorePath(env.arsHome, "pr-review"))

	env.mustBin(t, "", ExitOK, nil, "profile", "delete", testProfileCore, "--force")

	cfg, err := schema.LoadConfig(library.ConfigFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load config.json after profile delete: %v", err)
	}

	if _, exists := cfg.Profiles[testProfileCore]; exists {
		t.Fatalf("profile %q still present in config.json after delete --force", testProfileCore)
	}
}

func testIdempotentSync(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	proj := env.createProjectGitRepo(t, "ac08")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "pr-review")

	env.mustBin(t, proj, ExitOK, nil, testCmdSync)
	stdout, _ := env.mustBin(t, proj, ExitOK, nil, testCmdSync, testJSONArg)

	out := decodeJSONObject[MutatingEnvelope](t, stdout)
	if len(out.Actions) != 0 {
		t.Fatalf("second sync should report zero actions, got %+v", out.Actions)
	}
}

func testBudgetThresholdAndStrict(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "heavy-skill", strings.Repeat("verbose metadata ", 20), "")
	env.addLocalSkill(t, "light-skill", "Short desc.", "")
	proj := env.createProjectGitRepo(t, "ac09")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "heavy-skill", "light-skill")

	stdout, stderr := env.mustBin(t, proj, ExitOK, nil, testCmdBudget, testMaxArg, "20")
	if !strings.Contains(stdout, "%") || !strings.Contains(stdout, "heavy-skill") {
		t.Errorf("budget output missing percentage share or heaviest skill:\n%s", stdout)
	}

	if !strings.Contains(stdout, "[#") && !strings.Contains(stdout, "[-") {
		t.Errorf("budget stdout missing ASCII progress bar:\n%s", stdout)
	}

	if !strings.Contains(stderr, "warning: metadata token budget exceeded") {
		t.Errorf("budget stderr missing threshold warning when exceeding --max 20:\n%s", stderr)
	}

	env.mustBin(t, proj, ExitFindings, nil, testCmdBudget, testMaxArg, "20", testStrictArg)
}

func testEditOnceSeeEverywhereAndNoiseFilter(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/shared-skill.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "shared-skill", map[string]string{
		testUpdateSkillMD: "---\nname: shared-skill\ndescription: Shared git skill.\n---\n\n# Shared\n\nOriginal.\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	projA := env.createProjectGitRepo(t, "ac10-a")
	projB := env.createProjectGitRepo(t, "ac10-b")

	env.mustBin(t, projA, ExitOK, nil, testCmdInit)
	env.mustBin(t, projB, ExitOK, nil, testCmdInit)
	env.mustBin(t, projA, ExitOK, nil, "enable", "shared-skill")
	env.mustBin(t, projB, ExitOK, nil, "enable", "shared-skill")

	storePath := library.SkillStorePath(env.arsHome, "shared-skill")
	writeE2EFile(t, filepath.Join(storePath, ".DS_Store"), "noise")
	writeE2EFile(t, filepath.Join(storePath, "__pycache__", "mod.pyc"), "noise")

	type showRes struct {
		LocallyEdited bool `json:"locallyEdited"`
	}

	showClean := decodeJSONObject[showRes](t, mustBinStdout(t, env, projA, testJSONArg, "show", "shared-skill"))
	if showClean.LocallyEdited {
		t.Fatalf("noise files triggered locallyEdited")
	}

	assertNoiseCleanInListAndStatus(t, env, projA, "shared-skill")

	targetA := filepath.Join(projA, ".agents", "skills", "shared-skill", testUpdateSkillMD)
	writeE2EFile(t, targetA, "---\nname: shared-skill\ndescription: Shared git skill.\n---\n\n# Shared\n\nEdited via A.\n")

	if !strings.Contains(readE2EFile(t, filepath.Join(storePath, testUpdateSkillMD)), "Edited via A.") {
		t.Fatalf("store copy not updated by edit via project A")
	}

	targetB := filepath.Join(projB, ".agents", "skills", "shared-skill", testUpdateSkillMD)
	if !strings.Contains(readE2EFile(t, targetB), "Edited via A.") {
		t.Fatalf("edit in project A not visible in project B")
	}

	showEdited := decodeJSONObject[showRes](t, mustBinStdout(t, env, projB, testJSONArg, "show", "shared-skill"))
	if !showEdited.LocallyEdited {
		t.Fatalf("expected locallyEdited=true in show --json")
	}

	listEdited, _ := env.mustBin(t, projB, ExitOK, nil, testSubList, "--edited", testJSONArg)
	if !strings.Contains(listEdited, "shared-skill") {
		t.Fatalf("expected shared-skill in list --edited:\n%s", listEdited)
	}

	statusRaw, _ := env.mustBin(t, projB, ExitOK, nil, testCmdStatus, testJSONArg)
	statusObj := decodeJSONObject[struct {
		Drift struct {
			LocallyEdited []string `json:"locallyEdited"`
		} `json:"drift"`
	}](t, statusRaw)

	if len(statusObj.Drift.LocallyEdited) != 1 || statusObj.Drift.LocallyEdited[0] != "shared-skill" {
		t.Fatalf("status drift.locallyEdited = %v, want [shared-skill]", statusObj.Drift.LocallyEdited)
	}
}

// mustBinStdout is a concise helper for running ars with --json and returning stdout.
func mustBinStdout(t *testing.T, env *e2eEnv, workDir, jsonFlag string, args ...string) string {
	t.Helper()

	args = append(args, jsonFlag)
	out, _ := env.mustBin(t, workDir, ExitOK, nil, args...)

	return out
}

func testStatusCheckAndJSONPurity(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	env.addLocalSkill(t, "muted-skill", "Muted via disable.", "")
	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "pr-review", "muted-skill")

	proj := env.createProjectGitRepo(t, "ac11")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--profile", testProfileCore)
	env.mustBin(t, proj, ExitOK, nil, "disable", "muted-skill")

	if err := os.Remove(filepath.Join(proj, ".agents", "skills", "pr-review")); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}

	stdout, _ := env.mustBin(t, proj, ExitOK, nil, testCmdStatus, testJSONArg)
	assertNoANSI(t, stdout)

	if strings.Contains(stdout, ":null") || strings.Contains(stdout, ": null") {
		t.Errorf("status --json serialized null instead of empty arrays:\n%s", stdout)
	}

	assertAC11StatusJSON(t, stdout, proj)

	humanOut, _ := env.mustBin(t, proj, ExitOK, nil, testCmdStatus)
	if count := strings.Count(humanOut, "ars sync"); count != 1 {
		t.Errorf("human status should print single ars sync hint, got %d:\n%s", count, humanOut)
	}

	env.mustBin(t, proj, ExitFindings, nil, testCmdStatus, "--check")
}

func testOneStepOnboarding(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/onboard-skill.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "onboard-skill", map[string]string{
		testUpdateSkillMD: "---\nname: onboard-skill\ndescription: Onboarding skill.\n---\n\n# Onboard\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	proj1 := env.createProjectGitRepo(t, "ac12-p1")
	env.mustBin(t, proj1, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj1, ExitOK, []string{redirectEnv}, "add", remoteURL, testFlagEnable, "--yes")

	storePath := library.SkillStorePath(env.arsHome, "onboard-skill")
	assertSymlinkTarget(t, filepath.Join(proj1, ".agents", "skills", "onboard-skill"), storePath)

	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "onboard-skill")

	proj2 := env.createProjectGitRepo(t, "ac12-p2")
	env.mustBin(t, proj2, ExitOK, nil, testCmdInit, "--profile", testProfileCore)

	assertSymlinkTarget(t, filepath.Join(proj2, ".agents", "skills", "onboard-skill"), storePath)

	manifest, err := schema.LoadManifest(filepath.Join(proj2, "ars.json"))
	if err != nil {
		t.Fatalf("load ars.json: %v", err)
	}

	if len(manifest.Targets) != 1 || manifest.Targets[0] != testTargetAgents {
		t.Fatalf("default targets = %v, want [.agents/skills]", manifest.Targets)
	}

	if len(manifest.ProfileSnapshots[testProfileCore]) != 1 || manifest.Sources["onboard-skill"].Source == "" {
		t.Fatalf("expected profileSnapshots and sources populated: %+v", manifest)
	}
}

func testBackupRestoreAndPreview(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/restore-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "restore-skill", map[string]string{
		testUpdateSkillMD: "---\nname: restore-skill\ndescription: Version 1.\n---\n\n# Restore\n\nBody V1.\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	lfV1, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load v1 lock.json: %v", err)
	}

	v1Commit := lfV1.Skills["restore-skill"].Commit

	proj := env.createProjectGitRepo(t, "ac13")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "restore-skill")

	writeE2ESkillDir(t, workRepo, "restore-skill", "Version 2.", "# Restore\n\nBody V2.\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v2")
	runE2EGit(t, workRepo, "push", "origin", "main")

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "restore-skill")

	storeMD := filepath.Join(library.SkillStorePath(env.arsHome, "restore-skill"), testUpdateSkillMD)

	diffOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdRestore, "restore-skill", testFlagDiff)
	if !strings.Contains(diffOut, "Body V1.") {
		t.Errorf("restore --diff missing V1 diff content:\n%s", diffOut)
	}

	if !strings.Contains(readE2EFile(t, storeMD), "Body V2.") {
		t.Fatalf("restore --diff mutated store")
	}

	stdout, stderr := env.mustBin(t, "", ExitOK, nil, testCmdRestore, "restore-skill", "--force")
	if !strings.Contains(readE2EFile(t, storeMD), "Body V1.") {
		t.Fatalf("restore --force did not restore V1")
	}

	lfRestored, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("reload lock.json after restore: %v", err)
	}

	if lfRestored.Skills["restore-skill"].Commit != v1Commit {
		t.Fatalf("lock.json commit after restore = %q, want %q", lfRestored.Skills["restore-skill"].Commit, v1Commit)
	}

	if !strings.Contains(stdout, "Affected registered projects: 1.") {
		t.Errorf("restore --force stdout missing affected project count 1:\n%s\nstderr:\n%s", stdout, stderr)
	}

	backupsOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "restore-skill", testJSONArg)
	if !strings.Contains(backupsOut, "pre-restore") {
		t.Errorf("expected pre-restore backup in backups list:\n%s", backupsOut)
	}
}

func testSafeDoctorFix(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/missing-later.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "missing-later", map[string]string{
		testUpdateSkillMD: "---\nname: missing-later\ndescription: Will be removed from store.\n---\n\n# Missing\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	proj := env.createProjectGitRepo(t, "ac14")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "missing-later")

	env.mustBin(t, "", ExitOK, nil, "remove", "missing-later", "--force")

	unmanagedLink := filepath.Join(proj, ".agents", "skills", "external-dangling")
	if err := os.Symlink(filepath.Join(env.rootDir, "does-not-exist"), unmanagedLink); err != nil {
		t.Fatalf("create unmanaged symlink: %v", err)
	}

	stdout, stderr := env.mustBin(t, proj, ExitFindings, nil, testCmdDoctor, "--fix")

	assertPathNotExist(t, filepath.Join(proj, ".agents", "skills", "missing-later"))

	if _, err := os.Lstat(unmanagedLink); err != nil {
		t.Fatalf("doctor --fix touched unmanaged symlink: %v", err)
	}

	if !strings.Contains(stdout+stderr, "ars sync --fetch") {
		t.Errorf("expected ars sync --fetch hint:\n%s\n%s", stdout, stderr)
	}
}

func testNonTTYDeterminismAndRenameLint(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/orig-name.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "orig-name", map[string]string{
		testUpdateSkillMD: "---\nname: orig-name\ndescription: Skill installed under an alternate name.\n---\n\n# Orig\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitUsage, []string{redirectEnv}, "add", remoteURL)
	env.mustBin(t, "", ExitUsage, []string{redirectEnv}, "add", remoteURL, testJSONArg)

	proj := env.createProjectGitRepo(t, "ac15")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitUsage, nil, "enable")

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--name", "alt-name", "--yes")

	lintOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdLint, "alt-name", testStrictArg, testJSONArg)
	lintObj := decodeJSONObject[struct {
		Findings []struct {
			Rule     string `json:"rule"`
			Severity string `json:"severity"`
		} `json:"findings"`
	}](t, lintOut)

	foundInfo := false

	for _, f := range lintObj.Findings {
		if f.Rule == "name-mismatch" && f.Severity == "info" {
			foundInfo = true
		}
	}

	if !foundInfo {
		t.Fatalf("expected name-mismatch downgraded to info, got findings: %+v", lintObj.Findings)
	}

	// Invalid identifier syntax in frontmatter still fails lint --strict.
	badNameDir := filepath.Join(env.rootDir, "bad-ident")
	writeE2ESkillDir(t, badNameDir, "Bad_Name!", "Invalid identifier syntax.", "")
	env.mustBin(t, "", ExitOK, nil, "add", badNameDir, "--name", "valid-dir")
	env.mustBin(t, "", ExitFindings, nil, testCmdLint, "valid-dir", testStrictArg)
}

func testLinkSafetyAndDryRunZeroMutation(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	extDir := filepath.Join(env.rootDir, "external-work", "linked-skill")
	writeE2ESkillDir(t, extDir, "linked-skill", "External linked skill.", "")

	env.mustBin(t, "", ExitOK, nil, "link", extDir)
	env.mustBin(t, "", ExitOK, nil, "remove", "linked-skill", "--force")
	assertPathNotExist(t, library.SkillStorePath(env.arsHome, "linked-skill"))

	if _, err := os.Stat(filepath.Join(extDir, testUpdateSkillMD)); err != nil {
		t.Fatalf("external linked directory was deleted on remove: %v", err)
	}

	// Also verify restore --force over a linked skill leaves external dir untouched.
	env.addLocalSkill(t, "linked-skill", "Backed up local version.", "# Backed up\n")
	env.mustBin(t, "", ExitOK, nil, "link", extDir, "--name", "linked-skill", "--force")
	env.mustBin(t, "", ExitOK, nil, testCmdRestore, "linked-skill", "--force")

	extContent := readE2EFile(t, filepath.Join(extDir, testUpdateSkillMD))
	if !strings.Contains(extContent, "External linked skill.") || strings.Contains(extContent, "Backed up local version.") {
		t.Fatalf("external linked directory content was modified by restore --force:\n%s", extContent)
	}

	proj := env.createProjectGitRepo(t, "ac16")
	beforeHome := snapshotDirTree(t, env.arsHome)
	beforeProj := snapshotDirTree(t, proj)

	env.mustBin(t, proj, ExitOK, nil, testCmdInit, testFlagDryRun)
	env.mustBin(t, "", ExitOK, nil, "new", "dry-skill", "--description", "Dry run test.", testFlagDryRun)

	if afterHome := snapshotDirTree(t, env.arsHome); !maps.Equal(beforeHome, afterHome) {
		t.Fatalf("--dry-run mutated ~/.ars:\nbefore=%v\nafter=%v", beforeHome, afterHome)
	}

	if afterProj := snapshotDirTree(t, proj); !maps.Equal(beforeProj, afterProj) {
		t.Fatalf("--dry-run mutated project directory:\nbefore=%v\nafter=%v", beforeProj, afterProj)
	}
}

func testSecurityAndInertContent(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	pwnedMarker := filepath.Join(env.rootDir, "pwned")

	badSources := []string{
		"--upload-pack=touch " + pwnedMarker,
		"git@-oProxyCommand=id:org/repo.git",
		"http://example.com/org/repo.git",
		"ext::sh -c id",
	}

	for _, src := range badSources {
		env.mustBin(t, "", ExitUsage, nil, "add", src, "--yes")
	}

	assertPathNotExist(t, pwnedMarker)

	// Path traversal in --subpath rejected with exit 2.
	env.mustBin(t, "", ExitUsage, nil, "add", "https://example.com/org/repo.git", "--subpath", "../escape", "--yes")

	// Untrusted local skill with an escaping symlink is rejected.
	evilDir := filepath.Join(env.rootDir, "evil-skill")
	writeE2ESkillDir(t, evilDir, "evil-skill", "Contains escaping symlink.", "")

	outsideFile := filepath.Join(env.rootDir, "outside-secret.txt")
	writeE2EFile(t, outsideFile, "outside")

	if err := os.Symlink(outsideFile, filepath.Join(evilDir, "escape.txt")); err != nil {
		t.Fatalf("create escaping symlink: %v", err)
	}

	env.mustBin(t, "", ExitRuntime, nil, "add", evilDir)

	// Untrusted ars.json with file:// transport or ../ subpath is rejected by sync --fetch.
	proj := env.createProjectGitRepo(t, "ac17")
	writeE2EFile(t, filepath.Join(proj, "ars.json"), `{
  "schemaVersion": 1,
  "targets": [".agents/skills"],
  "enabled": ["evil"],
  "sources": { "evil": { "source": "file:///tmp/repo" } }
}`)
	env.mustBin(t, proj, ExitUsage, nil, testCmdSync, "--fetch", "--yes")

	writeE2EFile(t, filepath.Join(proj, "ars.json"), `{
  "schemaVersion": 1,
  "targets": [".agents/skills"],
  "enabled": ["evil"],
  "sources": { "evil": { "source": "https://example.com/org/repo.git", "subpath": "../escape" } }
}`)
	env.mustBin(t, proj, ExitUsage, nil, testCmdSync, "--fetch", "--yes")
}

func testRuntimeFailureExitCode(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)

	cfgPath := library.ConfigFilePath(env.arsHome)
	writeE2EFile(t, cfgPath, "{not valid json")

	_, corruptErr := env.mustBin(t, "", ExitRuntime, nil, testCmdConfig, testSubList)
	if !strings.Contains(corruptErr, cfgPath) {
		t.Errorf("corrupt JSON error should name config path %s:\n%s", cfgPath, corruptErr)
	}

	writeE2EFile(t, cfgPath, `{"schemaVersion": 99}`)

	_, stderr := env.mustBin(t, "", ExitRuntime, nil, testCmdConfig, testSubList)
	if !strings.Contains(stderr, cfgPath) || !strings.Contains(stderr, "99") || !strings.Contains(stderr, "1") {
		t.Errorf("schemaVersion error should name path, found version 99, and max version 1:\n%s", stderr)
	}

	// Active ~/.ars/.lock held past 5s timeout -> exit 1 naming lock path and holder metadata.
	if err := os.Remove(cfgPath); err != nil {
		t.Fatalf("remove bad config.json: %v", err)
	}

	lockPath := library.LockPath(env.arsHome)

	holder, err := fsx.AcquireLock(t.Context(), lockPath, "add", time.Second)
	if err != nil {
		t.Fatalf("acquire test lock: %v", err)
	}

	t.Cleanup(func() { _ = holder.Unlock() })

	_, lockErr := env.mustBin(t, "", ExitRuntime, nil, "new", "blocked-skill", "--description", "Blocked by lock.")
	if !strings.Contains(lockErr, lockPath) || !strings.Contains(lockErr, "cmd=add") || !strings.Contains(lockErr, "pid=") || !strings.Contains(lockErr, "pid alive") {
		t.Errorf("lock timeout stderr missing path, holder metadata, or pid liveness:\n%s", lockErr)
	}
}

func TestSafetyInvariantsMultiCommandWorkflow(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/flow-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "flow-skill", map[string]string{
		testUpdateSkillMD: "---\nname: flow-skill\ndescription: End-to-end workflow skill.\n---\n\n# Flow\n\nV1.\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	proj := env.createProjectGitRepo(t, "workflow")
	env.mustBin(t, "", ExitOK, nil, testFlagCwd, proj, testCmdInit)

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")
	env.mustBin(t, "", ExitOK, nil, "-C", proj, "enable", "flow-skill")

	statusOut, _ := env.mustBin(t, "", ExitOK, []string{"NO_COLOR=1"}, "-C", proj, testCmdStatus, testJSONArg)
	assertNoANSI(t, statusOut)

	humanStatusOut, _ := env.mustBin(t, "", ExitOK, []string{"NO_COLOR=1"}, "-C", proj, testCmdStatus)
	assertNoANSI(t, humanStatusOut)

	env.mustBin(t, "", ExitOK, []string{"ARS_EDITOR=true"}, "edit", "flow-skill", testFlagDryRun)
	writeE2EFile(
		t,
		filepath.Join(proj, ".agents", "skills", "flow-skill", testUpdateSkillMD),
		"---\nname: flow-skill\ndescription: End-to-end workflow skill.\n---\n\n# Flow\n\nEdited.\n",
	)

	writeE2ESkillDir(t, workRepo, "flow-skill", "End-to-end workflow skill v2.", "# Flow\n\nV2.\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v2")
	runE2EGit(t, workRepo, "push", "origin", "main")

	storeSkillMD := filepath.Join(library.SkillStorePath(env.arsHome, "flow-skill"), testUpdateSkillMD)

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "flow-skill", "--force")

	if !strings.Contains(readE2EFile(t, storeSkillMD), "V2.") {
		t.Fatalf("update --force did not install V2")
	}

	env.mustBin(t, "", ExitOK, nil, testCmdRestore, "flow-skill", "--force")

	if !strings.Contains(readE2EFile(t, storeSkillMD), "Edited.") {
		t.Fatalf("restore --force did not recover pre-update Edited version")
	}

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "-C", proj, testCmdSync, "--apply", "--yes")
	assertSymlinkTarget(t, filepath.Join(proj, ".agents", "skills", "flow-skill"), library.SkillStorePath(env.arsHome, "flow-skill"))

	env.mustBin(t, "", ExitOK, nil, "-C", proj, testCmdDoctor, "--fix")
	env.mustBin(t, "", ExitOK, nil, "remove", "flow-skill", "--force")
	assertPathNotExist(t, library.SkillStorePath(env.arsHome, "flow-skill"))
}

// assertNoiseCleanInListAndStatus confirms OS/editor noise files do not mark a
// skill as locally edited in list --edited or status --json.
func assertNoiseCleanInListAndStatus(t *testing.T, env *e2eEnv, projDir, skillName string) {
	t.Helper()

	listRaw, _ := env.mustBin(t, projDir, ExitOK, nil, testSubList, "--edited", testJSONArg)
	if strings.Contains(listRaw, skillName) {
		t.Fatalf("noise files marked %s edited in list --edited:\n%s", skillName, listRaw)
	}

	statusRaw, _ := env.mustBin(t, projDir, ExitOK, nil, testCmdStatus, testJSONArg)
	statusObj := decodeJSONObject[struct {
		Drift struct {
			LocallyEdited []string `json:"locallyEdited"`
		} `json:"drift"`
	}](t, statusRaw)

	if len(statusObj.Drift.LocallyEdited) != 0 {
		t.Fatalf("noise files marked skills edited in status --json: %v", statusObj.Drift.LocallyEdited)
	}
}

// assertAC11StatusJSON validates the full status --json schema and values.
func assertAC11StatusJSON(t *testing.T, rawJSON, proj string) {
	t.Helper()

	statusObj := decodeJSONObject[struct {
		ProjectRoot  string `json:"projectRoot"`
		ManifestPath string `json:"manifestPath"`
		Targets      []struct {
			Path      string `json:"path"`
			Managed   int    `json:"managed"`
			Unmanaged int    `json:"unmanaged"`
		} `json:"targets"`
		Profiles []struct {
			Name    string   `json:"name"`
			Drifted bool     `json:"drifted"`
			Added   []string `json:"added"`
			Removed []string `json:"removed"`
		} `json:"profiles"`
		ActiveCount int `json:"activeCount"`
		MutedCount  int `json:"mutedCount"`
		Budget      struct {
			MetadataTokens    int  `json:"metadataTokens"`
			MaxMetadataTokens int  `json:"maxMetadataTokens"`
			Exceeded          bool `json:"exceeded"`
		} `json:"budget"`
		Drift struct {
			InSync          bool     `json:"inSync"`
			GitHygieneStale bool     `json:"gitHygieneStale"`
			MissingSymlinks []string `json:"missingSymlinks"`
			StaleSymlinks   []string `json:"staleSymlinks"`
			Conflicts       []string `json:"conflicts"`
			MissingStore    []string `json:"missingStore"`
			LocallyEdited   []string `json:"locallyEdited"`
		} `json:"drift"`
		NextAction string `json:"nextAction"`
	}](t, rawJSON)

	checks := []bool{
		strings.HasSuffix(filepath.Clean(statusObj.ProjectRoot), filepath.Base(proj)),
		strings.HasSuffix(statusObj.ManifestPath, "ars.json"),
		len(statusObj.Targets) == 1 && statusObj.Targets[0].Path == testTargetAgents,
		len(statusObj.Profiles) == 1 && statusObj.Profiles[0].Name == testProfileCore,
		statusObj.ActiveCount == 1,
		statusObj.MutedCount == 1,
		statusObj.Budget.MetadataTokens > 0,
		statusObj.Budget.MaxMetadataTokens > 0,
		!statusObj.Drift.InSync,
		len(statusObj.Drift.MissingSymlinks) == 1,
		strings.Contains(statusObj.NextAction, "ars sync"),
	}

	for i, ok := range checks {
		if !ok {
			t.Fatalf("status --json check #%d failed: %+v", i, statusObj)
		}
	}
}
