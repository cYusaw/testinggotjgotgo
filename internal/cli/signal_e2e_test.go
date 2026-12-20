//go:build unix

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

func TestSignalSIGINTDuringStaging(t *testing.T) {
	t.Parallel()

	testSignalDuringStaging(t, syscall.SIGINT, ExitSIGINT)
}

func TestSignalSIGTERMDuringStaging(t *testing.T) {
	t.Parallel()

	testSignalDuringStaging(t, syscall.SIGTERM, ExitSIGTERM)
}

// testSignalDuringStaging spawns the compiled ars binary with a FIFO-synced
// git wrapper so the signal arrives deterministically while a live .staging/
// directory exists, then asserts exact exit code and zero residue.
func testSignalDuringStaging(t *testing.T, sig syscall.Signal, wantCode int) {
	t.Helper()

	env := newE2EEnv(t)
	syncDir := t.TempDir()
	readyFIFO := createTestFIFO(t, filepath.Join(syncDir, "ready.fifo"))
	holdFIFO := createTestFIFO(t, filepath.Join(syncDir, "hold.fifo"))

	fakeBinDir := filepath.Join(syncDir, "bin")
	writeSignalFakeGit(t, fakeBinDir)

	extraEnv := []string{
		"PATH=" + fakeBinDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"ARS_TEST_READY_FIFO=" + readyFIFO,
		"ARS_TEST_HOLD_FIFO=" + holdFIFO,
	}

	cmd := exec.CommandContext(
		t.Context(),
		arsTestBin,
		"add",
		"https://example.com/acme/signal-skill.git",
		"--yes",
	)
	cmd.Env = env.baseEnv(extraEnv...)

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	cmdDone := startCmdWithWaiter(t, cmd)

	waitForFIFOSignal(t, readyFIFO, cmdDone, 10*time.Second, &stdout, &stderr)

	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatalf("send signal %v: %v", sig, err)
	}

	gotCode := waitDoneExitCode(t, cmdDone)
	if gotCode != wantCode {
		t.Fatalf("signal %v: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", sig, gotCode, wantCode, stdout.String(), stderr.String())
	}

	assertCleanLibraryAfterSignal(t, env.arsHome)
}

// cmdWaiter tracks a started subprocess via a close-on-exit channel so
// multiple waiters and t.Cleanup can observe termination without draining.
type cmdWaiter struct {
	exited chan struct{}
	err    error
}

// startCmdWithWaiter starts cmd, registers a cleanup killer/reaper, and returns
// a cmdWaiter whose exited channel closes when cmd.Wait() completes.
func startCmdWithWaiter(t *testing.T, cmd *exec.Cmd) *cmdWaiter {
	t.Helper()

	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		t.Fatalf("start ars binary: %v", err)
	}

	w := &cmdWaiter{exited: make(chan struct{})}

	go func() {
		w.err = cmd.Wait()
		close(w.exited)
	}()

	t.Cleanup(func() {
		select {
		case <-w.exited:
			return
		default:
		}

		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Process.Kill()
		}

		<-w.exited
	})

	return w
}

// createTestFIFO creates a named pipe at path for deterministic IPC.
func createTestFIFO(t *testing.T, path string) string {
	t.Helper()

	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo %s: %v", path, err)
	}

	return path
}

// waitDoneExitCode waits for w to exit and returns its exit status code.
func waitDoneExitCode(t *testing.T, w *cmdWaiter) int {
	t.Helper()

	<-w.exited

	if w.err == nil {
		return 0
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](w.err); ok {
		return exitErr.ExitCode()
	}

	t.Fatalf("wait ars process: %v", w.err)

	return -1
}

