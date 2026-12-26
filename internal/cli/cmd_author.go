// File cmd_author.go implements the "ars new", "ars link", "ars edit", and
// "ars path" CLI commands for skill authoring, external linking, shell-free
// editing, and canonical path lookup.

package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/not-lucky/ars/internal/budget"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/syncer"
)

const (
	cmdNewName  = "new"
	cmdLinkName = "link"
	cmdEditName = "edit"
	cmdPathName = "path"

	flagDescription = "description"
	flagEdit        = "edit"
	flagEnable      = "enable"
	flagName        = "name"
	flagCreate      = "create"
)

// PathOutput is the JSON response payload for "ars path [skill...] --json".
type PathOutput struct {
	Paths []string `json:"paths"`
}

// newCommandSpec returns the commandSpec for "ars new".
func newCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdNewName,
		summary: "Scaffold a new authored skill in the library",
		usage:   "ars new <name> [--description <text>] [--edit] [--enable|-e]",
		flags: []FlagDef{
			{
				Long:  flagDescription,
				Kind:  FlagString,
				Usage: "Starter SKILL.md description",
			},
			{
				Long:  flagEdit,
				Kind:  FlagBool,
				Usage: "Open the scaffolded SKILL.md in your configured editor",
			},
			{
				Long:  flagEnable,
				Short: "e",
				Kind:  FlagBool,
				Usage: "Enable the newly created skill in the current project",
			},
		},
		run: runNew,
	}
}

// linkCommandSpec returns the commandSpec for "ars link".
func linkCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdLinkName,
		summary: "Link a local skill directory into the library store",
		usage:   "ars link <path> [--name <name>] [--enable|-e] [--force|-f]",
		flags: []FlagDef{
			{
				Long:  flagName,
				Kind:  FlagString,
				Usage: "Override the store name instead of deriving it from the directory name",
			},
			{
				Long:  flagEnable,
				Short: "e",
				Kind:  FlagBool,
				Usage: "Enable the linked skill in the current project",
			},
			{
				Long:  flagForce,
				Short: "f",
				Kind:  FlagBool,
				Usage: "Back up and replace an existing store entry with this link",
			},
		},
		run: runLink,
	}
}

// editCommandSpec returns the commandSpec for "ars edit".
func editCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdEditName,
		summary: "Open a skill's SKILL.md or relative file in your configured editor",
		usage:   "ars edit [skill] [relpath] [--create]",
		flags: []FlagDef{
			{
				Long:  flagCreate,
				Kind:  FlagBool,
				Usage: "Create [relpath] (and missing parent dirs) inside the skill directory if absent",
			},
		},
		run: runEdit,
	}
}

// pathCommandSpec returns the commandSpec for "ars path".
func pathCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdPathName,
		summary: "Print canonical absolute path(s) to the library home or installed skills",
		usage:   "ars path [skill...]",
		run:     runPath,
	}
}

// runNew handles "ars new <name> [--description <text>] [--edit] [--enable|-e]".
func runNew(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	openEditor := parsed.Bools[flagEdit]
	if err := validateNewInvocation(env, parsed.Positionals, openEditor); err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	enable := parsed.Bools[flagEnable]

	projectRoot, err := optionalProjectRoot(env.global, enable)
	if err != nil {
		return err
	}

	newOpts := library.NewOptions{
		HomeDir:     homeDir,
		Name:        parsed.Positionals[0],
		Description: parsed.Strings[flagDescription],
		ProjectRoot: projectRoot,
		Enable:      enable,
		DryRun:      env.global.DryRun,
	}

	var res library.NewResult

	if openEditor {
		previewOpts := newOpts
		previewOpts.DryRun = true

		previewRes, previewErr := library.New(ctx, previewOpts)
		if previewErr != nil {
			return handleAuthorMutationError(env, cmdNewName, env.global.DryRun, previewErr)
		}

		editorArgs, edErr := previewNewEditorCommand(homeDir, parsed.Positionals[0], env.getenv)
		if edErr != nil {
			return edErr
		}

		if env.global.DryRun {
			return writeNewDryRunWithEditor(ctx, env, homeDir, projectRoot, previewRes, enable, editorArgs)
		}
	}

	res, err = library.New(ctx, newOpts)
	if err != nil {
		return handleAuthorMutationError(env, cmdNewName, env.global.DryRun, err)
	}

	enableOut, enErr := applySingleEnableForCLI(ctx, homeDir, projectRoot, res.Skill, schema.KindAuthored, enable, env.global.DryRun)
	if enErr != nil {
		return handleAuthorMutationError(env, cmdNewName, env.global.DryRun, enErr)
	}

	return finalizeNewCommand(ctx, env, homeDir, res, enableOut, openEditor)
}

