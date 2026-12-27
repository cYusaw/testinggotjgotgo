package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	benchSkillCount = 100
	benchCmdList    = "list"
)

// setup100SkillFixture generates a 100-skill library and an initialized project
// with 50 enabled skills inside tb.TempDir().
func setup100SkillFixture(tb testing.TB) (string, string) {
	tb.Helper()

	return setup100SkillFixtureOpts(tb, false)
}

// setup100SkillGitFixture generates the same 100-skill fixture inside an
// initialized Git repository with exclude-mode hygiene active.
func setup100SkillGitFixture(tb testing.TB) (string, string) {
	tb.Helper()

	return setup100SkillFixtureOpts(tb, true)
}

func setup100SkillFixtureOpts(tb testing.TB, initGit bool) (string, string) {
	tb.Helper()

	rootDir := tb.TempDir()
	arsHome := filepath.Join(rootDir, ".ars")
	projDir := filepath.Join(rootDir, "project")

	if err := os.MkdirAll(projDir, 0o750); err != nil {
		tb.Fatalf("mkdir project dir: %v", err)
	}

	if initGit {
		cmd := exec.CommandContext(tb.Context(), "git", "init", projDir) //nolint:gosec // test fixture initializes temp repo
		if out, err := cmd.CombinedOutput(); err != nil {
			tb.Fatalf("git init %s: %v\n%s", projDir, err, string(out))
		}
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

	ignoreMode := testIgnoreNone
	if initGit {
		ignoreMode = schema.IgnoreModeExclude
	}

	runFixtureCLI(tb, arsHome, projDir, ExitOK, testCmdInit, testIgnoreArg, ignoreMode)

	enableArgs := make([]string, 0, 51)
	enableArgs = append(enableArgs, "enable")

	for i := range 50 {
		enableArgs = append(enableArgs, fmt.Sprintf("skill-%03d", i))
	}

	runFixtureCLI(tb, arsHome, projDir, ExitOK, enableArgs...)

	if bench, ok := tb.(*testing.B); ok {
		bench.Setenv("HOME", rootDir)
		bench.Setenv("ARS_HOME", arsHome)
		bench.Setenv("XDG_CONFIG_HOME", filepath.Join(rootDir, ".config"))
		bench.Setenv("NO_COLOR", "1")
		bench.Setenv("TERM", "dumb")
		bench.Setenv("GIT_CONFIG_NOSYSTEM", "1")
		bench.Setenv("ARS_EDITOR", "")
		bench.Setenv("ARS_GIT_TIMEOUT", "")
		bench.Setenv("ARS_HTTP_TIMEOUT", "")
		bench.Setenv("ARS_SKILLS_SH_URL", "")
	}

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

	code := runWithOptions(tb.Context(), fullArgs, runOptions{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		getenv: emptyEnv,
	})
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
		b.StopTimer()
		runFixtureCLI(b, arsHome, projDir, ExitOK, "disable", "skill-050")
		b.StartTimer()
	}
}

func BenchmarkDisable100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "disable", "skill-049")
		b.StopTimer()
		runFixtureCLI(b, arsHome, projDir, ExitOK, "enable", "skill-049")
		b.StartTimer()
	}
}

func BenchmarkList100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, benchCmdList)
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
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdStatus)
	}
}

func BenchmarkDoctor100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdDoctor)
	}
}

func BenchmarkSync100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdSync)
	}
}

func BenchmarkEnable100Git(b *testing.B) {
	arsHome, projDir := setup100SkillGitFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, "enable", "skill-050")
		b.StopTimer()
		runFixtureCLI(b, arsHome, projDir, ExitOK, "disable", "skill-050")
		b.StartTimer()
	}
}

func BenchmarkStatus100Git(b *testing.B) {
	arsHome, projDir := setup100SkillGitFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdStatus)
	}
}

func BenchmarkDoctor100Git(b *testing.B) {
	arsHome, projDir := setup100SkillGitFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdDoctor)
	}
}

func BenchmarkSync100Git(b *testing.B) {
	arsHome, projDir := setup100SkillGitFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdSync)
	}
}

func BenchmarkLint100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdLint, testAllArg)
	}
}

func BenchmarkBudget100(b *testing.B) {
	arsHome, projDir := setup100SkillFixture(b)

	for b.Loop() {
		runFixtureCLI(b, arsHome, projDir, ExitOK, testCmdBudget, testAllArg)
	}
}

func TestPerformanceBudgets100Skills(t *testing.T) { //nolint:paralleltest // sequential subtests share and mutate the 100-skill project fixture
	arsHome, projDir := setup100SkillFixture(t)

	cases := []struct {
		name   string
		budget time.Duration
		args   []string
	}{
		{name: "__complete skills", budget: 100 * time.Millisecond, args: []string{"__complete", "skills"}},
		{name: "enable", budget: 500 * time.Millisecond, args: []string{"enable", "skill-050"}},
		{name: "disable", budget: 500 * time.Millisecond, args: []string{"disable", "skill-000"}},
		{name: benchCmdList, budget: 500 * time.Millisecond, args: []string{benchCmdList}},
		{name: "show", budget: 500 * time.Millisecond, args: []string{"show", "skill-000"}},
		{name: testCmdStatus, budget: 500 * time.Millisecond, args: []string{testCmdStatus}},
		{name: testCmdDoctor, budget: 500 * time.Millisecond, args: []string{testCmdDoctor}},
		{name: testCmdSync, budget: 500 * time.Millisecond, args: []string{testCmdSync}},
		{name: testCmdLint, budget: 2 * time.Second, args: []string{testCmdLint, testAllArg}},
		{name: testCmdBudget, budget: 2 * time.Second, args: []string{testCmdBudget, testAllArg}},
	}

	binEnv := (&e2eEnv{homeDir: filepath.Dir(arsHome), arsHome: arsHome}).baseEnv("NO_COLOR=1")

	for _, tc := range cases { //nolint:paralleltest // subtests mutate shared projDir state sequentially
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()

			runFixtureBin(t, arsHome, projDir, binEnv, ExitOK, tc.args...)

			elapsed := time.Since(start)

			t.Logf("%-18s %s (budget %s)", tc.name, elapsed.Round(time.Millisecond), tc.budget)

			if elapsed > tc.budget {
				t.Errorf("%s took %s, exceeding budget %s for 100 skills", tc.name, elapsed, tc.budget)
			}
		})
	}
}

// runFixtureBin invokes the compiled arsTestBin subprocess so performance budget
// assertions include real process startup and CLI execution latency.
func runFixtureBin(t *testing.T, arsHome, projDir string, env []string, wantCode int, args ...string) {
	t.Helper()

	fullArgs := append([]string{testFlagHome, arsHome, "-C", projDir}, args...)

	cmd := exec.CommandContext(t.Context(), arsTestBin, fullArgs...) //nolint:gosec // test-built ars binary
	cmd.Env = env

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	gotCode := 0

	if err != nil {
		exitErr, ok := errors.AsType[*exec.ExitError](err)
		if !ok {
			t.Fatalf("exec ars %v: %v", args, err)
		}

		gotCode = exitErr.ExitCode()
	}

	if gotCode != wantCode {
		t.Fatalf("ars %v: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", args, gotCode, wantCode, stdout.String(), stderr.String())
	}
}