// writeSignalFakeGit creates a POSIX sh git stub that writes a marker inside
// the clone destination, notifies readyFIFO, and execs cat on holdFIFO so no
// orphaned child process survives termination.
func writeSignalFakeGit(t *testing.T, binDir string) {
	t.Helper()

	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatalf("mkdir fake bin dir: %v", err)
	}

	script := `#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "clone" ]; then
    dest=""
    for a in "$@"; do
      dest="$a"
    done
    if [ -n "$dest" ]; then
      mkdir -p "$dest"
      printf "partial\n" > "$dest/.partial-marker"
    fi
    printf "ready\n" > "$ARS_TEST_READY_FIFO"
    exec cat "$ARS_TEST_HOLD_FIFO" >/dev/null 2>&1
  fi
done
exit 0
`

	gitPath := filepath.Join(binDir, "git")
	if err := os.WriteFile(gitPath, []byte(script), 0o700); err != nil { //nolint:gosec // test executable stub in temp dir
		t.Fatalf("write fake git: %v", err)
	}
}

// waitForFIFOSignal blocks until the child writes to fifoPath, exits early, or
// times out, unblocking the reader goroutine cleanly on failure so it never leaks.
func waitForFIFOSignal(
	t *testing.T,
	fifoPath string,
	cmdDone *cmdWaiter,
	timeout time.Duration,
	stdout, stderr *bytes.Buffer,
) {
	t.Helper()

	readDone := make(chan struct{})

	var readErr error

	go func() {
		defer close(readDone)

		f, err := os.OpenFile(fifoPath, os.O_RDONLY, 0) //nolint:gosec // test-owned temp FIFO
		if err != nil {
			readErr = err

			return
		}

		defer func() { _ = f.Close() }()

		buf := make([]byte, 32)
		_, readErr = f.Read(buf)
	}()

	unblockReader := func() {
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()

		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()

		for {
			if w, err := os.OpenFile(fifoPath, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil { //nolint:gosec // test-owned temp FIFO
				_ = w.Close()
			}

			select {
			case <-readDone:
				return
			case <-deadline.C:
				return
			case <-ticker.C:
			}
		}
	}

	select {
	case <-readDone:
		if readErr != nil {
			t.Fatalf("read ready FIFO: %v", readErr)
		}
	case <-cmdDone.exited:
		err := cmdDone.err

		unblockReader()
		t.Fatalf("child exited before signaling readiness: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	case <-time.After(timeout):
		unblockReader()
		t.Fatalf("timed out after %s waiting for staging readiness signal", timeout)
	}
}

// assertCleanLibraryAfterSignal checks that the library lock is released,
// .staging/ has no leftover entries, and no partial JSON or temp files remain.
func assertCleanLibraryAfterSignal(t *testing.T, arsHome string) {
	t.Helper()

	lockPath := library.LockPath(arsHome)
	if _, err := os.Stat(lockPath); err == nil {
		handle, acquired, lockErr := fsx.TryLock(lockPath)
		if lockErr != nil || !acquired {
			t.Fatalf("expected library lock to be released, acquired=%v err=%v", acquired, lockErr)
		}

		_ = handle.Unlock()
	}

	if _, err := os.Stat(lockPath + ".meta"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected .lock.meta to be absent after signal cleanup, stat err=%v", err)
	}

	stagingDir := library.StagingRootDir(arsHome)
	if entries, err := os.ReadDir(stagingDir); err == nil && len(entries) > 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}

		t.Fatalf("expected .staging/ to be empty after signal, found: %v", names)
	}

	if entries, err := os.ReadDir(arsHome); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".ars-tmp") {
				t.Fatalf("found leftover atomic temp file: %s", entry.Name())
			}
		}
	}

	lockJSONPath := library.LockFilePath(arsHome)
	if _, err := os.Stat(lockJSONPath); err == nil {
		if _, loadErr := schema.LoadLockFile(lockJSONPath); loadErr != nil {
			t.Fatalf("lock.json corrupted after signal: %v", loadErr)
		}
	}
}

