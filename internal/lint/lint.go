// Package lint implements skill validation rules, smoothed TF-IDF trigger
// overlap detection, and safe local autofixes for ars skills.
package lint

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

// Rule ID constants matching naming.AllLintRuleIDs.
const (
	RuleMissingFromStore    = "missing-from-store"
	RuleMissingSkillMD      = "missing-skill-md"
	RuleInvalidFrontmatter  = "invalid-frontmatter"
	RuleMissingField        = "missing-field"
	RuleNameMismatch        = "name-mismatch"
	RuleDescriptionLength   = "description-length"
	RuleBrokenLink          = "broken-link"
	RuleScriptNotExecutable = "script-not-executable"
	RuleOverlappingTrigger  = "overlapping-trigger"
	RuleBodyTooLong         = "body-too-long"
)

// Severity classifies the impact level of a lint finding.
type Severity string

// Supported lint finding severities.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// ErrRuleFilterConflict is returned when both --rule and --ignore are provided.
var ErrRuleFilterConflict = errors.New("--rule and --ignore are mutually exclusive")

// UnknownRuleError is returned when a caller specifies an unrecognized lint
// rule ID.
type UnknownRuleError struct {
	Rule        string
	Suggestions []string
}

// Error implements the error interface.
func (e *UnknownRuleError) Error() string {
	return fmt.Sprintf("unknown lint rule %q", e.Rule)
}

// Finding describes a single lint issue discovered in a skill.
type Finding struct {
	Skill    string   `json:"skill"`
	Rule     string   `json:"rule"`
	Severity Severity `json:"severity"`
	File     string   `json:"file"`
	Line     int      `json:"line"`
	Message  string   `json:"message"`
	Hint     string   `json:"hint"`
	Fixed    bool     `json:"fixed"`
}

// ScriptFixTarget identifies a non-executable script eligible for execute-bit
// repair by the caller.
type ScriptFixTarget struct {
	Skill string
	File  string
}

// Result holds the complete output of a lint run.
type Result struct {
	DryRun       bool              `json:"dryRun"`
	Findings     []Finding         `json:"findings"`
	ErrorCount   int               `json:"errorCount"`
	WarningCount int               `json:"warningCount"`
	InfoCount    int               `json:"infoCount"`
	FixTargets   []ScriptFixTarget `json:"-"`
}

// MarkFixed marks matching script-not-executable findings as fixed and
// recalculates blocking finding counts.
func MarkFixed(res *Result, fixed map[ScriptFixTarget]bool) {
	if res == nil || len(fixed) == 0 {
		return
	}

	for i := range res.Findings {
		if res.Findings[i].Rule != RuleScriptNotExecutable {
			continue
		}

		if fixed[ScriptFixTarget{Skill: res.Findings[i].Skill, File: res.Findings[i].File}] {
			res.Findings[i].Fixed = true
		}
	}

	rebuilt := buildResult(res.DryRun, res.Findings)
	res.ErrorCount = rebuilt.ErrorCount
	res.WarningCount = rebuilt.WarningCount
	res.InfoCount = rebuilt.InfoCount
}

// HasBlockingFindings reports whether the lint run contains unfixed errors (or
// unfixed warnings when strict is true).
func (r Result) HasBlockingFindings(strict bool) bool {
	return r.ErrorCount > 0 || (strict && r.WarningCount > 0)
}

// Options configures a lint run.
type Options struct {
	HomeDir         string
	Skills          []string
	LintConfig      *schema.LintConfig
	LockFile        *schema.LockFile
	Sources         map[string]schema.SourceEntry
	Rules           []string
	Ignore          []string
	DryRun          bool
	SingleSkillMode bool
	Now             func() time.Time
}

// resolvedThresholds holds effective lint thresholds derived from config.json
// and built-in defaults.
type resolvedThresholds struct {
	maxDescriptionChars int
	maxBodyLines        int
	overlapThreshold    float64
	activeRules         map[string]bool
}

// ValidateRuleFilters validates rule and ignore lists against the canonical
// lint rule registry and rejects mutually exclusive combinations.
func ValidateRuleFilters(rules, ignore []string) error {
	if len(rules) > 0 && len(ignore) > 0 {
		return ErrRuleFilterConflict
	}

	allRules := naming.AllLintRuleIDs()

	for _, id := range rules {
		if !naming.IsValidLintRuleID(id) {
			return &UnknownRuleError{
				Rule:        id,
				Suggestions: naming.Suggest(id, allRules, 3),
			}
		}
	}

	for _, id := range ignore {
		if !naming.IsValidLintRuleID(id) {
			return &UnknownRuleError{
				Rule:        id,
				Suggestions: naming.Suggest(id, allRules, 3),
			}
		}
	}

	return nil
}

