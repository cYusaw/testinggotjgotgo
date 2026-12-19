// File stdin.go resolves piped newline-delimited skill names when commands
// receive the "-" stdin sentinel.

package cli

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"strings"
)

// ReadSkillNamesFromStdin resolves skill names when positional arguments
// contain the "-" stdin sentinel. It rejects "-" on a TTY or combined with
// any other argument (including duplicate "-"). When stdin yields zero
// non-blank lines, it returns ErrEmptyStdinSelection so callers can exit
// cleanly with ExitOK.
func ReadSkillNamesFromStdin(r io.Reader, stdinIsTTY bool, positional []string) ([]string, error) {
	if !slices.Contains(positional, "-") {
		return positional, nil
	}

	// Validate argument exclusivity before checking stdinIsTTY so combining "-"
	// with other arguments reports the same usage error regardless of TTY state.
	if len(positional) > 1 {
		return nil, &UsageError{
			Message: "cannot combine '-' stdin input with other positional arguments",
			Hint:    "pass either skill names or a single '-' alone",
		}
	}

	if stdinIsTTY {
		return nil, &UsageError{
			Message: "'-' requires piped stdin input, not an interactive terminal",
			Hint:    "pipe newline-delimited skill names into stdin, or pass skill names as arguments",
		}
	}

	names, err := scanNonBlankLines(r)
	if err != nil {
		return nil, err
	}

	if len(names) == 0 {
		return nil, ErrEmptyStdinSelection
	}

	return names, nil
}

// scanNonBlankLines reads newline-delimited lines from r using bufio.Scanner's
// default 64 KiB token limit, stripping CRLF endings and skipping blank lines.
func scanNonBlankLines(r io.Reader) ([]string, error) {
	if r == nil {
		return nil, nil
	}

	scanner := bufio.NewScanner(r)

	var lines []string

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		line = strings.TrimSpace(line)

		if line == "" {
			continue
		}

		lines = append(lines, line)
	}

	if err := scanner.Err(); err != nil {
		return nil, &RuntimeError{
			Message: fmt.Sprintf("read stdin: %v", err),
			Err:     err,
		}
	}

	return lines, nil
}
