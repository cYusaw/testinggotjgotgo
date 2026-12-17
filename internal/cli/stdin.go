package cli

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// ReadSkillNamesFromStdin resolves skill names when positional arguments
// contain the "-" stdin sentinel. It rejects "-" on a TTY or combined with
// explicit skill names. When stdin yields zero non-blank lines, it returns
// ErrEmptyStdinSelection so callers can exit cleanly with ExitOK.
func ReadSkillNamesFromStdin(r io.Reader, stdinIsTTY bool, positional []string) ([]string, error) {
	hasDash := false
	hasOther := false

	for _, arg := range positional {
		if arg == "-" {
			hasDash = true
		} else {
			hasOther = true
		}
	}

	if !hasDash {
		return positional, nil
	}

	if hasOther {
		return nil, &UsageError{
			Message: "cannot combine '-' stdin input with explicit skill names",
			Hint:    "pass either skill names or '-' alone",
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

func scanNonBlankLines(r io.Reader) ([]string, error) {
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
