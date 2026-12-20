// File cmd_backups.go implements the "ars restore" and "ars backups"
// (alias "backup") CLI commands, including interactive TTY selection,
// confirmation prompts, diff preview, dry-run output, and JSON serialization.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/syncer"
)

const (
	backupsSubList  = "list"
	backupsSubPrune = "prune"

	flagBackup = "backup"
	flagDiff   = "diff"
	flagKeep   = "keep"
)

// BackupListItem is a single entry in BackupsListOutput for
// "ars backups [list] [skill] --json".
type BackupListItem struct {
	Skill     string `json:"skill"`
	Timestamp string `json:"timestamp"`
	Reason    string `json:"reason"`
	Kind      string `json:"kind"`
	Ref       string `json:"ref,omitempty"`
	FileCount int    `json:"fileCount"`
	SizeBytes int64  `json:"sizeBytes"`
}

// BackupsListOutput is the JSON response payload for
// "ars backups [list] [skill] --json".
type BackupsListOutput struct {
	Backups        []BackupListItem `json:"backups"`
	TotalSizeBytes int64            `json:"totalSizeBytes"`
}

// restoreCommandSpec returns the commandSpec for "ars restore".
func restoreCommandSpec() commandSpec {
	return commandSpec{
		name:    "restore",
		summary: "Restore a skill from a saved backup",
		usage:   "ars restore [skill] [--backup <timestamp|latest>] [--diff] [--force]",
		flags: []FlagDef{
			{
				Long:  flagBackup,
				Kind:  FlagString,
				Usage: "Backup timestamp, prefix, or 'latest' (default: latest)",
			},
			{
				Long:  flagDiff,
				Kind:  FlagBool,
				Usage: "Preview diff against current store copy without restoring",
			},
			{
				Long:  flagForce,
				Short: "f",
				Kind:  FlagBool,
				Usage: "Overwrite existing store entry without prompting",
			},
		},
		run: runRestore,
	}
}

// backupsCommandSpec returns the commandSpec for "ars backups".
func backupsCommandSpec() commandSpec {
	return commandSpec{
		name:    "backups",
		aliases: []string{"backup"},
		summary: "Inspect or prune saved skill backups",
		usage:   "ars backups [list] [skill] | ars backups prune [skill] [--keep <N>] [--all] [--force]",
		flags: []FlagDef{
			{
				Long:  flagKeep,
				Kind:  FlagInt,
				Usage: "Number of newest backups to keep per skill (default: 5)",
			},
			{
				Long:  flagAll,
				Short: "a",
				Kind:  FlagBool,
				Usage: "Delete all skill backups (equivalent to --keep 0)",
			},
			{
				Long:  flagForce,
				Short: "f",
				Kind:  FlagBool,
				Usage: "Confirm destructive prune without prompting",
			},
		},
		run: runBackups,
	}
}

// runRestore handles "ars restore [skill] [--backup <ts|latest>] [--diff] [--force]".
func runRestore(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 1 {
		return &UsageError{
			Message: fmt.Sprintf("restore accepts at most one skill name (got %d)", len(parsed.Positionals)),
			Hint:    "usage: ars restore [skill] [--backup <timestamp|latest>] [--diff] [--force]",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	skill, err := resolveRestoreSkill(env, homeDir, parsed.Positionals)
	if err != nil {
		return err
	}

	selector, backupSet := parsed.Strings[flagBackup]
	if backupSet && strings.TrimSpace(selector) == "" {
		return &UsageError{
			Message: "--backup cannot be empty",
			Hint:    "omit --backup, pass 'latest', or pass a backup timestamp or prefix",
		}
	}

	diffOnly := parsed.Bools[flagDiff]
	force := parsed.Bools[flagForce]

	res, err := syncer.Restore(ctx, library.RestoreOptions{
		HomeDir:        homeDir,
		Skill:          skill,
		BackupSelector: selector,
		DiffOnly:       diffOnly,
		DryRun:         env.global.DryRun,
		ConfirmOverwrite: func(resolvedSkill string, storeExists bool) error {
			return confirmRestoreOverwrite(env, resolvedSkill, selector, storeExists, force)
		},
	})
	if err != nil {
		return handleLibraryMutationError(env, "restore", env.global.DryRun || diffOnly, err)
	}

	if !env.global.DryRun && !diffOnly && res.Skill != "" {
		if lintRes, lintErr := lint.Run(ctx, lint.Options{
			HomeDir:         homeDir,
			Skills:          []string{res.Skill},
			SingleSkillMode: true,
		}); lintErr == nil && lintRes.ErrorCount > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf(
				"restored skill %q has %d lint error(s); run 'ars lint %s' for details",
				res.Skill,
				lintRes.ErrorCount,
				res.Skill,
			))
		}
	}

	return writeRestoreOutput(env, res)
}

