package cli

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

func TestAcceptance(t *testing.T) {
	t.Parallel()

	t.Run("AC-01", testAC01Enable)
	t.Run("AC-02", testAC02DisableAndRestore)
	t.Run("AC-03", testAC03ProfileMuteAndCleanUnmute)
	t.Run("AC-04", testAC04FreshCloneSyncFetch)
	t.Run("AC-05", testAC05UpdateGuardAndForceBackup)
	t.Run("AC-06", testAC06ConflictSafety)
	t.Run("AC-07", testAC07ReferencedRemoval)
	t.Run("AC-08", testAC08IdempotentSync)
	t.Run("AC-09", testAC09BudgetThresholdAndStrict)
	t.Run("AC-10", testAC10EditOnceSeeEverywhereAndNoiseFilter)
	t.Run("AC-11", testAC11StatusCheckAndJSONPurity)
	t.Run("AC-12", testAC12OneStepOnboarding)
	t.Run("AC-13", testAC13BackupRestoreAndPreview)
	t.Run("AC-14", testAC14SafeDoctorFix)
	t.Run("AC-15", testAC15NonTTYDeterminismAndRenameLint)
	t.Run("AC-16", testAC16LinkSafetyAndDryRunZeroMutation)
	t.Run("AC-17", testAC17SecurityAndInertContent)
	t.Run("AC-18", testAC18RuntimeFailureExitCode)
	t.Run("AC-19", testAC19ConfigAndCompletion)
	t.Run("AC-20", testAC20ImportConflictModesAndGitTrackedGuard)
	t.Run("AC-21", testAC21PinnedUpdateUnpinAndDiffPreview)
	t.Run("AC-22", testAC22SyncPruneAndRefreshSnapshots)
	t.Run("AC-23", testAC23ProfileFromProjectAndListFilters)
	t.Run("AC-24", testAC24ProjectsErrorEnvelopeAndBackupIsolation)
	t.Run("AC-25", testAC25AtomicityPermissionsAndForwardCompat)
	t.Run("AC-26", testAC26AutoUndoBackupsAndPruneGuard)
	t.Run("AC-27", testAC27DailyQOLErgonomics)
	t.Run("AC-28", testAC28WorktreeHygieneAndTFIDFOverlap)
	t.Run("AC-29", testAC29SignalAndLockDrift)
	t.Run("AC-30", testAC30ExecGateRemoveEditedAndInitAdopt)
	t.Run("AC-31", testAC31MinimalFrictionUXAndStdin)
	t.Run("AC-32", testAC32DynamicCompletionAndEditorPrecedence)
	t.Run("AC-33", testAC33SkillsShInstallAndFind)
	t.Run("AC-34", testAC34LinkForceMonorepoUpdateAndSchemelessGuard)
	t.Run("AC-35", testAC35SyncApplyAllProjectsAndWarnings)
	t.Run("AC-36", testAC36InspectionAndCIErgonomics)
}

func testAC01Enable(t *testing.T) {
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
	for _, want := range []string{".agents/skills/pr-review", ".claude/skills/pr-review"} {
		if !strings.Contains(exclude, want) {
			t.Errorf("git info/exclude missing %q:\n%s", want, exclude)
		}
	}
}

func testAC02DisableAndRestore(t *testing.T) {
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
	if _, err := os.Stat(filepath.Join(storePath, "SKILL.md")); err != nil {
		t.Fatalf("store copy missing after disable: %v", err)
	}

	env.mustBin(t, proj, ExitOK, nil, "enable", "pr-review")
	assertSymlinkTarget(t, linkPath, storePath)
}

func testAC03ProfileMuteAndCleanUnmute(t *testing.T) {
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

	// Unmute via enable removes from disabled without redundantly adding to enabled.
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

func testAC04FreshCloneSyncFetch(t *testing.T) {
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

	if entry.Subpath != "skills/review" || entry.OriginalName != "review" {
		t.Fatalf("lock entry = %+v, want subpath=skills/review originalName=review", entry)
	}
}

func testAC05UpdateGuardAndForceBackup(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/guard-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "guard-skill", map[string]string{
		testUpdateSkillMD: "---\nname: guard-skill\ndescription: Version one.\n---\n\n# Guard\n\nV1.\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	// Make a local edit in the store.
	storeSkillMD := filepath.Join(library.SkillStorePath(env.arsHome, "guard-skill"), "SKILL.md")
	writeE2ESkillDir(t, library.SkillStorePath(env.arsHome, "guard-skill"), "guard-skill", "Locally edited.", "# Guard\n\nLocal edit.\n")

	// Push upstream v2.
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

	// Update with --force backs up local edit + lock-entry.json before overwriting.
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
			lockEntryPath := filepath.Join(backupsRoot, entry.Name(), "lock-entry.json")
			if _, statErr := os.Stat(lockEntryPath); statErr != nil {
				t.Fatalf("expected versioned lock-entry.json in backup %s: %v", entry.Name(), statErr)
			}

			foundBackup = true
		}
	}

	if !foundBackup {
		t.Fatalf("no guard-skill backup found under %s (entries=%v)", backupsRoot, entries)
	}
}

