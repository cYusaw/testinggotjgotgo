// File cmd_budget.go implements the "ars budget" command, including profile
// and explicit skill scoping, stdin "-" handling, JSON output, ASCII progress
// bar rendering, per-skill share reporting, and heaviest-skill warnings.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"text/tabwriter"

	"github.com/not-lucky/ars/internal/budget"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	flagProfile           = "profile"
	flagIncludeReferences = "include-references"
	flagMax               = "max"
)

// budgetCommandSpec returns the commandSpec for "ars budget".
func budgetCommandSpec() commandSpec {
	return commandSpec{
		name:    "budget",
		summary: "Estimate metadata, body, and reference token overhead",
		usage:   "ars budget [skill...] [--profile|-p <p>...] [--all|-a] [--include-references] [--max <N>] [--strict]",
		flags: []FlagDef{
			{Long: flagProfile, Short: "p", Kind: FlagStringSlice, Usage: "Include skills from a named profile (repeatable)"},
			{Long: flagAll, Short: "a", Kind: FlagBool, Usage: "Estimate budget across all library skills"},
			{Long: flagIncludeReferences, Kind: FlagBool, Usage: "Include references/ files in token totals"},
			{Long: flagMax, Kind: FlagInt, Usage: "Override maximum metadata token threshold"},
			{Long: flagStrict, Kind: FlagBool, Usage: "Exit 3 when threshold is exceeded or store skills are missing"},
		},
		run: runBudget,
	}
}

// runBudget executes "ars budget".
func runBudget(_ context.Context, env *runEnv, parsed *ParsedFlags) error {
	profiles := parsed.StringSlices[flagProfile]
	allFlag := parsed.Bools[flagAll]
	includeRefs := parsed.Bools[flagIncludeReferences]
	strictFlag := parsed.Bools[flagStrict]
	maxOverride, hasMax := parsed.Ints[flagMax]

	if err := validateBudgetFlags(allFlag, profiles, parsed.Positionals, maxOverride, hasMax); err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	cfg, _, knownSkills, err := loadLibraryStateForCLI(homeDir)
	if err != nil {
		return err
	}

	targetSkills, sources, emptyStdin, err := resolveBudgetTargetSkills(
		env,
		cfg,
		allFlag,
		profiles,
		parsed.Positionals,
		knownSkills,
	)
	if err != nil {
		return err
	}

	if emptyStdin {
		if env.global.JSON {
			empty := budget.Result{
				IncludeReferences: includeRefs,
				Skills:            []budget.SkillUsage{},
				MissingStore:      []string{},
				MaxMetadataTokens: budget.ResolveMaxMetadataTokens(tokenBudgetConfig(cfg), maxOverride),
			}

			return WriteJSON(env.stdout, empty, env.stdoutIsTTY)
		}

		return nil
	}

	res, err := budget.Calculate(budget.Options{
		HomeDir:           homeDir,
		Skills:            targetSkills,
		TokenBudget:       tokenBudgetConfig(cfg),
		Sources:           sources,
		IncludeReferences: includeRefs,
		MaxOverride:       maxOverride,
	})
	if err != nil {
		return &RuntimeError{
			Message: err.Error(),
			Err:     err,
		}
	}

	if !env.global.Quiet {
		for _, warn := range res.Warnings {
			_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", warn)
		}
	}

	if err := writeBudgetOutput(env, res); err != nil {
		return err
	}

	if strictFlag && res.HasStrictFailure() {
		return &FindingsError{}
	}

	return nil
}

// validateBudgetFlags validates flag conflicts and value bounds before reading
// stdin or loading library state.
func validateBudgetFlags(allFlag bool, profiles, positionals []string, maxOverride int, hasMax bool) error {
	if hasMax && maxOverride <= 0 {
		return &UsageError{
			Message: fmt.Sprintf("--max must be a positive integer (got %d)", maxOverride),
			Hint:    "Pass a positive token limit such as --max 4000.",
		}
	}

	if allFlag && (len(positionals) > 0 || len(profiles) > 0) {
		return &UsageError{
			Message: "--all cannot be combined with explicit skill names or --profile",
			Hint:    "Pass --all alone, or specify skill names / --profile.",
		}
	}

	return nil
}

// resolveBudgetTargetSkills resolves the union of skills from --all,
// --profile, explicit skill arguments (or "-" stdin), or the current project's
// active skills when no explicit selector is given.
func resolveBudgetTargetSkills(
	env *runEnv,
	cfg *schema.Config,
	allFlag bool,
	profiles, positionals, knownSkills []string,
) ([]string, map[string]schema.SourceEntry, bool, error) {
	if allFlag {
		return knownSkills, nil, false, nil
	}

	if len(profiles) == 0 && len(positionals) == 0 {
		active, sources, err := resolveCurrentProjectSkills(env, cfg)
		if err != nil {
			return nil, nil, false, err
		}

		return active, sources, false, nil
	}

	profileSkills, err := resolveProfileSkills(cfg, profiles)
	if err != nil {
		return nil, nil, false, err
	}

	if len(positionals) == 0 {
		return profileSkills, nil, false, nil
	}

	explicit, err := ReadSkillNamesFromStdin(env.stdin, env.stdinIsTTY, positionals)
	if err != nil {
		if errors.Is(err, ErrEmptyStdinSelection) {
			if len(profiles) == 0 {
				return nil, nil, true, nil
			}

			return profileSkills, nil, false, nil
		}

		return nil, nil, false, err
	}

	if err := validateKnownSkills(explicit, knownSkills); err != nil {
		return nil, nil, false, err
	}

	combined := make([]string, 0, len(profileSkills)+len(explicit))
	combined = append(combined, profileSkills...)
	combined = append(combined, explicit...)

	return combined, nil, false, nil
}

