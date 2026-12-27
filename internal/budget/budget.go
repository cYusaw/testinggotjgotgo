// Package budget computes metadata, body, and optional reference token usage
// across a set of skills, along with ASCII progress bar and share helpers.
package budget

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

// DefaultBarWidth is the standard character width of the ASCII budget bar.
const DefaultBarWidth = 20

// SkillUsage holds token counts for a single skill.
type SkillUsage struct {
	Name            string `json:"name"`
	MetadataTokens  int    `json:"metadataTokens"`
	BodyTokens      int    `json:"bodyTokens"`
	ReferenceTokens int    `json:"referenceTokens"`
}

// Result holds the aggregated token budget report.
type Result struct {
	IncludeReferences    bool         `json:"includeReferences"`
	Skills               []SkillUsage `json:"skills"`
	MissingStore         []string     `json:"missingStore"`
	Warnings             []string     `json:"-"`
	TotalMetadataTokens  int          `json:"totalMetadataTokens"`
	TotalBodyTokens      int          `json:"totalBodyTokens"`
	TotalReferenceTokens int          `json:"totalReferenceTokens"`
	MaxMetadataTokens    int          `json:"maxMetadataTokens"`
	Exceeded             bool         `json:"exceeded"`
}

// HasStrictFailure reports whether --strict should exit with findings
// (either metadata tokens exceed MaxMetadataTokens or any skill is missing
// from the store).
func (r Result) HasStrictFailure() bool {
	return r.Exceeded || len(r.MissingStore) > 0
}

// Options configures a budget calculation.
type Options struct {
	HomeDir           string
	Skills            []string
	TokenBudget       *schema.TokenBudgetConfig
	Sources           map[string]schema.SourceEntry
	IncludeReferences bool
	MaxOverride       int
}

// Calculate aggregates token usage across opts.Skills, counting each unique
// skill once.
func Calculate(opts Options) (Result, error) {
	maxTokens := ResolveMaxMetadataTokens(opts.TokenBudget, opts.MaxOverride)
	storeDir := filepath.Join(opts.HomeDir, "store")
	skills := dedupSortedSkills(opts.Skills)

	res := Result{
		IncludeReferences: opts.IncludeReferences,
		Skills:            make([]SkillUsage, 0, len(skills)),
		MissingStore:      []string{},
		MaxMetadataTokens: maxTokens,
	}

	storeReader, err := fsx.OpenStoreReader(storeDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, fmt.Errorf("open store directory: %w", err)
	}

	defer func() {
		if storeReader != nil {
			_ = storeReader.Close()
		}
	}()

	for _, name := range skills {
		usage, missing, warnings, err := measureSkillWithReader(storeReader, storeDir, name, opts.IncludeReferences, opts.Sources)
		if err != nil {
			return Result{}, err
		}

		res.Skills = append(res.Skills, usage)
		if missing {
			res.MissingStore = append(res.MissingStore, name)
		}

		res.Warnings = append(res.Warnings, warnings...)
		res.TotalMetadataTokens += usage.MetadataTokens
		res.TotalBodyTokens += usage.BodyTokens
		res.TotalReferenceTokens += usage.ReferenceTokens
	}

	res.Exceeded = res.TotalMetadataTokens > res.MaxMetadataTokens

	return res, nil
}

// ResolveMaxMetadataTokens returns the effective metadata token threshold from
// maxOverride, config.json, or schema.DefaultMaxMetadataTokens.
func ResolveMaxMetadataTokens(tb *schema.TokenBudgetConfig, maxOverride int) int {
	if maxOverride > 0 {
		return maxOverride
	}

	if tb != nil && tb.MaxMetadataTokens != nil {
		return *tb.MaxMetadataTokens
	}

	return schema.DefaultMaxMetadataTokens
}

// measureSkill computes token counts for a single skill directory.
func measureSkill(
	storeDir, name string,
	includeRefs bool,
	sources map[string]schema.SourceEntry,
) (SkillUsage, bool, []string, error) {
	return measureSkillWithReader(nil, storeDir, name, includeRefs, sources)
}

