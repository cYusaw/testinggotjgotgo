package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/completion"
	"github.com/not-lucky/ars/internal/schema"
)

func TestCompletionCommand_AllShellsAndErrors(t *testing.T) {
	t.Parallel()

	for _, shell := range completion.AllShells() {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := runWithOptions(t.Context(), []string{cmdCompletionName, shell, testFlagQuiet}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
			if code != ExitOK {
				t.Fatalf("completion %s exit = %d, want 0 (stderr: %s)", shell, code, stderr.String())
			}

			if strings.TrimSpace(stdout.String()) == "" {
				t.Fatalf("completion %s produced empty stdout", shell)
			}

			if stderr.Len() != 0 {
				t.Errorf("completion %s stderr = %q, want empty", shell, stderr.String())
			}
		})
	}

	errorCases := []struct {
		name string
		args []string
	}{
		{name: "missing shell", args: []string{cmdCompletionName}},
		{name: "unknown shell", args: []string{cmdCompletionName, "csh"}},
		{name: "uppercase shell", args: []string{cmdCompletionName, "BASH"}},
		{name: "extra args", args: []string{cmdCompletionName, "bash", "zsh"}},
		{name: "incompatible with json", args: []string{cmdCompletionName, "bash", testJSONArg}},
	}

	for _, tt := range errorCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := runWithOptions(t.Context(), tt.args, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
			if code != ExitUsage {
				t.Errorf("args %v exit = %d, want %d", tt.args, code, ExitUsage)
			}
		})
	}
}

func TestHiddenCompleteCommand_TopicsAndSilentFailure(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	outsideDir := t.TempDir()

	// Seed lock.json, config.json, ars.json, and backups/skills.
	lf := schema.NewLockFile()
	lf.Skills[testQueryReact] = schema.LockEntry{Kind: schema.KindGit}
	lf.Skills["go-style"] = schema.LockEntry{Kind: schema.KindLocal}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{"frontend": {testQueryReact}}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	manifest := schema.NewManifest()
	manifest.Targets = []string{".agents/skills", ".cursor/skills"}

	if err := schema.SaveManifest(filepath.Join(projDir, "ars.json"), homeDir, manifest); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	backupDir := filepath.Join(homeDir, "backups", completion.TopicSkills, "react-20261219T120000Z")
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		t.Fatalf("MkdirAll backupDir: %v", err)
	}

	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: completion.TopicSkills,
			args: []string{testFlagHome, homeDir, cmdHiddenCompleteName, completion.TopicSkills},
			want: "go-style\nreact\n",
		},
		{
			name: "profiles",
			args: []string{testFlagHome, homeDir, cmdHiddenCompleteName, "profiles"},
			want: "frontend\n",
		},
		{
			name: "targets inside project",
			args: []string{testFlagHome, homeDir, "-C", projDir, cmdHiddenCompleteName, "targets"},
			want: ".agents/skills\n.cursor/skills\n",
		},
		{
			name: "targets outside project silent",
			args: []string{testFlagHome, homeDir, "-C", outsideDir, cmdHiddenCompleteName, "targets"},
			want: "",
		},
		{
			name: "backup-skills",
			args: []string{testFlagHome, homeDir, cmdHiddenCompleteName, "backup-skills"},
			want: "react\n",
		},
		{
			name: "unknown topic silent",
			args: []string{testFlagHome, homeDir, cmdHiddenCompleteName, "unknown-topic"},
			want: "",
		},
		{
			name: "invalid flag silent",
			args: []string{cmdHiddenCompleteName, "--badflag", completion.TopicSkills},
			want: "",
		},
		{
			name: "empty home flag silent",
			args: []string{cmdHiddenCompleteName, testFlagHome, "", completion.TopicSkills},
			want: "",
		},
		{
			name: "help flag silent",
			args: []string{cmdHiddenCompleteName, "--help"},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := runWithOptions(t.Context(), tt.args, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})

			if code != ExitOK {
				t.Fatalf("exit = %d, want 0 (stderr: %s)", code, stderr.String())
			}

			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}

			if stdout.String() != tt.want {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.want)
			}
		})
	}

	// --json rejected with exit 2.
	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testFlagHome, homeDir, cmdHiddenCompleteName, completion.TopicSkills, testJSONArg}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitUsage {
		t.Errorf("__complete --json exit = %d, want %d", code, ExitUsage)
	}
}

