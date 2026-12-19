package cli

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

func TestTargets_ListAddRmAndEmptyDirHandling(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupLintBudgetHome(t)
	writeCLISkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Reviews Go concurrency patterns."))

	projDir := t.TempDir()
	initCLIGitRepo(t, projDir)

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	mPath := filepath.Join(projDir, project.ManifestFilename)

	m, err := schema.LoadManifest(mPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	m.Enabled = []string{testSkillAlpha}
	if err := schema.SaveManifest(mPath, homeDir, m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	// Add target via alias "target".
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, "target", targetsSubAdd, ".claude/skills", testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("target add exit = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	if _, err := os.Readlink(filepath.Join(projDir, ".claude", "skills", testSkillAlpha)); err != nil {
		t.Fatalf("expected alpha symlink in .claude/skills: %v", err)
	}

	// List targets JSON.
	code, stdout, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("targets list exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	var listOut TargetsListOutput
	if err := json.Unmarshal([]byte(stdout), &listOut); err != nil {
		t.Fatalf("unmarshal targets list: %v\n%s", err, stdout)
	}

	if len(listOut.Targets) != 2 {
		t.Fatalf("len(targets) = %d, want 2 (%+v)", len(listOut.Targets), listOut.Targets)
	}

	assertTargetsRemoveBehavior(t, homeDir, projDir)
}

func assertTargetsRemoveBehavior(t *testing.T, homeDir, projDir string) {
	t.Helper()

	// Remove empty target directory (.claude/skills) -> dir deleted.
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "rm", ".claude/skills"}, "")
	if code != ExitOK {
		t.Fatalf("targets rm empty exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if _, statErr := os.Stat(filepath.Join(projDir, ".claude", "skills")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("expected empty .claude/skills dir to be deleted, stat err=%v", statErr)
	}

	// Place unmanaged file in .agents/skills -> remove preserves dir and warns empty targets.
	agentsDir := filepath.Join(projDir, ".agents", "skills")
	if err := os.MkdirAll(agentsDir, 0o750); err != nil {
		t.Fatalf("mkdir agentsDir: %v", err)
	}

	keepFile := filepath.Join(agentsDir, "notes.txt")
	if err := os.WriteFile(keepFile, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write keepFile: %v", err)
	}

	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "remove", testTargetAgents}, "")
	if code != ExitOK {
		t.Fatalf("targets remove non-empty exit = %d, want 0 (stderr=%q)", code, stderr)
	}

	if _, statErr := os.Stat(keepFile); statErr != nil {
		t.Fatalf("unmanaged file should be preserved: %v", statErr)
	}

	if !strings.Contains(stderr, "targets is now empty") {
		t.Fatalf("stderr = %q, want empty-targets warning", stderr)
	}
}

func TestTargets_ErrorsAndPartialFailure(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	// Outside project exits 2 with Run 'ars init'.
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets}, "")
	if code != ExitUsage || !strings.Contains(stderr, "Run 'ars init'") {
		t.Fatalf("outside project = (code=%d, stderr=%q), want exit 2 + Run 'ars init'", code, stderr)
	}

	if code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Zero matched targets on rm -> exit 2 with fuzzy suggestion.
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "rm", ".agents/skils"}, "")
	if code != ExitUsage || !strings.Contains(stderr, testTargetAgents) {
		t.Fatalf("unknown target rm = (code=%d, stderr=%q), want exit 2 + suggestion", code, stderr)
	}

	// Partial match on rm -> removes matched and exits 3.
	code, _, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "rm", testTargetAgents, ".missing/skills"},
		"",
	)
	if code != ExitFindings || !strings.Contains(stderr, ".missing/skills") {
		t.Fatalf("partial rm = (code=%d, stderr=%q), want exit 3 reporting .missing/skills", code, stderr)
	}

	mAfter, err := schema.LoadManifest(filepath.Join(projDir, "ars.json"))
	if err != nil {
		t.Fatalf("LoadManifest after partial rm: %v", err)
	}

	if len(mAfter.Targets) != 0 {
		t.Fatalf("expected %s removed from ars.json, got %v", testTargetAgents, mAfter.Targets)
	}
}

func TestTargets_InvalidPathFailsPreLockWithoutCreatingHome(t *testing.T) {
	t.Parallel()

	projDir := t.TempDir()
	freshHome := filepath.Join(t.TempDir(), "ars-home-uncreated")

	code, _, stderr := runTestCLI(
		t,
		[]string{testHomeArg, freshHome, "-C", projDir, testCmdTargets, targetsSubAdd, "../escape"},
		"",
	)
	if code != ExitUsage {
		t.Fatalf("invalid target add exit = %d, want 2 (stderr=%q)", code, stderr)
	}

	if _, err := os.Stat(freshHome); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %s not to be created on invalid target path", freshHome)
	}
}

