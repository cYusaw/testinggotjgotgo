package cli

import (
	"ars/internal/library"
	"ars/internal/schema"
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testSkillEditMe  = "edit-me"
	testSkillMySkill = "my-skill"
	testFlagEdit     = "--edit"
)

func TestCLINewFlagsAndDryRun(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("ARS_EDITOR", "echo")

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{cmdNewName, testSkillMySkill, testFlagEdit, testJSONArg, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitUsage {
		t.Fatalf("new --edit --json exit = %d, want %d (stderr=%s)", code, ExitUsage, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdNewName, testSkillMySkill, testFlagEdit, testFlagDryRun, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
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

	code = Run(t.Context(), []string{cmdNewName, testSkillMySkill, testJSONArg, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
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

	code = Run(t.Context(), []string{cmdNewName, testSkillMySkill, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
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

	code := Run(t.Context(), []string{cmdLinkName, extDir, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("link exit = %d, want %d (stderr=%s)", code, ExitOK, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = Run(
		t.Context(),
		[]string{cmdPathName, "-", testFlagHome, homeDir},
		strings.NewReader("demo-skill\r\nunknown-skill\r\n"),
		&stdout,
		&stderr,
	)
	if code != ExitUsage {
		t.Fatalf("path - with unknown exit = %d, want %d (stderr=%s)", code, ExitUsage, stderr.String())
	}

	if stdout.Len() != 0 {
		t.Fatalf("expected zero stdout on atomic validation failure, got %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = Run(
		t.Context(),
		[]string{cmdPathName, "-", testJSONArg, testFlagHome, homeDir},
		strings.NewReader("\n   \r\n"),
		&stdout,
		&stderr,
	)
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

	code = Run(
		t.Context(),
		[]string{cmdPathName, "demo-skill", testJSONArg, testFlagHome, homeDir},
		strings.NewReader(""),
		&stdout,
		&stderr,
	)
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

	t.Setenv("ARS_EDITOR", "")
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "env-editor")

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{cmdEditName, testSkillEditMe, testJSONArg, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitUsage {
		t.Fatalf("edit --json exit = %d, want %d", code, ExitUsage)
	}

	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdEditName, testSkillEditMe, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitUsage {
		t.Fatalf("edit non-TTY exit = %d, want %d", code, ExitUsage)
	}

	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdEditName, testSkillEditMe, testFlagDryRun, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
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

	t.Setenv("ARS_EDITOR", noopScript)

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdEditName, testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader("1\n"),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
	})
	if code != ExitOK {
		t.Fatalf("interactive edit exit = %d, want %d (stderr=%s)", code, ExitOK, stderr.String())
	}

	if strings.TrimSpace(stdout.String()) != "No changes." {
		t.Fatalf("expected 'No changes.', got %q", stdout.String())
	}
}

func TestCLINewEditNonTTYAndMissingEditorPreflight(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("ARS_EDITOR", "")
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")

	var stdout, stderr bytes.Buffer

	// Non-TTY new --edit must exit 2 without creating the skill.
	code := Run(t.Context(), []string{cmdNewName, "non-tty-skill", testFlagEdit, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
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
	})
	if code != ExitUsage {
		t.Fatalf("new --edit no editor exit = %d, want %d (stderr=%s)", code, ExitUsage, stderr.String())
	}

	if _, err := os.Lstat(library.SkillStorePath(homeDir, "no-editor-skill")); !os.IsNotExist(err) {
		t.Fatalf("expected new --edit with missing editor not to write skill to disk")
	}
}

func TestCLIPathNoArgsQuietAndEditNonZeroExit(t *testing.T) {
	homeDir := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "path-skill",
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	// 1. ars path with no args prints canonical homeDir.
	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{cmdPathName, testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK || strings.TrimSpace(stdout.String()) == "" {
		t.Fatalf("path no-args exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}

	// 2. ars path --quiet <skill> still emits path to stdout.
	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdPathName, "-q", "path-skill", testFlagHome, homeDir}, strings.NewReader(""), &stdout, &stderr)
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

	t.Setenv("ARS_EDITOR", failScript)

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdEditName, "path-skill", testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
	})
	if code != ExitRuntime {
		t.Fatalf("edit failing editor exit = %d, want %d (stderr=%s)", code, ExitRuntime, stderr.String())
	}
}

func TestCLINewEditMalformedEditorAndEnableConflict(t *testing.T) {
	homeDir := t.TempDir()
	projDir := t.TempDir()

	// 1. Malformed editor command (unclosed quote) must exit 2 without creating skill.
	t.Setenv("ARS_EDITOR", `code "--wait`)

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdNewName, "bad-ed-skill", testFlagEdit, testFlagHome, homeDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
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

	code = Run(t.Context(), []string{"init", testFlagHome, homeDir, "-C", projDir}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("init exit = %d (stderr=%s)", code, stderr.String())
	}

	unmanagedDir := filepath.Join(projDir, ".agents", "skills", "cskill")
	if err := os.MkdirAll(unmanagedDir, 0o750); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdNewName, "cskill", "--enable", testFlagDryRun, testFlagHome, homeDir, "-C", projDir}, strings.NewReader(""), &stdout, &stderr)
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

	t.Setenv("ARS_EDITOR", edScript)

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdNewName, "cskill", "--enable", testFlagEdit, testFlagHome, homeDir, "-C", projDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(true),
	})
	if code != ExitFindings {
		t.Fatalf("new --enable --edit conflict exit = %d, want %d (stderr=%s)", code, ExitFindings, stderr.String())
	}

	if _, err := os.Stat(markerFile); err != nil {
		t.Fatalf("expected editor to run despite enable conflict, marker err=%v", err)
	}
}
