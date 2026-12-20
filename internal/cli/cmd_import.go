// File cmd_import.go implements the "ars import" command and shared interactive
// prompts for Git-tracked move confirmation and conflict resolution.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	flagMove         = "move"
	flagOnConflict   = "on-conflict"
	hintConflictVals = "Valid values: skip, rename, replace."
)

// importCommandSpec returns the commandSpec for "ars import".
func importCommandSpec() commandSpec {
	return commandSpec{
		name:    "import",
		summary: "Import existing local skill directories into the ars library",
		usage:   "ars import <path> [--move] [--enable|-e] [--name <name>] [--skill|-s <name>...] [--all|-a] [--on-conflict skip|rename|replace] [--force|-f]",
		flags: []FlagDef{
			{Long: flagMove, Kind: FlagBool, Usage: "Move in-target skills into store and replace with managed symlinks"},
			{Long: flagEnable, Short: "e", Kind: FlagBool, Usage: "Enable imported skills in the current project"},
			{Long: flagName, Kind: FlagString, Usage: "Override store name (valid for a single skill only)"},
			{Long: flagSkill, Short: "s", Kind: FlagStringSlice, Usage: "Import specific skill(s) from a parent directory (repeatable)"},
			{Long: flagAll, Short: "a", Kind: FlagBool, Usage: "Import all discovered skills in a parent directory"},
			{Long: flagOnConflict, Kind: FlagString, Usage: "Conflict policy when store name exists (skip, rename, replace)"},
			{Long: flagForce, Short: "f", Kind: FlagBool, Usage: "Confirm moving Git-tracked skill directories"},
		},
		run: runImport,
	}
}

// runImport executes "ars import".
func runImport(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if err := validateImportFlags(parsed); err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	workDir, err := resolveWorkDir(env.global)
	if err != nil {
		return err
	}

	opts := library.ImportOptions{
		HomeDir:      homeDir,
		Path:         parsed.Positionals[0],
		NameOverride: parsed.Strings[flagName],
		Cwd:          workDir,
		Skills:       parsed.StringSlices[flagSkill],
		All:          parsed.Bools[flagAll],
		Move:         parsed.Bools[flagMove],
		Enable:       parsed.Bools[flagEnable],
		Yes:          env.global.Yes,
		Force:        parsed.Bools[flagForce],
		DryRun:       env.global.DryRun,
		ProjectRefs:  libraryProjectRefs(),
		ProjectOps:   libraryImportProjectOps(),
		OnConflict:   library.ConflictMode(parsed.Strings[flagOnConflict]),
	}

	if env.stdinIsTTY && !env.global.JSON {
		opts.ConfirmGitTracked = func(tracked []string) error {
			return promptGitTrackedConfirm(env, tracked, "Move")
		}
		opts.ResolveConflict = func(
			skill, suggested string,
			existingKind schema.SkillKind,
			reserved map[string]struct{},
		) (library.ConflictMode, string, error) {
			return promptImportConflict(env, skill, suggested, existingKind, reserved)
		}
	}

	res, err := library.Import(ctx, opts)
	if err != nil {
		return mapImportError(env, err)
	}

	var enableOut enableOutcome

	if opts.Enable && !opts.Move && !opts.SkipProjectUpdate {
		projectRoot, _ := findOptionalProjectRootForCLI(env.global)
		skillNames, skillKinds := importSkillNamesAndKinds(res)

		var enErr error

		enableOut, enErr = applyAddEnableForCLI(ctx, homeDir, projectRoot, true, env.global.DryRun, skillNames, skillKinds)
		if enErr != nil {
			return mapImportError(env, enErr)
		}
	}

	return writeImportOutput(env, res, enableOut)
}

// validateImportFlags checks positional arguments and flag combinations for
// "ars import".
func validateImportFlags(parsed *ParsedFlags) error {
	if len(parsed.Positionals) != 1 {
		return &UsageError{
			Message: fmt.Sprintf("import requires exactly 1 <path> argument (got %d)", len(parsed.Positionals)),
			Hint:    "Usage: ars import <path> [--move] [--enable] [--on-conflict skip|rename|replace]",
		}
	}

	if len(parsed.StringSlices[flagSkill]) > 0 && parsed.Bools[flagAll] {
		return &UsageError{
			Message: "flags --skill (-s) and --all (-a) are mutually exclusive",
			Hint:    "Pass --skill <name> to narrow imports, or --all (or neither) to import all discovered skills.",
		}
	}

	for _, sk := range parsed.StringSlices[flagSkill] {
		if strings.TrimSpace(sk) == "" {
			return &UsageError{
				Message: "--skill cannot be empty",
				Hint:    "Pass a non-empty skill name, relative subpath, or directory name.",
			}
		}
	}

	if mode, ok := parsed.Strings[flagOnConflict]; ok {
		if !library.IsValidConflictMode(mode) {
			return &UsageError{
				Message: fmt.Sprintf("invalid --on-conflict value %q", mode),
				Hint:    hintConflictVals,
			}
		}
	}

	if name, ok := parsed.Strings[flagName]; ok && strings.TrimSpace(name) == "" {
		return &UsageError{
			Message: "--name cannot be empty",
			Hint:    "Pass a valid kebab-case skill name or omit --name.",
		}
	}

	return nil
}

