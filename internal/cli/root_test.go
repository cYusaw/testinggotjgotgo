package cli_test

import (
	"ars/internal/cli"
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "no args prints usage",
			args:       nil,
			wantCode:   cli.ExitOK,
			wantStdout: "Usage: ars <command> [flags]",
		},
		{
			name:       "help flag prints usage",
			args:       []string{"--help"},
			wantCode:   cli.ExitOK,
			wantStdout: "ars — local-first skill manager",
		},
		{
			name:       "version flag prints version",
			args:       []string{"--version"},
			wantCode:   cli.ExitOK,
			wantStdout: "ars " + cli.Version,
		},
		{
			name:       "unknown command returns usage error",
			args:       []string{"bogus"},
			wantCode:   cli.ExitUsage,
			wantStderr: `unknown command "bogus"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			got := cli.Run(tc.args, &stdout, &stderr)
			if got != tc.wantCode {
				t.Fatalf("Run(%v) = %d, want %d", tc.args, got, tc.wantCode)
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