// finalizeNewCommand writes "ars new" output and launches the editor when
// --edit is set (preserving ExitFindings if --enable hit target conflicts).
func finalizeNewCommand(
	ctx context.Context,
	env *runEnv,
	homeDir string,
	res library.NewResult,
	enableOut enableOutcome,
	openEditor bool,
) error {
	writeErr := writeNewOutput(env, res, enableOut, nil)
	if writeErr != nil {
		if _, isFindings := errors.AsType[*FindingsError](writeErr); isFindings && openEditor && !env.global.DryRun {
			if editErr := runEditOnSkill(ctx, env, homeDir, res.Skill, "", false); editErr != nil {
				return editErr
			}
		}

		return writeErr
	}

	if openEditor && !env.global.DryRun {
		return runEditOnSkill(ctx, env, homeDir, res.Skill, "", false)
	}

	return nil
}

// validateNewInvocation checks flag compatibility, TTY requirements, and
// positional arity for "ars new".
func validateNewInvocation(env *runEnv, positionals []string, openEditor bool) error {
	if openEditor && env.global.JSON {
		return &UsageError{
			Message: "command \"new --edit\" does not support --json",
			Hint:    "omit --edit for machine-readable JSON output",
		}
	}

	if openEditor && !env.global.DryRun && (!env.stdinIsTTY || !env.stdoutIsTTY) {
		return &UsageError{
			Message: "Non-interactive terminal: 'ars new --edit' requires a TTY",
			Hint:    "omit --edit or pass --dry-run to preview the editor command",
		}
	}

	if len(positionals) != 1 {
		return &UsageError{
			Message: fmt.Sprintf("new requires exactly one skill name (got %d)", len(positionals)),
			Hint:    "usage: ars new <name> [--description <text>] [--edit] [--enable|-e]",
		}
	}

	return nil
}

// previewNewEditorCommand resolves and tokenizes the editor for
// "ars new <name> --edit --dry-run" without writing to disk or launching it.
func previewNewEditorCommand(homeDir, skillName string, getenv func(string) string) ([]string, error) {
	cfg, err := schema.LoadConfig(library.ConfigFilePath(homeDir))
	if err != nil {
		return nil, &RuntimeError{Message: err.Error(), Err: err}
	}

	editorRaw, err := library.ResolveEditor(cfg, getenv)
	if err != nil {
		return nil, mapAuthorError(err)
	}

	tokens, err := library.SplitEditorCommand(editorRaw)
	if err != nil {
		return nil, mapAuthorError(err)
	}

	canonicalHome := homeDir
	if resolved, canonErr := project.CanonicalRoot(homeDir); canonErr == nil {
		canonicalHome = resolved
	}

	target := filepath.Join(library.SkillStorePath(canonicalHome, skillName), "SKILL.md")

	return append(tokens, target), nil
}

// writeNewOutput renders human or JSON output for "ars new" and returns
// *FindingsError when --enable encountered unmanaged target conflicts.
func writeNewOutput(env *runEnv, res library.NewResult, enableOut enableOutcome, dryRunEditorArgs []string) error {
	if enableOut.Result != nil {
		emitVerboseSymlinkActions(env, enableOut.Result.Actions)
		emitVerboseExcludeSkippedNoGit(env, enableOut.Result.ExcludeSkippedNoGit)
	}

	if env.global.JSON {
		return writeNewJSON(env, res, enableOut)
	}

	if !env.global.Quiet {
		if err := writeNewHumanLines(env, res, enableOut, dryRunEditorArgs); err != nil {
			return err
		}
	}

	return finalizeOptionalEnableHuman(env, enableOut.Result)
}

