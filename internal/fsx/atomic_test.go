package fsx_test

import (
	"ars/internal/fsx"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileAtomicExplicit0600(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "config.json")
	want := []byte("{\"schemaVersion\":1}\n")

	if err := fsx.WriteFileAtomic(target, want, 0o600, false); err != nil {
		t.Fatalf("WriteFileAtomic() error = %v", err)
	}

	if got := mustReadFile(t, target); !bytes.Equal(got, want) {
		t.Fatalf("content = %q, want %q", got, want)
	}

	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestWriteFileAtomicUmaskShared0644(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "ars.json")
	probe := filepath.Join(dir, "probe")

	//nolint:gosec // Probe path is strictly inside t.TempDir() to observe the process umask.
	pf, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("create probe: %v", err)
	}

	if err := pf.Close(); err != nil {
		t.Fatalf("close probe: %v", err)
	}

	probeInfo, err := os.Stat(probe)
	if err != nil {
		t.Fatalf("stat probe: %v", err)
	}

	if err := fsx.WriteFileAtomic(target, []byte("hello\n"), 0o644, true); err != nil {
		t.Fatalf("WriteFileAtomic() error = %v", err)
	}

	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}

	if info.Mode().Perm() != probeInfo.Mode().Perm() {
		t.Fatalf("mode = %04o, want %04o", info.Mode().Perm(), probeInfo.Mode().Perm())
	}
}

func TestWriteFileAtomicPreserveMode(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "ars.json")

	mustWriteFile(t, target, "old", 0o600)
	mustChmod(t, target, 0o640)

	if err := fsx.WriteFileAtomic(target, []byte("new"), 0o644, true); err != nil {
		t.Fatalf("WriteFileAtomic() error = %v", err)
	}

	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}

	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %04o, want 0640", info.Mode().Perm())
	}

	if got := string(mustReadFile(t, target)); got != "new" {
		t.Fatalf("content = %q, want %q", got, "new")
	}
}

func TestWriteFileAtomicErrorsAndCleanup(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	targetDir := filepath.Join(dir, "existing-dir")
	mustMkdirAll(t, targetDir)

	if err := fsx.WriteFileAtomic(targetDir, []byte("data"), 0o600, false); err == nil {
		t.Fatal("expected error renaming file over directory, got nil")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}

	if len(entries) != 1 || entries[0].Name() != "existing-dir" {
		t.Fatalf("unexpected temp residue in %s: %v", dir, entries)
	}

	if err := fsx.WriteFileAtomic("", []byte("x"), 0o600, false); err == nil {
		t.Fatal("expected error for empty path, got nil")
	}
}
