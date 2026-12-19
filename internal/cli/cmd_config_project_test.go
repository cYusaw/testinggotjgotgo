package cli

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const testVerboseFlag = "--verbose"

func TestConfigProject_LifecycleAndHygieneRefresh(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()
	initCLIGitRepo(t, projDir)

	// Outside project exits 2.
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubGet, schema.KeyIgnoreMode}, "")
	if code != ExitUsage || !strings.Contains(stderr, "Run 'ars init'") {
		t.Fatalf("config --project outside project = (code=%d, stderr=%q), want exit 2", code, stderr)
	}

	if code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	mPath := filepath.Join(projDir, project.ManifestFilename)

	m, err := schema.LoadManifest(mPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	m.Enabled = []string{testSkillAlpha}
	if err := schema.SaveManifest(mPath, homeDir, m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	// Path subcommand returns ars.json path.
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "path"}, "")
	if code != ExitOK || strings.TrimSpace(stdout) != mPath {
		t.Fatalf("config --project path = (code=%d, stdout=%q, stderr=%q), want %q", code, stdout, stderr, mPath)
	}

	// Set ignoreMode gitignore refreshes .gitignore immediately.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubSet, schema.KeyIgnoreMode, schema.IgnoreModeGitignore}, "")
	if code != ExitOK {
		t.Fatalf("config --project set exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	giData, err := os.ReadFile(filepath.Join(projDir, ".gitignore")) //nolint:gosec // test reads temp repo .gitignore
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}

	if !strings.Contains(string(giData), "/.agents/skills/alpha") {
		t.Fatalf(".gitignore = %q, want /.agents/skills/alpha", string(giData))
	}

	assertConfigProjectGetAndUnset(t, homeDir, projDir)
}

func assertConfigProjectGetAndUnset(t *testing.T, homeDir, projDir string) {
	t.Helper()

	// Get ignoreMode JSON reports source "project".
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubGet, schema.KeyIgnoreMode, testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("config --project get json exit = %d (stderr=%q)", code, stderr)
	}

	var getOut ConfigGetOutput
	if err := json.Unmarshal([]byte(stdout), &getOut); err != nil {
		t.Fatalf("unmarshal get json: %v\n%s", err, stdout)
	}

	if getOut.Value != schema.IgnoreModeGitignore || getOut.Source != "project" {
		t.Fatalf("getOut = %+v, want value=gitignore source=project", getOut)
	}

	// Unset ignoreMode reverts to default "exclude" and cleans .gitignore.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "unset", schema.KeyIgnoreMode}, "")
	if code != ExitOK {
		t.Fatalf("config --project unset exit = %d (stderr=%q)", code, stderr)
	}

	giAfter, err := os.ReadFile(filepath.Join(projDir, ".gitignore")) //nolint:gosec // test reads temp repo .gitignore
	if err != nil {
		t.Fatalf("read .gitignore after unset: %v", err)
	}

	if strings.Contains(string(giAfter), "ars managed") {
		t.Fatalf(".gitignore should have been cleaned on unset:\n%s", string(giAfter))
	}
}

func TestConfigProject_RejectsInvalidKeysAndSubcommands(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	cases := []struct {
		name       string
		args       []string
		wantStderr string
	}{
		{
			name:       "get unsupported key",
			args:       []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubGet, "editor"},
			wantStderr: "not supported with --project",
		},
		{
			name:       "set unsupported key",
			args:       []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubSet, "defaultTargets", testTargetAgents},
			wantStderr: "not supported with --project",
		},
		{
			name:       "add subcommand rejected",
			args:       []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubAdd, "defaultTargets", ".claude/skills"},
			wantStderr: "does not support",
		},
		{
			name:       "rm subcommand rejected",
			args:       []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "rm", "defaultTargets", testTargetAgents},
			wantStderr: "does not support",
		},
		{
			name:       "invalid ignoreMode value",
			args:       []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubSet, schema.KeyIgnoreMode, "bogus"},
			wantStderr: "invalid value",
		},
		{
			name:       "list rejects positional arg",
			args:       []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubList, "unexpected"},
			wantStderr: "does not accept positional arguments",
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			code, _, stderr := runTestCLI(t, tt.args, "")
			if code != ExitUsage {
				t.Fatalf("exit = %d, want 2 (stderr=%q)", code, stderr)
			}

			if !strings.Contains(stderr, tt.wantStderr) {
				t.Fatalf("stderr = %q, want substring %q", stderr, tt.wantStderr)
			}
		})
	}
}