// formatShellArgs quotes each argument for safe copy-paste display.
func formatShellArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = library.ShellQuoteArg(arg)
	}

	return strings.Join(quoted, " ")
}

// writeNewHumanLines prints human-readable lines for "ars new".
func writeNewHumanLines(env *runEnv, res library.NewResult, enableOut enableOutcome, dryRunEditorArgs []string) error {
	prefix := ""
	verb := "Created"

	if res.DryRun {
		prefix = dryRunPrefix
		verb = "Would create"
	}

	if _, err := fmt.Fprintf(env.stdout, "%s%s skill %q at %s\n", prefix, verb, res.Skill, res.SkillMDPath); err != nil {
		return fmt.Errorf("write new output: %w", err)
	}

	if len(dryRunEditorArgs) > 0 {
		if _, err := fmt.Fprintf(env.stdout, "%sWould open editor: %s\n", prefix, formatShellArgs(dryRunEditorArgs)); err != nil {
			return fmt.Errorf("write editor preview: %w", err)
		}
	}

	if enableOut.OutsideProjectHint != "" {
		if _, err := fmt.Fprintf(env.stdout, "%sHint: %s\n", prefix, enableOut.OutsideProjectHint); err != nil {
			return fmt.Errorf("write outside-project hint: %w", err)
		}
	}

	return nil
}

// writeNewJSON writes the standard MutatingEnvelope for "ars new --json".
func writeNewJSON(env *runEnv, res library.NewResult, enableOut enableOutcome) error {
	envelope := NewMutatingEnvelope(cmdNewName, res.DryRun)
	envelope.Actions = append(envelope.Actions, toLibraryActionItems(res.Actions)...)
	envelope.Warnings = append(envelope.Warnings, res.Warnings...)

	if enableOut.OutsideProjectHint != "" {
		envelope.Warnings = append(envelope.Warnings, enableOut.OutsideProjectHint)
	}

	hasConflicts := appendEnableToEnvelope(&envelope, enableOut.Result)

	if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
		return fmt.Errorf("write new json: %w", err)
	}

	if hasConflicts {
		return &FindingsError{}
	}

	return nil
}

