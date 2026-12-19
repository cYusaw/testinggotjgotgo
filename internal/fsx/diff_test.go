// Tests for DiffDirs summary classification, executable tracking, mode-only
// changes, binary safety, symlink transitions, and multi-hunk unified diffs.

package fsx_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
)

func TestDiffDirsIdentical(t *testing.T) {
	t.Parallel()

	oldDir := t.TempDir()
	newDir := t.TempDir()

	for _, dir := range []string{oldDir, newDir} {
		mustWriteFile(t, filepath.Join(dir, skillMarkdownName), "alpha\nbeta\n", 0o644)
	}

	mustWriteFile(t, filepath.Join(newDir, ".DS_Store"), "mac", 0o600)

	summary, diffText, err := fsx.DiffDirs(oldDir, newDir)
	if err != nil {
		t.Fatalf("DiffDirs() error = %v", err)
	}

	if summary.HasChanges() || summary.HasExecChanges() || diffText != "" {
		t.Fatalf("expected no changes, got summary=%+v diff=%q", summary, diffText)
	}
}

func TestDiffDirsChangesAndExecutables(t *testing.T) {
	t.Parallel()

	oldDir := t.TempDir()
	newDir := t.TempDir()

	mustWriteFile(t, filepath.Join(oldDir, skillMarkdownName), "alpha\nold value\ngamma\n", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "old.txt"), "bye\n", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "tool.sh"), "#!/bin/sh\necho v1\n", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "demote.sh"), "#!/bin/sh\necho x\n", 0o755)

	mustWriteFile(t, filepath.Join(newDir, skillMarkdownName), "alpha\nnew value\ngamma\n", 0o644)
	mustWriteFile(t, filepath.Join(newDir, "new.sh"), "#!/bin/sh\necho added\n", 0o755)
	mustWriteFile(t, filepath.Join(newDir, "tool.sh"), "#!/bin/sh\necho v2\n", 0o755)
	mustWriteFile(t, filepath.Join(newDir, "demote.sh"), "#!/bin/sh\necho x\n", 0o644)

	summary, diffText, err := fsx.DiffDirs(oldDir, newDir)
	if err != nil {
		t.Fatalf("DiffDirs() error = %v", err)
	}

	assertDiffSummary(t, summary)

	for _, snippet := range []string{
		"--- a/SKILL.md",
		"+++ b/SKILL.md",
		"-old value",
		"+new value",
		"new file mode 100755",
		"old mode 100644",
		"new mode 100755",
	} {
		if !strings.Contains(diffText, snippet) {
			t.Fatalf("unified diff missing %q:\n%s", snippet, diffText)
		}
	}
}

func assertDiffSummary(t *testing.T, summary fsx.DiffSummary) {
	t.Helper()

	if !slices.Equal(summary.Added, []string{"new.sh"}) {
		t.Fatalf("Added = %v, want [new.sh]", summary.Added)
	}

	if !slices.Equal(summary.Removed, []string{"old.txt"}) {
		t.Fatalf("Removed = %v, want [old.txt]", summary.Removed)
	}

	if !slices.Equal(summary.Modified, []string{skillMarkdownName, "demote.sh", "tool.sh"}) {
		t.Fatalf("Modified = %v, want [%s demote.sh tool.sh]", summary.Modified, skillMarkdownName)
	}

	if !slices.Equal(summary.ExecAdded, []string{"new.sh"}) {
		t.Fatalf("ExecAdded = %v, want [new.sh]", summary.ExecAdded)
	}

	if !slices.Equal(summary.ExecModified, []string{"tool.sh"}) {
		t.Fatalf("ExecModified = %v, want [tool.sh]", summary.ExecModified)
	}

	if !slices.Equal(summary.ExecChanged(), []string{"new.sh", "tool.sh"}) {
		t.Fatalf("ExecChanged() = %v, want [new.sh tool.sh]", summary.ExecChanged())
	}

	if !summary.HasExecChanges() || summary.TotalChanged() != 5 {
		t.Fatalf("unexpected summary totals: %+v", summary)
	}
}

