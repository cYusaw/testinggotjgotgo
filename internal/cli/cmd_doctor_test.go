package cli

import (
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/doctor"
	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testCmdDoctor = "doctor"
	testIgnoreArg = "--ignore"
)

type doctorJSONOutput struct {
	DryRun       bool                  `json:"dryRun"`
	Checks       []doctor.CheckFinding `json:"checks"`
	ErrorCount   int                   `json:"errorCount"`
	WarningCount int                   `json:"warningCount"`
	InfoCount    int                   `json:"infoCount"`
}

func setupDoctorFixture(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(homeDir, "store"), 0o750); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	return homeDir, projDir
}

func decodeDoctorJSON(t *testing.T, raw string) doctorJSONOutput {
	t.Helper()

	var out doctorJSONOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal doctor json: %v (raw=%q)", err, raw)
	}

	return out
}

func TestDoctorCLI_AC14_FixDanglingManagedKeepUnmanagedAndHintFetch(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupDoctorFixture(t)
	targetDir := filepath.Join(projDir, ".agents", "skills")

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	ignoreMode := "none"
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{testTargetAgents}
	m.Enabled = []string{"remote-skill"}
	m.Sources["remote-skill"] = schema.SourceEntry{Source: "org/repo", Subpath: "remote-skill"}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	danglingManaged := filepath.Join(targetDir, "removed-skill")
	if err := os.Symlink(filepath.Join(homeDir, "store", "removed-skill"), danglingManaged); err != nil {
		t.Fatalf("symlink managed: %v", err)
	}

	danglingUnmanaged := filepath.Join(targetDir, "ext-broken")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing-target"), danglingUnmanaged); err != nil {
		t.Fatalf("symlink unmanaged: %v", err)
	}

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testFixArg, testFlagHome, homeDir, "-C", projDir},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, ExitFindings, stdout, stderr)
	}

	if _, err := os.Lstat(danglingManaged); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dangling managed symlink should have been removed, err=%v", err)
	}

	if _, err := os.Lstat(danglingUnmanaged); err != nil {
		t.Errorf("dangling unmanaged symlink must stay untouched: %v", err)
	}

	if !strings.Contains(stdout, "ars sync --fetch") {
		t.Errorf("expected ars sync --fetch hint in stdout, got %q", stdout)
	}

	if !strings.Contains(stdout, "[fixed]") {
		t.Errorf("expected [fixed] marker in stdout, got %q", stdout)
	}
}

func setupUnmanagedSymlinkFixture(t *testing.T) (string, string) {
	t.Helper()

	homeDir, projDir := setupDoctorFixture(t)
	targetDir := filepath.Join(projDir, ".agents", "skills")

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	ignoreMode := "none"
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{testTargetAgents}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(targetDir, "ext-link")); err != nil {
		t.Fatalf("symlink unmanaged: %v", err)
	}

	return homeDir, projDir
}

