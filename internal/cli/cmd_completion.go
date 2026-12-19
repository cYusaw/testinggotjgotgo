// File cmd_completion.go implements the "ars completion" command and the hidden
// "ars __complete" dynamic completion helper.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/not-lucky/ars/internal/completion"
)

const (
	cmdCompletionName     = "completion"
	cmdHiddenCompleteName = "__complete"
)

// completionCommandSpec returns the commandSpec for "ars completion".
func completionCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdCompletionName,
		summary: "Generate static shell completion script",
		usage:   "ars completion <bash|zsh|fish|powershell>",
		run:     runCompletion,
	}
}

// hiddenCompleteCommandSpec returns the hidden commandSpec for "ars __complete".
func hiddenCompleteCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdHiddenCompleteName,
		hidden:  true,
		summary: "Emit dynamic shell completion candidates",
		usage:   "ars __complete <skills|profiles|targets|backup-skills>",
		run:     runHiddenComplete,
	}
}

// runCompletion handles "ars completion <bash|zsh|fish|powershell>".
func runCompletion(_ context.Context, env *runEnv, parsed *ParsedFlags) error {
	if env.global.JSON {
		return &UsageError{Message: "command \"completion\" does not support --json"}
	}

	if len(parsed.Positionals) != 1 {
		return &UsageError{
			Message: "completion requires exactly one shell argument",
			Hint:    "usage: ars completion <" + strings.Join(completion.AllShells(), "|") + ">",
		}
	}

	script, err := completion.Script(parsed.Positionals[0])
	if err != nil {
		if shellErr, ok := errors.AsType[*completion.UnsupportedShellError](err); ok {
			return &UsageError{
				Message: shellErr.Error(),
				Hint:    "supported shells: " + strings.Join(completion.AllShells(), ", "),
			}
		}

		return &RuntimeError{Message: err.Error(), Err: err}
	}

	if _, err := fmt.Fprint(env.stdout, script); err != nil {
		return fmt.Errorf("write completion script: %w", err)
	}

	return nil
}

// runHiddenComplete handles the hidden "ars __complete <topic>" helper.
// Missing/corrupt files, unknown topics, or out-of-project targets fail
// silently with empty stdout, empty stderr, and exit 0.
func runHiddenComplete(_ context.Context, env *runEnv, parsed *ParsedFlags) error {
	if env.global.JSON {
		return &UsageError{Message: "command \"__complete\" does not support --json"}
	}

	if len(parsed.Positionals) != 1 {
		return nil
	}

	homeDir, workDir, ok := resolveCompleteDirs(env.global)
	if !ok {
		return nil
	}

	candidates := completion.CompleteTopic(parsed.Positionals[0], homeDir, workDir)
	for _, candidate := range candidates {
		_, _ = fmt.Fprintln(env.stdout, candidate)
	}

	return nil
}

// resolveCompleteDirs resolves home and working directories for dynamic
// completion, returning ok=false instead of an error to uphold the silent
// failure contract.
func resolveCompleteDirs(global GlobalOptions) (string, string, bool) {
	homeDir, err := resolveHomeDir(global)
	if err != nil {
		return "", "", false
	}

	workDir, err := resolveWorkDir(global)
	if err != nil {
		return "", "", false
	}

	return homeDir, workDir, true
}
