// File cmd_add.go implements the "ars add" command for installing skills from
// local directories, Git repositories, Git web URLs, and skills.sh URLs.

package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/syncer"
)

const (
	cmdAddName            = "add"
	flagSkill             = "skill"
	flagRef               = "ref"
	flagSubpath           = "subpath"
	projectStatusSynced   = "synced"
	projectStatusConflict = "conflict"
)

// addCommandSpec returns the commandSpec for "ars add".
func addCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdAddName,
		summary: "Install one or more skills into the library from a local path or Git source",
		usage:   "ars add <source> [--name <name>] [--skill <name>...] [--all] [--ref <ref>] [--subpath <dir>] [--enable] [--force]",
		flags: []FlagDef{
			{
				Long:  flagName,
				Kind:  FlagString,
				Usage: "Override installed store name (single skill only)",
			},
			{
				Long:  flagSkill,
				Short: "s",
				Kind:  FlagStringSlice,
				Usage: "Select skill from a multi-skill source (repeatable)",
			},
			{
				Long:  flagAll,
				Short: "a",
				Kind:  FlagBool,
				Usage: "Install all discovered skills",
			},
			{
				Long:  flagRef,
				Kind:  FlagString,
				Usage: "Git branch, tag, or commit SHA",
			},
			{
				Long:  flagSubpath,
				Kind:  FlagString,
				Usage: "Relative subdirectory inside a Git repository",
			},
			{
				Long:  flagEnable,
				Short: "e",
				Kind:  FlagBool,
				Usage: "Immediately enable installed skill(s) in the current project",
			},
			{
				Long:  flagForce,
				Short: "f",
				Kind:  FlagBool,
				Usage: "Back up and overwrite same-source skill with changed content",
			},
		},
		run: runAdd,
	}
}

