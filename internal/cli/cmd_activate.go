// File cmd_activate.go implements the "ars enable" and "ars disable" project
// activation commands with -p/--profile support, "-" stdin piping, interactive
// TTY multi-select pickers, budget deltas, portability notes, and --json output.

package cli

import (
	"ars/internal/budget"
	"ars/internal/fsx"
	"ars/internal/project"
	"ars/internal/schema"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	cmdEnableName  = "enable"
	cmdDisableName = "disable"
)

// enableCommandSpec returns the commandSpec for "ars enable".
func enableCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdEnableName,
		summary: "Enable skills or attach profiles in the current project",
		usage:   "ars enable [skill...] [-p <profile>...]",
		flags: []FlagDef{
			{
				Long:  flagProfile,
				Short: "p",
				Kind:  FlagStringSlice,
				Usage: "Attach a named profile to the project (repeatable)",
			},
		},
		run: runEnable,
	}
}

// disableCommandSpec returns the commandSpec for "ars disable".
func disableCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdDisableName,
		summary: "Disable skills or detach profiles in the current project",
		usage:   "ars disable [skill...] [-p <profile>...]",
		flags: []FlagDef{
			{
				Long:  flagProfile,
				Short: "p",
				Kind:  FlagStringSlice,
				Usage: "Detach a named profile from the project (repeatable)",
			},
		},
		run: runDisable,
	}
}

// runEnable handles "ars enable".
func runEnable(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	return runActivate(ctx, env, parsed, cmdEnableName, project.Enable)
}

// runDisable handles "ars disable".
func runDisable(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	return runActivate(ctx, env, parsed, cmdDisableName, project.Disable)
}

// runActivate executes shared preflight, stdin/picker resolution, locking,
// domain activation, and output formatting for enable and disable.
func runActivate(
	ctx context.Context,
	env *runEnv,
	parsed *ParsedFlags,
	cmdName string,
	op func(context.Context, project.ActivateOptions) (project.ActivateResult, error),
) error {
	projectRoot, err := findProjectRootForCLI(env.global)
	if err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	profiles := parsed.StringSlices[flagProfile]
	if err := project.ValidateActivateArgs(nil, profiles); err != nil {
		return mapProjectError(err)
	}

	skills, emptyNoOp, err := resolveActivateSkills(env, parsed.Positionals, profiles, cmdName, projectRoot, homeDir)
	if err != nil {
		return err
	}

	if emptyNoOp {
		if env.global.JSON {
			return WriteJSON(env.stdout, NewMutatingEnvelope(cmdName, env.global.DryRun), env.stdoutIsTTY)
		}

		return nil
	}

	res, err := executeActivateLocked(ctx, env, cmdName, project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Skills:      skills,
		Profiles:    profiles,
		DryRun:      env.global.DryRun,
		Now:         time.Now().UTC(),
	}, op)
	if err != nil {
		return err
	}

	emitVerboseSymlinkActions(env, res.Actions)
	emitVerboseExcludeSkippedNoGit(env, res.ExcludeSkippedNoGit)

	return writeActivateOutput(env, cmdName, res)
}

// resolveActivateSkills resolves positional args, "-" stdin piping, or the
// interactive TTY picker for enable/disable. It returns emptyNoOp=true when the
// invocation is a clean no-op (empty stdin or empty picker candidate set).
func resolveActivateSkills(
	env *runEnv,
	positionals, profiles []string,
	cmdName, projectRoot, homeDir string,
) ([]string, bool, error) {
	skills, err := ReadSkillNamesFromStdin(env.stdin, env.stdinIsTTY, positionals)
	if err != nil {
		if errors.Is(err, ErrEmptyStdinSelection) {
			if len(profiles) == 0 {
				return nil, true, nil
			}

			return nil, false, nil
		}

		return nil, false, err
	}

	if err := project.ValidateActivateArgs(skills, nil); err != nil {
		return nil, false, mapProjectError(err)
	}

	if len(skills) > 0 || len(profiles) > 0 {
		return skills, false, nil
	}

	if !env.stdinIsTTY || env.global.JSON {
		return nil, false, &UsageError{
			Message: fmt.Sprintf("Non-interactive terminal: re-run 'ars %s <skill...>'", cmdName),
			Hint:    "pass skill names, '-p <profile>', or '-' from stdin",
		}
	}

	picked, empty, err := pickActivateSkills(env, cmdName, projectRoot, homeDir)
	if err != nil {
		return nil, false, err
	}

	return picked, empty, nil
}

