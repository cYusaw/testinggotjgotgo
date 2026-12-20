// Package storelock provides the shared advisory lock helper for serializing
// mutations to the central ars library under <homeDir>/.lock.
package storelock

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
)

const libraryDirPerm = 0o700

// Acquire ensures homeDir exists and acquires the central advisory library lock
// at <homeDir>/.lock with fsx.DefaultLockTimeout.
func Acquire(ctx context.Context, homeDir, cmd string) (*fsx.Lock, error) {
	if homeDir == "" {
		return nil, errors.New("library home directory must not be empty")
	}

	if err := os.MkdirAll(homeDir, libraryDirPerm); err != nil {
		return nil, fmt.Errorf("create library home directory %s: %w", homeDir, err)
	}

	lock, err := fsx.AcquireLock(ctx, schema.LibraryLockPath(homeDir), cmd, fsx.DefaultLockTimeout)
	if err != nil {
		return nil, fmt.Errorf("acquire library lock: %w", err)
	}

	return lock, nil
}
