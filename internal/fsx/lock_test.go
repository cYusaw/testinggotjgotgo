// Tests for advisory lock acquisition, contention timeouts, holder metadata
// parsing, context cancellation, non-blocking probes, and idempotent Unlock.

package fsx_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
)

func TestParseLockMeta(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, time.May, 1, 12, 30, 0, 0, time.UTC)
	meta := fsx.LockMeta{
		PID:     4242,
		Host:    "dev-box",
		Cmd:     "update",
		Started: ts,
	}

	formatted := meta.Format()
	want := "pid=4242 host=dev-box cmd=update started=2026-05-01T12:30:00Z"

	if formatted != want {
		t.Fatalf("Format() = %q, want %q", formatted, want)
	}

	parsed, ok := fsx.ParseLockMeta(formatted + "\n")
	if !ok {
		t.Fatalf("ParseLockMeta(%q) = false, want true", formatted)
	}

	if parsed.PID != meta.PID || parsed.Host != meta.Host || parsed.Cmd != meta.Cmd || !parsed.Started.Equal(meta.Started) {
		t.Fatalf("ParseLockMeta() = %+v, want %+v", parsed, meta)
	}

	if _, ok := fsx.ParseLockMeta("not-valid-meta"); ok {
		t.Fatal("ParseLockMeta accepted malformed input")
	}
}

func TestAcquireLockWritesAndCleansMeta(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".lock")
	metaPath := lockPath + ".meta"

	lock, err := fsx.AcquireLock(t.Context(), lockPath, "add", time.Second)
	if err != nil {
		t.Fatalf("AcquireLock() error = %v", err)
	}

	raw := mustReadFile(t, metaPath)

	meta, ok := fsx.ParseLockMeta(string(raw))
	if !ok {
		t.Fatalf("ParseLockMeta(%q) failed", string(raw))
	}

	if meta.PID != os.Getpid() || meta.Cmd != "add" {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	if err := lock.Unlock(); err != nil {
		t.Fatalf("Unlock() error = %v", err)
	}

	if err := lock.Unlock(); err != nil {
		t.Fatalf("second Unlock() error = %v", err)
	}

	if _, err := os.Stat(metaPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected meta file removed after unlock, stat err = %v", err)
	}
}

func TestAcquireLockContentionTimeout(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".lock")

	holder, err := fsx.AcquireLock(t.Context(), lockPath, "sync", time.Second)
	if err != nil {
		t.Fatalf("holder AcquireLock() error = %v", err)
	}

	defer func() {
		_ = holder.Unlock()
	}()

	_, err = fsx.AcquireLock(t.Context(), lockPath, "update", 100*time.Millisecond)
	if !errors.Is(err, fsx.ErrLockTimeout) {
		t.Fatalf("errors.Is(err, ErrLockTimeout) = false; err = %v", err)
	}

	timeoutErr, ok := errors.AsType[*fsx.LockTimeoutError](err)
	if !ok {
		t.Fatalf("expected *LockTimeoutError, got %T", err)
	}

	assertLockTimeoutDetails(t, timeoutErr, lockPath)
}

func assertLockTimeoutDetails(t *testing.T, timeoutErr *fsx.LockTimeoutError, lockPath string) {
	t.Helper()

	if timeoutErr.Path != lockPath {
		t.Fatalf("Path = %q, want %q", timeoutErr.Path, lockPath)
	}

	if timeoutErr.Meta == nil || timeoutErr.Meta.Cmd != "sync" || timeoutErr.Meta.PID != os.Getpid() {
		t.Fatalf("unexpected timeout metadata: %+v", timeoutErr.Meta)
	}

	if !strings.Contains(timeoutErr.Error(), lockPath) || !strings.Contains(timeoutErr.Error(), "cmd=sync") {
		t.Fatalf("error message missing diagnostics: %q", timeoutErr.Error())
	}

	if runtime.GOOS == "windows" {
		return
	}

	if timeoutErr.PIDAlive == nil || !*timeoutErr.PIDAlive {
		t.Fatalf("expected PIDAlive=true on Unix, got %v", timeoutErr.PIDAlive)
	}

	if !strings.Contains(timeoutErr.Error(), "pid alive") {
		t.Fatalf("error message missing pid alive: %q", timeoutErr.Error())
	}
}

func TestAcquireLockContextCancel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".lock")

	holder, err := fsx.AcquireLock(t.Context(), lockPath, "edit", time.Second)
	if err != nil {
		t.Fatalf("holder AcquireLock() error = %v", err)
	}

	defer func() {
		_ = holder.Unlock()
	}()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = fsx.AcquireLock(ctx, lockPath, "update", 5*time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestTryLock(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".staging", "tmp-123.lock")

	first, acquired, err := fsx.TryLock(lockPath)
	if err != nil || !acquired || first == nil {
		t.Fatalf("first TryLock() = (%v, %v, %v), want acquired", first, acquired, err)
	}

	second, acquired2, err := fsx.TryLock(lockPath)
	if err != nil || acquired2 || second != nil {
		t.Fatalf("second TryLock() = (%v, %v, %v), want busy", second, acquired2, err)
	}

	if err := first.Unlock(); err != nil {
		t.Fatalf("Unlock() error = %v", err)
	}

	third, acquired3, err := fsx.TryLock(lockPath)
	if err != nil || !acquired3 || third == nil {
		t.Fatalf("third TryLock() = (%v, %v, %v), want acquired after unlock", third, acquired3, err)
	}

	if err := third.Unlock(); err != nil {
		t.Fatalf("third Unlock() error = %v", err)
	}
}

