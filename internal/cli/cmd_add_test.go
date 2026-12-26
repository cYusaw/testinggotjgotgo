package cli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/library"
)

func TestCLI_AddLocalAndEnableAndJSON(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	skillDir := filepath.Join(t.TempDir(), "my-skill")
	writeAddTestSkill(t, skillDir, "my-skill", "CLI test skill.")

	// Initialize project first.
	code, _, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, "-C", projDir, testCmdInit}, "", false)
	if code != ExitOK {
		t.Fatalf("init exit = %d, stderr=%s", code, stderr)
	}

	// Add with --enable and --json.
	code, stdout, stderr := runCLIForTest(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdAddName, skillDir, testFlagEnable, testJSONArg},
		"",
		false,
	)
	if code != ExitOK {
		t.Fatalf("add --enable --json exit = %d, stdout=%s, stderr=%s", code, stdout, stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal add json: %v\n%s", err, stdout)
	}

	if env.Command != cmdAddName || env.DryRun || len(env.Actions) == 0 {
		t.Fatalf("unexpected add json envelope: %+v", env)
	}
}

func TestCLI_AddTTYMultiSelectWithConflictRename(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Pre-install "alpha" as authored skill so multi-skill source conflicts.
	code, _, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdNewName, "alpha"}, "", false)
	if code != ExitOK {
		t.Fatalf("new alpha exit = %d, stderr=%s", code, stderr)
	}

	srcRoot := t.TempDir()
	writeAddTestSkill(t, filepath.Join(srcRoot, "alpha"), "alpha", "Conflicting alpha.")
	writeAddTestSkill(t, filepath.Join(srcRoot, "beta"), "beta", "Fresh beta.")

	// Select "1,2" in picker, then rename conflicting item 1 to "alpha-alt".
	code, stdout, stderr := runCLIForTest(
		t,
		[]string{testFlagHome, homeDir, cmdAddName, srcRoot},
		"1,2\nalpha-alt\n",
		true,
	)
	if code != ExitOK {
		t.Fatalf("add TTY conflict rename exit = %d, stdout=%s, stderr=%s", code, stdout, stderr)
	}

	if !strings.Contains(stdout, `"alpha-alt"`) || !strings.Contains(stdout, `"beta"`) {
		t.Fatalf("expected alpha-alt and beta installed, got stdout=%s", stdout)
	}
}

//nolint:paralleltest // uses t.Setenv for GIT_CONFIG_GLOBAL offline repo redirect
func TestCLI_AddRemoteReviewPromptAndNonTTY(t *testing.T) {
	bareDir := createCLIBareGitRepo(t, "remote-skill")
	repoURL := "https://github.com/acme/remote-skill.git"
	configureCLIOfflineGitRedirect(t, repoURL, bareDir)

	homeDir := t.TempDir()

	// Non-TTY without --yes exits 2 with copy-pasteable --yes hint.
	code, _, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdAddName, repoURL}, "", false)
	if code != ExitUsage || !strings.Contains(stderr, "--yes") {
		t.Fatalf("add remote non-TTY exit = %d, stderr=%s (want exit 2 + --yes hint)", code, stderr)
	}

	// TTY declining review prompt prints Aborted. and exits 3.
	code, _, stderr = runCLIForTest(t, []string{testFlagHome, homeDir, cmdAddName, repoURL}, "n\n", true)
	if code != ExitFindings || !strings.Contains(stderr, "Aborted.") {
		t.Fatalf("add remote decline exit = %d, stderr=%s (want exit 3 + Aborted.)", code, stderr)
	}

	// TTY approving review prompt installs cleanly.
	code, stdout, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdAddName, repoURL}, "y\n", true)
	if code != ExitOK || !strings.Contains(stdout, `"remote-skill"`) {
		t.Fatalf("add remote approve exit = %d, stdout=%s, stderr=%s", code, stdout, stderr)
	}
}

func runCLIForTest(t *testing.T, args []string, stdinText string, isTTY bool) (int, string, string) {
	t.Helper()

	var (
		stdout bytes.Buffer
		stderr bytes.Buffer
	)

	tty := isTTY
	code := runWithOptions(t.Context(), args, runOptions{
		stdin:       strings.NewReader(stdinText),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  &tty,
		stdoutIsTTY: &tty,
		getenv:      emptyEnv,
	})

	return code, stdout.String(), stderr.String()
}

