// File stdin_test.go tests newline-delimited skill name reading from piped
// stdin, CRLF trimming, empty selections, and TTY/argument guards.

package cli_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/cli"
)

func TestReadSkillNamesFromStdin(t *testing.T) {
	t.Parallel()

	t.Run("CRLF trimming and blank line skipping", func(t *testing.T) {
		t.Parallel()

		input := "alpha\r\n\r\n  beta  \n\n gamma\r\n"

		got, err := cli.ReadSkillNamesFromStdin(strings.NewReader(input), false, []string{"-"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		want := []string{"alpha", "beta", "gamma"}
		if !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	})

	t.Run("empty stream returns ErrEmptyStdinSelection", func(t *testing.T) {
		t.Parallel()

		_, err := cli.ReadSkillNamesFromStdin(strings.NewReader("\r\n   \n"), false, []string{"-"})
		if !errors.Is(err, cli.ErrEmptyStdinSelection) {
			t.Fatalf("err = %v, want ErrEmptyStdinSelection", err)
		}
	})

	t.Run("rejects dash on TTY", func(t *testing.T) {
		t.Parallel()

		_, err := cli.ReadSkillNamesFromStdin(strings.NewReader("alpha\n"), true, []string{"-"})
		if _, ok := errors.AsType[*cli.UsageError](err); !ok {
			t.Fatalf("err = %v, want *UsageError", err)
		}
	})

	t.Run("rejects dash combined with explicit skill names", func(t *testing.T) {
		t.Parallel()

		_, err := cli.ReadSkillNamesFromStdin(strings.NewReader("alpha\n"), false, []string{"foo", "-"})
		if _, ok := errors.AsType[*cli.UsageError](err); !ok {
			t.Fatalf("err = %v, want *UsageError", err)
		}
	})

	t.Run("rejects duplicate dash", func(t *testing.T) {
		t.Parallel()

		_, err := cli.ReadSkillNamesFromStdin(strings.NewReader("alpha\n"), false, []string{"-", "-"})
		if _, ok := errors.AsType[*cli.UsageError](err); !ok {
			t.Fatalf("err = %v, want *UsageError", err)
		}
	})

	t.Run("passthrough without dash", func(t *testing.T) {
		t.Parallel()

		got, err := cli.ReadSkillNamesFromStdin(strings.NewReader(""), true, []string{"foo", "bar"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if !slices.Equal(got, []string{"foo", "bar"}) {
			t.Errorf("got %v, want [foo bar]", got)
		}
	})
}

func TestReadSkillNamesFromStdinNilReader(t *testing.T) {
	t.Parallel()

	_, err := cli.ReadSkillNamesFromStdin(nil, false, []string{"-"})
	if !errors.Is(err, cli.ErrEmptyStdinSelection) {
		t.Fatalf("ReadSkillNamesFromStdin(nil) err = %v, want ErrEmptyStdinSelection", err)
	}
}
