package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skillssh"
)

const testCompleteProfiles = "profiles"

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

	moveOut, moveErr := env.mustBin(t, proj, ExitUsage, nil, testCmdImport, ".agents/skills", "--move")
	if strings.TrimSpace(moveOut+moveErr) == "" {
		t.Errorf("expected warning diagnostic when --move hits git-tracked skill")
	}

	assertRealDir(t, trackedDir)

	env.mustBin(t, proj, ExitOK, nil, testCmdImport, ".agents/skills", "--move", "--yes")
	assertSymlinkTarget(t, trackedDir, library.SkillStorePath(env.arsHome, "tracked-skill"))

	manifest, err := schema.LoadManifest(filepath.Join(proj, "ars.json"))
	if err != nil {
		t.Fatalf("load ars.json: %v", err)
	}

	if !slices.Contains(manifest.Enabled, "tracked-skill") {
		t.Fatalf("ars.json missing tracked-skill after --move: %v", manifest.Enabled)
	}

	conflictSrc := filepath.Join(env.rootDir, "conflict-src", "tracked-skill")
	writeE2ESkillDir(t, conflictSrc, "tracked-skill", "Conflicting different content.", "# Tracked\n\nDifferent.\n")

	storeBefore := readE2EFile(t, filepath.Join(library.SkillStorePath(env.arsHome, "tracked-skill"), testUpdateSkillMD))
	lockBefore := readE2EFile(t, library.LockFilePath(env.arsHome))

	env.mustBin(t, "", ExitFindings, nil, testCmdImport, conflictSrc, "--on-conflict", "skip")

	if readE2EFile(t, filepath.Join(library.SkillStorePath(env.arsHome, "tracked-skill"), testUpdateSkillMD)) != storeBefore ||
		readE2EFile(t, library.LockFilePath(env.arsHome)) != lockBefore {
		t.Fatalf("--on-conflict skip modified existing store or lock.json")
	}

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

	storeMD := readE2EFile(t, filepath.Join(library.SkillStorePath(env.arsHome, "tracked-skill"), testUpdateSkillMD))
	if !strings.Contains(storeMD, "Replacement content.") {
		t.Fatalf("store copy not updated after --on-conflict replace:\n%s", storeMD)
	}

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

	skipOut, skipErr := env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "pinned-skill")
	if !strings.Contains(strings.ToLower(skipOut+skipErr), "pinned") {
		t.Errorf("expected pinned skip note:\n%s\n%s", skipOut, skipErr)
	}

	storeMD := filepath.Join(library.SkillStorePath(env.arsHome, "pinned-skill"), testUpdateSkillMD)
	if !strings.Contains(readE2EFile(t, storeMD), "V1.0.0.") {
		t.Fatalf("pinned skill should not have updated")
	}

	lockBeforeDiff := readE2EFile(t, library.LockFilePath(env.arsHome))

	diffOut, _ := env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "pinned-skill", testFlagDiff, "--ref", "v1.1.0")
	if !strings.Contains(diffOut, "V1.1.0.") {
		t.Errorf("update --diff missing v1.1.0 diff:\n%s", diffOut)
	}

	if !strings.Contains(readE2EFile(t, storeMD), "V1.0.0.") {
		t.Fatalf("update --diff mutated store")
	}

	if readE2EFile(t, library.LockFilePath(env.arsHome)) != lockBeforeDiff {
		t.Fatalf("update --diff mutated lock.json")
	}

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
	remoteURL := "https://example.com/acme/ac23-a.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "ac23-a", map[string]string{
		testUpdateSkillMD: "---\nname: ac23-a\ndescription: Short A.\n---\n\n# A\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")
	env.addLocalSkill(t, "ac23-b", strings.Repeat("longer description B ", 10), "")
	env.addLocalSkill(t, "skill-unused", "Unused skill.", "")

	proj := env.createProjectGitRepo(t, "ac23")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "ac23-a", "ac23-b")

	env.mustBin(t, proj, ExitOK, nil, "profile", "create", "web", "--from-project")

	cfg, err := schema.LoadConfig(library.ConfigFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load config.json: %v", err)
	}

	if !slices.Equal(cfg.Profiles["web"], []string{"ac23-a", "ac23-b"}) {
		t.Fatalf("profiles.web = %v, want [ac23-a ac23-b]", cfg.Profiles["web"])
	}

	cfgRaw := readE2EFile(t, library.ConfigFilePath(env.arsHome))
	if strings.Contains(cfgRaw, `"tokenBudget"`) {
		t.Errorf("config.json should not materialize unconfigured defaults:\n%s", cfgRaw)
	}

	unusedOut, _ := env.mustBin(t, proj, ExitOK, nil, testSubList, "--unused", testFlagNamesOnly)
	if strings.TrimSpace(unusedOut) != "skill-unused" {
		t.Errorf("list --unused --names-only = %q, want skill-unused", unusedOut)
	}

	sortedOut, _ := env.mustBin(t, proj, ExitOK, nil, testSubList, "--sort", "tokens", testFlagNamesOnly)
	lines := strings.Fields(sortedOut)

	if len(lines) != 3 || lines[0] != "ac23-b" || lines[2] != "ac23-a" {
		t.Errorf("list --sort tokens unexpected order: %v", lines)
	}

	writeE2ESkillDir(t, library.SkillStorePath(env.arsHome, "ac23-a"), "ac23-a", "Locally modified A.", "# Modified\n")

	editedOut, _ := env.mustBin(t, proj, ExitOK, nil, testSubList, "--edited", testFlagNamesOnly)
	if strings.TrimSpace(editedOut) != "ac23-a" {
		t.Errorf("list --edited --names-only = %q, want ac23-a", editedOut)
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
		t.Errorf("projects output missing doctor --fix hint:\n%s", projOut)
	}

	assertAC24ProjectsStatus(t, env)

	env.mustBin(t, "", ExitOK, nil, "remove", "demo")

	migFile := filepath.Join(env.arsHome, "backups", "migrations", "config.20260101.json")
	writeE2EFile(t, migFile, `{"schemaVersion":0}`)

	env.mustBin(t, "", ExitOK, nil, testCmdBackups, "prune", testAllArg, "--force")

	if entries, err := os.ReadDir(library.SkillBackupsDir(env.arsHome)); err == nil && len(entries) > 0 {
		t.Fatalf("expected backups/skills/ to be empty after prune --all --force, found %d", len(entries))
	}

	if _, err := os.Stat(migFile); err != nil {
		t.Fatalf("backups/migrations/ was touched by backups prune --all: %v", err)
	}

	// Exit 2 and exit 1 under --json both emit ErrorEnvelope on stdout.
	errJSON2, _ := env.mustBin(t, "", ExitUsage, nil, "no-such-command", testJSONArg)
	if envObj := decodeJSONObject[ErrorEnvelope](t, errJSON2); envObj.Error.Code != ExitUsage {
		t.Fatalf("exit-2 error envelope code = %d, want %d", envObj.Error.Code, ExitUsage)
	}

	writeE2EFile(t, library.ConfigFilePath(env.arsHome), "{corrupt")

	errJSON1, _ := env.mustBin(t, "", ExitRuntime, nil, testCmdConfig, testSubList, testJSONArg)
	if envObj := decodeJSONObject[ErrorEnvelope](t, errJSON1); envObj.Error.Code != ExitRuntime {
		t.Fatalf("exit-1 error envelope code = %d, want %d", envObj.Error.Code, ExitRuntime)
	}
}

