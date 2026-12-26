package cli

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testEnvHome    = "ARS_HOME"
	testEnvEditor  = "ARS_EDITOR"
	testEnvNoColor = "NO_COLOR"
)

// arsTestBin holds the path to the compiled ars binary built once in TestMain.
var arsTestBin string

func TestMain(m *testing.M) {
	tmpDir, err := os.MkdirTemp("", "ars-e2e-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create temp dir for ars test binary: %v\n", err)
		os.Exit(1)
	}

	binName := "ars"
	if os.PathSeparator == '\\' {
		binName = "ars.exe"
	}

	binPath := filepath.Join(tmpDir, binName)

	cmd := exec.CommandContext(context.Background(), "go", "build", "-o", binPath, "github.com/not-lucky/ars/cmd/ars") //nolint:gosec // builds test binary from fixed package path
	if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
		fmt.Fprintf(os.Stderr, "build ars test binary: %v\n%s\n", buildErr, out)

		_ = os.RemoveAll(tmpDir)

		os.Exit(1)
	}

	arsTestBin = binPath

	code := m.Run()
	_ = os.RemoveAll(tmpDir)

	os.Exit(code)
}

// emptyEnv returns an empty string for every environment variable lookup so
// in-process CLI tests never observe ambient host variables.
func emptyEnv(string) string { return "" }

// mapEnv returns a getenv lookup backed exclusively by vars.
func mapEnv(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

// e2eEnv encapsulates an isolated HOME, ARS_HOME, and workspace directory for
// black-box E2E tests against the compiled ars binary and cli.Run.
type e2eEnv struct {
	rootDir string
	homeDir string
	arsHome string
}

// newE2EEnv creates a fully isolated temporary environment for a test.
func newE2EEnv(tb testing.TB) *e2eEnv {
	tb.Helper()

	rootDir := tb.TempDir()
	homeDir := filepath.Join(rootDir, "home")
	arsHome := filepath.Join(homeDir, ".ars")

	if err := os.MkdirAll(homeDir, 0o750); err != nil {
		tb.Fatalf("create isolated home dir: %v", err)
	}

	return &e2eEnv{
		rootDir: rootDir,
		homeDir: homeDir,
		arsHome: arsHome,
	}
}

// sanitizedProcessEnv strips ambient ARS, Git, editor, and HOME variables and
// merges defaults followed by caller overrides.
func sanitizedProcessEnv(defaults, extra []string) []string {
	strip := map[string]bool{
		testEnvHome:                        true,
		testEnvEditor:                      true,
		"ARS_GIT_TIMEOUT":                  true,
		"ARS_SKILLS_SH_URL":                true,
		"ARS_HTTP_TIMEOUT":                 true,
		"HOME":                             true,
		"XDG_CONFIG_HOME":                  true,
		testEnvNoColor:                     true,
		"TERM":                             true,
		"GIT_DIR":                          true,
		"GIT_WORK_TREE":                    true,
		"GIT_COMMON_DIR":                   true,
		"GIT_INDEX_FILE":                   true,
		"GIT_OBJECT_DIRECTORY":             true,
		"GIT_CONFIG_GLOBAL":                true,
		"GIT_CONFIG_SYSTEM":                true,
		"GIT_CONFIG_NOSYSTEM":              true,
		"GIT_CONFIG_COUNT":                 true,
		"GIT_CONFIG_PARAMETERS":            true,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
		"GIT_CONFIG":                       true,
		"VISUAL":                           true,
		"EDITOR":                           true,
	}

	overrides := make(map[string]bool, len(extra))

	for _, kv := range extra {
		if k, _, ok := strings.Cut(kv, "="); ok {
			overrides[k] = true
		}
	}

	env := make([]string, 0, len(os.Environ())+len(defaults)+len(extra))

	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || strip[k] || overrides[k] ||
			strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
			continue
		}

		env = append(env, kv)
	}

	for _, kv := range defaults {
		k, _, _ := strings.Cut(kv, "=")
		if !overrides[k] {
			env = append(env, kv)
		}
	}

	return append(env, extra...)
}