// runAdd handles "ars add <source>".
func runAdd(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) != 1 {
		return &UsageError{
			Message: "add requires exactly one <source> argument",
			Hint:    "usage: ars add <source> [--skill <name>...] [--all] [--enable]",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	workDir, err := resolveWorkDir(env.global)
	if err != nil {
		return err
	}

	// Always detect an enclosing project so we can either apply --enable or
	// print the post-install activation hint when --enable is omitted.
	projectRoot, err := optionalProjectRoot(env.global, true)
	if err != nil {
		return err
	}

	nameOverride, refFlag, subpathFlag, skillFlags, err := parseAddStringFlags(parsed)
	if err != nil {
		return err
	}

	opts := library.AddOptions{
		HomeDir:      homeDir,
		RawSource:    parsed.Positionals[0],
		NameOverride: nameOverride,
		Ref:          refFlag,
		Subpath:      subpathFlag,
		Cwd:          workDir,
		ProjectRoot:  projectRoot,
		Skills:       skillFlags,
		All:          parsed.Bools[flagAll],
		Enable:       parsed.Bools[flagEnable],
		Force:        parsed.Bools[flagForce],
		Yes:          env.global.Yes,
		DryRun:       env.global.DryRun,
	}

	if env.stdinIsTTY && !env.global.JSON {
		opts.SelectCandidates = func(candidates []library.DiscoveredSkill, existing map[string]struct{}) ([]library.SelectedCandidate, error) {
			return pickAddCandidates(env, candidates, existing)
		}
		opts.ReviewRemote = func(review library.RemoteReviewSummary) error {
			return promptRemoteReview(env, review)
		}
	}

	res, err := syncer.Add(ctx, opts)
	if err != nil {
		if hasPartialAddResult(res) {
			return handlePartialAddError(env, parsed, homeDir, res, err)
		}

		return handleAddError(env, parsed, err)
	}

	enableOut, err := applyAddEnableForCLI(ctx, homeDir, projectRoot, opts.Enable, env.global.DryRun, addSkillNames(res), addSkillKinds(res))
	if err != nil {
		return handleAddError(env, parsed, err)
	}

	return writeAddOutput(env, homeDir, res, enableOut)
}

// parseAddStringFlags validates that explicitly passed --name, --ref,
// --subpath, and --skill values are non-empty.
func parseAddStringFlags(parsed *ParsedFlags) (string, string, string, []string, error) {
	nameOverride, err := requireNonEmptyOptionalFlag(parsed, flagName, "pass a valid kebab-case skill name")
	if err != nil {
		return "", "", "", nil, err
	}

	refFlag, err := requireNonEmptyOptionalFlag(parsed, flagRef, "pass a Git branch, tag, or commit SHA")
	if err != nil {
		return "", "", "", nil, err
	}

	subpathFlag, err := requireNonEmptyOptionalFlag(parsed, flagSubpath, "pass a relative directory inside the repository")
	if err != nil {
		return "", "", "", nil, err
	}

	skills := parsed.StringSlices[flagSkill]
	for _, sk := range skills {
		if strings.TrimSpace(sk) == "" {
			return "", "", "", nil, &UsageError{
				Message: "--skill cannot be empty",
				Hint:    "pass a skill directory name, relative subpath, or frontmatter name",
			}
		}
	}

	return nameOverride, refFlag, subpathFlag, skills, nil
}

// requireNonEmptyOptionalFlag rejects explicitly supplied string flags whose
// value is empty or whitespace.
func requireNonEmptyOptionalFlag(parsed *ParsedFlags, flagKey, hint string) (string, error) {
	raw, ok := parsed.Strings[flagKey]
	if !ok {
		return "", nil
	}

	if strings.TrimSpace(raw) == "" {
		return "", &UsageError{
			Message: fmt.Sprintf("--%s cannot be empty", flagKey),
			Hint:    hint,
		}
	}

	return raw, nil
}

// pickAddCandidates runs the interactive TTY multi-select picker for
// multi-skill sources, offering an inline rename prompt for different-source
// conflicts.
func pickAddCandidates(
	env *runEnv,
	candidates []library.DiscoveredSkill,
	existing map[string]struct{},
) ([]library.SelectedCandidate, error) {
	items := buildAddPickerItems(candidates)

	reserved := maps.Clone(existing)
	if reserved == nil {
		reserved = make(map[string]struct{})
	}

	selections, err := runPickerWithScanner(env.scanner(), env.stderr, items, PickerOptions{
		Title:       "Select skills to install",
		MultiSelect: true,
		OnConflictRename: func(item PickerItem, scanner *bufio.Scanner, stderr io.Writer) (string, error) {
			return promptConflictRename(item.Name, reserved, scanner, stderr)
		},
	})
	if err != nil {
		return nil, err
	}

	out := make([]library.SelectedCandidate, 0, len(selections))
	for _, sel := range selections {
		out = append(out, library.SelectedCandidate{
			Candidate:  candidates[sel.Index],
			ChosenName: sel.ChosenName,
		})
	}

	return out, nil
}

// buildAddPickerItems converts discovered skills into picker rows with status
// badges and collision flags.
func buildAddPickerItems(candidates []library.DiscoveredSkill) []PickerItem {
	dirCounts := make(map[string]int, len(candidates))
	for _, c := range candidates {
		dirCounts[c.DirName]++
	}

	items := make([]PickerItem, 0, len(candidates))
	for _, c := range candidates {
		badge := ""
		if c.Status != library.StatusNew {
			badge = string(c.Status)
		}

		meta := ""
		if dirCounts[c.DirName] > 1 && c.RelSubpath != "" {
			meta = c.RelSubpath
		}

		items = append(items, PickerItem{
			Name:        cmp.Or(c.StoreName, c.DirName),
			Description: c.Description,
			Badge:       badge,
			Meta:        meta,
			Conflict:    c.Status == library.StatusConflictDifferentSource,
		})
	}

	return items
}

// promptConflictRename interactively prompts for an alternate valid store name
// when a user selects a [conflict: different source] row in the TTY picker.
func promptConflictRename(
	conflictingName string,
	reserved map[string]struct{},
	scanner *bufio.Scanner,
	stderr io.Writer,
) (string, error) {
	for {
		_, _ = fmt.Fprintf(
			stderr,
			"Skill %q already exists from a different source. Enter alternate name (or 'q' to abort): ",
			conflictingName,
		)

		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return "", &RuntimeError{Message: fmt.Sprintf("read rename input: %v", err), Err: err}
			}

			return "", &AbortError{}
		}

		line := strings.TrimSpace(scanner.Text())
		if line == "q" || line == "Q" {
			return "", &AbortError{}
		}

		if err := naming.ValidateSkillName(line); err != nil {
			_, _ = fmt.Fprintf(stderr, "Invalid skill name %q: %v\n", line, err)

			continue
		}

		if _, taken := reserved[line]; taken {
			_, _ = fmt.Fprintf(stderr, "Skill name %q is already in use; choose another name.\n", line)

			continue
		}

		reserved[line] = struct{}{}

		return line, nil
	}
}

