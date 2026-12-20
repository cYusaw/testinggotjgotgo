// Cross-platform exclusive OS advisory file locks with context-aware polling,
// atomic holder metadata (.lock.meta), and timeout diagnostics.
//
// Platform-specific lock primitives (flock on Unix, LockFileEx on Windows) and
// local PID liveness probes live in lock_unix.go and lock_windows.go.

package fsx

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// DefaultLockTimeout is the default wait duration for acquiring an advisory lock.
const DefaultLockTimeout = 5 * time.Second

const (
	// lockPollInterval is the sleep interval between non-blocking lock attempts.
	lockPollInterval = 25 * time.Millisecond

	// lockDirPerm is the permission mode for newly created lock parent directories.
	lockDirPerm fs.FileMode = 0o750

	// lockFilePerm restricts lock and .lock.meta files to the owning user.
	lockFilePerm fs.FileMode = 0o600

	// lockMetaFieldAll is the 4-bit mask requiring pid, host, cmd, and started.
	lockMetaFieldAll uint8 = 0b1111
)

var (
	// ErrLockTimeout indicates an advisory lock could not be acquired before the deadline.
	ErrLockTimeout = errors.New("lock acquisition timed out")

	// ErrLockBusy indicates an advisory lock is currently held by another process.
	ErrLockBusy = errors.New("lock is held by another process")
)

// LockMeta records the current holder of an advisory library lock.
type LockMeta struct {
	// PID is the OS process ID of the lock holder.
	PID int
	// Host is the sanitized hostname where the lock holder is running.
	Host string
	// Cmd is the sanitized command label that acquired the lock.
	Cmd string
	// Started is the UTC timestamp when the lock was acquired.
	Started time.Time
}

// Format renders LockMeta in the single-line key=value format stored in .lock.meta.
func (m LockMeta) Format() string {
	host := sanitizeMetaField(m.Host)
	cmd := sanitizeMetaField(m.Cmd)
	started := m.Started.UTC().Format(time.RFC3339)

	return fmt.Sprintf("pid=%d host=%s cmd=%s started=%s", m.PID, host, cmd, started)
}

// ParseLockMeta parses a .lock.meta line into LockMeta. Unknown key=val pairs
// are ignored; all four required fields (pid, host, cmd, started) must be
// present and valid.
func ParseLockMeta(raw string) (LockMeta, bool) {
	var (
		meta LockMeta
		seen uint8
	)

	for field := range strings.FieldsSeq(raw) {
		key, val, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}

		bit, valid := applyLockMetaField(&meta, key, val)
		if !valid {
			return LockMeta{}, false
		}

		seen |= bit
	}

	if seen != lockMetaFieldAll {
		return LockMeta{}, false
	}

	return meta, true
}

// applyLockMetaField parses a single key=val token from .lock.meta and returns
// its field bitmask and validity.
func applyLockMetaField(meta *LockMeta, key, val string) (uint8, bool) {
	switch key {
	case "pid":
		pid, err := strconv.Atoi(val)
		if err != nil {
			return 0, false
		}

		meta.PID = pid

		return 0b0001, true
	case "host":
		meta.Host = val
		return 0b0010, true
	case "cmd":
		meta.Cmd = val
		return 0b0100, true
	case "started":
		ts, err := time.Parse(time.RFC3339, val)
		if err != nil {
			return 0, false
		}

		meta.Started = ts

		return 0b1000, true
	default:
		return 0, true
	}
}

// LockTimeoutError reports lock contention details when AcquireLock times out.
type LockTimeoutError struct {
	// Path is the contended lock file path.
	Path string
	// MetaPath is the companion .lock.meta path inspected for holder diagnostics.
	MetaPath string
	// Meta holds parsed holder metadata when .lock.meta was readable and valid.
	Meta *LockMeta
	// RawMeta holds the trimmed raw contents of .lock.meta when readable.
	RawMeta string
	// PIDAlive indicates whether the holder PID is alive on the local host; nil
	// when the holder is on a different host or PID liveness probing is unsupported.
	PIDAlive *bool
	// Timeout is the configured wait duration that elapsed.
	Timeout time.Duration
}