// baseEnv constructs a sanitized subprocess environment isolated to e.homeDir
// and e.arsHome without mutating the test process environment.
func (e *e2eEnv) baseEnv(extra ...string) []string {
	defaults := []string{
		"HOME=" + e.homeDir,
		"ARS_HOME=" + e.arsHome,
		"XDG_CONFIG_HOME=" + filepath.Join(e.homeDir, ".config"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=maintenance.auto",
		"GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=gc.auto",
		"GIT_CONFIG_VALUE_1=0",
	}

	return sanitizedProcessEnv(defaults, extra)
}

// runBin executes the compiled ars binary in workDir with isolated env vars.
func (e *e2eEnv) runBin(
	t *testing.T,
	workDir string,
	stdin string,
	extraEnv []string,
	args ...string,
) (string, string, int) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), arsTestBin, args...) //nolint:gosec // invokes test-built ars binary
	if workDir != "" {
		cmd.Dir = workDir
	}

	cmd.Env = e.baseEnv(extraEnv...)
	cmd.Stdin = strings.NewReader(stdin)

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return stdout.String(), stderr.String(), exitErr.ExitCode()
	}

	t.Fatalf("run ars binary %v: %v (stderr: %s)", args, err, stderr.String())

	return "", "", -1
}

// mustBin runs the compiled ars binary and fails the test if exit code != wantCode.
func (e *e2eEnv) mustBin(
	t *testing.T,
	workDir string,
	wantCode int,
	extraEnv []string,
	args ...string,
) (string, string) {
	t.Helper()

	stdout, stderr, code := e.runBin(t, workDir, "", extraEnv, args...)
	if code != wantCode {
		t.Fatalf("ars %v: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", args, code, wantCode, stdout, stderr)
	}

	return stdout, stderr
}

// runE2EGit runs git in dir with sanitized Git env and isolated author identity.
func runE2EGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test helper runs git on temp dirs
	cmd.Dir = dir

	cmd.Env = sanitizedProcessEnv([]string{
		"HOME=" + dir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=maintenance.auto",
		"GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=gc.auto",
		"GIT_CONFIG_VALUE_1=0",
		"GIT_AUTHOR_NAME=ARS Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=ARS Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	}, nil)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}

	return strings.TrimSpace(string(out))
}

// createProjectGitRepo initializes a new Git repository for a test project.
func (e *e2eEnv) createProjectGitRepo(t *testing.T, name string) string {
	t.Helper()

	projDir := filepath.Join(e.rootDir, "projects", name)
	if err := os.MkdirAll(projDir, 0o750); err != nil {
		t.Fatalf("mkdir project dir: %v", err)
	}

	runE2EGit(t, projDir, "init", "--initial-branch=main")
	writeE2EFile(t, filepath.Join(projDir, "README.md"), "# "+name+"\n")
	runE2EGit(t, projDir, "add", "README.md")
	runE2EGit(t, projDir, "commit", "-m", "initial")

	return projDir
}

// writeE2EFile creates parent directories and writes content to path.
func writeE2EFile(tb testing.TB, path, content string) {
	tb.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		tb.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		tb.Fatalf("write %s: %v", path, err)
	}
}

// writeE2ESkillDir writes a lint-clean SKILL.md into dir.
func writeE2ESkillDir(tb testing.TB, dir, name, description, body string) {
	tb.Helper()

	if description == "" {
		description = "Skill " + name + " for testing workflows."
	}

	if body == "" {
		body = "# " + name + "\n\nUse this skill for " + name + " tasks.\n"
	}

	content := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s", name, description, body)
	writeE2EFile(tb, filepath.Join(dir, testUpdateSkillMD), content)
}