// Run executes all active lint rules over opts.Skills in read-only mode,
// returning findings and any eligible ScriptFixTarget items for callers.
func Run(ctx context.Context, opts Options) (Result, error) {
	if err := ValidateRuleFilters(opts.Rules, opts.Ignore); err != nil {
		return Result{}, err
	}

	cfg, lockFile, err := loadLintInputs(opts)
	if err != nil {
		return Result{}, err
	}

	thresholds := resolveThresholds(cfg, opts.Rules, opts.Ignore)
	storeDir := filepath.Join(opts.HomeDir, "store")

	findings, docs, fixTargets, err := collectSkillFindings(ctx, storeDir, lockFile, opts, thresholds)
	if err != nil {
		return Result{}, err
	}

	if !opts.SingleSkillMode && thresholds.activeRules[RuleOverlappingTrigger] && len(docs) >= 2 {
		findings = append(findings, findOverlappingTriggers(docs, thresholds.overlapThreshold)...)
	}

	out := buildResult(opts.DryRun, findings)
	if len(fixTargets) > 0 {
		out.FixTargets = make([]ScriptFixTarget, len(fixTargets))
		for i, t := range fixTargets {
			out.FixTargets[i] = ScriptFixTarget{Skill: t.skillName, File: t.relPath}
		}
	}

	return out, nil
}

// loadLintInputs resolves lint config and loads lock.json when omitted.
func loadLintInputs(opts Options) (*schema.LintConfig, *schema.LockFile, error) {
	cfg := opts.LintConfig

	lockFile := opts.LockFile
	if lockFile != nil {
		return cfg, lockFile, nil
	}

	loaded, err := schema.LoadLockFile(filepath.Join(opts.HomeDir, schema.LockFilename))
	if err != nil {
		return nil, nil, fmt.Errorf("load lockfile: %w", err)
	}

	return cfg, loaded, nil
}

// collectSkillFindings runs single-skill lint checks across all deduplicated
// skills in opts.
func collectSkillFindings(
	ctx context.Context,
	storeDir string,
	lockFile *schema.LockFile,
	opts Options,
	thresholds resolvedThresholds,
) ([]Finding, []overlapDoc, []scriptFixTarget, error) {
	var (
		findings   []Finding
		docs       []overlapDoc
		fixTargets []scriptFixTarget
	)

	storeReader, err := fsx.OpenStoreReader(storeDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil, fmt.Errorf("open store directory: %w", err)
	}

	defer func() {
		if storeReader != nil {
			_ = storeReader.Close()
		}
	}()

	for _, skillName := range dedupSortedSkills(opts.Skills) {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}

		outcome, err := lintSingleSkill(skillLintInput{
			skillName:   skillName,
			storeDir:    storeDir,
			storeReader: storeReader,
			lockFile:    lockFile,
			sources:     opts.Sources,
			thresholds:  thresholds,
		})
		if err != nil {
			return nil, nil, nil, err
		}

		findings = append(findings, outcome.findings...)
		if outcome.hasDescription {
			docs = append(docs, overlapDoc{
				skill:           skillName,
				description:     outcome.description,
				descriptionLine: outcome.descriptionLine,
			})
		}

		fixTargets = append(fixTargets, outcome.fixTargets...)
	}

	return findings, docs, fixTargets, nil
}

// resolveThresholds computes effective thresholds and active rule map from
// config and transient CLI flags.
func resolveThresholds(lintCfg *schema.LintConfig, rules, ignore []string) resolvedThresholds {
	th := resolvedThresholds{
		maxDescriptionChars: schema.DefaultMaxDescriptionChars,
		maxBodyLines:        schema.DefaultMaxBodyLines,
		overlapThreshold:    schema.DefaultOverlapThreshold,
		activeRules:         make(map[string]bool),
	}

	var cfgIgnore []string

	if lintCfg != nil {
		if lintCfg.MaxDescriptionChars != nil {
			th.maxDescriptionChars = *lintCfg.MaxDescriptionChars
		}

		if lintCfg.MaxBodyLines != nil {
			th.maxBodyLines = *lintCfg.MaxBodyLines
		}

		if lintCfg.OverlapThreshold != nil {
			th.overlapThreshold = *lintCfg.OverlapThreshold
		}

		if lintCfg.IgnoreRules != nil {
			cfgIgnore = *lintCfg.IgnoreRules
		}
	}

	if len(rules) > 0 {
		for _, id := range rules {
			th.activeRules[id] = true
		}

		return th
	}

	for _, id := range naming.AllLintRuleIDs() {
		th.activeRules[id] = true
	}

	for _, id := range cfgIgnore {
		delete(th.activeRules, id)
	}

	for _, id := range ignore {
		delete(th.activeRules, id)
	}

	return th
}

// dedupSortedSkills returns a sorted, deduplicated copy of skills.
func dedupSortedSkills(skills []string) []string {
	if len(skills) == 0 {
		return nil
	}

	out := slices.Clone(skills)
	slices.Sort(out)

	return slices.Compact(out)
}

// buildResult sorts findings deterministically and tallies unfixed counts.
func buildResult(dryRun bool, findings []Finding) Result {
	if findings == nil {
		findings = []Finding{}
	}

	slices.SortFunc(findings, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(a.Skill, b.Skill),
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Rule, b.Rule),
			cmp.Compare(a.Message, b.Message),
		)
	})

	res := Result{
		DryRun:   dryRun,
		Findings: findings,
	}

	for _, f := range findings {
		if f.Fixed {
			continue
		}

		switch f.Severity {
		case SeverityError:
			res.ErrorCount++
		case SeverityWarning:
			res.WarningCount++
		case SeverityInfo:
			res.InfoCount++
		}
	}

	return res
}
