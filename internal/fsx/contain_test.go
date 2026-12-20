// Tests for skill tree symlink validation, cycle detection, and os.Root
// contained copying, reading, and file creation.

package fsx_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
)

func TestValidateSkillTreeValid(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sub := filepath.Join(dir, "references")

	mustMkdirAll(t, sub)
	mustWriteFile(t, filepath.Join(dir, skillMarkdownName), "# Skill\n", 0o600)
	mustSymlink(t, "../"+skillMarkdownName, filepath.Join(sub, "doc.md"))

	if err := fsx.ValidateSkillTree(dir); err != nil {
		t.Fatalf("ValidateSkillTree() error = %v", err)
	}
}

func TestValidateSkillTreeRejections(t *testing.T) {
	t.Parallel()

	t.Run("rejects escaping relative symlink", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		mustSymlink(t, "../../etc/passwd", filepath.Join(dir, "escape.txt"))

		if err := fsx.ValidateSkillTree(dir); !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("ValidateSkillTree() = %v, want ErrPathEscape", err)
		}
	})

	t.Run("rejects absolute symlink", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		mustSymlink(t, "/etc/passwd", filepath.Join(dir, "abs.txt"))

		if err := fsx.ValidateSkillTree(dir); !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("ValidateSkillTree() = %v, want ErrPathEscape", err)
		}
	})

	t.Run("rejects mutual symlink cycle", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		mustSymlink(t, "b", filepath.Join(dir, "a"))
		mustSymlink(t, "a", filepath.Join(dir, "b"))

		if err := fsx.ValidateSkillTree(dir); !errors.Is(err, fsx.ErrSymlinkCycle) {
			t.Fatalf("ValidateSkillTree() = %v, want ErrSymlinkCycle", err)
		}
	})

	t.Run("rejects ancestor directory symlink cycle", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		sub := filepath.Join(dir, "sub")
		mustMkdirAll(t, sub)
		mustSymlink(t, "..", filepath.Join(sub, "loop"))

		if err := fsx.ValidateSkillTree(dir); !errors.Is(err, fsx.ErrSymlinkCycle) {
			t.Fatalf("ValidateSkillTree() = %v, want ErrSymlinkCycle", err)
		}
	})
}

func TestCopyDirContained(t *testing.T) {
	t.Parallel()

	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "copied")

	mustMkdirAll(t, filepath.Join(src, "scripts"))
	mustMkdirAll(t, filepath.Join(src, ".git"))
	mustWriteFile(t, filepath.Join(src, ".git", "HEAD"), "ref: refs/heads/main\n", 0o600)
	mustWriteFile(t, filepath.Join(src, skillMarkdownName), "# Demo\n", 0o600)
	mustWriteFile(t, filepath.Join(src, "scripts", "run.sh"), "#!/bin/sh\necho ok\n", 0o755)
	mustSymlink(t, skillMarkdownName, filepath.Join(src, "README.md"))

	if err := fsx.CopyDirContained(src, dst); err != nil {
		t.Fatalf("CopyDirContained() error = %v", err)
	}

	if _, err := os.Stat(filepath.Join(dst, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected .git skipped, stat err = %v", err)
	}

	info, err := os.Stat(filepath.Join(dst, "scripts", "run.sh"))
	if err != nil {
		t.Fatalf("stat copied script: %v", err)
	}

	if info.Mode().Perm() != 0o755 {
		t.Fatalf("script mode = %04o, want 0755", info.Mode().Perm())
	}

	linkTarget, err := os.Readlink(filepath.Join(dst, "README.md"))
	if err != nil {
		t.Fatalf("readlink copied README.md: %v", err)
	}

	if linkTarget != skillMarkdownName {
		t.Fatalf("symlink target = %q, want %q", linkTarget, skillMarkdownName)
	}
}

func TestReadFileContained(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")

	mustWriteFile(t, outside, "secret", 0o600)
	mustMkdirAll(t, filepath.Join(root, "sub"))
	mustWriteFile(t, filepath.Join(root, "sub", "note.txt"), "hello", 0o600)
	mustSymlink(t, outside, filepath.Join(root, "escape.txt"))

	data, err := fsx.ReadFileContained(root, "sub/note.txt")
	if err != nil {
		t.Fatalf("ReadFileContained(valid) error = %v", err)
	}

	if string(data) != "hello" {
		t.Fatalf("content = %q, want %q", data, "hello")
	}

	rejectCases := []struct {
		name    string
		relPath string
	}{
		{name: "empty", relPath: ""},
		{name: "dot", relPath: "."},
		{name: "parent traversal", relPath: "../secret.txt"},
		{name: "absolute", relPath: outside},
		{name: "escaping symlink", relPath: "escape.txt"},
		{name: "directory", relPath: "sub"},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := fsx.ReadFileContained(root, tc.relPath); err == nil {
				t.Fatalf("ReadFileContained(%q) succeeded, expected error", tc.relPath)
			}
		})
	}
}

