package cli

import (
	"ars/internal/schema"
	"bytes"
	json "encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	testCmdConfig         = "config"
	testFlagHome          = "--home"
	testFlagDryRun        = "--dry-run"
	testFlagQuiet         = "--quiet"
	testSubGet            = "get"
	testSubSet            = "set"
	testSubAdd            = "add"
	testSubRm             = "rm"
	testSubUnset          = "unset"
	testSubPath           = "path"
	testSubList           = "list"
	testKeyDefaultTargets = "defaultTargets"
	testKeyMaxBodyLines   = "lint.maxBodyLines"
	testKeyIgnoreRules    = "lint.ignoreRules"
)

func runConfigTestCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), args, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(false),
		stdoutIsTTY: new(false),
	})

	return code, stdout.String(), stderr.String()
}

func mustReadConfigFile(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path) //nolint:gosec // test fixture path inside t.TempDir()
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return string(raw)
}

func assertExitCode(t *testing.T, got, want int, stderr string) {
	t.Helper()

	if got != want {
		t.Fatalf("exit code = %d, want %d (stderr=%q)", got, want, stderr)
	}
}

func TestConfigReadOnlyDefaultsAndPath(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")

	code, out, errOut := runConfigTestCLI(t, testCmdConfig, testFlagHome, homeDir)
	assertExitCode(t, code, ExitOK, errOut)

	if !strings.Contains(out, testKeyMaxBodyLines) || !strings.Contains(out, "500") {
		t.Fatalf("ars config list missing lint.maxBodyLines default:\n%s", out)
	}

	if _, err := os.Stat(cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only config list created config.json: %v", err)
	}

	code, out, errOut = runConfigTestCLI(t, testCmdConfig, testSubPath, testFlagHome, homeDir, testFlagQuiet)
	assertExitCode(t, code, ExitOK, errOut)

	if strings.TrimSpace(out) != cfgPath {
		t.Fatalf("ars config path = %q, want %q", strings.TrimSpace(out), cfgPath)
	}

	code, out, errOut = runConfigTestCLI(t, testCmdConfig, testSubPath, testFlagHome, homeDir, testFlagJSON)
	assertExitCode(t, code, ExitOK, errOut)

	var pathPayload ConfigPathOutput
	if err := json.Unmarshal([]byte(out), &pathPayload); err != nil {
		t.Fatalf("unmarshal path json: %v (%q)", err, out)
	}

	if pathPayload.Path != cfgPath {
		t.Fatalf("pathPayload.Path = %q, want %q", pathPayload.Path, cfgPath)
	}

	code, out, errOut = runConfigTestCLI(t, testCmdConfig, testSubGet, testKeyMaxBodyLines, testFlagHome, homeDir, testFlagQuiet)
	assertExitCode(t, code, ExitOK, errOut)

	if strings.TrimSpace(out) != "500" {
		t.Fatalf("ars config get lint.maxBodyLines = %q, want 500", strings.TrimSpace(out))
	}
}

func TestConfigDryRunDoesNotWriteOrLock(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")

	code, out, errOut := runConfigTestCLI(
		t,
		testCmdConfig, testSubSet, testKeyMaxBodyLines, "300",
		testFlagHome, homeDir, testFlagDryRun, testFlagJSON,
	)
	assertExitCode(t, code, ExitOK, errOut)

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal dry-run json: %v (%q)", err, out)
	}

	if !env.DryRun || len(env.Actions) != 1 || env.Actions[0].Target != testKeyMaxBodyLines {
		t.Fatalf("unexpected dry-run envelope: %+v", env)
	}

	if _, err := os.Stat(cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run created config.json: %v", err)
	}

	if _, err := os.Stat(filepath.Join(homeDir, ".lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run created .lock: %v", err)
	}
}

