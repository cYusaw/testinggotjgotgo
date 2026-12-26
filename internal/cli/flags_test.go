// File flags_test.go tests interspersed flag parsing, delimiters, flag error
// handling (including bundled short flag rejection), and NO_COLOR/TERM color
// rules.

package cli_test

import (
	"slices"
	"testing"

	"github.com/not-lucky/ars/internal/cli"
)

func testFlagDefs() []cli.FlagDef {
	return append(cli.GlobalFlagDefs(),
		cli.FlagDef{Long: "skill", Short: "s", Kind: cli.FlagStringSlice},
		cli.FlagDef{Long: "limit", Kind: cli.FlagInt},
	)
}

func TestParseFlags_Interspersed(t *testing.T) {
	t.Parallel()

	args := []string{"-n", "first", "--skill", "a", "second", "-s=b", "--limit", "15", "-y"}

	parsed, err := cli.ParseFlags(args, testFlagDefs())
	if err != nil {
		t.Fatalf("ParseFlags unexpected error: %v", err)
	}

	if !parsed.Bools["dry-run"] || !parsed.Bools["yes"] {
		t.Errorf("expected dry-run and yes to be true, got %v", parsed.Bools)
	}

	if !slices.Equal(parsed.StringSlices["skill"], []string{"a", "b"}) {
		t.Errorf("skill slice = %v, want [a b]", parsed.StringSlices["skill"])
	}

	if parsed.Ints["limit"] != 15 {
		t.Errorf("limit = %d, want 15", parsed.Ints["limit"])
	}

	if !slices.Equal(parsed.Positionals, []string{"first", "second"}) {
		t.Errorf("positionals = %v, want [first second]", parsed.Positionals)
	}
}

func TestParseFlags_Delimiters(t *testing.T) {
	t.Parallel()

	t.Run("double dash terminates flag parsing", func(t *testing.T) {
		t.Parallel()

		parsed, err := cli.ParseFlags([]string{"-n", "--", "--unknown", "-x"}, testFlagDefs())
		if err != nil {
			t.Fatalf("ParseFlags unexpected error: %v", err)
		}

		if !slices.Equal(parsed.Positionals, []string{"--unknown", "-x"}) {
			t.Errorf("positionals = %v, want [--unknown -x]", parsed.Positionals)
		}
	})

	t.Run("single dash preserved as positional", func(t *testing.T) {
		t.Parallel()

		parsed, err := cli.ParseFlags([]string{"-n", "-"}, testFlagDefs())
		if err != nil {
			t.Fatalf("ParseFlags unexpected error: %v", err)
		}

		if !slices.Equal(parsed.Positionals, []string{"-"}) {
			t.Errorf("positionals = %v, want [-]", parsed.Positionals)
		}
	})
}

func TestParseFlags_Errors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
	}{
		{name: "bundled short flags", args: []string{"-ny"}},
		{name: "invalid integer", args: []string{"--limit", "abc"}},
		{name: "missing string value", args: []string{"--cwd"}},
		{name: "unknown long flag", args: []string{"--bogus"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := cli.ParseFlags(tc.args, testFlagDefs()); err == nil {
				t.Fatalf("ParseFlags(%v) succeeded, want error", tc.args)
			}
		})
	}
}

func TestColorEnabled(t *testing.T) {
	t.Parallel()

	const (
		envNoColor = "NO_COLOR"
		envTerm    = "TERM"
	)

	tests := []struct {
		name        string
		env         map[string]string
		stdoutIsTTY bool
		want        bool
	}{
		{
			name:        "NO_COLOR non-empty disables color",
			env:         map[string]string{envNoColor: "1", envTerm: "xterm-256color"},
			stdoutIsTTY: true,
			want:        false,
		},
		{
			name:        "NO_COLOR empty does not disable color",
			env:         map[string]string{envNoColor: "", envTerm: "xterm-256color"},
			stdoutIsTTY: true,
			want:        true,
		},
		{
			name:        "TERM=dumb disables color",
			env:         map[string]string{envNoColor: "", envTerm: "dumb"},
			stdoutIsTTY: true,
			want:        false,
		},
		{
			name:        "non-TTY stdout disables color",
			env:         map[string]string{envNoColor: "", envTerm: "xterm-256color"},
			stdoutIsTTY: false,
			want:        false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var g cli.GlobalOptions

			getenv := func(k string) string { return tc.env[k] }
			if got := g.ColorEnabled(tc.stdoutIsTTY, getenv); got != tc.want {
				t.Errorf("ColorEnabled(%v) = %v, want %v", tc.stdoutIsTTY, got, tc.want)
			}
		})
	}
}