func testAC25AtomicityPermissionsAndForwardCompat(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	cfgPath := library.ConfigFilePath(env.arsHome)

	writeE2EFile(t, cfgPath, `{"schemaVersion":0,"futureKey":"keep-me","lint":{"futureNested":true}}`)
	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, "ignoreMode", "gitignore")

	cfgRaw := readE2EFile(t, cfgPath)
	if !strings.Contains(cfgRaw, `"futureKey"`) || !strings.Contains(cfgRaw, `"futureNested"`) ||
		strings.Contains(cfgRaw, ": null") || strings.Contains(cfgRaw, ":null") {
		t.Errorf("unknown keys lost or null serialized on config update:\n%s", cfgRaw)
	}

	assertUnixFileMode(t, cfgPath, 0o600)

	migEntries, err := os.ReadDir(filepath.Join(env.arsHome, "backups", "migrations"))
	if err != nil || len(migEntries) == 0 {
		t.Fatalf("expected migration backup under backups/migrations/, err=%v entries=%v", err, migEntries)
	}

	// Verify unknown-key and mode preservation + non-null arrays on <repo>/ars.json.
	env.addLocalSkill(t, "compat-skill", "Compat test.", "")
	proj := env.createProjectGitRepo(t, "ac25")
	manifestPath := filepath.Join(proj, "ars.json")
	writeE2EFile(t, manifestPath, `{"schemaVersion":1,"targets":[".agents/skills"],"enabled":[],"futureProjKey":"stay"}`)

	if os.PathSeparator == '/' {
		if err := os.Chmod(manifestPath, 0o644); err != nil { //nolint:gosec // verifying mode preservation on project manifest
			t.Fatalf("chmod ars.json: %v", err)
		}
	}

	env.mustBin(t, proj, ExitOK, nil, "enable", "compat-skill")

	manifestRaw := readE2EFile(t, manifestPath)
	if !strings.Contains(manifestRaw, `"futureProjKey"`) || strings.Contains(manifestRaw, ": null") || strings.Contains(manifestRaw, ":null") {
		t.Errorf("ars.json lost unknown key or serialized null:\n%s", manifestRaw)
	}

	assertUnixFileMode(t, manifestPath, 0o644)
	assertUnixFileMode(t, library.LockFilePath(env.arsHome), 0o600)
	assertUnixFileMode(t, filepath.Join(env.arsHome, "projects.json"), 0o600)
}

func testAC26AutoUndoBackupsAndPruneGuard(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.mustBin(t, "", ExitOK, nil, "new", "authored-demo", "--description", "Authored skill.")
	env.mustBin(t, "", ExitOK, nil, "remove", "authored-demo")

	entries, err := os.ReadDir(library.SkillBackupsDir(env.arsHome))
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected backup dir after remove of authored skill: err=%v entries=%v", err, entries)
	}

	meta := decodeJSONObject[struct {
		SchemaVersion int    `json:"schemaVersion"`
		Reason        string `json:"reason"`
	}](t, readE2EFile(t, filepath.Join(library.SkillBackupsDir(env.arsHome), entries[0].Name(), "lock-entry.json")))

	if meta.SchemaVersion != 1 || meta.Reason == "" {
		t.Fatalf("unexpected backup lock-entry.json: %+v", meta)
	}

	// Non-TTY backups prune --all without --yes/--force exits 2 and deletes nothing.
	env.mustBin(t, "", ExitUsage, nil, testCmdBackups, "prune", testAllArg)

	if stillThere, readErr := os.ReadDir(library.SkillBackupsDir(env.arsHome)); readErr != nil || len(stillThere) != len(entries) {
		t.Fatalf("non-TTY prune --all modified backups/skills/: err=%v got=%d want=%d", readErr, len(stillThere), len(entries))
	}

	// Restore brings back the deleted authored skill.
	env.mustBin(t, "", ExitOK, nil, testCmdRestore, "authored-demo", "--force")

	if _, statErr := os.Stat(filepath.Join(library.SkillStorePath(env.arsHome, "authored-demo"), testUpdateSkillMD)); statErr != nil {
		t.Fatalf("restore did not bring back authored-demo: %v", statErr)
	}

	// backups prune --all --yes empties backups/skills/.
	env.mustBin(t, "", ExitOK, nil, testCmdBackups, "prune", testAllArg, "--yes")

	if after, readErr := os.ReadDir(library.SkillBackupsDir(env.arsHome)); readErr == nil && len(after) > 0 {
		t.Fatalf("backups/skills/ not emptied by prune --all --yes: %d entries remain", len(after))
	}
}

