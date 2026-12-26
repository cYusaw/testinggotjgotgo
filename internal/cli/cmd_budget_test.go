package cli

import (
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/budget"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const (
	testCmdBudget   = "budget"
	testProfileCore = "core"
	testMaxArg      = "--max"
)

func TestBudgetUsageErrors(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Alpha skill description."))

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testProfileCore: {testSkillAlpha}}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	tests := []struct {
		name     string
		args     []string
		wantHint string
	}{
		{
			name:     "bare budget outside project exits 2",
			args:     []string{testHomeArg, homeDir, testCmdBudget},
			wantHint: "Specify skill names",
		},
		{
			name: "max zero exits 2",
			args: []string{testHomeArg, homeDir, testCmdBudget, testAllArg, testMaxArg, "0"},
		},
		{
			name: "max negative exits 2",
			args: []string{testHomeArg, homeDir, testCmdBudget, testAllArg, testMaxArg, "-5"},
		},
		{
			name: "all with skill exits 2",
			args: []string{testHomeArg, homeDir, testCmdBudget, testAllArg, testSkillAlpha},
		},
		{
			name: "all with profile exits 2",
			args: []string{testHomeArg, homeDir, testCmdBudget, testAllArg, "--profile", testProfileCore},
		},
		{
			name: "unknown profile suggests closest",
			args: []string{testHomeArg, homeDir, testCmdBudget, "--profile", "cor"},
		},
		{
			name: "unknown skill suggests closest",
			args: []string{testHomeArg, homeDir, testCmdBudget, "alph"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			code, _, stderr := runTestCLI(t, tt.args, "")
			if code != ExitUsage {
				t.Fatalf("exit code = %d, want %d (stderr=%q)", code, ExitUsage, stderr)
			}

			if tt.wantHint != "" && !strings.Contains(stderr, tt.wantHint) {
				t.Errorf("stderr = %q, want substring %q", stderr, tt.wantHint)
			}
		})
	}
}

func TestBudgetJSONStdinAndStrict(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	dirA := writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, strings.Repeat("a", 80)))
	writeCLISkill(t, storeDir, "beta", skill.RenderScaffold("beta", strings.Repeat("b", 40)))

	if err := os.MkdirAll(filepath.Join(dirA, "references"), 0o750); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dirA, "references", "ref.md"), []byte(strings.Repeat("x", 40)), 0o600); err != nil {
		t.Fatalf("write ref.md: %v", err)
	}

	// Empty stdin returns exit 0 and empty JSON arrays.
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, "-", testJSONArg}, "  \n")
	if code != ExitOK {
		t.Fatalf("empty stdin exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if !strings.Contains(stdout, `"skills":[]`) || !strings.Contains(stdout, `"missingStore":[]`) {
		t.Errorf("empty stdin JSON = %q, want empty skills and missingStore arrays", stdout)
	}

	// Piped skills with --include-references, tight --max, and --strict exits 3.
	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, testCmdBudget, "-", "--include-references", testMaxArg, "10", testStrictArg, testJSONArg},
		"alpha\nbeta\n",
	)
	if code != ExitFindings {
		t.Fatalf("budget --strict exceeded exit = %d, want %d (stderr=%q)", code, ExitFindings, stderr)
	}

	var payload budget.Result
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("unmarshal budget JSON: %v\nraw=%s", err, stdout)
	}

	if !payload.IncludeReferences || !payload.Exceeded || payload.TotalReferenceTokens != 10 {
		t.Errorf("unexpected budget JSON payload: %+v", payload)
	}
}

func TestBudgetHumanOutputAndMissingProfileSkill(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, strings.Repeat("a", 80)))

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testProfileCore: {testSkillAlpha, "ghost-skill"}}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, testCmdBudget, "-p", testProfileCore, testMaxArg, "10", testStrictArg},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("missing store + exceeded --strict exit = %d, want %d", code, ExitFindings)
	}

	if !strings.Contains(stdout, "[####################]") || !strings.Contains(stdout, "100.0%") {
		t.Errorf("human stdout missing progress bar or share:\n%s", stdout)
	}

	if !strings.Contains(stderr, "ghost-skill") || !strings.Contains(stderr, "Heaviest skills:") {
		t.Errorf("stderr missing ghost-skill warning or heaviest skills:\n%s", stderr)
	}
}

