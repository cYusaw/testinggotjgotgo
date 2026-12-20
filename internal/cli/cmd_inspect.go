// File cmd_inspect.go implements the four read-only inspection commands:
// "ars list" (aliases "ls", "search"), "ars show", "ars status" (alias "st"),
// and "ars projects" (alias "project").

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/not-lucky/ars/internal/budget"
	"github.com/not-lucky/ars/internal/inspect"
	"github.com/not-lucky/ars/internal/project"
)

const (
	flagEnabled   = "enabled"
	flagDisabled  = "disabled"
	flagMuted     = "muted"
	flagKind      = "kind"
	flagEdited    = "edited"
	flagUnused    = "unused"
	flagNamesOnly = "names-only"
	flagSort      = "sort"
	flagReverse   = "reverse"
	flagReadme    = "readme"
	flagFile      = "file"
	flagCheck     = "check"
)

// errWriter captures the first write error so human-output formatters can
// propagate I/O failures without repetitive per-line error checks.
type errWriter struct {
	w   io.Writer
	err error
}

func (ew *errWriter) printf(format string, args ...any) {
	if ew.err != nil {
		return
	}

	_, ew.err = fmt.Fprintf(ew.w, format, args...)
}

func (ew *errWriter) println(args ...any) {
	if ew.err != nil {
		return
	}

	_, ew.err = fmt.Fprintln(ew.w, args...)
}

// listCommandSpec returns the commandSpec for "ars list".
func listCommandSpec() commandSpec {
	return commandSpec{
		name:    "list",
		aliases: []string{"ls", "search"},
		summary: "List and filter skills in the local library",
		usage:   "ars list [query] [--enabled|--disabled|--muted] [--profile|-p <p>...] [--kind <k>] [--edited] [--unused] [--names-only] [--sort name|tokens|updated] [--reverse|-r]",
		flags: []FlagDef{
			{Long: flagEnabled, Kind: FlagBool, Usage: "Only skills active in the current project"},
			{Long: flagDisabled, Kind: FlagBool, Usage: "Only skills not active in the current project"},
			{Long: flagMuted, Kind: FlagBool, Usage: "Only skills explicitly muted in ars.json"},
			{Long: flagProfile, Short: "p", Kind: FlagStringSlice, Usage: "Filter by profile membership (repeatable)"},
			{Long: flagKind, Kind: FlagString, Usage: "Filter by skill kind (git, local, linked, authored)"},
			{Long: flagEdited, Kind: FlagBool, Usage: "Only locally edited git skills"},
			{Long: flagUnused, Kind: FlagBool, Usage: "Only skills unreferenced by registered projects or profiles"},
			{Long: flagNamesOnly, Kind: FlagBool, Usage: "Print bare skill names, one per line"},
			{Long: flagSort, Kind: FlagString, Usage: "Sort order: name, tokens, or updated"},
			{Long: flagReverse, Short: "r", Kind: FlagBool, Usage: "Reverse primary sort order"},
		},
		run: runList,
	}
}

// showCommandSpec returns the commandSpec for "ars show".
func showCommandSpec() commandSpec {
	return commandSpec{
		name:    "show",
		summary: "Inspect details, files, tokens, and lint summary for one skill",
		usage:   "ars show [skill] [--readme | --file <relpath>]",
		flags: []FlagDef{
			{Long: flagReadme, Kind: FlagBool, Usage: "Print raw SKILL.md content to stdout"},
			{Long: flagFile, Kind: FlagString, Usage: "Print a raw contained file inside the skill directory to stdout"},
		},
		run: runShow,
	}
}

// statusCommandSpec returns the commandSpec for "ars status".
func statusCommandSpec() commandSpec {
	return commandSpec{
		name:    "status",
		aliases: []string{"st"},
		summary: "Show current project targets, profiles, budget, drift, and next action",
		usage:   "ars status [--check]",
		flags: []FlagDef{
			{Long: flagCheck, Kind: FlagBool, Usage: "Exit 3 when the project is out of sync"},
		},
		run: runStatus,
	}
}

// projectsCommandSpec returns the commandSpec for "ars projects".
func projectsCommandSpec() commandSpec {
	return commandSpec{
		name:    "projects",
		aliases: []string{"project"},
		summary: "List registered projects and their sync status",
		usage:   "ars projects [list]",
		run:     runProjects,
	}
}

