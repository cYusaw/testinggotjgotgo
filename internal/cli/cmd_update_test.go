package cli

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testUpdateSkillMD = "SKILL.md"
	testFlagRef       = "--ref"
	testFlagYes       = "--yes"
	testRefV1         = "v1.0.0"
)

type cliUpdateRepo struct {
	bareDir string
	workDir string
}

func newCLIUpdateRepo(t *testing.T, files, execFiles map[string]string) cliUpdateRepo {
	t.Helper()

	bareDir := filepath.Join(t.TempDir(), "remote.git")
	workDir := filepath.Join(t.TempDir(), "work")

	runUpdateCLIGit(t, "", "init", "--bare", "-b", "main", bareDir)
	runUpdateCLIGit(t, "", "clone", bareDir, workDir)
	runUpdateCLIGit(t, workDir, "config", "user.email", "test@example.com")
	runUpdateCLIGit(t, workDir, "config", "user.name", "Test User")

	repo := cliUpdateRepo{bareDir: bareDir, workDir: workDir}
	repo.commit(t, "init", files, execFiles)

	return repo
}

func (r cliUpdateRepo) commit(t *testing.T, msg string, files, execFiles map[string]string) {
	t.Helper()

	for rel, content := range files {
		full := filepath.Join(r.workDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}

		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}

	for rel, content := range execFiles {
		full := filepath.Join(r.workDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}

		if err := os.WriteFile(full, []byte(content), 0o700); err != nil { //nolint:gosec // test fixture requires executable file
			t.Fatalf("write exec %s: %v", full, err)
		}

		if err := os.Chmod(full, 0o755); err != nil { //nolint:gosec // test fixture requires 0755 mode
			t.Fatalf("chmod exec %s: %v", full, err)
		}
	}

	runUpdateCLIGit(t, r.workDir, "add", "-A")
	runUpdateCLIGit(t, r.workDir, "commit", "-m", msg)
	runUpdateCLIGit(t, r.workDir, "push", "origin", "HEAD:main")
}

func runUpdateCLIGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // offline test helper invokes git with test-controlled args
	if dir != "" {
		cmd.Dir = dir
	}

	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}

	return string(out)
}

func setOfflineGitRedirects(t *testing.T, mapping map[string]string) {
	t.Helper()

	var b strings.Builder
	for remoteURL, bareDir := range mapping {
		b.WriteString("[url \"" + bareDir + "\"]\n\tinsteadOf = " + remoteURL + "\n")
	}

	cfgPath := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfgPath, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write gitconfig: %v", err)
	}

	t.Setenv("GIT_CONFIG_GLOBAL", cfgPath)
}

func mustRunCLI(t *testing.T, args []string, stdin string, isTTY bool, wantCode int) (string, string) {
	t.Helper()

	code, stdout, stderr := runCLIForTest(t, args, stdin, isTTY)
	if code != wantCode {
		t.Fatalf("ars %v exit = %d, want %d (stdout: %s, stderr: %s)", args, code, wantCode, stdout, stderr)
	}

	return stdout, stderr
}

func TestCLI_Update_EmptyStdinAndFlagValidation(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Empty stdin with --ref exits 0 as no-op and emits empty MutatingEnvelope under --json.
	stdout, _ := mustRunCLI(
		t,
		[]string{testFlagHome, homeDir, cmdUpdateName, "-", testFlagRef, testRefV1, testFlagJSON},
		"\n  \r\n",
		false,
		ExitOK,
	)

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal empty stdin JSON: %v\n%s", err, stdout)
	}

	if env.Command != cmdUpdateName || len(env.Actions) != 0 {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	// Empty stdin with --unpin exits 0.
	mustRunCLI(t, []string{testFlagHome, homeDir, "up", "-", "--unpin"}, "", false, ExitOK)

	// Empty stdin with BOTH --ref and --unpin MUST exit 2 (flag conflict checked before stdin).
	mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "-", testFlagRef, testRefV1, "--unpin"}, "", false, ExitUsage)
}

