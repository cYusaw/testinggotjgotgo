// Tests for DiffDirs summary classification, executable tracking, mode-only
// changes, binary safety, symlink transitions, and multi-hunk unified diffs.

package fsx_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

func makeNumberedLines(prefix string, count int) string {
	var b strings.Builder

	for i := range count {
		fmt.Fprintf(&b, "%s-%04d\n", prefix, i)
	}

	return b.String()
}

// applySingleFileUnifiedDiff applies a single-file unified diff produced by
// DiffDirs to oldText and returns the reconstructed text.
func applySingleFileUnifiedDiff(t *testing.T, oldText, diffText string) string {
	t.Helper()

	if diffText == "" {
		return oldText
	}

	oldLines := splitLinesPreserveNL(oldText)
	rawLines := strings.Split(strings.TrimSuffix(diffText, "\n"), "\n")

	var (
		out      []string
		oldIdx   int
		inHunks  bool
		lastKind byte
	)

	for _, line := range rawLines {
		if strings.HasPrefix(line, "@@ ") {
			inHunks = true
			oldStart := parseHunkOldStart(t, line)
			targetIdx := max(oldStart-1, 0)

			for oldIdx < targetIdx && oldIdx < len(oldLines) {
				out = append(out, oldLines[oldIdx])
				oldIdx++
			}

			continue
		}

		if !inHunks {
			continue
		}

		if line == `\ No newline at end of file` {
			if lastKind != '-' && len(out) > 0 {
				out[len(out)-1] = strings.TrimSuffix(out[len(out)-1], "\n")
			}

			continue
		}

		if line == "" {
			t.Fatalf("unexpected empty diff line in hunk:\n%s", diffText)
		}

		op := line[0]
		body := line[1:] + "\n"
		lastKind = op

		switch op {
		case ' ':
			if oldIdx >= len(oldLines) {
				t.Fatalf("context line past end of old file at idx=%d", oldIdx)
			}

			if strings.TrimSuffix(oldLines[oldIdx], "\n") != strings.TrimSuffix(body, "\n") {
				t.Fatalf("context mismatch at old line %d: got %q, want %q", oldIdx+1, body, oldLines[oldIdx])
			}

			out = append(out, body)
			oldIdx++
		case '-':
			if oldIdx >= len(oldLines) {
				t.Fatalf("delete line past end of old file at idx=%d", oldIdx)
			}

			if strings.TrimSuffix(oldLines[oldIdx], "\n") != strings.TrimSuffix(body, "\n") {
				t.Fatalf("delete mismatch at old line %d: got %q, want %q", oldIdx+1, body, oldLines[oldIdx])
			}

			oldIdx++
		case '+':
			out = append(out, body)
		default:
			t.Fatalf("unexpected diff op %q in line %q", op, line)
		}
	}

	for oldIdx < len(oldLines) {
		out = append(out, oldLines[oldIdx])
		oldIdx++
	}

	return strings.Join(out, "")
}

func splitLinesPreserveNL(s string) []string {
	if s == "" {
		return nil
	}

	parts := strings.SplitAfter(s, "\n")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}

	return parts
}

func parseHunkOldStart(t *testing.T, header string) int {
	t.Helper()

	fields := strings.Fields(header)
	if len(fields) < 3 || !strings.HasPrefix(fields[1], "-") {
		t.Fatalf("malformed hunk header %q", header)
	}

	oldRange := strings.TrimPrefix(fields[1], "-")
	startStr, _, _ := strings.Cut(oldRange, ",")

	start, err := strconv.Atoi(startStr)
	if err != nil {
		t.Fatalf("parse hunk old start from %q: %v", header, err)
	}

	return start
}

