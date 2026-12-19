package cli

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const (
	testCmdInit      = "init"
	testCmdTargets   = "targets"
	testProjectArg   = "--project"
	testTargetAgents = ".agents/skills"
	testDirArg       = "--dir"
)

func initCLIGitRepo(t *testing.T, dir string) {
	t.Helper()

	runCLIGit(t, dir, testCmdInit)

	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}

	runCLIGit(t, dir, "add", "README.md")
	runCLIGit(t, dir, "commit", "-m", "initial")
}

func runCLIGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test helper runs git with static test args
	cmd.Dir = dir

	cmd.Env = append(
		os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestInit_ProfileImmediateLinkingAndForceStaleHint(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Reviews Go concurrency patterns."))

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {testSkillAlpha},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	projDir := t.TempDir()
	initCLIGitRepo(t, projDir)

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdInit, "--profile", testProfileCore, testJSONArg},
		"",
	)
	if code != ExitOK {
		t.Fatalf("init --profile exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal init json: %v\n%s", err, stdout)
	}

	if env.Command != testCmdInit || len(env.Errors) != 0 {
		t.Fatalf("unexpected init envelope: %+v", env)
	}

	if _, err := os.Readlink(filepath.Join(projDir, ".agents", "skills", testSkillAlpha)); err != nil {
		t.Fatalf("expected alpha symlink after init --profile: %v", err)
	}

	// Re-running init without --force exits 3.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, "")
	if code != ExitFindings {
		t.Fatalf("second init without --force exit = %d, want 3 (stderr=%q)", code, stderr)
	}

	// Re-running init --force without profile emits ars sync --prune hint.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit, "--force"}, "")
	if code != ExitOK {
		t.Fatalf("init --force exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if !strings.Contains(stderr, "ars sync --prune") {
		t.Fatalf("init --force stderr = %q, want ars sync --prune hint", stderr)
	}
}

func TestInit_MissingProfileSkillAndFlagValidation(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {"not-installed"},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	projDir := t.TempDir()

	// -C and --dir mutually exclusive -> exit 2.
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit, testDirArg, projDir}, "")
	if code != ExitUsage {
		t.Fatalf("-C + --dir exit = %d, want 2 (stderr=%q)", code, stderr)
	}

	// Missing profile skill warns with 'ars add' hint and exits 3.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, testCmdInit, testDirArg, projDir, "-p", testProfileCore}, "")
	if code != ExitFindings {
		t.Fatalf("init missing profile skill exit = %d, want 3 (stderr=%q)", code, stderr)
	}

	if !strings.Contains(stderr, "ars add <source>") {
		t.Fatalf("stderr = %q, want 'ars add <source>' hint", stderr)
	}
}

func TestInit_WorktreeWarningAndSuppression(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	repoDir := t.TempDir()
	initCLIGitRepo(t, repoDir)

	wtDir := filepath.Join(t.TempDir(), "wt")
	runCLIGit(t, repoDir, "worktree", "add", "-b", "wt-init", wtDir)

	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", wtDir, testCmdInit}, "")
	if code != ExitOK {
		t.Fatalf("init in worktree exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if !strings.Contains(stderr, "ars config --project set ignoreMode gitignore") {
		t.Fatalf("worktree stderr = %q, want gitignore hint", stderr)
	}

	// Suppressed under --quiet.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", wtDir, testCmdInit, "--force", "--quiet"}, "")
	if code != ExitOK || strings.Contains(stderr, "ignoreMode gitignore") {
		t.Fatalf("quiet worktree init = (code=%d, stderr=%q), expected suppression", code, stderr)
	}

	// Suppressed under --json.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", wtDir, testCmdInit, "--force", testJSONArg}, "")
	if code != ExitOK || strings.Contains(stderr, "ignoreMode gitignore") {
		t.Fatalf("json worktree init = (code=%d, stderr=%q), expected suppression", code, stderr)
	}
}

func TestProjectDefaultScope_LintAndBudget(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Reviews Go concurrency patterns."))

	projDir := t.TempDir()
	m := schema.NewManifest()
	m.Targets = []string{testTargetAgents}
	m.Enabled = []string{testSkillAlpha, "remote-missing"}
	m.Sources["remote-missing"] = schema.SourceEntry{
		Source:  "https://github.com/acme/skills.git",
		Subpath: "remote-missing",
	}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	// Default lint inside project resolves active skills and passes manifest.Sources.
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdLint, testJSONArg}, "")
	if code != ExitFindings {
		t.Fatalf("project lint exit = %d, want 3 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	var lintRes lint.Result
	if err := json.Unmarshal([]byte(stdout), &lintRes); err != nil {
		t.Fatalf("unmarshal lint json: %v\n%s", err, stdout)
	}

	foundFetchHint := false

	for _, f := range lintRes.Findings {
		if f.Skill == "remote-missing" && f.Rule == lint.RuleMissingFromStore && strings.Contains(f.Hint, "ars sync --fetch") {
			foundFetchHint = true
		}
	}

	if !foundFetchHint {
		t.Fatalf("expected missing-from-store finding with 'ars sync --fetch' hint, got %+v", lintRes.Findings)
	}

	// Default budget inside project resolves active skills and warns with ars sync --fetch.
	code, stdout, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdBudget, "--strict"}, "")
	if code != ExitFindings {
		t.Fatalf("project budget --strict exit = %d, want 3 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	if !strings.Contains(stderr, "ars sync --fetch") {
		t.Fatalf("budget stderr = %q, want 'ars sync --fetch' hint", stderr)
	}
}