func TestDoctorCLI_AC36_StrictIgnoreAndUnknownCheckID(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupUnmanagedSymlinkFixture(t)

	t.Run("strict without ignore exits 3", func(t *testing.T) {
		t.Parallel()

		code, stdout, _ := runTestCLI(
			t,
			[]string{testCmdDoctor, testStrictArg, testJSONArg, testFlagHome, homeDir, "-C", projDir},
			"",
		)
		if code != ExitFindings {
			t.Fatalf("exit code = %d, want %d (stdout=%q)", code, ExitFindings, stdout)
		}

		out := decodeDoctorJSON(t, stdout)
		if out.WarningCount != 1 || len(out.Checks) != 1 || out.Checks[0].Check != doctor.CheckUnmanagedSymlink {
			t.Fatalf("unexpected json output: %+v", out)
		}
	})

	t.Run("strict with --ignore unmanaged-symlink exits 0", func(t *testing.T) {
		t.Parallel()

		code, stdout, stderr := runTestCLI(
			t,
			[]string{testCmdDoctor, testStrictArg, testIgnoreArg, "unmanaged-symlink", testJSONArg, testFlagHome, homeDir, "-C", projDir},
			"",
		)
		if code != ExitOK {
			t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, ExitOK, stdout, stderr)
		}

		out := decodeDoctorJSON(t, stdout)
		if out.WarningCount != 0 || len(out.Checks) != 0 {
			t.Fatalf("expected empty checks, got %+v", out)
		}
	})

	t.Run("unknown --ignore id exits 2 with fuzzy suggestions", func(t *testing.T) {
		t.Parallel()

		code, stdout, stderr := runTestCLI(
			t,
			[]string{testCmdDoctor, testIgnoreArg, "unmanaged-symlnk", testJSONArg, testFlagHome, homeDir, "-C", projDir},
			"",
		)
		if code != ExitUsage {
			t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, ExitUsage, stdout, stderr)
		}

		var env ErrorEnvelope
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("unmarshal error envelope: %v", err)
		}

		if env.Error.Code != ExitUsage || !slices.Contains(env.Error.Suggestions, doctor.CheckUnmanagedSymlink) {
			t.Fatalf("unexpected error envelope: %+v", env)
		}
	})
}

func setupStaleProjectAndActiveStaging(t *testing.T) (string, string, string) {
	t.Helper()

	homeDir, _ := setupDoctorFixture(t)
	staleProj := filepath.Join(t.TempDir(), "missing-proj")

	pf := schema.NewProjectsFile()
	pf.Projects[staleProj] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}

	activeStaging := filepath.Join(homeDir, ".staging", "stage-live")
	if err := os.MkdirAll(activeStaging, 0o750); err != nil {
		t.Fatalf("mkdir active staging: %v", err)
	}

	lk, acquired, err := fsx.TryLock(activeStaging + ".lock")
	if err != nil || !acquired {
		t.Fatalf("lock active staging: acquired=%v err=%v", acquired, err)
	}

	t.Cleanup(func() {
		_ = lk.Unlock()
	})

	return homeDir, staleProj, t.TempDir()
}

func assertStaleProjectStillPresent(t *testing.T, homeDir, staleProj string) {
	t.Helper()

	reloaded, err := schema.LoadProjectsFile(filepath.Join(homeDir, project.ProjectsFilename))
	if err != nil {
		t.Fatalf("reload projects.json: %v", err)
	}

	if _, exists := reloaded.Projects[staleProj]; !exists {
		t.Errorf("expected stale project %q to remain in projects.json", staleProj)
	}
}

