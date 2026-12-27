// Tests for symlink capability probing, managed/unmanaged target entry
// classification, ancestor-symlink canonicalization, and UnlinkOnly.

package fsx_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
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

func TestClassifyTargetEntryTrailingSlashAndSymlinkedParent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	storeDir := filepath.Join(root, "store")
	realProject := filepath.Join(root, "real", "nested", "project")
	targetDir := filepath.Join(realProject, ".claude", "skills")
	aliasProject := filepath.Join(root, "proj-alias")

	mustMkdirAll(t, filepath.Join(storeDir, "alpha"))
	mustMkdirAll(t, targetDir)
	mustSymlink(t, realProject, aliasProject)

	// Relative symlink from realProject/.claude/skills/alpha -> ../../../../../store/alpha.
	relToStore, err := filepath.Rel(targetDir, filepath.Join(storeDir, "alpha"))
	if err != nil {
		t.Fatalf("filepath.Rel: %v", err)
	}

	entryViaReal := filepath.Join(targetDir, "alpha")
	mustSymlink(t, relToStore, entryViaReal)

	// Trailing slash must not dereference the symlink.
	kind, _, err := fsx.ClassifyTargetEntry(entryViaReal+string(filepath.Separator), storeDir)
	if err != nil || kind != fsx.EntryManaged {
		t.Fatalf("ClassifyTargetEntry(trailing slash) = (%s, %v), want EntryManaged", kind, err)
	}

	// Accessing via shallower symlinked ancestor must still resolve relative to real parent.
	entryViaAlias := filepath.Join(aliasProject, ".claude", "skills", "alpha")

	kind, _, err = fsx.ClassifyTargetEntry(entryViaAlias, storeDir)
	if err != nil || kind != fsx.EntryManaged {
		t.Fatalf("ClassifyTargetEntry(symlinked parent) = (%s, %v), want EntryManaged", kind, err)
	}

	// UnlinkOnly with trailing slash must unlink the symlink, not fail with ErrNotSymlink.
	if err := fsx.UnlinkOnly(entryViaReal + string(filepath.Separator)); err != nil {
		t.Fatalf("UnlinkOnly(trailing slash) error = %v", err)
	}
}

func TestSymlinkEmptyPathsAndEntryKindString(t *testing.T) {
	t.Parallel()

	if err := fsx.CheckSymlinkCapability(""); err == nil {
		t.Fatal("CheckSymlinkCapability empty dir succeeded")
	}

	if _, _, err := fsx.ClassifyTargetEntry("", t.TempDir()); err == nil {
		t.Fatal("ClassifyTargetEntry empty entryPath succeeded")
	}

	if _, _, err := fsx.ClassifyTargetEntry(filepath.Join(t.TempDir(), "x"), ""); err == nil {
		t.Fatal("ClassifyTargetEntry empty storeDir succeeded")
	}

	if err := fsx.UnlinkOnly(""); err == nil {
		t.Fatal("UnlinkOnly empty path succeeded")
	}

	if got := fsx.EntryKind(99).String(); got != "unknown(99)" {
		t.Fatalf("unknown EntryKind.String() = %q, want unknown(99)", got)
	}

	if got := fsx.EntryManaged.String(); got != "managed" {
		t.Fatalf("EntryManaged.String() = %q, want managed", got)
	}
}

func TestClassifyTargetEntryMissingStoreUnderSymlinkedAncestor(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realHome := filepath.Join(root, "real-home")
	aliasHome := filepath.Join(root, "alias-home")
	targetDir := filepath.Join(root, "proj", ".claude", "skills")

	mustMkdirAll(t, realHome)
	mustMkdirAll(t, targetDir)
	mustSymlink(t, realHome, aliasHome)

	// Point target symlink to canonical store path that does not exist yet/anymore.
	canonicalMissingStore := filepath.Join(realHome, "store")
	entry := filepath.Join(targetDir, "alpha")
	mustSymlink(t, filepath.Join(canonicalMissingStore, "alpha"), entry)

	// Pass storeDir via the symlinked ancestor aliasHome/store.
	kind, resolved, err := fsx.ClassifyTargetEntry(entry, filepath.Join(aliasHome, "store"))
	if err != nil {
		t.Fatalf("ClassifyTargetEntry() error = %v", err)
	}

	if kind != fsx.EntryManagedDangling {
		t.Fatalf("kind = %s (resolved=%q), want EntryManagedDangling", kind, resolved)
	}
}

