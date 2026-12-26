package cli

import (
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testFlagEnable   = "--enable"
	testSkillEditMe  = "edit-me"
	testSkillMySkill = "my-skill"
	testFlagEdit     = "--edit"
)

func TestCLINewFlagsAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	echoEnv := mapEnv(map[string]string{testEnvEditor: "echo"})

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdNewName, testSkillMySkill, testFlagEdit, testJSONArg, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitUsage {
		t.Fatalf("new --edit --json exit = %d, want %d (stderr=%s)", code, ExitUsage, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdNewName, testSkillMySkill, testFlagEdit, testFlagDryRun, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: echoEnv})
	if code != ExitOK {
		t.Fatalf("new --edit --dry-run exit = %d, want %d (stderr=%s)", code, ExitOK, stderr.String())
	}

	if !strings.Contains(stdout.String(), "Would open editor: echo ") {
		t.Fatalf("expected editor preview in stdout, got: %s", stdout.String())
	}

	if _, err := os.Lstat(library.SkillStorePath(homeDir, testSkillMySkill)); !os.IsNotExist(err) {
		t.Fatalf("expected dry-run not to create store dir")
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdNewName, testSkillMySkill, testJSONArg, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitOK {
		t.Fatalf("new --json exit = %d, want %d (stderr=%s)", code, ExitOK, stderr.String())
	}

	var env MutatingEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal new json: %v (raw=%s)", err, stdout.String())
	}

	if env.Command != cmdNewName || len(env.Actions) == 0 {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdNewName, testSkillMySkill, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitFindings {
		t.Fatalf("duplicate new exit = %d, want %d (stderr=%s)", code, ExitFindings, stderr.String())
	}
}

func TestCLILinkAndPathAtomicStdin(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	extDir := filepath.Join(t.TempDir(), "Demo_Skill")

	if err := os.MkdirAll(extDir, 0o750); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	if err := os.WriteFile(
		filepath.Join(extDir, "SKILL.md"),
		[]byte("---\nname: demo-skill\ndescription: Demo skill.\n---\n\n# demo-skill\n"),
		0o600,
	); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdLinkName, extDir, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitOK {
		t.Fatalf("link exit = %d, want %d (stderr=%s)", code, ExitOK, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdPathName, "-", testFlagHome, homeDir}, runOptions{
		stdin:  strings.NewReader("demo-skill\r\nunknown-skill\r\n"),
		stdout: &stdout,
		stderr: &stderr,
		getenv: emptyEnv,
	})
	if code != ExitUsage {
		t.Fatalf("path - with unknown exit = %d, want %d (stderr=%s)", code, ExitUsage, stderr.String())
	}

	if stdout.Len() != 0 {
		t.Fatalf("expected zero stdout on atomic validation failure, got %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdPathName, "-", testJSONArg, testFlagHome, homeDir}, runOptions{
		stdin:  strings.NewReader("\n   \r\n"),
		stdout: &stdout,
		stderr: &stderr,
		getenv: emptyEnv,
	})
	if code != ExitOK {
		t.Fatalf("path - empty stdin exit = %d, want %d", code, ExitOK)
	}

	var pathOut PathOutput
	if err := json.Unmarshal(stdout.Bytes(), &pathOut); err != nil {
		t.Fatalf("unmarshal path json: %v", err)
	}

	if len(pathOut.Paths) != 0 {
		t.Fatalf("expected empty paths slice, got %+v", pathOut)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdPathName, "demo-skill", testJSONArg, testFlagHome, homeDir}, runOptions{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		getenv: emptyEnv,
	})
	if code != ExitOK {
		t.Fatalf("path demo-skill --json exit = %d, want %d (stderr=%s)", code, ExitOK, stderr.String())
	}

	if err := json.Unmarshal(stdout.Bytes(), &pathOut); err != nil {
		t.Fatalf("unmarshal path json: %v", err)
	}

	if len(pathOut.Paths) != 1 || !strings.HasSuffix(pathOut.Paths[0], "Demo_Skill") {
		t.Fatalf("unexpected paths: %+v", pathOut)
	}
}