// runList executes "ars list" / "ls" / "search".
func runList(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 1 {
		return &UsageError{
			Message: fmt.Sprintf("expected at most 1 query argument, got %d", len(parsed.Positionals)),
			Hint:    "Pass a single search query or quote multi-word queries.",
		}
	}

	namesOnly := parsed.Bools[flagNamesOnly]
	if namesOnly && env.global.JSON {
		return &UsageError{
			Message: "--names-only cannot be combined with --json",
			Hint:    "Use either --names-only or --json.",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	projectRoot, err := findOptionalProjectRootForCLI(env.global)
	if err != nil {
		return err
	}

	query := ""
	if len(parsed.Positionals) == 1 {
		query = strings.TrimSpace(parsed.Positionals[0])
	}

	res, err := inspect.List(ctx, inspect.ListOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Query:       query,
		Profiles:    parsed.StringSlices[flagProfile],
		Kind:        parsed.Strings[flagKind],
		SortBy:      parsed.Strings[flagSort],
		Enabled:     parsed.Bools[flagEnabled],
		Disabled:    parsed.Bools[flagDisabled],
		Muted:       parsed.Bools[flagMuted],
		Edited:      parsed.Bools[flagEdited],
		Unused:      parsed.Bools[flagUnused],
		Reverse:     parsed.Bools[flagReverse],
	})
	if err != nil {
		return mapInspectError(err)
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, res, env.stdoutIsTTY)
	}

	if namesOnly {
		for _, s := range res.Skills {
			if _, err := fmt.Fprintln(env.stdout, s.Name); err != nil {
				return err
			}
		}

		return nil
	}

	if env.global.Quiet {
		return nil
	}

	return writeListHuman(env.stdout, res, query)
}

// writeListHuman renders the human-readable list table or empty/zero-match hint.
func writeListHuman(w io.Writer, res inspect.ListResult, query string) error {
	if len(res.Skills) == 0 {
		if query != "" {
			findArg := query
			if strings.ContainsAny(query, " \t") {
				findArg = strconv.Quote(query)
			}

			_, err := fmt.Fprintf(w, "No local skills matched '%s'. Run 'ars find %s' to search skills.sh.\n", query, findArg)

			return err
		}

		if res.StoreEmpty {
			return writeEmptyStoreQuickStart(w)
		}

		_, err := fmt.Fprintln(w, "No matching skills.")

		return err
	}

	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	ew := &errWriter{w: tw}
	ew.println("NAME\tSTATE\tKIND\tVERSION\tPROFILES\tTOKENS")

	for _, s := range res.Skills {
		stateCol := formatListStateColumn(s.State, s.Provenance)

		profilesCol := "-"
		if len(s.Profiles) > 0 {
			profilesCol = strings.Join(s.Profiles, ",")
		}

		ew.printf(
			"%s\t%s\t%s\t%s\t%s\t%d\n",
			s.Name,
			stateCol,
			s.Kind,
			s.Version,
			profilesCol,
			s.MetadataTokens,
		)
	}

	if ew.err != nil {
		return ew.err
	}

	return tw.Flush()
}

// formatListStateColumn formats the STATE column with optional profile provenance.
func formatListStateColumn(state *string, provenance string) string {
	if state == nil {
		return "-"
	}

	if *state == "enabled" && strings.HasPrefix(provenance, "profile:") {
		return fmt.Sprintf("enabled (via %s)", strings.ReplaceAll(provenance, ",", ", "))
	}

	return *state
}

// writeEmptyStoreQuickStart prints the 3-line quick-start pointer for an empty
// skill library.
func writeEmptyStoreQuickStart(w io.Writer) error {
	ew := &errWriter{w: w}
	ew.println("No skills installed yet. Get started:")
	ew.println("  ars add owner/repo --enable")
	ew.println("  ars new <name> --edit --enable")
	ew.println("  ars init --adopt")

	return ew.err
}