func writeAddTestSkill(t *testing.T, dir, name, desc string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}

	content := "---\nname: " + name + "\ndescription: " + desc + "\n---\n# " + name + "\nBody.\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func createCLIBareGitRepo(t *testing.T, repoName string) string {
	t.Helper()

	base := t.TempDir()
	bareDir := filepath.Join(base, repoName+".git")
	workDir := filepath.Join(base, "work")

	runAddTestGit(t, base, testCmdInit, "--bare", "--initial-branch=main", bareDir)
	runAddTestGit(t, base, testCmdInit, "--initial-branch=main", workDir)
	runAddTestGit(t, workDir, "config", "user.email", "test@example.com")
	runAddTestGit(t, workDir, "config", "user.name", "Test User")
	runAddTestGit(t, workDir, "remote", cmdAddName, "origin", bareDir)

	writeAddTestSkill(t, workDir, repoName, "Remote test skill.")
	runAddTestGit(t, workDir, cmdAddName, "-A")
	runAddTestGit(t, workDir, "commit", "-m", testCmdInit)
	runAddTestGit(t, workDir, "push", "-u", "origin", "main")

	return bareDir
}

func configureCLIOfflineGitRedirect(t *testing.T, remoteURL, bareDir string) {
	t.Helper()

	cfg := "[url \"" + bareDir + "\"]\n\tinsteadOf = " + remoteURL + "\n"
	cfgPath := filepath.Join(t.TempDir(), "gitconfig")

	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write gitconfig: %v", err)
	}

	t.Setenv("GIT_CONFIG_GLOBAL", cfgPath)
}

func runAddTestGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	//nolint:gosec // test helper runs git with fixture arguments
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}

func TestCLI_AddAbortConflictRenamePrintsSingleAbortedAndRejectsEmptyFlags(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	if code, _, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdNewName, "alpha"}, "", false); code != ExitOK {
		t.Fatalf("new alpha exit = %d, stderr=%s", code, stderr)
	}

	srcRoot := t.TempDir()
	writeAddTestSkill(t, filepath.Join(srcRoot, "alpha"), "alpha", "Conflicting alpha.")
	writeAddTestSkill(t, filepath.Join(srcRoot, "beta"), "beta", "Fresh beta.")

	// Aborting inline rename must print "Aborted." exactly once and exit 3.
	code, _, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdAddName, srcRoot}, "1\nq\n", true)
	if code != ExitFindings {
		t.Fatalf("add abort inline rename exit = %d, want 3 (stderr=%s)", code, stderr)
	}

	if got := strings.Count(stderr, "Aborted."); got != 1 {
		t.Fatalf("expected exactly 1 'Aborted.' line, got %d in stderr:\n%s", got, stderr)
	}

	// Empty --ref, --subpath, --skill, --name must fail with exit 2.
	for _, flagArgs := range [][]string{
		{"--ref", ""},
		{"--subpath", ""},
		{"--skill", ""},
		{"--name", ""},
	} {
		args := append([]string{testFlagHome, homeDir, cmdAddName, srcRoot}, flagArgs...)

		c, _, errOut := runCLIForTest(t, args, "", false)
		if c != ExitUsage {
			t.Fatalf("add %v exit = %d, want 2 (stderr=%s)", flagArgs, c, errOut)
		}
	}
}

func TestCLI_AddCollisionJSONAndDryRunRemote(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if code, _, stderr := runCLIForTest(t, []string{testFlagHome, homeDir, cmdNewName, "dup"}, "", false); code != ExitOK {
		t.Fatalf("new dup exit = %d, stderr=%s", code, stderr)
	}

	otherDir := filepath.Join(t.TempDir(), "dup")
	writeAddTestSkill(t, otherDir, "dup", "Different source dup.")

	code, stdout, _ := runCLIForTest(
		t,
		[]string{testFlagHome, homeDir, cmdAddName, otherDir, testFlagForce, testJSONArg},
		"",
		false,
	)
	if code != ExitFindings {
		t.Fatalf("different-source collision exit = %d, want 3", code)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal collision json: %v\n%s", err, stdout)
	}

	if len(env.Errors) == 0 {
		t.Fatalf("expected non-empty errors in collision json envelope: %+v", env)
	}
}

