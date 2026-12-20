// File delta.go computes and formats pre- and post-change metadata token
// budget deltas for skill activation workflows.

package budget

import (
	"fmt"
	"math"
	"strconv"

	"github.com/not-lucky/ars/internal/schema"
)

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
	beforeRes, err := Calculate(Options{
		HomeDir:     homeDir,
		Skills:      beforeActive,
		TokenBudget: tb,
		Sources:     sources,
	})
	if err != nil {
		return DeltaResult{}, fmt.Errorf("calculate metadata budget: %w", err)
	}

	afterRes, err := Calculate(Options{
		HomeDir:     homeDir,
		Skills:      afterActive,
		TokenBudget: tb,
		Sources:     sources,
	})
	if err != nil {
		return DeltaResult{}, fmt.Errorf("calculate metadata budget: %w", err)
	}

	pct := 0
	if afterRes.MaxMetadataTokens > 0 {
		pct = max(0, int(math.Round((float64(afterRes.TotalMetadataTokens)*100.0)/float64(afterRes.MaxMetadataTokens))))
	}

	return DeltaResult{
		Delta: Delta{
			BeforeTokens: beforeRes.TotalMetadataTokens,
			AfterTokens:  afterRes.TotalMetadataTokens,
			MaxTokens:    afterRes.MaxMetadataTokens,
			Delta:        afterRes.TotalMetadataTokens - beforeRes.TotalMetadataTokens,
			Percent:      pct,
			Exceeded:     afterRes.Exceeded,
		},
		Warnings: afterRes.Warnings,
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