// runLink handles "ars link <path> [--name <name>] [--enable|-e] [--force|-f]".
func runLink(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) != 1 {
		return &UsageError{
			Message: fmt.Sprintf("link requires exactly one directory path (got %d)", len(parsed.Positionals)),
			Hint:    "usage: ars link <path> [--name <name>] [--enable|-e] [--force|-f]",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	nameOverride, nameSet := parsed.Strings[flagName]
	if nameSet && strings.TrimSpace(nameOverride) == "" {
		return &UsageError{
			Message: "--name cannot be empty",
			Hint:    "pass a valid kebab-case skill name",
		}
	}

	enable := parsed.Bools[flagEnable]

	projectRoot, err := optionalProjectRoot(env.global, enable)
	if err != nil {
		return err
	}

	res, err := syncer.Link(ctx, library.LinkOptions{
		HomeDir:      homeDir,
		SourcePath:   parsed.Positionals[0],
		NameOverride: nameOverride,
		ProjectRoot:  projectRoot,
		Enable:       enable,
		Force:        parsed.Bools[flagForce],
		DryRun:       env.global.DryRun,
	})
	if err != nil {
		return handleAuthorMutationError(env, cmdLinkName, env.global.DryRun, err)
	}

	enableOut, enErr := applySingleEnableForCLI(ctx, homeDir, projectRoot, res.Skill, schema.KindLinked, enable, env.global.DryRun)
	if enErr != nil {
		backupNote := ""
		if res.BackupTimestamp != "" {
			backupNote = fmt.Sprintf(" (backup %s saved)", res.BackupTimestamp)
		}

		return handleAuthorMutationError(env, cmdLinkName, env.global.DryRun, fmt.Errorf("skill %q was linked in store%s, but enabling it failed (run 'ars enable %s'): %w", res.Skill, backupNote, res.Skill, enErr))
	}

	return writeLinkOutput(env, res, enableOut)
}

// writeLinkOutput renders human or JSON output for "ars link".
func writeLinkOutput(env *runEnv, res library.LinkResult, enableOut enableOutcome) error {
	if enableOut.Result != nil {
		emitVerboseSymlinkActions(env, enableOut.Result.Actions)
		emitVerboseExcludeSkippedNoGit(env, enableOut.Result.ExcludeSkippedNoGit)
	}

	if env.global.JSON {
		return writeLinkJSON(env, res, enableOut)
	}

	if !env.global.Quiet {
		if err := writeLinkHumanLines(env, res, enableOut); err != nil {
			return err
		}
	}

	for _, w := range res.Warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	return finalizeOptionalEnableHuman(env, enableOut.Result)
}

// writeLinkHumanLines prints human-readable status lines for "ars link".
func writeLinkHumanLines(env *runEnv, res library.LinkResult, enableOut enableOutcome) error {
	prefix := ""
	if res.DryRun {
		prefix = dryRunPrefix
	}

	var line string

	switch {
	case res.Idempotent:
		line = fmt.Sprintf("Skill %q is already linked to %s", res.Skill, res.TargetPath)
	case res.DryRun:
		line = fmt.Sprintf("Would link %q -> %s", res.Skill, res.TargetPath)
	default:
		line = fmt.Sprintf("Linked %q -> %s", res.Skill, res.TargetPath)
	}

	if _, err := fmt.Fprintf(env.stdout, "%s%s\n", prefix, line); err != nil {
		return fmt.Errorf("write link output: %w", err)
	}

	if res.BackupTimestamp != "" {
		if _, err := fmt.Fprintf(env.stdout, "%sSaved link-replace backup: %s\n", prefix, res.BackupTimestamp); err != nil {
			return fmt.Errorf("write backup notice: %w", err)
		}
	}

	if res.Replaced {
		if _, err := fmt.Fprintf(
			env.stdout,
			"%sAffected registered projects: %d\n",
			prefix,
			len(res.AffectedProjects),
		); err != nil {
			return fmt.Errorf("write affected projects count: %w", err)
		}
	}

	if enableOut.OutsideProjectHint != "" {
		if _, err := fmt.Fprintf(env.stdout, "%sHint: %s\n", prefix, enableOut.OutsideProjectHint); err != nil {
			return fmt.Errorf("write outside-project hint: %w", err)
		}
	}

	return nil
}

// writeLinkJSON writes the standard MutatingEnvelope for "ars link --json".
func writeLinkJSON(env *runEnv, res library.LinkResult, enableOut enableOutcome) error {
	envelope := NewMutatingEnvelope(cmdLinkName, res.DryRun)
	envelope.Actions = append(envelope.Actions, toLibraryActionItems(res.Actions)...)
	envelope.Warnings = append(envelope.Warnings, res.Warnings...)

	if enableOut.OutsideProjectHint != "" {
		envelope.Warnings = append(envelope.Warnings, enableOut.OutsideProjectHint)
	}

	if res.Replaced && len(res.AffectedProjects) > 0 {
		envelope.Projects = make([]ProjectResult, 0, len(res.AffectedProjects))
		for _, p := range res.AffectedProjects {
			envelope.Projects = append(envelope.Projects, ProjectResult{
				Path:   p,
				Status: projectStatusSynced,
				Detail: "references replaced store entry",
			})
		}
	}

	hasConflicts := appendEnableToEnvelope(&envelope, enableOut.Result)

	if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
		return fmt.Errorf("write link json: %w", err)
	}

	if hasConflicts {
		return &FindingsError{}
	}

	return nil
}