func TestHiddenComplete_NotVisibleInHelp(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{"--help"}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitOK {
		t.Fatalf("--help exit = %d, want 0", code)
	}

	if strings.Contains(stdout.String(), cmdHiddenCompleteName) {
		t.Errorf("root help must not expose hidden __complete command:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdHelpName, cmdHiddenCompleteName}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitUsage {
		t.Errorf("help __complete exit = %d, want %d", code, ExitUsage)
	}
}

func TestHiddenComplete_EdgeCasesAndCorruptFiles(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(homeDir, "lock.json"), []byte(`{"schemaVersion":1,"skills":{"alpha":{"kind":"local","source":"/tmp/a"}}}`), 0o600); err != nil {
		t.Fatalf("write lock.json: %v", err)
	}

	// Trailing --home, --home=..., double-dash, and version flags.
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"home after __complete", []string{cmdHiddenCompleteName, completion.TopicSkills, testFlagHome, homeDir}, "alpha\n"},
		{"home equals syntax", []string{"--home=" + homeDir, cmdHiddenCompleteName, completion.TopicSkills}, "alpha\n"},
		{"double dash before topic", []string{testFlagHome, homeDir, cmdHiddenCompleteName, "--", completion.TopicSkills}, "alpha\n"},
		{"leading -V silent", []string{"-V", cmdHiddenCompleteName, completion.TopicSkills}, ""},
		{"trailing --version silent", []string{testFlagHome, homeDir, cmdHiddenCompleteName, "--version", completion.TopicSkills}, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := runWithOptions(t.Context(), tc.args, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
			if code != ExitOK || stderr.Len() != 0 || stdout.String() != tc.want {
				t.Errorf("Run(%v) = (code=%d, stdout=%q, stderr=%q), want (0, %q, \"\")", tc.args, code, stdout.String(), stderr.String(), tc.want)
			}
		})
	}

	// Leading --json before __complete is rejected with ExitUsage.
	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testJSONArg, cmdHiddenCompleteName, completion.TopicSkills}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitUsage {
		t.Errorf("leading --json __complete exit = %d, want %d", code, ExitUsage)
	}

	// Typo suggestion must never leak __complete.
	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{"__comple"}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
	if code != ExitUsage {
		t.Errorf("typo __comple exit = %d, want %d", code, ExitUsage)
	}

	if strings.Contains(stderr.String(), cmdHiddenCompleteName) {
		t.Errorf("typo stderr leaked %q: %s", cmdHiddenCompleteName, stderr.String())
	}
}

func TestHiddenComplete_CorruptFilesSilent(t *testing.T) {
	t.Parallel()

	projDir := t.TempDir()

	corruptHome := t.TempDir()
	for _, name := range []string{"lock.json", "config.json"} {
		if err := os.WriteFile(filepath.Join(corruptHome, name), []byte("{corrupt"), 0o600); err != nil {
			t.Fatalf("write corrupt %s: %v", name, err)
		}
	}

	if err := os.WriteFile(filepath.Join(projDir, "ars.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt ars.json: %v", err)
	}

	for _, topic := range []string{completion.TopicSkills, completion.TopicProfiles, completion.TopicTargets} {
		var stdout, stderr bytes.Buffer

		code := runWithOptions(t.Context(), []string{testFlagHome, corruptHome, testFlagCwd, projDir, cmdHiddenCompleteName, topic}, runOptions{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, getenv: emptyEnv})
		if code != ExitOK || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("corrupt %s = (code=%d, out=%q, err=%q), want silent exit 0", topic, code, stdout.String(), stderr.String())
		}
	}
}

func TestHiddenComplete_EnvHomeAndFlagOverride(t *testing.T) {
	t.Parallel()

	envHome := t.TempDir()
	flagHome := t.TempDir()

	if err := os.WriteFile(filepath.Join(envHome, "lock.json"), []byte(`{"schemaVersion":1,"skills":{"env-skill":{"kind":"local","source":"/tmp/e"}}}`), 0o600); err != nil {
		t.Fatalf("write env lock: %v", err)
	}

	if err := os.WriteFile(filepath.Join(flagHome, "lock.json"), []byte(`{"schemaVersion":1,"skills":{"flag-skill":{"kind":"local","source":"/tmp/f"}}}`), 0o600); err != nil {
		t.Fatalf("write flag lock: %v", err)
	}

	env := mapEnv(map[string]string{testEnvHome: envHome})

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdHiddenCompleteName, completion.TopicSkills}, runOptions{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		getenv: env,
	})
	if code != ExitOK || stdout.String() != "env-skill\n" {
		t.Errorf("ARS_HOME __complete = (%d, %q), want (0, env-skill\\n)", code, stdout.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{testFlagHome, flagHome, cmdHiddenCompleteName, completion.TopicSkills}, runOptions{
		stdin:  strings.NewReader(""),
		stdout: &stdout,
		stderr: &stderr,
		getenv: env,
	})
	if code != ExitOK || stdout.String() != "flag-skill\n" {
		t.Errorf("--home override __complete = (%d, %q), want (0, flag-skill\\n)", code, stdout.String())
	}
}
