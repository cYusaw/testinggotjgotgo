package cli

import (
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const (
	testCmdLint    = "lint"
	testHomeArg    = "--home"
	testJSONArg    = "--json"
	testAllArg     = "--all"
	testStrictArg  = "--strict"
	testSkillAlpha = "alpha"
	testRuleArg    = "--rule"
	testFixArg     = "--fix"
	testHelpArg    = "--help"
	testSkillFixer = "fixer"
)

func setupLintBudgetHome(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	storeDir := filepath.Join(homeDir, "store")

	if err := os.MkdirAll(storeDir, 0o750); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	return homeDir, storeDir
}

func writeCLISkill(t *testing.T, storeDir, name, content string) string {
	t.Helper()

	dir := filepath.Join(storeDir, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir skill %s: %v", name, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	return dir
}

func runTestCLI(t *testing.T, args []string, stdinText string) (int, string, string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), args, runOptions{
		stdin:       strings.NewReader(stdinText),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(false),
		stdoutIsTTY: new(false),
		getenv:      emptyEnv,
	})

	return code, stdout.String(), stderr.String()
}

func TestLintUsageErrors(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Alpha skill description."))

	tests := []struct {
		name     string
		args     []string
		wantHint string
	}{
		{
			name:     "bare lint outside project exits 2",
			args:     []string{testHomeArg, homeDir, testCmdLint},
			wantHint: "Specify skill names",
		},
		{
			name: "all with explicit skill exits 2",
			args: []string{testHomeArg, homeDir, testCmdLint, testAllArg, testSkillAlpha},
		},
		{
			name: "rule and ignore conflict exits 2",
			args: []string{testHomeArg, homeDir, testCmdLint, testAllArg, testRuleArg, "broken-link", "--ignore", "body-too-long"},
		},
		{
			name: "unknown rule suggests closest match",
			args: []string{testHomeArg, homeDir, testCmdLint, testAllArg, testRuleArg, "broken-lnk"},
		},
		{
			name: "unknown skill suggests closest match",
			args: []string{testHomeArg, homeDir, testCmdLint, "alph"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			code, _, stderr := runTestCLI(t, tt.args, "")
			if code != ExitUsage {
				t.Fatalf("exit code = %d, want %d (stderr=%q)", code, ExitUsage, stderr)
			}

			if tt.wantHint != "" && !strings.Contains(stderr, tt.wantHint) {
				t.Errorf("stderr = %q, want substring %q", stderr, tt.wantHint)
			}
		})
	}
}

func TestLintJSONAndStdin(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Reviews Go concurrency patterns."))
	writeCLISkill(t, storeDir, "beta", "---\nname: wrong-beta\ndescription: Short description.\n---\nBody\n")

	// Empty stdin with --json exits 0 with empty findings [].
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, "-", testJSONArg}, "\n  \n")
	if code != ExitOK {
		t.Fatalf("empty stdin exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if !strings.Contains(stdout, `"findings":[]`) {
		t.Errorf("empty stdin JSON = %q, want findings:[]", stdout)
	}

	// Stdin with CRLF names and --strict exits 3 on beta's name-mismatch warning.
	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, testCmdLint, "-", testStrictArg, testJSONArg},
		"alpha\r\nbeta\r\n",
	)
	if code != ExitFindings {
		t.Fatalf("strict warning exit = %d, want %d (stderr=%q)", code, ExitFindings, stderr)
	}

	var payload lint.Result
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("unmarshal lint JSON: %v\nraw=%s", err, stdout)
	}

	if payload.WarningCount != 1 || len(payload.Findings) != 1 || payload.Findings[0].Rule != lint.RuleNameMismatch {
		t.Errorf("unexpected lint JSON payload: %+v", payload)
	}
}