func testAC27DailyQOLErgonomics(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://github.com/acme/e2e-skills.git"

	bareRepo, _ := env.createBareRepoWithFiles(t, "acme-skills", map[string]string{
		"pr-review/SKILL.md":         "---\nname: pr-review\ndescription: Review PRs.\n---\n\n# PR Review\n",
		"pr-review/scripts/check.sh": "#!/bin/sh\necho ok\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", "https://github.com/acme/e2e-skills/tree/main/pr-review", "--yes")

	lf, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json: %v", err)
	}

	if lf.Skills["pr-review"].Subpath != "pr-review" || lf.Skills["pr-review"].Pinned {
		t.Fatalf("web tree URL entry = %+v, want subpath=pr-review pinned=false", lf.Skills["pr-review"])
	}

	assertAC27GitLintFixSkipped(t, env)
	assertAC27NewEditAndLintFix(t, env)

	assertAC27IgnoreRulesPruning(t, env)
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

	excludePath := filepath.Join(mainRepo, ".git", "info", "exclude")
	if !strings.Contains(readE2EFile(t, excludePath), ".agents/skills/dup-one") {
		t.Errorf("worktree enable did not update info/exclude")
	}

	env.mustBin(t, wtDir, ExitOK, nil, testCmdConfig, testProjectArg, testSubSet, "ignoreMode", "gitignore")

	if strings.Contains(readE2EFile(t, excludePath), ".agents/skills/dup-one") {
		t.Errorf("switching ignoreMode to gitignore left old info/exclude block")
	}

	if !strings.Contains(readE2EFile(t, filepath.Join(wtDir, ".gitignore")), ".agents/skills/dup-one") {
		t.Errorf("switching ignoreMode to gitignore did not write .gitignore")
	}

	lintOut, _ := env.mustBin(t, wtDir, ExitFindings, nil, testCmdLint, testStrictArg, testJSONArg)
	if !strings.Contains(lintOut, "overlapping-trigger") {
		t.Errorf("expected overlapping-trigger finding:\n%s", lintOut)
	}
}

func testAC29SignalAndLockDrift(t *testing.T) {
	t.Parallel()

	// 1. SIGINT during staging exits 130 with lock released and zero residue.
	assertAC29SIGINT(t)

	// 2. Concurrent lock.json drift aborts with exit 3 preserving store and lock.json.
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

	lfRef := testBranchMain

	const concurrentCommit = "1111111111111111111111111111111111111111"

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
			e.Commit = concurrentCommit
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

	storeMD := readE2EFile(t, filepath.Join(library.SkillStorePath(env.arsHome, "ac29-skill"), testUpdateSkillMD))
	if !strings.Contains(storeMD, "# V1") {
		t.Fatalf("store was overwritten on lock drift:\n%s", storeMD)
	}

	reloaded, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("reload lock.json after drift: %v", err)
	}

	if reloaded.Skills["ac29-skill"].Commit != concurrentCommit {
		t.Fatalf("lock.json commit clobbered: got %q, want %q", reloaded.Skills["ac29-skill"].Commit, concurrentCommit)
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

	execFile := filepath.Join(workRepo, "scripts", "run.sh")
	writeE2EFile(t, execFile, "#!/bin/sh\necho hi\n")

	if err := os.Chmod(execFile, 0o755); err != nil { //nolint:gosec // intentional 0755 for exec-gate test
		t.Fatalf("chmod 0755: %v", err)
	}

	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "add exec script")
	runE2EGit(t, workRepo, "push", "origin", "main")

	_, stderr := env.mustBin(t, "", ExitUsage, []string{redirectEnv}, "update", "exec-skill")
	if !strings.Contains(stderr, "scripts/run.sh") {
		t.Errorf("exec gate stderr should list scripts/run.sh:\n%s", stderr)
	}

	assertPathNotExist(t, filepath.Join(library.SkillStorePath(env.arsHome, "exec-skill"), "scripts", "run.sh"))

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "exec-skill", "--yes")

	if _, statErr := os.Stat(filepath.Join(library.SkillStorePath(env.arsHome, "exec-skill"), "scripts", "run.sh")); statErr != nil {
		t.Fatalf("update --yes did not install scripts/run.sh: %v", statErr)
	}

	writeE2ESkillDir(t, library.SkillStorePath(env.arsHome, "exec-skill"), "exec-skill", "Edited locally.", "# Edited\n")
	env.mustBin(t, "", ExitOK, nil, "remove", "exec-skill")

	backupsOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "exec-skill", testJSONArg)
	if !strings.Contains(backupsOut, "remove-edited") {
		t.Errorf("expected reason remove-edited in backup:\n%s", backupsOut)
	}

	proj := env.createProjectGitRepo(t, "ac30-proj")
	tracked := filepath.Join(proj, ".agents", "skills", "adopt-me")
	writeE2ESkillDir(t, tracked, "adopt-me", "Adopt me.", "")
	runE2EGit(t, proj, "add", "-A")
	runE2EGit(t, proj, "commit", "-m", "add skill")

	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--adopt", "--yes")
	assertSymlinkTarget(t, tracked, library.SkillStorePath(env.arsHome, "adopt-me"))

	manifestBefore := readE2EFile(t, filepath.Join(proj, "ars.json"))

	env.mustBin(t, proj, ExitFindings, nil, testCmdInit, "--adopt", "--yes")

	if readE2EFile(t, filepath.Join(proj, "ars.json")) != manifestBefore {
		t.Fatalf("refused init --adopt modified existing ars.json")
	}
}

