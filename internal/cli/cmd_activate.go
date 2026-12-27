// File cmd_activate.go implements the "ars enable" and "ars disable" project
// activation commands with -p/--profile support, "-" stdin piping, interactive
// TTY multi-select pickers, budget deltas, portability notes, and --json output.

package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/budget"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	cmdEnableName  = "enable"
	cmdDisableName = "disable"
)

// activateCommand pairs an activation command name with its preflight and
// domain execution functions.
type activateCommand struct {
	name      string
	preflight func(project.ActivateOptions) (*project.ActivateSnapshot, error)
	op        func(context.Context, project.ActivateOptions) (project.ActivateResult, error)
}

// calcActivateBudgetDeltaFn is an unexported hook overridden in package tests
// to verify that quiet non-JSON invocations skip budget calculation.
var calcActivateBudgetDeltaFn = calcActivateBudgetDelta

// activateResolveReq bundles inputs for resolveActivateSkills.
type activateResolveReq struct {
	env         *runEnv
	positionals []string
	profiles    []string
	cmdName     string
	projectRoot string
	homeDir     string
}

// activatePickerReq bundles inputs for building enable/disable TTY picker rows.
type activatePickerReq struct {
	env      *runEnv
	cmdName  string
	homeDir  string
	manifest *schema.Manifest
	cfg      *schema.Config
	lockFile *schema.LockFile
	active   []string
}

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
	return runActivate(
		ctx,
		env,
		parsed,
		activateCommand{
			name:      cmdEnableName,
			preflight: project.PreflightEnableWithSnapshot,
			op:        project.Enable,
		},
	)
}

// runDisable handles "ars disable".
func runDisable(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	return runActivate(
		ctx,
		env,
		parsed,
		activateCommand{
			name:      cmdDisableName,
			preflight: project.PreflightDisableWithSnapshot,
			op:        project.Disable,
		},
	)
}

// runActivate executes shared preflight, stdin/picker resolution, locking,
// domain activation, and output formatting for enable and disable.
func runActivate(
	ctx context.Context,
	env *runEnv,
	parsed *ParsedFlags,
	cmd activateCommand,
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

	skills, emptyNoOp, err := resolveActivateSkills(activateResolveReq{
		env:         env,
		positionals: parsed.Positionals,
		profiles:    profiles,
		cmdName:     cmd.name,
		projectRoot: projectRoot,
		homeDir:     homeDir,
	})
	if err != nil {
		return err
	}

	if emptyNoOp {
		if env.global.JSON {
			return WriteJSON(
				env.stdout,
				NewMutatingEnvelope(cmd.name, env.global.DryRun),
				env.stdoutIsTTY,
			)
		}

		return nil
	}

	opts := project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Skills:      skills,
		Profiles:    profiles,
		DryRun:      env.global.DryRun,
		Now:         time.Now().UTC(),
	}

	// Preflight before creating homeDir or acquiring the library lock.
	snapshot, err := cmd.preflight(opts)
	if err != nil {
		return mapProjectError(err)
	}

	opts.PreflightSnapshot = snapshot

	res, err := executeActivateLocked(
		ctx,
		env,
		cmd,
		opts,
	)
	if err != nil {
		return err
	}

	emitVerboseSymlinkActions(env, res.Actions)
	emitVerboseExcludeSkippedNoGit(env, res.ExcludeSkippedNoGit)

	return writeActivateOutput(env, cmd.name, res)
}

// resolveActivateSkills resolves positional args, "-" stdin piping, or the
// interactive TTY picker for enable/disable. It returns emptyNoOp=true when the
// invocation is a clean no-op (empty stdin or empty picker candidate set).
func resolveActivateSkills(req activateResolveReq) ([]string, bool, error) {
	skills, err := ReadSkillNamesFromStdin(req.env.stdin, req.env.stdinIsTTY, req.positionals)
	if err != nil {
		if errors.Is(err, ErrEmptyStdinSelection) {
			if len(req.profiles) == 0 {
				return nil, true, nil
			}

			return nil, false, nil
		}

		return nil, false, err
	}

	if err := project.ValidateActivateArgs(skills, nil); err != nil {
		return nil, false, mapProjectError(err)
	}

	if len(skills) > 0 || len(req.profiles) > 0 {
		return skills, false, nil
	}

	if !req.env.stdinIsTTY || req.env.global.JSON {
		return nil, false, &UsageError{
			Message: fmt.Sprintf("Non-interactive terminal: re-run 'ars %s <skill...>'", req.cmdName),
			Hint:    "pass skill names, '-p <profile>', or '-' from stdin",
		}
	}

	return pickActivateSkills(req)
}