// pickActivateSkills builds contextual candidate rows and runs the interactive
// TTY multi-select picker for enable or disable.
func pickActivateSkills(env *runEnv, cmdName, projectRoot, homeDir string) ([]string, bool, error) {
	m, err := schema.LoadManifest(filepath.Join(projectRoot, project.ManifestFilename))
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	cfg, err := schema.LoadConfig(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	lockFile, err := schema.LoadLockFile(filepath.Join(homeDir, "lock.json"))
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	active := project.ResolveActive(m, cfg).Active

	items, title, empty, err := loadActivatePickerItems(env, cmdName, homeDir, m, cfg, lockFile, active)
	if err != nil || empty {
		return nil, empty, err
	}

	selections, err := RunPicker(env.stdin, env.stderr, items, PickerOptions{
		Title:       title,
		MultiSelect: true,
	})
	if err != nil {
		return nil, false, err
	}

	chosen := make([]string, 0, len(selections))
	for _, sel := range selections {
		chosen = append(chosen, sel.ChosenName)
	}

	return chosen, false, nil
}

// loadActivatePickerItems builds picker candidates and title for enable or disable.
func loadActivatePickerItems(
	env *runEnv,
	cmdName, homeDir string,
	m *schema.Manifest,
	cfg *schema.Config,
	lockFile *schema.LockFile,
	active []string,
) ([]PickerItem, string, bool, error) {
	if cmdName == cmdEnableName {
		items, empty, err := buildEnablePickerItems(env, homeDir, m, cfg, lockFile, active)

		return items, "Select skills to enable:", empty, err
	}

	if len(active) == 0 {
		if !env.global.Quiet {
			_, _ = fmt.Fprintln(env.stderr, "No active skills to disable.")
		}

		return nil, "", true, nil
	}

	items, err := buildDisablePickerItems(homeDir, m, cfg, active)

	return items, "Select skills to disable:", false, err
}

// buildEnablePickerItems constructs picker rows for inactive library skills.
func buildEnablePickerItems(
	env *runEnv,
	homeDir string,
	m *schema.Manifest,
	cfg *schema.Config,
	lockFile *schema.LockFile,
	active []string,
) ([]PickerItem, bool, error) {
	storeSkills, err := project.ListStoreSkills(homeDir)
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	if len(storeSkills) == 0 {
		if !env.global.Quiet {
			_, _ = fmt.Fprintln(
				env.stderr,
				"No skills in library store yet. Run 'ars add <source>' or 'ars new <name>' to get started.",
			)
		}

		return nil, true, nil
	}

	inactive := make([]string, 0, len(storeSkills))
	for _, s := range storeSkills {
		if !slices.Contains(active, s) {
			inactive = append(inactive, s)
		}
	}

	if len(inactive) == 0 {
		if !env.global.Quiet {
			_, _ = fmt.Fprintln(env.stderr, "All installed skills are already enabled.")
		}

		return nil, true, nil
	}

	tokens := skillMetadataTokens(homeDir, inactive, cfg)
	items := make([]PickerItem, 0, len(inactive))

	for _, name := range inactive {
		badge := "[inactive]"
		if slices.Contains(m.Disabled, name) {
			badge = "[muted]"
		}

		kind := "local"

		if lockFile != nil {
			if entry, ok := lockFile.Skills[name]; ok && entry.Kind != "" {
				kind = string(entry.Kind)
			}
		}

		items = append(items, PickerItem{
			Name:  name,
			Badge: badge,
			Meta:  fmt.Sprintf("%s, %d tokens", kind, tokens[name]),
		})
	}

	return items, false, nil
}

// buildDisablePickerItems constructs picker rows for currently active skills.
func buildDisablePickerItems(
	homeDir string,
	m *schema.Manifest,
	cfg *schema.Config,
	active []string,
) ([]PickerItem, error) {
	tokens := skillMetadataTokens(homeDir, active, cfg)
	items := make([]PickerItem, 0, len(active))

	for _, name := range active {
		badge := "[enabled]"
		if !slices.Contains(m.Enabled, name) {
			badge = "[profile]"
		}

		items = append(items, PickerItem{
			Name:  name,
			Badge: badge,
			Meta:  fmt.Sprintf("%d tokens", tokens[name]),
		})
	}

	return items, nil
}

// skillMetadataTokens returns a map of skill name to metadata token count.
func skillMetadataTokens(homeDir string, skills []string, cfg *schema.Config) map[string]int {
	out := make(map[string]int, len(skills))

	res, err := budget.Calculate(budget.Options{
		HomeDir: homeDir,
		Skills:  skills,
		Config:  cfg,
	})
	if err != nil {
		return out
	}

	for _, s := range res.Skills {
		out[s.Name] = s.MetadataTokens
	}

	return out
}

// executeActivateLocked acquires the library lock (unless --dry-run), executes
// op, and releases the lock cleanly.
func executeActivateLocked(
	ctx context.Context,
	env *runEnv,
	cmdName string,
	opts project.ActivateOptions,
	op func(context.Context, project.ActivateOptions) (project.ActivateResult, error),
) (res project.ActivateResult, retErr error) {
	var lock *fsx.Lock

	if !opts.DryRun {
		var err error

		lock, err = acquireConfigLock(ctx, opts.HomeDir, cmdName)
		if err != nil {
			return project.ActivateResult{}, err
		}

		defer func() {
			if lock != nil {
				releaseConfigLock(env, lock, &retErr)
			}
		}()
	}

	res, err := op(ctx, opts)
	if err != nil {
		return project.ActivateResult{}, mapProjectError(err)
	}

	if lock != nil {
		unlockErr := lock.Unlock()
		lock = nil

		if unlockErr != nil {
			return project.ActivateResult{}, &RuntimeError{Message: unlockErr.Error(), Err: unlockErr}
		}
	}

	return res, nil
}

// writeActivateOutput formats JSON or human output for enable/disable and
// returns *FindingsError (exit 3) when partial failures or conflicts occurred.
func writeActivateOutput(env *runEnv, cmdName string, res project.ActivateResult) error {
	warnings, errMsgs := collectActivateDiagnostics(res)

	if env.global.JSON {
		envelope := NewMutatingEnvelope(cmdName, env.global.DryRun)
		envelope.Actions = toActionItems(res.Actions)
		envelope.Warnings = warnings
		envelope.Errors = errMsgs

		if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
			return err
		}

		if len(errMsgs) > 0 {
			return &FindingsError{}
		}

		return nil
	}

	emitWorktreeWarning(env, res.WorktreeWarning)

	if !env.global.Quiet {
		emitPortabilityNotes(env, res.PortabilityNotes)

		if err := writeActivateHumanSummary(env, cmdName, res); err != nil {
			return err
		}
	}

	for _, msg := range errMsgs {
		_, _ = fmt.Fprintf(env.stderr, "error: %s\n", msg)
	}

	if len(errMsgs) > 0 {
		return &FindingsError{}
	}

	return nil
}

