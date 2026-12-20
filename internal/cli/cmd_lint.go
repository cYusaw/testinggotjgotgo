// File cmd_lint.go implements the "ars lint" command, including rule/ignore
// filtering, stdin "-" handling, library skill discovery, JSON output, and
// grouped human-readable reporting.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	flagAll    = "all"
	flagRule   = "rule"
	flagIgnore = "ignore"
	flagFix    = "fix"
	flagStrict = "strict"
)

// lintCommandSpec returns the commandSpec for "ars lint".
func lintCommandSpec() commandSpec {
	return commandSpec{
		name:    "lint",
		summary: "Validate skill frontmatter, links, scripts, and overlap",
		usage:   "ars lint [skill...] [--all|-a] [--rule <id>...] [--ignore <id>...] [--fix] [--strict]",
		flags: []FlagDef{
			{Long: flagAll, Short: "a", Kind: FlagBool, Usage: "Lint all skills in the library"},
			{Long: flagRule, Kind: FlagStringSlice, Usage: "Run only the specified lint rule ID (repeatable)"},
			{Long: flagIgnore, Kind: FlagStringSlice, Usage: "Skip the specified lint rule ID (repeatable)"},
			{Long: flagFix, Kind: FlagBool, Usage: "Apply safe local fixes (chmod +x on authored/local scripts)"},
			{Long: flagStrict, Kind: FlagBool, Usage: "Treat warnings as blocking (exit 3)"},
		},
		run: runLint,
	}
}

// runLint executes "ars lint".
func runLint(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	rules := parsed.StringSlices[flagRule]
	ignore := parsed.StringSlices[flagIgnore]
	allFlag := parsed.Bools[flagAll]
	fixFlag := parsed.Bools[flagFix]
	strictFlag := parsed.Bools[flagStrict]

	if err := validateLintFlags(rules, ignore, allFlag, parsed.Positionals); err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	cfg, lockFile, knownSkills, err := loadLibraryStateForCLI(homeDir)
	if err != nil {
		return err
	}

	targetSkills, sources, emptyStdin, err := resolveLintTargetSkills(
		env,
		cfg,
		allFlag,
		parsed.Positionals,
		knownSkills,
	)
	if err != nil {
		return err
	}

	if emptyStdin {
		if env.global.JSON {
			empty := lint.Result{
				DryRun:   env.global.DryRun,
				Findings: []lint.Finding{},
			}

			return WriteJSON(env.stdout, empty, env.stdoutIsTTY)
		}

		return nil
	}

	res, err := lint.Run(ctx, lint.Options{
		HomeDir:  homeDir,
		Skills:   targetSkills,
		Config:   cfg,
		LockFile: lockFile,
		Sources:  sources,
		Rules:    rules,
		Ignore:   ignore,
		Fix:      fixFlag,
		DryRun:   env.global.DryRun,
	})
	if err != nil {
		return mapLintError(err)
	}

	if fixFlag && !env.global.DryRun && len(res.FixTargets) > 0 {
		libTargets := make([]library.ScriptFixTarget, len(res.FixTargets))
		for i, t := range res.FixTargets {
			libTargets[i] = library.ScriptFixTarget{Skill: t.Skill, File: t.File}
		}

		fixedLib, fixErr := library.FixScriptPermissions(ctx, homeDir, libTargets, nil)
		if fixErr != nil {
			return mapLintError(fixErr)
		}

		fixed := make(map[lint.ScriptFixTarget]bool, len(fixedLib))
		for k, v := range fixedLib {
			fixed[lint.ScriptFixTarget{Skill: k.Skill, File: k.File}] = v
		}

		lint.MarkFixed(&res, fixed)
	}

	if fixFlag && env.global.Verbose && !env.global.Quiet {
		writeLintVerboseFixLog(env.stderr, homeDir, lockFile, res)
	}

	if err := writeLintOutput(env, res); err != nil {
		return err
	}

	if res.HasBlockingFindings(strictFlag) {
		return &FindingsError{}
	}

	return nil
}

// validateLintFlags validates rule/ignore filters and positional/scope
// combinations before reading stdin or loading library state.
func validateLintFlags(rules, ignore []string, allFlag bool, positionals []string) error {
	if err := lint.ValidateRuleFilters(rules, ignore); err != nil {
		return mapLintError(err)
	}

	if allFlag && len(positionals) > 0 {
		return &UsageError{
			Message: "--all cannot be combined with explicit skill names",
			Hint:    "Pass either --all or specific skill names.",
		}
	}

	return nil
}

