package project

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/not-lucky/ars/internal/schema"
)

func TestFindProjectRoot(t *testing.T) {
	t.Parallel()

	t.Run("nearest manifest wins in monorepo", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		subPkg := filepath.Join(root, "packages", "api")
		deepDir := filepath.Join(subPkg, "src", "handlers")

		mustMkdirAll(t, deepDir)
		mustWriteFile(t, filepath.Join(root, ManifestFilename), `{"schemaVersion":1}`)
		mustWriteFile(t, filepath.Join(subPkg, ManifestFilename), `{"schemaVersion":1}`)

		got, err := FindProjectRoot(deepDir)
		if err != nil {
			t.Fatalf("FindProjectRoot(%s) error: %v", deepDir, err)
		}

		if got != subPkg {
			t.Fatalf("FindProjectRoot(%s) = %q, want %q", deepDir, got, subPkg)
		}

		otherDir := filepath.Join(root, "packages", "web", "src")
		mustMkdirAll(t, otherDir)

		gotRoot, err := FindProjectRoot(otherDir)
		if err != nil {
			t.Fatalf("FindProjectRoot(%s) error: %v", otherDir, err)
		}

		if gotRoot != root {
			t.Fatalf("FindProjectRoot(%s) = %q, want %q", otherDir, gotRoot, root)
		}
	})

	t.Run("outside project returns ErrNotInProject", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()

		_, err := FindProjectRoot(dir)
		if !errors.Is(err, ErrNotInProject) {
			t.Fatalf("FindProjectRoot(%s) error = %v, want ErrNotInProject", dir, err)
		}
	})

	t.Run("directory named ars.json is ignored", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		mustMkdirAll(t, filepath.Join(dir, ManifestFilename))

		_, err := FindProjectRoot(dir)
		if !errors.Is(err, ErrNotInProject) {
			t.Fatalf("FindProjectRoot(%s) error = %v, want ErrNotInProject", dir, err)
		}
	})
}

func TestCanonicalRoot(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	linkDir := filepath.Join(base, "link")

	mustMkdirAll(t, realDir)
	mustSymlink(t, realDir, linkDir)

	want, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	got, err := CanonicalRoot(linkDir)
	if err != nil {
		t.Fatalf("CanonicalRoot: %v", err)
	}

	if got != want {
		t.Fatalf("CanonicalRoot(%s) = %q, want %q", linkDir, got, want)
	}

	if _, err := os.Stat(got); err != nil {
		t.Fatalf("stat canonical root: %v", err)
	}
}

func TestFindProjectRoot_RejectsSymlinkManifest(t *testing.T) {
	t.Parallel()

	extDir := t.TempDir()
	extManifest := filepath.Join(extDir, ManifestFilename)
	mustWriteFile(t, extManifest, `{"schemaVersion":1}`)

	projDir := t.TempDir()
	mustSymlink(t, extManifest, filepath.Join(projDir, ManifestFilename))

	if _, err := FindProjectRoot(projDir); !errors.Is(err, schema.ErrCorruptJSON) {
		t.Fatalf("FindProjectRoot(symlink ars.json) err = %v, want ErrCorruptJSON", err)
	}

	if _, err := schema.LoadManifest(filepath.Join(projDir, ManifestFilename)); !errors.Is(err, schema.ErrCorruptJSON) {
		t.Fatalf("LoadManifest(symlink ars.json) err = %v, want ErrCorruptJSON", err)
	}
}

func TestCanonicalRoot_EdgeCases(t *testing.T) {
	t.Parallel()

	if _, err := CanonicalRoot(""); err == nil {
		t.Fatalf("CanonicalRoot(empty) expected error, got nil")
	}

	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	linkDir := filepath.Join(base, "link")

	mustMkdirAll(t, realDir)
	mustSymlink(t, realDir, linkDir)

	wantReal, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	missingTail := filepath.Join(linkDir, "future", "nested")

	got, err := CanonicalRoot(missingTail)
	if err != nil {
		t.Fatalf("CanonicalRoot(missingTail): %v", err)
	}

	want := filepath.Join(wantReal, "future", "nested")
	if got != want {
		t.Fatalf("CanonicalRoot(%s) = %q, want %q", missingTail, got, want)
	}
}
