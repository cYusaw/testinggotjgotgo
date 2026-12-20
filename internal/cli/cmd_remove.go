// File cmd_remove.go implements the "ars remove" (alias "rm") command with
// variadic skill arguments, "-" stdin piping, interactive TTY multi-select
// picker, reference guards, and automatic undo backup reporting.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	cmdRemoveName = "remove"
	flagNoBackup  = "no-backup"
)

// removeCommandSpec returns the commandSpec for "ars remove" (alias "rm").
func removeCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdRemoveName,
		aliases: []string{"rm"},
		summary: "Remove one or more skills from the library store",
		usage:   "ars remove [skill...] [--force] [--no-backup]",
		flags: []FlagDef{
			{
				Long:  flagForce,
				Short: "f",
				Kind:  FlagBool,
				Usage: "Remove even if referenced by registered projects or profiles",
			},
			{
				Long:  flagNoBackup,
				Kind:  FlagBool,
				Usage: "Skip automatic undo backup before deletion",
			},
		},
		run: runRemove,
	}
}

// runRemove handles "ars remove [skill...]" / "ars rm [skill...]".
func runRemove(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	skills, emptyNoOp, err := resolveRemoveSkills(env, homeDir, parsed.Positionals)
	if err != nil {
		return err
	}

	if emptyNoOp {
		if env.global.JSON {
			return WriteJSON(
				env.stdout,
				NewMutatingEnvelope(cmdRemoveName, env.global.DryRun),
				env.stdoutIsTTY,
			)
		}

		return nil
	}

	res, err := library.Remove(ctx, library.RemoveOptions{
		HomeDir:     homeDir,
		Skills:      skills,
		Force:       parsed.Bools[flagForce],
		NoBackup:    parsed.Bools[flagNoBackup],
		DryRun:      env.global.DryRun,
		ProjectRefs: libraryProjectRefs(),
	})
	if err != nil {
		return handleRemoveError(env, err)
	}

	return writeRemoveOutput(env, homeDir, res)
}

// resolveRemoveSkills resolves skill names from positional args, "-" stdin
// piping, or the interactive TTY multi-select picker when no args are given.
func resolveRemoveSkills(env *runEnv, homeDir string, positionals []string) ([]string, bool, error) {
	skills, err := ReadSkillNamesFromStdin(env.stdin, env.stdinIsTTY, positionals)
	if err != nil {
		if errors.Is(err, ErrEmptyStdinSelection) {
			return nil, true, nil
		}

		return nil, false, err
	}

	if len(skills) > 0 {
		return skills, false, nil
	}

	if !env.stdinIsTTY || env.global.JSON {
		return nil, false, &UsageError{
			Message: "remove requires at least one skill name",
			Hint:    "pass skill name(s) or pipe newline-delimited names via 'ars remove -'",
		}
	}

	known, err := library.StoreSkillNames(homeDir)
	if err != nil {
		return nil, false, mapLibraryError(err)
	}

	if len(known) == 0 {
		if !env.global.Quiet {
			_, _ = fmt.Fprintln(env.stdout, "No skills installed in library.")
		}

		return nil, true, nil
	}

	return pickSkillsToRemove(env, homeDir, known)
}

// pickSkillsToRemove opens the interactive TTY multi-select picker over
// installed library skills.
func pickSkillsToRemove(env *runEnv, homeDir string, known []string) ([]string, bool, error) {
	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		return nil, false, &RuntimeError{Message: fmt.Sprintf("load lock file: %v", err), Err: err}
	}

	items := make([]PickerItem, 0, len(known))

	for _, name := range known {
		meta := ""

		if lf != nil {
			if entry, ok := lf.Skills[name]; ok {
				meta = string(entry.Kind)
			}
		}

		items = append(items, PickerItem{Name: name, Meta: meta})
	}

	selections, err := runPickerWithScanner(env.scanner(), env.stderr, items, PickerOptions{
		Title:       "Select skills to remove",
		MultiSelect: true,
	})
	if err != nil {
		return nil, false, err
	}

	picked := make([]string, 0, len(selections))
	for _, s := range selections {
		picked = append(picked, s.Item.Name)
	}

	return picked, len(picked) == 0, nil
}

