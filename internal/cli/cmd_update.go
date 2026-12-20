// File cmd_update.go implements the "ars update" (alias "up") command with
// deduplicated Git updates, multi-skill --ref/--unpin, explicit local
// sourcePath refreshes, "-" stdin piping, --diff read-only previews,
// --dry-run status tables, and single-batch executable-change confirmation.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	cmdUpdateName = "update"
	flagUnpin     = "unpin"
)

// updateCommandSpec returns the commandSpec for "ars update" (alias "up").
func updateCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdUpdateName,
		aliases: []string{"up"},
		summary: "Update installed Git skills or explicitly named local skills",
		usage:   "ars update [skill...] [--diff] [--force] [--ref <new>] [--unpin]",
		flags: []FlagDef{
			{
				Long:  flagDiff,
				Kind:  FlagBool,
				Usage: "Print unified diff as a read-only preview without modifying disk",
			},
			{
				Long:  flagForce,
				Short: "f",
				Kind:  FlagBool,
				Usage: "Back up and overwrite locally edited skills and approve executable changes",
			},
			{
				Long:  flagRef,
				Kind:  FlagString,
				Usage: "Update named Git skill(s) from the same repo to a new ref",
			},
			{
				Long:  flagUnpin,
				Kind:  FlagBool,
				Usage: "Clear pinned state on named Git skill(s) and track the default branch",
			},
		},
		run: runUpdate,
	}
}

// runUpdate handles "ars update [skill...]" / "ars up [skill...]".
func runUpdate(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	refFlag, unpinFlag, err := parseUpdateFlags(parsed)
	if err != nil {
		return err
	}

	diffFlag := parsed.Bools[flagDiff]
	readOnly := env.global.DryRun || diffFlag

	skills, emptyNoOp, err := resolveUpdateSkills(env, parsed.Positionals)
	if err != nil {
		return err
	}

	if emptyNoOp {
		if env.global.JSON {
			return WriteJSON(
				env.stdout,
				NewMutatingEnvelope(cmdUpdateName, readOnly),
				env.stdoutIsTTY,
			)
		}

		return nil
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	opts := library.UpdateOptions{
		HomeDir:     homeDir,
		Skills:      skills,
		Ref:         refFlag,
		Unpin:       unpinFlag,
		Force:       parsed.Bools[flagForce],
		Yes:         env.global.Yes,
		Diff:        diffFlag,
		DryRun:      env.global.DryRun,
		ProjectRefs: libraryProjectRefs(),
	}

	if env.stdinIsTTY && !env.global.JSON {
		opts.ConfirmExecChanges = func(items []library.ExecChangeItem) (bool, error) {
			return promptUpdateExecChanges(env, items)
		}
	}

	res, err := library.Update(ctx, opts)
	if err != nil {
		return handleUpdateError(env, parsed, opts, err)
	}

	if !env.global.DryRun {
		appendUpdatedSkillLintWarnings(ctx, homeDir, &res)
	}

	return writeUpdateOutput(env, homeDir, res)
}

// appendUpdatedSkillLintWarnings runs single-skill lint on newly updated skills
// and appends non-blocking warnings when lint errors are found.
func appendUpdatedSkillLintWarnings(ctx context.Context, homeDir string, res *library.UpdateResult) {
	for i := range res.Items {
		if res.Items[i].Status != library.UpdateStatusUpdated {
			continue
		}

		skillName := res.Items[i].Skill

		lintRes, lintErr := lint.Run(ctx, lint.Options{
			HomeDir:         homeDir,
			Skills:          []string{skillName},
			SingleSkillMode: true,
		})
		if lintErr == nil && lintRes.ErrorCount > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf(
				"updated skill %q has %d lint error(s); run 'ars lint %s' for details",
				skillName,
				lintRes.ErrorCount,
				skillName,
			))
		}
	}
}