func TestCLI_Update_LocalRefreshDiffDryRunAndAlias(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), "local-skill")

	if err := os.MkdirAll(srcDir, 0o750); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}

	skillFile := filepath.Join(srcDir, testUpdateSkillMD)
	if err := os.WriteFile(skillFile, []byte("---\nname: local-skill\ndescription: v1.\n---\n\n# v1\n"), 0o600); err != nil {
		t.Fatalf("write v1: %v", err)
	}

	mustRunCLI(t, []string{testFlagHome, homeDir, cmdAddName, srcDir}, "", false, ExitOK)

	if err := os.WriteFile(skillFile, []byte("---\nname: local-skill\ndescription: v2.\n---\n\n# v2\n"), 0o600); err != nil {
		t.Fatalf("write v2: %v", err)
	}

	// --dry-run via alias "up" prints status table without mutating store.
	stdout, _ := mustRunCLI(t, []string{testFlagHome, homeDir, "up", "local-skill", testFlagDryRun}, "", false, ExitOK)
	if !strings.Contains(stdout, "SKILL") || !strings.Contains(stdout, "FILES CHANGED") || !strings.Contains(stdout, "local-skill") {
		t.Fatalf("expected dry-run status table, got:\n%s", stdout)
	}

	// --diff --json sets dryRun: true and includes unified diff without mutating store.
	stdout, _ = mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "local-skill", "--diff", testFlagJSON}, "", false, ExitOK)

	var diffEnv MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &diffEnv); err != nil {
		t.Fatalf("unmarshal diff JSON: %v\n%s", err, stdout)
	}

	if !diffEnv.DryRun || len(diffEnv.Actions) != 1 || !strings.Contains(diffEnv.Actions[0].Diff, "+# v2") {
		t.Fatalf("unexpected diff envelope: %+v", diffEnv)
	}

	// Real update via "-" stdin piping.
	stdout, _ = mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "-"}, "local-skill\n", false, ExitOK)
	if !strings.Contains(stdout, "Updated local-skill") {
		t.Fatalf("expected Updated output, got:\n%s", stdout)
	}
}

//nolint:paralleltest // uses t.Setenv for GIT_CONFIG_GLOBAL offline repo redirect
func TestCLI_Update_GitBatchExecGateAndInteractiveDecline(t *testing.T) {
	homeDir := t.TempDir()

	docRepo := newCLIUpdateRepo(t, map[string]string{
		testUpdateSkillMD: "---\nname: doc-skill\ndescription: Doc v1.\n---\n\n# doc v1\n",
	}, nil)
	execRepo := newCLIUpdateRepo(t, map[string]string{
		testUpdateSkillMD: "---\nname: exec-skill\ndescription: Exec v1.\n---\n\n# exec v1\n",
	}, nil)

	const (
		docURL  = "https://github.com/acme/doc-skill.git"
		execURL = "https://github.com/acme/exec-skill.git"
	)

	setOfflineGitRedirects(t, map[string]string{
		docURL:  docRepo.bareDir,
		execURL: execRepo.bareDir,
	})

	for _, u := range []string{docURL, execURL} {
		mustRunCLI(t, []string{testFlagHome, homeDir, cmdAddName, u, testFlagYes}, "", false, ExitOK)
	}

	docRepo.commit(t, "doc v2", map[string]string{
		testUpdateSkillMD: "---\nname: doc-skill\ndescription: Doc v2.\n---\n\n# doc v2\n",
	}, nil)
	execRepo.commit(t, "exec v2", map[string]string{
		testUpdateSkillMD: "---\nname: exec-skill\ndescription: Exec v2.\n---\n\n# exec v2\n",
	}, map[string]string{
		"bin/run.sh": "#!/bin/sh\necho hi\n",
	})

	lfBefore, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile before: %v", err)
	}

	// 1. Non-TTY without --yes/--force exits 2 with --yes hint and zero mutations.
	_, stderr := mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName}, "", false, ExitUsage)
	if !strings.Contains(stderr, "--home") || !strings.Contains(stderr, "update --yes") {
		t.Fatalf("expected re-run hint with --yes, got stderr:\n%s", stderr)
	}

	lfAfterGate, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile after gate: %v", err)
	}

	if lfAfterGate.Skills["doc-skill"].Commit != lfBefore.Skills["doc-skill"].Commit {
		t.Fatalf("doc-skill mutated despite non-TTY exec gate failure")
	}

	// 2. Interactive TTY decline ("n"): prints Aborted., commits doc-skill, skips exec-skill, exits 3.
	stdout, stderr := mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName}, "n\n", true, ExitFindings)
	if !strings.Contains(stderr, "Aborted.") || !strings.Contains(stdout, "Updated doc-skill") {
		t.Fatalf("expected Aborted. and Updated doc-skill; stdout=%q stderr=%q", stdout, stderr)
	}

	// 3. --yes succeeds for exec-skill with exit 0.
	stdout, _ = mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, testFlagYes}, "", false, ExitOK)
	if !strings.Contains(stdout, "Updated exec-skill") {
		t.Fatalf("expected Updated exec-skill, got stdout=%q", stdout)
	}
}