// runShow executes "ars show".
func runShow(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 1 {
		return &UsageError{
			Message: fmt.Sprintf("expected at most 1 skill argument, got %d", len(parsed.Positionals)),
			Hint:    "Pass a single skill name: ars show <skill>",
		}
	}

	readmeFlag := parsed.Bools[flagReadme]
	filePath, hasFileFlag := parsed.Strings[flagFile]

	if err := validateShowFlags(readmeFlag, hasFileFlag, filePath, env.global.JSON); err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	skillName, emptyStore, err := resolveShowSkillArg(ctx, env, homeDir, parsed.Positionals)
	if err != nil {
		return err
	}

	if emptyStore {
		return handleShowEmptyStore(env, readmeFlag, hasFileFlag)
	}

	if readmeFlag || hasFileFlag {
		return writeShowRawFile(env.stdout, homeDir, skillName, hasFileFlag, filePath)
	}

	projectRoot, err := findOptionalProjectRootForCLI(env.global)
	if err != nil {
		return err
	}

	res, err := inspect.Show(ctx, inspect.ShowOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Skill:       skillName,
	})
	if err != nil {
		return mapInspectError(err)
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, res, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	return writeShowHuman(env.stdout, res)
}

// handleShowEmptyStore handles "ars show" on an empty library.
func handleShowEmptyStore(env *runEnv, readmeFlag, hasFileFlag bool) error {
	if readmeFlag || hasFileFlag {
		return &UsageError{
			Message: "no skills installed in library",
			Hint:    "Install a skill first with 'ars add' or 'ars new'.",
		}
	}

	if !env.global.Quiet {
		return writeEmptyStoreQuickStart(env.stdout)
	}

	return nil
}

// validateShowFlags checks mutually exclusive and empty show flags.
func validateShowFlags(readmeFlag, hasFileFlag bool, filePath string, jsonMode bool) error {
	if readmeFlag && hasFileFlag {
		return &UsageError{
			Message: "--readme and --file are mutually exclusive",
			Hint:    "Pass either --readme or --file <relpath>.",
		}
	}

	if (readmeFlag || hasFileFlag) && jsonMode {
		return &UsageError{
			Message: "--readme and --file cannot be combined with --json",
			Hint:    "Omit --json when printing raw file contents.",
		}
	}

	if hasFileFlag && strings.TrimSpace(filePath) == "" {
		return &UsageError{
			Message: "--file requires a non-empty relative path",
			Hint:    "Pass a relative path inside the skill directory, e.g. --file references/api.md",
		}
	}

	return nil
}

// resolveShowSkillArg returns the explicit skill name or opens the interactive
// TTY single-select picker when no skill argument is supplied.
func resolveShowSkillArg(ctx context.Context, env *runEnv, homeDir string, positionals []string) (string, bool, error) {
	if len(positionals) == 1 {
		return positionals[0], false, nil
	}

	if !env.stdinIsTTY || env.global.JSON {
		return "", false, &UsageError{
			Message: "skill name is required in non-interactive mode",
			Hint:    "Pass a skill name: ars show <skill>",
		}
	}

	listRes, err := inspect.List(ctx, inspect.ListOptions{HomeDir: homeDir})
	if err != nil {
		return "", false, mapInspectError(err)
	}

	if listRes.StoreEmpty || len(listRes.Skills) == 0 {
		return "", true, nil
	}

	items := make([]PickerItem, 0, len(listRes.Skills))
	for _, s := range listRes.Skills {
		items = append(items, PickerItem{
			Name:  s.Name,
			Badge: s.Kind,
			Meta:  fmt.Sprintf("%d tok", s.MetadataTokens),
		})
	}

	selected, err := runPickerWithScanner(env.scanner(), env.stderr, items, PickerOptions{
		Title:       "Select a skill to inspect",
		MultiSelect: false,
	})
	if err != nil {
		return "", false, err
	}

	if len(selected) == 0 {
		return "", false, &AbortError{}
	}

	return selected[0].Item.Name, false, nil
}