// resolveProfileSkills validates each requested profile name against
// cfg.Profiles and returns the combined skill list.
func resolveProfileSkills(cfg *schema.Config, profiles []string) ([]string, error) {
	if len(profiles) == 0 {
		return nil, nil
	}

	available := slices.Sorted(maps.Keys(cfg.Profiles))

	var out []string

	for _, name := range profiles {
		skills, ok := cfg.Profiles[name]
		if !ok {
			return nil, &UsageError{
				Message:     fmt.Sprintf("unknown profile %q", name),
				Suggestions: naming.Suggest(name, available, 3),
			}
		}

		out = append(out, skills...)
	}

	return out, nil
}

// writeBudgetOutput writes budget results as JSON or human-readable output
// with an ASCII progress bar, per-skill share table, and threshold warnings.
func writeBudgetOutput(env *runEnv, res budget.Result) error {
	if env.global.JSON {
		return WriteJSON(env.stdout, res, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	bar := budget.FormatProgressBar(res.TotalMetadataTokens, res.MaxMetadataTokens, budget.DefaultBarWidth)
	if _, err := fmt.Fprintf(
		env.stdout,
		"Metadata budget: %d / %d tokens %s\n",
		res.TotalMetadataTokens,
		res.MaxMetadataTokens,
		bar,
	); err != nil {
		return fmt.Errorf("write budget header: %w", err)
	}

	if len(res.Skills) > 0 {
		if err := writeBudgetTable(env.stdout, res); err != nil {
			return err
		}
	}

	if res.Exceeded {
		writeBudgetExceededWarning(env.stderr, res)
	}

	return nil
}

// writeBudgetTable prints the per-skill token breakdown and totals using
// tabwriter alignment.
func writeBudgetTable(w io.Writer, res budget.Result) error {
	if _, err := fmt.Fprintln(w); err != nil {
		return fmt.Errorf("write budget table: %w", err)
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	if res.IncludeReferences {
		if _, err := fmt.Fprintln(tw, "SKILL\tMETADATA\tSHARE\tBODY\tREFERENCES"); err != nil {
			return fmt.Errorf("write budget header: %w", err)
		}
	} else {
		if _, err := fmt.Fprintln(tw, "SKILL\tMETADATA\tSHARE\tBODY"); err != nil {
			return fmt.Errorf("write budget header: %w", err)
		}
	}

	for _, s := range res.Skills {
		share := budget.SharePercent(s.MetadataTokens, res.TotalMetadataTokens)
		if err := writeBudgetRow(tw, s, share, res.IncludeReferences); err != nil {
			return err
		}
	}

	totalShare := budget.SharePercent(res.TotalMetadataTokens, res.TotalMetadataTokens)
	if res.IncludeReferences {
		if _, err := fmt.Fprintf(
			tw,
			"TOTAL\t%d\t%.1f%%\t%d\t%d\n",
			res.TotalMetadataTokens,
			totalShare,
			res.TotalBodyTokens,
			res.TotalReferenceTokens,
		); err != nil {
			return fmt.Errorf("write budget total: %w", err)
		}
	} else {
		if _, err := fmt.Fprintf(
			tw,
			"TOTAL\t%d\t%.1f%%\t%d\n",
			res.TotalMetadataTokens,
			totalShare,
			res.TotalBodyTokens,
		); err != nil {
			return fmt.Errorf("write budget total: %w", err)
		}
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush budget table: %w", err)
	}

	return nil
}

// writeBudgetRow writes a single skill row to the budget tabwriter.
func writeBudgetRow(w io.Writer, s budget.SkillUsage, share float64, includeRefs bool) error {
	if includeRefs {
		if _, err := fmt.Fprintf(w, "%s\t%d\t%.1f%%\t%d\t%d\n", s.Name, s.MetadataTokens, share, s.BodyTokens, s.ReferenceTokens); err != nil {
			return fmt.Errorf("write budget row: %w", err)
		}

		return nil
	}

	if _, err := fmt.Fprintf(w, "%s\t%d\t%.1f%%\t%d\n", s.Name, s.MetadataTokens, share, s.BodyTokens); err != nil {
		return fmt.Errorf("write budget row: %w", err)
	}

	return nil
}

// writeBudgetExceededWarning writes a threshold warning and lists the heaviest
// skills to stderr when total metadata tokens exceed the threshold.
func writeBudgetExceededWarning(w io.Writer, res budget.Result) {
	_, _ = fmt.Fprintf(
		w,
		"warning: metadata token budget exceeded (%d > %d)\n",
		res.TotalMetadataTokens,
		res.MaxMetadataTokens,
	)

	heaviest := budget.HeaviestSkills(res.Skills, 5)
	if len(heaviest) == 0 {
		return
	}

	_, _ = fmt.Fprintln(w, "Heaviest skills:")

	for _, s := range heaviest {
		share := budget.SharePercent(s.MetadataTokens, res.TotalMetadataTokens)
		_, _ = fmt.Fprintf(w, "  %s: %d tokens (%.1f%%)\n", s.Name, s.MetadataTokens, share)
	}
}