// Error returns a diagnostic message naming the lock path, holder metadata, and
// local PID liveness when available.
func (e *LockTimeoutError) Error() string {
	var b strings.Builder

	fmt.Fprintf(&b, "timed out after %s waiting for lock %s", e.Timeout, e.Path)

	switch {
	case e.Meta != nil:
		fmt.Fprintf(&b, " (held by %s", e.Meta.Format())

		if e.PIDAlive != nil {
			if *e.PIDAlive {
				b.WriteString(", pid alive")
			} else {
				b.WriteString(", pid not alive")
			}
		}

		b.WriteByte(')')
	case e.RawMeta != "":
		fmt.Fprintf(&b, " (holder metadata: %s)", e.RawMeta)
	}

	return b.String()
}

// Unwrap returns ErrLockTimeout so callers can match with errors.Is.
func (e *LockTimeoutError) Unwrap() error {
	return ErrLockTimeout
}

// Lock represents a held OS advisory file lock.
type Lock struct {
	mu       sync.Mutex
	file     *os.File
	path     string
	metaPath string
	hasMeta  bool
	released bool
}

// Path returns the filesystem path of the lock file, or "" if l is nil.
func (l *Lock) Path() string {
	if l == nil {
		return ""
	}

	return l.path
}

// Unlock releases the OS advisory lock, removes any associated metadata file
// while still holding the lock, and closes the file descriptor. Unlock is safe
// to call multiple times or on a nil receiver.
func (l *Lock) Unlock() error {
	if l == nil {
		return nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.released {
		return nil
	}

	l.released = true

	var errs []error

	// Remove .lock.meta before releasing the OS lock so another acquirer cannot
	// take the lock and write its own metadata only to have us delete it.
	if l.hasMeta && l.metaPath != "" {
		if err := os.Remove(l.metaPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove lock metadata %s: %w", l.metaPath, err))
		}
	}

	if l.file != nil {
		if err := unlockFile(l.file); err != nil {
			errs = append(errs, fmt.Errorf("unlock %s: %w", l.path, err))
		}

		if err := l.file.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close lock %s: %w", l.path, err))
		}
	}

	return errors.Join(errs...)
}

// AcquireLock acquires an exclusive OS advisory lock at lockPath, waiting up to
// timeout (defaulting to DefaultLockTimeout when timeout <= 0) while respecting
// ctx cancellation. On success, it atomically writes holder metadata to
// lockPath + ".meta". On contention timeout, it returns *LockTimeoutError.
func AcquireLock(ctx context.Context, lockPath, cmd string, timeout time.Duration) (*Lock, error) {
	if lockPath == "" {
		return nil, errors.New("acquire lock: path must not be empty")
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("acquire lock %s: %w", lockPath, err)
	}

	if timeout <= 0 {
		timeout = DefaultLockTimeout
	}

	if err := os.MkdirAll(filepath.Dir(lockPath), lockDirPerm); err != nil {
		return nil, fmt.Errorf("create lock directory for %s: %w", lockPath, err)
	}

	if info, statErr := os.Lstat(lockPath); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("lock %q must be a regular file (not a symlink)", lockPath)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("stat lock %q: %w", lockPath, statErr)
	}

	//nolint:gosec // lockPath is a controlled library or staging lock path.
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, lockFilePerm)
	if err != nil {
		return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}

	deadline := time.Now().Add(timeout)

	if err := waitForLock(ctx, f, lockPath, deadline, timeout); err != nil {
		_ = f.Close()
		return nil, err
	}

	metaPath := lockPath + ".meta"
	meta := LockMeta{
		PID:     os.Getpid(),
		Host:    localHostname(),
		Cmd:     cmd,
		Started: time.Now().UTC(),
	}

	// Release the OS lock and close f if writing holder metadata fails so we
	// never leak a held lock without returning a *Lock handle.
	if err := WriteFileAtomic(metaPath, []byte(meta.Format()+"\n"), lockFilePerm, false); err != nil {
		unlockErr := unlockFile(f)
		closeErr := f.Close()

		return nil, errors.Join(fmt.Errorf("write lock metadata %s: %w", metaPath, err), unlockErr, closeErr)
	}

	return &Lock{
		file:     f,
		path:     lockPath,
		metaPath: metaPath,
		hasMeta:  true,
	}, nil
}

