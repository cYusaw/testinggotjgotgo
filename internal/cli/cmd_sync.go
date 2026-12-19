// File cmd_sync.go implements the "ars sync" command (--fetch, --prune,
// --apply, --refresh-snapshots, --all-projects) with single-batch remote
// safety review and per-project JSON/human output.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/syncer"
)

const (
	flagFetch            = "fetch"
	flagPrune            = "prune"
	flagApply            = "apply"
	flagRefreshSnapshots = "refresh-snapshots"
	flagAllProjects      = "all-projects"
)

// syncCommandSpec returns the commandSpec for "ars sync".
func syncCommandSpec() commandSpec {
	return commandSpec{
		name:    "sync",
		summary: "Reconcile project target symlinks with ars.json",
		usage:   "ars sync [--fetch] [--prune] [--apply] [--refresh-snapshots] [--all-projects]",
		flags: []FlagDef{
			{Long: flagFetch, Kind: FlagBool, Usage: "Fetch missing active skills listed in ars.json sources"},
			{Long: flagPrune, Kind: FlagBool, Usage: "Remove stale ars-managed symlinks outside the active set"},
			{Long: flagApply, Kind: FlagBool, Usage: "Shorthand for --fetch --prune"},
			{Long: flagRefreshSnapshots, Kind: FlagBool, Usage: "Update profileSnapshots and sources in ars.json"},
			{Long: flagAllProjects, Kind: FlagBool, Usage: "Reconcile every registered project in projects.json"},
		},
		run: runSync,
	}
}

// runSync executes "ars sync".
func runSync(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if err := validateSyncFlags(env, parsed); err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	allProjects := parsed.Bools[flagAllProjects]
	projectRoot := ""

	if !allProjects {
		root, err := findProjectRootForCLI(env.global)
		if err != nil {
			return err
		}

		projectRoot = root
	}

	opts := syncer.SyncOptions{
		HomeDir:          homeDir,
		ProjectRoot:      projectRoot,
		Fetch:            parsed.Bools[flagFetch],
		Prune:            parsed.Bools[flagPrune],
		Apply:            parsed.Bools[flagApply],
		RefreshSnapshots: parsed.Bools[flagRefreshSnapshots],
		AllProjects:      allProjects,
		Yes:              env.global.Yes,
		DryRun:           env.global.DryRun,
	}

	if env.stdinIsTTY && !env.global.JSON {
		opts.ReviewRemote = func(reviews []library.RemoteReviewSummary) error {
			return promptCombinedRemoteReview(env, reviews)
		}
	}

	res, err := syncer.Sync(ctx, opts)
	if err != nil {
		return mapSyncError(env, err)
	}

	return writeSyncOutput(env, res)
}

// validateSyncFlags rejects positional args and -C/--all-projects conflicts.
func validateSyncFlags(env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("sync does not accept positional arguments (got %q)", parsed.Positionals[0]),
			Hint:    "Usage: ars sync [--fetch] [--prune] [--apply] [--refresh-snapshots] [--all-projects]",
		}
	}

	if parsed.Bools[flagAllProjects] && env.global.Cwd != "" {
		return &UsageError{
			Message: "flags --all-projects and --cwd (-C) are mutually exclusive",
			Hint:    "Pass either --all-projects or -C/--cwd, not both.",
		}
	}

	return nil
}

// promptCombinedRemoteReview prints a single combined remote safety review for
// all repositories and skills fetched during sync --fetch / --apply and prompts
// once for confirmation.
func promptCombinedRemoteReview(env *runEnv, reviews []library.RemoteReviewSummary) error {
	totalSkills := 0

	_, _ = fmt.Fprintf(env.stderr, "Remote install review:\n")

	for _, rev := range reviews {
		shortSHA := rev.Commit
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}

		_, _ = fmt.Fprintf(env.stderr, "  Source: %s (%s @ %s)\n", rev.SourceURL, rev.Ref, shortSHA)

		for _, s := range rev.Skills {
			totalSkills++
			label := s.StoreName

			if s.OriginalName != "" && s.OriginalName != s.StoreName {
				label = fmt.Sprintf("%s (from %s)", s.StoreName, s.OriginalName)
			}

			_, _ = fmt.Fprintf(env.stderr, "  Skill:  %s (%d file(s), %d bytes)\n", label, s.FileCount, s.TotalBytes)

			if s.Description != "" {
				_, _ = fmt.Fprintf(env.stderr, "    Description: %s\n", s.Description)
			}

			if len(s.ExecutableFiles) > 0 {
				_, _ = fmt.Fprintf(env.stderr, "    Executable files: %s\n", strings.Join(s.ExecutableFiles, ", "))
			}
		}
	}

	question := "Install these skills?"
	if totalSkills == 1 {
		question = "Install this skill?"
	}

	return confirmPrompt(env, question)
}

