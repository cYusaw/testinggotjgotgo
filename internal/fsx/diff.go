package fsx

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	diffContextLines = 3
	maxMyersEditDist = 4096
)

// DiffSummary summarizes file and executable changes between two skill
// directories.
type DiffSummary struct {
	Added        []string
	Removed      []string
	Modified     []string
	ExecAdded    []string
	ExecModified []string
}

// TotalChanged returns the total count of added, removed, and modified entries.
func (s DiffSummary) TotalChanged() int {
	return len(s.Added) + len(s.Removed) + len(s.Modified)
}

// HasChanges reports whether any entry was added, removed, or modified.
func (s DiffSummary) HasChanges() bool {
	return s.TotalChanged() > 0
}

// HasExecChanges reports whether any executable (0755) file was added or modified.
func (s DiffSummary) HasExecChanges() bool {
	return len(s.ExecAdded) > 0 || len(s.ExecModified) > 0
}

// ExecChanged returns a sorted defensive slice of all added or modified
// executable (0755) file paths.
func (s DiffSummary) ExecChanged() []string {
	out := make([]string, 0, len(s.ExecAdded)+len(s.ExecModified))
	out = append(out, s.ExecAdded...)
	out = append(out, s.ExecModified...)
	slices.Sort(out)

	return out
}

type dirSnapshotEntry struct {
	relPath   string
	isSymlink bool
	mode      fs.FileMode
	data      []byte
	target    string
}

// DiffDirs compares oldDir and newDir read-only (ignoring noise entries) and
// returns a structured DiffSummary along with a unified diff string.
func DiffDirs(oldDir, newDir string) (DiffSummary, string, error) {
	oldSnap, err := snapshotDir(oldDir)
	if err != nil {
		return DiffSummary{}, "", fmt.Errorf("snapshot old dir %s: %w", oldDir, err)
	}

	newSnap, err := snapshotDir(newDir)
	if err != nil {
		return DiffSummary{}, "", fmt.Errorf("snapshot new dir %s: %w", newDir, err)
	}

	allPaths := mergeSortedKeys(oldSnap, newSnap)
	summary := DiffSummary{
		Added:        []string{},
		Removed:      []string{},
		Modified:     []string{},
		ExecAdded:    []string{},
		ExecModified: []string{},
	}

	var out strings.Builder

	for _, rel := range allPaths {
		oldEntry, inOld := oldSnap[rel]
		newEntry, inNew := newSnap[rel]

		switch {
		case !inOld && inNew:
			summary.Added = append(summary.Added, rel)
			if !newEntry.isSymlink && newEntry.mode == skillExecPerm {
				summary.ExecAdded = append(summary.ExecAdded, rel)
			}

			writeAddedDiff(&out, rel, newEntry)
		case inOld && !inNew:
			summary.Removed = append(summary.Removed, rel)
			writeRemovedDiff(&out, rel, oldEntry)
		case entriesDiffer(oldEntry, newEntry):
			summary.Modified = append(summary.Modified, rel)
			if !newEntry.isSymlink && newEntry.mode == skillExecPerm {
				summary.ExecModified = append(summary.ExecModified, rel)
			}

			writeModifiedDiff(&out, rel, oldEntry, newEntry)
		}
	}

	return summary, out.String(), nil
}

func snapshotDir(dir string) (map[string]dirSnapshotEntry, error) {
	entries, err := collectSkillEntries(dir)
	if err != nil {
		return nil, err
	}

	snap := make(map[string]dirSnapshotEntry, len(entries))

	for _, e := range entries {
		if e.isSymlink {
			target, err := os.Readlink(e.fullPath)
			if err != nil {
				return nil, fmt.Errorf("readlink %s: %w", e.relPath, err)
			}

			snap[e.relPath] = dirSnapshotEntry{
				relPath:   e.relPath,
				isSymlink: true,
				target:    filepath.ToSlash(filepath.Clean(target)),
			}

			continue
		}

		data, err := os.ReadFile(e.fullPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", e.relPath, err)
		}

		snap[e.relPath] = dirSnapshotEntry{
			relPath: e.relPath,
			mode:    e.mode,
			data:    data,
		}
	}

	return snap, nil
}

func mergeSortedKeys(a, b map[string]dirSnapshotEntry) []string {
	merged := make(map[string]struct{}, len(a)+len(b))
	for k := range maps.Keys(a) {
		merged[k] = struct{}{}
	}

	for k := range maps.Keys(b) {
		merged[k] = struct{}{}
	}

	return slices.Sorted(maps.Keys(merged))
}