// promptGitTrackedConfirm displays a single combined Git-tracking warning on
// stderr and prompts once for confirmation.
func promptGitTrackedConfirm(env *runEnv, tracked []string, verb string) error {
	_, _ = fmt.Fprintf(
		env.stderr,
		"Warning: %d skill path(s) are tracked by Git:\n",
		len(tracked),
	)

	for _, p := range tracked {
		_, _ = fmt.Fprintf(env.stderr, "  - %s\n", p)
	}

	_, _ = fmt.Fprintf(
		env.stderr,
		"%s will show up as deletions in Git and teammates without ars will lose those skills.\n",
		verb,
	)

	return confirmPrompt(env, verb+" these Git-tracked skill(s) into ~/.ars?")
}

// promptImportConflict asks the user in an interactive TTY how to resolve a
// store name collision with different content.
func promptImportConflict(
	env *runEnv,
	skill, suggested string,
	existingKind schema.SkillKind,
	reserved map[string]struct{},
) (library.ConflictMode, string, error) {
	scanner := env.scanner()

	for {
		_, _ = fmt.Fprintf(
			env.stderr,
			"Skill %q already exists in store (%s) with different content.\n",
			skill,
			existingKind,
		)
		_, _ = fmt.Fprintf(
			env.stderr,
			"Choose [s]kip, [r]ename (%s), [R]eplace, or [q]uit [s]: ",
			suggested,
		)

		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return "", "", &RuntimeError{Message: fmt.Sprintf("read conflict choice: %v", err), Err: err}
			}

			_, _ = fmt.Fprintln(env.stderr, "Aborted.")

			return "", "", &AbortError{}
		}

		choice := strings.TrimSpace(scanner.Text())
		switch choice {
		case "", "s", "S", "skip":
			return library.ConflictSkip, "", nil
		case "r", "rename":
			chosen, err := promptImportRenameValue(env, suggested, reserved)
			if err != nil {
				return "", "", err
			}

			return library.ConflictRename, chosen, nil
		case "R", "replace":
			return library.ConflictReplace, "", nil
		case "q", "Q", "quit":
			_, _ = fmt.Fprintln(env.stderr, "Aborted.")

			return "", "", &AbortError{}
		default:
			_, _ = fmt.Fprintf(env.stderr, "Invalid choice %q. Enter s, r, R, or q.\n", choice)
		}
	}
}

// promptImportRenameValue lets the user accept the suggested suffix or type an
// alternate valid unused skill name.
func promptImportRenameValue(
	env *runEnv,
	suggested string,
	reserved map[string]struct{},
) (string, error) {
	scanner := env.scanner()

	for {
		_, _ = fmt.Fprintf(env.stderr, "Enter new skill name [%s]: ", suggested)

		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return "", &RuntimeError{Message: fmt.Sprintf("read rename input: %v", err), Err: err}
			}

			_, _ = fmt.Fprintln(env.stderr, "Aborted.")

			return "", &AbortError{}
		}

		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			return suggested, nil
		}

		if err := naming.ValidateSkillName(line); err != nil {
			_, _ = fmt.Fprintf(env.stderr, "Invalid skill name %q: %v\n", line, err)

			continue
		}

		if _, used := reserved[line]; used {
			_, _ = fmt.Fprintf(env.stderr, "Skill name %q is already in use; choose another name.\n", line)

			continue
		}

		return line, nil
	}
}

// mapImportError maps library.Import errors to CLI exit codes and envelopes.
func mapImportError(env *runEnv, err error) error {
	if _, ok := errors.AsType[*AbortError](err); ok {
		return err
	}

	if _, ok := errors.AsType[*library.LockDriftError](err); ok {
		return handleLibraryMutationError(env, "import", env.global.DryRun, err)
	}

	if moveErr, ok := errors.AsType[*library.ImportMoveOutsideTargetError](err); ok {
		return &UsageError{
			Message: moveErr.Error(),
			Hint:    "Omit --move to copy into the store, or use 'ars link <path>' to link an external skill directory.",
		}
	}

	if gtErr, ok := errors.AsType[*library.GitTrackedConfirmError](err); ok {
		return &UsageError{
			Message: fmt.Sprintf("Non-interactive terminal: re-run '%s'", gtErr.CommandHint),
			Hint:    fmt.Sprintf("Tracked path(s): %s (or pass --force).", strings.Join(gtErr.TrackedPaths, ", ")),
		}
	}

	if _, ok := errors.AsType[*library.InvalidConflictModeError](err); ok {
		return &UsageError{Message: err.Error(), Hint: hintConflictVals}
	}

	if mapped := mapImportUsageError(err); mapped != nil {
		return mapped
	}

	return mapLibraryError(err)
}