// writeShowHuman renders the human-readable single-skill detail view.
func writeShowHuman(w io.Writer, res inspect.ShowResult) error {
	ew := &errWriter{w: w}
	if res.CurrentProject != nil {
		ew.printf("Project: %s\n", formatShowProjectState(*res.CurrentProject))
	}

	ew.printf("Name: %s\n", res.Name)

	if res.Description != "" {
		ew.printf("Description: %s\n", res.Description)
	}

	ew.printf("Kind: %s\n", res.Kind)
	ew.printf("Version: %s\n", res.Version)

	writeShowProvenance(ew, res)

	if res.LocallyEdited {
		ew.printf("Local edits: modified (run 'ars update %s --diff' to compare against upstream)\n", res.Name)
	}

	profilesText := "none"
	if len(res.Profiles) > 0 {
		profilesText = strings.Join(res.Profiles, ", ")
	}

	ew.printf("Profiles: %s\n", profilesText)
	ew.printf(
		"Tokens: metadata=%d, body=%d, references=%d\n",
		res.Tokens.Metadata,
		res.Tokens.Body,
		res.Tokens.References,
	)

	ew.printf(
		"Lint: %d errors, %d warnings, %d info\n",
		res.Lint.ErrorCount,
		res.Lint.WarningCount,
		res.Lint.InfoCount,
	)

	for _, f := range res.Lint.Findings {
		ew.printf("  [%s] %s: %s\n", f.Severity, f.Rule, f.Message)
	}

	if len(res.Files) > 0 {
		ew.println("Files:")

		for _, f := range res.Files {
			execMark := ""
			if f.Executable {
				execMark = " (executable)"
			}

			ew.printf("  %s (%d B)%s\n", f.Path, f.SizeBytes, execMark)
		}
	}

	if len(res.Projects) > 0 {
		ew.println("Projects:")

		for _, p := range res.Projects {
			ew.printf("  %s\n", p)
		}
	}

	return ew.err
}

// formatShowProjectState formats the top-level Project header for "ars show".
func formatShowProjectState(cp inspect.CurrentProjectState) string {
	switch cp.State {
	case "enabled":
		if strings.HasPrefix(cp.Provenance, "profile:") {
			return fmt.Sprintf("enabled (via %s)", strings.ReplaceAll(cp.Provenance, ",", ", "))
		}

		return "enabled"
	case "muted":
		return "muted"
	default:
		return "not enabled"
	}
}

// writeShowProvenance writes kind-specific provenance fields for "ars show".
func writeShowProvenance(ew *errWriter, res inspect.ShowResult) {
	if res.Source != "" {
		ew.printf("Source: %s\n", res.Source)
	}

	if res.Subpath != "" {
		ew.printf("Subpath: %s\n", res.Subpath)
	}

	if res.Ref != "" {
		ew.printf("Ref: %s\n", res.Ref)
	}

	if res.Commit != "" {
		ew.printf("Commit: %s\n", res.Commit)
	}

	if res.SourcePath != "" {
		ew.printf("Source path: %s\n", res.SourcePath)
	}

	if res.Path != "" {
		ew.printf("Target path: %s\n", res.Path)
	}

	if res.OriginalName != "" {
		ew.printf("Original name: %s\n", res.OriginalName)
	}
}

// runStatus executes "ars status" / "st".
func runStatus(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("ars status accepts no positional arguments, got %d", len(parsed.Positionals)),
			Hint:    "Run 'ars status' or 'ars status --check'.",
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

	projectRoot, err := project.FindProjectRoot(workDir)
	if err != nil {
		if errors.Is(err, project.ErrNotInProject) {
			return outsideProjectStatusError(homeDir)
		}

		return &RuntimeError{Message: err.Error(), Err: err}
	}

	res, err := inspect.Status(ctx, inspect.StatusOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
	})
	if err != nil {
		return mapInspectError(err)
	}

	if env.global.JSON {
		if err := WriteJSON(env.stdout, res, env.stdoutIsTTY); err != nil {
			return err
		}
	} else if !env.global.Quiet {
		if err := writeStatusHuman(env.stdout, res); err != nil {
			return err
		}
	}

	if parsed.Bools[flagCheck] && !res.Drift.InSync {
		return &FindingsError{}
	}

	return nil
}

// outsideProjectStatusError builds the exit-2 error with one-line library
// summary and "Run 'ars init'" hint.
func outsideProjectStatusError(homeDir string) error {
	skillCount, profileCount, err := inspect.LibrarySummary(homeDir)
	if err != nil {
		return &UsageError{
			Message: "not inside an initialized ars project",
			Hint:    "Run 'ars init' to initialize this project.",
		}
	}

	return &UsageError{
		Message: fmt.Sprintf(
			"not inside an initialized ars project (library: %d skills, %d profiles)",
			skillCount,
			profileCount,
		),
		Hint: "Run 'ars init' to initialize this project.",
	}
}

