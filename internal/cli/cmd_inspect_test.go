package cli

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testFlagCwd        = "--cwd"
	testFlagFile       = "--file"
	testFlagNamesOnly  = "--names-only"
	testInspectTS1     = "2026-01-01T00:00:00Z"
	testInspectTS2     = "2026-01-02T00:00:00Z"
	testInspectRefFile = "references/api.md"
)

func seedInspectTestSkill(t *testing.T, homeDir, name, desc, body string) string {
	t.Helper()

	dir := filepath.Join(homeDir, project.StoreDirName, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}

	raw := "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(raw), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	return dir
}

func runCLIInspect(t *testing.T, args []string, stdin string, stdinTTY, stdoutTTY bool) (int, string, string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), args, runOptions{
		stdin:       strings.NewReader(stdin),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(stdinTTY),
		stdoutIsTTY: new(stdoutTTY),
	})

	return code, stdout.String(), stderr.String()
}

func setupCLIInspectProject(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	seedInspectTestSkill(t, homeDir, testSkillAlpha, "Alpha short", "body")
	seedInspectTestSkill(t, homeDir, testSkillBeta, "Beta much longer description for heavier token weight", "body")

	lf := schema.NewLockFile()
	lf.Skills[testSkillAlpha] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testInspectTS1}
	lf.Skills[testSkillBeta] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testInspectTS2}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lock: %v", err)
	}

	mode := "none"
	m := schema.NewManifest()
	m.IgnoreMode = &mode
	m.Targets = []string{".agents/skills"}
	m.Enabled = []string{testSkillAlpha}
	m.Disabled = []string{testSkillBeta}

	if err := schema.SaveManifest(filepath.Join(projRoot, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	return homeDir, projRoot
}

func TestCLIListEmptyStoreQuickStart(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList}, "", false, false)
	if code != ExitOK {
		t.Fatalf("empty list exit = %d, want 0", code)
	}

	for _, want := range []string{"ars add owner/repo --enable", "ars new <name> --edit --enable", "ars init --adopt"} {
		if !strings.Contains(out, want) {
			t.Fatalf("empty list output missing %q: %s", want, out)
		}
	}
}

func TestCLIListSearchMutedSortReverseAndErrors(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, "react"}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "No local skills matched 'react'. Run 'ars find react' to search skills.sh.") {
		t.Fatalf("zero-match = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, "react", testFlagQuiet}, "", false, false)
	if code != ExitOK || out != "" {
		t.Fatalf("quiet zero-match = (%d, %q), want (0, empty)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, "search", testSkillBeta, "--muted", testFlagNamesOnly}, "", false, false)
	if code != ExitOK || strings.TrimSpace(out) != testSkillBeta {
		t.Fatalf("search --muted --names-only = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, "--sort", "tokens", "--reverse", testFlagNamesOnly}, "", false, false)
	if code != ExitOK || strings.Contains(out, "\x1b[") {
		t.Fatalf("sort reverse = (%d, %q)", code, out)
	}

	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || lines[0] != testSkillAlpha || lines[1] != testSkillBeta {
		t.Fatalf("sort tokens --reverse = %v, want [alpha beta]", lines)
	}

	code, _, _ = runCLIInspect(t, []string{testFlagHome, homeDir, backupsSubList, testFlagNamesOnly, testJSONArg}, "", false, false)
	if code != ExitUsage {
		t.Fatalf("--names-only --json exit = %d, want 2", code)
	}
}

func TestCLIShowFileReadmeDanglingAndPicker(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)
	skillDir := filepath.Join(homeDir, project.StoreDirName, testSkillAlpha)

	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o750); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}

	if err := os.WriteFile(filepath.Join(skillDir, "references", "api.md"), []byte("API CONTENT"), 0o600); err != nil {
		t.Fatalf("write api.md: %v", err)
	}

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, profileSubShow, testSkillAlpha}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "Project: enabled") {
		t.Fatalf("show inside project = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagFile, testInspectRefFile, testFlagQuiet}, "", false, false)
	if code != ExitOK || out != "API CONTENT" {
		t.Fatalf("show --file = (%d, %q)", code, out)
	}

	for _, args := range [][]string{
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagFile, "../alpha/SKILL.md"},
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagFile, "references"},
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, "--readme", testFlagFile, testInspectRefFile},
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagFile, testInspectRefFile, testJSONArg},
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, "--readme", testJSONArg},
	} {
		code, _, _ = runCLIInspect(t, args, "", false, false)
		if code != ExitUsage {
			t.Fatalf("args %v exit = %d, want 2", args, code)
		}
	}
}

