// File cmd_profile.go implements the "ars profile" (alias "profiles") command
// with list, show, create, add, rm/remove, and delete subcommands.

package cli

import (
	"ars/internal/fsx"
	"ars/internal/naming"
	"ars/internal/project"
	"ars/internal/schema"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
)

const (
	profileSubList   = "list"
	profileSubShow   = "show"
	profileSubCreate = "create"
	profileSubAdd    = "add"
	profileSubRm     = "rm"
	profileSubRemove = "remove"
	profileSubDelete = "delete"

	flagFromProject = "from-project"
)

var profileSubcommands = []string{
	profileSubList,
	profileSubShow,
	profileSubCreate,
	profileSubAdd,
	profileSubRm,
	profileSubRemove,
	profileSubDelete,
}

// ProfileListOutput is the JSON response payload for "ars profile [list] --json".
type ProfileListOutput struct {
	Profiles []project.ProfileSummary `json:"profiles"`
}

// profileCommandSpec returns the commandSpec for "ars profile".
func profileCommandSpec() commandSpec {
	return commandSpec{
		name:    "profile",
		aliases: []string{"profiles"},
		summary: "Manage named skill profiles",
		usage:   "ars profile [list|show <p>|create <p> [skill...] [--from-project]|add <p> [skill...]|rm <p> [skill...]|delete <p> [--force]]",
		flags: []FlagDef{
			{
				Long:  flagFromProject,
				Kind:  FlagBool,
				Usage: "Snapshot the current project's active skills into the new profile (create only)",
			},
			{
				Long:  flagForce,
				Short: "f",
				Kind:  FlagBool,
				Usage: "Delete a profile even when referenced by registered projects (delete only)",
			},
		},
		run: runProfile,
	}
}

// runProfile dispatches "ars profile" subcommands, defaulting to "list".
func runProfile(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	sub := profileSubList
	args := parsed.Positionals

	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}

	if err := validateProfileSubcommandFlags(sub, parsed); err != nil {
		return err
	}

	switch sub {
	case profileSubList:
		return runProfileList(env, args)
	case profileSubShow:
		return runProfileShow(env, args)
	case profileSubCreate:
		return runProfileCreate(ctx, env, parsed, args)
	case profileSubAdd:
		return runProfileAdd(ctx, env, args)
	case profileSubRm, profileSubRemove:
		return runProfileRm(ctx, env, args)
	case profileSubDelete:
		return runProfileDelete(ctx, env, parsed, args)
	default:
		return &UsageError{
			Message:     fmt.Sprintf("unknown profile subcommand %q", sub),
			Suggestions: naming.Suggest(sub, profileSubcommands, 3),
			Hint:        "valid subcommands: list, show, create, add, rm, delete",
		}
	}
}

// validateProfileSubcommandFlags rejects subcommand-specific flags when used
// with an incompatible subcommand.
func validateProfileSubcommandFlags(sub string, parsed *ParsedFlags) error {
	if parsed.Bools[flagFromProject] && sub != profileSubCreate {
		return &UsageError{
			Message: fmt.Sprintf("--%s is only valid with 'ars profile create'", flagFromProject),
		}
	}

	if parsed.Bools[flagForce] && sub != profileSubDelete {
		return &UsageError{
			Message: fmt.Sprintf("--%s is only valid with 'ars profile delete'", flagForce),
		}
	}

	return nil
}