// createBareRepoWithFiles creates a local bare Git repo and a linked working
// checkout pre-populated with files (map of relative path -> content), returning
// (bareDir, workDir).
func (e *e2eEnv) createBareRepoWithFiles(
	t *testing.T,
	repoName string,
	files map[string]string,
) (string, string) {
	t.Helper()

	bareDir := filepath.Join(e.rootDir, "remotes", repoName+".git")
	workDir := filepath.Join(e.rootDir, "work-remotes", repoName)

	if err := os.MkdirAll(bareDir, 0o750); err != nil {
		t.Fatalf("mkdir bare repo: %v", err)
	}

	if err := os.MkdirAll(workDir, 0o750); err != nil {
		t.Fatalf("mkdir work repo: %v", err)
	}

	runE2EGit(t, bareDir, "init", "--bare", "--initial-branch=main")
	runE2EGit(t, workDir, "init", "--initial-branch=main")
	runE2EGit(t, workDir, "remote", "add", "origin", bareDir)

	for rel, content := range files {
		writeE2EFile(t, filepath.Join(workDir, rel), content)
	}

	runE2EGit(t, workDir, "add", "-A")
	runE2EGit(t, workDir, "commit", "-m", "initial commit")
	runE2EGit(t, workDir, "push", "-u", "origin", "main")

	return bareDir, workDir
}

// gitRedirectEnv writes a temporary gitconfig mapping remoteURL prefixes to
// local bareDirs and returns a GIT_CONFIG_GLOBAL env entry for subprocesses.
func (e *e2eEnv) gitRedirectEnv(t *testing.T, redirects map[string]string) string {
	t.Helper()

	var buf strings.Builder
	buf.WriteString("[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n")

	for remoteURL, bareDir := range redirects {
		fmt.Fprintf(&buf, "[url %q]\n\tinsteadOf = %s\n", bareDir, remoteURL)
	}

	cfgPath := filepath.Join(t.TempDir(), "gitconfig")
	writeE2EFile(t, cfgPath, buf.String())

	return "GIT_CONFIG_GLOBAL=" + cfgPath
}

// decodeJSONObject unmarshals raw JSON into target, failing the test if invalid.
func decodeJSONObject[T any](t *testing.T, raw string) T {
	t.Helper()

	var out T
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("invalid JSON output: %v\nraw:\n%s", err, raw)
	}

	return out
}

// assertSymlinkTarget verifies path is a symlink resolving to wantTarget.
func assertSymlinkTarget(t *testing.T, path, wantTarget string) {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}

	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected %s to be a symlink, got mode %v", path, info.Mode())
	}

	got, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("eval symlink %s: %v", path, err)
	}

	want, err := filepath.EvalSymlinks(wantTarget)
	if err != nil {
		t.Fatalf("eval want target %s: %v", wantTarget, err)
	}

	if got != want {
		t.Fatalf("symlink %s resolves to %s, want %s", path, got, want)
	}
}

// assertPathNotExist fails if path exists (following Lstat so dangling symlinks fail).
func assertPathNotExist(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s not to exist, lstat err=%v", path, err)
	}
}

// assertNoANSI fails the test if s contains an ANSI escape sequence.
func assertNoANSI(t *testing.T, s string) {
	t.Helper()

	if strings.Contains(s, "\x1b[") {
		t.Fatalf("unexpected ANSI escape sequence in output:\n%q", s)
	}
}

// readE2EFile reads path and returns its string contents.
func readE2EFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // test helper reads test-created file
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	return string(data)
}

// addLocalSkill creates a local skill directory under env.rootDir and installs
// it into the library via ars add.
func (e *e2eEnv) addLocalSkill(t *testing.T, name, desc, body string) string {
	t.Helper()

	srcDir := filepath.Join(e.rootDir, "local-sources", name)
	writeE2ESkillDir(t, srcDir, name, desc, body)
	e.mustBin(t, "", ExitOK, nil, "add", srcDir)

	return srcDir
}

// snapshotDirTree returns a map of relative paths to file mode, size, mtime,
// and symlink target for verifying zero mutations under --dry-run.
func snapshotDirTree(t *testing.T, root string) map[string]string {
	t.Helper()

	snap := make(map[string]string)
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return snap
	}

	err := filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		rel, relErr := filepath.Rel(root, p)
		if relErr != nil || rel == "." {
			return relErr
		}

		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}

		target := ""

		if info.Mode()&os.ModeSymlink != 0 {
			var linkErr error

			target, linkErr = os.Readlink(p)
			if linkErr != nil {
				return linkErr
			}
		}

		snap[rel] = fmt.Sprintf("%v:%d:%d:%s", info.Mode(), info.Size(), info.ModTime().UnixNano(), target)

		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}

	return snap
}
