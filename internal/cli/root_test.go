// File root_test.go tests CLI command dispatch, help and version output,
// JSON error envelopes, and OS signal exit-code mapping.

package cli

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/not-lucky/ars/internal/gitx"

	"github.com/not-lucky/ars/internal/completion"
)

const (
	testCmdVersion    = "version"
	testFlagJSON      = "--json"
	testBadCmd        = "versin"
	testUnknownBadCmd = `unknown command "versin"`
)

type cliTestCase struct {
	name           string
	args           []string
	wantCode       int
	wantStdout     string
	wantNoStdout   bool
	wantStderr     string
	wantNoFullHelp bool
}

func runCLITestCases(t *testing.T, tests []cliTestCase) {
	t.Helper()

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			got := runWithOptions(t.Context(), tc.args, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
			if got != tc.wantCode {
				t.Fatalf(
					"Run(%v) = %d, want %d (stdout=%q stderr=%q)",
					tc.args,
					got,
					tc.wantCode,
					stdout.String(),
					stderr.String(),
				)
			}

			if tc.wantNoStdout && stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}

			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Errorf("stdout = %q, want substring %q", stdout.String(), tc.wantStdout)
			}

			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tc.wantStderr)
			}

			if tc.wantNoFullHelp && strings.Contains(stderr.String(), "Usage: ars <command>") {
				t.Errorf("stderr unexpectedly dumped full usage: %q", stderr.String())
			}
		})
	}
}

func TestRun_HelpAndVersion(t *testing.T) {
	t.Parallel()

	runCLITestCases(t, []cliTestCase{
		{
			name:       "no args prints usage",
			args:       nil,
			wantCode:   ExitOK,
			wantStdout: "Usage: ars <command> [flags]",
		},
		{
			name:       "help flag prints usage",
			args:       []string{testHelpArg},
			wantCode:   ExitOK,
			wantStdout: "ars — local-first skill manager",
		},
		{
			name:       "help subcommand for version",
			args:       []string{cmdHelpName, testCmdVersion},
			wantCode:   ExitOK,
			wantStdout: "Usage: ars version [--json]",
		},
		{
			name:       "help with json fails with json error envelope",
			args:       []string{cmdHelpName, testFlagJSON},
			wantCode:   ExitUsage,
			wantStdout: `"code":2`,
			wantStderr: `does not support --json`,
		},
		{
			name:       "help flag with json fails with json error envelope",
			args:       []string{testHelpArg, testFlagJSON},
			wantCode:   ExitUsage,
			wantStdout: `"code":2`,
			wantStderr: `does not support --json`,
		},
		{
			name:       "version flag prints version",
			args:       []string{testFlagVersion},
			wantCode:   ExitOK,
			wantStdout: "ars " + Version,
		},
		{
			name:       "short version flag prints version",
			args:       []string{"-V"},
			wantCode:   ExitOK,
			wantStdout: "ars " + Version,
		},
		{
			name:       "version command with json",
			args:       []string{testCmdVersion, testFlagJSON},
			wantCode:   ExitOK,
			wantStdout: `{"version":"` + Version + `"}`,
		},
		{
			name:       "json before version command",
			args:       []string{testFlagJSON, testCmdVersion},
			wantCode:   ExitOK,
			wantStdout: `{"version":"` + Version + `"}`,
		},
	})
}

func TestRun_ErrorsAndFlagEdgeCases(t *testing.T) {
	t.Parallel()

	runCLITestCases(t, []cliTestCase{
		{
			name:           "help unknown command suggests match",
			args:           []string{cmdHelpName, testBadCmd},
			wantCode:       ExitUsage,
			wantStderr:     "Did you mean: version?",
			wantNoFullHelp: true,
		},
		{
			name:       "quiet and verbose conflict returns usage error",
			args:       []string{testCmdVersion, "-q", "-v"},
			wantCode:   ExitUsage,
			wantStderr: "mutually exclusive",
		},
		{
			name:           "unknown command suggests fuzzy match without dumping help",
			args:           []string{testBadCmd},
			wantCode:       ExitUsage,
			wantStderr:     "Did you mean: version?",
			wantNoFullHelp: true,
		},
		{
			name:       "unknown command with json emits error envelope",
			args:       []string{testBadCmd, testFlagJSON},
			wantCode:   ExitUsage,
			wantStdout: `"suggestions":["version"]`,
			wantStderr: testUnknownBadCmd,
		},
		{
			name:         "double dash followed by unknown arg fails with usage error",
			args:         []string{"--", "unknown"},
			wantCode:     ExitUsage,
			wantNoStdout: true,
			wantStderr:   `unknown command "unknown"`,
		},
		{
			name:         "unknown flag before positional reports unknown flag",
			args:         []string{"--unknown-flag", "someval"},
			wantCode:     ExitUsage,
			wantNoStdout: true,
			wantStderr:   `unknown flag "--unknown-flag"`,
		},
		{
			name:         "json=false disables json error envelope",
			args:         []string{testFlagJSON, "--json=false", testBadCmd},
			wantCode:     ExitUsage,
			wantNoStdout: true,
			wantStderr:   testUnknownBadCmd,
		},
		{
			name:       "json=1 enables json error envelope",
			args:       []string{"--json=1", testBadCmd},
			wantCode:   ExitUsage,
			wantStdout: `"code":2`,
			wantStderr: testUnknownBadCmd,
		},
		{
			name:         "home flag value --json does not trigger json mode",
			args:         []string{"--home", testFlagJSON, testBadCmd},
			wantCode:     ExitUsage,
			wantNoStdout: true,
			wantStderr:   testUnknownBadCmd,
		},
	})
}