func TestDoctorCLI_FixIgnoreAndDryRunAndStagingLock(t *testing.T) {
	t.Parallel()

	homeDir, staleProj, outsideDir := setupStaleProjectAndActiveStaging(t)

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testFixArg, testIgnoreArg, "stale-project-entry", testFlagHome, homeDir, "-C", outsideDir},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "No issues found.") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	assertStaleProjectStillPresent(t, homeDir, staleProj)

	code, stdout, stderr = runTestCLI(
		t,
		[]string{testCmdDoctor, testFixArg, testFlagDryRun, testJSONArg, testFlagHome, homeDir, "-C", outsideDir},
		"",
	)
	if code != ExitOK {
		t.Fatalf("dry-run exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	out := decodeDoctorJSON(t, stdout)
	if !out.DryRun || len(out.Checks) != 1 || out.Checks[0].Fixed {
		t.Fatalf("unexpected dry-run json: %+v", out)
	}

	assertStaleProjectStillPresent(t, homeDir, staleProj)
}

func TestDoctorCLI_UnexpectedArgAndSymlinkPreflightError(t *testing.T) {
	t.Parallel()

	t.Run("unexpected positional argument exits 2", func(t *testing.T) {
		t.Parallel()

		code, _, stderr := runTestCLI(t, []string{testCmdDoctor, "unexpected-arg"}, "")
		if code != ExitUsage {
			t.Fatalf("exit code = %d, want %d (stderr=%q)", code, ExitUsage, stderr)
		}
	})

	t.Run("symlink preflight failure exits 1 with Developer Mode hint", func(t *testing.T) {
		t.Parallel()

		if os.Geteuid() == 0 {
			t.Skip("root bypasses read-only directory permissions")
		}

		roDir := t.TempDir()
		if err := os.Chmod(roDir, 0o500); err != nil { //nolint:gosec // read-only dir needed to trigger symlink preflight failure
			t.Fatalf("chmod roDir: %v", err)
		}

		t.Cleanup(func() {
			_ = os.Chmod(roDir, 0o700) //nolint:gosec // restore dir permissions for t.TempDir cleanup
		})

		code, stdout, stderr := runTestCLI(
			t,
			[]string{testCmdDoctor, testJSONArg, testFlagHome, roDir, "-C", t.TempDir()},
			"",
		)
		if code != ExitRuntime {
			t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, ExitRuntime, stdout, stderr)
		}

		var env ErrorEnvelope
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("unmarshal error envelope: %v", err)
		}

		if env.Error.Code != ExitRuntime || !strings.Contains(env.Error.Hint, "Developer Mode") {
			t.Fatalf("expected Developer Mode hint in runtime error envelope, got %+v", env)
		}
	})
}

func writeCLIDoctorSkill(t *testing.T, homeDir, name, body string) string {
	t.Helper()

	dir := filepath.Join(homeDir, "store", name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir skill %s: %v", name, err)
	}

	content := "---\nname: " + name + "\ndescription: test\n---\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	return dir
}

func setupAllFifteenCLIFixture(t *testing.T) (string, string) {
	t.Helper()

	homeDir, projDir := setupDoctorFixture(t)
	targetDir := filepath.Join(projDir, ".agents", "skills")

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	goodDir := writeCLIDoctorSkill(t, homeDir, "good-skill", "body")
	writeCLIDoctorSkill(t, homeDir, "missing-link-skill", "body")
	writeCLIDoctorSkill(t, homeDir, "mispointed-skill", "body")
	staleDir := writeCLIDoctorSkill(t, homeDir, "stale-skill", "body")
	gitDir := writeCLIDoctorSkill(t, homeDir, "git-skill", "original")

	gitOrigHash, err := fsx.HashSkillDir(gitDir)
	if err != nil {
		t.Fatalf("hash git skill: %v", err)
	}

	if err := os.WriteFile(filepath.Join(gitDir, "SKILL.md"), []byte("---\nname: git-skill\ndescription: test\n---\nedited\n"), 0o600); err != nil {
		t.Fatalf("edit git skill: %v", err)
	}

	brokenExt := filepath.Join(t.TempDir(), "deleted-ext")
	if err := os.Symlink(brokenExt, filepath.Join(homeDir, "store", "broken-link")); err != nil {
		t.Fatalf("symlink broken-link: %v", err)
	}

	writeCLIDoctorSkill(t, homeDir, "untracked-store-skill", "body")
	saveAllFifteenCLIMetadata(t, homeDir, projDir, gitOrigHash, brokenExt)
	populateAllFifteenCLITargets(t, homeDir, targetDir, goodDir, gitDir, staleDir)

	if err := os.MkdirAll(filepath.Join(homeDir, ".staging", "stage-orphan"), 0o750); err != nil {
		t.Fatalf("mkdir orphan staging: %v", err)
	}

	return homeDir, projDir
}

