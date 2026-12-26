package cli

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testFlagCwd        = "--cwd"
	testFlagFile       = "--file"
	testFlagNamesOnly  = "--names-only"
	testFlagReadme     = "--readme"
	testCmdStatus      = "status"
	testCmdProjects    = "projects"
	testInspectTS1     = "2026-01-01T00:00:00Z"
	testInspectTS2     = "2026-01-02T00:00:00Z"
	testInspectRefFile = "references/api.md"
	testInspectTarget  = ".agents/skills"
	testIgnoreNone     = "none"
	testQueryReact     = "react"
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
		getenv:      emptyEnv,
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

	mode := testIgnoreNone
	m := schema.NewManifest()
	m.IgnoreMode = &mode
	m.Targets = []string{testInspectTarget}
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

	for _, args := range [][]string{
		{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList},
		{testFlagHome, homeDir, testFlagCwd, projRoot, "ls", "   "},
	} {
		code, out, _ := runCLIInspect(t, args, "", false, false)
		if code != ExitOK {
			t.Fatalf("empty list %v exit = %d, want 0", args, code)
		}

		for _, want := range []string{"ars add owner/repo --enable", "ars new <name> --edit --enable", "ars init --adopt"} {
			if !strings.Contains(out, want) {
				t.Fatalf("empty list %v output missing %q: %s", args, want, out)
			}
		}
	}
}