func TestDiffDirsOneSidedAndEmpty(t *testing.T) {
	t.Parallel()

	oldDir := t.TempDir()
	newDir := t.TempDir()

	largeRemoved := makeNumberedLines("old", 4096)
	largeAdded := makeNumberedLines("new", 4096)

	mustWriteFile(t, filepath.Join(oldDir, "empty-removed.txt"), "", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "removed-large.txt"), largeRemoved, 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "removed-nonl.txt"), "line1\nline2", 0o644)

	mustWriteFile(t, filepath.Join(newDir, "empty-added.txt"), "", 0o644)
	mustWriteFile(t, filepath.Join(newDir, "added-large.txt"), largeAdded, 0o644)
	mustWriteFile(t, filepath.Join(newDir, "added-nonl.txt"), "alpha\nbeta", 0o644)

	summary, diffText, err := fsx.DiffDirs(oldDir, newDir)
	if err != nil {
		t.Fatalf("DiffDirs() error = %v", err)
	}

	wantAdded := []string{"added-large.txt", "added-nonl.txt", "empty-added.txt"}
	if !slices.Equal(summary.Added, wantAdded) {
		t.Fatalf("Added = %v, want %v", summary.Added, wantAdded)
	}

	wantRemoved := []string{"empty-removed.txt", "removed-large.txt", "removed-nonl.txt"}
	if !slices.Equal(summary.Removed, wantRemoved) {
		t.Fatalf("Removed = %v, want %v", summary.Removed, wantRemoved)
	}

	for _, want := range []string{
		"@@ -0,0 +1,4096 @@",
		"+new-0000\n",
		"+new-4095\n",
		"@@ -1,4096 +0,0 @@",
		"-old-0000\n",
		"-old-4095\n",
		"+beta\n\\ No newline at end of file\n",
		"-line2\n\\ No newline at end of file\n",
	} {
		if !strings.Contains(diffText, want) {
			t.Fatalf("one-sided diff missing %q", want)
		}
	}
}

func TestDiffDirsPrefixSuffixAndMiddleEdits(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		oldText string
		newText string
	}{
		{
			name:    "common_prefix_and_suffix_single_edit",
			oldText: makeNumberedLines("keep", 50) + "before\n" + makeNumberedLines("tail", 50),
			newText: makeNumberedLines("keep", 50) + "after\n" + makeNumberedLines("tail", 50),
		},
		{
			name:    "pure_middle_insert",
			oldText: makeNumberedLines("head", 20) + makeNumberedLines("tail", 20),
			newText: makeNumberedLines("head", 20) + "ins1\nins2\nins3\n" + makeNumberedLines("tail", 20),
		},
		{
			name:    "pure_middle_delete",
			oldText: makeNumberedLines("head", 20) + "del1\ndel2\ndel3\n" + makeNumberedLines("tail", 20),
			newText: makeNumberedLines("head", 20) + makeNumberedLines("tail", 20),
		},
		{
			name:    "no_trailing_newline_edit",
			oldText: "a\nb\nc",
			newText: "a\nB\nc",
		},
		{
			name:    "asymmetric_shorter_to_longer",
			oldText: "x\n",
			newText: "a\nb\nx\nc\nd\ne\n",
		},
		{
			name:    "asymmetric_longer_to_shorter",
			oldText: "a\nb\nx\nc\nd\ne\n",
			newText: "x\n",
		},
		{
			name:    "interleaved_multi_edit_odd_delta",
			oldText: "a\nb\nc\nd\ne\nf\ng\nh\n",
			newText: "a\nX\nc\ne\nY\nZ\ng\nh\nW\n",
		},
		{
			name:    "interleaved_multi_edit_even_delta",
			oldText: "1\n2\n3\n4\n5\n6\n7\n8\n",
			newText: "1\nA\n3\n4\nB\n6\nC\n8\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			oldDir := t.TempDir()
			newDir := t.TempDir()

			mustWriteFile(t, filepath.Join(oldDir, "f.txt"), tc.oldText, 0o644)
			mustWriteFile(t, filepath.Join(newDir, "f.txt"), tc.newText, 0o644)

			summary, diffText, err := fsx.DiffDirs(oldDir, newDir)
			if err != nil {
				t.Fatalf("DiffDirs() error = %v", err)
			}

			if !slices.Equal(summary.Modified, []string{"f.txt"}) {
				t.Fatalf("Modified = %v, want [f.txt]", summary.Modified)
			}

			got := applySingleFileUnifiedDiff(t, tc.oldText, diffText)
			if got != tc.newText {
				t.Fatalf("reconstructed text mismatch:\ngot:\n%q\nwant:\n%q\ndiff:\n%s", got, tc.newText, diffText)
			}
		})
	}
}