func TestJSONFormattingTTYVsNonTTY(t *testing.T) {
	t.Parallel()

	var ttyOut, ttyErr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testCmdVersion, testFlagJSON}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &ttyOut,
		stderr:      &ttyErr,
		stdoutIsTTY: new(true),
		getenv:      emptyEnv,
	})
	if code != ExitOK {
		t.Fatalf("TTY version --json exited %d", code)
	}

	if !strings.Contains(ttyOut.String(), "\n  \"version\":") {
		t.Errorf("expected 2-space indented JSON on TTY stdout, got %q", ttyOut.String())
	}

	var pipeOut, pipeErr bytes.Buffer

	code = runWithOptions(t.Context(), []string{testCmdVersion, testFlagJSON}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &pipeOut,
		stderr:      &pipeErr,
		stdoutIsTTY: new(false),
		getenv:      emptyEnv,
	})
	if code != ExitOK {
		t.Fatalf("non-TTY version --json exited %d", code)
	}

	if strings.Contains(pipeOut.String(), "\n  ") {
		t.Errorf("expected compact JSON on non-TTY stdout, got %q", pipeOut.String())
	}
}

func TestHandleCommandError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		err        error
		jsonMode   bool
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "RuntimeError with json emits exit 1 envelope",
			err:        &RuntimeError{Message: "disk full", Hint: "free space"},
			jsonMode:   true,
			wantCode:   ExitRuntime,
			wantStdout: `"code":1`,
			wantStderr: "disk full",
		},
		{
			name:       "generic error with json emits exit 1 envelope",
			err:        errors.New("unexpected failure"),
			jsonMode:   true,
			wantCode:   ExitRuntime,
			wantStdout: `"code":1`,
			wantStderr: "unexpected failure",
		},
		{
			name:     "ErrEmptyStdinSelection returns ExitOK silently",
			err:      ErrEmptyStdinSelection,
			jsonMode: true,
			wantCode: ExitOK,
		},
		{
			name:     "AbortError returns ExitFindings silently",
			err:      &AbortError{},
			jsonMode: false,
			wantCode: ExitFindings,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			env := &runEnv{stdout: &stdout, stderr: &stderr}

			got := handleCommandError(t.Context(), env, tc.err, tc.jsonMode)
			if got != tc.wantCode {
				t.Fatalf("handleCommandError = %d, want %d", got, tc.wantCode)
			}

			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Errorf("stdout = %q, want substring %q", stdout.String(), tc.wantStdout)
			}

			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestMutatingEnvelopeNonNullSlices(t *testing.T) {
	t.Parallel()

	env := NewMutatingEnvelope("enable", true)

	var buf bytes.Buffer
	if err := WriteJSON(&buf, env, false); err != nil {
		t.Fatalf("WriteJSON failed: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	for _, key := range []string{"actions", "warnings", "errors"} {
		val, ok := decoded[key].([]any)
		if !ok || val == nil {
			t.Errorf("key %q = %#v, want non-null empty JSON array", key, decoded[key])
		}
	}
}

func TestSignalExitCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cause    error
		wantCode int
	}{
		{
			name:     "SIGINT maps to 130",
			cause:    &signalCancelError{sig: syscall.SIGINT, code: ExitSIGINT},
			wantCode: ExitSIGINT,
		},
		{
			name:     "SIGTERM maps to 143",
			cause:    &signalCancelError{sig: syscall.SIGTERM, code: ExitSIGTERM},
			wantCode: ExitSIGTERM,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(tc.cause)

			var stdout, stderr bytes.Buffer

			got := runWithOptions(ctx, []string{testCmdVersion}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
			if got != tc.wantCode {
				t.Errorf("Run with canceled signal context = %d, want %d", got, tc.wantCode)
			}

			env := &runEnv{stdout: &stdout, stderr: &stderr}
			if errCode := handleCommandError(ctx, env, context.Canceled, true); errCode != tc.wantCode {
				t.Errorf("handleCommandError with signal cause = %d, want %d", errCode, tc.wantCode)
			}

			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Errorf("expected no error output on signal abort, got stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
		})
	}
}

func TestWithSignalContextConcurrentCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := WithSignalContext(t.Context())

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			cancel()
		})
	}

	wg.Wait()

	if ctx.Err() == nil {
		t.Error("expected context to be canceled after cancel()")
	}
}

func TestSubcommandHelpPrintsFlags(t *testing.T) {
	t.Parallel()

	var lintOut, lintErr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testCmdLint, testHelpArg}, runOptions{
		stdin:  strings.NewReader(""),
		stdout: &lintOut,
		stderr: &lintErr,
		getenv: emptyEnv,
	})
	if code != ExitOK {
		t.Fatalf("lint --help exited %d", code)
	}

	for _, want := range []string{"Flags:", "-a, --all", testRuleArg, testFixArg, "--strict"} {
		if !strings.Contains(lintOut.String(), want) {
			t.Errorf("lint --help missing %q:\n%s", want, lintOut.String())
		}
	}

	var budgetOut, budgetErr bytes.Buffer

	code = runWithOptions(t.Context(), []string{"budget", testHelpArg}, runOptions{
		stdin:  strings.NewReader(""),
		stdout: &budgetOut,
		stderr: &budgetErr,
		getenv: emptyEnv,
	})
	if code != ExitOK {
		t.Fatalf("budget --help exited %d", code)
	}

	for _, want := range []string{"Flags:", "-p, --profile", "--max", "--include-references", "--strict"} {
		if !strings.Contains(budgetOut.String(), want) {
			t.Errorf("budget --help missing %q:\n%s", want, budgetOut.String())
		}
	}
}

func TestSubcommandFlagValueJSONDoesNotEnableJSONEnvelope(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testCmdLint, testRuleArg, testFlagJSON, "--unknown-flag"}, runOptions{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		getenv: emptyEnv,
	})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want %d", code, ExitUsage)
	}

	if stdout.Len() != 0 {
		t.Errorf("expected no JSON error envelope on stdout when --json is a value to --rule, got %q", stdout.String())
	}
}

const testFlagVersion = "--version"

