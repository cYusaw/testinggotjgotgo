// File delta.go computes and formats pre- and post-change metadata token
// budget deltas for skill activation workflows.

package budget

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
)

type skillMeasureFunc func(
	storeDir, name string,
	includeRefs bool,
	sources map[string]schema.SourceEntry,
) (SkillUsage, bool, []string, error)

// Delta summarizes the pre- and post-change metadata token usage for a
// project activation mutation.
type Delta struct {
	BeforeTokens int
	AfterTokens  int
	MaxTokens    int
	Delta        int
	Percent      int
	Exceeded     bool
}

// DeltaResult pairs a computed Delta with any budget warnings emitted for the
// post-change active skill set.
type DeltaResult struct {
	Delta    Delta
	Warnings []string
}

// CalculateDelta evaluates the metadata token budget before and after an
// active-skill change.
func CalculateDelta(
	homeDir string,
	beforeActive []string,
	afterActive []string,
	tb *schema.TokenBudgetConfig,
	sources map[string]schema.SourceEntry,
) (DeltaResult, error) {
	storeDir := filepath.Join(homeDir, "store")

	storeReader, err := fsx.OpenStoreReader(storeDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return DeltaResult{}, fmt.Errorf("open store directory: %w", err)
	}

	defer func() {
		if storeReader != nil {
			_ = storeReader.Close()
		}
	}()

	measure := func(
		sd, name string,
		includeRefs bool,
		srcs map[string]schema.SourceEntry,
	) (SkillUsage, bool, []string, error) {
		return measureSkillWithReader(storeReader, sd, name, includeRefs, srcs)
	}

	return calculateDeltaWithMeasure(homeDir, beforeActive, afterActive, tb, sources, measure)
}

// calculateDeltaWithMeasure evaluates the deduplicated union of beforeActive
// and afterActive in a single sorted pass so shared skills are parsed once.
func calculateDeltaWithMeasure(
	homeDir string,
	beforeActive []string,
	afterActive []string,
	tb *schema.TokenBudgetConfig,
	sources map[string]schema.SourceEntry,
	measureFn skillMeasureFunc,
) (DeltaResult, error) {
	maxTokens := ResolveMaxMetadataTokens(tb, 0)
	storeDir := filepath.Join(homeDir, "store")

	beforeSet := make(map[string]struct{}, len(beforeActive))
	for _, name := range beforeActive {
		beforeSet[name] = struct{}{}
	}

	afterSet := make(map[string]struct{}, len(afterActive))
	for _, name := range afterActive {
		afterSet[name] = struct{}{}
	}

	union := dedupSortedSkills(slices.Concat(beforeActive, afterActive))

	var (
		beforeTokens  int
		afterTokens   int
		afterWarnings []string
	)

	for _, name := range union {
		usage, _, warnings, err := measureFn(storeDir, name, false, sources)
		if err != nil {
			return DeltaResult{}, fmt.Errorf("calculate metadata budget: %w", err)
		}

		if _, inBefore := beforeSet[name]; inBefore {
			beforeTokens += usage.MetadataTokens
		}

		if _, inAfter := afterSet[name]; inAfter {
			afterTokens += usage.MetadataTokens
			afterWarnings = append(afterWarnings, warnings...)
		}
	}

	pct := 0
	if maxTokens > 0 {
		pct = max(0, int(math.Round((float64(afterTokens)*100.0)/float64(maxTokens))))
	}

	return DeltaResult{
		Delta: Delta{
			BeforeTokens: beforeTokens,
			AfterTokens:  afterTokens,
			MaxTokens:    maxTokens,
			Delta:        afterTokens - beforeTokens,
			Percent:      pct,
			Exceeded:     afterTokens > maxTokens,
		},
		Warnings: afterWarnings,
	}, nil
}

// FormatDelta renders a human-readable metadata token budget delta line
// such as "Metadata budget: 1,840 → 2,190 / 4,000 tokens (+350, 55%)".
func FormatDelta(d Delta) string {
	sign := "+"
	absDelta := d.Delta

	if d.Delta < 0 {
		sign = "-"
		absDelta = -d.Delta
	}

	line := fmt.Sprintf(
		"Metadata budget: %s → %s / %s tokens (%s%s, %d%%)",
		FormatCommaInt(d.BeforeTokens),
		FormatCommaInt(d.AfterTokens),
		FormatCommaInt(d.MaxTokens),
		sign,
		FormatCommaInt(absDelta),
		d.Percent,
	)

	if d.Exceeded {
		line += fmt.Sprintf(" [warning: exceeds limit of %s]", FormatCommaInt(d.MaxTokens))
	}

	return line
}

// FormatCommaInt formats n as a base-10 integer with ASCII comma separators.
func FormatCommaInt(n int) string {
	if n < 0 {
		return "-" + FormatCommaInt(-n)
	}

	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}

	out := make([]byte, 0, len(s)+(len(s)-1)/3)
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}

		out = append(out, s[i])
	}

	return string(out)
}