func TestDiffDirsExceedsMaxMyersEditDist(t *testing.T) {
	t.Parallel()

	oldDir := t.TempDir()
	newDir := t.TempDir()

	// 2,500 old lines + 2,500 distinct new lines => edit distance 5,000 > 4,096.
	prefix := makeNumberedLines("shared-head", 10)
	suffix := makeNumberedLines("shared-tail", 10)
	oldText := prefix + makeNumberedLines("old-mid", 2500) + suffix
	newText := prefix + makeNumberedLines("new-mid", 2500) + suffix

	mustWriteFile(t, filepath.Join(oldDir, "big.txt"), oldText, 0o644)
	mustWriteFile(t, filepath.Join(newDir, "big.txt"), newText, 0o644)

	summary, diffText, err := fsx.DiffDirs(oldDir, newDir)
	if err != nil {
		t.Fatalf("DiffDirs() error = %v", err)
	}

	if !slices.Equal(summary.Modified, []string{"big.txt"}) {
		t.Fatalf("Modified = %v, want [big.txt]", summary.Modified)
	}

	got := applySingleFileUnifiedDiff(t, oldText, diffText)
	if got != newText {
		t.Fatal("applying fallback unified diff did not reconstruct newText")
	}
}

func TestDiffDirsSummaryParity(t *testing.T) {
	t.Parallel()

	oldDir := t.TempDir()
	newDir := t.TempDir()

	mustWriteFile(t, filepath.Join(oldDir, skillMarkdownName), "same\n", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "removed.txt"), "bye\n", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "mod.txt"), "v1\n", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "exec-mod.sh"), "#!/bin/sh\necho 1\n", 0o644)
	mustWriteFile(t, filepath.Join(oldDir, "demote.sh"), "#!/bin/sh\necho x\n", 0o755)
	mustWriteFile(t, filepath.Join(oldDir, "bin.dat"), "\x00\x01", 0o644)
	mustSymlink(t, "a.txt", filepath.Join(oldDir, "link"))

	mustWriteFile(t, filepath.Join(newDir, skillMarkdownName), "same\n", 0o644)
	mustWriteFile(t, filepath.Join(newDir, ".DS_Store"), "ignored", 0o600)
	mustWriteFile(t, filepath.Join(newDir, "added.txt"), "hi\n", 0o644)
	mustWriteFile(t, filepath.Join(newDir, "exec-add.sh"), "#!/bin/sh\necho new\n", 0o755)
	mustWriteFile(t, filepath.Join(newDir, "mod.txt"), "v2\n", 0o644)
	mustWriteFile(t, filepath.Join(newDir, "exec-mod.sh"), "#!/bin/sh\necho 2\n", 0o755)
	mustWriteFile(t, filepath.Join(newDir, "demote.sh"), "#!/bin/sh\necho x\n", 0o644)
	mustSymlink(t, "mod.txt", filepath.Join(newDir, "bin.dat"))
	mustSymlink(t, "b.txt", filepath.Join(newDir, "link"))

	wantSummary, _, err := fsx.DiffDirs(oldDir, newDir)
	if err != nil {
		t.Fatalf("DiffDirs() error = %v", err)
	}

	gotSummary, err := fsx.DiffDirsSummary(oldDir, newDir)
	if err != nil {
		t.Fatalf("DiffDirsSummary() error = %v", err)
	}

	if !slices.Equal(gotSummary.Added, wantSummary.Added) ||
		!slices.Equal(gotSummary.Removed, wantSummary.Removed) ||
		!slices.Equal(gotSummary.Modified, wantSummary.Modified) ||
		!slices.Equal(gotSummary.ExecAdded, wantSummary.ExecAdded) ||
		!slices.Equal(gotSummary.ExecModified, wantSummary.ExecModified) {
		t.Fatalf("DiffDirsSummary() = %+v, want %+v", gotSummary, wantSummary)
	}
}