// runEdit handles "ars edit [skill] [relpath] [--create]".
func runEdit(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if env.global.JSON {
		return &UsageError{
			Message: "command \"edit\" does not support --json",
			Hint:    "run 'ars edit' interactively without --json",
		}
	}

	if len(parsed.Positionals) > 2 {
		return &UsageError{
			Message: fmt.Sprintf("edit accepts at most two arguments: [skill] [relpath] (got %d)", len(parsed.Positionals)),
			Hint:    "usage: ars edit [skill] [relpath] [--create]",
		}
	}

	create := parsed.Bools[flagCreate]
	if create && len(parsed.Positionals) < 2 {
		return &UsageError{
			Message: "--create requires a relative file path argument",
			Hint:    "usage: ars edit <skill> <relpath> --create",
		}
	}

	if !env.global.DryRun && (!env.stdinIsTTY || !env.stdoutIsTTY) {
		return &UsageError{
			Message: "Non-interactive terminal: re-run 'ars edit <skill>' in a TTY or pass --dry-run",
			Hint:    "use --dry-run to preview the resolved editor command and target path",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	skillName, emptyStore, err := resolveEditSkill(env, homeDir, parsed.Positionals)
	if err != nil {
		return err
	}

	if emptyStore {
		return nil
	}

	relPath := ""
	if len(parsed.Positionals) == 2 {
		relPath = parsed.Positionals[1]
	}

	return runEditOnSkill(ctx, env, homeDir, skillName, relPath, create)
}

// resolveEditSkill resolves the target skill name from positionals or launches
// the interactive TTY picker when omitted.
func resolveEditSkill(env *runEnv, homeDir string, positionals []string) (string, bool, error) {
	if len(positionals) >= 1 {
		return positionals[0], false, nil
	}

	if !env.stdinIsTTY {
		return "", false, &UsageError{
			Message: "Non-interactive terminal: re-run 'ars edit <skill>'",
			Hint:    "specify a skill name explicitly when stdin is not a TTY",
		}
	}

	skills, err := library.StoreSkillNames(homeDir)
	if err != nil {
		return "", false, mapAuthorError(err)
	}

	if len(skills) == 0 {
		if !env.global.Quiet {
			_, _ = fmt.Fprintln(env.stderr, "No skills installed yet. Run 'ars new <name>' or 'ars link <path>' to get started.")
		}

		return "", true, nil
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		return "", false, mapAuthorError(fmt.Errorf("load lock.json: %w", err))
	}

	items := make([]PickerItem, 0, len(skills))
	for _, name := range skills {
		meta := ""
		if entry, ok := lf.Skills[name]; ok && entry.Kind != "" {
			meta = string(entry.Kind)
		}

		items = append(items, PickerItem{Name: name, Meta: meta})
	}

	selections, err := runPickerWithScanner(env.scanner(), env.stderr, items, PickerOptions{
		Title:       "Select a skill to edit",
		MultiSelect: false,
	})
	if err != nil {
		return "", false, err
	}

	return selections[0].Item.Name, false, nil
}

// runEditOnSkill executes library.Edit and prints the dry-run preview,
// "No changes.", or one-line post-edit lint/token/affected-projects summary.
func runEditOnSkill(
	ctx context.Context,
	env *runEnv,
	homeDir, skillName, relPath string,
	create bool,
) error {
	res, err := syncer.Edit(ctx, library.EditOptions{
		HomeDir:   homeDir,
		Skill:     skillName,
		RelPath:   relPath,
		Create:    create,
		DryRun:    env.global.DryRun,
		Stdin:     env.stdin,
		Stdout:    env.stdout,
		Stderr:    env.stderr,
		LookupEnv: env.getenv,
		EmitWarning: func(msg string) {
			if !env.global.Quiet {
				_, _ = fmt.Fprintln(env.stderr, msg)
			}
		},
	})
	if err != nil {
		return handleAuthorMutationError(env, cmdEditName, env.global.DryRun, err)
	}

	var lintErrors, lintWarnings int

	if !res.DryRun && res.Changed {
		if lintRes, lintErr := lint.Run(ctx, lint.Options{
			HomeDir:         homeDir,
			Skills:          []string{res.Skill},
			SingleSkillMode: true,
		}); lintErr == nil {
			lintErrors = lintRes.ErrorCount
			lintWarnings = lintRes.WarningCount
		}
	}

	if env.global.Quiet {
		return nil
	}

	if res.DryRun {
		_, err := fmt.Fprintf(
			env.stdout,
			"%sWould open %s with: %s\n",
			dryRunPrefix,
			res.TargetPath,
			formatShellArgs(res.EditorArgs),
		)

		return err
	}

	if !res.Changed {
		_, err := fmt.Fprintln(env.stdout, "No changes.")

		return err
	}

	_, err = fmt.Fprintf(
		env.stdout,
		"Saved %q: lint %d error(s), %d warning(s) | metadata ~%d tokens | %d affected project(s)\n",
		res.Skill,
		lintErrors,
		lintWarnings,
		res.MetadataTokens,
		len(res.AffectedProjects),
	)

	return err
}

// runPath handles "ars path [skill...]" with "-" stdin piping and atomic
// up-front validation.
func runPath(_ context.Context, env *runEnv, parsed *ParsedFlags) error {
	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	skills, err := ReadSkillNamesFromStdin(env.stdin, env.stdinIsTTY, parsed.Positionals)
	if err != nil {
		if errors.Is(err, ErrEmptyStdinSelection) {
			if env.global.JSON {
				return WriteJSON(env.stdout, PathOutput{Paths: []string{}}, env.stdoutIsTTY)
			}

			return nil
		}

		return err
	}

	paths, err := library.Path(homeDir, skills)
	if err != nil {
		return mapAuthorError(err)
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, PathOutput{Paths: paths}, env.stdoutIsTTY)
	}

	for _, p := range paths {
		if _, err := fmt.Fprintln(env.stdout, p); err != nil {
			return fmt.Errorf("write path output: %w", err)
		}
	}

	return nil
}

// optionalProjectRoot returns the discovered project root when enable is true
// and the current directory is inside a project, or "" when outside a project.
func optionalProjectRoot(global GlobalOptions, enable bool) (string, error) {
	if !enable {
		return "", nil
	}

	workDir, err := resolveWorkDir(global)
	if err != nil {
		return "", err
	}

	root, err := project.FindProjectRoot(workDir)
	if err != nil {
		if errors.Is(err, project.ErrNotInProject) {
			return "", nil
		}

		return "", mapProjectError(err)
	}

	return root, nil
}

// appendEnableToEnvelope merges an optional project.ActivateResult into a
// MutatingEnvelope and reports whether target conflicts were encountered.
func appendEnableToEnvelope(envelope *MutatingEnvelope, enableRes *project.ActivateResult) bool {
	if enableRes == nil {
		return false
	}

	envelope.Actions = append(envelope.Actions, toActionItems(enableRes.Actions)...)

	warnings, errMsgs := collectActivateDiagnostics(*enableRes, budget.DeltaResult{})
	envelope.Warnings = append(envelope.Warnings, warnings...)
	envelope.Errors = append(envelope.Errors, errMsgs...)

	return len(enableRes.Conflicts) > 0
}

// finalizeOptionalEnableHuman prints portability notes, worktree warnings, and
// unmanaged target conflicts for new --enable / link --enable.
func finalizeOptionalEnableHuman(env *runEnv, enableRes *project.ActivateResult) error {
	if enableRes == nil {
		return nil
	}

	if !env.global.Quiet {
		emitWorktreeWarning(env, enableRes.WorktreeWarning)
		emitPortabilityNotes(env, enableRes.PortabilityNotes)
		emitOptionalEnableBudgetWarnings(env, *enableRes)
	}

	if len(enableRes.Conflicts) > 0 {
		for _, c := range enableRes.Conflicts {
			_, _ = fmt.Fprintf(
				env.stderr,
				"error: unmanaged %s at %s/%s: %s\n",
				c.EntryKind,
				c.Target,
				c.Skill,
				c.Hint,
			)
		}

		return &FindingsError{}
	}

	return nil
}

// emitOptionalEnableBudgetWarnings prints any token-budget delta warnings for
// skills activated via new --enable or link --enable.
func emitOptionalEnableBudgetWarnings(env *runEnv, enableRes project.ActivateResult) {
	homeDir, homeErr := resolveHomeDir(env.global)
	if homeErr != nil {
		return
	}

	deltaRes, deltaErr := calcActivateBudgetDelta(homeDir, enableRes)
	if deltaErr != nil {
		return
	}

	if deltaRes.Delta.Exceeded {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", budget.FormatDelta(deltaRes.Delta))
	}

	for _, w := range deltaRes.Warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}
}