func TestCLIEditGuardsAndConfigPrecedence(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    testSkillEditMe,
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	cfg := schema.NewConfig()
	cfg.Editor = new("config-editor --wait")

	if err := schema.SaveConfig(library.ConfigFilePath(homeDir), cfg); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}

	editorEnv := mapEnv(map[string]string{"EDITOR": "env-editor"})

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdEditName, testSkillEditMe, testJSONArg, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitUsage {
		t.Fatalf("edit --json exit = %d, want %d", code, ExitUsage)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdEditName, testSkillEditMe, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitUsage {
		t.Fatalf("edit non-TTY exit = %d, want %d", code, ExitUsage)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdEditName, testSkillEditMe, testFlagDryRun, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: editorEnv})
	if code != ExitOK {
		t.Fatalf("edit --dry-run exit = %d, want %d (stderr=%s)", code, ExitOK, stderr.String())
	}

	if !strings.Contains(stdout.String(), "config-editor --wait ") {
		t.Fatalf("expected config.json editor to take precedence over $EDITOR, got: %s", stdout.String())
	}

	noopScript := filepath.Join(t.TempDir(), "noop.sh")
	if err := os.WriteFile(noopScript, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(noop.sh) error = %v", err)
	}

	//nolint:gosec // Test helper script must be executable by exec.CommandContext.
	if err := os.Chmod(noopScript, 0o700); err != nil {
		t.Fatalf("Chmod(noop.sh) error = %v", err)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdEditName, testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader("1\n"),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
		getenv:      mapEnv(map[string]string{testEnvEditor: noopScript}),
	})
	if code != ExitOK {
		t.Fatalf("interactive edit exit = %d, want %d (stderr=%s)", code, ExitOK, stderr.String())
	}

	if strings.TrimSpace(stdout.String()) != "No changes." {
		t.Fatalf("expected 'No changes.', got %q", stdout.String())
	}
}

func TestCLINewEditNonTTYAndMissingEditorPreflight(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	var stdout, stderr bytes.Buffer

	// Non-TTY new --edit must exit 2 without creating the skill.
	code := runWithOptions(t.Context(), []string{cmdNewName, "non-tty-skill", testFlagEdit, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitUsage {
		t.Fatalf("new --edit non-TTY exit = %d, want %d (stderr=%s)", code, ExitUsage, stderr.String())
	}

	if _, err := os.Lstat(library.SkillStorePath(homeDir, "non-tty-skill")); !os.IsNotExist(err) {
		t.Fatalf("expected non-TTY new --edit not to create skill")
	}

	// TTY new --edit with no editor configured must exit 2 WITHOUT creating the skill on disk.
	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdNewName, "no-editor-skill", testFlagEdit, testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
		getenv:      emptyEnv,
	})
	if code != ExitUsage {
		t.Fatalf("new --edit no editor exit = %d, want %d (stderr=%s)", code, ExitUsage, stderr.String())
	}

	if _, err := os.Lstat(library.SkillStorePath(homeDir, "no-editor-skill")); !os.IsNotExist(err) {
		t.Fatalf("expected new --edit with missing editor not to write skill to disk")
	}
}

