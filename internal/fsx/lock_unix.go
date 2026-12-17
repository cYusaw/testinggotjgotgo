//go:build unix

// Unix advisory file locking (flock) and local PID liveness probing.
//
// flock(2) is used rather than POSIX fcntl record locks because flock binds to
// the open file description: separate os.OpenFile descriptors in the same
// process contend properly, and the kernel releases locks automatically on exit.

package fsx

import (
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"
)

// fileFD converts f.Fd() to an int with an explicit overflow check for flock.
func fileFD(f *os.File) (int, error) {
	fd := f.Fd()
	if fd > math.MaxInt {
		return 0, fmt.Errorf("file descriptor %d overflows int", fd)
	}

	return int(fd), nil
}

// tryLockFile attempts a non-blocking exclusive flock(2) on f, retrying on
// EINTR and mapping EWOULDBLOCK/EAGAIN to ErrLockBusy.
func tryLockFile(f *os.File) error {
	fd, err := fileFD(f)
	if err != nil {
		return err
	}

	for {
		err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}

		if errors.Is(err, syscall.EINTR) {
			continue
		}

		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return ErrLockBusy
		}

		return fmt.Errorf("flock LOCK_EX: %w", err)
	}
}

// unlockFile releases the flock(2) lock on f, retrying on EINTR.
func unlockFile(f *os.File) error {
	fd, err := fileFD(f)
	if err != nil {
		return err
	}

	for {
		err = syscall.Flock(fd, syscall.LOCK_UN)
		if err == nil {
			return nil
		}

		if errors.Is(err, syscall.EINTR) {
			continue
		}

		return fmt.Errorf("flock LOCK_UN: %w", err)
	}
}

// processAlive probes whether pid exists on the local Unix host using
// kill(pid, 0) without delivering a signal. Returns (alive, known).
func processAlive(pid int) (bool, bool) {
	if pid <= 0 {
		return false, true
	}

	// Signal 0 checks existence only; EPERM still means the PID exists under a
	// different user account.
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true, true
	}

	if errors.Is(err, syscall.ESRCH) {
		return false, true
	}

	return false, false
}