//nolint:paralleltest // uses t.Setenv for GIT_CONFIG_GLOBAL offline repo redirect
func TestCLI_AddRemoteDryRunAndVerboseAndRerunFlags(t *testing.T) {
	bareDir := createCLIBareGitRepo(t, "dry-remote")
	repoURL := "https://github.com/acme/dry-remote.git"
	configureCLIOfflineGitRedirect(t, repoURL, bareDir)

	dryHome := filepath.Join(t.TempDir(), "fresh-ars")

	// Remote --dry-run succeeds without --yes, logs verbose actions to stderr,
	// and leaves homeDir untouched.
	code, stdout, stderr := runCLIForTest(
		t,
		[]string{testFlagHome, dryHome, cmdAddName, repoURL, testFlagDryRun, testVerboseFlag},
		"",
		false,
	)
	if code != ExitOK || !strings.Contains(stdout, `[dry-run] Would install "dry-remote"`) {
		t.Fatalf("remote dry-run exit = %d, stdout=%s, stderr=%s", code, stdout, stderr)
	}

	if !strings.Contains(stderr, "verbose: [dry-run]") {
		t.Fatalf("expected verbose dry-run action on stderr, got:\n%s", stderr)
	}

	if _, err := os.Stat(dryHome); !os.IsNotExist(err) {
		t.Fatalf("remote --dry-run created homeDir %s (err=%v)", dryHome, err)
	}

	// Non-TTY --json without --yes preserves --home and --json in re-run command.
	code, _, stderr = runCLIForTest(
		t,
		[]string{testFlagHome, dryHome, cmdAddName, repoURL, testJSONArg},
		"",
		false,
	)
	if code != ExitUsage || !strings.Contains(stderr, "--home") || !strings.Contains(stderr, "--json") || !strings.Contains(stderr, "--yes") {
		t.Fatalf("non-TTY rerun hint missing flags: code=%d stderr=%s", code, stderr)
	}
}

func newPartialAddFixture() (library.AddResult, error) {
	return library.AddResult{
		Skills: []library.AddSkillResult{
			{Skill: "first-skill", Kind: "local", Status: "installed"},
		},
		Actions: []library.Action{
			{Kind: "add", Target: "first-skill", Detail: "installed first-skill"},
		},
		Warnings: []string{"partial warning"},
	}, errors.New("second skill failed")
}

func TestCLI_HandlePartialAddErrorJSON(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	res, cause := newPartialAddFixture()

	if !hasPartialAddResult(res) {
		t.Fatal("expected hasPartialAddResult to return true")
	}

	var jsonOut, jsonErr bytes.Buffer

	jsonEnv := &runEnv{
		stdout: &jsonOut,
		stderr: &jsonErr,
		global: GlobalOptions{JSON: true},
	}

	retErr := handlePartialAddError(jsonEnv, &ParsedFlags{}, homeDir, res, cause)
	if _, ok := errors.AsType[*reportedExitError](retErr); !ok {
		t.Fatalf("expected *reportedExitError in JSON mode to avoid double envelope, got %T: %v", retErr, retErr)
	}

	if code := handleCommandError(t.Context(), jsonEnv, retErr, true); code != ExitRuntime {
		t.Fatalf("handleCommandError exit = %d, want %d", code, ExitRuntime)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal(jsonOut.Bytes(), &env); err != nil {
		t.Fatalf("expected single valid JSON envelope on stdout: %v\n%s", err, jsonOut.String())
	}

	if len(env.Actions) != 1 || len(env.Warnings) != 1 || len(env.Errors) != 1 || !strings.Contains(env.Errors[0], "second skill failed") {
		t.Fatalf("unexpected partial envelope: %+v", env)
	}
}

func TestCLI_HandlePartialAddErrorText(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	res, cause := newPartialAddFixture()

	var textOut, textErr bytes.Buffer

	textEnv := &runEnv{
		stdout: &textOut,
		stderr: &textErr,
		global: GlobalOptions{Verbose: true},
	}

	if err := handlePartialAddError(textEnv, &ParsedFlags{}, homeDir, res, cause); err == nil || !strings.Contains(err.Error(), "second skill failed") {
		t.Fatalf("expected propagated error in text mode, got %v", err)
	}

	if !strings.Contains(textOut.String(), `Installed "first-skill"`) {
		t.Fatalf("expected installed skill line on stdout, got:\n%s", textOut.String())
	}

	if !strings.Contains(textErr.String(), "warning: partial warning") || !strings.Contains(textErr.String(), "verbose:") {
		t.Fatalf("expected warning and verbose action on stderr, got:\n%s", textErr.String())
	}
}