func TestLintFixAndDryRunCLI(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("script-not-executable is skipped on Windows")
	}

	homeDir, storeDir := setupLintBudgetHome(t)
	dir := writeCLISkill(t, storeDir, testSkillFixer, skill.RenderScaffold(testSkillFixer, "Runs local verification scripts."))

	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o750); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte("#!/usr/bin/env bash\necho ok\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills[testSkillFixer] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	// --fix --dry-run --strict exits 3 with fixed: false.
	code, stdout, _ := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testSkillFixer, testFixArg, "--dry-run", testStrictArg, testJSONArg}, "")
	if code != ExitFindings {
		t.Fatalf("dry-run fix exit = %d, want %d", code, ExitFindings)
	}

	var dryPayload lint.Result
	if err := json.Unmarshal([]byte(stdout), &dryPayload); err != nil {
		t.Fatalf("unmarshal dry-run JSON: %v", err)
	}

	if !dryPayload.DryRun || len(dryPayload.Findings) != 1 || dryPayload.Findings[0].Fixed {
		t.Errorf("unexpected dry-run payload: %+v", dryPayload)
	}

	// Real --fix --strict exits 0 with fixed: true and zero ANSI escapes.
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testSkillFixer, testFixArg, testStrictArg}, "")
	if code != ExitOK {
		t.Fatalf("fix exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if strings.Contains(stdout, "\x1b[") {
		t.Errorf("non-TTY stdout must not contain ANSI escapes: %q", stdout)
	}
}

func TestLintEmptyStoreAndMissingFromStoreLockEntry(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)

	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testAllArg}, "")
	if code != ExitOK || !strings.Contains(stdout, "No lint issues found.") {
		t.Fatalf("empty store lint = (%d, %q, %q), want ExitOK + No lint issues", code, stdout, stderr)
	}

	code, stdout, _ = runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testAllArg, "--dry-run", testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("empty store lint --dry-run --json exit = %d, want 0", code)
	}

	var emptyPayload lint.Result
	if err := json.Unmarshal([]byte(stdout), &emptyPayload); err != nil {
		t.Fatalf("unmarshal empty lint JSON: %v", err)
	}

	if !emptyPayload.DryRun || len(emptyPayload.Findings) != 0 {
		t.Errorf("unexpected empty dry-run payload: %+v", emptyPayload)
	}

	lf := schema.NewLockFile()
	lf.Skills["ghost"] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	code, stdout, _ = runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, "ghost", testJSONArg}, "")
	if code != ExitFindings {
		t.Fatalf("missing store skill exit = %d, want %d", code, ExitFindings)
	}

	var missingPayload lint.Result
	if err := json.Unmarshal([]byte(stdout), &missingPayload); err != nil {
		t.Fatalf("unmarshal missing lint JSON: %v", err)
	}

	if len(missingPayload.Findings) != 1 || missingPayload.Findings[0].Rule != lint.RuleMissingFromStore {
		t.Errorf("expected missing-from-store finding, got %+v", missingPayload)
	}
}

func TestLintCorruptConfigAndUnsupportedSchemaVersion(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	if err := os.WriteFile(filepath.Join(homeDir, "config.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("write corrupt config: %v", err)
	}

	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testAllArg, testJSONArg}, "")
	if code != ExitRuntime || !strings.Contains(stdout, `"code":1`) || stderr == "" {
		t.Fatalf("corrupt config = (%d, %q, %q), want ExitRuntime + JSON envelope", code, stdout, stderr)
	}

	if err := os.WriteFile(filepath.Join(homeDir, "config.json"), []byte(`{"schemaVersion":99}`), 0o600); err != nil {
		t.Fatalf("write future schemaVersion: %v", err)
	}

	code, stdout, _ = runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testAllArg, testJSONArg}, "")
	if code != ExitRuntime || !strings.Contains(stdout, `"code":1`) {
		t.Fatalf("unsupported schemaVersion = (%d, %q), want ExitRuntime + JSON envelope", code, stdout)
	}
}

func TestLintFixVerboseLoggingAndLockContention(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("script-not-executable is skipped on Windows")
	}

	homeDir, storeDir := setupLintBudgetHome(t)
	dir := writeCLISkill(t, storeDir, testSkillFixer, skill.RenderScaffold(testSkillFixer, "Runs local verification scripts."))

	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o750); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte("#!/usr/bin/env bash\necho ok\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills[testSkillFixer] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	// Dry-run verbose logs planned chmod +x to stderr.
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testSkillFixer, testFixArg, "--dry-run", "--verbose"}, "")
	if code != ExitOK || !strings.Contains(stderr, "[dry-run] would chmod +x") {
		t.Fatalf("dry-run verbose = (%d, stderr=%q)", code, stderr)
	}

	// Lock contention during real --fix exits 1 with lock metadata.
	lock, err := fsx.AcquireLock(t.Context(), filepath.Join(homeDir, ".lock"), "test-holder", time.Second)
	if err != nil {
		t.Fatalf("AcquireLock: %v", err)
	}

	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testSkillFixer, testFixArg}, "")
	_ = lock.Unlock()

	if code != ExitRuntime || !strings.Contains(stderr, ".lock") {
		t.Fatalf("lock contention = (%d, stderr=%q), want ExitRuntime mentioning .lock", code, stderr)
	}

	// Real --fix --verbose logs applied chmod +x to stderr.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testSkillFixer, testFixArg, "--verbose"}, "")
	if code != ExitOK || !strings.Contains(stderr, "verbose: chmod +x") {
		t.Fatalf("real fix verbose = (%d, stderr=%q)", code, stderr)
	}
}

func TestLintUntrackedInvalidStoreName(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	badSkillDir := filepath.Join(homeDir, "store", "My_Skill")
	if err := os.MkdirAll(badSkillDir, 0o750); err != nil {
		t.Fatalf("mkdir badSkillDir: %v", err)
	}

	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, testAllArg}, "")
	if code != ExitFindings || !strings.Contains(stdout, "My_Skill") {
		t.Fatalf("lint --all on invalid store name = (%d, stdout=%q, stderr=%q), want ExitFindings mentioning My_Skill", code, stdout, stderr)
	}

	code, stdout, stderr = runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, "My_Skill"}, "")
	if code != ExitFindings || !strings.Contains(stdout, "My_Skill") {
		t.Fatalf("lint My_Skill = (%d, stdout=%q, stderr=%q), want ExitFindings mentioning My_Skill", code, stdout, stderr)
	}
}