func TestOpenOrCreateContained(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	existing := filepath.Join(root, skillMarkdownName)
	mustWriteFile(t, existing, "existing content\n", 0o600)

	gotPath, err := fsx.OpenOrCreateContained(root, skillMarkdownName)
	if err != nil {
		t.Fatalf("OpenOrCreateContained(existing) error = %v", err)
	}

	if got := string(mustReadFile(t, gotPath)); got != "existing content\n" {
		t.Fatalf("existing file was truncated: got %q", got)
	}

	createdPath, err := fsx.OpenOrCreateContained(root, "notes/deep/todo.md")
	if err != nil {
		t.Fatalf("OpenOrCreateContained(new) error = %v", err)
	}

	if _, err := os.Stat(createdPath); err != nil {
		t.Fatalf("expected created file to exist: %v", err)
	}

	mustMkdirAll(t, filepath.Join(root, "adir"))

	for _, bad := range []string{"", ".", "adir", "adir/", "../outside.txt", "/tmp/abs.txt"} {
		if _, err := fsx.OpenOrCreateContained(root, bad); err == nil {
			t.Fatalf("OpenOrCreateContained(%q) succeeded, expected error", bad)
		}
	}
}

func TestValidateSkillTreeSiblingDirCycle(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mustMkdirAll(t, filepath.Join(dir, "dirA"))
	mustMkdirAll(t, filepath.Join(dir, "dirB"))
	mustSymlink(t, "../dirB", filepath.Join(dir, "dirA", "to-b"))
	mustSymlink(t, "../dirA", filepath.Join(dir, "dirB", "to-a"))

	if err := fsx.ValidateSkillTree(dir); !errors.Is(err, fsx.ErrSymlinkCycle) {
		t.Fatalf("ValidateSkillTree(sibling dir cycle) = %v, want ErrSymlinkCycle", err)
	}
}

func TestCopyDirContainedSymlinkedSrc(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realSrc := filepath.Join(root, "real-src")
	linkSrc := filepath.Join(root, "link-src")
	dst := filepath.Join(root, "dst")

	mustMkdirAll(t, realSrc)
	mustWriteFile(t, filepath.Join(realSrc, skillMarkdownName), "# Linked\n", 0o644)
	mustSymlink(t, realSrc, linkSrc)

	if err := fsx.CopyDirContained(linkSrc, dst); err != nil {
		t.Fatalf("CopyDirContained(symlinked src) error = %v", err)
	}

	if got := string(mustReadFile(t, filepath.Join(dst, skillMarkdownName))); got != "# Linked\n" {
		t.Fatalf("copied content = %q, want %q", got, "# Linked\n")
	}
}

func TestContainedTrailingSlashAndCanonicalReturn(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, skillMarkdownName), "# Root\n", 0o600)
	mustSymlink(t, skillMarkdownName, filepath.Join(root, "README.md"))

	if _, err := fsx.ReadFileContained(root, skillMarkdownName+"/"); err == nil {
		t.Fatal("ReadFileContained accepted trailing slash on regular file")
	}

	got, err := fsx.OpenOrCreateContained(root, "README.md")
	if err != nil {
		t.Fatalf("OpenOrCreateContained(internal symlink) error = %v", err)
	}

	if !filepath.IsAbs(got) || filepath.Base(got) != skillMarkdownName {
		t.Fatalf("expected canonical absolute path ending in %s, got %q", skillMarkdownName, got)
	}
}

func TestValidateSkillTreeRejectsDanglingEscapeReenter(t *testing.T) {
	t.Parallel()

	src := filepath.Join(t.TempDir(), "src-skill")
	mustMkdirAll(t, src)
	mustSymlink(t, "missing/../../src-skill/"+skillMarkdownName, filepath.Join(src, "escape"))

	if err := fsx.ValidateSkillTree(src); !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("ValidateSkillTree(dangling escape-and-reenter) = %v, want ErrPathEscape", err)
	}
}

func TestContainedRejectsTrailingDotSegment(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, skillMarkdownName), "# Root\n", 0o600)

	if _, err := fsx.ReadFileContained(root, skillMarkdownName+"/."); !errors.Is(err, fsx.ErrInvalidPath) {
		t.Fatalf("ReadFileContained(%q) = %v, want ErrInvalidPath", skillMarkdownName+"/.", err)
	}

	if _, err := fsx.OpenOrCreateContained(root, skillMarkdownName+"/."); !errors.Is(err, fsx.ErrInvalidPath) {
		t.Fatalf("OpenOrCreateContained(%q) = %v, want ErrInvalidPath", skillMarkdownName+"/.", err)
	}
}

func TestContainedRejectsTrailingParentAndRootedSymlink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, skillMarkdownName), "# Root\n", 0o600)

	if _, err := fsx.ReadFileContained(root, skillMarkdownName+"/x/.."); !errors.Is(err, fsx.ErrInvalidPath) {
		t.Fatalf("ReadFileContained(%q) = %v, want ErrInvalidPath", skillMarkdownName+"/x/..", err)
	}

	if _, err := fsx.OpenOrCreateContained(root, skillMarkdownName+"/x/.."); !errors.Is(err, fsx.ErrInvalidPath) {
		t.Fatalf("OpenOrCreateContained(%q) = %v, want ErrInvalidPath", skillMarkdownName+"/x/..", err)
	}

	winRoot := t.TempDir()
	mustSymlink(t, `\Windows\System32\cmd.exe`, filepath.Join(winRoot, "escape-backslash"))

	if err := fsx.ValidateSkillTree(winRoot); !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("ValidateSkillTree(backslash-rooted symlink) = %v, want ErrPathEscape", err)
	}
}

