// File errors.go defines sentinel and structured domain errors returned by
// internal/library operations so CLI layers can map them to stable exit codes.

package library

import (
	"errors"
	"fmt"
	"strings"
)

// ErrLockDrift indicates that lock.json or store state changed concurrently
// between pre-lock inspection and post-lock verification.
var ErrLockDrift = errors.New("concurrent library modification detected")

// LockDriftError reports a concurrent modification detected after acquiring
// the library advisory lock.
type LockDriftError struct {
	Skill  string
	Detail string
}

// Error implements the error interface.
func (e *LockDriftError) Error() string {
	if e.Skill != "" && e.Detail != "" {
		return fmt.Sprintf("concurrent modification for skill %q: %s", e.Skill, e.Detail)
	}

	if e.Detail != "" {
		return "concurrent library modification: " + e.Detail
	}

	return ErrLockDrift.Error()
}

// Unwrap allows errors.Is(err, ErrLockDrift) matching.
func (e *LockDriftError) Unwrap() error {
	return ErrLockDrift
}

// InvalidSkillNameError reports a skill name that fails naming validation.
type InvalidSkillNameError struct {
	Name string
	Err  error
}

// Error implements the error interface.
func (e *InvalidSkillNameError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}

	return fmt.Sprintf("invalid skill name %q", e.Name)
}

// Unwrap returns the underlying naming validation error.
func (e *InvalidSkillNameError) Unwrap() error {
	return e.Err
}

// NoBackupsError reports that no saved backups exist for the requested skill.
type NoBackupsError struct {
	Skill       string
	Suggestions []string
}

// Error implements the error interface.
func (e *NoBackupsError) Error() string {
	return fmt.Sprintf("no backups found for skill %q", e.Skill)
}

// InvalidBackupSelectorError reports a malformed, disallowed, or unmatched
// --backup selector value.
type InvalidBackupSelectorError struct {
	Skill    string
	Selector string
	Reason   string
}

// Error implements the error interface.
func (e *InvalidBackupSelectorError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("invalid backup selector %q for skill %q: %s", e.Selector, e.Skill, e.Reason)
	}

	return fmt.Sprintf("backup %q not found for skill %q", e.Selector, e.Skill)
}

// AmbiguousBackupError reports a --backup prefix matching multiple backups.
type AmbiguousBackupError struct {
	Skill      string
	Selector   string
	Candidates []string
}

// Error implements the error interface.
func (e *AmbiguousBackupError) Error() string {
	return fmt.Sprintf(
		"ambiguous backup prefix %q for skill %q (matches: %s)",
		e.Selector,
		e.Skill,
		strings.Join(e.Candidates, ", "),
	)
}

// InvalidKeepError reports a negative --keep retention count.
type InvalidKeepError struct {
	Keep int
}

// Error implements the error interface.
func (e *InvalidKeepError) Error() string {
	return fmt.Sprintf("--keep must be non-negative (got %d)", e.Keep)
}

// PruneFlagConflictError reports combining mutually exclusive --keep and --all.
type PruneFlagConflictError struct{}

// Error implements the error interface.
func (e *PruneFlagConflictError) Error() string {
	return "--keep and --all cannot be used together"
}

// Action describes a single planned or applied library mutation for human and
// JSON reporting.
type Action struct {
	Kind   string
	Target string
	Detail string
	Diff   string
}