// collectActivateDiagnostics gathers warnings and partial-failure/conflict
// error strings from an ActivateResult.
func collectActivateDiagnostics(res project.ActivateResult) ([]string, []string) {
	warnings := make([]string, 0)
	errMsgs := make([]string, 0)

	if res.BudgetDelta.Exceeded {
		warnings = append(warnings, project.FormatBudgetDelta(res.BudgetDelta))
	}

	if len(res.MutedFromAttached) > 0 {
		warnings = append(
			warnings,
			"persisting disabled mute(s): "+strings.Join(res.MutedFromAttached, ", "),
		)
	}

	for _, note := range res.PortabilityNotes {
		warnings = append(warnings, formatPortabilityNote(note))
	}

	for _, u := range res.UnknownItems {
		msg := fmt.Sprintf("unknown %s %q", u.Kind, u.Name)
		if len(u.Suggestions) > 0 {
			msg += fmt.Sprintf(" (Did you mean: %s?)", strings.Join(u.Suggestions, ", "))
		}

		if u.Hint != "" {
			msg += "; " + u.Hint
		}

		errMsgs = append(errMsgs, msg)
	}

	for _, c := range res.Conflicts {
		errMsgs = append(
			errMsgs,
			fmt.Sprintf(
				"unmanaged %s at %s/%s: %s",
				c.EntryKind,
				c.Target,
				c.Skill,
				c.Hint,
			),
		)
	}

	for _, skill := range res.MissingStore {
		if src, ok := res.MissingStoreSources[skill]; ok && src != "" {
			errMsgs = append(
				errMsgs,
				fmt.Sprintf(
					"skill %q is not installed in store; run 'ars sync --fetch' (or 'ars add %s')",
					skill,
					src,
				),
			)
		} else {
			errMsgs = append(
				errMsgs,
				fmt.Sprintf("skill %q is not installed in store; run 'ars add <source>'", skill),
			)
		}
	}

	return warnings, errMsgs
}

