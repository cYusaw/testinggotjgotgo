package cli

import (
	"ars/internal/project"
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testProfileDev = "dev"

func TestProfileCLICreateListAndShow(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, testSkillAlpha}, ExitOK)

	stdout, _ := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, flagProfile, profileSubCreate, testProfileCore, "--from-project",
	}, ExitOK)
	if !strings.Contains(stdout, `Created profile "core"`) {
		t.Fatalf("unexpected stdout: %q", stdout)
	}

	// Duplicate create exits 3 with JSON MutatingEnvelope.
	stdout, _ = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, testJSONArg, flagProfile, profileSubCreate, testProfileCore,
	}, ExitFindings)

	var dupEnv MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &dupEnv); err != nil {
		t.Fatalf("unmarshal duplicate envelope: %v", err)
	}

	if len(dupEnv.Errors) == 0 {
		t.Fatalf("expected error in envelope, got %+v", dupEnv)
	}

	// Bare "ars profiles --json" defaults to list.
	stdout, _ = mustRunCLIExit(t, []string{testFlagHome, homeDir, testJSONArg, "profiles"}, ExitOK)

	var listOut ProfileListOutput
	if err := json.Unmarshal([]byte(stdout), &listOut); err != nil {
		t.Fatalf("unmarshal ProfileListOutput: %v", err)
	}

	if len(listOut.Profiles) != 1 || listOut.Profiles[0].Name != testProfileCore {
		t.Fatalf("unexpected ProfileListOutput: %+v", listOut)
	}

	// Attach core to project, then check "profile show core --json".
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-p", testProfileCore}, ExitOK)

	stdout, _ = mustRunCLIExit(t, []string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubShow, testProfileCore}, ExitOK)

	var showOut project.ProfileShowResult
	if err := json.Unmarshal([]byte(stdout), &showOut); err != nil {
		t.Fatalf("unmarshal ProfileShowResult: %v", err)
	}

	if showOut.Name != testProfileCore || len(showOut.Skills) != 1 || !showOut.Skills[0].Installed || len(showOut.Projects) != 1 {
		t.Fatalf("unexpected ProfileShowResult: %+v", showOut)
	}
}

func TestProfileCLIAddRmAndDeleteGuard(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha}, ExitOK)
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-p", testProfileCore}, ExitOK)

	// profile add uninstalled skill emits note and sync hint.
	stdout, stderr := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileCore, "uninstalled-one",
	}, ExitOK)

	if !strings.Contains(stderr, "Note: 'uninstalled-one' is not installed yet; install with 'ars add'") {
		t.Fatalf("expected uninstalled note on stderr, got:\n%s", stderr)
	}

	if !strings.Contains(stdout, "ars sync --all-projects --refresh-snapshots") {
		t.Fatalf("expected sync hint on stdout, got:\n%s", stdout)
	}

	// profile remove (alias) non-member is idempotent no-op exit 0.
	_, stderr = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, flagProfile, profileSubRemove, testProfileCore, "never-existed",
	}, ExitOK)
	if !strings.Contains(stderr, "not in profile 'core'") {
		t.Fatalf("expected non-member note on stderr, got:\n%s", stderr)
	}

	// profile delete refuses while referenced by projDir (exit 3) with detach hint.
	_, stderr = mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubDelete, testProfileCore}, ExitFindings)
	if !strings.Contains(stderr, "disable -p core") || !strings.Contains(stderr, "--force") {
		t.Fatalf("expected detach hint on stderr, got:\n%s", stderr)
	}

	// Delete projDir so entry becomes stale -> delete succeeds with doctor hint.
	if err := os.RemoveAll(projDir); err != nil {
		t.Fatalf("RemoveAll projDir: %v", err)
	}

	_, stderr = mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubDelete, testProfileCore}, ExitOK)
	if !strings.Contains(stderr, "ars doctor --fix") {
		t.Fatalf("expected ars doctor --fix hint on stderr, got:\n%s", stderr)
	}
}

func TestProfileCLIUnknownProfileBeforeEmptyStdinAndTTYPicker(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupActivateCLITest(t)

	// Unknown profile with empty "-" stdin MUST exit 2 (not 0).
	var stdoutBuf, stderrBuf bytes.Buffer

	code := runWithOptions(t.Context(), []string{testFlagHome, homeDir, flagProfile, profileSubAdd, "unknown-prof", "-"}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdoutBuf,
		stderr:      &stderrBuf,
		stdinIsTTY:  new(false),
		stdoutIsTTY: new(false),
	})
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage (2) for unknown profile + empty stdin, got %d (stderr=%s)", code, stderrBuf.String())
	}

	// Create empty profile, then add via TTY picker (selecting item 1: alpha).
	mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileDev}, ExitOK)

	stdoutBuf.Reset()
	stderrBuf.Reset()

	code = runWithOptions(t.Context(), []string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDev}, runOptions{
		stdin:       strings.NewReader("1\n"),
		stdout:      &stdoutBuf,
		stderr:      &stderrBuf,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
	})
	if code != ExitOK {
		t.Fatalf("TTY picker profile add failed (%d): %s", code, stderrBuf.String())
	}

	// Non-TTY profile rm without args exits 2.
	mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubRm, testProfileDev}, ExitUsage)

	// --from-project combined with skill args exits 2.
	mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubCreate, "p2", testSkillAlpha, "--from-project"}, ExitUsage)

	// --from-project outside a project exits 2 with Run 'ars init'.
	outsideDir := t.TempDir()
	_, stderr := mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", outsideDir, flagProfile, profileSubCreate, "p2", "--from-project"}, ExitUsage)

	if !strings.Contains(stderr, "Run 'ars init'") {
		t.Fatalf("expected Run 'ars init' hint, got stderr=%s", stderr)
	}

	// Dry-run profile delete does not delete config.json entry.
	stdout, _ := mustRunCLIExit(t, []string{testFlagHome, homeDir, testFlagDryRun, flagProfile, profileSubDelete, testProfileDev}, ExitOK)
	if !strings.Contains(stdout, "[dry-run] Deleted profile") {
		t.Fatalf("expected dry-run delete message, got stdout=%q", stdout)
	}

	if _, err := project.ShowProfile(homeDir, testProfileDev); err != nil {
		t.Fatalf("dry-run delete must not remove profile: %v", err)
	}

	// Empty stdin on valid profile add exits 0 cleanly.
	stdoutBuf.Reset()
	stderrBuf.Reset()

	code = runWithOptions(t.Context(), []string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDev, "-"}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdoutBuf,
		stderr:      &stderrBuf,
		stdinIsTTY:  new(false),
		stdoutIsTTY: new(false),
	})
	if code != ExitOK {
		t.Fatalf("expected ExitOK (0) for valid profile + empty stdin, got %d (stderr=%s)", code, stderrBuf.String())
	}

	if _, err := os.Stat(filepath.Join(homeDir, "config.json")); err != nil {
		t.Fatalf("expected config.json to exist: %v", err)
	}
}