// parseUpdateFlags validates --ref and --unpin before reading stdin so
// flag-level conflicts fail fast even with an empty "-" stream.
func parseUpdateFlags(parsed *ParsedFlags) (string, bool, error) {
	refFlag, err := requireNonEmptyOptionalFlag(parsed, flagRef, "pass a Git branch, tag, or commit SHA")
	if err != nil {
		return "", false, err
	}

	unpinFlag := parsed.Bools[flagUnpin]
	if refFlag != "" && unpinFlag {
		return "", false, &UsageError{
			Message: "--ref and --unpin are mutually exclusive",
			Hint:    "use --ref <new> to pin to a specific ref, or --unpin to track the default branch",
		}
	}

	if refFlag != "" {
		if err := library.ValidateUpdateRef(refFlag); err != nil {
			if usageErr, ok := errors.AsType[*library.UpdateUsageError](err); ok {
				return "", false, &UsageError{Message: usageErr.Message, Hint: usageErr.Hint}
			}

			return "", false, &UsageError{Message: err.Error()}
		}
	}

	return refFlag, unpinFlag, nil
}

// resolveUpdateSkills resolves positional skill names or "-" stdin piping.
func resolveUpdateSkills(env *runEnv, positionals []string) ([]string, bool, error) {
	skills, err := ReadSkillNamesFromStdin(env.stdin, env.stdinIsTTY, positionals)
	if err != nil {
		if errors.Is(err, ErrEmptyStdinSelection) {
			return nil, true, nil
		}

		return nil, false, err
	}

	return skills, false, nil
}

// promptUpdateExecChanges displays all affected skills and executable files in
// one combined prompt on stderr and asks for confirmation.
func promptUpdateExecChanges(env *runEnv, items []library.ExecChangeItem) (bool, error) {
	_, _ = fmt.Fprintln(env.stderr, "Executable (0755) file changes detected:")

	for _, item := range items {
		_, _ = fmt.Fprintf(env.stderr, "  %s: %s\n", item.Skill, strings.Join(item.Files, ", "))
	}

	err := confirmPrompt(env, "Apply updates containing executable file changes?")
	if err == nil {
		return true, nil
	}

	if _, aborted := errors.AsType[*AbortError](err); aborted {
		return false, nil
	}

	return false, err
}

// handleUpdateError translates library.Update errors into CLI exit codes.
func handleUpdateError(env *runEnv, parsed *ParsedFlags, opts library.UpdateOptions, err error) error {
	if execErr, ok := errors.AsType[*library.ExecChangeApprovalError](err); ok {
		return &UsageError{
			Message: execErr.Error(),
			Hint:    "re-run with: " + buildUpdateRerunCommand(parsed, opts),
		}
	}

	if usageErr, ok := errors.AsType[*library.UpdateUsageError](err); ok {
		return &UsageError{
			Message:     usageErr.Message,
			Hint:        usageErr.Hint,
			Suggestions: usageErr.Suggestions,
		}
	}

	if notFound, ok := errors.AsType[*library.SkillNotFoundError](err); ok {
		return &UsageError{
			Message:     notFound.Error(),
			Suggestions: notFound.Suggestions,
		}
	}

	if srcErr, ok := errors.AsType[*gitx.SourceError](err); ok {
		return &UsageError{
			Message: srcErr.Message,
			Hint:    srcErr.Hint,
		}
	}

	return handleLibraryMutationError(env, cmdUpdateName, opts.DryRun || opts.Diff, err)
}

// buildUpdateRerunCommand constructs a copy-pasteable re-run command with
// --yes appended for non-TTY executable-change gate failures.
func buildUpdateRerunCommand(parsed *ParsedFlags, opts library.UpdateOptions) string {
	parts := []string{"ars"}

	if parsed != nil {
		if v := parsed.Strings["home"]; v != "" {
			parts = append(parts, "--home", library.ShellQuoteArg(v))
		}
	}

	parts = append(parts, cmdUpdateName)
	for _, s := range opts.Skills {
		parts = append(parts, library.ShellQuoteArg(s))
	}

	if opts.Ref != "" {
		parts = append(parts, "--ref", library.ShellQuoteArg(opts.Ref))
	}

	if opts.Unpin {
		parts = append(parts, "--unpin")
	}

	if parsed != nil {
		for _, boolFlag := range []string{"json", "quiet", "verbose", "no-color"} {
			if parsed.Bools[boolFlag] {
				parts = append(parts, "--"+boolFlag)
			}
		}
	}

	parts = append(parts, "--yes")

	return strings.Join(parts, " ")
}