func TestTargets_HumanListVerboseAndUsageErrors(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Human targets list table
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets}, "")
	if code != ExitOK || !strings.Contains(stdout, "TARGET") || !strings.Contains(stdout, testTargetAgents) {
		t.Fatalf("targets human list = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// Verbose add outside Git repo logs skipped exclude no-op
	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubAdd, ".custom/skills", testVerboseFlag},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "Added target(s): .custom/skills") {
		t.Fatalf("targets add --verbose = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	if !strings.Contains(stderr, "skipping git info/exclude hygiene") {
		t.Fatalf("expected non-git exclude verbose log, got %q", stderr)
	}

	// Idempotent add with --verbose logs unchanged
	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubAdd, ".custom/skills", testVerboseFlag},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "targets unchanged") || !strings.Contains(stderr, "targets unchanged") {
		t.Fatalf("idempotent targets add = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}
}

func TestTargets_EmptyListAndUsageErrors(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupLintBudgetHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdInit}, ""); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// Remove all targets -> human list shows "No targets configured."
	code, _, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "rm", testTargetAgents},
		"",
	)
	if code != ExitOK {
		t.Fatalf("remove all targets exit = %d (stderr=%q)", code, stderr)
	}

	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubList}, "")
	if code != ExitOK || !strings.Contains(stdout, "No targets configured.") {
		t.Fatalf("empty targets list = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// Unknown subcommand & missing args -> exit 2 with actionable stderr
	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, "bogus"}, "")
	if code != ExitUsage || !strings.Contains(stderr, "unknown targets subcommand") {
		t.Fatalf("unknown targets subcommand = (code=%d, stderr=%q), want exit 2", code, stderr)
	}

	code, _, stderr = runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubAdd}, "")
	if code != ExitUsage || !strings.Contains(stderr, "requires at least one target path") {
		t.Fatalf("targets add missing args = (code=%d, stderr=%q), want exit 2", code, stderr)
	}
}

func TestTargets_UnknownRmDoesNotCreateHome(t *testing.T) {
	t.Parallel()

	projDir := t.TempDir()

	manifest := `{"schemaVersion":1,"targets":[".agents/skills"],"profiles":[],"enabled":[],"disabled":[],"sources":{},"profileSnapshots":{}}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "ars.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write ars.json: %v", err)
	}

	freshHome := filepath.Join(t.TempDir(), "ars-home-uncreated")

	code, _, stderr := runTestCLI(
		t,
		[]string{testHomeArg, freshHome, "-C", projDir, testCmdTargets, "rm", ".nonexistent/skills"},
		"",
	)
	if code != ExitUsage || !strings.Contains(stderr, "not configured") {
		t.Fatalf("unknown targets rm = (code=%d, stderr=%q), want exit 2", code, stderr)
	}

	if _, err := os.Lstat(freshHome); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected %s not to be created on unknown targets rm, err=%v", freshHome, err)
	}
}

func TestTargets_AddReportsMissingStoreSkillsExit3(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	manifest := `{
  "schemaVersion": 1,
  "targets": [".agents/skills"],
  "profiles": [],
  "enabled": ["ghost-sourced", "ghost-plain"],
  "disabled": [],
  "sources": {"ghost-sourced": {"source": "https://github.com/acme/skills.git"}},
  "profileSnapshots": {}
}
`
	if err := os.WriteFile(filepath.Join(projDir, "ars.json"), []byte(manifest), 0o600); err != nil {
		t.Fatalf("write ars.json: %v", err)
	}

	// Human mode: exits 3 and reports both missing skills with appropriate hints.
	code, _, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubAdd, ".extra/skills"},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("targets add missing store exit = %d, want 3 (stderr=%q)", code, stderr)
	}

	if !strings.Contains(stderr, "ars sync --fetch") || !strings.Contains(stderr, "ars add <source>") {
		t.Fatalf("targets add missing store stderr = %q, want sync/add hints", stderr)
	}

	// JSON mode: exits 3 and populates envelope.Errors.
	code, stdout, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubAdd, ".extra2/skills", testJSONArg},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("targets add --json missing store exit = %d, want 3 (out=%q err=%q)", code, stdout, stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal targets add json: %v (raw=%q)", err, stdout)
	}

	if len(env.Errors) != 2 {
		t.Fatalf("expected 2 missing-store errors in JSON envelope, got %v", env.Errors)
	}
}

func TestTargets_ConflictListQuietAndDryRunHuman(t *testing.T) {
	t.Parallel()

	homeDir := setupCoreProfileHome(t)
	projDir := t.TempDir()

	if code, _, stderr := runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdInit, "-p", testProfileCore},
		"",
	); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%q)", code, stderr)
	}

	// targets list rejects extra positional arg
	code, _, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubList, "unexpected"}, "")
	if code != ExitUsage || !strings.Contains(stderr, "positional") {
		t.Fatalf("targets list extra arg = (code=%d, stderr=%q), want exit 2", code, stderr)
	}

	// targets list --quiet suppresses output
	code, stdout, stderr := runTestCLI(t, []string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubList, testFlagQuiet}, "")
	if code != ExitOK || stdout != "" {
		t.Fatalf("targets list --quiet = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// targets add --dry-run human prefix
	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubAdd, ".dry/skills", testFlagDryRun},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "[dry-run]") {
		t.Fatalf("targets add --dry-run = (code=%d, out=%q, err=%q)", code, stdout, stderr)
	}

	// Unmanaged conflict in new target -> exit 3 with ars import hint in JSON
	conflictDir := filepath.Join(projDir, ".conflict", "skills", "alpha-skill")
	if err := os.MkdirAll(conflictDir, 0o750); err != nil {
		t.Fatalf("mkdir conflict: %v", err)
	}

	code, stdout, stderr = runTestCLI(
		t,
		[]string{testHomeArg, homeDir, "-C", projDir, testCmdTargets, targetsSubAdd, ".conflict/skills", testJSONArg},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("targets add conflict = (code=%d, out=%q, err=%q), want exit 3", code, stdout, stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal conflict json: %v (raw=%q)", err, stdout)
	}

	if len(env.Errors) == 0 || !strings.Contains(env.Errors[0], "ars import") {
		t.Fatalf("expected ars import conflict hint in JSON errors, got %v", env.Errors)
	}
}
