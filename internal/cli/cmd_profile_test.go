package cli

import (
	json "encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/project"
)

const (
	testProfileDev      = "dev"
	testProfileDup      = "dup"
	testFlagForce       = "--force"
	testFlagFromProject = "--from-project"
)

func TestProfileCLICreateAndList(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, testSkillAlpha}, ExitOK)

	stdout, _ := mustRunCLIExit(t, []string{
		testFlagHome, homeDir, "-C", projDir, flagProfile, profileSubCreate, testProfileCore, testFlagFromProject,
	}, ExitOK)
	if !strings.Contains(stdout, `Created profile "core"`) {
		t.Fatalf("unexpected stdout: %q", stdout)
	}

	// Duplicate create exits 3 with JSON MutatingEnvelope.
	stdout, _ = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, testJSONArg, flagProfile, profileSubCreate, testProfileCore,
	}, ExitFindings)

	dupEnv := mustUnmarshalMutatingEnvelope(t, stdout)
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
}

func TestProfileCLIShowFoundAndUnknownJSON(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha},
		ExitOK,
	)
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-p", testProfileCore}, ExitOK)

	stdout, _ := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubShow, testProfileCore},
		ExitOK,
	)

	var showOut project.ProfileShowResult
	if err := json.Unmarshal([]byte(stdout), &showOut); err != nil {
		t.Fatalf("unmarshal ProfileShowResult: %v", err)
	}

	if showOut.Name != testProfileCore || len(showOut.Skills) != 1 {
		t.Fatalf("unexpected ProfileShowResult name/skills: %+v", showOut)
	}

	if !showOut.Skills[0].Installed || len(showOut.Projects) != 1 {
		t.Fatalf("unexpected ProfileShowResult installed/projects: %+v", showOut)
	}

	// Unknown profile show under --json exits 2 with ErrorEnvelope.
	stdout, _ = mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubShow, "cor"},
		ExitUsage,
	)

	var showErr ErrorEnvelope
	if err := json.Unmarshal([]byte(stdout), &showErr); err != nil {
		t.Fatalf("unmarshal show ErrorEnvelope: %v\nraw=%s", err, stdout)
	}

	if showErr.Error.Code != ExitUsage || len(showErr.Error.Suggestions) == 0 {
		t.Fatalf("expected ErrorEnvelope with code 2 and suggestions, got %+v", showErr)
	}
}

func TestProfileCLIAddRmNoOpHints(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha},
		ExitOK,
	)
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

	// No-op profile add (already present) omits Affected project(s) / ars sync hint.
	stdout, _ = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileCore, testSkillAlpha,
	}, ExitOK)
	if strings.Contains(stdout, "Affected project") || strings.Contains(stdout, "ars sync") {
		t.Fatalf("no-op profile add must omit affected/sync hint, got:\n%s", stdout)
	}

	// profile remove (alias) non-member is idempotent no-op exit 0 and omits sync hint.
	stdout, stderr = mustRunCLIExit(t, []string{
		testFlagHome, homeDir, flagProfile, profileSubRemove, testProfileCore, "never-existed",
	}, ExitOK)
	if !strings.Contains(stderr, "not in profile 'core'") {
		t.Fatalf("expected non-member note on stderr, got:\n%s", stderr)
	}

	if strings.Contains(stdout, "Affected project") || strings.Contains(stdout, "ars sync") {
		t.Fatalf("no-op profile rm must omit affected/sync hint, got:\n%s", stdout)
	}
}

func TestProfileCLIDeleteGuardAndStaleDoctorHint(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha},
		ExitOK,
	)
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-p", testProfileCore}, ExitOK)

	// profile delete refuses while referenced by projDir (exit 3) in human and JSON modes.
	_, stderr := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubDelete, testProfileCore},
		ExitFindings,
	)
	if !strings.Contains(stderr, "disable -p core") || !strings.Contains(stderr, testFlagForce) {
		t.Fatalf("expected detach hint on stderr, got:\n%s", stderr)
	}

	stdout, _ := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubDelete, testProfileCore},
		ExitFindings,
	)

	refEnv := mustUnmarshalMutatingEnvelope(t, stdout)
	if len(refEnv.Errors) == 0 {
		t.Fatalf("expected refusal error in JSON envelope, got %+v", refEnv)
	}

	// Delete projDir so entry becomes stale -> delete succeeds with doctor hint.
	if err := os.RemoveAll(projDir); err != nil {
		t.Fatalf("RemoveAll projDir: %v", err)
	}

	_, stderr = mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubDelete, testProfileCore},
		ExitOK,
	)
	if !strings.Contains(stderr, "ars doctor --fix") {
		t.Fatalf("expected ars doctor --fix hint on stderr, got:\n%s", stderr)
	}
}