// TryLock attempts a non-blocking exclusive OS advisory lock at lockPath,
// creating parent directories and the lock file if absent. It returns
// (lock, true, nil) when acquired, (nil, false, nil) when another holder
// currently holds the lock, or an error on I/O failure.
func TryLock(lockPath string) (*Lock, bool, error) {
	if lockPath == "" {
		return nil, false, errors.New("try lock: path must not be empty")
	}

	if err := os.MkdirAll(filepath.Dir(lockPath), lockDirPerm); err != nil {
		return nil, false, fmt.Errorf("create lock directory for %s: %w", lockPath, err)
	}

	//nolint:gosec // lockPath is a controlled staging lock path.
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, lockFilePerm)
	if err != nil {
		return nil, false, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}

	return tryLockOpenFile(f, lockPath)
}

// TryLockExisting attempts a non-blocking exclusive OS advisory lock on an
// already-existing lock file without creating directories or files. It returns
// (nil, false, nil) when lockPath does not exist or is currently held by
// another process. Use this for read-only and dry-run probes.
func TryLockExisting(lockPath string) (*Lock, bool, error) {
	if lockPath == "" {
		return nil, false, errors.New("try lock existing: path must not be empty")
	}

	//nolint:gosec // lockPath is a controlled staging lock path.
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}

		return nil, false, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}

	return tryLockOpenFile(f, lockPath)
}

// tryLockOpenFile attempts a single non-blocking lock on an opened file,
// closing f on contention or error.
func tryLockOpenFile(f *os.File, lockPath string) (*Lock, bool, error) {
	if err := tryLockFile(f); err != nil {
		_ = f.Close()

		if errors.Is(err, ErrLockBusy) {
			return nil, false, nil
		}

		return nil, false, fmt.Errorf("try lock %s: %w", lockPath, err)
	}

	return &Lock{
		file: f,
		path: lockPath,
	}, true, nil
}

// waitForLock polls tryLockFile at lockPollInterval until the lock is acquired,
// ctx is canceled, or deadline expires. Polling with non-blocking OS locks
// avoids blocking a goroutine indefinitely in a syscall that ignores context
// cancellation.
func waitForLock(ctx context.Context, f *os.File, lockPath string, deadline time.Time, timeout time.Duration) error {
	for {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("wait for lock %s: %w", lockPath, ctxErr)
		}

		err := tryLockFile(f)
		if err == nil {
			return nil
		}

		if !errors.Is(err, ErrLockBusy) {
			return fmt.Errorf("lock %s: %w", lockPath, err)
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return buildLockTimeoutError(lockPath, timeout)
		}

		waitDur := min(lockPollInterval, remaining)
		timer := time.NewTimer(waitDur)

		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("wait for lock %s: %w", lockPath, ctx.Err())
		case <-timer.C:
		}
	}
}

// buildLockTimeoutError reads any companion .lock.meta file and populates
// holder diagnostics, probing PID liveness only when the holder is on the
// same host.
func buildLockTimeoutError(lockPath string, timeout time.Duration) *LockTimeoutError {
	metaPath := lockPath + ".meta"
	timeoutErr := &LockTimeoutError{
		Path:     lockPath,
		MetaPath: metaPath,
		Timeout:  timeout,
	}

	//nolint:gosec // metaPath is derived directly from lockPath + ".meta".
	rawBytes, err := os.ReadFile(metaPath)
	if err != nil {
		return timeoutErr
	}

	raw := strings.TrimSpace(string(rawBytes))
	timeoutErr.RawMeta = raw

	meta, ok := ParseLockMeta(raw)
	if !ok {
		return timeoutErr
	}

	timeoutErr.Meta = &meta

	// PIDs are only meaningful on the local host (e.g. not across NFS/SMB).
	if meta.Host == localHostname() {
		if alive, known := processAlive(meta.PID); known {
			timeoutErr.PIDAlive = new(alive)
		}
	}

	return timeoutErr
}

// localHostname returns the sanitized local hostname, or "unknown" on error.
func localHostname() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return "unknown"
	}

	return sanitizeMetaField(host)
}

// sanitizeMetaField replaces ASCII control characters, Unicode whitespace, and
// '=' with '_' so formatted .lock.meta fields round-trip safely through
// strings.FieldsSeq and strings.Cut(field, "=").
func sanitizeMetaField(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "unknown"
	}

	return strings.Map(func(r rune) rune {
		if r <= ' ' || unicode.IsSpace(r) || r == '=' {
			return '_'
		}

		return r
	}, trimmed)
}