func TestTargetClassifier(t *testing.T) {
	t.Parallel()

	if _, err := fsx.NewTargetClassifier(""); err == nil {
		t.Fatal("NewTargetClassifier empty storeDir succeeded")
	}

	root := t.TempDir()
	realHome := filepath.Join(root, "real-home")
	aliasHome := filepath.Join(root, "alias-home")
	storeDir := filepath.Join(realHome, "store")
	aliasStore := filepath.Join(aliasHome, "store")
	targetDir := filepath.Join(root, "project", ".agents", "skills")
	externalDir := filepath.Join(root, "dev", "linked")

	for _, d := range []string{storeDir, targetDir, externalDir} {
		mustMkdirAll(t, d)
	}

	mustSymlink(t, realHome, aliasHome)
	mustMkdirAll(t, filepath.Join(storeDir, "direct"))
	mustSymlink(t, externalDir, filepath.Join(storeDir, "linked"))
	mustSymlink(t, filepath.Join(root, "dev", "gone"), filepath.Join(storeDir, "broken-linked"))

	mustSymlink(t, filepath.Join(storeDir, "direct"), filepath.Join(targetDir, "direct"))
	mustSymlink(t, filepath.Join(aliasStore, "linked"), filepath.Join(targetDir, "linked"))
	mustSymlink(t, filepath.Join(storeDir, "direct"), filepath.Join(targetDir, "wrong-dest"))
	mustSymlink(t, filepath.Join(storeDir, "missing-store"), filepath.Join(targetDir, "missing-store"))
	mustSymlink(t, filepath.Join(storeDir, "broken-linked"), filepath.Join(targetDir, "broken-linked"))
	mustSymlink(t, externalDir, filepath.Join(targetDir, "unmanaged-sym"))
	mustMkdirAll(t, filepath.Join(targetDir, "unmanaged-dir"))
	mustWriteFile(t, filepath.Join(targetDir, "unmanaged-file"), "data", 0o600)

	mustMkdirAll(t, filepath.Join(storeDir, "rel-managed"))

	relManagedTarget, err := filepath.Rel(targetDir, filepath.Join(storeDir, "rel-managed"))
	if err != nil {
		t.Fatalf("filepath.Rel() error = %v", err)
	}

	mustSymlink(t, relManagedTarget, filepath.Join(targetDir, "rel-managed"))

	classifier, err := fsx.NewTargetClassifier(aliasStore)
	if err != nil {
		t.Fatalf("NewTargetClassifier() error = %v", err)
	}

	if _, _, err := classifier.ClassifyEntry(""); err == nil {
		t.Fatal("ClassifyEntry empty path succeeded")
	}

	if _, _, err := classifier.ClassifyDirEntry("", nil); err == nil {
		t.Fatal("ClassifyDirEntry empty dir succeeded")
	}

	if _, _, err := classifier.ClassifyDirEntry(targetDir, nil); err == nil {
		t.Fatal("ClassifyDirEntry nil entry succeeded")
	}

	missingInfo, err := classifier.ClassifyEntryInfo(filepath.Join(targetDir, "does-not-exist"))
	if err != nil {
		t.Fatalf("ClassifyEntryInfo(missing) error = %v", err)
	}

	if missingInfo.Kind != fsx.EntryMissing || missingInfo.Resolved != "" || missingInfo.RawTarget != "" {
		t.Fatalf("ClassifyEntryInfo(missing) = %+v, want EntryMissing with empty paths", missingInfo)
	}

	wantByName := map[string]struct {
		kind      fsx.EntryKind
		rawTarget string
	}{
		"direct":         {kind: fsx.EntryManaged, rawTarget: filepath.Join(storeDir, "direct")},
		"linked":         {kind: fsx.EntryManaged, rawTarget: filepath.Join(aliasStore, "linked")},
		"rel-managed":    {kind: fsx.EntryManaged, rawTarget: relManagedTarget},
		"wrong-dest":     {kind: fsx.EntryManagedWrongDest, rawTarget: filepath.Join(storeDir, "direct")},
		"missing-store":  {kind: fsx.EntryManagedDangling, rawTarget: filepath.Join(storeDir, "missing-store")},
		"broken-linked":  {kind: fsx.EntryManagedDangling, rawTarget: filepath.Join(storeDir, "broken-linked")},
		"unmanaged-sym":  {kind: fsx.EntryUnmanagedSymlink, rawTarget: externalDir},
		"unmanaged-dir":  {kind: fsx.EntryUnmanagedDir, rawTarget: ""},
		"unmanaged-file": {kind: fsx.EntryUnmanagedFile, rawTarget: ""},
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}

	for _, entry := range entries {
		want, ok := wantByName[entry.Name()]
		if !ok {
			t.Fatalf("unexpected entry %q", entry.Name())
		}

		gotDirKind, gotDirResolved, err := classifier.ClassifyDirEntry(targetDir, entry)
		if err != nil {
			t.Fatalf("ClassifyDirEntry(%s) error = %v", entry.Name(), err)
		}

		gotDirInfo, err := classifier.ClassifyDirEntryInfo(targetDir, entry)
		if err != nil {
			t.Fatalf("ClassifyDirEntryInfo(%s) error = %v", entry.Name(), err)
		}

		gotEntryKind, gotEntryResolved, err := classifier.ClassifyEntry(filepath.Join(targetDir, entry.Name()))
		if err != nil {
			t.Fatalf("ClassifyEntry(%s) error = %v", entry.Name(), err)
		}

		gotEntryInfo, err := classifier.ClassifyEntryInfo(filepath.Join(targetDir, entry.Name()))
		if err != nil {
			t.Fatalf("ClassifyEntryInfo(%s) error = %v", entry.Name(), err)
		}

		if gotDirKind != want.kind || gotEntryKind != want.kind || gotDirInfo.Kind != want.kind || gotEntryInfo.Kind != want.kind {
			t.Fatalf("%s kinds = (dir=%s, entry=%s, dirInfo=%s, entryInfo=%s), want %s",
				entry.Name(), gotDirKind, gotEntryKind, gotDirInfo.Kind, gotEntryInfo.Kind, want.kind)
		}

		if gotDirResolved != gotEntryResolved || gotDirInfo.Resolved != gotDirResolved || gotEntryInfo.Resolved != gotEntryResolved {
			t.Fatalf("%s resolved mismatch: dir=%q entry=%q dirInfo=%q entryInfo=%q",
				entry.Name(), gotDirResolved, gotEntryResolved, gotDirInfo.Resolved, gotEntryInfo.Resolved)
		}

		if gotDirInfo.RawTarget != want.rawTarget || gotEntryInfo.RawTarget != want.rawTarget {
			t.Fatalf("%s rawTarget = (dir=%q, entry=%q), want %q",
				entry.Name(), gotDirInfo.RawTarget, gotEntryInfo.RawTarget, want.rawTarget)
		}
	}
}