func TestCLIPathNoArgsQuietAndEditNonZeroExit(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "path-skill",
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	// 1. ars path with no args prints canonical homeDir.
	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdPathName, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitOK || strings.TrimSpace(stdout.String()) == "" {
		t.Fatalf("path no-args exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// 2. ars path --quiet <skill> still emits path to stdout.
	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdPathName, "-q", "path-skill", testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitOK || !strings.HasSuffix(strings.TrimSpace(stdout.String()), "path-skill") {
		t.Fatalf("path -q exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// 3. ars edit with non-zero editor exit returns ExitRuntime (1).
	failScript := filepath.Join(t.TempDir(), "fail.sh")
	if err := os.WriteFile(failScript, []byte("#!/bin/sh\nexit 1\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(fail.sh) error = %v", err)
	}

	//nolint:gosec // Test helper script must be executable by exec.CommandContext.
	if err := os.Chmod(failScript, 0o700); err != nil {
		t.Fatalf("Chmod(fail.sh) error = %v", err)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdEditName, "path-skill", testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
		getenv:      mapEnv(map[string]string{testEnvEditor: failScript}),
	})
	if code != ExitRuntime {
		t.Fatalf("edit failing editor exit = %d, want %d (stderr=%s)", code, ExitRuntime, stderr.String())
	}
}

func TestCLINewEditMalformedEditorAndEnableConflict(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	// 1. Malformed editor command (unclosed quote) must exit 2 without creating skill.
	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdNewName, "bad-ed-skill", testFlagEdit, testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
		getenv:      mapEnv(map[string]string{testEnvEditor: `code "--wait`}),
	})
	if code != ExitUsage {
		t.Fatalf("new --edit malformed editor exit = %d, want %d (stderr=%s)", code, ExitUsage, stderr.String())
	}

	if _, err := os.Lstat(library.SkillStorePath(homeDir, "bad-ed-skill")); !os.IsNotExist(err) {
		t.Fatalf("expected malformed editor preflight not to write skill to disk")
	}

	// 2. Initialize project with an unmanaged target conflict and verify new --enable --dry-run exits 3.
	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{testCmdInit, testFlagHome, homeDir, "-C", projDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%s)", code, stderr.String())
	}

	unmanagedDir := filepath.Join(projDir, ".agents", "skills", "cskill")
	if err := os.MkdirAll(unmanagedDir, 0o750); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdNewName, "cskill", testFlagEnable, testFlagDryRun, testFlagHome, homeDir, "-C", projDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitFindings {
		t.Fatalf("new --enable --dry-run conflict exit = %d, want %d (stderr=%s)", code, ExitFindings, stderr.String())
	}

	// 3. Live new --enable --edit with conflict still launches editor and preserves exit 3.
	markerFile := filepath.Join(t.TempDir(), "editor-ran")
	edScript := filepath.Join(t.TempDir(), "touch.sh")

	if err := os.WriteFile(edScript, []byte("#!/bin/sh\ntouch "+markerFile+"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(touch.sh) error = %v", err)
	}

	//nolint:gosec // Test helper script must be executable by exec.CommandContext.
	if err := os.Chmod(edScript, 0o700); err != nil {
		t.Fatalf("Chmod(touch.sh) error = %v", err)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdNewName, "cskill", testFlagEnable, testFlagEdit, testFlagHome, homeDir, "-C", projDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
		getenv:      mapEnv(map[string]string{testEnvEditor: edScript}),
	})
	if code != ExitFindings {
		t.Fatalf("new --enable --edit conflict exit = %d, want %d (stderr=%s)", code, ExitFindings, stderr.String())
	}

	if _, err := os.Stat(markerFile); err != nil {
		t.Fatalf("expected editor to run despite enable conflict, marker err=%v", err)
	}
}