// promptRemoteReview displays the single-batch remote safety review summary on
// stderr and prompts once for confirmation.
func promptRemoteReview(env *runEnv, review library.RemoteReviewSummary) error {
	shortSHA := review.Commit
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}

	_, _ = fmt.Fprintf(env.stderr, "Remote install review:\n")
	_, _ = fmt.Fprintf(env.stderr, "  Source: %s (%s @ %s)\n", review.SourceURL, review.Ref, shortSHA)

	for _, s := range review.Skills {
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

	question := "Install these skills?"
	if len(review.Skills) == 1 {
		question = "Install this skill?"
	}

	return confirmPrompt(env, question)
}

// writeAddOutput renders human or JSON output for "ars add".
func writeAddOutput(env *runEnv, homeDir string, res library.AddResult, enableOut enableOutcome) error {
	emitVerboseLibraryActions(env, res.Actions, res.DryRun)

	if enableOut.Result != nil {
		emitVerboseSymlinkActions(env, enableOut.Result.Actions)
		emitVerboseExcludeSkippedNoGit(env, enableOut.Result.ExcludeSkippedNoGit)
	}

	if env.global.JSON {
		return writeAddJSON(env, res, enableOut)
	}

	if !env.global.Quiet {
		for _, note := range res.Notes {
			_, _ = fmt.Fprintf(env.stderr, "%s\n", note)
		}

		if err := writeAddHumanLines(env, homeDir, res, enableOut); err != nil {
			return err
		}
	}

	for _, w := range res.Warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	return finalizeOptionalEnableHuman(env, enableOut.Result)
}

// writeAddHumanLines prints human-readable lines for installed/updated/noop
// skills and project enable hints.
func writeAddHumanLines(env *runEnv, homeDir string, res library.AddResult, enableOut enableOutcome) error {
	prefix := ""
	if res.DryRun {
		prefix = dryRunPrefix
	}

	for _, s := range res.Skills {
		if err := writeOneAddSkillLine(env.stdout, homeDir, prefix, res.DryRun, s); err != nil {
			return err
		}
	}

	if enableOut.OutsideProjectHint != "" {
		if _, err := fmt.Fprintf(env.stdout, "%sHint: %s\n", prefix, enableOut.OutsideProjectHint); err != nil {
			return fmt.Errorf("write outside-project hint: %w", err)
		}
	}

	if enableOut.InsideProjectHint != "" {
		if _, err := fmt.Fprintf(env.stdout, "%sHint: %s\n", prefix, enableOut.InsideProjectHint); err != nil {
			return fmt.Errorf("write inside-project hint: %w", err)
		}
	}

	return nil
}

