package completion

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

func TestScript_AllShells(t *testing.T) {
	t.Parallel()

	requiredTokens := []string{
		"add", "find", "completion", "doctor", "lint", "sync",
		"ls", "search", "rm", "up", "st", "target", "profiles", "backup", "project", "remove",
		"on-conflict", "kind", "sort", "ignore", "lint.ignoreRules", "ignoreMode",
		"__complete", "skills", "profiles", "targets", "backup-skills",
	}

	requiredTokens = append(requiredTokens, naming.AllLintRuleIDs()...)
	requiredTokens = append(requiredTokens, naming.AllDoctorCheckIDs()...)
	requiredTokens = append(requiredTokens, schema.AllConfigKeys()...)

	for _, shell := range AllShells() {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()

			script, err := Script(shell)
			if err != nil {
				t.Fatalf("Script(%q) unexpected error: %v", shell, err)
			}

			if strings.TrimSpace(script) == "" {
				t.Fatalf("Script(%q) returned empty script", shell)
			}

			for _, tok := range requiredTokens {
				if !strings.Contains(script, tok) {
					t.Errorf("Script(%q) missing required token %q", shell, tok)
				}
			}

			if strings.Contains(script, "eval ") {
				t.Errorf("Script(%q) must not shell-eval untrusted data", shell)
			}
		})
	}
}

func TestScript_BashSyntaxValid(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}

	script, err := Script(ShellBash)
	if err != nil {
		t.Fatalf("Script(bash) unexpected error: %v", err)
	}

	cmd := exec.CommandContext(t.Context(), "bash", "-n")
	cmd.Stdin = strings.NewReader(script)

	if out, runErr := cmd.CombinedOutput(); runErr != nil {
		t.Fatalf("bash -n rejected generated bash completion script: %v\n%s", runErr, string(out))
	}
}

func TestScript_UnsupportedShell(t *testing.T) {
	t.Parallel()

	_, err := Script("tcsh")
	if err == nil {
		t.Fatal("Script(\"tcsh\") succeeded, want error")
	}

	if _, ok := errors.AsType[*UnsupportedShellError](err); !ok {
		t.Fatalf("error type = %T, want *UnsupportedShellError", err)
	}
}