// resolveRestoreSkill determines the skill name from positionals or launches
// the interactive TTY picker listing skills with saved backups.
func resolveRestoreSkill(env *runEnv, homeDir string, positionals []string) (string, error) {
	if len(positionals) == 1 {
		return positionals[0], nil
	}

	if !env.stdinIsTTY || env.global.JSON {
		return "", &UsageError{
			Message: "missing skill name for restore",
			Hint:    "specify a skill name: ars restore <skill>",
		}
	}

	skills, err := library.SkillsWithBackups(homeDir)
	if err != nil {
		return "", mapLibraryError(err)
	}

	if len(skills) == 0 {
		return "", &UsageError{
			Message: "no skill backups found",
			Hint:    "backups are created automatically before updates, overwrites, or removals",
		}
	}

	items, err := buildRestorePickerItems(homeDir, skills)
	if err != nil {
		return "", err
	}

	selections, err := runPickerWithScanner(env.scanner(), env.stderr, items, PickerOptions{
		Title:       "Select a skill to restore",
		MultiSelect: false,
	})
	if err != nil {
		return "", err
	}

	return selections[0].Item.Name, nil
}

// buildRestorePickerItems populates PickerItems with backup counts and newest
// timestamps for each skill with saved backups using a single backup scan.
func buildRestorePickerItems(homeDir string, skills []string) ([]PickerItem, error) {
	allRecs, _, err := library.ListBackups(homeDir, "")
	if err != nil {
		return nil, mapLibraryError(err)
	}

	bySkill := make(map[string][]library.BackupRecord, len(skills))
	for _, rec := range allRecs {
		bySkill[rec.Skill] = append(bySkill[rec.Skill], rec)
	}

	items := make([]PickerItem, 0, len(skills))

	for _, name := range skills {
		recs := bySkill[name]

		meta := ""
		if len(recs) > 0 {
			meta = fmt.Sprintf("%d backup(s), latest %s", len(recs), recs[0].Timestamp)
		}

		items = append(items, PickerItem{
			Name: name,
			Meta: meta,
		})
	}

	return items, nil
}

// confirmRestoreOverwrite requires --force or interactive confirmation when
// restoring over an existing store entry.
func confirmRestoreOverwrite(
	env *runEnv,
	skill, selector string,
	storeExists, force bool,
) error {
	if !storeExists || force {
		return nil
	}

	if !env.stdinIsTTY || env.global.JSON {
		rerun := "ars restore " + skill
		if selector != "" && selector != "latest" {
			rerun += " --backup " + library.ShellQuoteArg(selector)
		}

		rerun += " --force"

		return &UsageError{
			Message: fmt.Sprintf("skill %q already exists in store; pass --force to overwrite", skill),
			Hint:    "re-run with: " + rerun,
		}
	}

	prompt := fmt.Sprintf(
		"Overwrite existing store entry for %q (a pre-restore backup will be saved)?",
		skill,
	)

	return confirmPrompt(env, prompt)
}

