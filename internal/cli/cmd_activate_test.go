package cli

import (
	"ars/internal/project"
	"ars/internal/schema"
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupActivateCLITest(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initCLIGitRepo(t, projDir)

	storeDir := filepath.Join(homeDir, project.StoreDirName)
	writeCLISkill(t, storeDir, testSkillAlpha, "---\nname: alpha\ndescription: Alpha skill description\n---\n\nBody.\n")
	writeCLISkill(t, storeDir, "beta", "---\nname: beta\ndescription: Beta skill description\n---\n\nBody.\n")

	lf := schema.NewLockFile()
	lf.Skills[testSkillAlpha] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: "https://github.com/acme/skills.git",
	}
	lf.Skills["beta"] = schema.LockEntry{
		Kind: schema.KindLocal,
	}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	code, _, stderr := runTestCLI(t, []string{testFlagHome, homeDir, "-C", projDir, "init"}, "")
	if code != ExitOK {
		t.Fatalf("init failed (%d): %s", code, stderr)
	}

	return homeDir, projDir
}

func mustRunCLIExit(t *testing.T, args []string, wantCode int) (string, string) {
	t.Helper()

	code, stdout, stderr := runTestCLI(t, args, "")
	if code != wantCode {
		t.Fatalf("ars %v: exit=%d, want %d\nstdout=%s\nstderr=%s", args, code, wantCode, stdout, stderr)
	}

	return stdout, stderr
}

func TestEnableDisableCLIDryRunAndQuiet(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	stdout, stderr := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testFlagDryRun, cmdEnableName, "beta",
	}, ExitOK)

	if !strings.Contains(stdout, "[dry-run] Metadata budget:") {
		t.Fatalf("expected dry-run budget delta in stdout, got:\n%s", stdout)
	}

	wantNote := "Note: 'beta' is local (no remote source); teammates cannot install it via 'ars sync --fetch'."
	if !strings.Contains(stderr, wantNote) {
		t.Fatalf("expected portability note on stderr, got:\n%s", stderr)
	}

	if _, err := os.Lstat(filepath.Join(projDir, ".agents", "skills", "beta")); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not create symlink, err=%v", err)
	}

	stdout, stderr = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, "--quiet", cmdEnableName, "beta",
	}, ExitOK)
	if stdout != "" || stderr != "" {
		t.Fatalf("expected empty stdout/stderr under --quiet, got stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestEnableDisableCLIJSONEnvelope(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	stdout, _ := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdEnableName, testSkillAlpha,
	}, ExitOK)

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal MutatingEnvelope: %v\nraw: %s", err, stdout)
	}

	if env.Command != cmdEnableName || env.DryRun || len(env.Actions) == 0 || len(env.Errors) != 0 {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	stdout, _ = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdDisableName, testSkillAlpha,
	}, ExitOK)

	var disEnv MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &disEnv); err != nil {
		t.Fatalf("unmarshal disable envelope: %v", err)
	}

	if disEnv.Command != cmdDisableName || len(disEnv.Actions) == 0 {
		t.Fatalf("unexpected disable envelope: %+v", disEnv)
	}
}

func TestEnableDisableCLINonTTYAndStdinAndTTYPicker(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	// Non-TTY with no args exits 2.
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName}, ExitUsage)

	// --json with no args exits 2 even on TTY.
	var stdoutBuf, stderrBuf bytes.Buffer

	code := runWithOptions(t.Context(), []string{testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdEnableName}, runOptions{
		stdin:       strings.NewReader("1\n"),
		stdout:      &stdoutBuf,
		stderr:      &stderrBuf,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(false),
	})
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage (2) for --json enable without args, got %d", code)
	}

	// Empty stdin with "-" is a clean no-op exit 0.
	stdoutBuf.Reset()
	stderrBuf.Reset()

	code = runWithOptions(t.Context(), []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-"}, runOptions{
		stdin:       strings.NewReader("\n   \n"),
		stdout:      &stdoutBuf,
		stderr:      &stderrBuf,
		stdinIsTTY:  new(false),
		stdoutIsTTY: new(false),
	})
	if code != ExitOK {
		t.Fatalf("expected ExitOK (0) for empty stdin '-', got %d (stderr=%s)", code, stderrBuf.String())
	}

	// Piped stdin "-" enables alpha.
	stdoutBuf.Reset()
	stderrBuf.Reset()

	code = runWithOptions(t.Context(), []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-"}, runOptions{
		stdin:       strings.NewReader("alpha\r\n"),
		stdout:      &stdoutBuf,
		stderr:      &stderrBuf,
		stdinIsTTY:  new(false),
		stdoutIsTTY: new(false),
	})
	if code != ExitOK {
		t.Fatalf("piped enable '-' failed (%d): %s", code, stderrBuf.String())
	}

	// Interactive TTY picker on disable selects item 1 (alpha).
	stdoutBuf.Reset()
	stderrBuf.Reset()

	code = runWithOptions(t.Context(), []string{testFlagHome, homeDir, "-C", projDir, cmdDisableName}, runOptions{
		stdin:       strings.NewReader("1\n"),
		stdout:      &stdoutBuf,
		stderr:      &stderrBuf,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
	})
	if code != ExitOK {
		t.Fatalf("TTY picker disable failed (%d): %s", code, stderrBuf.String())
	}

	if !strings.Contains(stderrBuf.String(), "Select skills to disable:") {
		t.Fatalf("expected picker title on stderr, got:\n%s", stderrBuf.String())
	}

	m, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	if len(m.Enabled) != 0 {
		t.Fatalf("expected alpha disabled via picker, got m.Enabled=%v", m.Enabled)
	}
}

func TestEnableCLIPartialFailureExitCodes(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	_, stderr := mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "alpa"}, ExitUsage)
	if !strings.Contains(stderr, "Did you mean: alpha?") {
		t.Fatalf("expected fuzzy suggestion on stderr, got:\n%s", stderr)
	}

	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, testSkillAlpha, "missing-xyz"}, ExitFindings)

	if _, err := os.Readlink(filepath.Join(projDir, ".agents", "skills", testSkillAlpha)); err != nil {
		t.Fatalf("expected valid skill alpha still linked on partial failure: %v", err)
	}
}