func testAC31MinimalFrictionUXAndStdin(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "pr-review", "Review pull requests.", "")
	env.addLocalSkill(t, "muted-one", "Muted profile skill.", "")
	env.addLocalSkill(t, "unused-one", "Unused skill.", "")
	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "pr-review", "muted-one")

	proj := env.createProjectGitRepo(t, "ac31")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit, "--profile", testProfileCore)
	env.mustBin(t, proj, ExitOK, nil, "disable", "muted-one")

	cfgBefore := readE2EFile(t, library.ConfigFilePath(env.arsHome))
	env.mustBin(t, proj, ExitOK, nil, testCmdConfig, testProjectArg, testSubSet, "ignoreMode", "gitignore")

	if readE2EFile(t, library.ConfigFilePath(env.arsHome)) != cfgBefore {
		t.Fatalf("config --project mutated ~/.ars/config.json")
	}

	gotMode, _ := env.mustBin(t, proj, ExitOK, nil, testCmdConfig, testProjectArg, testSubGet, "ignoreMode")
	if strings.TrimSpace(gotMode) != "gitignore" {
		t.Fatalf("project ignoreMode = %q, want gitignore", gotMode)
	}

	if !strings.Contains(readE2EFile(t, filepath.Join(proj, "ars.json")), `"gitignore"`) ||
		!strings.Contains(readE2EFile(t, filepath.Join(proj, ".gitignore")), ".agents/skills/") {
		t.Errorf("config --project set ignoreMode gitignore did not update ars.json and .gitignore")
	}

	env.mustBin(t, proj, ExitOK, nil, testCmdConfig, testProjectArg, testSubUnset, "ignoreMode")

	enOut, enErr := env.mustBin(t, proj, ExitOK, nil, "enable", "muted-one")
	combinedEn := enOut + enErr

	if !strings.Contains(combinedEn, "token") || !strings.Contains(combinedEn, "+") {
		t.Errorf("enable output missing signed token budget delta:\n%s\n%s", enOut, enErr)
	}

	env.mustBin(t, proj, ExitOK, nil, "disable", "muted-one")

	mutedOut, _ := env.mustBin(t, proj, ExitOK, nil, testSubList, "--muted", testFlagNamesOnly)
	if strings.TrimSpace(mutedOut) != "muted-one" {
		t.Errorf("list --muted = %q, want muted-one", mutedOut)
	}

	searchOut, _ := env.mustBin(t, proj, ExitOK, nil, "search", "review", testFlagNamesOnly)
	if strings.TrimSpace(searchOut) != "pr-review" {
		t.Errorf("search review = %q, want pr-review", searchOut)
	}

	assertAC31LintRuleFiltering(t, env, proj)

	if readE2EFile(t, library.ConfigFilePath(env.arsHome)) != cfgBefore {
		t.Fatalf("transient lint --rule/--ignore mutated config.json")
	}

	assertAC31StdinRemoveDryRun(t, env, proj)
}

