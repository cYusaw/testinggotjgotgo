// File cmd_find.go implements the "ars find" command for searching the public
// skills.sh directory and optionally installing selected skills via library.Add.

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skillssh"
	"github.com/not-lucky/ars/internal/syncer"
)

const (
	cmdFindName     = "find"
	flagOwner       = "owner"
	flagLimit       = "limit"
	flagUninstalled = "uninstalled"
	flagAdd         = "add"
)

// findJSONOutput defines the machine-readable schema for "ars find --json".
type findJSONOutput struct {
	Query   string                 `json:"query"`
	Results []skillssh.SkillResult `json:"results"`
}

// findCommandSpec returns the commandSpec for "ars find".
func findCommandSpec() commandSpec {
	return commandSpec{
		name:    cmdFindName,
		summary: "Search the public skills.sh directory",
		usage:   "ars find <query> [--owner <owner>] [--limit <N>] [--uninstalled] [--add] [--enable]",
		flags: []FlagDef{
			{
				Long:  flagOwner,
				Kind:  FlagString,
				Usage: "Filter results to a specific GitHub owner (case-insensitive)",
			},
			{
				Long:  flagLimit,
				Kind:  FlagInt,
				Usage: "Maximum number of results to display (1-50, default 10)",
			},
			{
				Long:  flagUninstalled,
				Kind:  FlagBool,
				Usage: "Hide skills already installed in the local library",
			},
			{
				Long:  flagAdd,
				Kind:  FlagBool,
				Usage: "Interactively select and install matching skills (TTY only)",
			},
			{
				Long:  flagEnable,
				Short: "e",
				Kind:  FlagBool,
				Usage: "Enable installed skill(s) in the current project (requires --add)",
			},
		},
		run: runFind,
	}
}

// runFind handles "ars find <query>".
func runFind(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	query, owner, limit, addMode, enable, err := parseFindArgs(env, parsed)
	if err != nil {
		return err
	}

	client, err := skillssh.NewClient(skillssh.ClientOptions{
		BaseURL: os.Getenv(skillssh.EnvBaseURL),
		Timeout: os.Getenv(skillssh.EnvHTTPTimeout),
	})
	if err != nil {
		return mapFindError(err)
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	lock, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		return &RuntimeError{Message: fmt.Sprintf("read lock.json: %v", err), Err: err}
	}

	res, err := client.Search(ctx, skillssh.SearchOptions{
		Query:       query,
		Owner:       owner,
		Limit:       limit,
		Uninstalled: parsed.Bools[flagUninstalled],
		Lock:        lock,
	})
	if err != nil {
		return mapFindError(err)
	}

	if res.TruncatedFromTop50 && !env.global.Quiet && !env.global.JSON {
		_, _ = fmt.Fprintln(env.stderr, "note: results were filtered from the top 50 upstream matches on skills.sh")
	}

	if env.global.JSON {
		out := findJSONOutput{
			Query:   res.Query,
			Results: res.Results,
		}
		if out.Results == nil {
			out.Results = []skillssh.SkillResult{}
		}

		return WriteJSON(env.stdout, out, env.stdoutIsTTY)
	}

	if addMode {
		return runFindInteractiveAdd(ctx, env, homeDir, res, parsed.Bools[flagUninstalled], enable)
	}

	return writeFindHuman(env, res, parsed.Bools[flagUninstalled])
}

