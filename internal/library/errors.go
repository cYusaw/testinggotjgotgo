// File errors.go defines sentinel and structured domain errors returned by
// internal/library operations so CLI layers can map them to stable exit codes.

package library

import (
	"ars/internal/schema"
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

// SkillExistsError reports that a store entry already exists for Skill when
// overwriting was not requested or is disallowed.
type SkillExistsError struct {
	Skill        string
	ExistingKind schema.SkillKind
	AllowForce   bool
}

// Error implements the error interface.
func (e *SkillExistsError) Error() string {
	if e.ExistingKind != "" {
		return fmt.Sprintf("skill %q already exists in store (kind: %s)", e.Skill, e.ExistingKind)
	}

	return fmt.Sprintf("skill %q already exists in store", e.Skill)
}

// SkillNotFoundError reports that a requested skill does not exist in the
// library store.
type SkillNotFoundError struct {
	Skill       string
	Suggestions []string
}

// Error implements the error interface.
func (e *SkillNotFoundError) Error() string {
	return fmt.Sprintf("skill %q not found in library store", e.Skill)
}

// LinkTargetError reports an invalid source path passed to Link.
type LinkTargetError struct {
	Path   string
	Reason string
	Hint   string
}

// Error implements the error interface.
func (e *LinkTargetError) Error() string {
	if e.Path == "" {
		return e.Reason
	}

	return fmt.Sprintf("invalid link path %q: %s", e.Path, e.Reason)
}

// DanglingLinkError reports a linked store entry whose external target cannot
// be resolved or is not a directory.
type DanglingLinkError struct {
	Skill  string
	Target string
	Reason string
}

// Error implements the error interface.
func (e *DanglingLinkError) Error() string {
	if e.Target != "" && e.Reason != "" {
		return fmt.Sprintf("linked skill %q %s %q", e.Skill, e.Reason, e.Target)
	}

	if e.Target != "" {
		return fmt.Sprintf("linked skill %q points to missing target %q", e.Skill, e.Target)
	}

	return fmt.Sprintf("linked skill %q has a dangling target", e.Skill)
}

// NoEditorError reports that no editor command is configured via environment
// variables or config.json.
type NoEditorError struct{}

// Error implements the error interface.
func (e *NoEditorError) Error() string {
	return "No editor configured. Set one with 'ars config set editor <cmd>' or $EDITOR."
}

// EditorCommandError reports a malformed editor command string.
type EditorCommandError struct {
	Command string
	Reason  string
}

// Error implements the error interface.
func (e *EditorCommandError) Error() string {
	return fmt.Sprintf("invalid editor command %q: %s", e.Command, e.Reason)
}

// EditorExitError reports a non-zero exit status from the launched editor.
type EditorExitError struct {
	Command string
	Err     error
}

// Error implements the error interface.
func (e *EditorExitError) Error() string {
	return fmt.Sprintf("editor %q exited with error: %v", e.Command, e.Err)
}

// Unwrap returns the underlying process execution error.
func (e *EditorExitError) Unwrap() error {
	return e.Err
}

// EditPathError reports an invalid, escaping, or missing relative path passed
// to Edit.
type EditPathError struct {
	Skill   string
	RelPath string
	Reason  string
	Hint    string
	Err     error
}

// Error implements the error interface.
func (e *EditPathError) Error() string {
	if e.RelPath != "" {
		return fmt.Sprintf("cannot open %q in skill %q: %s", e.RelPath, e.Skill, e.Reason)
	}

	return e.Reason
}

// Unwrap returns the underlying filesystem error, if any.
func (e *EditPathError) Unwrap() error {
	return e.Err
}

// ConcurrentEditError reports that a skill was removed or replaced by another
// process while an unlocked edit session was open.
type ConcurrentEditError struct {
	Skill  string
	Detail string
}

// Error implements the error interface.
func (e *ConcurrentEditError) Error() string {
	return fmt.Sprintf("skill %q was modified concurrently while editing: %s", e.Skill, e.Detail)
}

// Action describes a single planned or applied library mutation for human and
// JSON reporting.
type Action struct {
	Kind   string
	Target string
	Detail string
	Diff   string
}
