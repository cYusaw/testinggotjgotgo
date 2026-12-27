package budget

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/not-lucky/ars/internal/schema"
)

func TestFormatDeltaFormatting(t *testing.T) {
	t.Parallel()

	got := FormatDelta(Delta{
		BeforeTokens: 1840,
		AfterTokens:  2190,
		MaxTokens:    4000,
		Delta:        350,
		Percent:      55,
	})
	want := "Metadata budget: 1,840 → 2,190 / 4,000 tokens (+350, 55%)"

	if got != want {
		t.Fatalf("FormatDelta = %q, want %q", got, want)
	}
}

func writeDeltaTestSkill(t *testing.T, homeDir, name, content string) {
	t.Helper()

	dir := filepath.Join(homeDir, "store", name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md for %s: %v", name, err)
	}
}

func referenceDelta(
	t *testing.T,
	homeDir string,
	beforeActive, afterActive []string,
	tb *schema.TokenBudgetConfig,
	sources map[string]schema.SourceEntry,
) DeltaResult {
	t.Helper()

	beforeRes, err := Calculate(Options{
		HomeDir:     homeDir,
		Skills:      beforeActive,
		TokenBudget: tb,
		Sources:     sources,
	})
	if err != nil {
		t.Fatalf("reference Calculate(before): %v", err)
	}

	afterRes, err := Calculate(Options{
		HomeDir:     homeDir,
		Skills:      afterActive,
		TokenBudget: tb,
		Sources:     sources,
	})
	if err != nil {
		t.Fatalf("reference Calculate(after): %v", err)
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
	}
}

func TestCalculateDeltaSinglePassMatchesReference(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	writeDeltaTestSkill(t, homeDir, "alpha", "---\nname: alpha\ndescription: Alpha skill metadata description\n---\n\nBody.\n")
	writeDeltaTestSkill(t, homeDir, "beta", "---\nname: beta\ndescription: Beta skill metadata description with extra words\n---\n\nBody.\n")
	writeDeltaTestSkill(t, homeDir, "broken", "no frontmatter here\n")

	sources := map[string]schema.SourceEntry{
		"missing-sourced": {Source: "https://github.com/acme/skills.git"},
	}
	tb := &schema.TokenBudgetConfig{MaxMetadataTokens: new(20)}

	cases := []struct {
		name         string
		beforeActive []string
		afterActive  []string
		wantUnique   []string
	}{
		{
			name:         "enable adds skill and preserves shared parses",
			beforeActive: []string{"alpha", "broken"},
			afterActive:  []string{"alpha", "beta", "broken", "missing-sourced"},
			wantUnique:   []string{"alpha", "beta", "broken", "missing-sourced"},
		},
		{
			name:         "disable removes broken skill and drops its warning",
			beforeActive: []string{"alpha", "beta", "broken", "missing-sourced"},
			afterActive:  []string{"alpha", "beta"},
			wantUnique:   []string{"alpha", "beta", "broken", "missing-sourced"},
		},
		{
			name:         "noop with duplicates parses each skill once",
			beforeActive: []string{"beta", "alpha", "alpha", "missing-sourced"},
			afterActive:  []string{"alpha", "beta", "missing-sourced"},
			wantUnique:   []string{"alpha", "beta", "missing-sourced"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			counts := make(map[string]int)
			countingMeasure := func(
				storeDir, name string,
				includeRefs bool,
				src map[string]schema.SourceEntry,
			) (SkillUsage, bool, []string, error) {
				counts[name]++

				return measureSkill(storeDir, name, includeRefs, src)
			}

			got, err := calculateDeltaWithMeasure(homeDir, tc.beforeActive, tc.afterActive, tb, sources, countingMeasure)
			if err != nil {
				t.Fatalf("calculateDeltaWithMeasure() error = %v", err)
			}

			want := referenceDelta(t, homeDir, tc.beforeActive, tc.afterActive, tb, sources)
			if got.Delta != want.Delta {
				t.Fatalf("Delta = %+v, want %+v", got.Delta, want.Delta)
			}

			if !slices.Equal(got.Warnings, want.Warnings) {
				t.Fatalf("Warnings = %v, want %v", got.Warnings, want.Warnings)
			}

			if len(counts) != len(tc.wantUnique) {
				t.Fatalf("measured %d unique skills (%v), want %d (%v)", len(counts), counts, len(tc.wantUnique), tc.wantUnique)
			}

			for _, name := range tc.wantUnique {
				if counts[name] != 1 {
					t.Errorf("skill %q measured %d times, want 1", name, counts[name])
				}
			}

			// Verify exported CalculateDelta matches as well.
			pubGot, err := CalculateDelta(homeDir, tc.beforeActive, tc.afterActive, tb, sources)
			if err != nil {
				t.Fatalf("CalculateDelta() error = %v", err)
			}

			if pubGot.Delta != want.Delta || !slices.Equal(pubGot.Warnings, want.Warnings) {
				t.Fatalf("CalculateDelta() = %+v, want %+v", pubGot, want)
			}
		})
	}
}