// handleAuthorMutationError maps authoring/linking/editing domain errors to
// CLI errors, routing SkillExistsError, ConcurrentEditError, and LockDriftError
// to ExitFindings (exit 3).
func handleAuthorMutationError(env *runEnv, command string, dryRun bool, err error) error {
	if existsErr, ok := errors.AsType[*library.SkillExistsError](err); ok {
		return handleSkillExistsError(env, command, dryRun, existsErr)
	}

	if raceErr, ok := errors.AsType[*library.ConcurrentEditError](err); ok {
		_, _ = fmt.Fprintf(env.stderr, "ars: %s\n", raceErr.Error())

		return &FindingsError{}
	}

	if _, ok := errors.AsType[*library.LockDriftError](err); ok {
		return handleLibraryMutationError(env, command, dryRun, err)
	}

	return handleLibraryMutationError(env, command, dryRun, mapAuthorError(err))
}

// handleSkillExistsError formats a SkillExistsError as ExitFindings (exit 3)
// with an optional JSON MutatingEnvelope and stderr hint.
func handleSkillExistsError(env *runEnv, command string, dryRun bool, existsErr *library.SkillExistsError) error {
	hint := ""
	if existsErr.AllowForce {
		hint = fmt.Sprintf(
			"pass --force to back up and replace with a linked skill, or --name <alt> to link %q under a different name",
			existsErr.Skill,
		)
	}

	if env.global.JSON {
		envelope := NewMutatingEnvelope(command, dryRun)
		envelope.Errors = append(envelope.Errors, existsErr.Error())

		if hint != "" {
			envelope.Warnings = append(envelope.Warnings, hint)
		}

		if writeErr := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); writeErr != nil {
			return &RuntimeError{Message: writeErr.Error(), Err: writeErr}
		}
	}

	_, _ = fmt.Fprintf(env.stderr, "ars: %s\n", existsErr.Error())

	if hint != "" {
		_, _ = fmt.Fprintf(env.stderr, "Hint: %s\n", hint)
	}

	return &FindingsError{}
}