func TestCLIListZeroMatchHints(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, testQueryReact}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "No local skills matched 'react'. Run 'ars find react' to search skills.sh.") {
		t.Fatalf("zero-match = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, "react hooks"}, "", false, false)
	if code != ExitOK || !strings.Contains(out, `Run 'ars find "react hooks"' to search skills.sh.`) {
		t.Fatalf("multi-word zero-match = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, testQueryReact, testFlagQuiet}, "", false, false)
	if code != ExitOK || out != "" {
		t.Fatalf("quiet zero-match = (%d, %q), want (0, empty)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, testQueryReact, testFlagNamesOnly}, "", false, false)
	if code != ExitOK || out != "" {
		t.Fatalf("names-only zero-match = (%d, %q), want (0, empty)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, testQueryReact, testJSONArg}, "", false, false)
	if code != ExitOK || strings.TrimSpace(out) != `{"skills":[]}` {
		t.Fatalf("json zero-match = (%d, %q)", code, out)
	}
}

func TestCLIListSearchMutedSortReverseAndErrors(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, "search", testSkillBeta, "--muted", testFlagNamesOnly}, "", false, false)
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

func TestCLIListJSONAndUnknownProfile(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)
	outsideDir := t.TempDir()

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{"core": {testSkillAlpha}}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, outsideDir, backupsSubList, testJSONArg}, "", false, false)
	if code != ExitOK || !strings.Contains(out, `"state":null`) {
		t.Fatalf("outside list --json = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList, testJSONArg}, "", false, false)
	if code != ExitOK || !strings.Contains(out, `"state":"enabled"`) {
		t.Fatalf("inside list --json = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, backupsSubList, "-p", "cor", testJSONArg}, "", false, false)
	if code != ExitUsage {
		t.Fatalf("unknown profile exit = %d, want 2", code)
	}

	var errEnv ErrorEnvelope
	if err := json.Unmarshal([]byte(out), &errEnv); err != nil || errEnv.Error.Code != ExitUsage || len(errEnv.Error.Suggestions) == 0 {
		t.Fatalf("unknown profile JSON envelope = (%v, %s)", err, out)
	}
}

func TestCLIShowFileAndReadme(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)
	skillDir := filepath.Join(homeDir, project.StoreDirName, testSkillAlpha)

	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o750); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}

	if err := os.WriteFile(filepath.Join(skillDir, "references", "api.md"), []byte("API CONTENT"), 0o600); err != nil {
		t.Fatalf("write api.md: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(skillDir, "scripts"), 0o750); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}

	scriptPath := filepath.Join(skillDir, "scripts", "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho hi\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}

	if err := os.Chmod(scriptPath, 0o700); err != nil { //nolint:gosec // test fixture verifies executable bit marker in show output
		t.Fatalf("chmod script: %v", err)
	}

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, profileSubShow, testSkillAlpha}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "Project: enabled") || !strings.Contains(out, "(executable)") {
		t.Fatalf("show inside project = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagReadme}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "name: alpha") {
		t.Fatalf("show --readme = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagFile, testInspectRefFile, testFlagQuiet}, "", false, false)
	if code != ExitOK || out != "API CONTENT" {
		t.Fatalf("show --file = (%d, %q)", code, out)
	}
}

func TestCLIShowFlagValidation(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupCLIInspectProject(t)

	for _, args := range [][]string{
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagFile, "../alpha/SKILL.md"},
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagFile, "references"},
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagReadme, testFlagFile, testInspectRefFile},
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagFile, testInspectRefFile, testJSONArg},
		{testFlagHome, homeDir, profileSubShow, testSkillAlpha, testFlagReadme, testJSONArg},
	} {
		code, _, _ := runCLIInspect(t, args, "", false, false)
		if code != ExitUsage {
			t.Fatalf("args %v exit = %d, want 2", args, code)
		}
	}
}

func TestCLIShowDanglingAndMissingStore(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupCLIInspectProject(t)
	missingExt := filepath.Join(t.TempDir(), "missing-ext")

	if err := os.Symlink(missingExt, filepath.Join(homeDir, project.StoreDirName, "dangling-link")); err != nil {
		t.Fatalf("symlink dangling-link: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(homeDir, project.StoreDirName, "no-readme"), 0o750); err != nil {
		t.Fatalf("mkdir no-readme: %v", err)
	}

	lf, err := schema.LoadLockFile(filepath.Join(homeDir, "lock.json"))
	if err != nil {
		t.Fatalf("load lock: %v", err)
	}

	lf.Skills["dangling-link"] = schema.LockEntry{Kind: schema.KindLinked, Path: missingExt, InstalledAt: testInspectTS1}
	lf.Skills["no-readme"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testInspectTS1}
	lf.Skills["deleted-dir"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testInspectTS1}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lock: %v", err)
	}

	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{testFlagHome, homeDir, profileSubShow, "dangling-link", testFlagReadme}, ExitRuntime},
		{[]string{testFlagHome, homeDir, profileSubShow, "dangling-link", testFlagFile, "SKILL.md"}, ExitRuntime},
		{[]string{testFlagHome, homeDir, profileSubShow, "deleted-dir", testFlagReadme}, ExitRuntime},
		{[]string{testFlagHome, homeDir, profileSubShow, "no-readme", testFlagReadme}, ExitUsage},
		{[]string{testFlagHome, homeDir, profileSubShow, "dangling-link"}, ExitOK},
	} {
		code, _, _ := runCLIInspect(t, tc.args, "", false, false)
		if code != tc.want {
			t.Fatalf("args %v exit = %d, want %d", tc.args, code, tc.want)
		}
	}
}

func TestCLIShowPickerAndEmptyStore(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupCLIInspectProject(t)

	code, _, _ := runCLIInspect(t, []string{testFlagHome, homeDir, profileSubShow}, "", false, false)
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

	emptyHome := t.TempDir()

	code, out, _ = runCLIInspect(t, []string{testFlagHome, emptyHome, profileSubShow}, "", true, false)
	if code != ExitOK || !strings.Contains(out, "No skills installed yet.") {
		t.Fatalf("empty store TTY show = (%d, %q)", code, out)
	}

	code, _, _ = runCLIInspect(t, []string{testFlagHome, emptyHome, profileSubShow, testFlagReadme}, "", true, false)
	if code != ExitUsage {
		t.Fatalf("empty store TTY show --readme exit = %d, want 2", code)
	}
}

func TestCLIStatus(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)
	emptyDir := t.TempDir()

	code, _, errOut := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, emptyDir, testCmdStatus}, "", false, false)
	if code != ExitUsage || !strings.Contains(errOut, "ars init") {
		t.Fatalf("outside status = (%d, %q)", code, errOut)
	}

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, emptyDir, testCmdStatus, testJSONArg}, "", false, false)
	if code != ExitUsage {
		t.Fatalf("outside status --json exit = %d, want 2", code)
	}

	var errEnv ErrorEnvelope
	if err := json.Unmarshal([]byte(out), &errEnv); err != nil || errEnv.Error.Code != ExitUsage {
		t.Fatalf("outside status JSON envelope = (%v, %s)", err, out)
	}

	code, humanOut, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, testCmdStatus}, "", false, false)
	if code != ExitOK {
		t.Fatalf("human status exit = %d, want 0", code)
	}

	for _, want := range []string{"Project:", "Targets:", "Profiles:", "Active skills:", "Token budget:", "Status: out of sync", "Next: ars sync"} {
		if !strings.Contains(humanOut, want) {
			t.Fatalf("human status missing %q: %s", want, humanOut)
		}
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, "st", testJSONArg, "--check"}, "", false, false)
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

