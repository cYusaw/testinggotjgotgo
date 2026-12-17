//go:build unix

package fsx

import (
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"
)

func fileFD(f *os.File) (int, error) {
	fd := f.Fd()
	if fd > math.MaxInt {
		return 0, fmt.Errorf("file descriptor %d overflows int", fd)
	}

	return int(fd), nil
}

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

func processAlive(pid int) (bool, bool) {
	if pid <= 0 {
		return false, true
	}

	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true, true
	}

	if errors.Is(err, syscall.ESRCH) {
		return false, true
	}

	return false, false
}