// parseFindArgs validates positional arguments, flags, and mode combinations.
func parseFindArgs(env *runEnv, parsed *ParsedFlags) (string, string, int, bool, bool, error) {
	if len(parsed.Positionals) != 1 || strings.TrimSpace(parsed.Positionals[0]) == "" {
		return "", "", 0, false, false, &UsageError{
			Message: "find requires a non-empty <query> argument",
			Hint:    "usage: ars find <query> [--owner <owner>] [--limit <N>] [--uninstalled] [--add] [--enable]",
		}
	}

	owner, err := requireNonEmptyOptionalFlag(parsed, flagOwner, "pass a non-empty GitHub owner name")
	if err != nil {
		return "", "", 0, false, false, err
	}

	limit := skillssh.DefaultLimit
	if v, ok := parsed.Ints[flagLimit]; ok {
		limit = v
		if limit < skillssh.MinLimit || limit > skillssh.MaxLimit {
			return "", "", 0, false, false, &UsageError{
				Message: fmt.Sprintf("--limit must be between %d and %d (got %d)", skillssh.MinLimit, skillssh.MaxLimit, limit),
				Hint:    "pass an integer between 1 and 50",
			}
		}
	}

	addMode := parsed.Bools[flagAdd]
	enable := parsed.Bools[flagEnable]

	if enable && !addMode {
		return "", "", 0, false, false, &UsageError{
			Message: "--enable can only be used together with --add",
			Hint:    "pass --add --enable in an interactive terminal",
		}
	}

	if addMode && env.global.JSON {
		return "", "", 0, false, false, &UsageError{
			Message: "--add cannot be combined with --json",
			Hint:    "omit --json to install interactively, or run 'ars add <url> --yes --json'",
		}
	}

	if addMode && !env.stdinIsTTY {
		return "", "", 0, false, false, &UsageError{
			Message: "--add requires an interactive terminal (TTY)",
			Hint:    "run 'ars find <query>' and install directly via 'ars add <url> --yes'",
		}
	}

	return strings.TrimSpace(parsed.Positionals[0]), owner, limit, addMode, enable, nil
}

// mapFindError translates skillssh package errors into stable CLI exit codes.
func mapFindError(err error) error {
	if cfgErr, ok := errors.AsType[*skillssh.ConfigError](err); ok {
		return &UsageError{
			Message: cfgErr.Message,
			Hint:    cfgErr.Hint,
		}
	}

	if searchErr, ok := errors.AsType[*skillssh.SearchError](err); ok {
		return &RuntimeError{
			Message: searchErr.Error(),
			Hint:    skillssh.FallbackHint,
			Err:     searchErr,
		}
	}

	return &RuntimeError{
		Message: err.Error(),
		Hint:    skillssh.FallbackHint,
		Err:     err,
	}
}

// writeFindHuman renders search results in human-readable form.
func writeFindHuman(env *runEnv, res *skillssh.SearchResult, uninstalledOnly bool) error {
	if env.global.Quiet {
		return nil
	}

	if len(res.Results) == 0 {
		return writeFindEmpty(env, res.Query, uninstalledOnly)
	}

	for _, item := range res.Results {
		badge := ""
		if item.Installed {
			badge = " [installed]"
		}

		if _, err := fmt.Fprintf(
			env.stdout,
			"%s  %s  (%s)%s\n  %s\n  ars add %s\n",
			item.Name,
			item.Source,
			formatInstallCount(item.Installs),
			badge,
			item.URL,
			item.URL,
		); err != nil {
			return fmt.Errorf("write find output: %w", err)
		}
	}

	return nil
}

// runFindInteractiveAdd opens the shared multi-select picker over search
// results and delegates each selected skill to library.Add.
func runFindInteractiveAdd(
	ctx context.Context,
	env *runEnv,
	homeDir string,
	res *skillssh.SearchResult,
	uninstalledOnly bool,
	enable bool,
) error {
	if len(res.Results) == 0 {
		return writeFindEmpty(env, res.Query, uninstalledOnly)
	}

	items := buildFindPickerItems(res)

	selections, err := runPickerWithScanner(env.scanner(), env.stderr, items, PickerOptions{
		Title:       fmt.Sprintf("Select skills to install for %q", res.Query),
		MultiSelect: true,
	})
	if err != nil {
		return err
	}

	workDir, err := resolveWorkDir(env.global)
	if err != nil {
		return err
	}

	projectRoot, err := optionalProjectRoot(env.global, true)
	if err != nil {
		return err
	}

	worstCode := ExitOK

	for _, sel := range selections {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		chosen := res.Results[sel.Index]

		itemCode, aborted := addSelectedSkill(ctx, env, homeDir, workDir, projectRoot, chosen.URL, enable)
		if aborted {
			return &AbortError{}
		}

		if itemCode == ExitSIGINT || itemCode == ExitSIGTERM {
			return &reportedExitError{code: itemCode}
		}

		worstCode = mergeFindAddExitCode(worstCode, itemCode)
	}

	if worstCode != ExitOK {
		return &reportedExitError{code: worstCode}
	}

	return nil
}