func TestCopyDirContainedRejectsEscapeAndSkipsGitFile(t *testing.T) {
	t.Parallel()

	t.Run("rejects escaping symlink without creating dst", func(t *testing.T) {
		t.Parallel()

		src := t.TempDir()
		dst := filepath.Join(t.TempDir(), "should-not-exist")
		mustSymlink(t, "../../etc/passwd", filepath.Join(src, "bad"))

		if err := fsx.CopyDirContained(src, dst); !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("CopyDirContained() = %v, want ErrPathEscape", err)
		}

		if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dst should not be created on validation failure, stat err = %v", err)
		}
	})

	t.Run("skips regular .git worktree pointer file", func(t *testing.T) {
		t.Parallel()

		src := t.TempDir()
		dst := filepath.Join(t.TempDir(), "out")
		mustWriteFile(t, filepath.Join(src, skillMarkdownName), "# Worktree\n", 0o644)
		mustWriteFile(t, filepath.Join(src, ".git"), "gitdir: /host/path/.git/worktrees/x\n", 0o644)

		if err := fsx.CopyDirContained(src, dst); err != nil {
			t.Fatalf("CopyDirContained() error = %v", err)
		}

		if _, err := os.Stat(filepath.Join(dst, ".git")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected regular .git file skipped, stat err = %v", err)
		}
	})
}

func TestCheckSkillManifest_SymlinkSemantics(t *testing.T) {
	t.Parallel()

	externalTarget := filepath.Join(t.TempDir(), "external.md")
	if err := os.WriteFile(externalTarget, []byte("# ext"), 0o600); err != nil {
		t.Fatalf("write external: %v", err)
	}

	makeCaseDir := func(t *testing.T, setup func(dir string)) string {
		t.Helper()
		dir := t.TempDir()
		setup(dir)

		return dir
	}

	regularDir := makeCaseDir(t, func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# ok"), 0o600); err != nil {
			t.Fatalf("write SKILL.md: %v", err)
		}
	})
	symlinkValidDir := makeCaseDir(t, func(dir string) {
		if err := os.Symlink(externalTarget, filepath.Join(dir, "SKILL.md")); err != nil {
			t.Fatalf("symlink SKILL.md: %v", err)
		}
	})
	symlinkDanglingDir := makeCaseDir(t, func(dir string) {
		if err := os.Symlink(filepath.Join(dir, "missing.md"), filepath.Join(dir, "SKILL.md")); err != nil {
			t.Fatalf("dangling symlink SKILL.md: %v", err)
		}
	})
	missingDir := t.TempDir()

	tests := []struct {
		name    string
		dir     string
		mode    fsx.SkillManifestMode
		wantOK  bool
		wantErr bool
	}{
		{name: "regular/follow", dir: regularDir, mode: fsx.SkillManifestFollowSymlink, wantOK: true},
		{name: "regular/allow", dir: regularDir, mode: fsx.SkillManifestAllowSymlink, wantOK: true},
		{name: "regular/contained", dir: regularDir, mode: fsx.SkillManifestRegularContained, wantOK: true},
		{name: "valid-symlink/follow", dir: symlinkValidDir, mode: fsx.SkillManifestFollowSymlink, wantOK: true},
		{name: "valid-symlink/allow", dir: symlinkValidDir, mode: fsx.SkillManifestAllowSymlink, wantOK: true},
		{name: "valid-symlink/contained", dir: symlinkValidDir, mode: fsx.SkillManifestRegularContained, wantErr: true},
		{name: "dangling-symlink/follow", dir: symlinkDanglingDir, mode: fsx.SkillManifestFollowSymlink, wantOK: false},
		{name: "dangling-symlink/allow", dir: symlinkDanglingDir, mode: fsx.SkillManifestAllowSymlink, wantOK: true},
		{name: "dangling-symlink/contained", dir: symlinkDanglingDir, mode: fsx.SkillManifestRegularContained, wantErr: true},
		{name: "missing/follow", dir: missingDir, mode: fsx.SkillManifestFollowSymlink, wantOK: false},
		{name: "missing/allow", dir: missingDir, mode: fsx.SkillManifestAllowSymlink, wantOK: false},
		{name: "missing/contained", dir: missingDir, mode: fsx.SkillManifestRegularContained, wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ok, err := fsx.CheckSkillManifest(tc.dir, tc.mode)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("fsx.CheckSkillManifest(%s) succeeded, want error", tc.name)
				}

				return
			}

			if err != nil {
				t.Fatalf("fsx.CheckSkillManifest(%s) err = %v", tc.name, err)
			}

			if ok != tc.wantOK {
				t.Fatalf("fsx.CheckSkillManifest(%s) = %v, want %v", tc.name, ok, tc.wantOK)
			}
		})
	}
}