// mapImportUsageError maps library discovery, selector, and naming errors to
// *UsageError (exit 2), returning nil for non-usage errors.
func mapImportUsageError(err error) error {
	if _, ok := errors.AsType[*library.NoSkillsFoundError](err); ok {
		return &UsageError{
			Message: err.Error(),
			Hint:    "Pass a skill directory containing SKILL.md or a parent directory of skills.",
		}
	}

	if _, ok := errors.AsType[*library.NameOverrideMultipleError](err); ok {
		return &UsageError{
			Message: err.Error(),
			Hint:    "Use --skill <name> to select a single skill when passing --name.",
		}
	}

	if _, ok := errors.AsType[*library.DuplicateStoreNameError](err); ok {
		return &UsageError{
			Message: err.Error(),
			Hint:    "Import colliding skills individually using --skill <relpath> --name <alt>.",
		}
	}

	if _, ok := errors.AsType[*library.SkillSelectorError](err); ok {
		return &UsageError{Message: err.Error()}
	}

	if _, ok := errors.AsType[*library.SelectorFlagConflictError](err); ok {
		return &UsageError{Message: err.Error()}
	}

	if _, ok := errors.AsType[*library.ImportPathError](err); ok {
		return &UsageError{
			Message: err.Error(),
			Hint:    "Pass an existing skill directory or parent directory of skills.",
		}
	}

	return nil
}

// writeImportOutput renders JSON or human-readable output for "ars import".
func writeImportOutput(env *runEnv, res library.ImportResult, enableOut enableOutcome) error {
	emitVerboseLibraryActions(env, res.Actions, res.DryRun)
	emitVerboseSymlinkActions(env, toProjectSymlinkActions(res.SymlinkActions))
	emitVerboseExcludeSkippedNoGit(env, res.ExcludeSkippedNoGit)

	errMsgs := collectImportErrors(res)
	hasFindings := res.SkippedCount > 0 || len(errMsgs) > 0

	if env.global.JSON {
		envelope := NewMutatingEnvelope("import", res.DryRun)
		envelope.Actions = append(toLibraryActionItems(res.Actions), toActionItems(toProjectSymlinkActions(res.SymlinkActions))...)
		envelope.Warnings = append(envelope.Warnings, res.Warnings...)

		if enableOut.OutsideProjectHint != "" {
			envelope.Warnings = append(envelope.Warnings, enableOut.OutsideProjectHint)
		}

		if enableOut.Result != nil {
			for _, note := range enableOut.Result.PortabilityNotes {
				envelope.Warnings = append(
					envelope.Warnings,
					fmt.Sprintf(
						"Note: '%s' is %s (no remote source); teammates cannot install it via 'ars sync --fetch'.",
						note.Skill,
						note.Kind,
					),
				)
			}
		}

		envelope.Errors = errMsgs

		if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
			return err
		}

		if hasFindings {
			return &FindingsError{}
		}

		return nil
	}

	emitWorktreeWarning(env, res.WorktreeWarning)

	if !env.global.Quiet {
		if err := writeImportHumanSummary(env, res, enableOut); err != nil {
			return err
		}
	}

	for _, msg := range errMsgs {
		_, _ = fmt.Fprintf(env.stderr, "error: %s\n", msg)
	}

	if hasFindings {
		return &FindingsError{}
	}

	return nil
}

// collectImportErrors builds the error list from unmanaged conflicts and
// library errors on an ImportResult.
func collectImportErrors(res library.ImportResult) []string {
	errMsgs := make([]string, 0, len(res.Errors)+len(res.Conflicts))
	errMsgs = append(errMsgs, res.Errors...)

	for _, c := range res.Conflicts {
		errMsgs = append(
			errMsgs,
			fmt.Sprintf("unmanaged %s at %s/%s: %s", c.EntryKind, c.Target, c.Skill, c.Hint),
		)
	}

	return errMsgs
}