func testAC06ConflictSafety(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	proj := env.createProjectGitRepo(t, "ac06")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--targets", ".agents/skills,.claude/skills")

	realDir := filepath.Join(proj, ".agents", "skills", "pr-review")
	writeE2EFile(t, filepath.Join(realDir, "SKILL.md"), "handwritten local file\n")

	stdout, stderr := env.mustBin(t, proj, ExitFindings, nil, "enable", "pr-review")
	combined := stdout + "\n" + stderr

	if !strings.Contains(combined, "ars import") {
		t.Errorf("expected ars import remedy hint:\n%s", combined)
	}

	if got := readE2EFile(t, filepath.Join(realDir, "SKILL.md")); got != "handwritten local file\n" {
		t.Fatalf("real directory was modified: %q", got)
	}

	// Other configured target still gets linked.
	assertSymlinkTarget(t, filepath.Join(proj, ".claude", "skills", "pr-review"), library.SkillStorePath(env.arsHome, "pr-review"))
}

func testAC07ReferencedRemoval(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	proj := env.createProjectGitRepo(t, "ac07")

	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "pr-review")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--profile", testProfileCore)

	_, stderr := env.mustBin(t, "", ExitFindings, nil, "remove", "pr-review")
	if !strings.Contains(stderr, filepath.Base(proj)) {
		t.Errorf("remove refusal should name project %s:\n%s", proj, stderr)
	}

	_, stderr = env.mustBin(t, "", ExitFindings, nil, "profile", "delete", testProfileCore)
	if !strings.Contains(stderr, filepath.Base(proj)) {
		t.Errorf("profile delete refusal should name project %s:\n%s", proj, stderr)
	}

	env.mustBin(t, "", ExitOK, nil, "remove", "pr-review", "--force")
	assertPathNotExist(t, library.SkillStorePath(env.arsHome, "pr-review"))

	env.mustBin(t, "", ExitOK, nil, "profile", "delete", testProfileCore, "--force")
}

func testAC08IdempotentSync(t *testing.T) {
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

func testAC09BudgetThresholdAndStrict(t *testing.T) {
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

	if !strings.Contains(stdout+stderr, "[") {
		t.Errorf("budget output missing ASCII progress bar:\n%s\n%s", stdout, stderr)
	}

	env.mustBin(t, proj, ExitFindings, nil, testCmdBudget, testMaxArg, "20", testStrictArg)
}

func testAC10EditOnceSeeEverywhereAndNoiseFilter(t *testing.T) {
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

	// OS/runtime noise must NOT trigger locallyEdited.
	storePath := library.SkillStorePath(env.arsHome, "shared-skill")
	writeE2EFile(t, filepath.Join(storePath, ".DS_Store"), "noise")
	writeE2EFile(t, filepath.Join(storePath, "__pycache__", "mod.pyc"), "noise")

	showRaw, _ := env.mustBin(t, projA, ExitOK, nil, "show", "shared-skill", testJSONArg)
	if strings.Contains(showRaw, `"locallyEdited":true`) {
		t.Fatalf("noise files triggered locallyEdited:\n%s", showRaw)
	}

	// Edit via project A's target path; verify project B and store see it immediately.
	targetA := filepath.Join(projA, ".agents", "skills", "shared-skill", "SKILL.md")
	writeE2EFile(t, targetA, "---\nname: shared-skill\ndescription: Shared git skill.\n---\n\n# Shared\n\nEdited via A.\n")

	targetB := filepath.Join(projB, ".agents", "skills", "shared-skill", "SKILL.md")
	if !strings.Contains(readE2EFile(t, targetB), "Edited via A.") {
		t.Fatalf("edit in project A not visible in project B")
	}

	showEdited, _ := env.mustBin(t, projB, ExitOK, nil, "show", "shared-skill", testJSONArg)
	if !strings.Contains(showEdited, `"locallyEdited":true`) {
		t.Fatalf("expected locallyEdited:true in show --json:\n%s", showEdited)
	}

	listEdited, _ := env.mustBin(t, projB, ExitOK, nil, testSubList, "--edited", testJSONArg)
	if !strings.Contains(listEdited, "shared-skill") {
		t.Fatalf("expected shared-skill in list --edited:\n%s", listEdited)
	}
}

func testAC11StatusCheckAndJSONPurity(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	proj := env.createProjectGitRepo(t, "ac11")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "pr-review")

	// Introduce drift by removing the managed symlink.
	if err := os.Remove(filepath.Join(proj, ".agents", "skills", "pr-review")); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}

	stdout, _ := env.mustBin(t, proj, ExitOK, nil, testCmdStatus, testJSONArg)
	assertNoANSI(t, stdout)

	if strings.Contains(stdout, ":null") {
		t.Errorf("status --json serialized null instead of empty arrays:\n%s", stdout)
	}

	_ = decodeJSONObject[map[string]any](t, stdout)

	humanOut, _ := env.mustBin(t, proj, ExitOK, nil, testCmdStatus)
	if !strings.Contains(humanOut, "ars sync") {
		t.Errorf("human status missing ars sync hint:\n%s", humanOut)
	}

	env.mustBin(t, proj, ExitFindings, nil, testCmdStatus, "--check")
}

