// File errors.go defines sentinel and structured domain errors returned by
// internal/library operations so CLI layers can map them to stable exit codes.

package library

import (
	"errors"
	"fmt"
	"strings"

	"github.com/not-lucky/ars/internal/schema"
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

// NoSkillsFoundError reports that no directories containing SKILL.md were
// discovered in the requested source.
type NoSkillsFoundError struct {
	Source string
}

// Error implements the error interface.
func (e *NoSkillsFoundError) Error() string {
	return fmt.Sprintf("no skills containing SKILL.md found in %q", e.Source)
}

// SkillSelectorError reports a --skill (or skills.sh) selector that matched
// either zero or multiple discovered skills.
type SkillSelectorError struct {
	Selector  string
	Matches   []string
	Available []string
}

// Error implements the error interface.
func (e *SkillSelectorError) Error() string {
	if len(e.Matches) > 1 {
		return fmt.Sprintf(
			"skill selector %q matched multiple skills: %s",
			e.Selector,
			strings.Join(e.Matches, ", "),
		)
	}

	if len(e.Available) > 0 {
		return fmt.Sprintf(
			"skill selector %q did not match any discovered skill (available: %s)",
			e.Selector,
			strings.Join(e.Available, ", "),
		)
	}

	return fmt.Sprintf("skill selector %q did not match any discovered skill", e.Selector)
}

// SelectorRequiredError reports that multiple skills were discovered in a
// non-interactive session without --skill or --all.
type SelectorRequiredError struct {
	Candidates []string
}

// Error implements the error interface.
func (e *SelectorRequiredError) Error() string {
	return fmt.Sprintf(
		"multiple skills found (%s); specify --skill <name> or --all",
		strings.Join(e.Candidates, ", "),
	)
}

// SelectorFlagConflictError reports combining mutually exclusive --skill and
// --all flags.
type SelectorFlagConflictError struct{}

// Error implements the error interface.
func (e *SelectorFlagConflictError) Error() string {
	return "--skill and --all cannot be used together"
}

// NameOverrideMultipleError reports passing --name when more than one skill is
// selected for installation.
type NameOverrideMultipleError struct {
	Count int
}

// Error implements the error interface.
func (e *NameOverrideMultipleError) Error() string {
	return fmt.Sprintf("--name can only be used when installing a single skill (got %d)", e.Count)
}

// DuplicateStoreNameError reports that two or more selected skills normalize
// to the same store name.
type DuplicateStoreNameError struct {
	StoreName string
	RelPaths  []string
}

// Error implements the error interface.
func (e *DuplicateStoreNameError) Error() string {
	return fmt.Sprintf(
		"multiple selected skills normalize to store name %q (%s)",
		e.StoreName,
		strings.Join(e.RelPaths, ", "),
	)
}

// AddCollisionError reports a store collision during Add (either same-source
// with changed content without --force, or different-source which is always
// refused even with --force).
type AddCollisionError struct {
	Skill         string
	SameSource    bool
	ExistingKind  schema.SkillKind
	ChangeSummary string
	Hint          string
}

// Error implements the error interface.
func (e *AddCollisionError) Error() string {
	if e.SameSource {
		if e.ChangeSummary != "" {
			return fmt.Sprintf("skill %q already exists from the same source (%s)", e.Skill, e.ChangeSummary)
		}

		return fmt.Sprintf("skill %q already exists from the same source with different content", e.Skill)
	}

	if e.ExistingKind != "" {
		return fmt.Sprintf("skill %q already exists from a different source (kind: %s)", e.Skill, e.ExistingKind)
	}

	return fmt.Sprintf("skill %q already exists from a different source", e.Skill)
}

// RemoteReviewRequiredError reports that installing a remote source in
// non-interactive mode requires --yes.
type RemoteReviewRequiredError struct {
	Hint string
}

// Error implements the error interface.
func (e *RemoteReviewRequiredError) Error() string {
	return "non-interactive terminal: remote install requires --yes"
}

// AllUnknownRemoveError reports that every skill requested for removal was
// absent from the library store and zero skills were removed.
type AllUnknownRemoveError struct {
	Unknown []UnknownRemoveItem
}

// Error implements the error interface.
func (e *AllUnknownRemoveError) Error() string {
	if len(e.Unknown) == 1 {
		return fmt.Sprintf("skill %q not found in library store", e.Unknown[0].Name)
	}

	names := make([]string, 0, len(e.Unknown))
	for _, u := range e.Unknown {
		names = append(names, u.Name)
	}

	return "skills not found in library store: " + strings.Join(names, ", ")
}