func TestCLIProjectsEmptyAndErrors(t *testing.T) {
	t.Parallel()

	emptyHome := t.TempDir()

	code, out, _ := runCLIInspect(t, []string{testFlagHome, emptyHome, "project"}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "No registered projects.") {
		t.Fatalf("empty projects = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, emptyHome, testCmdProjects, "unknown-sub", testJSONArg}, "", false, false)
	if code != ExitUsage {
		t.Fatalf("projects unknown-sub exit = %d, want 2", code)
	}

	var errEnv ErrorEnvelope
	if err := json.Unmarshal([]byte(out), &errEnv); err != nil || errEnv.Error.Code != ExitUsage {
		t.Fatalf("unexpected error envelope: %v / %s", err, out)
	}
}

func TestCLIProjectsTableJSONAndReadOnly(t *testing.T) {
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

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testCmdProjects, backupsSubList}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "missing") || !strings.Contains(out, "invalid") || !strings.Contains(out, "ars doctor --fix") || !strings.Contains(out, "invalid project manifests") {
		t.Fatalf("projects = (%d, %q)", code, out)
	}

	code, out, _ = runCLIInspect(t, []string{testFlagHome, homeDir, testCmdProjects, testJSONArg}, "", false, false)
	if code != ExitOK || !strings.Contains(out, `"projects"`) {
		t.Fatalf("projects --json = (%d, %q)", code, out)
	}

	// Read-only invariant: none of the inspect commands create ~/.ars/.lock.
	if _, err := os.Stat(filepath.Join(homeDir, ".lock")); !os.IsNotExist(err) {
		t.Fatalf("expected no .lock file after read-only inspection, stat err = %v", err)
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

	// Sync project and verify status --check exits 0 even with informational drift.
	if _, err := project.LinkSkillsToTargets(projRoot, homeDir, []string{testInspectTarget}, []string{testSkillAlpha}, false); err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	mode := "gitignore"

	m, err := schema.LoadManifest(filepath.Join(projRoot, project.ManifestFilename))
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	m.IgnoreMode = &mode
	if err := schema.SaveManifest(filepath.Join(projRoot, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	code, out, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projRoot, testCmdStatus, "--check"}, "", false, false)
	if code != ExitOK || !strings.Contains(out, "Git hygiene: stale") {
		t.Fatalf("status --check with informational drift = (%d, %q), want exit 0", code, out)
	}
}

func setupTwoProjectsWithSharedGitSkill(t *testing.T) (string, string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projA := t.TempDir()
	projB := t.TempDir()

	skillDir := seedInspectTestSkill(t, homeDir, "shared-git", "Shared git skill", "original body")

	origHash, err := fsx.HashSkillDir(skillDir)
	if err != nil {
		t.Fatalf("HashSkillDir: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills["shared-git"] = schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      "https://github.com/org/repo.git",
		Ref:         "v1.0.0",
		Commit:      "abcdef0123456789abcdef0123456789abcdef01",
		ContentHash: origHash,
		InstalledAt: testInspectTS1,
	}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lock: %v", err)
	}

	mode := testIgnoreNone

	for _, root := range []string{projA, projB} {
		m := schema.NewManifest()
		m.IgnoreMode = &mode
		m.Targets = []string{testInspectTarget}
		m.Enabled = []string{"shared-git"}

		if err := schema.SaveManifest(filepath.Join(root, project.ManifestFilename), homeDir, m); err != nil {
			t.Fatalf("save manifest %s: %v", root, err)
		}

		if _, err := project.LinkSkillsToTargets(root, homeDir, m.Targets, m.Enabled, false); err != nil {
			t.Fatalf("LinkSkillsToTargets %s: %v", root, err)
		}
	}

	return homeDir, projA, projB
}

func TestCLILiveEditAcrossProjects(t *testing.T) {
	t.Parallel()

	homeDir, projA, projB := setupTwoProjectsWithSharedGitSkill(t)

	// Edit SKILL.md through project A's symlink.
	editedContent := "---\nname: shared-git\ndescription: Shared git skill\n---\n\nlive edited body\n"
	if err := os.WriteFile(filepath.Join(projA, testInspectTarget, "shared-git", "SKILL.md"), []byte(editedContent), 0o600); err != nil {
		t.Fatalf("edit via project A symlink: %v", err)
	}

	// Verify project B sees the edit immediately via its symlink.
	gotB, err := os.ReadFile(filepath.Join(projB, testInspectTarget, "shared-git", "SKILL.md")) //nolint:gosec // test reads temp fixture file
	if err != nil || string(gotB) != editedContent {
		t.Fatalf("project B read = (%q, %v), want edited content", string(gotB), err)
	}

	// Verify list, show, and status all flag the local edit.
	code, listOut, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projB, backupsSubList, "--edited"}, "", false, false)
	if code != ExitOK || !strings.Contains(listOut, "abcdef0*") {
		t.Fatalf("list --edited = (%d, %q)", code, listOut)
	}

	code, showOut, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projB, profileSubShow, "shared-git"}, "", false, false)
	if code != ExitOK || !strings.Contains(showOut, "ars update shared-git --diff") {
		t.Fatalf("show edited = (%d, %q)", code, showOut)
	}

	code, statusOut, _ := runCLIInspect(t, []string{testFlagHome, homeDir, testFlagCwd, projB, testCmdStatus}, "", false, false)
	if code != ExitOK || !strings.Contains(statusOut, "Locally edited: 1 (shared-git)") {
		t.Fatalf("status edited = (%d, %q)", code, statusOut)
	}
}

