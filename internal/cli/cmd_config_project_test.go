package cli

import (
	"ars/internal/project"
	"ars/internal/schema"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigProject_LifecycleAndHygieneRefresh(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()
	initCLIGitRepo(t, projDir)

	// Outside project exits 2.
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "get", schema.KeyIgnoreMode}, "")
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
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "set", schema.KeyIgnoreMode, "gitignore"}, "")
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
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "get", schema.KeyIgnoreMode, testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("config --project get json exit = %d (stderr=%q)", code, stderr)
	}

	var getOut ConfigGetOutput
	if err := json.Unmarshal([]byte(stdout), &getOut); err != nil {
		t.Fatalf("unmarshal get json: %v\n%s", err, stdout)
	}

	if getOut.Value != "gitignore" || getOut.Source != "project" {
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

	cases := [][]string{
		{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "get", "editor"},
		{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "set", "defaultTargets", testTargetAgents},
		{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "add", "defaultTargets", ".claude/skills"},
		{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "rm", "defaultTargets", testTargetAgents},
		{testHomeArg, homeDir, "-C", projDir, testCmdConfig, testProjectArg, "set", schema.KeyIgnoreMode, "bogus"},
	}

	for _, args := range cases {
		code, _, stderr := runTestCLI(t, args, "")
		if code != ExitUsage {
			t.Fatalf("args %v exit = %d, want 2 (stderr=%q)", args, code, stderr)
		}
	}
}