func TestGlobalVersionFlagWithSubcommands(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		args       []string
		wantSubstr string
	}{
		{name: "lint --version", args: []string{testCmdLint, testFlagVersion}, wantSubstr: "ars " + Version},
		{name: "--version lint", args: []string{testFlagVersion, testCmdLint}, wantSubstr: "ars " + Version},
		{name: "lint --all --version", args: []string{testCmdLint, "--all", testFlagVersion}, wantSubstr: "ars " + Version},
		{name: "budget --all -V", args: []string{"budget", "--all", "-V"}, wantSubstr: "ars " + Version},
		{name: "lint --version --json", args: []string{testCmdLint, testFlagVersion, testFlagJSON}, wantSubstr: `"version":"` + Version + `"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := runWithOptions(t.Context(), tc.args, runOptions{
				stdin:  strings.NewReader(""),
				stdout: &stdout,
				stderr: &stderr,
				getenv: emptyEnv,
			})
			if code != ExitOK {
				t.Fatalf("exit = %d, want 0 (stderr=%q)", code, stderr.String())
			}

			if !strings.Contains(stdout.String(), tc.wantSubstr) {
				t.Errorf("stdout = %q, want substring %q", stdout.String(), tc.wantSubstr)
			}
		})
	}
}

func TestHelpVersionPrecedenceEmptyHomeAndDoubleDashUnknown(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name          string
		args          []string
		wantCode      int
		wantStdout    string
		wantStderr    string
		wantNotStderr string
	}{
		{
			name:       "root --help wins over --version",
			args:       []string{testHelpArg, testFlagVersion},
			wantCode:   ExitOK,
			wantStdout: "Usage: ars <command> [flags]",
		},
		{
			name:       "root --help --version --json rejects json for help",
			args:       []string{testHelpArg, testFlagVersion, testFlagJSON},
			wantCode:   ExitUsage,
			wantStderr: `command "help" does not support --json`,
		},
		{
			name:       "root --help wins over post-double-dash positional",
			args:       []string{testHelpArg, "--", "badcmd"},
			wantCode:   ExitOK,
			wantStdout: "Usage: ars <command> [flags]",
		},
		{
			name:       "help --help prints help command usage",
			args:       []string{"help", testHelpArg},
			wantCode:   ExitOK,
			wantStdout: "Usage: ars help [command]",
		},
		{
			name:       "help --help --version prints help command usage",
			args:       []string{"help", testHelpArg, testFlagVersion},
			wantCode:   ExitOK,
			wantStdout: "Usage: ars help [command]",
		},
		{
			name:       "version --version extra rejects positional argument",
			args:       []string{testCmdVersion, testFlagVersion, "extra"},
			wantCode:   ExitUsage,
			wantStderr: "version does not accept positional arguments",
		},
		{
			name:          "double dash before valid command does not self-suggest",
			args:          []string{"--", testCmdLint},
			wantCode:      ExitUsage,
			wantStderr:    `unknown command "lint"`,
			wantNotStderr: "Did you mean: lint?",
		},
		{
			name:       "explicit empty --home returns usage error",
			args:       []string{"--home", "", testCmdVersion},
			wantCode:   ExitUsage,
			wantStderr: "--home cannot be empty",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := runWithOptions(t.Context(), tc.args, runOptions{
				stdin:  strings.NewReader(""),
				stdout: &stdout,
				stderr: &stderr,
				getenv: emptyEnv,
			})
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout.String(), stderr.String())
			}

			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Errorf("stdout = %q, want %q", stdout.String(), tc.wantStdout)
			}

			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Errorf("stderr = %q, want %q", stderr.String(), tc.wantStderr)
			}

			if tc.wantNotStderr != "" && strings.Contains(stderr.String(), tc.wantNotStderr) {
				t.Errorf("stderr = %q, must not contain %q", stderr.String(), tc.wantNotStderr)
			}
		})
	}
}

func TestCompletionMetadataParity(t *testing.T) {
	t.Parallel()

	reg := defaultRegistry()
	meta := completion.CanonicalCommands()

	gotCmds := make(map[string][]string, len(reg))
	for name, spec := range reg {
		if spec.hidden {
			continue
		}

		aliases := slices.Clone(spec.aliases)
		slices.Sort(aliases)
		gotCmds[name] = aliases
	}

	wantCmds := make(map[string][]string, len(meta))
	for _, c := range meta {
		aliases := slices.Clone(c.Aliases)
		slices.Sort(aliases)
		wantCmds[c.Name] = aliases
	}

	if len(gotCmds) != len(wantCmds) {
		t.Fatalf("visible command count mismatch: cli=%d completion=%d", len(gotCmds), len(wantCmds))
	}

	for name, wantAliases := range wantCmds {
		gotAliases, ok := gotCmds[name]
		if !ok {
			t.Errorf("command %q in completion metadata missing from cli registry", name)
			continue
		}

		if !slices.Equal(gotAliases, wantAliases) {
			t.Errorf("command %q aliases mismatch: cli=%v completion=%v", name, gotAliases, wantAliases)
		}
	}

	var cliFlags []string

	for _, def := range GlobalFlagDefs() {
		if def.Long != "" {
			cliFlags = append(cliFlags, "--"+def.Long)
		}

		if def.Short != "" {
			cliFlags = append(cliFlags, "-"+def.Short)
		}
	}

	compFlags := completion.CanonicalGlobalFlags()

	slices.Sort(cliFlags)
	slices.Sort(compFlags)

	if !slices.Equal(cliFlags, compFlags) {
		t.Errorf("global flags mismatch: cli=%v completion=%v", cliFlags, compFlags)
	}
}

func TestCLI_PropagatesGitTimeoutViaGetenv(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testCmdInit, testFlagHome, homeDir, "-C", projDir}, runOptions{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		getenv: mapEnv(map[string]string{gitx.EnvGitTimeout: "notaduration"}),
	})
	if code != ExitRuntime {
		t.Fatalf("init with invalid ARS_GIT_TIMEOUT exit = %d, want %d (stdout=%q stderr=%q)", code, ExitRuntime, stdout.String(), stderr.String())
	}

	if !strings.Contains(stderr.String(), gitx.EnvGitTimeout) {
		t.Fatalf("expected stderr to mention %s, got %q", gitx.EnvGitTimeout, stderr.String())
	}
}