// writeRestoreOutput formats the restore result as JSON or human-readable text.
func writeRestoreOutput(env *runEnv, res library.RestoreResult) error {
	if !res.DiffOnly {
		emitVerboseLibraryActions(env, res.Actions, res.DryRun)
	}

	if env.global.JSON {
		envelope := NewMutatingEnvelope("restore", res.DryRun || res.DiffOnly)
		envelope.Actions = toLibraryActionItems(res.Actions)
		envelope.Warnings = append(envelope.Warnings, res.Warnings...)

		return WriteJSON(env.stdout, envelope, env.stdoutIsTTY)
	}

	if res.DiffOnly {
		return writeRestoreDiffOutput(env, res)
	}

	for _, w := range res.Warnings {
		if !env.global.Quiet {
			_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
		}
	}

	if env.global.Quiet {
		return nil
	}

	if res.DryRun {
		return writeRestoreDryRunOutput(env, res.Actions)
	}

	if res.PreRestoreBackup != "" {
		if _, err := fmt.Fprintf(
			env.stdout,
			"Saved pre-restore backup %s for %s.\n",
			res.PreRestoreBackup,
			res.Skill,
		); err != nil {
			return fmt.Errorf("write restore output: %w", err)
		}
	}

	if _, err := fmt.Fprintf(
		env.stdout,
		"Restored %s from backup %s (%s). Affected registered projects: %d.\n",
		res.Skill,
		res.BackupTimestamp,
		res.BackupKind,
		len(res.AffectedProjects),
	); err != nil {
		return fmt.Errorf("write restore output: %w", err)
	}

	return nil
}

// writeRestoreDryRunOutput prints planned restore actions in --dry-run mode.
func writeRestoreDryRunOutput(env *runEnv, actions []library.Action) error {
	for _, a := range actions {
		if _, err := fmt.Fprintf(env.stdout, "%s%s\n", dryRunPrefix, a.Detail); err != nil {
			return fmt.Errorf("write dry-run output: %w", err)
		}
	}

	return nil
}

// writeRestoreDiffOutput renders human-readable output for "ars restore --diff".
func writeRestoreDiffOutput(env *runEnv, res library.RestoreResult) error {
	if res.DiffText != "" {
		if _, err := fmt.Fprint(env.stdout, res.DiffText); err != nil {
			return fmt.Errorf("write diff output: %w", err)
		}

		return nil
	}

	if env.global.Quiet {
		return nil
	}

	if _, err := fmt.Fprintf(
		env.stdout,
		"No differences between current %s and backup %s.\n",
		res.Skill,
		res.BackupTimestamp,
	); err != nil {
		return fmt.Errorf("write diff output: %w", err)
	}

	return nil
}

// runBackups dispatches "ars backups [list] [skill]" and "ars backups prune ...".
func runBackups(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	sub, args := parseBackupsSubcommand(parsed.Positionals, parsed)

	switch sub {
	case backupsSubList:
		return runBackupsList(env, homeDir, args, parsed)
	case backupsSubPrune:
		return runBackupsPrune(ctx, env, homeDir, args, parsed)
	default:
		return &UsageError{
			Message:     fmt.Sprintf("unknown backups subcommand %q", sub),
			Suggestions: naming.Suggest(sub, []string{backupsSubList, backupsSubPrune}, 2),
			Hint:        "valid subcommands: list, prune",
		}
	}
}

// hasPruneOnlyFlags reports whether any prune-only flag (--keep, --all,
// --force) was explicitly provided on the command line (regardless of value).
func hasPruneOnlyFlags(parsed *ParsedFlags) bool {
	_, keepSet := parsed.Ints[flagKeep]
	_, allSet := parsed.Bools[flagAll]
	_, forceSet := parsed.Bools[flagForce]

	return keepSet || allSet || forceSet
}

// parseBackupsSubcommand resolves the subcommand for "ars backups", treating
// bare "ars backups" and valid single-skill "ars backups <skill>" (without
// prune-only flags) as "list".
func parseBackupsSubcommand(positionals []string, parsed *ParsedFlags) (string, []string) {
	if len(positionals) == 0 {
		return backupsSubList, nil
	}

	switch positionals[0] {
	case backupsSubList, backupsSubPrune:
		return positionals[0], positionals[1:]
	default:
		isSkillShorthand := len(positionals) == 1 &&
			!hasPruneOnlyFlags(parsed) &&
			naming.ValidateSkillName(positionals[0]) == nil
		if isSkillShorthand {
			return backupsSubList, positionals
		}

		return positionals[0], positionals[1:]
	}
}

