package cli

import (
	"bytes"
	json "encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/budget"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const testSkillBeta = "beta"

func setupActivateCLITest(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initCLIGitRepo(t, projDir)

	storeDir := filepath.Join(homeDir, project.StoreDirName)
	writeCLISkill(
		t,
		storeDir,
		testSkillAlpha,
		"---\nname: alpha\ndescription: Alpha skill description\n---\n\nBody.\n",
	)
	writeCLISkill(
		t,
		storeDir,
		testSkillBeta,
		"---\nname: beta\ndescription: Beta skill description\n---\n\nBody.\n",
	)

	lf := schema.NewLockFile()
	lf.Skills[testSkillAlpha] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: "https://github.com/acme/skills.git",
	}
	lf.Skills[testSkillBeta] = schema.LockEntry{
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
		t.Fatalf(
			"ars %v: exit=%d, want %d\nstdout=%s\nstderr=%s",
			args,
			code,
			wantCode,
			stdout,
			stderr,
		)
	}

	return stdout, stderr
}

func runCLIWithTTY(t *testing.T, args []string, stdin string, isTTY bool) (int, string, string) {
	t.Helper()

	var stdoutBuf, stderrBuf bytes.Buffer

	code := runWithOptions(t.Context(), args, runOptions{
		stdin:       strings.NewReader(stdin),
		stdout:      &stdoutBuf,
		stderr:      &stderrBuf,
		stdinIsTTY:  new(isTTY),
		stdoutIsTTY: new(isTTY),
		getenv:      emptyEnv,
	})

	return code, stdoutBuf.String(), stderrBuf.String()
}

func mustUnmarshalMutatingEnvelope(t *testing.T, raw string) MutatingEnvelope {
	t.Helper()

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("unmarshal MutatingEnvelope: %v\nraw: %s", err, raw)
	}

	return env
}

func TestEnableDisableCLIDryRunQuietAndVerbose(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	stdout, stderr := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testFlagDryRun, cmdEnableName, testSkillBeta,
	}, ExitOK)

	if !strings.Contains(stdout, "[dry-run] Metadata budget:") {
		t.Fatalf("expected dry-run budget delta in stdout, got:\n%s", stdout)
	}

	wantNote := "Note: 'beta' is local (no remote source); teammates cannot install it via 'ars sync --fetch'."
	if !strings.Contains(stderr, wantNote) {
		t.Fatalf("expected portability note on stderr, got:\n%s", stderr)
	}

	betaLink := filepath.Join(
		projDir,
		".agents",
		"skills",
		testSkillBeta,
	)
	if _, err := os.Lstat(betaLink); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dry-run must not create symlink, err=%v", err)
	}

	_, verboseErr := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, "--verbose", cmdEnableName, testSkillAlpha,
	}, ExitOK)
	if !strings.Contains(verboseErr, "verbose: linked ") {
		t.Fatalf("expected verbose action details on stderr, got:\n%s", verboseErr)
	}

	stdout, stderr = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testFlagQuiet, cmdEnableName, testSkillBeta,
	}, ExitOK)
	if stdout != "" || stderr != "" {
		t.Fatalf("expected empty stdout/stderr under --quiet, got stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestEnableDisableCLIJSONEnvelopes(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	// --json suppresses portability note on stderr and emits valid MutatingEnvelope.
	stdout, stderr := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdEnableName, testSkillBeta,
	}, ExitOK)
	if stderr != "" {
		t.Fatalf("expected empty stderr under --json, got %q", stderr)
	}

	env := mustUnmarshalMutatingEnvelope(t, stdout)

	badEnableEnv := env.Command != cmdEnableName || env.DryRun || len(env.Actions) == 0 || len(env.Errors) != 0
	if badEnableEnv {
		t.Fatalf("unexpected enable envelope: %+v", env)
	}

	stdout, _ = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdDisableName, testSkillBeta,
	}, ExitOK)

	disEnv := mustUnmarshalMutatingEnvelope(t, stdout)
	if disEnv.Command != cmdDisableName || len(disEnv.Actions) == 0 {
		t.Fatalf("unexpected disable envelope: %+v", disEnv)
	}
}

