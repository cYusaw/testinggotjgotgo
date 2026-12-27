package fsx

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestTargetClassifierReusesCanonicalStoreAndParentPaths(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realHome := filepath.Join(root, "real-home")
	aliasHome := filepath.Join(root, "alias-home")
	realStore := filepath.Join(realHome, "store")
	aliasStore := filepath.Join(aliasHome, "store")
	targetDir := filepath.Join(root, "project", ".agents", "skills")
	relTargetDir := filepath.Join(root, "project", ".claude", "skills")

	for _, d := range []string{realStore, targetDir, relTargetDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	if err := os.Symlink(realHome, aliasHome); err != nil {
		t.Fatalf("symlink aliasHome: %v", err)
	}

	canonStore := CanonicalPath(realStore)

	const skillCount = 10
	for i := range skillCount {
		name := fmt.Sprintf("skill-%02d", i)
		storeSkill := filepath.Join(realStore, name)

		if err := os.MkdirAll(storeSkill, 0o750); err != nil {
			t.Fatalf("mkdir store skill %s: %v", name, err)
		}

		// Alternate between canonical store path and symlinked alias store path.
		destParent := canonStore
		if i%2 == 1 {
			destParent = aliasStore
		}

		if err := os.Symlink(filepath.Join(destParent, name), filepath.Join(targetDir, name)); err != nil {
			t.Fatalf("symlink abs %s: %v", name, err)
		}

		relDest, err := filepath.Rel(relTargetDir, filepath.Join(realStore, name))
		if err != nil {
			t.Fatalf("filepath.Rel: %v", err)
		}

		if err := os.Symlink(relDest, filepath.Join(relTargetDir, name)); err != nil {
			t.Fatalf("symlink rel %s: %v", name, err)
		}
	}

	canonicalCalls := 0
	classifier, err := newTargetClassifierWithCanonicalizer(aliasStore, func(dir string) string {
		canonicalCalls++

		return CanonicalPath(dir)
	})
	if err != nil {
		t.Fatalf("newTargetClassifierWithCanonicalizer: %v", err)
	}

	if canonicalCalls != 1 {
		t.Fatalf("canonicalCalls after init = %d, want 1", canonicalCalls)
	}

	absEntries, err := os.ReadDir(targetDir)
	if err != nil {
		t.Fatalf("ReadDir(targetDir): %v", err)
	}

	for _, entry := range absEntries {
		kind, _, err := classifier.ClassifyDirEntry(targetDir, entry)
		if err != nil {
			t.Fatalf("ClassifyDirEntry(%s): %v", entry.Name(), err)
		}

		if kind != EntryManaged {
			t.Fatalf("abs %s kind = %s, want managed", entry.Name(), kind)
		}
	}

	// Absolute symlinks pointing to canonStore or cleanStore must hit the fast path
	// without triggering any additional CanonicalPath calls.
	if canonicalCalls != 1 {
		t.Fatalf("canonicalCalls after %d absolute symlinks = %d, want 1", skillCount, canonicalCalls)
	}

	relEntries, err := os.ReadDir(relTargetDir)
	if err != nil {
		t.Fatalf("ReadDir(relTargetDir): %v", err)
	}

	for _, entry := range relEntries {
		kind, _, err := classifier.ClassifyDirEntry(relTargetDir, entry)
		if err != nil {
			t.Fatalf("ClassifyDirEntry(rel %s): %v", entry.Name(), err)
		}

		if kind != EntryManaged {
			t.Fatalf("rel %s kind = %s, want managed", entry.Name(), kind)
		}
	}

	// Relative symlinks in the same directory must canonicalize relTargetDir once
	// and reuse the cached parent for all remaining entries.
	if canonicalCalls != 2 {
		t.Fatalf("canonicalCalls after %d relative symlinks = %d, want 2", skillCount, canonicalCalls)
	}
}