// writeOneAddSkillLine writes the status, backup, and affected-project lines
// for one skill in AddResult.
func writeOneAddSkillLine(w io.Writer, homeDir, prefix string, dryRun bool, s library.AddSkillResult) error {
	var line string

	switch s.Status {
	case "noop":
		line = fmt.Sprintf("Skill %q is already installed", s.Skill)
	case "ref-updated":
		if dryRun {
			line = fmt.Sprintf("Would update ref pin for %q to %s", s.Skill, s.Ref)
		} else {
			line = fmt.Sprintf("Updated ref pin for %q to %s", s.Skill, s.Ref)
		}
	case "updated":
		if dryRun {
			line = fmt.Sprintf("Would overwrite %q (%s)", s.Skill, s.Kind)
		} else {
			line = fmt.Sprintf("Overwrote %q (%s)", s.Skill, s.Kind)
		}
	default:
		if dryRun {
			line = fmt.Sprintf("Would install %q (%s)", s.Skill, s.Kind)
		} else {
			line = fmt.Sprintf("Installed %q (%s)", s.Skill, s.Kind)
		}
	}

	if _, err := fmt.Fprintf(w, "%s%s\n", prefix, line); err != nil {
		return fmt.Errorf("write add output: %w", err)
	}

	if s.BackupTimestamp != "" {
		displayPath := library.BackupDisplayPath(homeDir, s.Skill, "", s.BackupTimestamp)
		if _, err := fmt.Fprintf(
			w,
			"%sBacked up to %s (undo with 'ars restore %s')\n",
			prefix,
			displayPath,
			s.Skill,
		); err != nil {
			return fmt.Errorf("write backup line: %w", err)
		}
	}

	if s.Status == "updated" {
		if _, err := fmt.Fprintf(w, "%sAffected registered projects: %d\n", prefix, len(s.AffectedProjects)); err != nil {
			return fmt.Errorf("write affected projects count: %w", err)
		}
	}

	return nil
}

// hasPartialAddResult reports whether library.Add returned any committed or
// recorded result state alongside an error.
func hasPartialAddResult(res library.AddResult) bool {
	return len(res.Skills) > 0 || len(res.Actions) > 0 || len(res.Warnings) > 0
}

// handlePartialAddError reports already-committed skills, actions, and warnings
// when a multi-skill add or post-commit enable fails mid-way. In --json mode it
// writes a single MutatingEnvelope and returns reportedExitError with the
// same exit code as text mode to prevent a second JSON envelope on stdout.
func handlePartialAddError(env *runEnv, parsed *ParsedFlags, homeDir string, res library.AddResult, cause error) error {
	emitVerboseLibraryActions(env, res.Actions, res.DryRun)

	if env.global.JSON {
		envelope, _ := buildAddEnvelope(res, enableOutcome{})
		envelope.Errors = append(envelope.Errors, cause.Error())

		if writeErr := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); writeErr != nil {
			return &RuntimeError{Message: writeErr.Error(), Err: writeErr}
		}

		_, _ = fmt.Fprintf(env.stderr, "ars: %s\n", cause.Error())

		return &reportedExitError{code: addPartialErrorExitCode(cause)}
	}

	if !env.global.Quiet {
		for _, note := range res.Notes {
			_, _ = fmt.Fprintf(env.stderr, "%s\n", note)
		}

		if writeErr := writeAddHumanLines(env, homeDir, res, enableOutcome{}); writeErr != nil {
			return &RuntimeError{Message: writeErr.Error(), Err: writeErr}
		}
	}

	for _, w := range res.Warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	return handleAddError(env, parsed, cause)
}

