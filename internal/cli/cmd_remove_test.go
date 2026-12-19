package cli

import (
	"encoding/json/v2"
	"strings"
	"testing"
)

func TestCLI_RemoveAliasStdinAndEmptyNoOp(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	for _, name := range []string{"skill-a", "skill-b"} {
		code, _, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdNewName, name}, "", false)
		if code != ExitOK {
			t.Fatalf("new %s exit = %d, stderr=%s", name, code, stderr)
		}
	}

	// Empty stdin "-" with --json is a clean exit 0 no-op.
	code, stdout, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdRemoveName, "-", testJSONArg}, "\n  \n", false)
	if code != ExitOK {
		t.Fatalf("remove - (empty) exit = %d, stderr=%s", code, stderr)
	}

	var emptyEnv MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &emptyEnv); err != nil {
		t.Fatalf("unmarshal empty remove json: %v\n%s", err, stdout)
	}

	if emptyEnv.Command != cmdRemoveName || len(emptyEnv.Actions) != 0 {
		t.Fatalf("expected empty actions, got %+v", emptyEnv)
	}

	// Pipe skills via "rm -" (alias) with --dry-run.
	code, stdout, stderr = runCLIForTest(
		t,
		[]string{testFlagHome, homeDir, "rm", "-", testFlagDryRun},
		"skill-a\r\nskill-b\n",
		false,
	)
	if code != ExitOK {
		t.Fatalf("rm - --dry-run exit = %d, stderr=%s", code, stderr)
	}

	if !strings.Contains(stdout, `[dry-run] Would remove "skill-a"`) ||
		!strings.Contains(stdout, `[dry-run] Would remove "skill-b"`) {
		t.Fatalf("unexpected dry-run stdout:\n%s", stdout)
	}

	// Actually remove via "rm -" and verify undo hint.
	code, stdout, stderr = runCLIForTest(t, []string{testFlagHome, homeDir, "rm", "-"}, "skill-a\n", false)
	if code != ExitOK {
		t.Fatalf("rm - exit = %d, stderr=%s", code, stderr)
	}

	if !strings.Contains(stdout, "undo with 'ars restore skill-a'") {
		t.Fatalf("expected restore hint in stdout:\n%s", stdout)
	}
}

func TestCLI_RemoveReferenceGuardAndExitCodes(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	// Non-TTY with no args exits 2.
	code, _, _ := runCLIForTest(t, []string{testFlagHome, homeDir, cmdRemoveName}, "", false)
	if code != ExitUsage {
		t.Fatalf("remove (no args non-TTY) exit = %d, want 2", code)
	}

	// All unknown exits 2.
	code, _, _ = runCLIForTest(t, []string{testFlagHome, homeDir, cmdRemoveName, "nonexistent-skill"}, "", false)
	if code != ExitUsage {
		t.Fatalf("remove (all unknown) exit = %d, want 2", code)
	}

	// Create project and enable a skill.
	if c, _, errOut := runCLIForTest(t, []string{testFlagHome, homeDir, "-C", projDir, testCmdInit}, "", false); c != ExitOK {
		t.Fatalf("init failed: %d %s", c, errOut)
	}

	if c, _, errOut := runCLIForTest(t, []string{testFlagHome, homeDir, "-C", projDir, cmdNewName, "used-skill", testFlagEnable}, "", false); c != ExitOK {
		t.Fatalf("new --enable failed: %d %s", c, errOut)
	}

	// Removing referenced skill without --force exits 3 with detach hint.
	code, _, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdRemoveName, "used-skill"}, "", false)
	if code != ExitFindings || !strings.Contains(stderr, "disable used-skill") {
		t.Fatalf("remove referenced exit = %d, stderr=%s (want exit 3 + detach hint)", code, stderr)
	}

	// Removing referenced skill with --force exits 0 and reports affected count.
	code, stdout, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdRemoveName, "used-skill", testFlagForce}, "", false)
	if code != ExitOK || !strings.Contains(stdout, "Affected: 1 registered project(s)") {
		t.Fatalf("remove --force exit = %d, stdout=%s, stderr=%s", code, stdout, stderr)
	}
}