func testAC32DynamicCompletionAndEditorPrecedence(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	env.addLocalSkill(t, "e2e-alpha", "Alpha.", "")
	env.addLocalSkill(t, "backed-up", "Will be backed up.", "")
	env.mustBin(t, "", ExitOK, nil, "remove", "backed-up")
	env.mustBin(t, "", ExitOK, nil, "profile", "create", testProfileCore, "e2e-alpha")

	proj := env.createProjectGitRepo(t, "ac32")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)

	assertAC32Completions(t, env, proj)

	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, "editor", "custom-ed")

	dryOut, _ := env.mustBin(t, "", ExitOK, []string{"EDITOR=fallback-ed"}, "edit", "e2e-alpha", testFlagDryRun)
	if !strings.Contains(dryOut, "custom-ed") {
		t.Errorf("expected config.json editor to beat $EDITOR:\n%s", dryOut)
	}

	assertAC32NoOpEdit(t, env)

	// Corrupt config.json -> __complete profiles silently exits 0 with empty output.
	writeE2EFile(t, library.ConfigFilePath(env.arsHome), "{corrupt")

	corruptOut, corruptErr := env.mustBin(t, proj, ExitOK, nil, cmdHiddenCompleteName, testCompleteProfiles)
	if corruptOut != "" || corruptErr != "" {
		t.Fatalf("__complete profiles on corrupt config should be silent: out=%q err=%q", corruptOut, corruptErr)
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

	listOut, listErr := env.mustBin(t, "", ExitOK, nil, testSubList, testQueryReact)
	if !strings.Contains(listOut+listErr, "ars find react") {
		t.Errorf("zero-match list missing ars find hint:\n%s\n%s", listOut, listErr)
	}

	var httpHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)

		switch r.URL.Query().Get("q") {
		case "fail500":
			w.WriteHeader(http.StatusInternalServerError)

			return
		case "badjson":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("{not json"))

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
	addEnv := []string{redirectEnv, skillssh.EnvBaseURL + "=" + srv.URL}

	skillsShURL := "https://skills.sh/acme/web-skills/react-best-practices"
	env.mustBin(t, "", ExitOK, addEnv, "add", skillsShURL, "--yes")

	if hits := httpHits.Load(); hits != 0 {
		t.Fatalf("ars add <skills.sh-url> made %d HTTP requests, want 0", hits)
	}

	// Conflicting --subpath / --skill / --all with 3-segment skills.sh URL exits 2.
	env.mustBin(t, "", ExitUsage, addEnv, "add", skillsShURL, "--subpath", "foo", "--yes")
	env.mustBin(t, "", ExitUsage, addEnv, "add", skillsShURL, "--skill", "other", "--yes")
	env.mustBin(t, "", ExitUsage, addEnv, "add", skillsShURL, testAllArg, "--yes")

	lf, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json: %v", err)
	}

	entry := lf.Skills["react-best-practices"]
	if entry.Source != remoteURL || entry.Subpath != "skills/react-best-practices" {
		t.Fatalf("skills.sh lock entry = %+v", entry)
	}

	findOut, _ := env.mustBin(t, "", ExitOK, apiEnv, "find", testQueryReact, testFlagOwner, "acme", testFlagUninstalled, testJSONArg)
	assertAC33FindJSON(t, findOut)

	env.mustBin(t, "", ExitUsage, apiEnv, "find", testQueryReact, testFlagLimit, "99")
	env.mustBin(t, "", ExitUsage, apiEnv, "find", testQueryReact, testFlagAdd)
	env.mustBin(t, "", ExitUsage, apiEnv, "find", testQueryReact, testFlagAdd, testJSONArg)
	env.mustBin(t, "", ExitRuntime, apiEnv, "find", "fail500")
	env.mustBin(t, "", ExitRuntime, apiEnv, "find", "badjson")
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

	otherURL := "https://example.com/acme/other-up.git"
	otherBare, _ := env.createBareRepoWithFiles(t, "other-up", map[string]string{
		testUpdateSkillMD: "---\nname: other-skill\ndescription: Other repo.\n---\n\n# Other\n",
	})

	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo, otherURL: otherBare})
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--ref", "v1.0.0", testAllArg, "--yes")
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", otherURL, "--yes")

	// Mixed-repo --ref exits 2; same-repo --ref succeeds.
	env.mustBin(t, "", ExitUsage, []string{redirectEnv}, "update", "skill-a", "other-skill", "--ref", "v1.1.0")
	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "update", "skill-a", "skill-b", "--ref", "v1.1.0")
	assertAC34MonorepoUpdated(t, env.arsHome)

	// Local skill update from sourcePath refreshes with automatic backup.
	localSrc := env.addLocalSkill(t, "local-up", "Local v1.", "# Local V1\n")
	writeE2ESkillDir(t, localSrc, "local-up", "Local v2.", "# Local V2\n")
	env.mustBin(t, "", ExitOK, nil, "update", "local-up")

	if !strings.Contains(readE2EFile(t, filepath.Join(library.SkillStorePath(env.arsHome, "local-up"), testUpdateSkillMD)), "# Local V2") {
		t.Fatalf("local skill was not refreshed from sourcePath")
	}

	localBakOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "local-up", testJSONArg)
	if !strings.Contains(localBakOut, "local-up") {
		t.Errorf("expected automatic backup for local-up update:\n%s", localBakOut)
	}

	// link --force over git skill backs up with link-replace, reports affected project count, and restores cleanly.
	proj := env.createProjectGitRepo(t, "ac34")
	env.mustBin(t, proj, ExitOK, nil, testCmdInit)
	env.mustBin(t, proj, ExitOK, nil, "enable", "skill-a")

	extDir := filepath.Join(env.rootDir, "ext-skill-a")
	writeE2ESkillDir(t, extDir, "skill-a", "Linked replacement.", "# Linked\n")

	linkOut, linkErr := env.mustBin(t, "", ExitOK, nil, "link", extDir, "--name", "skill-a", "--force")
	if !strings.Contains(strings.ToLower(linkOut+linkErr), "1 project") && !strings.Contains(strings.ToLower(linkOut+linkErr), "affected") {
		t.Errorf("link --force should report affected project count:\n%s\n%s", linkOut, linkErr)
	}

	assertSymlinkTarget(t, filepath.Join(proj, ".agents", "skills", "skill-a"), extDir)

	backupsOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdBackups, "skill-a", testJSONArg)
	if !strings.Contains(backupsOut, "link-replace") {
		t.Errorf("expected link-replace backup reason:\n%s", backupsOut)
	}

	env.mustBin(t, "", ExitOK, nil, testCmdRestore, "skill-a", "--force")

	if _, statErr := os.Stat(filepath.Join(extDir, testUpdateSkillMD)); statErr != nil {
		t.Fatalf("restore --force touched external linked dir: %v", statErr)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil || lf.Skills["skill-a"].Kind != schema.KindGit {
		t.Fatalf("expected skill-a restored as git kind, err=%v entry=%+v", err, lf.Skills["skill-a"])
	}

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

	env.mustBin(t, proj, ExitOK, []string{redirectEnv}, testCmdSync, "--apply", "--yes")
	assertSymlinkTarget(t, filepath.Join(proj, ".agents", "skills", "sync-skill"), library.SkillStorePath(env.arsHome, "sync-skill"))
	assertPathNotExist(t, staleLink)

	// Register a second existing project and a deleted project path.
	projSecond := env.createProjectGitRepo(t, "ac35-second")
	projDeleted := env.createProjectGitRepo(t, "ac35-deleted")
	env.mustBin(t, projSecond, ExitOK, nil, testCmdInit)
	env.mustBin(t, projDeleted, ExitOK, nil, testCmdInit)

	if err := os.RemoveAll(projDeleted); err != nil {
		t.Fatalf("remove deleted project: %v", err)
	}

	env.mustBin(t, "", ExitUsage, nil, "-C", proj, testCmdSync, testFlagAllProj)

	allOut, allErr := env.mustBin(t, env.rootDir, ExitOK, nil, testCmdSync, testFlagAllProj, "--prune", testJSONArg)
	allEnv := decodeJSONObject[MutatingEnvelope](t, allOut)

	assertAC35ProjectAttribution(t, allEnv.Projects, proj, projSecond, projDeleted)

	if !strings.Contains(allOut+allErr, "doctor --fix") {
		t.Errorf("expected doctor --fix hint for deleted project:\n%s\n%s", allOut, allErr)
	}

	// Linked worktree with ignoreMode: exclude warns on stderr about shared info/exclude.
	wtDir := filepath.Join(env.rootDir, "projects", "ac35-wt")
	runE2EGit(t, projSecond, "worktree", "add", "-b", "wt-warn", wtDir)

	_, wtErr := env.mustBin(t, wtDir, ExitOK, nil, testCmdInit, "--force")
	if !strings.Contains(wtErr, "gitignore") {
		t.Errorf("expected worktree exclude warning suggesting gitignore:\n%s", wtErr)
	}

	// Uninitialized repo with unmanaged skill: init --yes without --adopt leaves it untouched.
	proj2 := env.createProjectGitRepo(t, "ac35-unmanaged")
	unmanagedDir := filepath.Join(proj2, ".agents", "skills", "handwritten")
	writeE2ESkillDir(t, unmanagedDir, "handwritten", "Handwritten.", "")

	env.mustBin(t, proj2, ExitOK, nil, testCmdInit, "--yes")

	assertRealDir(t, unmanagedDir)

	// Non-portable note appears on stderr and is suppressed under --quiet and --json.
	const portabilityPhrase = "no remote source"

	_, noteErr := env.mustBin(t, proj2, ExitOK, nil, "enable", "stale-skill")
	if !strings.Contains(strings.ToLower(noteErr), portabilityPhrase) {
		t.Errorf("expected non-portable note containing %q on stderr:\n%s", portabilityPhrase, noteErr)
	}

	env.mustBin(t, proj2, ExitOK, nil, "disable", "stale-skill")

	_, quietErr := env.mustBin(t, proj2, ExitOK, nil, "enable", "stale-skill", testFlagQuiet)
	if strings.Contains(strings.ToLower(quietErr), portabilityPhrase) {
		t.Errorf("expected non-portable note suppressed under --quiet:\n%s", quietErr)
	}

	env.mustBin(t, proj2, ExitOK, nil, "disable", "stale-skill")

	_, jsonErr := env.mustBin(t, proj2, ExitOK, nil, "enable", "stale-skill", testJSONArg)
	if strings.Contains(strings.ToLower(jsonErr), portabilityPhrase) {
		t.Errorf("expected non-portable note suppressed under --json:\n%s", jsonErr)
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

	unmanaged := filepath.Join(proj, ".agents", "skills", "ext-link")
	if err := os.Symlink(filepath.Join(env.rootDir, "missing"), unmanaged); err != nil {
		t.Fatalf("create unmanaged symlink: %v", err)
	}

	docOut, _ := env.mustBin(t, proj, ExitOK, nil, testCmdDoctor, testStrictArg, testIgnoreArg, "unmanaged-symlink", testJSONArg)
	docResp := decodeJSONObject[struct {
		Checks []struct {
			Check string `json:"check"`
		} `json:"checks"`
	}](t, docOut)

	for _, c := range docResp.Checks {
		if !naming.IsValidDoctorCheckID(c.Check) || c.Check == "unmanaged-symlink" {
			t.Fatalf("unexpected doctor check entry: %+v", c)
		}
	}

	// Unknown --ignore ID exits 2 with fuzzy suggestion.
	_, unkErr := env.mustBin(t, proj, ExitUsage, nil, testCmdDoctor, testIgnoreArg, "unmanaged-symlnk")
	if !strings.Contains(unkErr, "unmanaged-symlink") {
		t.Errorf("expected fuzzy suggestion unmanaged-symlink on unknown --ignore:\n%s", unkErr)
	}

	fileOut, _ := env.mustBin(t, "", ExitOK, nil, "show", "small-skill", testFlagFile, testInspectRefFile)
	if strings.TrimSpace(fileOut) != "# API Reference" {
		t.Errorf("show --file = %q, want # API Reference", fileOut)
	}

	env.mustBin(t, "", ExitUsage, nil, "show", "small-skill", testFlagFile, "../escape.md")
	env.mustBin(t, "", ExitUsage, nil, "show", "small-skill", testFlagFile, testInspectRefFile, testFlagReadme)
	env.mustBin(t, "", ExitUsage, nil, "show", "small-skill", testFlagFile, testInspectRefFile, testJSONArg)

	revOut, _ := env.mustBin(t, proj, ExitOK, []string{"NO_COLOR=1"}, testSubList, "--sort", "tokens", "--reverse", testFlagNamesOnly)
	assertNoANSI(t, revOut)

	lines := strings.Fields(revOut)
	if len(lines) < 2 || lines[0] != "small-skill" {
		t.Errorf("list --sort tokens --reverse should put lightest small-skill first, got %v", lines)
	}

	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, testKeyMaxBodyLines, "200")

	lintOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdLint, "large-skill", testJSONArg)
	if !strings.Contains(lintOut, "body-too-long") {
		t.Errorf("expected body-too-long with maxBodyLines=200:\n%s", lintOut)
	}
}

