package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/completion"
	"github.com/not-lucky/ars/internal/schema"
)

func TestCompletionCommand_AllShellsAndErrors(t *testing.T) {
	t.Parallel()

	for _, shell := range completion.AllShells() {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := Run(t.Context(), []string{cmdCompletionName, shell, testFlagQuiet}, strings.NewReader(""), &stdout, &stderr)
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
		{name: "incompatible with json", args: []string{cmdCompletionName, "bash", testJSONArg}},
	}

	for _, tt := range errorCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := Run(t.Context(), tt.args, strings.NewReader(""), &stdout, &stderr)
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

			start := time.Now()
			code := Run(t.Context(), tt.args, strings.NewReader(""), &stdout, &stderr)
			elapsed := time.Since(start)

			if code != ExitOK {
				t.Fatalf("exit = %d, want 0 (stderr: %s)", code, stderr.String())
			}

			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}

			if stdout.String() != tt.want {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.want)
			}

			if elapsed > 100*time.Millisecond {
				t.Errorf("__complete took %v, want < 100ms", elapsed)
			}
		})
	}

	// --json rejected with exit 2.
	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{testFlagHome, homeDir, cmdHiddenCompleteName, completion.TopicSkills, testJSONArg}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitUsage {
		t.Errorf("__complete --json exit = %d, want %d", code, ExitUsage)
	}
}

func TestHiddenComplete_NotVisibleInHelp(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{"--help"}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("--help exit = %d, want 0", code)
	}

	if strings.Contains(stdout.String(), cmdHiddenCompleteName) {
		t.Errorf("root help must not expose hidden __complete command:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdHelpName, cmdHiddenCompleteName}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitUsage {
		t.Errorf("help __complete exit = %d, want %d", code, ExitUsage)
	}
}
