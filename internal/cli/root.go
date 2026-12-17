// Package cli implements the ars command-line interface.
package cli

import (
	"fmt"
	"io"
)

const (
	// ExitOK indicates successful execution.
	ExitOK = 0
	// ExitRuntime indicates a runtime failure.
	ExitRuntime = 1
	// ExitUsage indicates a CLI usage error.
	ExitUsage = 2
	// ExitFindings indicates completion with findings or conflicts.
	ExitFindings = 3
)

// Version is overridden at build time via ldflags.
var Version = "0.1.0-dev"

// Run executes the ars CLI and returns a process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	if isHelpRequest(args) {
		if err := printUsage(stdout); err != nil {
			return ExitRuntime
		}

		return ExitOK
	}

	if isVersionRequest(args) {
		if _, err := fmt.Fprintf(stdout, "ars %s\n", Version); err != nil {
			return ExitRuntime
		}

		return ExitOK
	}

	if _, err := fmt.Fprintf(stderr, "ars: unknown command %q\n", args[0]); err != nil {
		return ExitRuntime
	}

	return ExitUsage
}

func isHelpRequest(args []string) bool {
	if len(args) == 0 {
		return true
	}

	switch args[0] {
	case "-h", "--help", "help":
		return true
	default:
		return false
	}
}

func isVersionRequest(args []string) bool {
	return args[0] == "--version" || args[0] == "version"
}

func printUsage(w io.Writer) error {
	_, err := fmt.Fprint(w,
		"ars — local-first skill manager for AI coding agents\n"+
			"Usage: ars <command> [flags]\n"+
			"Run 'ars --version' to print the version.\n",
	)
	if err != nil {
		return fmt.Errorf("write usage: %w", err)
	}

	return nil
}