// assertAC24ProjectsStatus verifies projects --json reports both active and missing entries.
func assertAC24ProjectsStatus(t *testing.T, env *e2eEnv) {
	t.Helper()

	projJSON, _ := env.mustBin(t, "", ExitOK, nil, testCmdProjects, testJSONArg)
	projResp := decodeJSONObject[struct {
		Projects []struct {
			Path   string `json:"path"`
			Exists bool   `json:"exists"`
		} `json:"projects"`
	}](t, projJSON)

	if len(projResp.Projects) != 2 {
		t.Fatalf("projects --json count = %d, want 2: %+v", len(projResp.Projects), projResp.Projects)
	}

	var sawKeep, sawGone bool

	for _, p := range projResp.Projects {
		if strings.HasSuffix(p.Path, "ac24-keep") && p.Exists {
			sawKeep = true
		}

		if strings.HasSuffix(p.Path, "ac24-gone") && !p.Exists {
			sawGone = true
		}
	}

	if !sawKeep || !sawGone {
		t.Fatalf("expected both existing and deleted projects with exists status: %+v", projResp.Projects)
	}
}

// assertUnixFileMode verifies file permissions on Unix systems.
func assertUnixFileMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()

	if os.PathSeparator != '/' {
		return
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}

	if perm := info.Mode().Perm(); perm != want {
		t.Errorf("%s mode = %o, want %o", path, perm, want)
	}
}