// writeStatusHuman renders the human-readable project status report.
func writeStatusHuman(w io.Writer, res inspect.StatusResult) error {
	ew := &errWriter{w: w}
	ew.printf("Project: %s\n", res.ProjectRoot)
	ew.printf("Manifest: %s\n", res.ManifestPath)

	ew.println("Targets:")

	for _, t := range res.Targets {
		ew.printf("  %s (%d managed, %d unmanaged)\n", t.Path, t.Managed, t.Unmanaged)
	}

	if len(res.Profiles) > 0 {
		ew.println("Profiles:")

		for _, p := range res.Profiles {
			if p.Drifted {
				ew.printf("  %s (drifted: %s)\n", p.Name, formatProfileDriftInline(p.Added, p.Removed))
			} else {
				ew.printf("  %s\n", p.Name)
			}
		}
	} else {
		ew.println("Profiles: none")
	}

	ew.printf("Active skills: %d (%d muted)\n", res.ActiveCount, res.MutedCount)

	pct := max(0, int(math.Round(budget.SharePercent(res.Budget.MetadataTokens, res.Budget.MaxMetadataTokens))))

	ew.printf(
		"Token budget: %s / %s tokens (%d%%)\n",
		formatCommaInt(res.Budget.MetadataTokens),
		formatCommaInt(res.Budget.MaxMetadataTokens),
		pct,
	)

	writeStatusDriftHuman(ew, res.Drift)

	if res.NextAction != "" {
		ew.printf("Next: %s\n", res.NextAction)
	}

	return ew.err
}

// writeStatusDriftHuman prints the sync status and any drift details.
func writeStatusDriftHuman(ew *errWriter, d inspect.StatusDrift) {
	if d.InSync {
		ew.println("Status: in sync")
	} else {
		ew.println("Status: out of sync")
	}

	if len(d.MissingSymlinks) > 0 {
		ew.printf("  Missing symlinks: %d (%s)\n", len(d.MissingSymlinks), strings.Join(d.MissingSymlinks, ", "))
	}

	if len(d.StaleSymlinks) > 0 {
		ew.printf("  Stale symlinks: %d (%s)\n", len(d.StaleSymlinks), strings.Join(d.StaleSymlinks, ", "))
	}

	if len(d.Conflicts) > 0 {
		ew.printf("  Target conflicts: %d (%s)\n", len(d.Conflicts), strings.Join(d.Conflicts, ", "))
	}

	if len(d.MissingStore) > 0 {
		ew.printf("  Missing from store: %d (%s)\n", len(d.MissingStore), strings.Join(d.MissingStore, ", "))
	}

	if d.GitHygieneStale {
		ew.println("  Git hygiene: stale")
	}

	if len(d.LocallyEdited) > 0 {
		ew.printf("  Locally edited: %d (%s)\n", len(d.LocallyEdited), strings.Join(d.LocallyEdited, ", "))
	}
}

// formatProfileDriftInline renders "+added, -removed" diffs for a drifted profile.
func formatProfileDriftInline(added, removed []string) string {
	parts := make([]string, 0, len(added)+len(removed))
	for _, a := range added {
		parts = append(parts, "+"+a)
	}

	for _, r := range removed {
		parts = append(parts, "-"+r)
	}

	return strings.Join(parts, ", ")
}

// formatCommaInt formats an integer with thousands commas.
func formatCommaInt(n int) string {
	s := strconv.Itoa(n)

	prefix := ""
	if strings.HasPrefix(s, "-") {
		prefix = "-"
		s = s[1:]
	}

	if len(s) <= 3 {
		return prefix + s
	}

	var b strings.Builder
	b.WriteString(prefix)

	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		b.WriteByte(',')
	}

	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}

		b.WriteString(s[i : i+3])
	}

	return b.String()
}

