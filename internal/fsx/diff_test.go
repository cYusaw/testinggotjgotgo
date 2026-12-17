package fsx_test

import (
	"ars/internal/fsx"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