// writeImportHumanSummary writes human-readable per-skill import results and
// warnings.
func writeImportHumanSummary(env *runEnv, res library.ImportResult, enableOut enableOutcome) error {
	prefix := ""
	if res.DryRun {
		prefix = dryRunPrefix
	}

	for _, s := range res.Skills {
		line := formatImportSkillLine(prefix, s)
		if _, err := fmt.Fprintln(env.stdout, line); err != nil {
			return fmt.Errorf("write import output: %w", err)
		}
	}

	for _, w := range res.Warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	if enableOut.OutsideProjectHint != "" {
		if _, err := fmt.Fprintf(env.stdout, "Hint: %s\n", enableOut.OutsideProjectHint); err != nil {
			return fmt.Errorf("write outside-project hint: %w", err)
		}
	}

	if enableOut.Result != nil {
		for _, note := range enableOut.Result.PortabilityNotes {
			_, _ = fmt.Fprintf(
				env.stderr,
				"Note: '%s' is %s (no remote source); teammates cannot install it via 'ars sync --fetch'.\n",
				note.Skill,
				note.Kind,
			)
		}
	}

	return nil
}

// formatImportSkillLine formats one human-readable status line for an imported
// or skipped skill.
func formatImportSkillLine(prefix string, s library.ImportSkillResult) string {
	switch s.Status {
	case library.ImportStatusDeduplicated:
		return fmt.Sprintf("%sDeduplicated %s (identical content already in store)", prefix, s.Skill)
	case library.ImportStatusRenamed:
		return fmt.Sprintf("%sImported %s (renamed from %s)", prefix, s.Skill, s.OriginalName)
	case library.ImportStatusReplaced:
		extra := ""
		if len(s.AffectedProjects) > 0 {
			extra = fmt.Sprintf(", affects %d registered project(s)", len(s.AffectedProjects))
		}

		return fmt.Sprintf("%sReplaced %s (backup: %s%s)", prefix, s.Skill, s.BackupTimestamp, extra)
	case library.ImportStatusSkipped:
		return fmt.Sprintf("%sSkipped %s (conflict)", prefix, s.Skill)
	case library.ImportStatusImported:
		return fmt.Sprintf("%sImported %s", prefix, s.Skill)
	default:
		return fmt.Sprintf("%sImported %s", prefix, s.Skill)
	}
}

func libraryImportProjectOps() library.ImportProjectOps {
	return library.ImportProjectOps{
		FindProjectRoot:           project.FindProjectRoot,
		IsNotInProject:            func(err error) bool { return errors.Is(err, project.ErrNotInProject) },
		ResolveContainedTargetDir: project.ResolveContainedTargetDir,
		ActivateImportedSkills: func(
			ctx context.Context,
			projectRoot, manifestPath, homeDir string,
			manifest *schema.Manifest,
			cfg *schema.Config,
			lf *schema.LockFile,
			skills []string,
			now time.Time,
		) (library.MoveActivationResult, error) {
			projRes, err := project.ActivateImportedSkills(ctx, projectRoot, manifestPath, homeDir, manifest, cfg, lf, skills, now)
			if err != nil {
				return library.MoveActivationResult{}, err
			}

			actions := make([]library.MoveSymlinkAction, len(projRes.SymlinkActions))
			for i, a := range projRes.SymlinkActions {
				actions[i] = library.MoveSymlinkAction{Kind: a.Kind, Target: a.Target, Skill: a.Skill, LinkPath: a.LinkPath, Detail: a.Detail}
			}

			conflicts := make([]library.MoveSymlinkConflict, len(projRes.Conflicts))
			for i, c := range projRes.Conflicts {
				conflicts[i] = library.MoveSymlinkConflict{Target: c.Target, Skill: c.Skill, LinkPath: c.LinkPath, EntryKind: c.EntryKind, Hint: c.Hint}
			}

			return library.MoveActivationResult{
				SymlinkActions:      actions,
				Conflicts:           conflicts,
				WorktreeWarning:     projRes.WorktreeWarning,
				ExcludeSkippedNoGit: projRes.ExcludeSkippedNoGit,
			}, nil
		},
	}
}

func toProjectSymlinkActions(in []library.MoveSymlinkAction) []project.SymlinkAction {
	out := make([]project.SymlinkAction, len(in))
	for i, a := range in {
		out[i] = project.SymlinkAction{Kind: a.Kind, Target: a.Target, Skill: a.Skill, LinkPath: a.LinkPath, Detail: a.Detail}
	}

	return out
}

func importSkillNamesAndKinds(res library.ImportResult) ([]string, map[string]schema.SkillKind) {
	names := make([]string, 0, len(res.Skills))
	kinds := make(map[string]schema.SkillKind, len(res.Skills))

	for _, s := range res.Skills {
		if s.Status == library.ImportStatusSkipped {
			continue
		}

		names = append(names, s.Skill)
		kinds[s.Skill] = s.Kind
	}

	return names, kinds
}