func TestAcquireLockPreCancelledUncontended(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".lock")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	lock, err := fsx.AcquireLock(ctx, lockPath, "add", time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	if lock != nil {
		t.Fatal("expected nil lock on pre-cancelled context")
	}

	if _, statErr := os.Stat(lockPath + ".meta"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected no .lock.meta created, stat err = %v", statErr)
	}
}

func TestLockMetaUnicodeWhitespaceRoundTrip(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, time.May, 1, 12, 30, 0, 0, time.UTC)
	meta := fsx.LockMeta{
		PID:     99,
		Host:    "host\u00a0one",
		Cmd:     "sync\u00a0all",
		Started: ts,
	}

	parsed, ok := fsx.ParseLockMeta(meta.Format())
	if !ok {
		t.Fatalf("ParseLockMeta(%q) failed", meta.Format())
	}

	if parsed.Host != "host_one" || parsed.Cmd != "sync_all" {
		t.Fatalf("parsed = %+v, want sanitized host_one/sync_all", parsed)
	}
}

func TestTryLockExistingDoesNotCreate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	missingLock := filepath.Join(dir, "staging", "orphan.lock")

	lock, acquired, err := fsx.TryLockExisting(missingLock)
	if err != nil || acquired || lock != nil {
		t.Fatalf("TryLockExisting(missing) = (%v, %v, %v), want (nil, false, nil)", lock, acquired, err)
	}

	if _, statErr := os.Stat(filepath.Dir(missingLock)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("TryLockExisting created missing directory: stat err = %v", statErr)
	}

	holder, ok, err := fsx.TryLock(missingLock)
	if err != nil || !ok || holder == nil {
		t.Fatalf("TryLock() = (%v, %v, %v), want acquired", holder, ok, err)
	}

	defer func() {
		_ = holder.Unlock()
	}()

	busy, ok2, err := fsx.TryLockExisting(missingLock)
	if err != nil || ok2 || busy != nil {
		t.Fatalf("TryLockExisting(held) = (%v, %v, %v), want busy", busy, ok2, err)
	}
}

func TestLockNilReceiverAndPath(t *testing.T) {
	t.Parallel()

	var nilLock *fsx.Lock
	if got := nilLock.Path(); got != "" {
		t.Fatalf("nil Lock.Path() = %q, want empty", got)
	}

	if err := nilLock.Unlock(); err != nil {
		t.Fatalf("nil Lock.Unlock() error = %v", err)
	}

	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".lock")

	lock, err := fsx.AcquireLock(t.Context(), lockPath, "cmd", time.Second)
	if err != nil {
		t.Fatalf("AcquireLock() error = %v", err)
	}

	defer func() {
		_ = lock.Unlock()
	}()

	if lock.Path() != lockPath {
		t.Fatalf("Lock.Path() = %q, want %q", lock.Path(), lockPath)
	}
}

func TestLockTimeoutDiagnosticsVariants(t *testing.T) {
	t.Parallel()

	t.Run("unparseable raw metadata", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		lockPath := filepath.Join(dir, ".lock")

		holder, ok, err := fsx.TryLock(lockPath)
		if err != nil || !ok {
			t.Fatalf("TryLock() = (%v, %v, %v)", holder, ok, err)
		}

		defer func() {
			_ = holder.Unlock()
		}()

		mustWriteFile(t, lockPath+".meta", "corrupt-line\n", 0o600)

		_, err = fsx.AcquireLock(t.Context(), lockPath, "update", 50*time.Millisecond)

		timeoutErr, isTimeout := errors.AsType[*fsx.LockTimeoutError](err)
		if !isTimeout {
			t.Fatalf("expected *LockTimeoutError, got %T (%v)", err, err)
		}

		if timeoutErr.Meta != nil || timeoutErr.RawMeta != "corrupt-line" {
			t.Fatalf("unexpected metadata: Meta=%+v RawMeta=%q", timeoutErr.Meta, timeoutErr.RawMeta)
		}

		if !strings.Contains(timeoutErr.Error(), "corrupt-line") {
			t.Fatalf("error missing raw metadata: %q", timeoutErr.Error())
		}
	})

	t.Run("mid-wait context timeout", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		lockPath := filepath.Join(dir, ".lock")

		holder, ok, err := fsx.TryLock(lockPath)
		if err != nil || !ok {
			t.Fatalf("TryLock() = (%v, %v, %v)", holder, ok, err)
		}

		defer func() {
			_ = holder.Unlock()
		}()

		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()

		_, err = fsx.AcquireLock(ctx, lockPath, "update", 5*time.Second)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})

	t.Run("empty lock paths rejected", func(t *testing.T) {
		t.Parallel()

		if _, err := fsx.AcquireLock(t.Context(), "", "add", time.Second); err == nil {
			t.Fatal("AcquireLock empty path succeeded")
		}

		if _, _, err := fsx.TryLock(""); err == nil {
			t.Fatal("TryLock empty path succeeded")
		}

		if _, _, err := fsx.TryLockExisting(""); err == nil {
			t.Fatal("TryLockExisting empty path succeeded")
		}
	})
}