func TestCLINoColorEnv(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupCLIInspectProject(t)
	env := mapEnv(map[string]string{testEnvNoColor: "1"})

	for _, args := range [][]string{
		{testFlagHome, homeDir, testFlagCwd, projRoot, backupsSubList},
		{testFlagHome, homeDir, testFlagCwd, projRoot, profileSubShow, testSkillAlpha},
		{testFlagHome, homeDir, testFlagCwd, projRoot, testCmdStatus},
		{testFlagHome, homeDir, testCmdProjects},
	} {
		var stdout, stderr bytes.Buffer

		code := runWithOptions(t.Context(), args, runOptions{
			stdin:       strings.NewReader(""),
			stdout:      &stdout,
			stderr:      &stderr,
			stdinIsTTY:  new(false),
			stdoutIsTTY: new(true),
			getenv:      env,
		})
		if code != ExitOK {
			t.Fatalf("NO_COLOR %v exit = %d, want 0 (stderr=%s)", args, code, stderr.String())
		}

		out, errOut := stdout.String(), stderr.String()
		if strings.Contains(out, "\x1b[") || strings.Contains(errOut, "\x1b[") {
			t.Fatalf("NO_COLOR %v emitted ANSI escapes: stdout=%q stderr=%q", args, out, errOut)
		}
	}
}