func testAC12OneStepOnboarding(t *testing.T) {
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

func testAC13BackupRestoreAndPreview(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/restore-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "restore-skill", map[string]string{
		testUpdateSkillMD: "---\nname: restore-skill\ndescription: Version 1.\n---\n\n# Restore\n\nBody V1.\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	proj := env.createProjectGitRepo(t, "ac13")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "restore-skill")

	writeE2ESkillDir(t, workRepo, "restore-skill", "Version 2.", "# Restore\n\nBody V2.\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v2")
	runE2EGit(t, workRepo, "push", "origin", "main")

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "restore-skill")

	storeMD := filepath.Join(library.SkillStorePath(env.arsHome, "restore-skill"), "SKILL.md")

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

	if !strings.Contains(stdout+stderr, "1") {
		t.Errorf("restore --force should report affected project count:\n%s\n%s", stdout, stderr)
	}

	// Verify a pre-restore backup was saved.
	backupsOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "restore-skill", testJSONArg)
	if !strings.Contains(backupsOut, "pre-restore") {
		t.Errorf("expected pre-restore backup in backups list:\n%s", backupsOut)
	}
}

func testAC14SafeDoctorFix(t *testing.T) {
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

	// Delete the skill from the store so the managed symlink becomes dangling.
	env.mustBin(t, "", ExitOK, nil, "remove", "missing-later", "--force")

	// Also add an unmanaged dangling symlink in the target directory.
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

func testAC15NonTTYDeterminismAndRenameLint(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/orig-name.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "orig-name", map[string]string{
		testUpdateSkillMD: "---\nname: orig-name\ndescription: Skill installed under an alternate name.\n---\n\n# Orig\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	// Non-TTY remote add without --yes exits 2 without prompting.
	env.mustBin(t, "", ExitUsage, []string{redirectEnv}, "add", remoteURL)

	// Non-TTY enable with no args exits 2.
	proj := env.createProjectGitRepo(t, "ac15")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitUsage, nil, "enable")

	// Install with --name alt-name -> name-mismatch is info, passes lint --strict.
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--name", "alt-name", "--yes")

	lintOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdLint, "alt-name", testStrictArg, testJSONArg)
	if !strings.Contains(lintOut, `"severity":"info"`) {
		t.Errorf("expected name-mismatch downgraded to info:\n%s", lintOut)
	}
}

func testAC16LinkSafetyAndDryRunZeroMutation(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	extDir := filepath.Join(env.rootDir, "external-work", "linked-skill")
	writeE2ESkillDir(t, extDir, "linked-skill", "External linked skill.", "")

	env.mustBin(t, "", ExitOK, nil, "link", extDir)
	env.mustBin(t, "", ExitOK, nil, "remove", "linked-skill", "--force")

	assertPathNotExist(t, library.SkillStorePath(env.arsHome, "linked-skill"))

	if _, err := os.Stat(filepath.Join(extDir, "SKILL.md")); err != nil {
		t.Fatalf("external linked directory was deleted or modified: %v", err)
	}

	// Dry-run zero-mutation check across ~/.ars and project dir.
	proj := env.createProjectGitRepo(t, "ac16")
	beforeHome := snapshotDirTree(t, env.arsHome)
	beforeProj := snapshotDirTree(t, proj)

	env.mustBin(t, proj, ExitOK, nil, testCmdInit, testFlagDryRun)
	env.mustBin(t, "", ExitOK, nil, "new", "dry-skill", "--description", "Dry run test.", testFlagDryRun)

	if !maps.Equal(beforeHome, snapshotDirTree(t, env.arsHome)) {
		t.Fatalf("--dry-run mutated ~/.ars")
	}

	if !maps.Equal(beforeProj, snapshotDirTree(t, proj)) {
		t.Fatalf("--dry-run mutated project directory")
	}
}