// assertAC27IgnoreRulesPruning verifies config add/rm deduplicates, sorts, and prunes lint.ignoreRules.
func assertAC27IgnoreRulesPruning(t *testing.T, env *e2eEnv) {
	t.Helper()

	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubAdd, testKeyIgnoreRules, "overlapping-trigger", "body-too-long", "body-too-long")

	rulesOut, _ := env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubGet, testKeyIgnoreRules)
	if strings.Count(rulesOut, "body-too-long") != 1 || strings.Index(rulesOut, "body-too-long") > strings.Index(rulesOut, "overlapping-trigger") {
		t.Errorf("expected sorted deduplicated ignoreRules, got:\n%s", rulesOut)
	}

	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubRm, testKeyIgnoreRules, "body-too-long", "overlapping-trigger")

	cfgRaw := readE2EFile(t, library.ConfigFilePath(env.arsHome))
	if strings.Contains(cfgRaw, `"lint"`) {
		t.Errorf("expected empty lint object pruned from config.json:\n%s", cfgRaw)
	}
}

// assertAC32NoOpEdit verifies editing without changes prints No changes and preserves updatedAt.
func assertAC32NoOpEdit(t *testing.T, env *e2eEnv) {
	t.Helper()

	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, "editor", "true")

	lfBefore, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json before edit: %v", err)
	}

	updatedBefore := lfBefore.Skills["e2e-alpha"].UpdatedAt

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

	lfAfter, err := schema.LoadLockFile(library.LockFilePath(env.arsHome))
	if err != nil {
		t.Fatalf("load lock.json after edit: %v", err)
	}

	if lfAfter.Skills["e2e-alpha"].UpdatedAt != updatedBefore {
		t.Fatalf("no-op edit modified updatedAt: %q -> %q", updatedBefore, lfAfter.Skills["e2e-alpha"].UpdatedAt)
	}
}

// assertAC35ProjectAttribution verifies sync --all-projects --json attributes every registered project.
func assertAC35ProjectAttribution(t *testing.T, projects []ProjectResult, proj, projSecond, projDeleted string) {
	t.Helper()

	byPath := make(map[string]ProjectResult, len(projects))
	for _, pr := range projects {
		byPath[filepath.Clean(pr.Path)] = pr
	}

	for _, active := range []string{proj, projSecond} {
		pr, ok := byPath[filepath.Clean(active)]
		if !ok {
			t.Fatalf("missing active project %s in sync --all-projects --json: %+v", active, projects)
		}

		if pr.Status == "skipped" || pr.Status == "error" {
			t.Errorf("unexpected status for active project %s: %+v", active, pr)
		}
	}

	delPr, ok := byPath[filepath.Clean(projDeleted)]
	if !ok {
		t.Fatalf("missing deleted project %s in sync --all-projects --json: %+v", projDeleted, projects)
	}

	if delPr.Status != "skipped" {
		t.Errorf("expected deleted project %s status=skipped, got %+v", projDeleted, delPr)
	}
}

// assertRealDir verifies path exists and is a real directory rather than a symlink.
func assertRealDir(t *testing.T, path string) {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Fatalf("expected %s to remain a real directory, got mode %v", path, info.Mode())
	}
}

// assertAC27GitLintFixSkipped verifies lint --fix refuses to mutate a git skill.
func assertAC27GitLintFixSkipped(t *testing.T, env *e2eEnv) {
	t.Helper()

	gitLintOut, gitLintErr := env.mustBin(t, "", ExitFindings, nil, testCmdLint, "pr-review", "--fix", testStrictArg)
	combined := strings.ToLower(gitLintOut + gitLintErr)

	if !strings.Contains(combined, "skip") {
		t.Errorf("expected lint --fix skip hint for git skill:\n%s\n%s", gitLintOut, gitLintErr)
	}

	if os.PathSeparator == '/' {
		gitScript := filepath.Join(library.SkillStorePath(env.arsHome, "pr-review"), "scripts", "check.sh")

		info, err := os.Stat(gitScript)
		if err != nil {
			t.Fatalf("stat git skill script: %v", err)
		}

		if info.Mode().Perm()&0o111 != 0 {
			t.Errorf("lint --fix should not chmod git skill script: mode=%v", info.Mode())
		}
	}
}

// assertAC27NewEditAndLintFix exercises ars new --edit, lint --strict, edit --create, and lint --fix.
func assertAC27NewEditAndLintFix(t *testing.T, env *e2eEnv) {
	t.Helper()

	env.mustBin(t, "", ExitOK, nil, testCmdConfig, testSubSet, "editor", "true")

	runTTY := func(args ...string) {
		t.Helper()

		var stdout, stderr bytes.Buffer

		code := runWithOptions(t.Context(), append([]string{testFlagHome, env.arsHome}, args...), runOptions{
			stdin:       strings.NewReader(""),
			stdout:      &stdout,
			stderr:      &stderr,
			stdinIsTTY:  new(true),
			stdoutIsTTY: new(true),
		})
		if code != ExitOK {
			t.Fatalf("tty %v: exit %d\nout=%s\nerr=%s", args, code, stdout.String(), stderr.String())
		}
	}

	runTTY("new", "demo", "--description", "Demo skill.", "--edit")
	env.mustBin(t, "", ExitOK, nil, testCmdLint, "demo", testStrictArg)

	refPath := filepath.Join(library.SkillStorePath(env.arsHome, "demo"), testInspectRefFile)
	runTTY("edit", "demo", testInspectRefFile, "--create")

	if _, err := os.Stat(refPath); err != nil {
		t.Fatalf("edit --create did not create %s: %v", refPath, err)
	}

	writeE2EFile(t, refPath, "keep existing content\n")
	runTTY("edit", "demo", testInspectRefFile, "--create")

	if got := readE2EFile(t, refPath); got != "keep existing content\n" {
		t.Fatalf("edit --create truncated existing file: %q", got)
	}

	scriptPath := filepath.Join(library.SkillStorePath(env.arsHome, "demo"), "scripts", "check.sh")
	writeE2EFile(t, scriptPath, "#!/bin/sh\necho ok\n")
	env.mustBin(t, "", ExitOK, nil, testCmdLint, "demo", "--fix", testStrictArg)

	if os.PathSeparator == '/' {
		info, statErr := os.Stat(scriptPath)
		if statErr != nil {
			t.Fatalf("stat scripts/check.sh: %v", statErr)
		}

		if info.Mode().Perm()&0o111 == 0 {
			t.Errorf("lint --fix did not set +x on scripts/check.sh: mode=%v", info.Mode())
		}
	}
}

