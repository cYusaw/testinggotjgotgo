package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

const benchSkillCount = 100

// setup100SkillFixture generates a 100-skill library and an initialized project
// with 50 enabled skills inside tb.TempDir().
func setup100SkillFixture(tb testing.TB) (string, string) {
	tb.Helper()

	rootDir := tb.TempDir()
	arsHome := filepath.Join(rootDir, ".ars")
	projDir := filepath.Join(rootDir, "project")

	if err := os.MkdirAll(projDir, 0o750); err != nil {
		tb.Fatalf("mkdir project dir: %v", err)
	}

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	lf := schema.NewLockFile()

	for i := range benchSkillCount {
		name := fmt.Sprintf("skill-%03d", i)
		storePath := library.SkillStorePath(arsHome, name)
		desc := fmt.Sprintf("Domain workflow %03d handling topic-%03d verification and automation.", i, i)
		body := fmt.Sprintf("# Skill %03d\n\nFollow procedure %03d for deterministic checks.\n", i, i)
		writeE2ESkillDir(tb, storePath, name, desc, body)

		hash, err := fsx.HashSkillDir(storePath)
		if err != nil {
			tb.Fatalf("hash %s: %v", name, err)
		}

		lf.Skills[name] = schema.LockEntry{
			Kind:        schema.KindAuthored,
			InstalledAt: now.Format(time.RFC3339),
			ContentHash: hash,
		}
	}

	if err := schema.SaveLockFile(library.LockFilePath(arsHome), lf); err != nil {
		tb.Fatalf("save lock.json: %v", err)
	}

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{"core": {"skill-000", "skill-001", "skill-002", "skill-003", "skill-004"}}

	if err := schema.SaveConfig(library.ConfigFilePath(arsHome), cfg); err != nil {
		tb.Fatalf("save config.json: %v", err)
	}

	runFixtureCLI(tb, arsHome, projDir, ExitOK, "init", "--ignore", "none")

	enableArgs := make([]string, 0, 51)
	enableArgs = append(enableArgs, "enable")

	for i := range 50 {
		enableArgs = append(enableArgs, fmt.Sprintf("skill-%03d", i))
	}

	runFixtureCLI(tb, arsHome, projDir, ExitOK, enableArgs...)

	return arsHome, projDir
}

// runFixtureCLI executes cli.Run in-process for fixture setup and benchmarks.
func runFixtureCLI(tb testing.TB, arsHome, projDir string, wantCode int, args ...string) {
	tb.Helper()

	fullArgs := make([]string, 0, len(args)+4)
	fullArgs = append(fullArgs, testFlagHome, arsHome)

	if projDir != "" {
		fullArgs = append(fullArgs, "-C", projDir)
	}

	fullArgs = append(fullArgs, args...)

	var stdout, stderr bytes.Buffer

	code := Run(tb.Context(), fullArgs, strings.NewReader(""), &stdout, &stderr)
	if code != wantCode {
		tb.Fatalf("ars %v: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", args, code, wantCode, stdout.String(), stderr.String())
	}
}

func BenchmarkCompleteSkills100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "__complete", "skills")
	}
}

func BenchmarkEnable100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "enable", "skill-050")
	}
}

func BenchmarkDisable100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "disable", "skill-049")
	}
}

func BenchmarkList100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, backupsSubList)
	}
}

func BenchmarkShow100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "show", "skill-000")
	}
}

func BenchmarkStatus100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "status")
	}
}

func BenchmarkDoctor100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "doctor")
	}
}

func BenchmarkSync100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "sync")
	}
}

func BenchmarkLint100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "lint", testAllArg)
	}
}

func BenchmarkBudget100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdBudget, testAllArg)
	}
}

func TestPerformanceBudgets100Skills(t *testing.T) {
	t.Parallel()

	arsHome, projDir := setup100SkillFixture(t)

	cases := []struct {
		name   string
		budget time.Duration
		args   []string
	}{
		{name: "__complete skills", budget: 100 * time.Millisecond, args: []string{"__complete", "skills"}},
		{name: "enable", budget: 500 * time.Millisecond, args: []string{"enable", "skill-050"}},
		{name: "disable", budget: 500 * time.Millisecond, args: []string{"disable", "skill-050"}},
		{name: backupsSubList, budget: 500 * time.Millisecond, args: []string{backupsSubList}},
		{name: "show", budget: 500 * time.Millisecond, args: []string{"show", "skill-000"}},
		{name: "status", budget: 500 * time.Millisecond, args: []string{"status"}},
		{name: "doctor", budget: 500 * time.Millisecond, args: []string{"doctor"}},
		{name: "sync", budget: 500 * time.Millisecond, args: []string{"sync"}},
		{name: "lint", budget: 2 * time.Second, args: []string{"lint", testAllArg}},
		{name: testCmdBudget, budget: 2 * time.Second, args: []string{testCmdBudget, testAllArg}},
	}

	for _, tc := range cases {
		start := time.Now()

		runFixtureCLI(t, arsHome, projDir, ExitOK, tc.args...)

		elapsed := time.Since(start)

		t.Logf("%-18s %s (budget %s)", tc.name, elapsed.Round(time.Millisecond), tc.budget)

		if elapsed > tc.budget {
			t.Errorf("%s took %s, exceeding budget %s for 100 skills", tc.name, elapsed, tc.budget)
		}
	}
}