// runBackupsList handles "ars backups [list] [skill]".
func runBackupsList(env *runEnv, homeDir string, args []string, parsed *ParsedFlags) error {
	if hasPruneOnlyFlags(parsed) {
		return &UsageError{
			Message: "flags --keep, --all, and --force are only valid with 'ars backups prune'",
			Hint:    "usage: ars backups [list] [skill]",
		}
	}

	if len(args) > 1 {
		return &UsageError{
			Message: fmt.Sprintf("backups list accepts at most one skill filter (got %d)", len(args)),
			Hint:    "usage: ars backups [list] [skill]",
		}
	}

	skillFilter := ""
	if len(args) == 1 {
		skillFilter = args[0]
	}

	records, totalSize, err := library.ListBackups(homeDir, skillFilter)
	if err != nil {
		return mapLibraryError(err)
	}

	if env.global.JSON {
		items := make([]BackupListItem, 0, len(records))
		for _, rec := range records {
			items = append(items, BackupListItem{
				Skill:     rec.Skill,
				Timestamp: rec.Timestamp,
				Reason:    string(rec.Reason),
				Kind:      string(rec.Kind),
				Ref:       rec.Ref,
				FileCount: rec.FileCount,
				SizeBytes: rec.SizeBytes,
			})
		}

		return WriteJSON(
			env.stdout,
			BackupsListOutput{
				Backups:        items,
				TotalSizeBytes: totalSize,
			},
			env.stdoutIsTTY,
		)
	}

	if env.global.Quiet {
		return nil
	}

	return writeBackupsListHuman(env, homeDir, skillFilter, records, totalSize)
}

// writeBackupsListHuman prints a human-readable summary of saved skill backups.
func writeBackupsListHuman(
	env *runEnv,
	homeDir, skillFilter string,
	records []library.BackupRecord,
	totalSize int64,
) error {
	if len(records) == 0 {
		return writeBackupsListEmpty(env, homeDir, skillFilter)
	}

	for _, rec := range records {
		kindInfo := string(rec.Kind)
		if rec.Ref != "" {
			kindInfo += "@" + rec.Ref
		}

		if _, err := fmt.Fprintf(
			env.stdout,
			"%s  %s  %-14s  %-14s  %d files  %d bytes\n",
			rec.Skill,
			rec.Timestamp,
			rec.Reason,
			kindInfo,
			rec.FileCount,
			rec.SizeBytes,
		); err != nil {
			return fmt.Errorf("write backups list: %w", err)
		}
	}

	if _, err := fmt.Fprintf(env.stdout, "Total: %d backup(s), %d bytes\n", len(records), totalSize); err != nil {
		return fmt.Errorf("write backups list: %w", err)
	}

	return nil
}

// writeBackupsListEmpty prints the empty-state message and optional fuzzy skill
// suggestions for "ars backups list".
func writeBackupsListEmpty(env *runEnv, homeDir, skillFilter string) error {
	if skillFilter == "" {
		if _, err := fmt.Fprintln(env.stdout, "No skill backups found."); err != nil {
			return fmt.Errorf("write backups list: %w", err)
		}

		return nil
	}

	if _, err := fmt.Fprintf(env.stdout, "No backups found for skill %q.\n", skillFilter); err != nil {
		return fmt.Errorf("write backups list: %w", err)
	}

	allSkills, err := library.SkillsWithBackups(homeDir)
	if err != nil {
		return mapLibraryError(err)
	}

	if suggestions := naming.Suggest(skillFilter, allSkills, 3); len(suggestions) > 0 {
		_, _ = fmt.Fprintf(env.stderr, "Did you mean: %s?\n", strings.Join(suggestions, ", "))
	}

	return nil
}