func TestProfileCLIDeleteForceHumanAndJSON(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateCLITest(t)

	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha},
		ExitOK,
	)
	mustRunCLIExit(t, []string{testFlagHome, homeDir, "-C", projDir, cmdEnableName, "-p", testProfileCore}, ExitOK)

	stdout, _ := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubDelete, testProfileCore, testFlagForce},
		ExitOK,
	)
	if !strings.Contains(stdout, `Deleted profile "core"`) {
		t.Fatalf("expected deleted confirmation, got stdout=%q", stdout)
	}

	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileCore, testSkillAlpha},
		ExitOK,
	)

	stdout, _ = mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubDelete, testProfileCore, testFlagForce},
		ExitOK,
	)

	delEnv := mustUnmarshalMutatingEnvelope(t, stdout)
	if len(delEnv.Actions) == 0 || len(delEnv.Errors) != 0 {
		t.Fatalf("unexpected force delete envelope: %+v", delEnv)
	}
}

func TestProfileCLIStdinValidation(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupActivateCLITest(t)

	// Unknown profile with empty "-" stdin on both add and rm MUST exit 2.
	code, _, stderr := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubAdd, "unknown-prof", "-"},
		"",
		false,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for unknown profile add + empty stdin, got %d (stderr=%s)", code, stderr)
	}

	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubRm, "unknown-prof", "-"},
		"",
		false,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for unknown profile rm + empty stdin, got %d (stderr=%s)", code, stderr)
	}

	mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileDev}, ExitOK)

	// "-" on TTY and "-" + explicit args both exit 2.
	code, _, _ = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDev, "-"},
		"alpha\n",
		true,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for profile add '-' on TTY, got %d", code)
	}

	code, _, _ = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDev, "-", testSkillAlpha},
		"beta\n",
		false,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for profile add '-' + args, got %d", code)
	}

	// Empty stdin on valid profile add exits 0 cleanly.
	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDev, "-"},
		"",
		false,
	)
	if code != ExitOK {
		t.Fatalf("expected ExitOK for valid profile + empty stdin, got %d (stderr=%s)", code, stderr)
	}
}

