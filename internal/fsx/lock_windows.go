//go:build windows

// Windows advisory file locking via kernel32 LockFileEx / UnlockFileEx.
//
// Windows requires locking a non-zero byte range even on a 0-byte lock file,
// so tryLockFile and unlockFile both operate on the 1-byte range [0, 1).

package fsx

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	// Win32 LockFileEx flags and ERROR_LOCK_VIOLATION errno.
	lockfileFailImmediately uintptr       = 0x00000001
	lockfileExclusiveLock   uintptr       = 0x00000002
	errLockViolation        syscall.Errno = 33
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
)

// tryLockFile attempts a non-blocking exclusive Win32 LockFileEx on byte [0, 1)
// of f, mapping ERROR_LOCK_VIOLATION and ERROR_IO_PENDING to ErrLockBusy.
func tryLockFile(f *os.File) error {
	var overlapped syscall.Overlapped

	//nolint:gosec // Windows LockFileEx requires a pointer to syscall.Overlapped.
	r1, _, callErr := procLockFileEx.Call(
		f.Fd(),
		lockfileExclusiveLock|lockfileFailImmediately,
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&overlapped)),
	)
	if r1 != 0 {
		return nil
	}

	if errors.Is(callErr, errLockViolation) || errors.Is(callErr, syscall.ERROR_IO_PENDING) {
		return ErrLockBusy
	}

	return fmt.Errorf("LockFileEx: %w", callErr)
}

// unlockFile releases the matching 1-byte LockFileEx region [0, 1) on f.
func unlockFile(f *os.File) error {
	var overlapped syscall.Overlapped

	//nolint:gosec // Windows UnlockFileEx requires a pointer to syscall.Overlapped.
	r1, _, callErr := procUnlockFileEx.Call(
		f.Fd(),
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&overlapped)),
	)
	if r1 != 0 {
		return nil
	}

	return fmt.Errorf("UnlockFileEx: %w", callErr)
}

// processAlive reports (false, false) on Windows so LockTimeoutError gracefully
// omits PID liveness without requiring extra Win32 process-handle privileges.
func processAlive(_ int) (bool, bool) {
	return false, false
}
