package cli

import (
	"ars/internal/project"
	"ars/internal/schema"
	"ars/internal/skill"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTargets_ListAddRmAndEmptyDirHandling(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Reviews Go concurrency patterns."))

	projDir := t.TempDir()
	initCLIGitRepo(t, projDir)

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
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

	// Add target via alias "target".
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, "target", "add", ".claude/skills", testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("target add exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	if _, err := os.Readlink(filepath.Join(projDir, ".claude", "skills", testSkillAlpha)); err != nil {
		t.Fatalf("expected alpha symlink in .claude/skills: %v", err)
	}

	// List targets JSON.
	code, stdout, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("targets list exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	var listOut TargetsListOutput
	if err := json.Unmarshal([]byte(stdout), &listOut); err != nil {
		t.Fatalf("unmarshal targets list: %v\n%s", err, stdout)
	}

	if len(listOut.Targets) != 2 {
		t.Fatalf("len(targets) = %d, want 2 (%+v)", len(listOut.Targets), listOut.Targets)
	}

	assertTargetsRemoveBehavior(t, homeDir, projDir)
}

func assertTargetsRemoveBehavior(t *testing.T, homeDir, projDir string) {
	t.Helper()

	// Remove empty target directory (.claude/skills) -> dir deleted.
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "rm", ".claude/skills"}, "")
	if code != ExitOK {
		t.Fatalf("targets rm empty exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if _, statErr := os.Stat(filepath.Join(projDir, ".claude", "skills")); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty .claude/skills dir to be deleted, stat err=%v", statErr)
	}

	// Place unmanaged file in .agents/skills -> remove preserves dir and warns empty targets.
	agentsDir := filepath.Join(projDir, ".agents", "skills")
	if err := os.MkdirAll(agentsDir, 0o750); err != nil {
		t.Fatalf("mkdir agentsDir: %v", err)
	}

	keepFile := filepath.Join(agentsDir, "notes.txt")
	if err := os.WriteFile(keepFile, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write keepFile: %v", err)
	}

	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "remove", testTargetAgents}, "")
	if code != ExitOK {
		t.Fatalf("targets remove non-empty exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if _, statErr := os.Stat(keepFile); statErr != nil {
		t.Fatalf("unmanaged file should be preserved: %v", statErr)
	}

	if !strings.Contains(stderr, "targets is now empty") {
		t.Fatalf("stderr = %q, want empty-targets warning", stderr)
	}
}

func TestTargets_ErrorsAndPartialFailure(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	// Outside project exits 2 with Run 'ars init'.
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets}, "")
	if code != ExitUsage || !strings.Contains(stderr, "Run 'ars init'") {
		t.Fatalf("outside project = (code=%d, stderr=%q), want exit 2 + Run 'ars init'", code, stderr)
	}

	if code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Zero matched targets on rm -> exit 2 with fuzzy suggestion.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "rm", ".agents/skils"}, "")
	if code != ExitUsage || !strings.Contains(stderr, testTargetAgents) {
		t.Fatalf("unknown target rm = (code=%d, stderr=%q), want exit 2 + suggestion", code, stderr)
	}

	// Partial match on rm -> removes matched and exits 3.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "rm", testTargetAgents, ".missing/skills"}, "")
	if code != ExitFindings {
		t.Fatalf("partial rm exit = %d, want 3 (stderr=%q)", code, stderr)
	}
}

func TestTargets_InvalidPathFailsPreLockWithoutCreatingHome(t *testing.T) {
	t.Parallel()

	projDir := t.TempDir()
	freshHome := filepath.Join(t.TempDir(), "ars-home-uncreated")

	code, _, stderr := runTestCLI(
		t,
		[]string{testHomeArg, freshHome, "-C", projDir, testCmdTargets, "add", "../escape"},
		"",
	)
	if code != ExitUsage {
		t.Fatalf("invalid target add exit = %d, want 2 (stderr=%q)", code, stderr)
	}

	if _, err := os.Stat(freshHome); !os.IsNotExist(err) {
		t.Fatalf("expected %s not to be created on invalid target path", freshHome)
	}
}