func TestConfigSetGetAndUnsetPrunesParent(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")

	code, _, errOut := runConfigTestCLI(t, testCmdConfig, testSubSet, testKeyMaxBodyLines, "300", testFlagHome, homeDir)
	assertExitCode(t, code, ExitOK, errOut)

	code, out, errOut := runConfigTestCLI(t, testCmdConfig, testSubGet, testKeyMaxBodyLines, testFlagHome, homeDir, testFlagJSON)
	assertExitCode(t, code, ExitOK, errOut)

	var getPayload ConfigGetOutput
	if err := json.Unmarshal([]byte(out), &getPayload); err != nil {
		t.Fatalf("unmarshal get json: %v (%q)", err, out)
	}

	if getPayload.Key != testKeyMaxBodyLines || getPayload.Source != string(schema.SourceConfig) {
		t.Fatalf("unexpected getPayload: %+v", getPayload)
	}

	code, _, errOut = runConfigTestCLI(t, testCmdConfig, testSubUnset, testKeyMaxBodyLines, testFlagHome, homeDir)
	assertExitCode(t, code, ExitOK, errOut)

	raw := mustReadConfigFile(t, cfgPath)
	if strings.Contains(raw, `"lint"`) {
		t.Fatalf("expected empty lint parent to be pruned:\n%s", raw)
	}
}

func TestConfigAddRmEdgeCases(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")

	code, _, errOut := runConfigTestCLI(t, testCmdConfig, testSubAdd, testKeyDefaultTargets, ".cursor/skills", testFlagHome, homeDir)
	assertExitCode(t, code, ExitOK, errOut)

	code, out, errOut := runConfigTestCLI(t, testCmdConfig, testSubGet, testKeyDefaultTargets, testFlagHome, homeDir)
	assertExitCode(t, code, ExitOK, errOut)

	if strings.TrimSpace(out) != ".agents/skills,.cursor/skills" {
		t.Fatalf("defaultTargets = %q, want .agents/skills,.cursor/skills", strings.TrimSpace(out))
	}

	code, _, errOut = runConfigTestCLI(t, testCmdConfig, "remove", testKeyDefaultTargets, ".agents/skills", testFlagHome, homeDir)
	assertExitCode(t, code, ExitOK, errOut)

	code, _, errOut = runConfigTestCLI(t, testCmdConfig, testSubRm, testKeyDefaultTargets, ".cursor/skills", testFlagHome, homeDir)
	assertExitCode(t, code, ExitUsage, errOut)

	if !strings.Contains(errOut, "ars config unset defaultTargets") {
		t.Fatalf("expected unset hint in stderr, got %q", errOut)
	}

	code, _, errOut = runConfigTestCLI(t, testCmdConfig, testSubAdd, testKeyIgnoreRules, "body-too-long", testFlagHome, homeDir)
	assertExitCode(t, code, ExitOK, errOut)

	code, _, errOut = runConfigTestCLI(t, testCmdConfig, testSubRm, testKeyIgnoreRules, "body-too-long", testFlagHome, homeDir)
	assertExitCode(t, code, ExitOK, errOut)

	raw := mustReadConfigFile(t, cfgPath)
	if strings.Contains(raw, `"lint"`) {
		t.Fatalf("expected lint object to be pruned after removing last ignoreRule:\n%s", raw)
	}
}

func TestConfigUnknownKeyProfilesHintAndCorruptJSON(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	code, out, errOut := runConfigTestCLI(t, testCmdConfig, testSubGet, "profiles", testFlagHome, homeDir, testFlagJSON)
	assertExitCode(t, code, ExitUsage, errOut)

	if !strings.Contains(errOut, "Use 'ars profile list|show|...'") {
		t.Fatalf("stderr missing profiles hint: %q", errOut)
	}

	var errEnv ErrorEnvelope
	if err := json.Unmarshal([]byte(out), &errEnv); err != nil {
		t.Fatalf("unmarshal error envelope: %v (%q)", err, out)
	}

	if errEnv.Error.Code != ExitUsage || errEnv.Error.Hint != "Use 'ars profile list|show|...'" {
		t.Fatalf("unexpected error envelope: %+v", errEnv)
	}

	code, out, errOut = runConfigTestCLI(t, testCmdConfig, testSubGet, "ignoreMod", testFlagHome, homeDir, testFlagJSON)
	assertExitCode(t, code, ExitUsage, errOut)

	if err := json.Unmarshal([]byte(out), &errEnv); err != nil {
		t.Fatalf("unmarshal unknown key error envelope: %v (%q)", err, out)
	}

	if !slices.Contains(errEnv.Error.Suggestions, "ignoreMode") {
		t.Fatalf("expected ignoreMode in suggestions, got %v", errEnv.Error.Suggestions)
	}

	cfgPath := filepath.Join(homeDir, "config.json")
	if err := os.WriteFile(cfgPath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt config: %v", err)
	}

	code, out, errOut = runConfigTestCLI(t, testCmdConfig, testSubList, testFlagHome, homeDir, testFlagJSON)
	assertExitCode(t, code, ExitRuntime, errOut)

	if err := json.Unmarshal([]byte(out), &errEnv); err != nil {
		t.Fatalf("unmarshal corrupt error envelope: %v (%q)", err, out)
	}

	if errEnv.Error.Code != ExitRuntime {
		t.Fatalf("error envelope code = %d, want %d", errEnv.Error.Code, ExitRuntime)
	}
}