func TestEnableCLIJSONPartialAndAllUnknownErrors(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	// Partial failure under --json exits 3 with MutatingEnvelope containing both actions and errors.
	stdout, _ := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdEnableName, testSkillAlpha, "missing-xyz",
	}, ExitFindings)

	partEnv := mustUnmarshalMutatingEnvelope(t, stdout)
	if len(partEnv.Actions) == 0 || len(partEnv.Errors) == 0 {
		t.Fatalf("expected both actions and errors in partial envelope, got %+v", partEnv)
	}

	// All-unknown under --json exits 2 with ErrorEnvelope and merged suggestions.
	stdout, _ = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdEnableName, "alpa", "bta",
	}, ExitUsage)

	var errEnv ErrorEnvelope
	if err := json.Unmarshal([]byte(stdout), &errEnv); err != nil {
		t.Fatalf("unmarshal ErrorEnvelope: %v\nraw: %s", err, stdout)
	}

	if errEnv.Error.Code != ExitUsage {
		t.Fatalf("expected error code 2, got %+v", errEnv)
	}

	hasAlpha := slices.Contains(errEnv.Error.Suggestions, testSkillAlpha)
	hasBeta := slices.Contains(errEnv.Error.Suggestions, testSkillBeta)

	if !hasAlpha || !hasBeta {
		t.Fatalf("expected merged suggestions [alpha, beta], got %+v", errEnv.Error.Suggestions)
	}
}

func TestEnableDisableCLIStdinEdgeCases(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha},
		ExitOK,
	)

	// Non-TTY with no args exits 2.
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName}, ExitUsage)

	// "-" on TTY exits 2.
	code, _, _ := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-"},
		"alpha\n",
		true,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for '-' on TTY, got %d", code)
	}

	// "-" combined with explicit args exits 2.
	code, _, _ = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-", testSkillAlpha},
		"beta\n",
		false,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for '-' + explicit args, got %d", code)
	}

	// Empty stdin "-" with --json is a clean no-op exit 0 with valid JSON.
	code, stdout, stderr := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdEnableName, "-"},
		"\n   \n",
		false,
	)
	if code != ExitOK {
		t.Fatalf("expected ExitOK for empty stdin '-' --json, got %d (stderr=%s)", code, stderr)
	}

	_ = mustUnmarshalMutatingEnvelope(t, stdout)

	// Empty stdin "-" with -p core still attaches core and exits 0.
	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-p", testProfileCore, "-"},
		"",
		false,
	)
	if code != ExitOK {
		t.Fatalf("expected ExitOK for empty stdin '-' with -p core, got %d (stderr=%s)", code, stderr)
	}

	// Empty stdin "-" with unknown -p exits 2.
	code, _, _ = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-p", "nope", "-"},
		"",
		false,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for empty stdin '-' with unknown -p, got %d", code)
	}

	// Piped enable and disable "-".
	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-"},
		"beta\r\n",
		false,
	)
	if code != ExitOK {
		t.Fatalf("piped enable '-' failed (%d): %s", code, stderr)
	}

	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdDisableName, "-"},
		"beta\n",
		false,
	)
	if code != ExitOK {
		t.Fatalf("piped disable '-' failed (%d): %s", code, stderr)
	}
}