func TestConfigProject_ListAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Human list (default subcommand)
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg}, "")
	if code != ExitOK || !strings.Contains(stdout, "ignoreMode") || !strings.Contains(stdout, "exclude") {
		t.Fatalf("config --project list = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// JSON list
	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "list", "--json"},
		"",
	)
	if code != ExitOK {
		t.Fatalf("config --project list --json = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	var listOut ConfigListOutput
	if err := json.Unmarshal([]byte(stdout), &listOut); err != nil {
		t.Fatalf("unmarshal config --project list: %v", err)
	}

	if listOut.Scope != "project" || listOut.Values[schema.KeyIgnoreMode] != schema.IgnoreModeExclude {
		t.Fatalf("unexpected ConfigListOutput: %+v", listOut)
	}

	// Quiet list
	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "list", testFlagQuiet},
		"",
	)
	if code != ExitOK || stdout != "" {
		t.Fatalf("config --project list --quiet = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}
}

func TestConfigProject_DryRunJSONDoesNotMutateManifest(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Dry-run JSON set
	code, stdout, stderr := runTestCLI(
		t,
		[]string{
			testHomeArg, homeDir, "-C", projDir,
			testCmdConfig, testProjectArg, configSubSet, schema.KeyIgnoreMode, schema.IgnoreModeGitignore,
			testFlagDryRun, "--json",
		},
		"",
	)
	if code != ExitOK {
		t.Fatalf("config --project set --dry-run --json = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	var dryEnv MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &dryEnv); err != nil {
		t.Fatalf("unmarshal dry-run envelope: %v", err)
	}

	if !dryEnv.DryRun || len(dryEnv.Actions) == 0 {
		t.Fatalf("unexpected dry-run envelope: %+v", dryEnv)
	}

	mAfterDry, loadErr := schema.LoadManifest(filepath.Join(projDir, "ars.json"))
	if loadErr != nil || mAfterDry.IgnoreMode != nil {
		t.Fatalf("dry-run should not mutate ars.json ignoreMode: m=%+v err=%v", mAfterDry, loadErr)
	}
}

func TestConfigProject_VerboseAndPreflight(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Verbose set exclude outside Git repo logs skipped info/exclude no-op
	code, _, stderr := runTestCLI(
		t,
		[]string{
			testHomeArg, homeDir, "-C", projDir,
			testCmdConfig, testProjectArg, configSubSet, schema.KeyIgnoreMode, "exclude", testVerboseFlag,
		},
		"",
	)
	if code != ExitOK || !strings.Contains(stderr, "skipping git info/exclude hygiene") {
		t.Fatalf("verbose non-git exclude set = (code=%d, err=%q)", code, stderr)
	}

	// Idempotent set & unset
	code, stdout, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubSet, schema.KeyIgnoreMode, "exclude"},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "unchanged") {
		t.Fatalf("idempotent set = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// Unset then idempotent unset.
	code, _, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "unset", schema.KeyIgnoreMode},
		"",
	)
	if code != ExitOK {
		t.Fatalf("first unset exit = %d (err=%q)", code, stderr)
	}

	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "unset", schema.KeyIgnoreMode},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "already unset") {
		t.Fatalf("idempotent unset = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}
}

func TestConfigProject_SymlinkGitignorePreflight(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Preflight prevents writing ars.json when .gitignore is a symlink
	extFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(extFile, []byte("x\n"), 0o600); err != nil {
		t.Fatalf("write ext: %v", err)
	}

	if err := os.Symlink(extFile, filepath.Join(projDir, ".gitignore")); err != nil {
		t.Fatalf("symlink .gitignore: %v", err)
	}

	code, _, _ := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubSet, schema.KeyIgnoreMode, schema.IgnoreModeGitignore},
		"",
	)
	if code != ExitRuntime {
		t.Fatalf("symlink .gitignore set exit = %d, want 1", code)
	}

	m, err := schema.LoadManifest(filepath.Join(projDir, "ars.json"))
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	if m.IgnoreMode != nil && *m.IgnoreMode == schema.IgnoreModeGitignore {
		t.Fatalf("ars.json should not have been updated to gitignore on preflight failure")
	}
}

func TestConfigProject_HumanGetPathJSONAndUnknownSubcommand(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Human get
	code, stdout, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, configSubGet, schema.KeyIgnoreMode},
		"",
	)
	if code != ExitOK || strings.TrimSpace(stdout) != schema.IgnoreModeExclude {
		t.Fatalf("config --project get = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// path --json
	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "path", testJSONArg},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "ars.json") {
		t.Fatalf("config --project path --json = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// Human dry-run & quiet set
	code, stdout, stderr = runTestCLI(
		t,
		[]string{
			testHomeArg, homeDir, "-C", projDir,
			testCmdConfig, testProjectArg, configSubSet, schema.KeyIgnoreMode, schema.IgnoreModeGitignore,
			testFlagDryRun,
		},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "[dry-run]") {
		t.Fatalf("config --project set --dry-run = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	code, stdout, stderr = runTestCLI(
		t,
		[]string{
			testHomeArg, homeDir, "-C", projDir,
			testCmdConfig, testProjectArg, configSubSet, schema.KeyIgnoreMode, schema.IgnoreModeNone,
			testFlagQuiet,
		},
		"",
	)
	if code != ExitOK || stdout != "" {
		t.Fatalf("config --project set --quiet = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// Unknown subcommand -> exit 2
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "bogus"}, "")
	if code != ExitUsage || !strings.Contains(stderr, "unknown config subcommand") {
		t.Fatalf("config --project bogus = (code=%d, stderr=%q), want exit 2", code, stderr)
	}
}