func saveAllFifteenCLIMetadata(t *testing.T, homeDir, projDir, gitOrigHash, brokenExt string) {
	t.Helper()

	lf := schema.NewLockFile()
	lf.Skills["good-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["missing-link-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["mispointed-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["stale-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["git-skill"] = schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      "https://example.com/repo.git",
		Ref:         "main",
		Commit:      strings.Repeat("a", 40),
		ContentHash: gitOrigHash,
	}
	lf.Skills["broken-link"] = schema.LockEntry{Kind: schema.KindLinked, Path: brokenExt}
	lf.Skills["ghost-lock-skill"] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		"attached-prof":   {"good-skill", "git-skill"},
		"unattached-prof": {"unattached-missing-skill"},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	ignoreMode := "gitignore"
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{testTargetAgents}
	m.Profiles = []string{"attached-prof"}
	m.Enabled = []string{"missing-link-skill", "mispointed-skill", "missing-from-store"}
	m.Sources["missing-from-store"] = schema.SourceEntry{Source: "org/repo", Subpath: "missing-from-store"}
	m.ProfileSnapshots["attached-prof"] = []string{"good-skill", "removed-from-prof"}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	corruptProj := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptProj, project.ManifestFilename), []byte("{bad"), 0o600); err != nil {
		t.Fatalf("write corrupt manifest: %v", err)
	}

	pf := schema.NewProjectsFile()
	pf.Projects[projDir] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}
	pf.Projects[corruptProj] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}
	pf.Projects[filepath.Join(t.TempDir(), "deleted")] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}
}

func populateAllFifteenCLITargets(t *testing.T, homeDir, targetDir, goodDir, gitDir, staleDir string) {
	t.Helper()

	links := [][2]string{
		{goodDir, filepath.Join(targetDir, "good-skill")},
		{gitDir, filepath.Join(targetDir, "git-skill")},
		{filepath.Join(homeDir, "store", "deleted-skill"), filepath.Join(targetDir, "deleted-skill")},
		{goodDir, filepath.Join(targetDir, "mispointed-skill")},
		{staleDir, filepath.Join(targetDir, "stale-skill")},
		{filepath.Join(t.TempDir(), "outside"), filepath.Join(targetDir, "ext-link")},
	}

	for _, pair := range links {
		if err := os.Symlink(pair[0], pair[1]); err != nil {
			t.Fatalf("symlink %s -> %s: %v", pair[1], pair[0], err)
		}
	}

	if err := os.MkdirAll(filepath.Join(targetDir, "hand-made-skill"), 0o750); err != nil {
		t.Fatalf("mkdir unmanaged target dir: %v", err)
	}
}

func TestDoctorCLI_AllFifteenChecksHumanAndJSON(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupAllFifteenCLIFixture(t)

	code, humanOut, stderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testFlagHome, homeDir, "-C", projDir},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("human exit code = %d, want %d (stderr=%q)", code, ExitFindings, stderr)
	}

	for _, id := range naming.AllDoctorCheckIDs() {
		if !strings.Contains(humanOut, id) {
			t.Errorf("expected check ID %q in human output:\n%s", id, humanOut)
		}
	}

	code, jsonOut, stderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testJSONArg, testFlagHome, homeDir, "-C", projDir},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("json exit code = %d, want %d (stderr=%q)", code, ExitFindings, stderr)
	}

	parsed := decodeDoctorJSON(t, jsonOut)

	seen := make(map[string]bool, len(parsed.Checks))
	for _, c := range parsed.Checks {
		seen[c.Check] = true
	}

	for _, id := range naming.AllDoctorCheckIDs() {
		if !seen[id] {
			t.Errorf("expected check ID %q in JSON output, got %+v", id, parsed.Checks)
		}
	}
}

func TestDoctorCLI_VerboseAndQuietFlags(t *testing.T) {
	t.Parallel()

	homeDir, _, outsideDir := setupStaleProjectAndActiveStaging(t)

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testFixArg, testFlagDryRun, testVerboseFlag, testFlagHome, homeDir, "-C", outsideDir},
		"",
	)
	if code != ExitOK {
		t.Fatalf("verbose dry-run exit=%d stderr=%q", code, stderr)
	}

	if !strings.Contains(stderr, "verbose: [dry-run] would ") {
		t.Errorf("expected verbose dry-run log on stderr, got %q", stderr)
	}

	if stdout == "" {
		t.Errorf("expected human stdout output without --quiet")
	}

	code, quietStdout, quietStderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testFlagQuiet, testFlagHome, homeDir, "-C", outsideDir},
		"",
	)
	if code != ExitOK || quietStdout != "" || quietStderr != "" {
		t.Fatalf("quiet expected exit=0 and empty streams, got code=%d stdout=%q stderr=%q", code, quietStdout, quietStderr)
	}
}