func TestEnableDisableCLITTYPickersAndAbort(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	// --json with no args exits 2 even on TTY.
	code, _, _ := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, testJSONArg, cmdEnableName},
		"1\n",
		true,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for --json enable without args on TTY, got %d", code)
	}

	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha},
		ExitOK,
	)
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-p", testProfileCore}, ExitOK)

	// Mute alpha so enable picker shows muted (profile:core) provenance alongside inactive beta.
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdDisableName, testSkillAlpha}, ExitOK)

	// Enable TTY picker abort with "q" exits 3 with "Aborted." and shows profile:core provenance.
	code, _, stderr := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName},
		"q\n",
		true,
	)
	if code != ExitFindings {
		t.Fatalf("expected ExitFindings (3) on picker abort, got %d (stderr=%s)", code, stderr)
	}

	if !strings.Contains(stderr, "Aborted.") || !strings.Contains(stderr, "profile:core") {
		t.Fatalf("expected Aborted. and profile:core in picker stderr, got:\n%s", stderr)
	}

	// Enable TTY picker selects items 1,2 (unmutes alpha and enables beta), then disable picker selects item 2 (beta).
	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName},
		"1,2\n",
		true,
	)
	if code != ExitOK {
		t.Fatalf("TTY picker enable failed (%d): %s", code, stderr)
	}

	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdDisableName},
		"2\n",
		true,
	)
	if code != ExitOK {
		t.Fatalf("TTY picker disable failed (%d): %s", code, stderr)
	}

	if !strings.Contains(stderr, "Select skills to disable:") {
		t.Fatalf("expected picker title on stderr, got:\n%s", stderr)
	}

	// Empty store TTY enable picker prints quick-start message and exits 0.
	emptyHome := t.TempDir()
	emptyProj := t.TempDir()
	mustRunCLIExit(t, []string{testFlagHome, emptyHome, "-C", emptyProj, "init"}, ExitOK)

	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, emptyHome, "-C", emptyProj, cmdEnableName},
		"",
		true,
	)
	if code != ExitOK {
		t.Fatalf("expected ExitOK for empty-store TTY enable, got %d (stderr=%s)", code, stderr)
	}

	if !strings.Contains(stderr, "No skills in library store yet.") {
		t.Fatalf("expected empty-store quick-start message, got:\n%s", stderr)
	}
}

func TestEnableCLIErrorsAndNoSideEffectsOnPreflightOrDryRun(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	outsideDir := t.TempDir()
	_, stderr := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, "-C", outsideDir, cmdEnableName, testSkillAlpha},
		ExitUsage,
	)

	if !strings.Contains(stderr, "Run 'ars init'") {
		t.Fatalf("expected Run 'ars init' hint, got:\n%s", stderr)
	}

	_, stderr = mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "alpa"}, ExitUsage)
	if !strings.Contains(stderr, "Did you mean: alpha?") {
		t.Fatalf("expected fuzzy suggestion on stderr, got:\n%s", stderr)
	}

	// Preflight failure with non-existent homeDir must NOT create homeDir or .lock.
	missingHome := filepath.Join(t.TempDir(), "never-created")
	mustRunCLIExit(t, []string{testFlagHome, missingHome, "-C", projDir, cmdEnableName, "unknown"}, ExitUsage)

	if _, err := os.Stat(missingHome); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("preflight failure must not create homeDir %s, err=%v", missingHome, err)
	}

	// Dry-run disable with non-existent homeDir must NOT create homeDir or .lock.
	mustRunCLIExit(
		t,
		[]string{testFlagHome, missingHome, "-C", projDir, testFlagDryRun, cmdDisableName, testSkillAlpha},
		ExitUsage,
	)

	if _, err := os.Stat(missingHome); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dry-run preflight must not create homeDir %s, err=%v", missingHome, err)
	}
}

func TestEnableCLIRepeatedProfilesAndEmptyPickers(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	// Empty-candidate disable picker when no skills are active exits 0.
	code, _, stderr := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdDisableName},
		"",
		true,
	)
	if code != ExitOK || !strings.Contains(stderr, "No active skills to disable.") {
		t.Fatalf("expected ExitOK + empty disable notice, got %d (stderr=%s)", code, stderr)
	}

	// EOF abort on enable TTY picker exits 3.
	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName},
		"",
		true,
	)
	if code != ExitFindings || !strings.Contains(stderr, "Aborted.") {
		t.Fatalf("expected ExitFindings + Aborted. on EOF, got %d (stderr=%s)", code, stderr)
	}

	// Create two profiles and enable them via repeated -p flags combined with explicit skill.
	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha},
		ExitOK,
	)
	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, "aux", testSkillBeta},
		ExitOK,
	)

	mustRunCLIExit(
		t,
		[]string{
			testFlagHome, homeDir, "-C", projDir, cmdEnableName,
			"-p", testProfileCore, "-p", "aux", testSkillAlpha,
		},
		ExitOK,
	)

	// Empty-candidate enable picker when all store skills are active exits 0.
	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, "-C", projDir, cmdEnableName},
		"",
		true,
	)
	if code != ExitOK || !strings.Contains(stderr, "All installed skills are already enabled.") {
		t.Fatalf("expected ExitOK + all-enabled notice, got %d (stderr=%s)", code, stderr)
	}
}