// writeUpdateOutput renders JSON or human output and returns the exit error
// matching res.ExitCode.
func writeUpdateOutput(env *runEnv, homeDir string, res library.UpdateResult) error {
	emitVerboseLibraryActions(env, res.Actions, res.DryRun)

	if env.global.JSON {
		return writeUpdateJSON(env, res)
	}

	if !env.global.Quiet {
		if err := writeUpdateHuman(env, homeDir, res); err != nil {
			return err
		}

		for _, w := range res.Warnings {
			_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
		}
	}

	for _, e := range res.Errors {
		_, _ = fmt.Fprintf(env.stderr, "ars: %s\n", e)
	}

	switch res.Outcome {
	case library.UpdateOutcomeOK:
		return nil
	case library.UpdateOutcomeRuntime:
		return &reportedExitError{code: ExitRuntime}
	case library.UpdateOutcomeUsage:
		return &reportedExitError{code: ExitUsage}
	case library.UpdateOutcomeFindings:
		return &FindingsError{}
	default:
		return nil
	}
}

// writeUpdateJSON writes an ErrorEnvelope on exit 1 or a MutatingEnvelope on
// exit 0 / 3 to stdout.
func writeUpdateJSON(env *runEnv, res library.UpdateResult) error {
	if res.Outcome == library.UpdateOutcomeRuntime {
		msg := strings.Join(res.Errors, "; ")
		if msg == "" {
			msg = "update failed"
		}

		if updated := updatedSkillNames(res.Items); len(updated) > 0 {
			msg += fmt.Sprintf(" (already updated: %s)", strings.Join(updated, ", "))
		}

		return &RuntimeError{Message: msg}
	}

	envelope := NewMutatingEnvelope(cmdUpdateName, res.DryRun)
	envelope.Actions = toLibraryActionItems(res.Actions)
	envelope.Warnings = append(envelope.Warnings, res.Warnings...)
	envelope.Errors = append(envelope.Errors, res.Errors...)

	if len(res.StaleProjects) > 0 {
		envelope.Warnings = append(
			envelope.Warnings,
			fmt.Sprintf("%d stale project(s) in registry were ignored; run 'ars doctor --fix' to clean up.", len(res.StaleProjects)),
		)
	}

	if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
		return &RuntimeError{Message: err.Error(), Err: err}
	}

	if res.Outcome == library.UpdateOutcomeFindings {
		return &FindingsError{}
	}

	return nil
}

// updatedSkillNames returns names of skills that were committed before a
// batch runtime error.
func updatedSkillNames(items []library.UpdatedSkillItem) []string {
	var names []string

	for _, it := range items {
		if it.Status == library.UpdateStatusUpdated && it.BackupTimestamp != "" {
			names = append(names, it.Skill)
		}
	}

	return names
}

// writeUpdateHuman selects the human output layout (--diff preview, --dry-run
// status table, or standard mutation lines).
func writeUpdateHuman(env *runEnv, homeDir string, res library.UpdateResult) error {
	if len(res.Items) == 0 {
		if _, err := fmt.Fprintln(env.stdout, "No skills to update."); err != nil {
			return fmt.Errorf("write update output: %w", err)
		}

		return nil
	}

	if res.Diff {
		return writeUpdateDiffHuman(env.stdout, res)
	}

	if res.DryRun {
		return writeUpdateDryRunTable(env.stdout, res)
	}

	return writeUpdateAppliedHuman(env, homeDir, res)
}

// writeUpdateDryRunTable prints the compact --dry-run status table with
// columns: skill, status, files changed, exec changes.
func writeUpdateDryRunTable(w io.Writer, res library.UpdateResult) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "SKILL\tSTATUS\tFILES CHANGED\tEXEC CHANGES"); err != nil {
		return fmt.Errorf("write dry-run header: %w", err)
	}

	for _, item := range res.Items {
		execCol := "-"
		if len(item.ExecChanged) > 0 {
			execCol = strings.Join(item.ExecChanged, ", ")
		}

		if _, err := fmt.Fprintf(
			tw,
			"%s\t%s\t%d\t%s\n",
			item.Skill,
			item.Status,
			item.FilesChanged,
			execCol,
		); err != nil {
			return fmt.Errorf("write dry-run row: %w", err)
		}
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush dry-run table: %w", err)
	}

	return nil
}

