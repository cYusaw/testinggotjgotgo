//go:build windows

package fsx

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	lockfileFailImmediately uintptr       = 0x00000001
	lockfileExclusiveLock   uintptr       = 0x00000002
	errLockViolation        syscall.Errno = 33
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modKernel32.NewProc("LockFileEx")
	procUnlockFileEx = modKernel32.NewProc("UnlockFileEx")
)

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

func processAlive(_ int) (bool, bool) {
	return false, false
}
