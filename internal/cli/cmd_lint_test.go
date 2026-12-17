package cli

import (
	"ars/internal/lint"
	"ars/internal/schema"
	"ars/internal/skill"
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	testCmdLint    = "lint"
	testHomeArg    = "--home"
	testJSONArg    = "--json"
	testAllArg     = "--all"
	testStrictArg  = "--strict"
	testSkillAlpha = "alpha"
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
			args: []string{testHomeArg, homeDir, testCmdLint, testAllArg, "--rule", "broken-link", "--ignore", "body-too-long"},
		},
		{
			name: "unknown rule suggests closest match",
			args: []string{testHomeArg, homeDir, testCmdLint, testAllArg, "--rule", "broken-lnk"},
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
	dir := writeCLISkill(t, storeDir, "fixer", skill.RenderScaffold("fixer", "Runs local verification scripts."))

	if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o750); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "scripts", "check.sh"), []byte("#!/usr/bin/env bash\necho ok\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills["fixer"] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	// --fix --dry-run --strict exits 3 with fixed: false.
	code, stdout, _ := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, "fixer", "--fix", "--dry-run", testStrictArg, testJSONArg}, "")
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
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdLint, "fixer", "--fix", testStrictArg}, "")
	if code != ExitOK {
		t.Fatalf("fix exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if strings.Contains(stdout, "\x1b[") {
		t.Errorf("non-TTY stdout must not contain ANSI escapes: %q", stdout)
	}
}