func TestDiffDirsEdgeCases(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	oldDir := filepath.Join(root, "old")
	newDir := filepath.Join(root, "new")
	linkNew := filepath.Join(root, "new-link")

	mustMkdirAll(t, oldDir)
	mustMkdirAll(t, newDir)
	mustSymlink(t, newDir, linkNew)

	// Trailing-newline-only change and binary-file-to-symlink transition.
	mustWriteFile(t, filepath.Join(oldDir, "note.txt"), "hello", 0o644)
	mustWriteFile(t, filepath.Join(newDir, "note.txt"), "hello\n", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "bin.dat"), "\x00\xff\xfe", 0o644)
	mustSymlink(t, "note.txt", filepath.Join(newDir, "bin.dat"))

	summary, diffText, err := fsx.DiffDirs(oldDir, linkNew)
	if err != nil {
		t.Fatalf("DiffDirs() error = %v", err)
	}

	if !slices.Equal(summary.Modified, []string{"bin.dat", "note.txt"}) {
		t.Fatalf("Modified = %v, want [bin.dat note.txt]", summary.Modified)
	}

	for _, want := range []string{
		"\\ No newline at end of file",
		"deleted file mode 100644",
		"Binary files a/bin.dat and /dev/null differ",
		"new file mode 120000",
	} {
		if !strings.Contains(diffText, want) {
			t.Fatalf("diff missing %q:\n%s", want, diffText)
		}
	}

	if strings.Contains(diffText, "\x00") {
		t.Fatal("raw NUL byte leaked into unified diff output")
	}
}

func TestDiffDirsModeOnlyBinaryAndMultiHunk(t *testing.T) {
	t.Parallel()

	oldDir := t.TempDir()
	newDir := t.TempDir()

	// Mode-only 0644 -> 0755 change with identical bytes.
	mustWriteFile(t, filepath.Join(oldDir, "script.sh"), "#!/bin/sh\n", 0o644)
	mustWriteFile(t, filepath.Join(newDir, "script.sh"), "#!/bin/sh\n", 0o755)

	// Binary-to-binary change.
	mustWriteFile(t, filepath.Join(oldDir, "blob.bin"), "\x00\x01\x02", 0o644)
	mustWriteFile(t, filepath.Join(newDir, "blob.bin"), "\x00\x03\x04", 0o644)

	// Symlink-to-symlink change.
	mustSymlink(t, "a.txt", filepath.Join(oldDir, "link"))
	mustSymlink(t, "b.txt", filepath.Join(newDir, "link"))

	// Multi-hunk text diff separated by > 6 unchanged lines.
	oldMulti := "line1\n2\n3\n4\n5\n6\n7\n8\n9\nline10\n"
	newMulti := "LINE1\n2\n3\n4\n5\n6\n7\n8\n9\nLINE10\n"

	mustWriteFile(t, filepath.Join(oldDir, "multi.txt"), oldMulti, 0o644)
	mustWriteFile(t, filepath.Join(newDir, "multi.txt"), newMulti, 0o644)

	summary, diffText, err := fsx.DiffDirs(oldDir, newDir)
	if err != nil {
		t.Fatalf("DiffDirs() error = %v", err)
	}

	if !slices.Equal(summary.ExecModified, []string{"script.sh"}) {
		t.Fatalf("ExecModified = %v, want [script.sh]", summary.ExecModified)
	}

	if strings.Count(diffText, "@@ -") < 3 {
		t.Fatalf("expected multi-hunk + symlink hunks in diff:\n%s", diffText)
	}

	for _, want := range []string{
		"old mode 100644\nnew mode 100755",
		"Binary files a/blob.bin and b/blob.bin differ",
		"-a.txt",
		"+b.txt",
	} {
		if !strings.Contains(diffText, want) {
			t.Fatalf("diff missing %q:\n%s", want, diffText)
		}
	}
}