// runBackupsPrune handles "ars backups prune [skill] [--keep <N>] [--all] [--force]".
func runBackupsPrune(
	ctx context.Context,
	env *runEnv,
	homeDir string,
	args []string,
	parsed *ParsedFlags,
) error {
	if len(args) > 1 {
		return &UsageError{
			Message: fmt.Sprintf("backups prune accepts at most one skill filter (got %d)", len(args)),
			Hint:    "usage: ars backups prune [skill] [--keep <N>] [--all] [--force]",
		}
	}

	keepVal, keepSet := parsed.Ints[flagKeep]
	all := parsed.Bools[flagAll]
	force := parsed.Bools[flagForce]

	if keepSet && all {
		return &UsageError{
			Message: "--keep and --all cannot be used together",
			Hint:    "use either --keep <N> or --all",
		}
	}

	if keepSet && keepVal < 0 {
		return &UsageError{
			Message: fmt.Sprintf("--keep must be non-negative (got %d)", keepVal),
		}
	}

	skillFilter := ""
	if len(args) == 1 {
		skillFilter = args[0]
		if err := naming.ValidateSkillName(skillFilter); err != nil {
			return &UsageError{Message: err.Error()}
		}
	}

	if err := confirmPruneAll(env, pruneConfirmParams{
		skillFilter: skillFilter,
		all:         all,
		keepSet:     keepSet,
		keepVal:     keepVal,
		force:       force,
	}); err != nil {
		return err
	}

	res, err := library.PruneBackups(ctx, library.PruneOptions{
		HomeDir: homeDir,
		Skill:   skillFilter,
		Keep:    keepVal,
		KeepSet: keepSet,
		All:     all,
		DryRun:  env.global.DryRun,
	})
	if err != nil {
		return mapLibraryError(err)
	}

	return writePruneOutput(env, res)
}

// pruneConfirmParams bundles the inputs for confirmPruneAll.
type pruneConfirmParams struct {
	skillFilter string
	all         bool
	keepSet     bool
	keepVal     int
	force       bool
}

// confirmPruneAll guards "ars backups prune --all" and "--keep 0" against
// accidental deletion of all recovery points unless --dry-run, --yes, --force,
// or TTY confirmation is provided.
func confirmPruneAll(env *runEnv, params pruneConfirmParams) error {
	deletesAll := params.all || (params.keepSet && params.keepVal == 0)

	skipConfirmation := !deletesAll || env.global.DryRun || env.global.Yes || params.force
	if skipConfirmation {
		return nil
	}

	if !env.stdinIsTTY || env.global.JSON {
		rerun := "ars backups prune"
		if params.skillFilter != "" {
			rerun += " " + params.skillFilter
		}

		if params.all {
			rerun += " --all --yes"
		} else {
			rerun += " --keep 0 --yes"
		}

		return &UsageError{
			Message: "pruning all backups requires confirmation (--yes or --force)",
			Hint:    "re-run with: " + rerun,
		}
	}

	scope := "all skill backups"
	if params.skillFilter != "" {
		scope = fmt.Sprintf("all backups for %q", params.skillFilter)
	}

	return confirmPrompt(env, fmt.Sprintf("Delete %s?", scope))
}

// writePruneOutput formats PruneResult as JSON or human-readable text.
func writePruneOutput(env *runEnv, res library.PruneResult) error {
	if len(res.Actions) == 0 && env.global.Verbose {
		_, _ = fmt.Fprintln(env.stderr, "verbose: no backups exceeded retention; nothing to prune")
	} else {
		emitVerboseLibraryActions(env, res.Actions, res.DryRun)
	}

	if env.global.JSON {
		envelope := NewMutatingEnvelope("backups prune", res.DryRun)
		envelope.Actions = toLibraryActionItems(res.Actions)
		envelope.Warnings = append(envelope.Warnings, res.Warnings...)

		return WriteJSON(env.stdout, envelope, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	if res.DryRun {
		if _, err := fmt.Fprintf(
			env.stdout,
			"%sWould remove %d backup(s), freeing %d bytes.\n",
			dryRunPrefix,
			res.DeletedCount,
			res.FreedBytes,
		); err != nil {
			return fmt.Errorf("write prune output: %w", err)
		}

		return nil
	}

	if _, err := fmt.Fprintf(
		env.stdout,
		"Removed %d backup(s), freed %d bytes.\n",
		res.DeletedCount,
		res.FreedBytes,
	); err != nil {
		return fmt.Errorf("write prune output: %w", err)
	}

	return nil
}

// emitVerboseLibraryActions logs each planned or applied library mutation to
// stderr when --verbose is active.
func emitVerboseLibraryActions(env *runEnv, actions []library.Action, dryRun bool) {
	if !env.global.Verbose {
		return
	}

	prefix := "verbose: "
	if dryRun {
		prefix = "verbose: [dry-run] "
	}

	for _, a := range actions {
		_, _ = fmt.Fprintf(env.stderr, "%s%s\n", prefix, a.Detail)
	}
}

// confirmPrompt writes a y/N confirmation prompt to stderr and reads a single
// response line from stdin. Any response other than "y" or "yes" prints
// "Aborted." to stderr and returns *AbortError (exit 3).
func confirmPrompt(env *runEnv, message string) error {
	_, _ = fmt.Fprintf(env.stderr, "%s [y/N]: ", message)

	scanner := env.scanner()
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return &RuntimeError{
				Message: fmt.Sprintf("read confirmation input: %v", err),
				Err:     err,
			}
		}

		_, _ = fmt.Fprintln(env.stderr, "Aborted.")

		return &AbortError{}
	}

	answer := strings.ToLower(strings.TrimSpace(scanner.Text()))
	if answer == "y" || answer == "yes" {
		return nil
	}

	_, _ = fmt.Fprintln(env.stderr, "Aborted.")

	return &AbortError{}
}

