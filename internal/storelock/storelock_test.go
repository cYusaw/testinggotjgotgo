package storelock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/schema"
)

func TestAcquire_EmptyHomeDir(t *testing.T) {
	t.Parallel()

	_, err := Acquire(t.Context(), "", "test")
	if err == nil {
		t.Fatal("Acquire with empty homeDir succeeded, want error")
	}
}

func TestAcquire_CreatesHomeAndLocks(t *testing.T) {
	t.Parallel()

	homeDir := filepath.Join(t.TempDir(), "nested-home")

	lock, err := Acquire(t.Context(), homeDir, "test")
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	if _, statErr := os.Stat(schema.LibraryLockPath(homeDir)); statErr != nil {
		t.Fatalf("expected lock file to exist: %v", statErr)
	}

	if err := lock.Unlock(); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
}

func TestAcquire_RejectsSymlinkLock(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "real-lock")

	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}

	if err := os.Symlink(target, schema.LibraryLockPath(homeDir)); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	_, err := Acquire(t.Context(), homeDir, "test")
	if err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("Acquire symlink lock err = %v, want regular-file rejection", err)
	}
}