// handleRemoveError maps library.Remove domain errors to CLI exit codes.
func handleRemoveError(env *runEnv, err error) error {
	if allUnknown, ok := errors.AsType[*library.AllUnknownRemoveError](err); ok {
		suggestions := collectUniqueRemoveSuggestions(allUnknown.Unknown, 3)

		return &UsageError{
			Message:     allUnknown.Error(),
			Suggestions: suggestions,
		}
	}

	if _, ok := errors.AsType[*library.LockDriftError](err); ok {
		return handleLibraryMutationError(env, cmdRemoveName, env.global.DryRun, err)
	}

	return handleLibraryMutationError(env, cmdRemoveName, env.global.DryRun, mapLibraryError(err))
}

// collectUniqueRemoveSuggestions gathers up to maxCount deduplicated fuzzy
// suggestions across all unknown skills in an AllUnknownRemoveError.
func collectUniqueRemoveSuggestions(unknown []library.UnknownRemoveItem, maxCount int) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, maxCount)

	for _, u := range unknown {
		for _, s := range u.Suggestions {
			if _, dup := seen[s]; dup {
				continue
			}

			seen[s] = struct{}{}
			out = append(out, s)

			if len(out) >= maxCount {
				return out
			}
		}
	}

	return out
}

// writeRemoveOutput renders human or JSON output for "ars remove".
func writeRemoveOutput(env *runEnv, homeDir string, res library.RemoveResult) error {
	emitVerboseLibraryActions(env, res.Actions, res.DryRun)

	if env.global.JSON {
		return writeRemoveJSON(env, res)
	}

	if !env.global.Quiet {
		if err := writeRemoveHumanLines(env, homeDir, res); err != nil {
			return err
		}
	}

	for _, w := range res.Warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	emitRemoveFindingsStderr(env, res)

	if res.HasFindings() {
		return &FindingsError{}
	}

	return nil
}

