// Package gitx provides remote skill source parsing, transport and option
// injection hardening, and safe subprocess execution for Git operations.
package gitx

import "errors"

var (
	// ErrInvalidSource indicates a malformed, conflicting, or disallowed skill
	// source specification (callers map this to a usage error).
	ErrInvalidSource = errors.New("invalid source")

	// ErrInvalidTimeout indicates ARS_GIT_TIMEOUT is malformed or non-positive
	// (callers map this to a usage error).
	ErrInvalidTimeout = errors.New("invalid git timeout")

	// ErrGitUnavailable indicates the git binary could not be located on PATH.
	ErrGitUnavailable = errors.New("git binary not found")

	// ErrGitFailed indicates a git subprocess exited non-zero or timed out.
	ErrGitFailed = errors.New("git command failed")
)

// SourceError describes a source parsing or validation failure along with an
// optional user-facing remediation hint. It always unwraps to ErrInvalidSource.
type SourceError struct {
	Message string
	Hint    string
	Err     error
}

// Error returns the human-readable validation error message.
func (e *SourceError) Error() string {
	if e.Message != "" {
		return e.Message
	}

	if e.Err != nil {
		return e.Err.Error()
	}

	return ErrInvalidSource.Error()
}

// Unwrap returns the underlying error, defaulting to ErrInvalidSource so
// errors.Is(err, ErrInvalidSource) always succeeds.
func (e *SourceError) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}

	return ErrInvalidSource
}

// newSourceError constructs a SourceError wrapping ErrInvalidSource.
func newSourceError(message, hint string) error {
	return &SourceError{
		Message: message,
		Hint:    hint,
		Err:     ErrInvalidSource,
	}
}