func TestLockContentionTimeoutE2E(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	if err := os.MkdirAll(env.arsHome, 0o750); err != nil {
		t.Fatalf("mkdir arsHome: %v", err)
	}

	lockPath := library.LockPath(env.arsHome)

	holder, err := fsx.AcquireLock(t.Context(), lockPath, "sync", time.Second)
	if err != nil {
		t.Fatalf("acquire test holder lock: %v", err)
	}

	t.Cleanup(func() {
		_ = holder.Unlock()
	})

	localSkill := filepath.Join(env.rootDir, "local-skill")
	writeE2ESkillDir(t, localSkill, "lock-demo", "Lock contention test skill.", "")

	stdout, stderr, code := env.runBin(t, "", "", nil, "add", localSkill, "--json")
	if code != ExitRuntime {
		t.Fatalf("lock contention exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, ExitRuntime, stdout, stderr)
	}

	wantSubstrings := []string{
		lockPath,
		fmt.Sprintf("pid=%d", os.Getpid()),
		"host=",
		"cmd=sync",
		"started=",
		"pid alive",
	}

	for _, want := range wantSubstrings {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr missing %q\nfull stderr:\n%s", want, stderr)
		}
	}

	envJSON := decodeJSONObject[ErrorEnvelope](t, stdout)
	if envJSON.Error.Code != ExitRuntime {
		t.Fatalf("json error code = %d, want %d", envJSON.Error.Code, ExitRuntime)
	}

	if !strings.Contains(envJSON.Error.Message, lockPath) {
		t.Errorf("json error message missing lock path %q: %s", lockPath, envJSON.Error.Message)
	}
}

func TestConcurrentLockDriftAbortE2E(t *testing.T) {
	t.Parallel()

	env := newE2EEnv(t)
	remoteURL := "https://example.com/acme/drift-skill.git"

	bareRepo, workRepo := env.createBareRepoWithFiles(t, "drift-skill", map[string]string{
		testUpdateSkillMD: "---\nname: drift-skill\ndescription: Initial version for drift test.\n---\n\n# Drift Skill\n\nVersion 1.\n",
	})
	redirectEnv := env.gitRedirectEnv(t, map[string]string{remoteURL: bareRepo})

	env.mustBin(t, "", ExitOK, []string{redirectEnv}, "add", remoteURL, "--yes")

	writeE2ESkillDir(t, workRepo, "drift-skill", "Upstream v2 for drift test.", "# Drift Skill\n\nVersion 2.\n")
	runE2EGit(t, workRepo, "add", "-A")
	runE2EGit(t, workRepo, "commit", "-m", "v2")
	runE2EGit(t, workRepo, "push", "origin", "main")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("locate real git: %v", err)
	}

	syncDir := t.TempDir()
	readyFIFO := createTestFIFO(t, filepath.Join(syncDir, "drift-ready.fifo"))
	releaseFIFO := createTestFIFO(t, filepath.Join(syncDir, "drift-release.fifo"))
	wrapperBin := filepath.Join(syncDir, "bin")
	writeDriftGitWrapper(t, wrapperBin, realGit)

	cmd := exec.CommandContext(t.Context(), arsTestBin, "update", "drift-skill")
	cmd.Env = env.baseEnv(
		redirectEnv,
		"PATH="+wrapperBin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"ARS_TEST_READY_FIFO="+readyFIFO,
		"ARS_TEST_RELEASE_FIFO="+releaseFIFO,
	)

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	cmdDone := startCmdWithWaiter(t, cmd)

	waitForFIFOSignal(t, readyFIFO, cmdDone, 10*time.Second, &stdout, &stderr)

	const concurrentCommit = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	mutateLockCommitForDrift(t, env.arsHome, "drift-skill", concurrentCommit)
	releaseFIFOBarrier(t, releaseFIFO, cmdDone, 10*time.Second)

	gotCode := waitDoneExitCode(t, cmdDone)
	if gotCode != ExitFindings {
		t.Fatalf("concurrent lock drift exit %d, want %d\nstdout:\n%s\nstderr:\n%s", gotCode, ExitFindings, stdout.String(), stderr.String())
	}

	assertDriftAbortedCleanly(t, env.arsHome, "drift-skill", concurrentCommit)
}