// measureSkillWithReader computes token counts for a single skill directory,
// reusing storeReader when provided.
func measureSkillWithReader(
	storeReader *fsx.StoreReader,
	storeDir, name string,
	includeRefs bool,
	sources map[string]schema.SourceEntry,
) (SkillUsage, bool, []string, error) {
	if !isSafeStoreEntryName(name) {
		return SkillUsage{}, false, nil, fmt.Errorf("invalid skill name %q: %w", name, fsx.ErrPathEscape)
	}

	usage := SkillUsage{Name: name}
	skillDir := filepath.Join(storeDir, name)

	info, err := os.Stat(skillDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return usage, true, []string{missingStoreWarning(name, sources)}, nil
		}

		return SkillUsage{}, false, nil, fmt.Errorf("stat skill %q: %w", name, err)
	}

	if !info.IsDir() {
		return usage, true, []string{missingStoreWarning(name, sources)}, nil
	}

	metaTokens, bodyTokens, warnings, err := measureSkillMD(storeReader, skillDir, name)
	if err != nil {
		return SkillUsage{}, false, nil, err
	}

	usage.MetadataTokens = metaTokens
	usage.BodyTokens = bodyTokens

	if includeRefs {
		refTokens, refErr := skill.EstimateReferencesTokens(skillDir)
		if refErr != nil {
			return SkillUsage{}, false, nil, fmt.Errorf("estimate references for %q: %w", name, refErr)
		}

		usage.ReferenceTokens = refTokens
	}

	return usage, false, warnings, nil
}

// measureSkillMD reads SKILL.md inside skillDir and computes metadata and body
// token counts along with any lint-pointer warnings.
func measureSkillMD(storeReader *fsx.StoreReader, skillDir, name string) (int, int, []string, error) {
	var (
		data []byte
		err  error
	)

	if storeReader != nil {
		data, err = storeReader.ReadSkillFile(name, "SKILL.md")
	} else {
		data, err = fsx.ReadFileContained(skillDir, "SKILL.md")
	}

	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, []string{fmt.Sprintf("skill %q is missing SKILL.md (run 'ars lint %s' for details)", name, name)}, nil
		}

		return 0, 0, nil, fmt.Errorf("read SKILL.md for %q: %w", name, err)
	}

	if meta, parseErr := skill.ParseSkillMDMeta(data); parseErr == nil {
		return skill.EstimateMetadataTokens(meta.Name, meta.Description), skill.EstimateTokens(meta.BodyBytes), nil, nil
	}

	warn := fmt.Sprintf("skill %q has missing or invalid frontmatter (run 'ars lint %s' for details)", name, name)

	return 0, skill.EstimateBodyTokens(data), []string{warn}, nil
}

// missingStoreWarning formats a warning for a skill absent from ~/.ars/store/.
func missingStoreWarning(name string, sources map[string]schema.SourceEntry) string {
	if _, hasSource := sources[name]; hasSource {
		return fmt.Sprintf("skill %q is missing from the library store (run 'ars sync --fetch' or 'ars add')", name)
	}

	return fmt.Sprintf("skill %q is missing from the library store (run 'ars add <source>' or 'ars sync --fetch')", name)
}

// FormatProgressBar renders an ASCII progress bar with percentage, such as
// "[#########-----------] 46%".
func FormatProgressBar(used, maxTokens, width int) string {
	if width <= 0 {
		width = DefaultBarWidth
	}

	if maxTokens <= 0 {
		return fmt.Sprintf("[%s] 0%%", strings.Repeat("-", width))
	}

	ratio := float64(used) / float64(maxTokens)
	pct := max(0, int(math.Round(ratio*100)))
	filled := min(width, max(0, int(math.Round(ratio*float64(width)))))

	return fmt.Sprintf("[%s%s] %d%%", strings.Repeat("#", filled), strings.Repeat("-", width-filled), pct)
}

// SharePercent returns the percentage share of tokens relative to total, or 0
// when total is non-positive.
func SharePercent(tokens, total int) float64 {
	if total <= 0 || tokens <= 0 {
		return 0
	}

	return (float64(tokens) * 100.0) / float64(total)
}

// HeaviestSkills returns up to limit skills sorted by MetadataTokens
// descending (breaking ties by Name ascending), omitting zero-token entries.
func HeaviestSkills(skills []SkillUsage, limit int) []SkillUsage {
	if limit <= 0 || len(skills) == 0 {
		return nil
	}

	out := make([]SkillUsage, 0, len(skills))
	for _, s := range skills {
		if s.MetadataTokens > 0 {
			out = append(out, s)
		}
	}

	slices.SortFunc(out, func(a, b SkillUsage) int {
		return cmp.Or(
			cmp.Compare(b.MetadataTokens, a.MetadataTokens),
			cmp.Compare(a.Name, b.Name),
		)
	})

	if len(out) > limit {
		out = out[:limit]
	}

	return out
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

// isSafeStoreEntryName reports whether name is a single non-traversal path
// segment safe to join under storeDir.
func isSafeStoreEntryName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}

	if strings.ContainsAny(name, "/\\") {
		return false
	}

	return filepath.Base(name) == name
}