func TestProfileCLITTYPickersAndPreflight(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupActivateCLITest(t)

	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileDev, "ghost-skill"},
		ExitOK,
	)

	// --json with no args on profile add exits 2 even on TTY.
	code, _, _ := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubAdd, testProfileDev},
		"1\n",
		true,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for --json profile add without args, got %d", code)
	}

	// TTY picker abort with "q" exits 3.
	code, _, stderr := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDev},
		"q\n",
		true,
	)
	if code != ExitFindings || !strings.Contains(stderr, "Aborted.") {
		t.Fatalf("expected ExitFindings + Aborted. on profile picker abort, got %d (stderr=%s)", code, stderr)
	}

	// TTY picker profile add selects item 1 (alpha), then rm shows [not installed] and removes item 2.
	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDev},
		"1\n",
		true,
	)
	if code != ExitOK {
		t.Fatalf("TTY picker profile add failed (%d): %s", code, stderr)
	}

	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubRm, testProfileDev},
		"2\n",
		true,
	)
	if code != ExitOK {
		t.Fatalf("TTY picker profile rm failed (%d): %s", code, stderr)
	}

	if !strings.Contains(stderr, "[not installed]") {
		t.Fatalf("expected [not installed] badge in profile rm picker, got:\n%s", stderr)
	}

	// Non-TTY profile rm without args, --from-project errors, dry-run delete, and preflight no-side-effects.
	mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubRm, testProfileDev}, ExitUsage)
	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubCreate, "p2", testSkillAlpha, testFlagFromProject},
		ExitUsage,
	)

	outsideDir := t.TempDir()
	_, stderr = mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, "-C", outsideDir, flagProfile, profileSubCreate, "p2", testFlagFromProject},
		ExitUsage,
	)

	if !strings.Contains(stderr, "Run 'ars init'") {
		t.Fatalf("expected Run 'ars init' hint, got stderr=%s", stderr)
	}

	stdout, _ := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testFlagDryRun, flagProfile, profileSubDelete, testProfileDev},
		ExitOK,
	)
	if !strings.Contains(stdout, "[dry-run] Deleted profile") {
		t.Fatalf("expected dry-run delete message, got stdout=%q", stdout)
	}

	if _, err := project.ShowProfile(homeDir, testProfileDev); err != nil {
		t.Fatalf("dry-run delete must not remove profile: %v", err)
	}

	missingHome := filepath.Join(t.TempDir(), "never-created")
	mustRunCLIExit(
		t,
		[]string{testFlagHome, missingHome, flagProfile, profileSubCreate, "INVALID_NAME"},
		ExitUsage,
	)

	if _, err := os.Stat(missingHome); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("profile create preflight failure must not create homeDir %s, err=%v", missingHome, err)
	}
}

func TestProfileCLIDispatchArityAndFlagGuards(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupActivateCLITest(t)

	// Unknown subcommand exits 2 with fuzzy suggestion and valid subcommands hint.
	_, stderr := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, "shw"},
		ExitUsage,
	)
	if !strings.Contains(stderr, "Did you mean: show?") || !strings.Contains(stderr, "valid subcommands:") {
		t.Fatalf("expected fuzzy suggestion and valid subcommands hint, got:\n%s", stderr)
	}

	// Missing / extra positional args and flag-scope mismatches all exit 2.
	usageCases := [][]string{
		{testFlagHome, homeDir, flagProfile, profileSubShow},
		{testFlagHome, homeDir, flagProfile, profileSubShow, "a", "b"},
		{testFlagHome, homeDir, flagProfile, profileSubCreate},
		{testFlagHome, homeDir, flagProfile, profileSubDelete},
		{testFlagHome, homeDir, flagProfile, profileSubDelete, "a", "b"},
		{testFlagHome, homeDir, flagProfile, profileSubAdd},
		{testFlagHome, homeDir, flagProfile, profileSubRm},
		{testFlagHome, homeDir, flagProfile, profileSubList, "unexpected"},
		{testFlagHome, homeDir, flagProfile, profileSubList, testFlagForce},
		{testFlagHome, homeDir, flagProfile, profileSubList, testFlagFromProject},
	}

	for _, args := range usageCases {
		mustRunCLIExit(t, args, ExitUsage)
	}
}