// resolveLintTargetSkills determines which skills to lint (falling back to the
// current project's active skills when neither --all nor explicit skills are
// provided) and returns any manifest sources for missing-from-store hints.
func resolveLintTargetSkills(
	env *runEnv,
	cfg *schema.Config,
	allFlag bool,
	positionals, knownSkills []string,
) ([]string, map[string]schema.SourceEntry, bool, error) {
	if allFlag {
		return knownSkills, nil, false, nil
	}

	if len(positionals) == 0 {
		active, sources, err := resolveCurrentProjectSkills(env, cfg)
		if err != nil {
			return nil, nil, false, err
		}

		return active, sources, false, nil
	}

	names, err := ReadSkillNamesFromStdin(env.stdin, env.stdinIsTTY, positionals)
	if err != nil {
		if errors.Is(err, ErrEmptyStdinSelection) {
			return nil, nil, true, nil
		}

		return nil, nil, false, err
	}

	if err := validateKnownSkills(names, knownSkills); err != nil {
		return nil, nil, false, err
	}

	return names, nil, false, nil
}

// resolveCurrentProjectSkills locates the enclosing ars.json and returns its
// resolved active skills and source map.
func resolveCurrentProjectSkills(env *runEnv, cfg *schema.Config) ([]string, map[string]schema.SourceEntry, error) {
	projectRoot, err := findProjectRootForCLI(env.global)
	if err != nil {
		if usageErr, ok := errors.AsType[*UsageError](err); ok && usageErr.Hint == "Run 'ars init'" {
			usageErr.Hint = "Run 'ars init'. Specify skill names, --all, or run inside an initialized project."
		}

		return nil, nil, err
	}

	m, err := schema.LoadManifest(filepath.Join(projectRoot, project.ManifestFilename))
	if err != nil {
		return nil, nil, &RuntimeError{Message: err.Error(), Err: err}
	}

	res := project.ResolveActive(m, cfg)

	return res.Active, m.Sources, nil
}

// loadLibraryStateForCLI loads config.json, lock.json, and discovers all known
// library skill names from store/ and lock.json.
func loadLibraryStateForCLI(homeDir string) (*schema.Config, *schema.LockFile, []string, error) {
	cfg, err := loadConfigForCLI(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return nil, nil, nil, err
	}

	lockFile, err := loadLockFileForCLI(filepath.Join(homeDir, "lock.json"))
	if err != nil {
		return nil, nil, nil, err
	}

	known, err := discoverLibrarySkills(filepath.Join(homeDir, "store"), lockFile)
	if err != nil {
		return nil, nil, nil, err
	}

	return cfg, lockFile, known, nil
}

// loadLockFileForCLI loads lock.json and maps schema/IO errors to RuntimeError.
func loadLockFileForCLI(path string) (*schema.LockFile, error) {
	lf, err := schema.LoadLockFile(path)
	if err != nil {
		return nil, &RuntimeError{
			Message: err.Error(),
			Err:     err,
		}
	}

	return lf, nil
}

// discoverLibrarySkills returns the sorted union of skill directory names in
// storeDir and skill keys recorded in lockFile.
func discoverLibrarySkills(storeDir string, lockFile *schema.LockFile) ([]string, error) {
	seen := make(map[string]struct{})

	for name := range lockFile.Skills {
		seen[name] = struct{}{}
	}

	entries, err := os.ReadDir(storeDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, &RuntimeError{
			Message: fmt.Sprintf("read store directory %s: %v", storeDir, err),
			Err:     err,
		}
	}

	for _, entry := range entries {
		name := entry.Name()
		if len(name) > 0 && name[0] == '.' {
			continue
		}

		seen[name] = struct{}{}
	}

	skills := make([]string, 0, len(seen))
	for name := range seen {
		skills = append(skills, name)
	}

	slices.Sort(skills)

	return skills, nil
}

// validateKnownSkills verifies that every requested skill exists in
// knownSkills, returning a UsageError with fuzzy suggestions on the first
// unknown skill.
func validateKnownSkills(requested, knownSkills []string) error {
	knownSet := make(map[string]struct{}, len(knownSkills))
	for _, s := range knownSkills {
		knownSet[s] = struct{}{}
	}

	for _, name := range requested {
		if _, ok := knownSet[name]; !ok {
			return &UsageError{
				Message:     fmt.Sprintf("unknown skill %q", name),
				Suggestions: naming.Suggest(name, knownSkills, 3),
			}
		}
	}

	return nil
}

// mapLintError translates internal/lint errors into CLI UsageError or
// RuntimeError values.
func mapLintError(err error) error {
	if errors.Is(err, lint.ErrRuleFilterConflict) {
		return &UsageError{
			Message: err.Error(),
			Hint:    "Use either --rule or --ignore, not both.",
		}
	}

	if ruleErr, ok := errors.AsType[*lint.UnknownRuleError](err); ok {
		return &UsageError{
			Message:     ruleErr.Error(),
			Suggestions: ruleErr.Suggestions,
		}
	}

	return &RuntimeError{
		Message: err.Error(),
		Err:     err,
	}
}