func TestCLIShowDanglingAndPicker(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupCLIInspectProject(t)
	missingExt := filepath.Join(t.TempDir(), "missing-ext")

	if err := os.Symlink(missingExt, filepath.Join(homeDir, project.StoreDirName, "dangling-link")); err != nil {
		t.Fatalf("symlink dangling-link: %v", err)
	}

	lf, err := schema.LoadLockFile(filepath.Join(homeDir, "lock.json"))
	if err != nil {
		t.Fatalf("load lock: %v", err)
	}

	lf.Skills["dangling-link"] = schema.LockEntry{Kind: schema.KindLinked, Path: missingExt, InstalledAt: testInspectTS1}
	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lock: %v", err)
	}

	code, _, _ := runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow, "dangling-link", "--readme"}, "", false, false)
	if code != ExitRuntime {
		t.Fatalf("dangling --readme exit = %d, want 1", code)
	}

	code, _, _ = runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow, "dangling-link"}, "", false, false)
	if code != ExitOK {
		t.Fatalf("dangling plain show exit = %d, want 0", code)
	}

	code, _, _ = runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow}, "", false, false)
	if code != ExitUsage {
		t.Fatalf("non-TTY show exit = %d, want 2", code)
	}

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow}, "1\n", true, false)
	if code != ExitOK || !strings.Contains(out, "Name: alpha") {
		t.Fatalf("TTY picker select = (%d, %q)", code, out)
	}

	code, _, errOut := runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow}, "q\n", true, false)
	if code != ExitFindings || !strings.Contains(errOut, "Aborted.") {
		t.Fatalf("TTY picker abort = (%d, %q)", code, errOut)
	}
}

func TestCLIStatus(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)
	emptyDir := t.TempDir()

	code, _, errOut := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, emptyDir, "status"}, "", false, false)
	if code != ExitUsage || !strings.Contains(errOut, "ars init") {
		t.Fatalf("outside status = (%d, %q)", code, errOut)
	}

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, "st", testJSONArg, "--check"}, "", false, false)
	if code != ExitFindings || strings.Contains(out, "\x1b[") {
		t.Fatalf("status --check --json = (%d, %q)", code, out)
	}

	var statusPayload map[string]any
	if err := json.Unmarshal([]byte(out), &statusPayload); err != nil {
		t.Fatalf("invalid status JSON: %v", err)
	}

	if statusPayload["nextAction"] != "ars sync" {
		t.Fatalf("nextAction = %#v, want ars sync", statusPayload["nextAction"])
	}
}

func TestCLIProjects(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)
	deletedProj := filepath.Join(t.TempDir(), "deleted")
	corruptProj := t.TempDir()

	if err := os.WriteFile(filepath.Join(corruptProj, project.ManifestFilename), []byte("{bad"), 0o600); err != nil {
		t.Fatalf("write corrupt manifest: %v", err)
	}

	pf := schema.NewProjectsFile()
	pf.Projects[projRoot] = schema.ProjectEntry{LastSynced: testInspectTS1}
	pf.Projects[deletedProj] = schema.ProjectEntry{LastSynced: testInspectTS2}
	pf.Projects[corruptProj] = schema.ProjectEntry{LastSynced: "2026-01-03T00:00:00Z"}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, "projects"}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "missing") || !strings.Contains(out, "invalid") || !strings.Contains(out, "ars doctor --fix") {
		t.Fatalf("projects = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, "projects", "unknown-sub", testJSONArg}, "", false, false)
	if code != ExitUsage {
		t.Fatalf("projects unknown-sub exit = %d, want 2", code)
	}

	var errEnv ErrorEnvelope
	if err := json.Unmarshal([]byte(out), &errEnv); err != nil || errEnv.Error.Code != ExitUsage {
		t.Fatalf("unexpected error envelope: %v / %s", err, out)
	}
}

func TestCLIListUnusedPipeRemoveAndCheckInSync(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)
	seedInspectTestSkill(t, homeDir, "orphan-skill", "Unused skill", "body")

	lf, err := schema.LoadLockFile(filepath.Join(homeDir, "lock.json"))
	if err != nil {
		t.Fatalf("load lock: %v", err)
	}

	lf.Skills["orphan-skill"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testInspectTS1}
	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lock: %v", err)
	}

	code, unusedOut, _ := runCLIInspect(t, []string{testFlagHome, homeDir, backupsSubList, "--unused", testFlagNamesOnly}, "", false, false)
	if code != ExitOK || !strings.Contains(unusedOut, "orphan-skill") {
		t.Fatalf("list --unused --names-only = (%d, %q)", code, unusedOut)
	}

	code, removeOut, _ := runCLIInspect(t, []string{testFlagHome, homeDir, "remove", "-", testFlagDryRun}, unusedOut, false, false)
	if code != ExitOK || !strings.Contains(removeOut, "orphan-skill") {
		t.Fatalf("remove - --dry-run = (%d, %q)", code, removeOut)
	}

	// Sync project and verify status --check exits 0.
	if _, err := project.LinkSkillsToTargets(projRoot, homeDir, []string{".agents/skills"}, []string{testSkillAlpha}, false); err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	code, _, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, "status", "--check"}, "", false, false)
	if code != ExitOK {
		t.Fatalf("status --check when in sync exit = %d, want 0", code)
	}
}
