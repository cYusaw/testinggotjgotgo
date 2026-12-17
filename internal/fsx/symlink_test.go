package fsx_test

import (
	"ars/internal/fsx"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckSymlinkCapability(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	if err := fsx.CheckSymlinkCapability(dir); err != nil {
		t.Fatalf("CheckSymlinkCapability() error = %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}

	if len(entries) != 0 {
		t.Fatalf("probe symlink residue left behind: %v", entries)
	}

	missingDir := filepath.Join(dir, "does-not-exist")
	if err := fsx.CheckSymlinkCapability(missingDir); !errors.Is(err, fsx.ErrSymlinkUnsupported) {
		t.Fatalf("expected ErrSymlinkUnsupported for missing dir, got %v", err)
	}
}

func TestClassifyTargetEntry(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	storeDir := filepath.Join(root, "ars-home", "store")
	targetDir := filepath.Join(root, "project", ".claude", "skills")
	externalDir := filepath.Join(root, "dev", "my-linked-skill")

	for _, d := range []string{storeDir, targetDir, externalDir} {
		mustMkdirAll(t, d)
	}

	directStoreSkill := filepath.Join(storeDir, "direct-skill")
	mustMkdirAll(t, directStoreSkill)

	linkedStoreSkill := filepath.Join(storeDir, "linked-skill")
	mustSymlink(t, externalDir, linkedStoreSkill)

	brokenLinkedStoreSkill := filepath.Join(storeDir, "broken-linked")
	mustSymlink(t, filepath.Join(root, "dev", "deleted-dir"), brokenLinkedStoreSkill)

	managedDirect := filepath.Join(targetDir, "direct-skill")
	mustSymlink(t, directStoreSkill, managedDirect)

	managedLinked := filepath.Join(targetDir, "linked-skill")
	mustSymlink(t, linkedStoreSkill, managedLinked)

	managedWrongDest := filepath.Join(targetDir, "wrong-name")
	mustSymlink(t, directStoreSkill, managedWrongDest)

	managedDanglingMissing := filepath.Join(targetDir, "gone-skill")
	mustSymlink(t, filepath.Join(storeDir, "gone-skill"), managedDanglingMissing)

	managedDanglingLinked := filepath.Join(targetDir, "broken-linked")
	mustSymlink(t, brokenLinkedStoreSkill, managedDanglingLinked)

	unmanagedSym := filepath.Join(targetDir, "external-link")
	mustSymlink(t, externalDir, unmanagedSym)

	unmanagedDir := filepath.Join(targetDir, "real-dir")
	mustMkdirAll(t, unmanagedDir)

	unmanagedFile := filepath.Join(targetDir, "real-file")
	mustWriteFile(t, unmanagedFile, "hi", 0o600)

	tests := []struct {
		name     string
		path     string
		wantKind fsx.EntryKind
	}{
		{name: "missing", path: filepath.Join(targetDir, "absent"), wantKind: fsx.EntryMissing},
		{name: "managed direct store dir", path: managedDirect, wantKind: fsx.EntryManaged},
		{name: "managed linked skill stays managed", path: managedLinked, wantKind: fsx.EntryManaged},
		{name: "managed wrong dest", path: managedWrongDest, wantKind: fsx.EntryManagedWrongDest},
		{name: "managed dangling missing store dir", path: managedDanglingMissing, wantKind: fsx.EntryManagedDangling},
		{name: "managed dangling broken linked target", path: managedDanglingLinked, wantKind: fsx.EntryManagedDangling},
		{name: "unmanaged symlink", path: unmanagedSym, wantKind: fsx.EntryUnmanagedSymlink},
		{name: "unmanaged dir", path: unmanagedDir, wantKind: fsx.EntryUnmanagedDir},
		{name: "unmanaged file", path: unmanagedFile, wantKind: fsx.EntryUnmanagedFile},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gotKind, _, err := fsx.ClassifyTargetEntry(tc.path, storeDir)
			if err != nil {
				t.Fatalf("ClassifyTargetEntry(%s) error = %v", tc.path, err)
			}

			if gotKind != tc.wantKind {
				t.Fatalf("ClassifyTargetEntry(%s) = %s, want %s", tc.path, gotKind, tc.wantKind)
			}
		})
	}
}

func TestUnlinkOnly(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	extDir := filepath.Join(root, "external")
	extFile := filepath.Join(extDir, "important.txt")

	mustMkdirAll(t, extDir)
	mustWriteFile(t, extFile, "keep me", 0o600)

	linkPath := filepath.Join(root, "store-link")
	mustSymlink(t, extDir, linkPath)

	if err := fsx.UnlinkOnly(linkPath); err != nil {
		t.Fatalf("UnlinkOnly(symlink) error = %v", err)
	}

	if _, err := os.Lstat(linkPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected symlink removed, lstat err = %v", err)
	}

	if got := string(mustReadFile(t, extFile)); got != "keep me" {
		t.Fatalf("external target was affected: %q", got)
	}

	if err := fsx.UnlinkOnly(extDir); !errors.Is(err, fsx.ErrNotSymlink) {
		t.Fatalf("UnlinkOnly(real dir) = %v, want ErrNotSymlink", err)
	}

	if err := fsx.UnlinkOnly(extFile); !errors.Is(err, fsx.ErrNotSymlink) {
		t.Fatalf("UnlinkOnly(real file) = %v, want ErrNotSymlink", err)
	}
}