func TestDiffDirsRandomizedRoundTrip(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewPCG(42, 99)) //nolint:gosec // deterministic PRNG for reproducible diff property test
	alphabet := []string{"a\n", "b\n", "c\n", "d\n", "e\n"}

	oldDir := t.TempDir()
	newDir := t.TempDir()

	for trial := range 100 {
		n := rng.IntN(40)
		m := rng.IntN(40)

		var oldBuf, newBuf strings.Builder
		for range n {
			oldBuf.WriteString(alphabet[rng.IntN(len(alphabet))])
		}

		for range m {
			newBuf.WriteString(alphabet[rng.IntN(len(alphabet))])
		}

		oldText := oldBuf.String()
		newText := newBuf.String()

		mustWriteFile(t, filepath.Join(oldDir, "f.txt"), oldText, 0o644)
		mustWriteFile(t, filepath.Join(newDir, "f.txt"), newText, 0o644)

		_, diffText, err := fsx.DiffDirs(oldDir, newDir)
		if err != nil {
			t.Fatalf("trial %d: DiffDirs() error = %v", trial, err)
		}

		got := applySingleFileUnifiedDiff(t, oldText, diffText)
		if got != newText {
			t.Fatalf("trial %d: reconstructed mismatch\nold=%q\nnew=%q\ngot=%q\ndiff:\n%s", trial, oldText, newText, got, diffText)
		}
	}
}

func mustWriteBenchFile(b *testing.B, path, content string) {
	b.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		b.Fatalf("write %s: %v", path, err)
	}
}

func BenchmarkDiffDirsOneSided4096(b *testing.B) {
	oldDir := b.TempDir()
	newDir := b.TempDir()

	content := makeNumberedLines("line", 4096)
	mustWriteBenchFile(b, filepath.Join(newDir, "added.txt"), content)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if _, _, err := fsx.DiffDirs(oldDir, newDir); err != nil {
			b.Fatalf("DiffDirs() error = %v", err)
		}
	}
}

func BenchmarkDiffDirsModified4096(b *testing.B) {
	oldDir := b.TempDir()
	newDir := b.TempDir()

	var oldBuf, newBuf strings.Builder

	for i := range 4096 {
		if i%64 == 0 {
			fmt.Fprintf(&oldBuf, "old-changed-%04d\n", i)
			fmt.Fprintf(&newBuf, "new-changed-%04d\n", i)
		} else {
			fmt.Fprintf(&oldBuf, "shared-line-%04d\n", i)
			fmt.Fprintf(&newBuf, "shared-line-%04d\n", i)
		}
	}

	mustWriteBenchFile(b, filepath.Join(oldDir, "mod.txt"), oldBuf.String())
	mustWriteBenchFile(b, filepath.Join(newDir, "mod.txt"), newBuf.String())

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if _, _, err := fsx.DiffDirs(oldDir, newDir); err != nil {
			b.Fatalf("DiffDirs() error = %v", err)
		}
	}
}

func BenchmarkDiffDirsSummary4096(b *testing.B) {
	oldDir := b.TempDir()
	newDir := b.TempDir()

	mustWriteBenchFile(b, filepath.Join(oldDir, "removed.txt"), makeNumberedLines("old", 4096))
	mustWriteBenchFile(b, filepath.Join(newDir, "added.txt"), makeNumberedLines("new", 4096))

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if _, err := fsx.DiffDirsSummary(oldDir, newDir); err != nil {
			b.Fatalf("DiffDirsSummary() error = %v", err)
		}
	}
}