func entriesDiffer(a, b dirSnapshotEntry) bool {
	if a.isSymlink != b.isSymlink {
		return true
	}

	if a.isSymlink {
		return a.target != b.target
	}

	return a.mode != b.mode || !bytes.Equal(a.data, b.data)
}

func writeAddedDiff(b *strings.Builder, rel string, entry dirSnapshotEntry) {
	fmt.Fprintf(b, "diff --git a/%s b/%s\n", rel, rel)

	if entry.isSymlink {
		b.WriteString("new file mode 120000\n")
		fmt.Fprintf(b, "--- /dev/null\n+++ b/%s\n@@ -0,0 +1,1 @@\n+%s\n\\ No newline at end of file\n", rel, entry.target)

		return
	}

	fmt.Fprintf(b, "new file mode 10%04o\n", entry.mode)

	if isBinaryData(entry.data) {
		fmt.Fprintf(b, "Binary files /dev/null and b/%s differ\n", rel)
		return
	}

	writeUnifiedLines(b, "/dev/null", "b/"+rel, []string{}, splitDiffLines(entry.data))
}

func writeRemovedDiff(b *strings.Builder, rel string, entry dirSnapshotEntry) {
	fmt.Fprintf(b, "diff --git a/%s b/%s\n", rel, rel)

	if entry.isSymlink {
		b.WriteString("deleted file mode 120000\n")
		fmt.Fprintf(b, "--- a/%s\n+++ /dev/null\n@@ -1,1 +0,0 @@\n-%s\n\\ No newline at end of file\n", rel, entry.target)

		return
	}

	fmt.Fprintf(b, "deleted file mode 10%04o\n", entry.mode)

	if isBinaryData(entry.data) {
		fmt.Fprintf(b, "Binary files a/%s and /dev/null differ\n", rel)
		return
	}

	writeUnifiedLines(b, "a/"+rel, "/dev/null", splitDiffLines(entry.data), []string{})
}

func writeModifiedDiff(b *strings.Builder, rel string, oldEntry, newEntry dirSnapshotEntry) {
	// Type transitions (symlink <-> regular file) emit separate deleted/new blocks
	// with explicit mode headers and binary-safety checks.
	if oldEntry.isSymlink != newEntry.isSymlink {
		writeRemovedDiff(b, rel, oldEntry)
		writeAddedDiff(b, rel, newEntry)

		return
	}

	fmt.Fprintf(b, "diff --git a/%s b/%s\n", rel, rel)

	if oldEntry.isSymlink {
		writeUnifiedLines(b, "a/"+rel, "b/"+rel, []string{oldEntry.target}, []string{newEntry.target})
		return
	}

	if oldEntry.mode != newEntry.mode {
		fmt.Fprintf(b, "old mode 10%04o\nnew mode 10%04o\n", oldEntry.mode, newEntry.mode)
	}

	if bytes.Equal(oldEntry.data, newEntry.data) {
		return
	}

	if isBinaryData(oldEntry.data) || isBinaryData(newEntry.data) {
		fmt.Fprintf(b, "Binary files a/%s and b/%s differ\n", rel, rel)
		return
	}

	writeUnifiedLines(b, "a/"+rel, "b/"+rel, splitDiffLines(oldEntry.data), splitDiffLines(newEntry.data))
}

func isBinaryData(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}

	return !utf8.Valid(data)
}

// splitDiffLines splits text into lines retaining each line's trailing '\n'
// so trailing-newline-only differences produce real diff hunks.
func splitDiffLines(data []byte) []string {
	if len(data) == 0 {
		return []string{}
	}

	raw := string(data)
	parts := strings.SplitAfter(raw, "\n")

	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}

	return parts
}

type editOp byte

const (
	opEqual  editOp = ' '
	opDelete editOp = '-'
	opInsert editOp = '+'
)

type diffLine struct {
	op   editOp
	text string
}

type diffHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	lines    []diffLine
}