// buildAddEnvelope constructs the MutatingEnvelope for an AddResult and
// reports whether project enablement encountered conflicts.
func buildAddEnvelope(res library.AddResult, enableOut enableOutcome) (MutatingEnvelope, bool) {
	envelope := NewMutatingEnvelope(cmdAddName, res.DryRun)
	envelope.Actions = append(envelope.Actions, toLibraryActionItems(res.Actions)...)
	envelope.Warnings = append(envelope.Warnings, res.Notes...)
	envelope.Warnings = append(envelope.Warnings, res.Warnings...)

	if enableOut.OutsideProjectHint != "" {
		envelope.Warnings = append(envelope.Warnings, enableOut.OutsideProjectHint)
	}

	if enableOut.InsideProjectHint != "" {
		envelope.Warnings = append(envelope.Warnings, enableOut.InsideProjectHint)
	}

	for _, s := range res.Skills {
		if s.Status == "updated" {
			for _, p := range s.AffectedProjects {
				envelope.Projects = append(envelope.Projects, ProjectResult{
					Path:   p,
					Status: projectStatusSynced,
					Detail: fmt.Sprintf("references updated store skill %q", s.Skill),
				})
			}
		}
	}

	hasConflicts := appendEnableToEnvelope(&envelope, enableOut.Result)

	return envelope, hasConflicts
}

// writeAddJSON writes the standard MutatingEnvelope for "ars add --json".
func writeAddJSON(env *runEnv, res library.AddResult, enableOut enableOutcome) error {
	envelope, hasConflicts := buildAddEnvelope(res, enableOut)

	if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
		return fmt.Errorf("write add json: %w", err)
	}

	if hasConflicts {
		return &FindingsError{}
	}

	return nil
}

// handleAddError maps library.Add domain errors to stable CLI exit codes.
func handleAddError(env *runEnv, parsed *ParsedFlags, err error) error {
	if _, ok := errors.AsType[*AbortError](err); ok {
		return err
	}

	if colErr, ok := errors.AsType[*library.AddCollisionError](err); ok {
		return handleAddCollisionError(env, colErr)
	}

	if _, ok := errors.AsType[*library.LockDriftError](err); ok {
		return handleLibraryMutationError(env, cmdAddName, env.global.DryRun, err)
	}

	if _, ok := errors.AsType[*library.RemoteReviewRequiredError](err); ok {
		return &UsageError{
			Message: err.Error(),
			Hint:    "re-run: " + buildAddYesRerunCommand(parsed),
		}
	}

	return handleLibraryMutationError(env, cmdAddName, env.global.DryRun, mapAddUsageOrRuntimeError(err))
}

// handleAddCollisionError emits a JSON MutatingEnvelope (when --json is active)
// and stderr diagnostics for exit-3 store collisions.
func handleAddCollisionError(env *runEnv, colErr *library.AddCollisionError) error {
	if env.global.JSON {
		envelope := NewMutatingEnvelope(cmdAddName, env.global.DryRun)
		envelope.Errors = append(envelope.Errors, colErr.Error())

		if colErr.Hint != "" {
			envelope.Warnings = append(envelope.Warnings, colErr.Hint)
		}

		if writeErr := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); writeErr != nil {
			return &RuntimeError{Message: writeErr.Error(), Err: writeErr}
		}
	}

	_, _ = fmt.Fprintf(env.stderr, "ars: %s\n", colErr.Error())

	if colErr.Hint != "" {
		_, _ = fmt.Fprintf(env.stderr, "Hint: %s\n", colErr.Hint)
	}

	return &FindingsError{}
}