// writeRemoveHumanLines prints human-readable lines for removed skills,
// automatic undo backup hints, affected projects/profiles, and stale registry
// hints.
func writeRemoveHumanLines(env *runEnv, homeDir string, res library.RemoveResult) error {
	prefix := ""
	if res.DryRun {
		prefix = dryRunPrefix
	}

	for _, item := range res.Removed {
		if err := writeOneRemovedItem(env, homeDir, prefix, res.DryRun, item); err != nil {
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

// writeOneRemovedItem renders the status, backup notice, and affected-reference
// lines for a single removed skill.
func writeOneRemovedItem(
	env *runEnv,
	homeDir, prefix string,
	dryRun bool,
	item library.RemovedSkillItem,
) error {
	verb := removeActionVerb(item.Kind, dryRun)
	if _, err := fmt.Fprintf(env.stdout, "%s%s %q (%s)\n", prefix, verb, item.Skill, item.Kind); err != nil {
		return fmt.Errorf("write remove output: %w", err)
	}

	if err := writeRemoveBackupNotice(env, homeDir, prefix, dryRun, item); err != nil {
		return err
	}

	if len(item.AffectedProjects) > 0 || len(item.AffectedProfiles) > 0 {
		if _, err := fmt.Fprintf(
			env.stdout,
			"%sAffected: %d registered project(s), %d profile(s)\n",
			prefix,
			len(item.AffectedProjects),
			len(item.AffectedProfiles),
		); err != nil {
			return fmt.Errorf("write affected count: %w", err)
		}
	}

	return nil
}

// removeActionVerb returns the human-readable verb for removing or unlinking a
// skill in real or dry-run mode.
func removeActionVerb(kind schema.SkillKind, dryRun bool) string {
	if dryRun {
		if kind == schema.KindLinked {
			return "Would unlink"
		}

		return "Would remove"
	}

	if kind == schema.KindLinked {
		return "Unlinked"
	}

	return "Removed"
}

// writeRemoveBackupNotice writes the automatic backup notice or dry-run
// preview when a backup applies to item.
func writeRemoveBackupNotice(
	env *runEnv,
	homeDir, prefix string,
	dryRun bool,
	item library.RemovedSkillItem,
) error {
	if item.BackupReason == "" {
		return nil
	}

	if dryRun {
		if _, err := fmt.Fprintf(
			env.stdout,
			"%sWould back up %q (reason: %s)\n",
			prefix,
			item.Skill,
			item.BackupReason,
		); err != nil {
			return fmt.Errorf("write backup preview: %w", err)
		}

		return nil
	}

	displayPath := library.BackupDisplayPath(homeDir, item.Skill, item.BackupDir, item.BackupTimestamp)
	if _, err := fmt.Fprintf(
		env.stdout,
		"Backed up to %s (undo with 'ars restore %s')\n",
		displayPath,
		item.Skill,
	); err != nil {
		return fmt.Errorf("write backup notice: %w", err)
	}

	return nil
}

// emitRemoveFindingsStderr prints blocked, unknown, and per-item removal
// errors to stderr.
func emitRemoveFindingsStderr(env *runEnv, res library.RemoveResult) {
	for _, b := range res.Blocked {
		_, _ = fmt.Fprintf(
			env.stderr,
			"error: cannot remove %q: still referenced by %d project(s) and %d profile(s)\n",
			b.Skill,
			len(b.Projects),
			len(b.Profiles),
		)

		for _, h := range b.Hints {
			_, _ = fmt.Fprintf(env.stderr, "Hint: Detach with: %s\n", h)
		}

		_, _ = fmt.Fprintf(env.stderr, "Hint: Or pass '--force' to remove %q anyway\n", b.Skill)
	}

	for _, u := range res.Unknown {
		_, _ = fmt.Fprintf(env.stderr, "error: skill %q not found in library store\n", u.Name)

		if len(u.Suggestions) > 0 {
			_, _ = fmt.Fprintf(env.stderr, "Did you mean: %s?\n", strings.Join(u.Suggestions, ", "))
		}
	}

	for _, msg := range res.Errors {
		_, _ = fmt.Fprintf(env.stderr, "error: %s\n", msg)
	}
}

// writeRemoveJSON writes the standard MutatingEnvelope for "ars remove --json".
func writeRemoveJSON(env *runEnv, res library.RemoveResult) error {
	envelope := NewMutatingEnvelope(cmdRemoveName, res.DryRun)
	envelope.Actions = append(envelope.Actions, toLibraryActionItems(res.Actions)...)
	envelope.Warnings = append(envelope.Warnings, res.Warnings...)

	if len(res.StaleProjects) > 0 {
		envelope.Warnings = append(
			envelope.Warnings,
			fmt.Sprintf("%d stale project(s) in registry were ignored; run 'ars doctor --fix'", len(res.StaleProjects)),
		)
	}

	for _, item := range res.Removed {
		for _, p := range item.AffectedProjects {
			envelope.Projects = append(envelope.Projects, ProjectResult{
				Path:   p,
				Status: projectStatusConflict,
				Detail: fmt.Sprintf("references removed store skill %q", item.Skill),
			})
		}
	}

	for _, b := range res.Blocked {
		envelope.Errors = append(
			envelope.Errors,
			fmt.Sprintf(
				"cannot remove %q: referenced by %d project(s) and %d profile(s) (%s)",
				b.Skill,
				len(b.Projects),
				len(b.Profiles),
				strings.Join(b.Hints, "; "),
			),
		)
	}

	for _, u := range res.Unknown {
		envelope.Errors = append(envelope.Errors, fmt.Sprintf("skill %q not found in library store", u.Name))
	}

	envelope.Errors = append(envelope.Errors, res.Errors...)

	if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
		return fmt.Errorf("write remove json: %w", err)
	}

	if res.HasFindings() {
		return &FindingsError{}
	}

	return nil
}