func TestBudgetQuietAndZeroTotalShare(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, "broken-fm", "no frontmatter body\n")

	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, "broken-fm"}, "")
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if strings.Contains(stdout, "100.0%") || !strings.Contains(stdout, "0.0%") {
		t.Errorf("expected TOTAL 0.0%% share when total metadata is 0, got:\n%s", stdout)
	}

	code, stdout, stderr = runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, "broken-fm", "--quiet"}, "")
	if code != ExitOK {
		t.Fatalf("quiet exit = %d, want 0", code)
	}

	if stdout != "" || stderr != "" {
		t.Errorf("--quiet should suppress stdout and warning stderr, got stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestBudgetEmptyStoreMissingLockEntryAndConfigThreshold(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)

	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, testAllArg, testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("empty store budget exit = %d (stderr=%q)", code, stderr)
	}

	var emptyPayload budget.Result
	if err := json.Unmarshal([]byte(stdout), &emptyPayload); err != nil {
		t.Fatalf("unmarshal empty budget JSON: %v", err)
	}

	if len(emptyPayload.Skills) != 0 || emptyPayload.TotalMetadataTokens != 0 {
		t.Errorf("unexpected empty budget payload: %+v", emptyPayload)
	}

	// Skill in lock.json missing from store/ triggers ExitFindings under --strict.
	lf := schema.NewLockFile()
	lf.Skills["ghost"] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	code, stdout, _ = runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, "ghost", testStrictArg, testJSONArg}, "")
	if code != ExitFindings {
		t.Fatalf("missing store --strict exit = %d, want %d", code, ExitFindings)
	}

	var missingPayload budget.Result
	if err := json.Unmarshal([]byte(stdout), &missingPayload); err != nil {
		t.Fatalf("unmarshal missing budget JSON: %v", err)
	}

	if len(missingPayload.MissingStore) != 1 || missingPayload.MissingStore[0] != "ghost" {
		t.Errorf("expected MissingStore=[ghost], got %+v", missingPayload.MissingStore)
	}

	// Config tokenBudget.maxMetadataTokens applies when --max is not passed.
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, strings.Repeat("a", 80)))

	cfg := schema.NewConfig()
	cfg.TokenBudget = &schema.TokenBudgetConfig{MaxMetadataTokens: new(10)}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	code, _, _ = runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, testSkillAlpha, testStrictArg}, "")
	if code != ExitFindings {
		t.Fatalf("config threshold exceeded --strict exit = %d, want %d", code, ExitFindings)
	}
}

func TestBudgetProfileWithStdinAndTTYErrors(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Alpha skill."))
	writeCLISkill(t, storeDir, "beta", skill.RenderScaffold("beta", "Beta skill."))

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testProfileCore: {testSkillAlpha}}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	// -p core - with non-empty stdin merges both.
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, "-p", testProfileCore, "-", testJSONArg}, "beta\n")
	if code != ExitOK {
		t.Fatalf("-p core - non-empty stdin exit = %d (stderr=%q)", code, stderr)
	}

	var merged budget.Result
	if err := json.Unmarshal([]byte(stdout), &merged); err != nil {
		t.Fatalf("unmarshal merged JSON: %v", err)
	}

	if len(merged.Skills) != 2 {
		t.Errorf("expected 2 merged skills, got %+v", merged.Skills)
	}

	// -p core - with empty stdin still evaluates the profile skills.
	code, stdout, stderr = runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, "-p", testProfileCore, "-"}, "")
	if code != ExitOK || !strings.Contains(stdout, testSkillAlpha) || stderr != "" {
		t.Errorf("-p core - empty stdin = (%d, %q, %q), want ExitOK with profile skill", code, stdout, stderr)
	}

	// Standalone - with empty stdin exits 0 silently.
	code, stdout, stderr = runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, "-"}, "")
	if code != ExitOK || stdout != "" || stderr != "" {
		t.Errorf("standalone - empty stdin = (%d, %q, %q), want silent ExitOK", code, stdout, stderr)
	}

	// - on TTY exits 2.
	var ttyOut, ttyErr bytes.Buffer

	code = runWithOptions(t.Context(), []string{testHomeArg, homeDir, testCmdBudget, "-"}, runOptions{
		stdin:      strings.NewReader(""),
		stdout:     &ttyOut,
		stderr:     &ttyErr,
		stdinIsTTY: new(true),
		getenv:     emptyEnv,
	})
	if code != ExitUsage {
		t.Errorf("- on TTY exit = %d, want %d", code, ExitUsage)
	}

	// - combined with explicit skill exits 2.
	code, _, _ = runTestCLI(t, []string{testHomeArg, homeDir, testCmdBudget, testSkillAlpha, "-"}, "beta\n")
	if code != ExitUsage {
		t.Errorf("explicit skill + - exit = %d, want %d", code, ExitUsage)
	}
}
