package budget

import (
	"ars/internal/schema"
	"ars/internal/skill"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupBudgetHome(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	storeDir := filepath.Join(homeDir, "store")

	if err := os.MkdirAll(storeDir, 0o750); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	return homeDir, storeDir
}

func writeBudgetSkill(t *testing.T, storeDir, name, content string) string {
	t.Helper()

	dir := filepath.Join(storeDir, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir skill %s: %v", name, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	return dir
}

func TestFormatProgressBar(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		used  int
		max   int
		width int
		want  string
	}{
		{name: "46 percent example", used: 1840, max: 4000, width: 20, want: "[#########-----------] 46%"},
		{name: "zero percent", used: 0, max: 4000, width: 20, want: "[--------------------] 0%"},
		{name: "exact 100 percent", used: 4000, max: 4000, width: 20, want: "[####################] 100%"},
		{name: "over 100 percent capped bar", used: 5000, max: 4000, width: 20, want: "[####################] 125%"},
		{name: "zero max safe", used: 100, max: 0, width: 20, want: "[--------------------] 0%"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := FormatProgressBar(tt.used, tt.max, tt.width); got != tt.want {
				t.Errorf("FormatProgressBar(%d, %d, %d) = %q, want %q", tt.used, tt.max, tt.width, got, tt.want)
			}
		})
	}
}

func TestSharePercent(t *testing.T) {
	t.Parallel()

	if got := SharePercent(50, 0); got != 0 {
		t.Errorf("SharePercent(50, 0) = %v, want 0", got)
	}

	if got := SharePercent(25, 100); math.Abs(got-25.0) > 1e-9 {
		t.Errorf("SharePercent(25, 100) = %v, want 25.0", got)
	}
}

func setupBudgetSkillsWithRefs(t *testing.T) string {
	t.Helper()

	homeDir, storeDir := setupBudgetHome(t)
	dirA := writeBudgetSkill(t, storeDir, "alpha", skill.RenderScaffold("alpha", strings.Repeat("a", 40)))
	writeBudgetSkill(t, storeDir, "beta", skill.RenderScaffold("beta", strings.Repeat("b", 80)))

	if err := os.MkdirAll(filepath.Join(dirA, "references"), 0o750); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dirA, "references", "ref.md"), []byte(strings.Repeat("r", 40)), 0o600); err != nil {
		t.Fatalf("write ref.md: %v", err)
	}

	return homeDir
}

func TestCalculateDefaultAndDeduplication(t *testing.T) {
	t.Parallel()

	homeDir := setupBudgetSkillsWithRefs(t)

	res, err := Calculate(Options{
		HomeDir: homeDir,
		Skills:  []string{"beta", "alpha", "alpha"},
	})
	if err != nil {
		t.Fatalf("Calculate() error = %v", err)
	}

	if len(res.Skills) != 2 || res.TotalReferenceTokens != 0 {
		t.Fatalf("unexpected default result: %+v", res)
	}

	if res.MaxMetadataTokens != schema.DefaultMaxMetadataTokens || res.Exceeded {
		t.Errorf("unexpected threshold state: max=%d exceeded=%v", res.MaxMetadataTokens, res.Exceeded)
	}
}

func TestCalculateWithReferencesAndThresholdOverride(t *testing.T) {
	t.Parallel()

	homeDir := setupBudgetSkillsWithRefs(t)

	resRefs, err := Calculate(Options{
		HomeDir:           homeDir,
		Skills:            []string{"alpha", "beta"},
		IncludeReferences: true,
		MaxOverride:       10,
	})
	if err != nil {
		t.Fatalf("Calculate(refs) error = %v", err)
	}

	if resRefs.TotalReferenceTokens != 10 {
		t.Errorf("TotalReferenceTokens = %d, want 10", resRefs.TotalReferenceTokens)
	}

	if !resRefs.Exceeded || !resRefs.HasStrictFailure() {
		t.Errorf("expected Exceeded and HasStrictFailure, got %+v", resRefs)
	}

	heaviest := HeaviestSkills(resRefs.Skills, 1)
	if len(heaviest) != 1 || heaviest[0].Name != "beta" {
		t.Errorf("HeaviestSkills = %+v, want [beta]", heaviest)
	}
}

func TestCalculateMissingStoreAndMalformedFrontmatter(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupBudgetHome(t)
	badContent := "no frontmatter body content"
	writeBudgetSkill(t, storeDir, "bad-fm", badContent)

	res, err := Calculate(Options{
		HomeDir: homeDir,
		Skills:  []string{"bad-fm", "ghost"},
	})
	if err != nil {
		t.Fatalf("Calculate() error = %v", err)
	}

	if len(res.MissingStore) != 1 || res.MissingStore[0] != "ghost" {
		t.Fatalf("MissingStore = %+v, want [ghost]", res.MissingStore)
	}

	if !res.HasStrictFailure() {
		t.Error("expected HasStrictFailure() == true when a skill is missing from store")
	}

	if len(res.Warnings) != 2 {
		t.Errorf("expected 2 warnings (malformed frontmatter + missing store), got %+v", res.Warnings)
	}

	if res.Skills[0].Name != "bad-fm" || res.Skills[0].MetadataTokens != 0 || res.Skills[0].BodyTokens != skill.EstimateBodyTokens([]byte(badContent)) {
		t.Errorf("unexpected bad-fm usage: %+v", res.Skills[0])
	}
}