// assertAC31LintRuleFiltering verifies transient --rule and --ignore filter active findings.
func assertAC31LintRuleFiltering(t *testing.T, env *e2eEnv, proj string) {
	t.Helper()

	env.addLocalSkill(t, "warn-skill", "Skill with non-exec script.", "# Warn\n")
	writeE2EFile(t, filepath.Join(library.SkillStorePath(env.arsHome, "warn-skill"), "scripts", "run.sh"), "#!/bin/sh\necho hi\n")

	env.mustBin(t, proj, ExitFindings, nil, testCmdLint, "warn-skill", testStrictArg)
	env.mustBin(t, proj, ExitOK, nil, testCmdLint, "warn-skill", testStrictArg, testRuleArg, "broken-link")
	env.mustBin(t, proj, ExitOK, nil, testCmdLint, "warn-skill", testStrictArg, testIgnoreArg, "script-not-executable")
}

// assertAC33FindJSON validates the full find --json response schema.
func assertAC33FindJSON(t *testing.T, rawJSON string) {
	t.Helper()

	findResp := decodeJSONObject[struct {
		Query   string `json:"query"`
		Results []struct {
			Name      string `json:"name"`
			Source    string `json:"source"`
			Installs  int    `json:"installs"`
			URL       string `json:"url"`
			Installed bool   `json:"installed"`
		} `json:"results"`
	}](t, rawJSON)

	if findResp.Query != testQueryReact || len(findResp.Results) != 1 {
		t.Fatalf("unexpected find --json header/count: %+v", findResp)
	}

	got := findResp.Results[0]
	if got.Name != "react-hooks" || got.Source != "acme/web-skills" || got.Installs != 50 || got.URL == "" || got.Installed {
		t.Fatalf("unexpected find --json result entry: %+v", got)
	}
}

// assertAC34MonorepoUpdated verifies both monorepo skills advanced to v1.1.0.
func assertAC34MonorepoUpdated(t *testing.T, arsHome string) {
	t.Helper()

	lf, err := schema.LoadLockFile(library.LockFilePath(arsHome))
	if err != nil {
		t.Fatalf("load lock.json after monorepo update: %v", err)
	}

	for name, marker := range map[string]string{"skill-a": "# A V2", "skill-b": "# B V2"} {
		if lf.Skills[name].Ref != "v1.1.0" {
			t.Errorf("%s ref = %q, want v1.1.0", name, lf.Skills[name].Ref)
		}

		if !strings.Contains(readE2EFile(t, filepath.Join(library.SkillStorePath(arsHome, name), testUpdateSkillMD)), marker) {
			t.Errorf("%s store content missing %q after update --ref v1.1.0", name, marker)
		}
	}
}

// assertAC32Completions verifies dynamic __complete subcommands inside and outside a project.
func assertAC32Completions(t *testing.T, env *e2eEnv, proj string) {
	t.Helper()

	cases := []struct {
		dir  string
		kind string
		want string
	}{
		{dir: proj, kind: "skills", want: "e2e-alpha"},
		{dir: proj, kind: testCompleteProfiles, want: testProfileCore},
		{dir: proj, kind: "backup-skills", want: "backed-up"},
		{dir: proj, kind: flagTargets, want: testTargetAgents},
		{dir: env.rootDir, kind: flagTargets, want: ""},
	}

	for _, tc := range cases {
		out, errOut := env.mustBin(t, tc.dir, ExitOK, nil, cmdHiddenCompleteName, tc.kind)
		if strings.TrimSpace(out) != tc.want || errOut != "" {
			t.Fatalf("__complete %s in %s: out=%q err=%q want=%q", tc.kind, tc.dir, out, errOut, tc.want)
		}
	}
}

// assertAC31StdinRemoveDryRun verifies piped stdin remove - --dry-run and empty stdin no-op.
func assertAC31StdinRemoveDryRun(t *testing.T, env *e2eEnv, proj string) {
	t.Helper()

	namesOut, _ := env.mustBin(t, proj, ExitOK, nil, testSubList, "--unused", testFlagNamesOnly)

	rmOut, rmErr, code := env.runBin(t, proj, namesOut, nil, "remove", "-", testFlagDryRun)
	if code != ExitOK || !strings.Contains(rmOut+rmErr, "unused-one") {
		t.Fatalf("remove - --dry-run: code=%d out=%q err=%q", code, rmOut, rmErr)
	}

	if _, statErr := os.Stat(library.SkillStorePath(env.arsHome, "unused-one")); statErr != nil {
		t.Fatalf("remove - --dry-run deleted unused-one")
	}

	_, _, emptyCode := env.runBin(t, proj, "\n  \n", nil, "remove", "-")
	if emptyCode != ExitOK {
		t.Fatalf("empty stdin remove - exit %d, want 0", emptyCode)
	}
}