// emitPortabilityNotes prints non-portable skill notes to stderr.
func emitPortabilityNotes(env *runEnv, notes []project.PortabilityNote) {
	for _, note := range notes {
		_, _ = fmt.Fprintln(env.stderr, formatPortabilityNote(note))
	}
}

// formatPortabilityNote renders the exact portability notice for a non-remote skill.
func formatPortabilityNote(note project.PortabilityNote) string {
	return fmt.Sprintf(
		"Note: '%s' is %s (no remote source); teammates cannot install it via 'ars sync --fetch'.",
		note.Skill,
		note.Kind,
	)
}

// writeActivateHumanSummary prints the activation summary, any persisting
// mutes, and the metadata budget delta line to stdout.
func writeActivateHumanSummary(env *runEnv, cmdName string, res project.ActivateResult) error {
	prefix := ""
	if env.global.DryRun {
		prefix = dryRunPrefix
	}

	parts := formatActivateSummaryParts(cmdName, res)
	if len(parts) > 0 {
		if _, err := fmt.Fprintf(env.stdout, "%s%s\n", prefix, strings.Join(parts, "; ")); err != nil {
			return fmt.Errorf("write activate summary: %w", err)
		}
	}

	if len(res.MutedFromAttached) > 0 {
		if _, err := fmt.Fprintf(
			env.stdout,
			"%sMuted by disabled: %s\n",
			prefix,
			strings.Join(res.MutedFromAttached, ", "),
		); err != nil {
			return fmt.Errorf("write muted list: %w", err)
		}
	}

	if _, err := fmt.Fprintf(
		env.stdout,
		"%s%s\n",
		prefix,
		project.FormatBudgetDelta(res.BudgetDelta),
	); err != nil {
		return fmt.Errorf("write budget delta: %w", err)
	}

	return nil
}

// formatActivateSummaryParts constructs human-readable phrases for changed
// profiles and skills.
func formatActivateSummaryParts(cmdName string, res project.ActivateResult) []string {
	parts := make([]string, 0, 2)

	if cmdName == cmdEnableName {
		if len(res.AttachedProfiles) > 0 {
			parts = append(parts, "Attached profile(s): "+strings.Join(res.AttachedProfiles, ", "))
		}

		if len(res.EnabledSkills) > 0 {
			parts = append(parts, "Enabled skill(s): "+strings.Join(res.EnabledSkills, ", "))
		}

		return parts
	}

	if len(res.DetachedProfiles) > 0 {
		parts = append(parts, "Detached profile(s): "+strings.Join(res.DetachedProfiles, ", "))
	}

	if len(res.DisabledSkills) > 0 {
		parts = append(parts, "Disabled skill(s): "+strings.Join(res.DisabledSkills, ", "))
	}

	return parts
}