func TestProfileCLIPipedStdinJSONAndEmptyArrays(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupActivateCLITest(t)

	// Empty profile list --json must serialize "profiles": [] (not null).
	stdout, _ := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubList},
		ExitOK,
	)
	if !strings.Contains(stdout, `"profiles":[]`) && !strings.Contains(stdout, `"profiles": []`) {
		t.Fatalf("expected non-null empty profiles array in JSON, got:\n%s", stdout)
	}

	// Create empty profile and verify profile show --json has [] for skills and projects.
	mustRunCLIExit(t, []string{testFlagHome, homeDir, flagProfile, profileSubCreate, testProfileDev}, ExitOK)

	stdout, _ = mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubShow, testProfileDev},
		ExitOK,
	)
	if strings.Contains(stdout, "null") {
		t.Fatalf("expected non-null empty arrays in profile show JSON, got:\n%s", stdout)
	}

	// Non-empty piped stdin "-" with CRLF, blank lines, and duplicates on profile add --json.
	code, stdout, stderr := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubAdd, testProfileDev, "-"},
		"\r\nalpha\r\n\nbeta\r\nalpha\r\n",
		false,
	)
	if code != ExitOK {
		t.Fatalf("piped profile add --json failed (%d): %s", code, stderr)
	}

	addEnv := mustUnmarshalMutatingEnvelope(t, stdout)
	if len(addEnv.Actions) == 0 || len(addEnv.Errors) != 0 {
		t.Fatalf("unexpected profile add --json envelope: %+v", addEnv)
	}

	// Non-empty piped stdin "-" on profile rm --json.
	code, stdout, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubRm, testProfileDev, "-"},
		"beta\r\n\n",
		false,
	)
	if code != ExitOK {
		t.Fatalf("piped profile rm --json failed (%d): %s", code, stderr)
	}

	rmEnv := mustUnmarshalMutatingEnvelope(t, stdout)
	if len(rmEnv.Actions) == 0 || len(rmEnv.Errors) != 0 {
		t.Fatalf("unexpected profile rm --json envelope: %+v", rmEnv)
	}

	// Empty stdin "-" with --json returns exit 0 and valid MutatingEnvelope.
	code, stdout, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubAdd, testProfileDev, "-"},
		"\n  \n",
		false,
	)
	if code != ExitOK {
		t.Fatalf("empty stdin profile add --json failed (%d): %s", code, stderr)
	}

	_ = mustUnmarshalMutatingEnvelope(t, stdout)
}

func TestProfileCLIDuplicateConfigPickerEmptyAndModes(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupActivateCLITest(t)

	// Hand-edited config.json with duplicate skill entries in profile must deduplicate in rm picker.
	cfgPath := filepath.Join(homeDir, "config.json")
	rawCfg := `{"schemaVersion":1,"profiles":{"dup":["alpha","alpha"],"empty":[]}}` + "\n"

	if err := os.WriteFile(cfgPath, []byte(rawCfg), 0o600); err != nil {
		t.Fatalf("WriteFile config.json: %v", err)
	}

	// EOF abort on profile rm picker exits 3 and shows only one row for alpha.
	code, _, stderr := runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubRm, testProfileDup},
		"",
		true,
	)
	if code != ExitFindings || strings.Count(stderr, "alpha") != 1 {
		t.Fatalf("expected ExitFindings and single deduplicated alpha row, got %d:\n%s", code, stderr)
	}

	// --json suppresses profile rm picker (exit 2).
	code, _, _ = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, testJSONArg, flagProfile, profileSubRm, testProfileDup},
		"1\n",
		true,
	)
	if code != ExitUsage {
		t.Fatalf("expected ExitUsage for --json profile rm without args, got %d", code)
	}

	// Empty profile rm picker exits 0 with notice.
	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubRm, "empty"},
		"",
		true,
	)
	if code != ExitOK || !strings.Contains(stderr, "has no skills to remove.") {
		t.Fatalf("expected ExitOK + empty rm notice, got %d (stderr=%s)", code, stderr)
	}

	// Add all store skills to dup, then profile add picker exits 0 with no-additional-skills notice.
	mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDup, testSkillBeta},
		ExitOK,
	)

	code, _, stderr = runCLIWithTTY(
		t,
		[]string{testFlagHome, homeDir, flagProfile, profileSubAdd, testProfileDup},
		"",
		true,
	)
	if code != ExitOK || !strings.Contains(stderr, "No additional library skills available") {
		t.Fatalf("expected ExitOK + no-additional-skills notice, got %d (stderr=%s)", code, stderr)
	}

	// --quiet and --dry-run on profile create/add/rm.
	stdout, stderr := mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testFlagQuiet, flagProfile, profileSubCreate, "quiet-prof", testSkillAlpha},
		ExitOK,
	)
	if stdout != "" || stderr != "" {
		t.Fatalf("expected empty output under --quiet, got stdout=%q stderr=%q", stdout, stderr)
	}

	stdout, _ = mustRunCLIExit(
		t,
		[]string{testFlagHome, homeDir, testFlagDryRun, flagProfile, profileSubAdd, "quiet-prof", testSkillBeta},
		ExitOK,
	)
	if !strings.Contains(stdout, "[dry-run]") {
		t.Fatalf("expected [dry-run] prefix on profile add --dry-run, got stdout=%q", stdout)
	}
}