func TestLinkJSONAndIdempotentBranches(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	var stdout, stderr bytes.Buffer

	if code := runWithOptions(t.Context(), []string{testCmdInit, testFlagHome, homeDir, "-C", projDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%s)", code, stderr.String())
	}

	extA := writeCLISkill(t, t.TempDir(), "my-link", "---\nname: my-link\ndescription: External A.\n---\n")

	stdout.Reset()
	stderr.Reset()

	code := runWithOptions(t.Context(), []string{cmdLinkName, extA, testFlagEnable, testFlagJSON, testFlagHome, homeDir, "-C", projDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitOK || !strings.Contains(stdout.String(), `"command":"link"`) || !strings.Contains(stdout.String(), `"actions"`) {
		t.Fatalf("link --json --enable exit = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	outsideDir := t.TempDir()

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdLinkName, extA, testFlagEnable, testFlagHome, homeDir, "-C", outsideDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitOK || !strings.Contains(stdout.String(), "already linked") || !strings.Contains(stdout.String(), "ars init") {
		t.Fatalf("idempotent link exit = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestLinkConflictAndForceBranches(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	var stdout, stderr bytes.Buffer

	if code := runWithOptions(t.Context(), []string{testCmdInit, testFlagHome, homeDir, "-C", projDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%s)", code, stderr.String())
	}

	extA := writeCLISkill(t, t.TempDir(), "my-link", "---\nname: my-link\ndescription: External A.\n---\n")

	extB := writeCLISkill(t, t.TempDir(), "my-link", "---\nname: my-link\ndescription: External B.\n---\n")

	if code := runWithOptions(t.Context(), []string{cmdLinkName, extA, testFlagEnable, testFlagHome, homeDir, "-C", projDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); code != ExitOK {
		t.Fatalf("initial link exit = %d (stderr=%s)", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()

	if code := runWithOptions(t.Context(), []string{cmdLinkName, extB, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); code != ExitFindings || !strings.Contains(stderr.String(), testFlagForce) {
		t.Fatalf("link conflict human exit = %d stderr=%q", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()

	if code := runWithOptions(t.Context(), []string{cmdLinkName, extB, testFlagJSON, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); code != ExitFindings || !strings.Contains(stdout.String(), `"errors"`) {
		t.Fatalf("link conflict json exit = %d stdout=%q", code, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()

	if code := runWithOptions(t.Context(), []string{cmdLinkName, extB, testFlagForce, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); code != ExitOK || !strings.Contains(stdout.String(), "Saved link-replace backup:") || !strings.Contains(stdout.String(), "Affected registered projects: 1") {
		t.Fatalf("link --force exit = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestAuthorJSONConflictsAndExitMappings(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	var stdout, stderr bytes.Buffer

	if code := runWithOptions(t.Context(), []string{testCmdInit, testFlagHome, homeDir, "-C", projDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%s)", code, stderr.String())
	}

	// Empty store interactive picker exits 0 with stderr guidance.
	stdout.Reset()
	stderr.Reset()

	code := runWithOptions(t.Context(), []string{cmdEditName, testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
		getenv:      emptyEnv,
	})
	if code != ExitOK || !strings.Contains(stderr.String(), "No skills installed yet") {
		t.Fatalf("empty picker exit = %d stderr=%q", code, stderr.String())
	}

	// ars new --enable --json with unmanaged target conflict exits 3.
	if err := os.MkdirAll(filepath.Join(projDir, ".agents", "skills", "jconf"), 0o750); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdNewName, "jconf", testFlagEnable, testFlagJSON, testFlagHome, homeDir, "-C", projDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitFindings || !strings.Contains(stdout.String(), `"errors"`) {
		t.Fatalf("new --enable --json conflict exit = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// LinkTargetError -> ExitUsage (2), DanglingLinkError -> ExitRuntime (1).
	stdout.Reset()
	stderr.Reset()

	if c := runWithOptions(t.Context(), []string{cmdLinkName, filepath.Join(t.TempDir(), "missing"), testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); c != ExitUsage {
		t.Fatalf("link missing target exit = %d, want %d", c, ExitUsage)
	}

	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), library.SkillStorePath(homeDir, "dangling")); err != nil {
		t.Fatalf("Symlink() error = %v", err)
	}

	stdout.Reset()
	stderr.Reset()

	if c := runWithOptions(t.Context(), []string{cmdPathName, "dangling", testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); c != ExitRuntime {
		t.Fatalf("path dangling exit = %d, want %d (stderr=%s)", c, ExitRuntime, stderr.String())
	}
}

func TestEditCLIUsageAndSavedSummary(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	var stdout, stderr bytes.Buffer

	if code := runWithOptions(t.Context(), []string{cmdNewName, testSkillEditMe, testFlagHome, homeDir}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv}); code != ExitOK {
		t.Fatalf("new exit = %d (stderr=%s)", code, stderr.String())
	}

	trueEnv := mapEnv(map[string]string{testEnvEditor: "true"})

	for _, args := range [][]string{
		{cmdEditName, "a", "b", "c", testFlagHome, homeDir},
		{cmdEditName, testSkillEditMe, "--create", testFlagHome, homeDir},
		{cmdEditName, testSkillEditMe, "../escape.md", testFlagDryRun, testFlagHome, homeDir},
	} {
		stdout.Reset()
		stderr.Reset()

		if c := runWithOptions(t.Context(), args, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: trueEnv}); c != ExitUsage {
			t.Fatalf("args %v exit = %d, want %d (stderr=%s)", args, c, ExitUsage, stderr.String())
		}
	}

	editScript := filepath.Join(t.TempDir(), "append.sh")
	if err := os.WriteFile(editScript, []byte("#!/bin/sh\nprintf '\\nEdited line.\\n' >> \"$1\"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(append.sh) error = %v", err)
	}

	//nolint:gosec // Test helper script must be executable by exec.CommandContext.
	if err := os.Chmod(editScript, 0o700); err != nil {
		t.Fatalf("Chmod(append.sh) error = %v", err)
	}

	stdout.Reset()
	stderr.Reset()

	code := runWithOptions(t.Context(), []string{cmdEditName, testSkillEditMe, testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
		getenv:      mapEnv(map[string]string{testEnvEditor: editScript}),
	})
	if code != ExitOK || !strings.Contains(stdout.String(), "Saved ") {
		t.Fatalf("edit saved exit = %d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}