// mapSyncError maps syncer.Sync errors to CLI exit codes and envelopes.
func mapSyncError(env *runEnv, err error) error {
	if _, ok := errors.AsType[*AbortError](err); ok {
		return err
	}

	if _, ok := errors.AsType[*library.LockDriftError](err); ok {
		return handleLibraryMutationError(env, "sync", env.global.DryRun, err)
	}

	if revErr, ok := errors.AsType[*library.RemoteReviewRequiredError](err); ok {
		return &UsageError{
			Message: fmt.Sprintf("Non-interactive terminal: re-run '%s'", revErr.Hint),
			Hint:    "Pass --yes (-y) to confirm remote skill installation in non-interactive mode.",
		}
	}

	if srcErr, ok := errors.AsType[*gitx.SourceError](err); ok {
		return &UsageError{Message: srcErr.Message, Hint: srcErr.Hint}
	}

	if errors.Is(err, gitx.ErrInvalidSource) || errors.Is(err, schema.ErrInvalidSource) {
		return &UsageError{Message: err.Error()}
	}

	return mapLibraryError(err)
}

// writeSyncOutput renders JSON or human-readable output for "ars sync".
func writeSyncOutput(env *runEnv, res syncer.SyncResult) error {
	emitVerboseSyncActions(env, res)

	if res.EmptyRegistry {
		return writeSyncEmptyRegistry(env, res)
	}

	if env.global.JSON {
		return writeSyncJSON(env, res)
	}

	for _, p := range res.Projects {
		emitWorktreeWarning(env, p.WorktreeWarning)
	}

	if !env.global.Quiet {
		if err := writeSyncHumanSummary(env, res); err != nil {
			return err
		}
	}

	for _, msg := range res.Errors {
		_, _ = fmt.Fprintf(env.stderr, "error: %s\n", msg)
	}

	if res.HasRuntimeError {
		return &reportedExitError{code: ExitRuntime}
	}

	if res.HasFindings {
		return &FindingsError{}
	}

	return nil
}

// writeSyncEmptyRegistry outputs the empty projects.json message and exits 0.
func writeSyncEmptyRegistry(env *runEnv, res syncer.SyncResult) error {
	const emptyMsg = "No registered projects. Run 'ars init' in a project."

	if env.global.JSON {
		envelope := NewMutatingEnvelope("sync", res.DryRun)
		envelope.Projects = make([]ProjectResult, 0)
		envelope.Warnings = append(envelope.Warnings, emptyMsg)

		return WriteJSON(env.stdout, envelope, env.stdoutIsTTY)
	}

	if !env.global.Quiet {
		if _, err := fmt.Fprintln(env.stdout, emptyMsg); err != nil {
			return fmt.Errorf("write sync output: %w", err)
		}
	}

	return nil
}

// writeSyncJSON emits the MutatingEnvelope for "ars sync".
func writeSyncJSON(env *runEnv, res syncer.SyncResult) error {
	envelope := NewMutatingEnvelope("sync", res.DryRun)
	envelope.Actions = toSyncActionItems(res.Actions)
	envelope.Warnings = append(envelope.Warnings, res.Warnings...)
	envelope.Errors = append(envelope.Errors, res.Errors...)

	if res.AllProjects {
		envelope.Projects = make([]ProjectResult, 0, len(res.Projects))
		for _, p := range res.Projects {
			envelope.Projects = append(envelope.Projects, ProjectResult{
				Path:   p.Path,
				Status: string(p.Status),
				Detail: p.Detail,
			})
		}
	}

	if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
		return err
	}

	if res.HasRuntimeError {
		return &reportedExitError{code: ExitRuntime}
	}

	if res.HasFindings {
		return &FindingsError{}
	}

	return nil
}

// writeSyncHumanSummary renders human-readable sync output for single-project
// and --all-projects runs.
func writeSyncHumanSummary(env *runEnv, res syncer.SyncResult) error {
	prefix := ""
	if res.DryRun {
		prefix = dryRunPrefix
	}

	if res.AllProjects {
		for _, p := range res.Projects {
			if _, err := fmt.Fprintf(env.stdout, "%s%s: %s\n", prefix, p.Path, p.Status); err != nil {
				return fmt.Errorf("write sync output: %w", err)
			}
		}
	} else {
		summary := fmt.Sprintf("%sSynced (%d change(s))", prefix, len(res.Actions))
		if len(res.Actions) == 0 {
			summary = prefix + "Already up to date."
		}

		if _, err := fmt.Fprintln(env.stdout, summary); err != nil {
			return fmt.Errorf("write sync output: %w", err)
		}
	}

	for _, w := range res.Warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	return nil
}

// emitVerboseSyncActions logs every sync action to stderr when --verbose is set.
func emitVerboseSyncActions(env *runEnv, res syncer.SyncResult) {
	if !env.global.Verbose || env.global.Quiet {
		return
	}

	prefix := ""
	if res.DryRun {
		prefix = dryRunPrefix
	}

	for _, a := range res.Actions {
		if a.Project != "" {
			_, _ = fmt.Fprintf(env.stderr, "%s[%s] %s: %s\n", prefix, a.Project, a.Kind, a.Detail)
		} else {
			_, _ = fmt.Fprintf(env.stderr, "%s%s: %s\n", prefix, a.Kind, a.Detail)
		}
	}

	for _, p := range res.Projects {
		emitVerboseExcludeSkippedNoGit(env, p.ExcludeSkippedNoGit)
	}
}

// toSyncActionItems converts syncer.SyncAction values to JSON ActionItem rows.
func toSyncActionItems(actions []syncer.SyncAction) []ActionItem {
	out := make([]ActionItem, 0, len(actions))
	for _, a := range actions {
		out = append(out, ActionItem{
			Kind:    a.Kind,
			Target:  a.Target,
			Detail:  a.Detail,
			Project: a.Project,
		})
	}

	return out
}