// toLibraryActionItems converts library.Action values to JSON ActionItems.
func toLibraryActionItems(actions []library.Action) []ActionItem {
	out := make([]ActionItem, 0, len(actions))
	for _, a := range actions {
		out = append(out, ActionItem{
			Kind:   a.Kind,
			Target: a.Target,
			Detail: a.Detail,
			Diff:   a.Diff,
		})
	}

	return out
}

// handleLibraryMutationError maps library errors during mutating commands,
// routing concurrent lock drift to ExitFindings (exit 3) with diagnostics.
func handleLibraryMutationError(env *runEnv, command string, dryRun bool, err error) error {
	if _, ok := errors.AsType[*AbortError](err); ok {
		return err
	}

	if _, ok := errors.AsType[*UsageError](err); ok {
		return err
	}

	if _, ok := errors.AsType[*RuntimeError](err); ok {
		return err
	}

	if driftErr, ok := errors.AsType[*library.LockDriftError](err); ok {
		if env.global.JSON {
			envelope := NewMutatingEnvelope(command, dryRun)
			envelope.Errors = append(envelope.Errors, driftErr.Error())

			if writeErr := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); writeErr != nil {
				return &RuntimeError{Message: writeErr.Error(), Err: writeErr}
			}
		}

		_, _ = fmt.Fprintf(env.stderr, "ars: %s\n", driftErr.Error())

		return &FindingsError{}
	}

	return mapLibraryError(err)
}

// mapLibraryError translates internal/library domain errors into CLI UsageError
// or RuntimeError values.
func mapLibraryError(err error) error {
	if skillErr, ok := errors.AsType[*library.InvalidSkillNameError](err); ok {
		return &UsageError{Message: skillErr.Error()}
	}

	if noBakErr, ok := errors.AsType[*library.NoBackupsError](err); ok {
		return &UsageError{
			Message:     noBakErr.Error(),
			Suggestions: noBakErr.Suggestions,
		}
	}

	if selErr, ok := errors.AsType[*library.InvalidBackupSelectorError](err); ok {
		return &UsageError{Message: selErr.Error()}
	}

	if ambErr, ok := errors.AsType[*library.AmbiguousBackupError](err); ok {
		return &UsageError{
			Message: ambErr.Error(),
			Hint:    "pass a longer unambiguous prefix or full timestamp",
		}
	}

	if keepErr, ok := errors.AsType[*library.InvalidKeepError](err); ok {
		return &UsageError{Message: keepErr.Error()}
	}

	if conflictErr, ok := errors.AsType[*library.PruneFlagConflictError](err); ok {
		return &UsageError{
			Message: conflictErr.Error(),
			Hint:    "use either --keep <N> or --all",
		}
	}

	return &RuntimeError{
		Message: err.Error(),
		Err:     err,
	}
}