func TestDoctorCLI_HelpAndJSONQuiet(t *testing.T) {
	t.Parallel()

	t.Run("doctor --help succeeds", func(t *testing.T) {
		t.Parallel()

		code, stdout, stderr := runTestCLI(t, []string{testCmdDoctor, "--help"}, "")
		if code != ExitOK || !strings.Contains(stdout, "ars doctor") || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("help doctor succeeds", func(t *testing.T) {
		t.Parallel()

		code, stdout, stderr := runTestCLI(t, []string{"help", testCmdDoctor}, "")
		if code != ExitOK || !strings.Contains(stdout, "--ignore") || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("--json --quiet still emits valid JSON to stdout", func(t *testing.T) {
		t.Parallel()

		homeDir, _, outsideDir := setupStaleProjectAndActiveStaging(t)

		code, stdout, stderr := runTestCLI(
			t,
			[]string{testCmdDoctor, testJSONArg, testFlagQuiet, testFlagHome, homeDir, "-C", outsideDir},
			"",
		)
		if code != ExitOK || stderr != "" {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}

		out := decodeDoctorJSON(t, stdout)
		if len(out.Checks) != 1 || out.Checks[0].Check != doctor.CheckStaleProjectEntry {
			t.Fatalf("unexpected --json --quiet output: %+v", out)
		}
	})
}

func runGitCLIForDoctorTest(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test helper invoking git with static test arguments
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestDoctorCLI_FixLinkedWorktreeWarning(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupDoctorFixture(t)
	mainRepo := t.TempDir()
	wtDir := filepath.Join(t.TempDir(), "linked-wt")

	runGitCLIForDoctorTest(t, mainRepo, "init", "-b", "main")
	runGitCLIForDoctorTest(t, mainRepo, "config", "user.email", "test@example.com")
	runGitCLIForDoctorTest(t, mainRepo, "config", "user.name", "Test")

	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("hi\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}

	runGitCLIForDoctorTest(t, mainRepo, "add", "README.md")
	runGitCLIForDoctorTest(t, mainRepo, "commit", "-m", "init")
	runGitCLIForDoctorTest(t, mainRepo, "worktree", "add", "-b", "wt-branch", wtDir)

	goodDir := writeCLIDoctorSkill(t, homeDir, "good-skill", "body")

	lf := schema.NewLockFile()
	lf.Skills["good-skill"] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	ignoreMode := schema.IgnoreModeExclude
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{testTargetAgents}
	m.Enabled = []string{"good-skill"}

	if err := schema.SaveManifest(filepath.Join(wtDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	targetDir := filepath.Join(wtDir, ".agents", "skills")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	if err := os.Symlink(goodDir, filepath.Join(targetDir, "good-skill")); err != nil {
		t.Fatalf("symlink good-skill: %v", err)
	}

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testFixArg, testJSONArg, testFlagHome, homeDir, "-C", wtDir},
		"",
	)
	if code != ExitOK {
		t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	if !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, "info/exclude") {
		t.Errorf("expected linked-worktree warning on stderr, got %q", stderr)
	}

	out := decodeDoctorJSON(t, stdout)
	if len(out.Checks) != 1 || out.Checks[0].Check != doctor.CheckGitHygieneStale || !out.Checks[0].Fixed {
		t.Fatalf("expected 1 fixed git-hygiene-stale check, got %+v", out)
	}
}