// mapAddUsageOrRuntimeError translates Add usage/validation errors to
// UsageError (exit 2) and leaves runtime/git/security errors as RuntimeError.
func mapAddUsageOrRuntimeError(err error) error {
	if srcErr, ok := errors.AsType[*gitx.SourceError](err); ok {
		return &UsageError{Message: srcErr.Message, Hint: srcErr.Hint}
	}

	if _, ok := errors.AsType[*library.NoSkillsFoundError](err); ok {
		return &UsageError{Message: err.Error()}
	}

	if _, ok := errors.AsType[*library.SkillSelectorError](err); ok {
		return &UsageError{Message: err.Error()}
	}

	if _, ok := errors.AsType[*library.SelectorRequiredError](err); ok {
		return &UsageError{Message: err.Error()}
	}

	if _, ok := errors.AsType[*library.SelectorFlagConflictError](err); ok {
		return &UsageError{Message: err.Error()}
	}

	if _, ok := errors.AsType[*library.NameOverrideMultipleError](err); ok {
		return &UsageError{Message: err.Error()}
	}

	if dupErr, ok := errors.AsType[*library.DuplicateStoreNameError](err); ok {
		hint := ""
		if len(dupErr.RelPaths) > 0 {
			hint = fmt.Sprintf("install individually with '--skill %s --name <alt>'", dupErr.RelPaths[0])
		}

		return &UsageError{Message: dupErr.Error(), Hint: hint}
	}

	if nameErr, ok := errors.AsType[*library.InvalidSkillNameError](err); ok {
		return &UsageError{
			Message: nameErr.Error(),
			Hint:    "pass '--name <valid-name>' with a kebab-case name",
		}
	}

	return mapLibraryError(err)
}

// buildAddYesRerunCommand formats a copy-pasteable re-run command with --yes
// appended for non-TTY remote installs.
func buildAddYesRerunCommand(parsed *ParsedFlags) string {
	parts := []string{"ars"}
	if v := parsed.Strings["home"]; v != "" {
		parts = append(parts, "--home", library.ShellQuoteArg(v))
	}

	if v := parsed.Strings["cwd"]; v != "" {
		parts = append(parts, "-C", library.ShellQuoteArg(v))
	}

	parts = append(parts, cmdAddName)
	if len(parsed.Positionals) > 0 {
		parts = append(parts, library.ShellQuoteArg(parsed.Positionals[0]))
	}

	if v := parsed.Strings[flagName]; v != "" {
		parts = append(parts, "--name", library.ShellQuoteArg(v))
	}

	for _, s := range parsed.StringSlices[flagSkill] {
		parts = append(parts, "--skill", library.ShellQuoteArg(s))
	}

	if parsed.Bools[flagAll] {
		parts = append(parts, "--all")
	}

	if v := parsed.Strings[flagRef]; v != "" {
		parts = append(parts, "--ref", library.ShellQuoteArg(v))
	}

	if v := parsed.Strings[flagSubpath]; v != "" {
		parts = append(parts, "--subpath", library.ShellQuoteArg(v))
	}

	if parsed.Bools[flagEnable] {
		parts = append(parts, "--enable")
	}

	if parsed.Bools[flagForce] {
		parts = append(parts, "--force")
	}

	for _, boolFlag := range []string{"json", "quiet", "verbose", "no-color"} {
		if parsed.Bools[boolFlag] {
			parts = append(parts, "--"+boolFlag)
		}
	}

	parts = append(parts, "--yes")

	return strings.Join(parts, " ")
}

// addPartialErrorExitCode maps the underlying cause of a partial add failure to
// the same exit code as text mode.
func addPartialErrorExitCode(err error) int {
	if _, ok := errors.AsType[*AbortError](err); ok {
		return ExitFindings
	}

	if _, ok := errors.AsType[*library.AddCollisionError](err); ok {
		return ExitFindings
	}

	if _, ok := errors.AsType[*library.LockDriftError](err); ok {
		return ExitFindings
	}

	if _, ok := errors.AsType[*library.RemoteReviewRequiredError](err); ok {
		return ExitUsage
	}

	mapped := mapAddUsageOrRuntimeError(err)
	if _, ok := errors.AsType[*UsageError](mapped); ok {
		return ExitUsage
	}

	return ExitRuntime
}

func addSkillNames(res library.AddResult) []string {
	names := make([]string, 0, len(res.Skills))
	for _, s := range res.Skills {
		names = append(names, s.Skill)
	}

	return names
}

func addSkillKinds(res library.AddResult) map[string]schema.SkillKind {
	kinds := make(map[string]schema.SkillKind, len(res.Skills))
	for _, s := range res.Skills {
		kinds[s.Skill] = s.Kind
	}

	return kinds
}