// mapAuthorError translates authoring/linking/editing/path domain errors into
// UsageError (exit 2) or RuntimeError (exit 1).
func mapAuthorError(err error) error {
	if notFound, ok := errors.AsType[*library.SkillNotFoundError](err); ok {
		return &UsageError{
			Message:     notFound.Error(),
			Suggestions: notFound.Suggestions,
		}
	}

	if targetErr, ok := errors.AsType[*library.LinkTargetError](err); ok {
		return &UsageError{
			Message: targetErr.Error(),
			Hint:    targetErr.Hint,
		}
	}

	if noEd, ok := errors.AsType[*library.NoEditorError](err); ok {
		return &UsageError{Message: noEd.Error()}
	}

	if edCmd, ok := errors.AsType[*library.EditorCommandError](err); ok {
		return &UsageError{Message: edCmd.Error()}
	}

	if pathErr, ok := errors.AsType[*library.EditPathError](err); ok {
		return &UsageError{
			Message: pathErr.Error(),
			Hint:    pathErr.Hint,
		}
	}

	if dangling, ok := errors.AsType[*library.DanglingLinkError](err); ok {
		return &RuntimeError{Message: dangling.Error(), Err: dangling}
	}

	if exitErr, ok := errors.AsType[*library.EditorExitError](err); ok {
		return &RuntimeError{Message: exitErr.Error(), Err: exitErr}
	}

	return mapLibraryError(err)
}

func writeNewDryRunWithEditor(
	ctx context.Context,
	env *runEnv,
	homeDir, projectRoot string,
	previewRes library.NewResult,
	enable bool,
	editorArgs []string,
) error {
	enableOut, enErr := applySingleEnableForCLI(ctx, homeDir, projectRoot, previewRes.Skill, schema.KindAuthored, enable, true)
	if enErr != nil {
		return handleAuthorMutationError(env, cmdNewName, true, enErr)
	}

	return writeNewOutput(env, previewRes, enableOut, editorArgs)
}