func TestEnableDisableQuietSkipsBudgetDeltaAndPreservesErrors(t *testing.T) { //nolint:paralleltest // overrides package-level counter to verify budget delta skipping
	homeDir, projDir := setupActivateCLITest(t)

	var budgetDeltaCalls int

	origCalc := calcActivateBudgetDeltaFn

	t.Cleanup(func() {
		calcActivateBudgetDeltaFn = origCalc
	})

	calcActivateBudgetDeltaFn = func(home string, res project.ActivateResult) (budget.DeltaResult, error) {
		budgetDeltaCalls++

		return origCalc(home, res)
	}

	// Quiet non-JSON enable skips budget calculation.
	stdout, stderr := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, "--quiet", cmdEnableName, testSkillAlpha,
	}, ExitOK)
	if stdout != "" || stderr != "" {
		t.Fatalf("quiet enable expected empty output, got stdout=%q stderr=%q", stdout, stderr)
	}

	if budgetDeltaCalls != 0 {
		t.Fatalf("quiet enable called calcActivateBudgetDelta %d times, want 0", budgetDeltaCalls)
	}

	// Quiet non-JSON disable skips budget calculation.
	stdout, stderr = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, "--quiet", cmdDisableName, testSkillAlpha,
	}, ExitOK)
	if stdout != "" || stderr != "" {
		t.Fatalf("quiet disable expected empty output, got stdout=%q stderr=%q", stdout, stderr)
	}

	if budgetDeltaCalls != 0 {
		t.Fatalf("quiet disable called calcActivateBudgetDelta %d times, want 0", budgetDeltaCalls)
	}

	// Quiet non-JSON enable still reports unknown-item errors and unmanaged conflicts with exit 3.
	conflictDir := filepath.Join(projDir, ".agents", "skills", testSkillBeta)
	if err := os.MkdirAll(conflictDir, 0o750); err != nil {
		t.Fatalf("mkdir unmanaged conflict dir: %v", err)
	}

	stdout, stderr = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, "--quiet", cmdEnableName, testSkillBeta, "unknown-skill",
	}, ExitFindings)
	if stdout != "" {
		t.Fatalf("quiet enable with findings expected empty stdout, got %q", stdout)
	}

	if !strings.Contains(stderr, `unknown skill "unknown-skill"`) {
		t.Fatalf("expected unknown skill error in stderr, got:\n%s", stderr)
	}

	if !strings.Contains(stderr, "unmanaged") || !strings.Contains(stderr, testSkillBeta) {
		t.Fatalf("expected unmanaged conflict error in stderr, got:\n%s", stderr)
	}

	if budgetDeltaCalls != 0 {
		t.Fatalf("quiet enable with findings called calcActivateBudgetDelta %d times, want 0", budgetDeltaCalls)
	}

	if err := os.RemoveAll(conflictDir); err != nil {
		t.Fatalf("remove conflict dir: %v", err)
	}

	// Quiet + --json still computes budget delta for the JSON envelope.
	mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, "--quiet", "--json", cmdEnableName, testSkillAlpha,
	}, ExitOK)

	if budgetDeltaCalls != 1 {
		t.Fatalf("quiet --json enable called calcActivateBudgetDelta %d times, want 1", budgetDeltaCalls)
	}
}