func writeUnifiedLines(b *strings.Builder, oldLabel, newLabel string, oldLines, newLines []string) {
	ops := myersDiff(oldLines, newLines)
	hunks := buildHunks(ops, diffContextLines)

	if len(hunks) == 0 {
		return
	}

	fmt.Fprintf(b, "--- %s\n+++ %s\n", oldLabel, newLabel)

	for _, h := range hunks {
		fmt.Fprintf(b, "@@ -%d,%d +%d,%d @@\n", h.oldStart, h.oldCount, h.newStart, h.newCount)

		for _, line := range h.lines {
			b.WriteByte(byte(line.op))

			if trimmed, hasNL := strings.CutSuffix(line.text, "\n"); hasNL {
				b.WriteString(trimmed)
				b.WriteByte('\n')
			} else {
				b.WriteString(line.text)
				b.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
}

func myersDiff(a, b []string) []diffLine {
	if len(a) == 0 && len(b) == 0 {
		return []diffLine{}
	}

	maxD := min(len(a)+len(b), maxMyersEditDist)
	offset := maxD
	v := make([]int, 2*maxD+1)
	trace := make([][]int, 0, min(maxD+1, 64))

	for d := range maxD + 1 {
		trace = append(trace, slices.Clone(v))
		if myersAdvanceDiagonal(v, a, b, d, offset) {
			return backtrackMyers(trace, a, b, offset)
		}
	}

	return fallbackFullReplace(a, b)
}

func myersAdvanceDiagonal(v []int, a, b []string, d, offset int) bool {
	n := len(a)
	m := len(b)

	for k := -d; k <= d; k += 2 {
		var x int

		if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
			x = v[offset+k+1]
		} else {
			x = v[offset+k-1] + 1
		}

		y := x - k
		for x < n && y < m && a[x] == b[y] {
			x++
			y++
		}

		v[offset+k] = x

		if x >= n && y >= m {
			return true
		}
	}

	return false
}

func fallbackFullReplace(a, b []string) []diffLine {
	ops := make([]diffLine, 0, len(a)+len(b))
	for _, line := range a {
		ops = append(ops, diffLine{op: opDelete, text: line})
	}

	for _, line := range b {
		ops = append(ops, diffLine{op: opInsert, text: line})
	}

	return ops
}

func backtrackMyers(trace [][]int, a, b []string, offset int) []diffLine {
	x := len(a)
	y := len(b)
	rev := make([]diffLine, 0, x+y)

	for d := len(trace) - 1; d > 0; d-- {
		v := trace[d]
		k := x - y

		var prevK int
		if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}

		prevX := v[offset+prevK]
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			rev = append(rev, diffLine{op: opEqual, text: a[x-1]})
			x--
			y--
		}

		if x == prevX {
			rev = append(rev, diffLine{op: opInsert, text: b[y-1]})
			y--
		} else {
			rev = append(rev, diffLine{op: opDelete, text: a[x-1]})
			x--
		}
	}

	for x > 0 && y > 0 {
		rev = append(rev, diffLine{op: opEqual, text: a[x-1]})
		x--
		y--
	}

	slices.Reverse(rev)

	return rev
}

func buildHunks(ops []diffLine, context int) []diffHunk {
	changeIndices := []int{}

	for i, op := range ops {
		if op.op != opEqual {
			changeIndices = append(changeIndices, i)
		}
	}

	if len(changeIndices) == 0 {
		return []diffHunk{}
	}

	// Precompute 1-based old/new line numbers at each op index.
	oldPos := make([]int, len(ops)+1)
	newPos := make([]int, len(ops)+1)
	oldLine, newLine := 1, 1

	for i, op := range ops {
		oldPos[i] = oldLine
		newPos[i] = newLine

		if op.op != opInsert {
			oldLine++
		}

		if op.op != opDelete {
			newLine++
		}
	}

	oldPos[len(ops)] = oldLine
	newPos[len(ops)] = newLine

	hunks := []diffHunk{}
	start := max(0, changeIndices[0]-context)
	end := min(len(ops), changeIndices[0]+context+1)

	for _, idx := range changeIndices[1:] {
		nextStart := max(0, idx-context)
		nextEnd := min(len(ops), idx+context+1)

		if nextStart <= end {
			end = max(end, nextEnd)
			continue
		}

		hunks = append(hunks, makeHunk(ops, oldPos, newPos, start, end))
		start = nextStart
		end = nextEnd
	}

	hunks = append(hunks, makeHunk(ops, oldPos, newPos, start, end))

	return hunks
}

func makeHunk(ops []diffLine, oldPos, newPos []int, start, end int) diffHunk {
	oldCount := 0
	newCount := 0

	for _, op := range ops[start:end] {
		if op.op != opInsert {
			oldCount++
		}

		if op.op != opDelete {
			newCount++
		}
	}

	oldStart := oldPos[start]
	if oldCount == 0 {
		oldStart--
	}

	newStart := newPos[start]
	if newCount == 0 {
		newStart--
	}

	return diffHunk{
		oldStart: oldStart,
		oldCount: oldCount,
		newStart: newStart,
		newCount: newCount,
		lines:    slices.Clone(ops[start:end]),
	}
}
