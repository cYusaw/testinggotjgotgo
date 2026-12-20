// File project_helpers.go provides shared working-directory, project-root
// discovery, project-error mapping, and action-envelope helpers for project
// commands.

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
)

// dryRunPrefix prefixes human-readable preview lines emitted under --dry-run.
const dryRunPrefix = "[dry-run] "

// resolveWorkDir returns the effective working directory from --cwd/-C or
// os.Getwd(), verifying that an explicit --cwd points to an existing directory.
func resolveWorkDir(global GlobalOptions) (string, error) {
	if global.Cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", &RuntimeError{
				Message: fmt.Sprintf("get working directory: %v", err),
				Err:     err,
			}
		}

		return wd, nil
	}

	abs, err := filepath.Abs(global.Cwd)
	if err != nil {
		return "", &RuntimeError{
			Message: fmt.Sprintf("resolve --cwd %q: %v", global.Cwd, err),
			Err:     err,
		}
	}

	info, err := os.Stat(abs)
	if err != nil {
		return "", &UsageError{
			Message: fmt.Sprintf("invalid --cwd directory %q: %v", global.Cwd, err),
		}
	}

	if !info.IsDir() {
		return "", &UsageError{
			Message: fmt.Sprintf("--cwd path %q is not a directory", global.Cwd),
		}
	}

	return abs, nil
}

// findProjectRootForCLI locates the nearest enclosing ars.json starting from
// resolveWorkDir(global), mapping ErrNotInProject to ExitUsage with the
// standard "Run 'ars init'" hint.
func findProjectRootForCLI(global GlobalOptions) (string, error) {
	workDir, err := resolveWorkDir(global)
	if err != nil {
		return "", err
	}

	root, err := project.FindProjectRoot(workDir)
	if err != nil {
		if errors.Is(err, project.ErrNotInProject) {
			return "", &UsageError{
				Message: "not inside an initialized ars project",
				Hint:    "Run 'ars init'",
			}
		}

		return "", &RuntimeError{
			Message: err.Error(),
			Err:     err,
		}
	}

	return root, nil
}

// mapProjectError translates internal/project domain errors into CLI UsageError
// or RuntimeError values.
func mapProjectError(err error) error {
	if errors.Is(err, project.ErrNotInProject) {
		return &UsageError{
			Message: "not inside an initialized ars project",
			Hint:    "Run 'ars init'",
		}
	}

	if profErr, ok := errors.AsType[*project.UnknownProfileError](err); ok {
		return &UsageError{
			Message:     profErr.Error(),
			Suggestions: profErr.Suggestions,
		}
	}

	if dirErr, ok := errors.AsType[*project.InvalidDirError](err); ok {
		return &UsageError{
			Message: dirErr.Error(),
		}
	}

	if targetErr, ok := errors.AsType[*project.InvalidTargetError](err); ok {
		return &UsageError{
			Message: targetErr.Error(),
		}
	}

	if unkErr, ok := errors.AsType[*project.UnknownTargetsError](err); ok {
		return &UsageError{
			Message:     unkErr.Error(),
			Suggestions: unkErr.Suggestions,
		}
	}

	if skillErr, ok := errors.AsType[*project.InvalidSkillNameError](err); ok {
		return &UsageError{Message: skillErr.Error()}
	}

	if profNameErr, ok := errors.AsType[*project.InvalidProfileNameError](err); ok {
		return &UsageError{Message: profNameErr.Error()}
	}

	if allUnk, ok := errors.AsType[*project.AllUnknownActivateError](err); ok {
		return mapAllUnknownActivateError(allUnk)
	}

	return &RuntimeError{
		Message: err.Error(),
		Err:     err,
	}
}

// toActionItems converts project.SymlinkAction records into JSON envelope
// ActionItems.
func toActionItems(actions []project.SymlinkAction) []ActionItem {
	out := make([]ActionItem, 0, len(actions))
	for _, a := range actions {
		out = append(out, ActionItem{
			Kind:   a.Kind,
			Target: a.Target,
			Detail: a.Detail,
		})
	}

	return out
}

// emitWorktreeWarning prints a linked-worktree exclude warning to stderr unless
// suppressed by --quiet or --json.
func emitWorktreeWarning(env *runEnv, warning string) {
	suppressWarning := warning == "" || env.global.Quiet || env.global.JSON
	if suppressWarning {
		return
	}

	_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", warning)
}

// emitVerboseSymlinkActions logs each project mutation (or dry-run plan) to
// stderr when --verbose is active.
func emitVerboseSymlinkActions(env *runEnv, actions []project.SymlinkAction) {
	if !env.global.Verbose {
		return
	}

	prefix := "verbose: "
	if env.global.DryRun {
		prefix = "verbose: [dry-run] "
	}

	for _, a := range actions {
		_, _ = fmt.Fprintf(
			env.stderr,
			"%s%s\n",
			prefix,
			a.Detail,
		)
	}
}

// emitVerboseExcludeSkippedNoGit logs a skipped info/exclude no-op to stderr
// when --verbose is active outside a Git repository.
func emitVerboseExcludeSkippedNoGit(env *runEnv, skipped bool) {
	if !env.global.Verbose || !skipped {
		return
	}

	_, _ = fmt.Fprintln(env.stderr, "verbose: outside a Git repository; skipping git info/exclude hygiene")
}

// splitCommaFlags splits repeatable string-slice flags on commas without
// trimming whitespace or dropping empty segments, so downstream target
// validation rejects empty or whitespace-containing entries with exit 2.
func splitCommaFlags(values []string) []string {
	var out []string

	for _, raw := range values {
		out = slices.AppendSeq(out, strings.SplitSeq(raw, ","))
	}

	return out
}

// mapAllUnknownActivateError translates AllUnknownActivateError into a
// UsageError with deduplicated fuzzy suggestions (up to 3) and a recovery hint.
func mapAllUnknownActivateError(allUnk *project.AllUnknownActivateError) *UsageError {
	usage := &UsageError{Message: allUnk.Error()}
	seen := make(map[string]struct{}, 3)

	for _, item := range allUnk.Items {
		for _, sug := range item.Suggestions {
			if len(usage.Suggestions) >= 3 {
				break
			}

			if _, dup := seen[sug]; dup {
				continue
			}

			seen[sug] = struct{}{}
			usage.Suggestions = append(usage.Suggestions, sug)
		}

		if usage.Hint == "" && item.Hint != "" {
			usage.Hint = item.Hint
		}
	}

	return usage
}

// libraryProjectRefs returns read-only project-registry callbacks backed by
// internal/project for library operations.
func libraryProjectRefs() library.ProjectRefs {
	return library.ProjectRefs{
		PreflightRegistry:            project.PreflightRegistry,
		ReferencingProjects:          project.ReferencingProjects,
		ReferencingProjectsWithStale: project.ReferencingProjectsWithStale,
	}
}
