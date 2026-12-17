// File errors.go defines the process exit-code constants and typed CLI error
// values used to map command failures to exit codes and structured diagnostics.

package cli

import "errors"

const (
	// ExitOK indicates successful execution.
	ExitOK = 0
	// ExitRuntime indicates a runtime or I/O failure.
	ExitRuntime = 1
	// ExitUsage indicates a CLI usage, flag, or non-interactive guard error.
	ExitUsage = 2
	// ExitFindings indicates completion with findings, conflicts, or user abort.
	ExitFindings = 3
	// ExitSIGINT indicates termination by SIGINT (128 + 2).
	ExitSIGINT = 130
	// ExitSIGTERM indicates termination by SIGTERM (128 + 15).
	ExitSIGTERM = 143
)

// ErrEmptyStdinSelection indicates that "-" was passed and stdin contained zero
// non-blank skill names, so the command should exit cleanly as a no-op.
var ErrEmptyStdinSelection = errors.New("empty stdin selection")

// UsageError represents an invalid CLI invocation or non-interactive refusal,
// mapped to ExitUsage with optional hint and spelling suggestions.
type UsageError struct {
	Message     string
	Hint        string
	Suggestions []string
}

// Error implements the error interface.
func (e *UsageError) Error() string {
	return e.Message
}

// RuntimeError represents a runtime or I/O failure mapped to ExitRuntime.
type RuntimeError struct {
	Message string
	Hint    string
	Err     error
}

// Error implements the error interface.
func (e *RuntimeError) Error() string {
	return e.Message
}

// Unwrap returns the underlying cause for errors.Is and errors.AsType.
func (e *RuntimeError) Unwrap() error {
	return e.Err
}

// AbortError indicates the user aborted an interactive prompt or picker.
// Command dispatch maps AbortError to ExitFindings without emitting an error
// envelope or additional stderr output.
type AbortError struct{}

// Error implements the error interface.
func (*AbortError) Error() string {
	return "aborted"
}

// FindingsError indicates a check command completed with blocking findings or
// threshold violations after emitting its report. Command dispatch maps
// FindingsError to ExitFindings without emitting an error envelope or extra
// stderr output.
type FindingsError struct{}

// Error implements the error interface.
func (*FindingsError) Error() string {
	return "findings"
}
