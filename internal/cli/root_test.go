package cli

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"strings"
	"syscall"
	"testing"
)

const (
	testCmdVersion = "version"
	testFlagJSON   = "--json"
)

func TestRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		args           []string
		wantCode       int
		wantStdout     string
		wantStderr     string
		wantNoFullHelp bool
	}{
		{
			name:       "no args prints usage",
			args:       nil,
			wantCode:   ExitOK,
			wantStdout: "Usage: ars <command> [flags]",
		},
		{
			name:       "help flag prints usage",
			args:       []string{"--help"},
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
			name:           "help unknown command suggests match",
			args:           []string{cmdHelpName, "versin"},
			wantCode:       ExitUsage,
			wantStderr:     "Did you mean: version?",
			wantNoFullHelp: true,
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
			args:       []string{"--help", testFlagJSON},
			wantCode:   ExitUsage,
			wantStdout: `"code":2`,
			wantStderr: `does not support --json`,
		},
		{
			name:       "version flag prints version",
			args:       []string{"--version"},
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
		{
			name:       "quiet and verbose conflict returns usage error",
			args:       []string{testCmdVersion, "-q", "-v"},
			wantCode:   ExitUsage,
			wantStderr: "mutually exclusive",
		},
		{
			name:           "unknown command suggests fuzzy match without dumping help",
			args:           []string{"versin"},
			wantCode:       ExitUsage,
			wantStderr:     "Did you mean: version?",
			wantNoFullHelp: true,
		},
		{
			name:       "unknown command with json emits error envelope",
			args:       []string{"versin", testFlagJSON},
			wantCode:   ExitUsage,
			wantStdout: `"suggestions":["version"]`,
			wantStderr: `unknown command "versin"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			got := Run(t.Context(), tc.args, strings.NewReader(""), &stdout, &stderr)
			if got != tc.wantCode {
				t.Fatalf("Run(%v) = %d, want %d (stdout=%q stderr=%q)", tc.args, got, tc.wantCode, stdout.String(), stderr.String())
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

func TestJSONFormattingTTYVsNonTTY(t *testing.T) {
	t.Parallel()

	isTTY := true
	notTTY := false

	var ttyOut, ttyErr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testCmdVersion, testFlagJSON}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &ttyOut,
		stderr:      &ttyErr,
		stdoutIsTTY: &isTTY,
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
		stdoutIsTTY: &notTTY,
	})
	if code != ExitOK {
		t.Fatalf("non-TTY version --json exited %d", code)
	}

	if strings.Contains(pipeOut.String(), "\n  ") {
		t.Errorf("expected compact JSON on non-TTY stdout, got %q", pipeOut.String())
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

			got := Run(ctx, []string{testCmdVersion}, strings.NewReader(""), &stdout, &stderr)
			if got != tc.wantCode {
				t.Errorf("Run with canceled signal context = %d, want %d", got, tc.wantCode)
			}
		})
	}
}