func TestCLI_RemoveTTYPicker(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if c, _, errOut := runCLIForTest(t, []string{testFlagHome, homeDir, cmdNewName, "pick-me"}, "", false); c != ExitOK {
		t.Fatalf("new pick-me failed: %d %s", c, errOut)
	}

	code, stdout, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdRemoveName}, "1\n", true)
	if code != ExitOK || !strings.Contains(stdout, `Removed "pick-me"`) {
		t.Fatalf("remove TTY picker exit = %d, stdout=%s, stderr=%s", code, stdout, stderr)
	}
}

func TestCLI_RemovePartialFailureStdinTTYAndBlockedJSON(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	if c, _, errOut := runCLIForTest(t, []string{testFlagHome, homeDir, cmdNewName, "valid-skill"}, "", false); c != ExitOK {
		t.Fatalf("new valid-skill failed: %d %s", c, errOut)
	}

	// "-" on a TTY exits 2.
	if c, _, _ := runCLIForTest(t, []string{testFlagHome, homeDir, cmdRemoveName, "-"}, "", true); c != ExitUsage {
		t.Fatalf("remove - on TTY exit = %d, want 2", c)
	}

	// Partial failure (1 valid + 1 unknown) exits 3 while removing valid-skill.
	code, stdout, stderr := runCLIForTest(
		t,
		[]string{testFlagHome, homeDir, cmdRemoveName, "valid-skill", "missing-skill"},
		"",
		false,
	)
	if code != ExitFindings || !strings.Contains(stdout, `Removed "valid-skill"`) {
		t.Fatalf("remove partial exit = %d, stdout=%s, stderr=%s", code, stdout, stderr)
	}

	// Blocked remove with --json emits MutatingEnvelope and exits 3.
	if c, _, errOut := runCLIForTest(t, []string{testFlagHome, homeDir, "-C", projDir, testCmdInit}, "", false); c != ExitOK {
		t.Fatalf("init failed: %d %s", c, errOut)
	}

	if c, _, errOut := runCLIForTest(t, []string{testFlagHome, homeDir, "-C", projDir, cmdNewName, "pinned-skill", testFlagEnable}, "", false); c != ExitOK {
		t.Fatalf("new --enable failed: %d %s", c, errOut)
	}

	code, stdout, _ = runCLIForTest(t, []string{testFlagHome, homeDir, cmdRemoveName, "pinned-skill", testJSONArg}, "", false)
	if code != ExitFindings {
		t.Fatalf("blocked remove --json exit = %d, want 3", code)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal blocked remove json: %v\n%s", err, stdout)
	}

	if len(env.Errors) == 0 {
		t.Fatalf("expected non-empty errors in blocked remove json: %+v", env)
	}
}

func TestCLI_RemoveForceJSONProjectsAndVerbose(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	if c, _, errOut := runCLIForTest(t, []string{testFlagHome, homeDir, "-C", projDir, testCmdInit}, "", false); c != ExitOK {
		t.Fatalf("init failed: %d %s", c, errOut)
	}

	if c, _, errOut := runCLIForTest(t, []string{testFlagHome, homeDir, "-C", projDir, cmdNewName, "proj-skill", testFlagEnable}, "", false); c != ExitOK {
		t.Fatalf("new --enable failed: %d %s", c, errOut)
	}

	code, stdout, stderr := runCLIForTest(
		t,
		[]string{testFlagHome, homeDir, cmdRemoveName, "proj-skill", testFlagForce, testJSONArg, testVerboseFlag},
		"",
		false,
	)
	if code != ExitOK {
		t.Fatalf("remove --force --json --verbose exit = %d, stdout=%s, stderr=%s", code, stdout, stderr)
	}

	if !strings.Contains(stderr, "verbose:") {
		t.Fatalf("expected verbose library action on stderr, got:\n%s", stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal remove --force json: %v\n%s", err, stdout)
	}

	if len(env.Projects) != 1 {
		t.Fatalf("expected 1 affected project in envelope.Projects, got %+v", env.Projects)
	}

	if env.Projects[0].Status != projectStatusConflict || !strings.Contains(env.Projects[0].Detail, "proj-skill") {
		t.Fatalf("unexpected affected project entry: %+v", env.Projects[0])
	}
}