// mutateLockCommitForDrift simulates another process updating lock.json mid-fetch.
func mutateLockCommitForDrift(t *testing.T, arsHome, skillName, commit string) {
	t.Helper()

	lockPath := library.LockFilePath(arsHome)

	lf, err := schema.LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("load lock.json for concurrent mutation: %v", err)
	}

	entry := lf.Skills[skillName]
	entry.Commit = commit
	lf.Skills[skillName] = entry

	if err := schema.SaveLockFile(lockPath, lf); err != nil {
		t.Fatalf("save concurrent lock.json mutation: %v", err)
	}
}

// releaseFIFOBarrier opens releaseFIFO non-blockingly until the child attaches
// as reader, failing fast if the child exits early or timeout expires.
func releaseFIFOBarrier(t *testing.T, releaseFIFO string, cmdDone *cmdWaiter, timeout time.Duration) {
	t.Helper()

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()

	for {
		f, err := os.OpenFile(releaseFIFO, os.O_WRONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // test-owned temp FIFO
		if err == nil {
			_, _ = f.WriteString("go\n")
			_ = f.Close()

			return
		}

		if !errors.Is(err, syscall.ENXIO) {
			t.Fatalf("open release FIFO: %v", err)
		}

		select {
		case <-cmdDone.exited:
			waitErr := cmdDone.err
			t.Fatalf("child exited before opening release FIFO: %v", waitErr)
		case <-deadline.C:
			t.Fatalf("timed out after %s waiting for child to open release FIFO", timeout)
		case <-ticker.C:
		}
	}
}

// assertDriftAbortedCleanly confirms the store was not overwritten and lock.json
// kept the concurrent writer's state with no leftover staging or lock residue.
func assertDriftAbortedCleanly(t *testing.T, arsHome, skillName, wantCommit string) {
	t.Helper()

	storeSkill, err := os.ReadFile(filepath.Join(library.SkillStorePath(arsHome, skillName), testUpdateSkillMD))
	if err != nil {
		t.Fatalf("read store SKILL.md: %v", err)
	}

	if strings.Contains(string(storeSkill), "Version 2.") {
		t.Fatalf("store was overwritten despite concurrent lock drift:\n%s", storeSkill)
	}

	reloaded, err := schema.LoadLockFile(library.LockFilePath(arsHome))
	if err != nil {
		t.Fatalf("reload lock.json after drift abort: %v", err)
	}

	if reloaded.Skills[skillName].Commit != wantCommit {
		t.Fatalf("lock.json concurrent commit was clobbered: got %q, want %q", reloaded.Skills[skillName].Commit, wantCommit)
	}

	assertCleanLibraryAfterSignal(t, arsHome)
}

// writeDriftGitWrapper writes a git wrapper that pauses on clone via FIFOs
// before delegating to realGit so the test can mutate lock.json mid-fetch.
func writeDriftGitWrapper(t *testing.T, binDir, realGit string) {
	t.Helper()

	if err := os.MkdirAll(binDir, 0o750); err != nil {
		t.Fatalf("mkdir drift wrapper bin: %v", err)
	}

	script := fmt.Sprintf(`#!/bin/sh
for arg in "$@"; do
  if [ "$arg" = "clone" ]; then
    printf "ready\n" > "$ARS_TEST_READY_FIFO"
    cat "$ARS_TEST_RELEASE_FIFO" >/dev/null 2>&1
    break
  fi
done
exec '%s' "$@"
`, strings.ReplaceAll(realGit, "'", "'\\''"))

	gitPath := filepath.Join(binDir, "git")
	if err := os.WriteFile(gitPath, []byte(script), 0o700); err != nil { //nolint:gosec // test executable wrapper in temp dir
		t.Fatalf("write drift git wrapper: %v", err)
	}
}

// assertAC29SIGINT verifies SIGINT cancellation during staging on Unix.
func assertAC29SIGINT(t *testing.T) {
	t.Helper()

	testSignalDuringStaging(t, syscall.SIGINT, ExitSIGINT)
}