// runProfileList lists all configured profiles in config.json.
func runProfileList(env *runEnv, args []string) error {
	if len(args) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("profile list does not accept positional arguments (got %q)", args[0]),
			Hint:    "usage: ars profile [list]",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	items, err := project.ListProfiles(homeDir)
	if err != nil {
		return mapProjectError(err)
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, ProfileListOutput{Profiles: items}, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	return writeProfileListHuman(env, items)
}

// writeProfileListHuman renders configured profiles in aligned columns.
func writeProfileListHuman(env *runEnv, items []project.ProfileSummary) error {
	if len(items) == 0 {
		if _, err := fmt.Fprintln(env.stdout, "No profiles configured."); err != nil {
			return fmt.Errorf("write profile list: %w", err)
		}

		return nil
	}

	tw := tabwriter.NewWriter(env.stdout, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "PROFILE\tCOUNT\tSKILLS"); err != nil {
		return fmt.Errorf("write profile header: %w", err)
	}

	for _, item := range items {
		skillsStr := "(empty)"
		if len(item.Skills) > 0 {
			skillsStr = strings.Join(item.Skills, ", ")
		}

		if _, err := fmt.Fprintf(tw, "%s\t%d\t%s\n", item.Name, len(item.Skills), skillsStr); err != nil {
			return fmt.Errorf("write profile row: %w", err)
		}
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush profile table: %w", err)
	}

	return nil
}

// runProfileShow displays detailed member status, metadata tokens, and
// referencing registered projects for a single profile.
func runProfileShow(env *runEnv, args []string) error {
	if len(args) != 1 {
		return &UsageError{
			Message: "profile show requires exactly one profile name",
			Hint:    "usage: ars profile show <profile>",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	res, err := project.ShowProfile(homeDir, args[0])
	if err != nil {
		return mapProjectError(err)
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, res, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	return writeProfileShowHuman(env, res)
}

// writeProfileShowHuman renders human-readable details for "ars profile show".
func writeProfileShowHuman(env *runEnv, res project.ProfileShowResult) error {
	if _, err := fmt.Fprintf(
		env.stdout,
		"Profile: %s (%d skill(s), %d metadata tokens)\n",
		res.Name,
		len(res.Skills),
		res.TotalMetadataTokens,
	); err != nil {
		return fmt.Errorf("write profile show header: %w", err)
	}

	for _, s := range res.Skills {
		status := "installed"
		if !s.Installed {
			status = "not installed"
		}

		if _, err := fmt.Fprintf(env.stdout, "  %-24s %-14s %d tokens\n", s.Name, status, s.MetadataTokens); err != nil {
			return fmt.Errorf("write profile skill row: %w", err)
		}
	}

	if len(res.Projects) == 0 {
		if _, err := fmt.Fprintln(env.stdout, "Projects: (none)"); err != nil {
			return fmt.Errorf("write profile projects: %w", err)
		}

		return nil
	}

	if _, err := fmt.Fprintln(env.stdout, "Projects:"); err != nil {
		return fmt.Errorf("write profile projects header: %w", err)
	}

	for _, p := range res.Projects {
		if _, err := fmt.Fprintf(env.stdout, "  %s\n", p); err != nil {
			return fmt.Errorf("write profile project row: %w", err)
		}
	}

	return nil
}

// runProfileCreate handles "ars profile create <profile> [skill...] [--from-project]".
func runProfileCreate(ctx context.Context, env *runEnv, parsed *ParsedFlags, args []string) error {
	if len(args) == 0 {
		return &UsageError{
			Message: "profile create requires a profile name",
			Hint:    "usage: ars profile create <profile> [skill...] [--from-project]",
		}
	}

	name := args[0]
	skills := args[1:]
	fromProject := parsed.Bools[flagFromProject]

	if fromProject && len(skills) > 0 {
		return &UsageError{
			Message: "cannot combine --from-project with explicit skill arguments",
			Hint:    "pass either --from-project or [skill...], not both",
		}
	}

	if err := project.ValidateActivateArgs(skills, []string{name}); err != nil {
		return mapProjectError(err)
	}

	var projectRoot string

	if fromProject {
		var err error

		projectRoot, err = findProjectRootForCLI(env.global)
		if err != nil {
			return err
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	res, err := executeProfileMutationLocked(ctx, env, homeDir, "profile create", func() (project.ProfileMutationResult, error) {
		return project.CreateProfile(project.CreateProfileOptions{
			HomeDir:     homeDir,
			Name:        name,
			Skills:      skills,
			FromProject: fromProject,
			ProjectRoot: projectRoot,
			DryRun:      env.global.DryRun,
		})
	})
	if err != nil {
		if existsErr, ok := errors.AsType[*project.ProfileExistsError](err); ok {
			return emitProfileFindingsError(env, "profile create", []string{existsErr.Error()}, nil)
		}

		return mapProjectError(err)
	}

	return writeProfileMutationOutput(env, "profile create", res)
}

// runProfileAdd handles "ars profile add <profile> [skill...]".
func runProfileAdd(ctx context.Context, env *runEnv, args []string) error {
	return runProfileSkillsEdit(ctx, env, args, "profile add", true)
}

// runProfileRm handles "ars profile rm|remove <profile> [skill...]".
func runProfileRm(ctx context.Context, env *runEnv, args []string) error {
	return runProfileSkillsEdit(ctx, env, args, "profile rm", false)
}

// runProfileSkillsEdit implements shared preflight, stdin/picker resolution,
// locking, and output formatting for "profile add" and "profile rm".
func runProfileSkillsEdit(
	ctx context.Context,
	env *runEnv,
	args []string,
	cmdName string,
	isAdd bool,
) error {
	if len(args) == 0 {
		return &UsageError{
			Message: cmdName + " requires a profile name",
			Hint:    fmt.Sprintf("usage: ars %s <profile> [skill...]", cmdName),
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	profileName := args[0]

	// Validate profile existence up front before reading "-" stdin so an
	// unknown profile exits 2 even on empty stdin.
	if err := project.PreflightProfileExists(homeDir, profileName); err != nil {
		return mapProjectError(err)
	}

	skills, emptyNoOp, err := resolveProfileEditSkills(env, homeDir, profileName, args[1:], cmdName, isAdd)
	if err != nil {
		return err
	}

	if emptyNoOp {
		if env.global.JSON {
			return WriteJSON(env.stdout, NewMutatingEnvelope(cmdName, env.global.DryRun), env.stdoutIsTTY)
		}

		return nil
	}

	res, err := executeProfileMutationLocked(ctx, env, homeDir, cmdName, func() (project.ProfileMutationResult, error) {
		opts := project.ProfileSkillsOptions{
			HomeDir: homeDir,
			Name:    profileName,
			Skills:  skills,
			DryRun:  env.global.DryRun,
		}
		if isAdd {
			return project.AddProfileSkills(opts)
		}

		return project.RemoveProfileSkills(opts)
	})
	if err != nil {
		return mapProjectError(err)
	}

	return writeProfileMutationOutput(env, cmdName, res)
}

// resolveProfileEditSkills resolves skill names from args, "-" stdin, or the
// interactive TTY picker for profile add/rm.
func resolveProfileEditSkills(
	env *runEnv,
	homeDir, profileName string,
	rawSkills []string,
	cmdName string,
	isAdd bool,
) ([]string, bool, error) {
	skills, err := ReadSkillNamesFromStdin(env.stdin, env.stdinIsTTY, rawSkills)
	if err != nil {
		if errors.Is(err, ErrEmptyStdinSelection) {
			return nil, true, nil
		}

		return nil, false, err
	}

	if err := project.ValidateActivateArgs(skills, nil); err != nil {
		return nil, false, mapProjectError(err)
	}

	if len(skills) > 0 {
		return skills, false, nil
	}

	if !env.stdinIsTTY || env.global.JSON {
		return nil, false, &UsageError{
			Message: fmt.Sprintf("Non-interactive terminal: re-run 'ars %s %s <skill...>'", cmdName, profileName),
			Hint:    "pass skill names or '-' from stdin",
		}
	}

	return pickProfileSkills(env, homeDir, profileName, isAdd)
}

// pickProfileSkills opens the interactive TTY multi-select picker for profile
// add (library skills not yet in profile) or profile rm (current members).
func pickProfileSkills(env *runEnv, homeDir, profileName string, isAdd bool) ([]string, bool, error) {
	cfg, err := schema.LoadConfig(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return nil, false, &RuntimeError{Message: err.Error(), Err: err}
	}

	members := cfg.Profiles[profileName]

	candidates, title, empty, err := loadProfilePickerCandidates(env, homeDir, profileName, members, isAdd)
	if err != nil || empty {
		return nil, empty, err
	}

	tokens := skillMetadataTokens(homeDir, candidates, cfg)
	items := make([]PickerItem, 0, len(candidates))

	for _, name := range candidates {
		items = append(items, PickerItem{
			Name: name,
			Meta: fmt.Sprintf("%d tokens", tokens[name]),
		})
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

// loadProfilePickerCandidates resolves selectable skills and title for profile
// add or rm interactive pickers.
func loadProfilePickerCandidates(
	env *runEnv,
	homeDir, profileName string,
	members []string,
	isAdd bool,
) ([]string, string, bool, error) {
	if !isAdd {
		if len(members) == 0 {
			if !env.global.Quiet {
				_, _ = fmt.Fprintf(env.stderr, "Profile %q has no skills to remove.\n", profileName)
			}

			return nil, "", true, nil
		}

		candidates := slices.Clone(members)
		slices.Sort(candidates)

		return candidates, fmt.Sprintf("Select skills to remove from profile %q:", profileName), false, nil
	}

	storeSkills, err := project.ListStoreSkills(homeDir)
	if err != nil {
		return nil, "", false, &RuntimeError{Message: err.Error(), Err: err}
	}

	candidates := make([]string, 0, len(storeSkills))
	for _, s := range storeSkills {
		if !slices.Contains(members, s) {
			candidates = append(candidates, s)
		}
	}

	if len(candidates) == 0 {
		if !env.global.Quiet {
			_, _ = fmt.Fprintf(env.stderr, "No additional library skills available to add to %q.\n", profileName)
		}

		return nil, "", true, nil
	}

	return candidates, fmt.Sprintf("Select skills to add to profile %q:", profileName), false, nil
}

// runProfileDelete handles "ars profile delete <profile> [--force]".
func runProfileDelete(ctx context.Context, env *runEnv, parsed *ParsedFlags, args []string) error {
	if len(args) != 1 {
		return &UsageError{
			Message: "profile delete requires exactly one profile name",
			Hint:    "usage: ars profile delete <profile> [--force]",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	profileName := args[0]
	if err := project.PreflightProfileExists(homeDir, profileName); err != nil {
		return mapProjectError(err)
	}

	res, err := executeProfileMutationLocked(ctx, env, homeDir, "profile delete", func() (project.ProfileMutationResult, error) {
		return project.DeleteProfile(project.DeleteProfileOptions{
			HomeDir: homeDir,
			Name:    profileName,
			Force:   parsed.Bools[flagForce],
			DryRun:  env.global.DryRun,
		})
	})
	if err != nil {
		if inUse, ok := errors.AsType[*project.ProfileInUseError](err); ok {
			errMsgs := formatProfileInUseErrors(inUse)
			warnings := formatStaleProjectWarnings(inUse.StaleProjects)

			return emitProfileFindingsError(env, "profile delete", errMsgs, warnings)
		}

		return mapProjectError(err)
	}

	return writeProfileMutationOutput(env, "profile delete", res)
}

// executeProfileMutationLocked acquires the library lock (unless --dry-run),
// runs fn, and releases the lock cleanly.
func executeProfileMutationLocked(
	ctx context.Context,
	env *runEnv,
	homeDir, cmdName string,
	fn func() (project.ProfileMutationResult, error),
) (res project.ProfileMutationResult, retErr error) {
	var lock *fsx.Lock

	if !env.global.DryRun {
		var err error

		lock, err = acquireConfigLock(ctx, homeDir, cmdName)
		if err != nil {
			return project.ProfileMutationResult{}, err
		}

		defer func() {
			if lock != nil {
				releaseConfigLock(env, lock, &retErr)
			}
		}()
	}

	res, err := fn()
	if err != nil {
		return project.ProfileMutationResult{}, err
	}

	if lock != nil {
		unlockErr := lock.Unlock()
		lock = nil

		if unlockErr != nil {
			return project.ProfileMutationResult{}, &RuntimeError{Message: unlockErr.Error(), Err: unlockErr}
		}
	}

	return res, nil
}

// emitProfileFindingsError emits a MutatingEnvelope (under --json) or stderr
// diagnostics (human mode) and returns *FindingsError (exit 3).
func emitProfileFindingsError(env *runEnv, cmdName string, errMsgs, warnings []string) error {
	if env.global.JSON {
		envelope := NewMutatingEnvelope(cmdName, env.global.DryRun)
		envelope.Warnings = nonNilStrings(warnings)
		envelope.Errors = nonNilStrings(errMsgs)

		if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
			return err
		}

		return &FindingsError{}
	}

	if !env.global.Quiet {
		for _, w := range warnings {
			_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
		}
	}

	for _, msg := range errMsgs {
		_, _ = fmt.Fprintf(env.stderr, "error: %s\n", msg)
	}

	return &FindingsError{}
}

// writeProfileMutationOutput formats JSON or human output for profile
// create/add/rm/delete.
func writeProfileMutationOutput(env *runEnv, cmdName string, res project.ProfileMutationResult) error {
	emitVerboseSymlinkActions(env, res.Actions)

	warnings := collectProfileMutationWarnings(res)

	if env.global.JSON {
		envelope := NewMutatingEnvelope(cmdName, env.global.DryRun)
		envelope.Actions = toActionItems(res.Actions)
		envelope.Warnings = warnings

		return WriteJSON(env.stdout, envelope, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	for _, s := range res.UninstalledNotes {
		_, _ = fmt.Fprintf(env.stderr, "Note: '%s' is not installed yet; install with 'ars add'\n", s)
	}

	for _, s := range res.NotMember {
		_, _ = fmt.Fprintf(env.stderr, "Note: '%s' is not in profile '%s' (no-op)\n", s, res.Profile)
	}

	for _, w := range formatStaleProjectWarnings(res.StaleProjects) {
		_, _ = fmt.Fprintf(env.stderr, "Note: %s\n", w)
	}

	return writeProfileMutationHumanSummary(env, cmdName, res)
}

// collectProfileMutationWarnings builds warning/note strings for JSON output.
func collectProfileMutationWarnings(res project.ProfileMutationResult) []string {
	warnings := make([]string, 0)

	for _, s := range res.UninstalledNotes {
		warnings = append(warnings, fmt.Sprintf("Note: '%s' is not installed yet; install with 'ars add'", s))
	}

	for _, s := range res.NotMember {
		warnings = append(warnings, fmt.Sprintf("Note: '%s' is not in profile '%s' (no-op)", s, res.Profile))
	}

	warnings = append(warnings, formatStaleProjectWarnings(res.StaleProjects)...)

	return warnings
}

// writeProfileMutationHumanSummary writes the human stdout summary and
// affected-project sync hints for profile mutations.
func writeProfileMutationHumanSummary(env *runEnv, cmdName string, res project.ProfileMutationResult) error {
	prefix := ""
	if env.global.DryRun {
		prefix = dryRunPrefix
	}

	if err := writeProfileHeadline(env, cmdName, prefix, res); err != nil {
		return err
	}

	if len(res.AffectedProjects) == 0 {
		return nil
	}

	switch cmdName {
	case "profile add":
		if _, err := fmt.Fprintf(
			env.stdout,
			"%sAffected project(s) (%d): %s\nHint: run 'ars sync --all-projects --refresh-snapshots'\n",
			prefix,
			len(res.AffectedProjects),
			strings.Join(res.AffectedProjects, ", "),
		); err != nil {
			return fmt.Errorf("write profile add hint: %w", err)
		}
	case "profile rm":
		if _, err := fmt.Fprintf(
			env.stdout,
			"%sAffected project(s) (%d): %s\nHint: run 'ars sync --all-projects --prune --refresh-snapshots'\n",
			prefix,
			len(res.AffectedProjects),
			strings.Join(res.AffectedProjects, ", "),
		); err != nil {
			return fmt.Errorf("write profile rm hint: %w", err)
		}
	}

	return nil
}

// writeProfileHeadline writes the primary stdout confirmation line for a
// profile mutation.
func writeProfileHeadline(env *runEnv, cmdName, prefix string, res project.ProfileMutationResult) error {
	var line string

	switch cmdName {
	case "profile create":
		line = fmt.Sprintf("%sCreated profile %q with %d skill(s)", prefix, res.Profile, len(res.Added))
	case "profile add":
		if len(res.Added) == 0 {
			line = fmt.Sprintf("%sProfile %q unchanged", prefix, res.Profile)
		} else {
			line = fmt.Sprintf("%sAdded to profile %q: %s", prefix, res.Profile, strings.Join(res.Added, ", "))
		}
	case "profile rm":
		if len(res.Removed) == 0 {
			line = fmt.Sprintf("%sProfile %q unchanged", prefix, res.Profile)
		} else {
			line = fmt.Sprintf("%sRemoved from profile %q: %s", prefix, res.Profile, strings.Join(res.Removed, ", "))
		}
	case "profile delete":
		line = fmt.Sprintf("%sDeleted profile %q", prefix, res.Profile)
	}

	if line == "" {
		return nil
	}

	if _, err := fmt.Fprintln(env.stdout, line); err != nil {
		return fmt.Errorf("write profile summary: %w", err)
	}

	return nil
}

// formatProfileInUseErrors formats concrete detach hints for a referenced profile.
func formatProfileInUseErrors(inUse *project.ProfileInUseError) []string {
	errs := make([]string, 0, len(inUse.Projects)+1)
	errs = append(errs, inUse.Error())

	for _, p := range inUse.Projects {
		errs = append(
			errs,
			fmt.Sprintf("Detach with 'ars -C %s disable -p %s' or override with '--force'", p, inUse.Profile),
		)
	}

	return errs
}

// formatStaleProjectWarnings returns a doctor hint when stale projects.json
// entries were skipped.
func formatStaleProjectWarnings(stale []string) []string {
	if len(stale) == 0 {
		return nil
	}

	return []string{
		fmt.Sprintf(
			"Skipped %d stale projects.json entry(ies) whose directories no longer exist; run 'ars doctor --fix' to clean up",
			len(stale),
		),
	}
}

// nonNilStrings returns s if non-nil, otherwise an empty slice.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}

	return s
}