// addSelectedSkill installs a single skill chosen from the find picker via
// library.Add, reporting per-item errors immediately so remaining selections
// can still proceed unless the user explicitly aborts.
func addSelectedSkill(
	ctx context.Context,
	env *runEnv,
	homeDir, workDir, projectRoot, sourceURL string,
	enable bool,
) (int, bool) {
	addOpts := library.AddOptions{
		HomeDir:     homeDir,
		RawSource:   sourceURL,
		Cwd:         workDir,
		ProjectRoot: projectRoot,
		Enable:      enable,
		Yes:         env.global.Yes,
		DryRun:      env.global.DryRun,
		ReviewRemote: func(review library.RemoteReviewSummary) error {
			return promptRemoteReview(env, review)
		},
	}

	syntheticParsed := &ParsedFlags{
		Positionals: []string{sourceURL},
		Bools:       map[string]bool{flagEnable: enable},
	}

	addRes, addErr := syncer.Add(ctx, addOpts)
	if addErr != nil {
		if _, ok := errors.AsType[*AbortError](addErr); ok {
			return ExitFindings, true
		}

		var mapped error
		if hasPartialAddResult(addRes) {
			mapped = handlePartialAddError(env, syntheticParsed, homeDir, addRes, addErr)
		} else {
			mapped = handleAddError(env, syntheticParsed, addErr)
		}

		return handleCommandError(ctx, env, mapped, false), false
	}

	enableOut, enableErr := applyAddEnableForCLI(ctx, homeDir, projectRoot, enable, env.global.DryRun, addSkillNames(addRes), addSkillKinds(addRes))
	if enableErr != nil {
		return handleCommandError(ctx, env, handleAddError(env, syntheticParsed, enableErr), false), false
	}

	if writeErr := writeAddOutput(env, homeDir, addRes, enableOut); writeErr != nil {
		return handleCommandError(ctx, env, writeErr, false), false
	}

	return ExitOK, false
}

// mergeFindAddExitCode retains the highest-severity non-zero exit code across
// multiple selected installs (signal > ExitRuntime > ExitUsage > ExitFindings > ExitOK).
func mergeFindAddExitCode(current, next int) int {
	if next == ExitOK {
		return current
	}

	if current == ExitOK {
		return next
	}

	if next == ExitSIGINT || next == ExitSIGTERM {
		return next
	}

	if current == ExitSIGINT || current == ExitSIGTERM {
		return current
	}

	if current == ExitRuntime || next == ExitRuntime {
		return ExitRuntime
	}

	if current == ExitUsage || next == ExitUsage {
		return ExitUsage
	}

	return next
}

// writeFindEmpty prints the empty-result message for find unless quiet.
func writeFindEmpty(env *runEnv, query string, uninstalledOnly bool) error {
	if env.global.Quiet {
		return nil
	}

	if uninstalledOnly {
		_, err := fmt.Fprintf(env.stdout, "No uninstalled skills found matching %q.\n", query)

		return err
	}

	_, err := fmt.Fprintf(env.stdout, "No skills found matching %q.\n", query)

	return err
}

// buildFindPickerItems converts search results into picker display entries.
func buildFindPickerItems(res *skillssh.SearchResult) []PickerItem {
	items := make([]PickerItem, 0, len(res.Results))
	for _, r := range res.Results {
		badge := ""
		if r.Installed {
			badge = "[installed]"
		}

		items = append(items, PickerItem{
			Name:  r.Name,
			Badge: badge,
			Meta:  fmt.Sprintf("%s (%s)", r.Source, formatInstallCount(r.Installs)),
		})
	}

	return items
}

// formatInstallCount formats an install count with singular/plural grammar.
func formatInstallCount(n int) string {
	if n == 1 {
		return "1 install"
	}

	return fmt.Sprintf("%d installs", n)
}