func TestConfigListReportsEnvOverrides(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("ARS_HOME", homeDir)
	t.Setenv("ARS_EDITOR", "nvim")
	t.Setenv("ARS_GIT_TIMEOUT", "90s")
	t.Setenv("NO_COLOR", "1")

	code, out, errOut := runConfigTestCLI(t, testCmdConfig, testSubList, testFlagJSON)
	assertExitCode(t, code, ExitOK, errOut)

	var payload ConfigListOutput
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal list payload: %v (%q)", err, out)
	}

	if payload.Scope != "global" {
		t.Fatalf("scope = %q, want global", payload.Scope)
	}

	if payload.Values["editor"] != "nvim" {
		t.Fatalf("values[editor] = %v, want nvim", payload.Values["editor"])
	}

	if payload.EnvOverrides["ARS_HOME"] != homeDir ||
		payload.EnvOverrides["ARS_EDITOR"] != "nvim" ||
		payload.EnvOverrides["ARS_GIT_TIMEOUT"] != "90s" ||
		payload.EnvOverrides["NO_COLOR"] != "1" {
		t.Fatalf("unexpected envOverrides: %+v", payload.EnvOverrides)
	}

	code, humanOut, errOut := runConfigTestCLI(t, testCmdConfig)
	assertExitCode(t, code, ExitOK, errOut)

	for _, want := range []string{"Active environment overrides:", "ARS_EDITOR", "ARS_GIT_TIMEOUT", "NO_COLOR"} {
		if !strings.Contains(humanOut, want) {
			t.Errorf("human config list missing %q:\n%s", want, humanOut)
		}
	}
}

func TestConfigSetInvalidValueDoesNotCreateLockAndSuggestsLintRule(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	code, out, errOut := runConfigTestCLI(
		t,
		testCmdConfig, testSubSet, testKeyIgnoreRules, "body-too-lon",
		testFlagHome, homeDir, testFlagJSON,
	)
	assertExitCode(t, code, ExitUsage, errOut)

	var errEnv ErrorEnvelope
	if err := json.Unmarshal([]byte(out), &errEnv); err != nil {
		t.Fatalf("unmarshal error envelope: %v (%q)", err, out)
	}

	if !slices.Contains(errEnv.Error.Suggestions, "body-too-long") {
		t.Fatalf("expected body-too-long in suggestions, got %v", errEnv.Error.Suggestions)
	}

	if _, err := os.Stat(filepath.Join(homeDir, ".lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid config set created .lock: %v", err)
	}
}

func TestConfigSetEditorReportsPersistedValueNotEnvOverride(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("ARS_EDITOR", "nvim")

	code, out, errOut := runConfigTestCLI(
		t,
		testCmdConfig, testSubSet, "editor", "vim",
		testFlagHome, homeDir, testFlagJSON,
	)
	assertExitCode(t, code, ExitOK, errOut)

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal set envelope: %v (%q)", err, out)
	}

	if len(env.Actions) != 1 || env.Actions[0].Detail != "set editor = vim" {
		t.Fatalf("unexpected action detail when ARS_EDITOR is set: %+v", env.Actions)
	}
}
