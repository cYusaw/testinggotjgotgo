package budget

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const testBudgetAlpha = "alpha"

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
	dirA := writeBudgetSkill(t, storeDir, testBudgetAlpha, skill.RenderScaffold(testBudgetAlpha, strings.Repeat("a", 40)))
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
		Skills:  []string{"beta", testBudgetAlpha, testBudgetAlpha},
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
		Skills:            []string{testBudgetAlpha, "beta"},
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

func TestFormatProgressBarEdgeCases(t *testing.T) {
	t.Parallel()

	if got := FormatProgressBar(100, 1000, 0); got != "[##------------------] 10%" {
		t.Errorf("width=0: got %q, want %q", got, "[##------------------] 10%")
	}

	if got := FormatProgressBar(-50, 1000, 10); got != "[----------] 0%" {
		t.Errorf("used<0: got %q, want %q", got, "[----------] 0%")
	}
}

func TestCalculateConfigPrecedenceEmptyAndNonRegularSkillMD(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupBudgetHome(t)
	writeBudgetSkill(t, storeDir, testBudgetAlpha, skill.RenderScaffold(testBudgetAlpha, strings.Repeat("a", 80)))

	cfg := schema.NewConfig()
	cfg.TokenBudget = &schema.TokenBudgetConfig{MaxMetadataTokens: new(15)}

	// Empty skill list returns zero totals and non-exceeded state.
	emptyRes, err := Calculate(Options{HomeDir: homeDir, Config: cfg})
	if err != nil {
		t.Fatalf("Calculate(empty) error = %v", err)
	}

	if len(emptyRes.Skills) != 0 || emptyRes.TotalMetadataTokens != 0 || emptyRes.Exceeded {
		t.Errorf("unexpected empty result: %+v", emptyRes)
	}

	// Config maxMetadataTokens applies when MaxOverride == 0.
	cfgRes, err := Calculate(Options{HomeDir: homeDir, Config: cfg, Skills: []string{testBudgetAlpha}})
	if err != nil {
		t.Fatalf("Calculate(config) error = %v", err)
	}

	if cfgRes.MaxMetadataTokens != 15 || !cfgRes.Exceeded {
		t.Errorf("expected config max=15 exceeded=true, got max=%d exceeded=%v", cfgRes.MaxMetadataTokens, cfgRes.Exceeded)
	}

	// MaxOverride > 0 overrides config.json.
	overRes, err := Calculate(Options{HomeDir: homeDir, Config: cfg, Skills: []string{testBudgetAlpha}, MaxOverride: 500})
	if err != nil {
		t.Fatalf("Calculate(override) error = %v", err)
	}

	if overRes.MaxMetadataTokens != 500 || overRes.Exceeded {
		t.Errorf("expected override max=500 exceeded=false, got max=%d exceeded=%v", overRes.MaxMetadataTokens, overRes.Exceeded)
	}

	// Directory SKILL.md returns a read error.
	if err := os.MkdirAll(filepath.Join(storeDir, "dir-skill", "SKILL.md"), 0o750); err != nil {
		t.Fatalf("mkdir SKILL.md dir: %v", err)
	}

	if _, err := Calculate(Options{HomeDir: homeDir, Skills: []string{"dir-skill"}}); err == nil {
		t.Error("expected error when SKILL.md is a directory")
	}
}

func TestCalculateRejectsPathTraversalSkillName(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupBudgetHome(t)

	_, err := Calculate(Options{
		HomeDir: homeDir,
		Skills:  []string{"../../outside"},
	})
	if !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("Calculate(traversal) err = %v, want fsx.ErrPathEscape", err)
	}
}

func TestHeaviestSkillsEdgeCases(t *testing.T) {
	t.Parallel()

	if got := HeaviestSkills(nil, 5); len(got) != 0 {
		t.Fatalf("HeaviestSkills(nil, 5) = %v, want empty", got)
	}

	items := []SkillUsage{
		{Name: "zero", MetadataTokens: 0},
		{Name: "b", MetadataTokens: 10},
		{Name: "a", MetadataTokens: 10},
		{Name: "c", MetadataTokens: 20},
	}
	if got := HeaviestSkills(items, 0); len(got) != 0 {
		t.Fatalf("HeaviestSkills(items, 0) = %v, want empty", got)
	}

	got := HeaviestSkills(items, 3)
	if len(got) != 3 || got[0].Name != "c" || got[1].Name != "a" || got[2].Name != "b" {
		t.Fatalf("HeaviestSkills(items, 3) = %+v, want [c a b]", got)
	}
}