// writeUpdateDiffHuman prints read-only unified diffs and status notes for
// "ars update --diff".
func writeUpdateDiffHuman(w io.Writer, res library.UpdateResult) error {
	for _, item := range res.Items {
		if item.Diff != "" {
			if _, err := fmt.Fprintf(w, "=== %s ===\n%s", item.Skill, item.Diff); err != nil {
				return fmt.Errorf("write diff output: %w", err)
			}

			if !strings.HasSuffix(item.Diff, "\n") {
				if _, err := fmt.Fprintln(w); err != nil {
					return fmt.Errorf("write diff newline: %w", err)
				}
			}

			continue
		}

		if _, err := fmt.Fprintf(w, "%s: %s\n", item.Skill, formatUpdateStatusNote(item)); err != nil {
			return fmt.Errorf("write diff status: %w", err)
		}
	}

	return nil
}

// writeUpdateAppliedHuman prints per-skill outcomes, backups, affected
// registered project counts, and hints after a real update run.
func writeUpdateAppliedHuman(env *runEnv, homeDir string, res library.UpdateResult) error {
	for _, item := range res.Items {
		if err := writeOneUpdateLine(env.stdout, homeDir, item); err != nil {
			return err
		}
	}

	if len(res.StaleProjects) > 0 {
		_, _ = fmt.Fprintf(
			env.stderr,
			"Hint: %d stale project(s) in registry were ignored; run 'ars doctor --fix' to clean up.\n",
			len(res.StaleProjects),
		)
	}

	return nil
}

// writeOneUpdateLine formats one skill's update outcome to w.
func writeOneUpdateLine(w io.Writer, homeDir string, item library.UpdatedSkillItem) error {
	switch item.Status {
	case library.UpdateStatusUpdated:
		return writeUpdatedSkillSummary(w, homeDir, item)
	case library.UpdateStatusUpToDate:
		_, err := fmt.Fprintf(w, "Up to date: %s\n", item.Skill)

		return err
	case library.UpdateStatusPinned, library.UpdateStatusSkippedNonGit:
		if _, err := fmt.Fprintf(w, "Skipped %s (%s)\n", item.Skill, item.Reason); err != nil {
			return err
		}

		if item.Hint != "" {
			_, err := fmt.Fprintf(w, "  Hint: %s\n", item.Hint)

			return err
		}

		return nil
	case library.UpdateStatusSkippedEdited,
		library.UpdateStatusSkippedExec,
		library.UpdateStatusSkippedError,
		library.UpdateStatusSkippedDrift:
		if _, err := fmt.Fprintf(w, "Skipped %s: %s\n", item.Skill, item.Reason); err != nil {
			return err
		}

		if item.Hint != "" {
			_, err := fmt.Fprintf(w, "  Hint: %s\n", item.Hint)

			return err
		}

		return nil
	}

	return nil
}

// writeUpdatedSkillSummary prints the summary, backup timestamp, executable
// file highlights, and affected registered project count for an updated skill.
func writeUpdatedSkillSummary(w io.Writer, homeDir string, item library.UpdatedSkillItem) error {
	detail := fmt.Sprintf("%d file(s) changed", item.FilesChanged)
	if item.Kind == schema.KindGit && item.NewCommit != "" {
		shortSHA := item.NewCommit
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}

		detail = fmt.Sprintf("%s@%s, %s", item.NewRef, shortSHA, detail)
	}

	if _, err := fmt.Fprintf(w, "Updated %s (%s)\n", item.Skill, detail); err != nil {
		return err
	}

	if len(item.ExecChanged) > 0 {
		if _, err := fmt.Fprintf(w, "  Executable files changed: %s\n", strings.Join(item.ExecChanged, ", ")); err != nil {
			return err
		}
	}

	if item.BackupTimestamp != "" {
		displayPath := library.BackupDisplayPath(homeDir, item.Skill, "", item.BackupTimestamp)
		if _, err := fmt.Fprintf(w, "  Backed up to %s (undo with 'ars restore %s')\n", displayPath, item.Skill); err != nil {
			return err
		}
	}

	if len(item.AffectedProjects) > 0 {
		if _, err := fmt.Fprintf(w, "  Affects %d registered project(s)\n", len(item.AffectedProjects)); err != nil {
			return err
		}
	}

	return nil
}

// formatUpdateStatusNote returns a concise human note for non-diff items under
// "ars update --diff".
func formatUpdateStatusNote(item library.UpdatedSkillItem) string {
	if item.Reason != "" {
		if item.Hint != "" {
			return item.Reason + " (" + item.Hint + ")"
		}

		return item.Reason
	}

	return string(item.Status)
}