// pickActivateSkills builds contextual candidate rows and runs the interactive
// TTY multi-select picker for enable or disable.
func pickActivateSkills(req activateResolveReq) ([]string, bool, error) {
	m, err := schema.LoadManifest(filepath.Join(req.projectRoot, project.ManifestFilename))
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	cfg, err := schema.LoadConfig(filepath.Join(req.homeDir, schema.ConfigFilename))
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	lockFile, err := schema.LoadLockFile(filepath.Join(req.homeDir, schema.LockFilename))
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	active := project.ResolveActive(m, cfg).Active

	items, title, empty, err := loadActivatePickerItems(activatePickerReq{
		env:      req.env,
		cmdName:  req.cmdName,
		homeDir:  req.homeDir,
		manifest: m,
		cfg:      cfg,
		lockFile: lockFile,
		active:   active,
	})
	if err != nil || empty {
		return nil, empty, err
	}

	selections, err := runPickerWithScanner(
		req.env.scanner(),
		req.env.stderr,
		items,
		PickerOptions{
			Title:       title,
			MultiSelect: true,
		},
	)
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
func loadActivatePickerItems(req activatePickerReq) ([]PickerItem, string, bool, error) {
	if req.cmdName == cmdEnableName {
		items, empty, err := buildEnablePickerItems(req)

		return items, "Select skills to enable:", empty, err
	}

	if len(req.active) == 0 {
		if !req.env.global.Quiet {
			_, _ = fmt.Fprintln(req.env.stderr, "No active skills to disable.")
		}

		return nil, "", true, nil
	}

	items, err := buildDisablePickerItems(req)
	if err != nil {
		return nil, "", false, err
	}

	return items, "Select skills to disable:", false, nil
}

// buildEnablePickerItems constructs picker rows for inactive library skills
// including state, profile provenance (for muted skills), kind, and token cost.
func buildEnablePickerItems(req activatePickerReq) ([]PickerItem, bool, error) {
	storeSkills, err := project.ListStoreSkills(req.homeDir)
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	if len(storeSkills) == 0 {
		if !req.env.global.Quiet {
			_, _ = fmt.Fprintln(
				req.env.stderr,
				"No skills in library store yet. Run 'ars add <source>' or 'ars new <name>' to get started.",
			)
		}

		return nil, true, nil
	}

	inactive := make([]string, 0, len(storeSkills))
	for _, s := range storeSkills {
		if !slices.Contains(req.active, s) {
			inactive = append(inactive, s)
		}
	}

	if len(inactive) == 0 {
		if !req.env.global.Quiet {
			_, _ = fmt.Fprintln(req.env.stderr, "All installed skills are already enabled.")
		}

		return nil, true, nil
	}

	tokens, err := skillMetadataTokens(req.homeDir, inactive, req.cfg)
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	provBySkill := project.SkillProfileProvenance(req.manifest, req.cfg)
	items := make([]PickerItem, 0, len(inactive))

	for _, name := range inactive {
		badge := "[inactive]"
		if slices.Contains(req.manifest.Disabled, name) {
			badge = formatMutedBadge(provBySkill[name])
		}

		meta := formatSkillKindTokensMeta(req.lockFile, name, tokens[name])
		items = append(items, PickerItem{
			Name:  name,
			Badge: badge,
			Meta:  meta,
		})
	}

	return items, false, nil
}

// buildDisablePickerItems constructs picker rows for currently active skills
// including explicit/profile provenance and metadata token cost.
func buildDisablePickerItems(req activatePickerReq) ([]PickerItem, error) {
	tokens, err := skillMetadataTokens(req.homeDir, req.active, req.cfg)
	if err != nil {
		return nil, &RuntimeError{Message: err.Error(), Err: err}
	}

	provBySkill := project.SkillProfileProvenance(req.manifest, req.cfg)
	items := make([]PickerItem, 0, len(req.active))

	for _, name := range req.active {
		badge := formatActiveBadge(slices.Contains(req.manifest.Enabled, name), provBySkill[name])
		items = append(items, PickerItem{
			Name:  name,
			Badge: badge,
			Meta:  fmt.Sprintf("%d tokens", tokens[name]),
		})
	}

	return items, nil
}

// formatMutedBadge formats a muted skill badge with attached profile provenance.
func formatMutedBadge(profiles []string) string {
	if len(profiles) == 0 {
		return "[muted]"
	}

	return fmt.Sprintf("[muted, profile:%s]", strings.Join(profiles, ","))
}

// formatActiveBadge formats an active skill's provenance badge.
func formatActiveBadge(explicit bool, profiles []string) string {
	if len(profiles) == 0 {
		return "[enabled]"
	}

	prov := "profile:" + strings.Join(profiles, ",")
	if explicit {
		return fmt.Sprintf("[enabled, %s]", prov)
	}

	return fmt.Sprintf("[%s]", prov)
}

// formatSkillKindTokensMeta formats optional lockfile provenance kind and
// metadata token count for picker metadata columns.
func formatSkillKindTokensMeta(lockFile *schema.LockFile, name string, tokens int) string {
	if lockFile != nil {
		if entry, ok := lockFile.Skills[name]; ok && entry.Kind != "" {
			return fmt.Sprintf("%s, %d tokens", entry.Kind, tokens)
		}
	}

	return fmt.Sprintf("%d tokens", tokens)
}

// skillMetadataTokens returns a map of skill name to metadata token count.
func skillMetadataTokens(homeDir string, skills []string, cfg *schema.Config) (map[string]int, error) {
	out := make(map[string]int, len(skills))

	res, err := budget.Calculate(budget.Options{
		HomeDir:     homeDir,
		Skills:      skills,
		TokenBudget: tokenBudgetConfig(cfg),
	})
	if err != nil {
		return nil, fmt.Errorf("calculate metadata tokens: %w", err)
	}

	for _, s := range res.Skills {
		out[s.Name] = s.MetadataTokens
	}

	return out, nil
}

// executeActivateLocked acquires the library lock (unless --dry-run), executes
// cmd.op, and releases the lock cleanly.
func executeActivateLocked(
	ctx context.Context,
	_ *runEnv,
	cmd activateCommand,
	opts project.ActivateOptions,
) (project.ActivateResult, error) {
	res, err := project.RunActivateMutationLocked(
		ctx,
		opts.HomeDir,
		cmd.name,
		opts.DryRun,
		func() (project.ActivateResult, error) {
			return cmd.op(ctx, opts)
		},
	)
	if err != nil {
		return project.ActivateResult{}, mapProjectError(err)
	}

	return res, nil
}

// writeActivateOutput formats JSON or human output for enable/disable and
// returns *FindingsError (exit 3) when partial failures or conflicts occurred.
func writeActivateOutput(env *runEnv, cmdName string, res project.ActivateResult) error {
	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	var deltaRes budget.DeltaResult
	if env.global.JSON || !env.global.Quiet {
		var deltaErr error

		deltaRes, deltaErr = calcActivateBudgetDeltaFn(homeDir, res)
		if deltaErr != nil {
			return &RuntimeError{
				Message: deltaErr.Error(),
				Err:     deltaErr,
			}
		}
	}

	warnings, errMsgs := collectActivateDiagnostics(res, deltaRes)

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

		for _, w := range deltaRes.Warnings {
			_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
		}

		if err := writeActivateHumanSummary(env, cmdName, res, deltaRes); err != nil {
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

// calcActivateBudgetDelta computes the metadata token budget delta for an
// ActivateResult using its resolved token budget configuration.
func calcActivateBudgetDelta(homeDir string, res project.ActivateResult) (budget.DeltaResult, error) {
	return budget.CalculateDelta(homeDir, res.BeforeActive, res.AfterActive, res.TokenBudget, res.Sources)
}

// collectActivateDiagnostics gathers warnings and partial-failure/conflict
// error strings from an ActivateResult.
func collectActivateDiagnostics(res project.ActivateResult, deltaRes budget.DeltaResult) ([]string, []string) {
	warnings := make([]string, 0)
	errMsgs := make([]string, 0)

	if deltaRes.Delta.Exceeded {
		warnings = append(warnings, budget.FormatDelta(deltaRes.Delta))
	}

	warnings = append(warnings, deltaRes.Warnings...)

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
func writeActivateHumanSummary(env *runEnv, cmdName string, res project.ActivateResult, deltaRes budget.DeltaResult) error {
	prefix := ""
	if env.global.DryRun {
		prefix = dryRunPrefix
	}

	parts := formatActivateSummaryParts(cmdName, res)
	if len(parts) > 0 {
		if _, err := fmt.Fprintf(
			env.stdout,
			"%s%s\n",
			prefix,
			strings.Join(parts, "; "),
		); err != nil {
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
		budget.FormatDelta(deltaRes.Delta),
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

// tokenBudgetConfig returns cfg.TokenBudget when cfg is non-nil.
func tokenBudgetConfig(cfg *schema.Config) *schema.TokenBudgetConfig {
	if cfg == nil {
		return nil
	}

	return cfg.TokenBudget
}