func testAC17SecurityAndInertContent(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)

	badSources := []string{
		"--upload-pack=touch /tmp/pwned",
		"git@-oProxyCommand=id:org/repo.git",
		"http://example.com/org/repo.git",
		"ext::sh -c id",
	}

	for _, src := range badSources {
		_, _, code := env.runBin(t, "", "", nil, "add", src, "--yes")
		if code == ExitOK {
			t.Errorf("expected untrusted source %q to be rejected, got exit 0", src)
		}
	}

	// Untrusted local skill with an escaping symlink is rejected.
	evilDir := filepath.Join(env.rootDir, "evil-skill")
	writeE2ESkillDir(t, evilDir, "evil-skill", "Contains escaping symlink.", "")

	if err := os.Symlink("/etc/hosts", filepath.Join(evilDir, "escape.txt")); err != nil {
		t.Fatalf("create escaping symlink: %v", err)
	}

	if _, _, code := env.runBin(t, "", "", nil, "add", evilDir); code == ExitOK {
		t.Fatalf("expected skill with escaping symlink to be rejected")
	}

	// Untrusted ars.json with file:// transport is rejected by sync --fetch.
	proj := env.createProjectGitRepo(t, "ac17")
	writeE2EFile(t, filepath.Join(proj, "ars.json"), `{
  "schemaVersion": 1,
  "targets": [".agents/skills"],
  "enabled": ["evil"],
  "sources": { "evil": { "source": "file:///tmp/repo" } }
}`)

	if _, _, code := env.runBin(t, proj, "", nil, testCmdSync, "--fetch", "--yes"); code == ExitOK {
		t.Fatalf("expected file:// source in ars.json to be rejected")
	}
}

func testAC18RuntimeFailureExitCode(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)

	// Corrupt JSON -> exit 1.
	cfgPath := library.ConfigFilePath(env.arsHome)
	writeE2EFile(t, cfgPath, "{not valid json")
	env.mustBin(t, "", ExitRuntime, nil, testCmdConfig, testSubList)

	// Unsupported newer schemaVersion -> exit 1 naming file path and versions.
	writeE2EFile(t, cfgPath, `{"schemaVersion": 99}`)

	_, stderr := env.mustBin(t, "", ExitRuntime, nil, testCmdConfig, testSubList)
	if !strings.Contains(stderr, cfgPath) || !strings.Contains(stderr, "99") {
		t.Errorf("schemaVersion error should name path and version:\n%s", stderr)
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

	// add -> enable -> status (via -C from outside project).
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")
	env.mustBin(t, "", ExitOK, nil, "-C", proj, "enable", "flow-skill")

	statusOut, _ := env.mustBin(t, "", ExitOK, []string{"NO_COLOR=1"}, "-C", proj, testCmdStatus, testJSONArg)
	assertNoANSI(t, statusOut)

	// edit --dry-run verifies editor resolution in non-TTY, and editing through
	// the project target symlink updates the store directly (INV-6).
	env.mustBin(t, "", ExitOK, []string{"ARS_EDITOR=true"}, "edit", "flow-skill", testFlagDryRun)
	writeE2EFile(
		t,
		filepath.Join(proj, ".agents", "skills", "flow-skill", testUpdateSkillMD),
		"---\nname: flow-skill\ndescription: End-to-end workflow skill.\n---\n\n# Flow\n\nEdited.\n",
	)

	// update --force -> restore --force -> sync --apply -> doctor --fix -> remove --force.
	writeE2ESkillDir(t, workRepo, "flow-skill", "End-to-end workflow skill v2.", "# Flow\n\nV2.\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v2")
	runE2EGit(t, workRepo, "push", "origin", "main")

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "flow-skill", "--force")
	env.mustBin(t, "", ExitOK, nil, testCmdRestore, "flow-skill", "--force")
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "-C", proj, testCmdSync, "--apply", "--yes")
	env.mustBin(t, "", ExitOK, nil, "-C", proj, testCmdDoctor, "--fix")
	env.mustBin(t, "", ExitOK, nil, "remove", "flow-skill", "--force")
	assertPathNotExist(t, library.SkillStorePath(env.arsHome, "flow-skill"))
}