func TestCLI_Update_StdinErrorsQuietAndJSONFindings(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Invalid --ref syntax fails fast with exit 2 even on empty "-" stdin.
	mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "-", testFlagRef, "-bad"}, "", false, ExitUsage)
	mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "-", testFlagRef, "bad ref"}, "", false, ExitUsage)

	// "-" on a TTY or combined with explicit args fails with exit 2.
	mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "-"}, "", true, ExitUsage)
	mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "-", "other"}, "", false, ExitUsage)

	// Add a local skill, edit it in store, and verify --quiet suppresses warnings/hints on stderr
	// while --json emits MutatingEnvelope on exit 3.
	srcDir := filepath.Join(t.TempDir(), "quiet-skill")
	if err := os.MkdirAll(srcDir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(srcDir, testUpdateSkillMD), []byte("---\nname: quiet-skill\ndescription: v1.\n---\n"), 0o600); err != nil {
		t.Fatalf("write v1: %v", err)
	}

	mustRunCLI(t, []string{testFlagHome, homeDir, cmdAddName, srcDir}, "", false, ExitOK)

	storeMD := filepath.Join(library.SkillStorePath(homeDir, "quiet-skill"), testUpdateSkillMD)
	if err := os.WriteFile(storeMD, []byte("---\nname: quiet-skill\ndescription: edited.\n---\n"), 0o600); err != nil {
		t.Fatalf("edit store: %v", err)
	}

	if err := os.WriteFile(filepath.Join(srcDir, testUpdateSkillMD), []byte("---\nname: quiet-skill\ndescription: v2.\n---\n"), 0o600); err != nil {
		t.Fatalf("write v2: %v", err)
	}

	stdout, stderr := mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "quiet-skill", "--quiet"}, "", false, ExitFindings)
	if stdout != "" || stderr != "" {
		t.Fatalf("--quiet should suppress stdout and warnings/hints on stderr; got stdout=%q stderr=%q", stdout, stderr)
	}

	stdout, _ = mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "quiet-skill", testFlagJSON}, "", false, ExitFindings)

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal exit 3 JSON: %v\n%s", err, stdout)
	}

	if env.Command != cmdUpdateName || len(env.Warnings) == 0 {
		t.Fatalf("expected MutatingEnvelope with warnings on exit 3, got %+v", env)
	}

	// --diff on locally edited skill exits 0, prints diff on stdout, and surfaces --force warning on stderr.
	stdout, stderr = mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, "quiet-skill", "--diff"}, "", false, ExitOK)
	if !strings.Contains(stdout, "v2.") || !strings.Contains(stderr, "--force") {
		t.Fatalf("expected diff on stdout and --force warning on stderr; stdout=%q stderr=%q", stdout, stderr)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestCLI_Update_BackupHintAndDiffJSONLocalEdit(t *testing.T) {
	t.Parallel()

	const skillName = "bak-skill"

	homeDir := t.TempDir()
	srcDir := filepath.Join(t.TempDir(), skillName)
	srcMD := filepath.Join(srcDir, testUpdateSkillMD)
	writeTestFile(t, srcMD, "---\nname: bak-skill\ndescription: v1.\n---\n")

	mustRunCLI(t, []string{testFlagHome, homeDir, cmdAddName, srcDir}, "", false, ExitOK)

	writeTestFile(t, srcMD, "---\nname: bak-skill\ndescription: v2.\n---\n")

	stdout, _ := mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, skillName}, "", false, ExitOK)
	if !strings.Contains(stdout, "Backed up to ") || !strings.Contains(stdout, "ars restore "+skillName) {
		t.Fatalf("expected backup path and undo hint, got stdout:\n%s", stdout)
	}

	writeTestFile(t, filepath.Join(library.SkillStorePath(homeDir, skillName), testUpdateSkillMD), "---\nname: bak-skill\ndescription: local.\n---\n")
	writeTestFile(t, srcMD, "---\nname: bak-skill\ndescription: v3.\n---\n")

	stdout, _ = mustRunCLI(t, []string{testFlagHome, homeDir, cmdUpdateName, skillName, "--diff", testFlagJSON}, "", false, ExitOK)

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal --diff --json: %v\n%s", err, stdout)
	}

	if !env.DryRun || len(env.Actions) != 1 || !strings.Contains(env.Actions[0].Diff, "v3.") {
		t.Fatalf("unexpected --diff --json envelope: %+v", env)
	}

	if len(env.Warnings) == 0 || !strings.Contains(env.Warnings[0], testFlagForce) {
		t.Fatalf("expected --force warning in --diff --json warnings, got %+v", env.Warnings)
	}
}

func TestCLI_Update_RerunCommandPreservesGlobalFlags(t *testing.T) {
	t.Parallel()

	rerun := buildUpdateRerunCommand(
		&ParsedFlags{
			Strings: map[string]string{"home": "/tmp/alt ars"},
			Bools:   map[string]bool{"json": true},
		},
		library.UpdateOptions{Skills: []string{"bak-skill"}, Ref: testRefV1},
	)

	for _, want := range []string{testFlagHome, testFlagJSON, testFlagYes, testRefV1} {
		if !strings.Contains(rerun, want) {
			t.Fatalf("rerun command %q missing %q", rerun, want)
		}
	}
}