// runProjects executes "ars projects [list]".
func runProjects(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 1 || (len(parsed.Positionals) == 1 && parsed.Positionals[0] != "list") {
		return &UsageError{
			Message: fmt.Sprintf("unknown projects subcommand %q", strings.Join(parsed.Positionals, " ")),
			Hint:    "Run 'ars projects' or 'ars projects list'.",
		}
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	res, err := inspect.Projects(ctx, homeDir)
	if err != nil {
		return mapInspectError(err)
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, res, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	return writeProjectsHuman(env.stdout, res)
}

// writeProjectsHuman renders the registered projects table and stale-entry hint.
func writeProjectsHuman(w io.Writer, res inspect.ProjectsResult) error {
	if len(res.Projects) == 0 {
		_, err := fmt.Fprintln(w, "No registered projects. Run 'ars init' inside a project directory.")

		return err
	}

	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	ew := &errWriter{w: tw}
	ew.println("PATH\tLAST SYNCED\tACTIVE\tSTATUS")

	for _, p := range res.Projects {
		activeCol, statusCol := formatProjectRowStatus(p)
		ew.printf("%s\t%s\t%s\t%s\n", p.Path, p.LastSynced, activeCol, statusCol)
	}

	if ew.err != nil {
		return ew.err
	}

	if err := tw.Flush(); err != nil {
		return err
	}

	out := &errWriter{w: w}
	if res.HasStale {
		out.println("Hint: Run 'ars doctor --fix' to prune stale project entries.")
	}

	if res.HasInvalid {
		out.println("Hint: Run 'ars doctor' to inspect invalid project manifests.")
	}

	return out.err
}

// formatProjectRowStatus returns the ACTIVE and STATUS columns for a project.
func formatProjectRowStatus(p inspect.ProjectStatus) (string, string) {
	if !p.Exists {
		return "missing", "missing"
	}

	if !p.Valid {
		return "invalid", "invalid"
	}

	if p.InSync {
		return strconv.Itoa(p.ActiveCount), "in sync"
	}

	return strconv.Itoa(p.ActiveCount), "out of sync"
}

// findOptionalProjectRootForCLI locates the enclosing project root if inside
// one, returning "" when outside a project.
func findOptionalProjectRootForCLI(global GlobalOptions) (string, error) {
	workDir, err := resolveWorkDir(global)
	if err != nil {
		return "", err
	}

	root, err := project.FindProjectRoot(workDir)
	if err != nil {
		if errors.Is(err, project.ErrNotInProject) {
			return "", nil
		}

		return "", &RuntimeError{Message: err.Error(), Err: err}
	}

	return root, nil
}

// mapInspectError translates internal/inspect and internal/project domain
// errors into CLI UsageError or RuntimeError values.
func mapInspectError(err error) error {
	if uErr, ok := errors.AsType[*inspect.UnknownSkillError](err); ok {
		return &UsageError{
			Message:     uErr.Error(),
			Suggestions: uErr.Suggestions,
		}
	}

	if fErr, ok := errors.AsType[*inspect.InvalidFilterError](err); ok {
		return &UsageError{
			Message: fErr.Message,
			Hint:    fErr.Hint,
		}
	}

	if fileErr, ok := errors.AsType[*inspect.InvalidSkillFileError](err); ok {
		return &UsageError{
			Message: fileErr.Error(),
		}
	}

	if dErr, ok := errors.AsType[*inspect.DanglingLinkedSkillError](err); ok {
		return &RuntimeError{
			Message: dErr.Error(),
			Hint:    "Fix the external target or run 'ars doctor' to diagnose.",
			Err:     dErr,
		}
	}

	if mErr, ok := errors.AsType[*inspect.MissingStoreDirError](err); ok {
		return &RuntimeError{
			Message: mErr.Error(),
			Hint:    "Run 'ars doctor' or 'ars sync --fetch' to restore the skill.",
			Err:     mErr,
		}
	}

	return mapProjectError(err)
}

// writeShowRawFile streams a contained skill file (or SKILL.md) to stdout.
func writeShowRawFile(w io.Writer, homeDir, skillName string, hasFileFlag bool, filePath string) error {
	relPath := "SKILL.md"
	if hasFileFlag {
		relPath = filePath
	}

	data, err := inspect.ReadSkillFile(homeDir, skillName, relPath)
	if err != nil {
		return mapInspectError(err)
	}

	_, err = w.Write(data)

	return err
}