// writeLintOutput writes lint results as JSON or grouped human-readable text.
func writeLintOutput(env *runEnv, res lint.Result) error {
	if env.global.JSON {
		return WriteJSON(env.stdout, res, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	if len(res.Findings) == 0 {
		if _, err := fmt.Fprintln(env.stdout, "No lint issues found."); err != nil {
			return fmt.Errorf("write lint output: %w", err)
		}

		return nil
	}

	return writeGroupedFindings(env.stdout, res)
}

// writeGroupedFindings formats lint findings grouped by skill with file, line,
// severity, rule ID, message, fixed status, and hint.
func writeGroupedFindings(w io.Writer, res lint.Result) error {
	currentSkill := ""
	fixedCount := 0

	for _, f := range res.Findings {
		if f.Skill != currentSkill {
			if currentSkill != "" {
				if _, err := fmt.Fprintln(w); err != nil {
					return fmt.Errorf("write lint output: %w", err)
				}
			}

			currentSkill = f.Skill
			if _, err := fmt.Fprintf(w, "%s\n", currentSkill); err != nil {
				return fmt.Errorf("write lint output: %w", err)
			}
		}

		if f.Fixed {
			fixedCount++
		}

		if err := writeFindingLine(w, f); err != nil {
			return err
		}
	}

	summary := fmt.Sprintf(
		"\nSummary: %d error(s), %d warning(s), %d info",
		res.ErrorCount,
		res.WarningCount,
		res.InfoCount,
	)
	if fixedCount > 0 {
		summary += fmt.Sprintf(" (%d fixed)", fixedCount)
	}

	if res.DryRun {
		summary += " [dry-run]"
	}

	if _, err := fmt.Fprintln(w, summary); err != nil {
		return fmt.Errorf("write lint summary: %w", err)
	}

	return nil
}

// writeFindingLine writes a single formatted lint finding and its hint.
func writeFindingLine(w io.Writer, f lint.Finding) error {
	loc := formatFindingLocation(f.File, f.Line)
	status := ""

	if f.Fixed {
		status = " [fixed]"
	}

	if loc != "" {
		if _, err := fmt.Fprintf(w, "  [%s] %s (%s): %s%s\n", f.Severity, f.Rule, loc, f.Message, status); err != nil {
			return fmt.Errorf("write finding: %w", err)
		}
	} else {
		if _, err := fmt.Fprintf(w, "  [%s] %s: %s%s\n", f.Severity, f.Rule, f.Message, status); err != nil {
			return fmt.Errorf("write finding: %w", err)
		}
	}

	if f.Hint != "" {
		if _, err := fmt.Fprintf(w, "    Hint: %s\n", f.Hint); err != nil {
			return fmt.Errorf("write finding hint: %w", err)
		}
	}

	return nil
}

// formatFindingLocation formats file and optional 1-indexed line number.
func formatFindingLocation(file string, line int) string {
	if file == "" {
		return ""
	}

	if line > 0 {
		return fmt.Sprintf("%s:%d", file, line)
	}

	return file
}

// writeLintVerboseFixLog emits verbose stderr diagnostics describing each
// chmod +x mutation applied (or planned/skipped) during "ars lint --fix".
func writeLintVerboseFixLog(w io.Writer, homeDir string, lockFile *schema.LockFile, res lint.Result) {
	for _, f := range res.Findings {
		if f.Rule != lint.RuleScriptNotExecutable {
			continue
		}

		scriptPath := filepath.Join(homeDir, "store", f.Skill, f.File)
		switch {
		case f.Fixed:
			_, _ = fmt.Fprintf(w, "verbose: chmod +x %s\n", scriptPath)
		case res.DryRun && isLocalFixableSkill(lockFile, f.Skill):
			_, _ = fmt.Fprintf(w, "verbose: [dry-run] would chmod +x %s\n", scriptPath)
		default:
			_, _ = fmt.Fprintf(w, "verbose: skipped chmod +x %s (skill is not authored or local)\n", scriptPath)
		}
	}
}

// isLocalFixableSkill reports whether lockFile tracks skillName as authored or local.
func isLocalFixableSkill(lockFile *schema.LockFile, skillName string) bool {
	if lockFile == nil {
		return false
	}

	entry, ok := lockFile.Skills[skillName]
	if !ok {
		return false
	}

	return entry.Kind == schema.KindAuthored || entry.Kind == schema.KindLocal
}