func TestCompleteTopic_Skills(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Missing lock.json -> empty.
	if got := CompleteTopic(TopicSkills, homeDir, homeDir); len(got) != 0 {
		t.Fatalf("missing lock.json returned %v, want empty", got)
	}

	// Valid lock.json -> sorted skill names.
	lf := schema.NewLockFile()
	lf.Skills["zeta-skill"] = schema.LockEntry{Kind: schema.KindLocal}
	lf.Skills["alpha-skill"] = schema.LockEntry{Kind: schema.KindGit}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	got := CompleteTopic(TopicSkills, homeDir, homeDir)
	want := []string{"alpha-skill", "zeta-skill"}

	if !slices.Equal(got, want) {
		t.Errorf("CompleteTopic(skills) = %v, want %v", got, want)
	}

	// Corrupt lock.json -> silent empty.
	if err := os.WriteFile(filepath.Join(homeDir, "lock.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("WriteFile corrupt lock: %v", err)
	}

	if got := CompleteTopic(TopicSkills, homeDir, homeDir); len(got) != 0 {
		t.Errorf("corrupt lock.json returned %v, want empty", got)
	}
}

func TestCompleteTopic_Profiles(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		"web-dev": {"react"},
		"backend": {"go-api"},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	got := CompleteTopic(TopicProfiles, homeDir, homeDir)
	want := []string{"backend", "web-dev"}

	if !slices.Equal(got, want) {
		t.Errorf("CompleteTopic(profiles) = %v, want %v", got, want)
	}

	// Corrupt config.json -> silent empty.
	if err := os.WriteFile(filepath.Join(homeDir, "config.json"), []byte("bad"), 0o600); err != nil {
		t.Fatalf("WriteFile corrupt config: %v", err)
	}

	if got := CompleteTopic(TopicProfiles, homeDir, homeDir); len(got) != 0 {
		t.Errorf("corrupt config.json returned %v, want empty", got)
	}
}

func TestCompleteTopic_Targets(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	subDir := filepath.Join(projDir, "nested", "dir")

	if err := os.MkdirAll(subDir, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	// Outside project -> silent empty.
	if got := CompleteTopic(TopicTargets, homeDir, subDir); len(got) != 0 {
		t.Fatalf("outside project returned %v, want empty", got)
	}

	manifest := schema.NewManifest()
	manifest.Targets = []string{".claude/skills", ".agents/skills"}

	if err := schema.SaveManifest(filepath.Join(projDir, "ars.json"), homeDir, manifest); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	got := CompleteTopic(TopicTargets, homeDir, subDir)
	want := []string{".agents/skills", ".claude/skills"}

	if !slices.Equal(got, want) {
		t.Errorf("CompleteTopic(targets) = %v, want %v", got, want)
	}

	// Corrupt manifest -> silent empty.
	if err := os.WriteFile(filepath.Join(projDir, "ars.json"), []byte(`{"schemaVersion":1,"targets":["../escape"]}`), 0o600); err != nil {
		t.Fatalf("WriteFile corrupt manifest: %v", err)
	}

	if got := CompleteTopic(TopicTargets, homeDir, subDir); len(got) != 0 {
		t.Errorf("corrupt manifest returned %v, want empty", got)
	}
}

func TestCompleteTopic_BackupSkills(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	backupsDir := filepath.Join(homeDir, "backups", "skills")

	if err := os.MkdirAll(backupsDir, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}

	dirs := []string{
		"beta-skill-20261219T120000Z",
		"beta-skill-20261219T120000Z-2",
		"alpha-skill-20261218T080000Z",
		"INVALID_NAME-20261219T120000Z",
		"no-timestamp",
		"-leading-dash-20261219T120000Z",
	}

	for _, name := range dirs {
		if err := os.Mkdir(filepath.Join(backupsDir, name), 0o750); err != nil {
			t.Fatalf("Mkdir(%q): %v", name, err)
		}
	}

	// Regular file and symlink must be ignored.
	if err := os.WriteFile(filepath.Join(backupsDir, "file-skill-20261219T120000Z"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	externalDir := t.TempDir()
	if err := os.Symlink(externalDir, filepath.Join(backupsDir, "sym-skill-20261219T120000Z")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	got := CompleteTopic(TopicBackupSkills, homeDir, homeDir)
	want := []string{"alpha-skill", "beta-skill"}

	if !slices.Equal(got, want) {
		t.Errorf("CompleteTopic(backup-skills) = %v, want %v", got, want)
	}
}

func TestCompleteTopic_UnknownTopic(t *testing.T) {
	t.Parallel()

	if got := CompleteTopic("unknown", t.TempDir(), t.TempDir()); len(got) != 0 {
		t.Errorf("CompleteTopic(unknown) = %v, want empty", got)
	}
}

func TestCompleteTopic_SymlinksEmptyWorkDirAndInvalidDates(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	outsideDir := t.TempDir()

	// Write valid lock/config outside homeDir and symlink them into homeDir.
	outsideLock := filepath.Join(outsideDir, "lock.json")
	if err := os.WriteFile(outsideLock, []byte(`{"schemaVersion":1,"skills":{"leaked-skill":{"kind":"local","source":"/tmp/x"}}}`), 0o600); err != nil {
		t.Fatalf("write outside lock: %v", err)
	}

	outsideCfg := filepath.Join(outsideDir, "config.json")
	if err := os.WriteFile(outsideCfg, []byte(`{"schemaVersion":1,"profiles":{"leaked-profile":["a"]}}`), 0o600); err != nil {
		t.Fatalf("write outside config: %v", err)
	}

	if err := os.Symlink(outsideLock, filepath.Join(homeDir, "lock.json")); err != nil {
		t.Fatalf("symlink lock.json: %v", err)
	}

	if err := os.Symlink(outsideCfg, filepath.Join(homeDir, "config.json")); err != nil {
		t.Fatalf("symlink config.json: %v", err)
	}

	if got := CompleteTopic(TopicSkills, homeDir, ""); len(got) != 0 {
		t.Errorf("symlinked lock.json skills = %v, want empty", got)
	}

	if got := CompleteTopic(TopicProfiles, homeDir, ""); len(got) != 0 {
		t.Errorf("symlinked config.json profiles = %v, want empty", got)
	}

	// Empty workDir must not fall back to process cwd.
	if got := CompleteTopic(TopicTargets, homeDir, ""); len(got) != 0 {
		t.Errorf("empty workDir targets = %v, want empty", got)
	}

	// Invalid calendar date in backup directory name must be ignored.
	backupsDir := filepath.Join(homeDir, "backups", "skills")
	if err := os.MkdirAll(filepath.Join(backupsDir, "react-20269999T999999Z"), 0o750); err != nil {
		t.Fatalf("mkdir invalid date backup: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(backupsDir, "valid-skill-20261219T120000Z-2"), 0o750); err != nil {
		t.Fatalf("mkdir valid collision backup: %v", err)
	}

	got := CompleteTopic(TopicBackupSkills, homeDir, "")
	if !slices.Equal(got, []string{"valid-skill"}) {
		t.Errorf("backup-skills = %v, want [valid-skill]", got)
	}
}

func findBashWithCompgen(t *testing.T) string {
	t.Helper()

	if exec.CommandContext(t.Context(), "bash", "-c", "type compgen >/dev/null 2>&1").Run() == nil {
		return "bash"
	}

	if exec.CommandContext(t.Context(), "/usr/bin/bash", "-c", "type compgen >/dev/null 2>&1").Run() == nil {
		return "/usr/bin/bash"
	}

	return ""
}

func TestBashScript_ValueFlagsAndSpacedPaths(t *testing.T) {
	t.Parallel()

	bashBin := findBashWithCompgen(t)
	if bashBin == "" {
		t.Skip("bash with programmable completion not available")
	}

	script, err := Script(ShellBash)
	if err != nil {
		t.Fatalf("Script(bash): %v", err)
	}

	tmpDir := t.TempDir()

	spacedDir := filepath.Join(tmpDir, "my dir with spaces")
	if err := os.MkdirAll(spacedDir, 0o750); err != nil {
		t.Fatalf("mkdir spacedDir: %v", err)
	}

	// 1. Verify value-taking flag (--keep 5) does not consume subcmd slot.
	// 2. Verify _ars_compgen_paths preserves directory names containing spaces.
	driver := script + `
COMP_WORDS=(ars backups --keep 5 "")
COMP_CWORD=4
_ars
printf 'SUB:%s\n' "${COMPREPLY[@]}"
cd "$TEST_TMPDIR" || exit 1
COMP_WORDS=(ars --home "my")
COMP_CWORD=2
_ars
printf 'DIR:%s\n' "${COMPREPLY[@]}"
`

	var cmd *exec.Cmd
	if bashBin == "/usr/bin/bash" {
		cmd = exec.CommandContext(t.Context(), "/usr/bin/bash", "-s")
	} else {
		cmd = exec.CommandContext(t.Context(), "bash", "-s")
	}

	cmd.Stdin = strings.NewReader(driver)

	cmd.Env = append(os.Environ(), "TEST_TMPDIR="+tmpDir)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bash driver failed: %v\n%s", err, string(out))
	}

	text := string(out)
	if !strings.Contains(text, "SUB:list\n") || !strings.Contains(text, "SUB:prune\n") {
		t.Errorf("expected backups subcommands after --keep 5, got:\n%s", text)
	}

	if !strings.Contains(text, "DIR:my dir with spaces\n") {
		t.Errorf("expected unsplit spaced directory name, got:\n%s", text)
	}
}