func TestInit_InvalidDirAndEmptyFlagsExit2WithoutMutatingHome(t *testing.T) {
	t.Parallel()

	projDir := t.TempDir()
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")

	cases := []struct {
		name string
		args []string
	}{
		{name: "nonexistent dir", args: []string{testCmdInit, testDirArg, missingDir}},
		{name: "empty dir", args: []string{testCmdInit, testDirArg, ""}},
		{name: "cwd with empty dir", args: []string{"-C", projDir, testCmdInit, testDirArg, ""}},
		{name: "empty ignore", args: []string{"-C", projDir, testCmdInit, "--ignore", ""}},
		{name: "empty targets", args: []string{"-C", projDir, testCmdInit, "--targets", ""}},
		{name: "empty cwd with dir", args: []string{"-C", "", testCmdInit, testDirArg, projDir}},
		{name: "unknown profile", args: []string{testCmdInit, testDirArg, projDir, "-p", "nonexistent"}},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			freshHome := filepath.Join(t.TempDir(), "ars-home-uncreated")
			args := append([]string{testHomeArg, freshHome}, tt.args...)

			code, _, stderr := runTestCLI(t, args, "")
			if code != ExitUsage {
				t.Fatalf("exit = %d, want 2 (stderr=%q)", code, stderr)
			}

			if strings.TrimSpace(stderr) == "" {
				t.Fatalf("expected non-empty stderr message for %s", tt.name)
			}

			if _, err := os.Stat(freshHome); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("expected %s not to be created on usage error", freshHome)
			}
		})
	}
}

func TestInit_DryRunVerboseAndUnmanagedDiscovery(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	// Dry-run human + JSON should not create ars.json.
	code, stdout, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdInit, testFlagDryRun},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "[dry-run]") {
		t.Fatalf("init --dry-run = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	if _, err := os.Lstat(filepath.Join(projDir, "ars.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("init --dry-run created ars.json: %v", err)
	}

	// Place an unmanaged local skill in .agents/skills/local-one.
	localSkillDir := filepath.Join(projDir, ".agents", "skills", "local-one")
	if err := os.MkdirAll(localSkillDir, 0o750); err != nil {
		t.Fatalf("mkdir local skill: %v", err)
	}

	if err := os.WriteFile(filepath.Join(localSkillDir, "SKILL.md"), []byte("---\nname: local-one\n---\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	// Verbose live init outside Git repo logs skipped exclude and warns about unmanaged skill.
	code, _, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdInit, testVerboseFlag},
		"",
	)
	if code != ExitOK {
		t.Fatalf("init --verbose exit = %d (stderr=%q)", code, stderr)
	}

	if !strings.Contains(stderr, "skipping git info/exclude hygiene") {
		t.Fatalf("expected non-git verbose exclude message, got %q", stderr)
	}

	if !strings.Contains(stderr, "Found 1 existing skill") {
		t.Fatalf("expected unmanaged skill warning, got %q", stderr)
	}

	assertInitExistsJSON(t, homeDir, projDir)
}

func assertInitExistsJSON(t *testing.T, homeDir, projDir string) {
	t.Helper()

	// Re-running init --json without --force returns exit 3 JSON envelope.
	code, stdout, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdInit, "--json"},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("init --json exists = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	var existsEnv MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &existsEnv); err != nil {
		t.Fatalf("unmarshal init exists json: %v (raw=%q)", err, stdout)
	}

	if existsEnv.Command != testCmdInit || len(existsEnv.Errors) == 0 || !strings.Contains(existsEnv.Errors[0], "already exists") {
		t.Fatalf("unexpected exists envelope: %+v", existsEnv)
	}
}

func TestInit_UnmanagedConflictAndUsageEdgeCases(t *testing.T) {
	t.Parallel()

	homeDir := setupCoreProfileHome(t)
	projDir := t.TempDir()

	// Unexpected positional argument -> exit 2
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit, "extra-arg"}, "")
	if code != ExitUsage || !strings.Contains(stderr, "positional") {
		t.Fatalf("init extra positional = (code=%d, stderr=%q), want exit 2", code, stderr)
	}

	// Non-directory --dir -> exit 2
	notDir := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, testCmdInit, testDirArg, notDir}, "")
	if code != ExitUsage || !strings.Contains(stderr, "not a directory") {
		t.Fatalf("init file --dir = (code=%d, stderr=%q), want exit 2", code, stderr)
	}

	// Unmanaged directory colliding with a profile skill -> exit 3 (JSON envelope)
	conflictDir := filepath.Join(projDir, ".agents", "skills", "alpha-skill")
	if err := os.MkdirAll(conflictDir, 0o750); err != nil {
		t.Fatalf("mkdir conflict: %v", err)
	}

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdInit, "-p", testProfileCore, testJSONArg},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("init unmanaged conflict = (code=%d, out=%q, err=%q), want exit 3", code, stdout, stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal init conflict json: %v (raw=%q)", err, stdout)
	}

	if len(env.Errors) == 0 || !strings.Contains(env.Errors[0], "ars import") {
		t.Fatalf("expected ars import conflict hint in JSON errors, got %v", env.Errors)
	}
}

func setupCoreProfileHome(t *testing.T) string {
	t.Helper()

	homeDir, _ := setupLintBudgetHome(t)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testProfileCore: {"alpha-skill"}}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(homeDir, "store", "alpha-skill"), 0o750); err != nil {
		t.Fatalf("mkdir store skill: %v", err)
	}

	return homeDir
}
