// Read-only skill directory comparison and git-style unified diff generation.
//
// DiffDirs reuses the same noise filtering, symlinked-root canonicalization,
// and 0644/0755 mode normalization as HashSkillDir. Line diffs use Myers O(ND)
// edit-script computation with a bounded edit-distance fallback so very large
// changes stay fast and bounded in memory.

package fsx

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// diffContextLines is the number of unchanged context lines emitted around
	// each unified diff hunk.
	diffContextLines = 3

	// maxMyersEditDist caps the Myers search depth so very large diffs fall
	// back to a full replace instead of spending excessive CPU time.
	maxMyersEditDist = 4096
)

// DiffSummary summarizes file and executable changes between two skill
// directories. All path slices contain sorted POSIX-normalized relative paths.
type DiffSummary struct {
	// Added lists paths present only in the new directory.
	Added []string
	// Removed lists paths present only in the old directory.
	Removed []string
	// Modified lists paths whose type, normalized mode, symlink target, or bytes changed.
	Modified []string
	// ExecAdded lists added regular files whose normalized mode is 0755.
	ExecAdded []string
	// ExecModified lists modified regular files whose new normalized mode is 0755
	// (demotions from 0755 to 0644 appear only in Modified).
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

// dirSnapshotEntry holds the normalized metadata and payload of one walked
// skill file or symlink for in-memory diffing.
type dirSnapshotEntry struct {
	relPath   string
	isSymlink bool
	mode      fs.FileMode
	data      []byte
	target    string
}

// DiffDirs compares oldDir and newDir read-only using the same noise filtering,
// symlinked-root canonicalization, and 0644/0755 mode normalization as
// HashSkillDir. Symlinks are compared by normalized target path without
// dereferencing, binary or non-UTF-8 files emit git-style binary notices, and
// text changes produce 3-line-context unified diffs.
func DiffDirs(oldDir, newDir string) (DiffSummary, string, error) {
	return diffDirs(oldDir, newDir, true)
}

// DiffDirsSummary compares oldDir and newDir read-only using the same noise
// filtering, symlinked-root canonicalization, and 0644/0755 mode normalization
// as DiffDirs, returning only the DiffSummary without formatting unified diffs.
func DiffDirsSummary(oldDir, newDir string) (DiffSummary, error) {
	summary, _, err := diffDirs(oldDir, newDir, false)
	return summary, err
}

// diffDirs implements directory comparison for both DiffDirs and
// DiffDirsSummary, skipping unified diff formatting when includeDiff is false.
func diffDirs(oldDir, newDir string, includeDiff bool) (DiffSummary, string, error) {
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
			// Flag newly added executable scripts for security review.
			if !newEntry.isSymlink && newEntry.mode == skillExecPerm {
				summary.ExecAdded = append(summary.ExecAdded, rel)
			}

			if includeDiff {
				writeAddedDiff(&out, rel, newEntry)
			}
		case inOld && !inNew:
			summary.Removed = append(summary.Removed, rel)

			if includeDiff {
				writeRemovedDiff(&out, rel, oldEntry)
			}
		case entriesDiffer(oldEntry, newEntry):
			summary.Modified = append(summary.Modified, rel)
			// Only track entries whose new state is executable; demotions to
			// 0644 do not introduce new executable risk.
			if !newEntry.isSymlink && newEntry.mode == skillExecPerm {
				summary.ExecModified = append(summary.ExecModified, rel)
			}

			if includeDiff {
				writeModifiedDiff(&out, rel, oldEntry, newEntry)
			}
		}
	}

	return summary, out.String(), nil
}

// snapshotDir reads all non-noise entries of dir into an in-memory map keyed by
// POSIX relative path.
func snapshotDir(dir string) (map[string]dirSnapshotEntry, error) {
	entries, err := collectSkillEntries(dir)
	if err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open root %s: %w", dir, err)
	}

	defer func() { _ = root.Close() }()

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

		data, err := readRegularSnapshotFile(root, e.relPath)
		if err != nil {
			return nil, err
		}

		snap[e.relPath] = dirSnapshotEntry{
			relPath: e.relPath,
			mode:    e.mode,
			data:    data,
		}
	}

	return snap, nil
}

// readRegularSnapshotFile opens relPath confined to root (preventing symlink
// escape races between walk and read), verifies the opened descriptor is a
// regular file via f.Stat(), and reads its contents.
func readRegularSnapshotFile(root *os.Root, relPath string) ([]byte, error) {
	f, err := root.Open(filepath.FromSlash(relPath))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", relPath, err)
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", relPath, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", relPath, ErrNotRegularFile)
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relPath, err)
	}

	return data, nil
}

// mergeSortedKeys returns the sorted union of keys from a and b.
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

// entriesDiffer reports whether two snapshots of the same path differ in entry
// type, symlink target, normalized mode, or file bytes.
func entriesDiffer(a, b dirSnapshotEntry) bool {
	if a.isSymlink != b.isSymlink {
		return true
	}

	if a.isSymlink {
		return a.target != b.target
	}

	return a.mode != b.mode || !bytes.Equal(a.data, b.data)
}

// writeAddedDiff emits a git-style unified diff block for a newly added entry,
// using git tree modes (120000 for symlinks, 100644/100755 for regular files).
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

// writeRemovedDiff emits a git-style unified diff block for a deleted entry.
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

// writeModifiedDiff emits a git-style unified diff block for a changed entry,
// handling type transitions, mode-only changes, binary payloads, and text diffs.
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

// isBinaryData treats payloads containing NUL bytes or invalid UTF-8 as binary
// so terminal/JSON diff output is never corrupted by raw binary blobs.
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

// editOp is the unified-diff line prefix for an edit script operation.
type editOp byte

const (
	opEqual  editOp = ' '
	opDelete editOp = '-'
	opInsert editOp = '+'
)

// diffLine pairs an edit operation with its raw line text.
type diffLine struct {
	op   editOp
	text string
}

// diffHunk represents a contiguous unified diff hunk with 1-based line ranges.
type diffHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	lines    []diffLine
}

// writeUnifiedLines computes an edit script between oldLines and newLines and
// writes standard unified diff hunks to b.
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

// middleSnake records the start (x, y) and end (u, v) coordinates of a
// diagonal snake found by Myers' bidirectional linear-space search.
type middleSnake struct {
	x int
	y int
	u int
	v int
}

// myersDiff computes a shortest edit script between a and b using Myers'
// linear-space divide-and-conquer algorithm, falling back to
// fallbackFullReplace if the edit distance exceeds maxMyersEditDist.
func myersDiff(a, b []string) []diffLine {
	if len(a) == 0 || len(b) == 0 {
		return fallbackFullReplace(a, b)
	}

	prefix := commonPrefixLen(a, b)
	midA := a[prefix:]
	midB := b[prefix:]

	suffix := commonSuffixLen(midA, midB)
	suffixLines := midA[len(midA)-suffix:]
	midA = midA[:len(midA)-suffix]
	midB = midB[:len(midB)-suffix]

	ops := make([]diffLine, 0, prefix+len(midA)+len(midB)+suffix)
	for _, line := range a[:prefix] {
		ops = append(ops, diffLine{op: opEqual, text: line})
	}

	if len(midA) == 0 || len(midB) == 0 {
		appendFullReplace(&ops, midA, midB)
	} else {
		maxD := (min(len(midA)+len(midB), maxMyersEditDist) + 1) / 2
		vf := make([]int, 2*maxD+3)
		vb := make([]int, 2*maxD+3)
		myersAppend(&ops, midA, midB, vf, vb)
	}

	for _, line := range suffixLines {
		ops = append(ops, diffLine{op: opEqual, text: line})
	}

	return ops
}

// commonPrefixLen returns the number of leading lines equal in both a and b.
func commonPrefixLen(a, b []string) int {
	limit := min(len(a), len(b))
	i := 0

	for i < limit && a[i] == b[i] {
		i++
	}

	return i
}

// commonSuffixLen returns the number of trailing lines equal in both a and b.
func commonSuffixLen(a, b []string) int {
	limit := min(len(a), len(b))
	i := 0

	for i < limit && a[len(a)-1-i] == b[len(b)-1-i] {
		i++
	}

	return i
}

// myersAppend recursively appends the shortest edit script for a and b to ops
// using Myers' linear-space middle-snake decomposition and reusable vf/vb
// diagonal buffers.
func myersAppend(ops *[]diffLine, a, b []string, vf, vb []int) {
	prefix := commonPrefixLen(a, b)
	for _, line := range a[:prefix] {
		*ops = append(*ops, diffLine{op: opEqual, text: line})
	}

	a = a[prefix:]
	b = b[prefix:]

	suffix := commonSuffixLen(a, b)
	suffixLines := a[len(a)-suffix:]
	a = a[:len(a)-suffix]
	b = b[:len(b)-suffix]

	if len(a) == 0 || len(b) == 0 {
		appendFullReplace(ops, a, b)
	} else if s, ok := findMiddleSnake(a, b, maxMyersEditDist, vf, vb); ok {
		myersAppend(ops, a[:s.x], b[:s.y], vf, vb)

		for _, line := range a[s.x:s.u] {
			*ops = append(*ops, diffLine{op: opEqual, text: line})
		}

		myersAppend(ops, a[s.u:], b[s.v:], vf, vb)
	} else {
		appendFullReplace(ops, a, b)
	}

	for _, line := range suffixLines {
		*ops = append(*ops, diffLine{op: opEqual, text: line})
	}
}

// findMiddleSnake runs Myers' bidirectional search up to maxEditDist total
// edits and returns the overlapping middle snake when found.
func findMiddleSnake(a, b []string, maxEditDist int, vf, vb []int) (middleSnake, bool) {
	n := len(a)
	m := len(b)
	delta := n - m
	odd := delta&1 != 0
	maxD := (min(n+m, maxEditDist) + 1) / 2
	offset := maxD + 1

	for d := range maxD + 1 {
		if s, ok := myersForwardStep(a, b, d, delta, odd, offset, vf, vb); ok {
			return s, true
		}

		if !odd && 2*d > maxEditDist {
			break
		}

		if s, ok := myersReverseStep(a, b, d, delta, odd, offset, vf, vb); ok {
			return s, true
		}
	}

	return middleSnake{}, false
}

// myersForwardStep advances the forward search frontier by one edit distance d
// and checks for overlap with the reverse frontier when delta is odd.
func myersForwardStep(a, b []string, d, delta int, odd bool, offset int, vf, vb []int) (middleSnake, bool) {
	n := len(a)
	m := len(b)

	// Iterate from d down to -d so equal-cost ties prefer deletes before inserts.
	for k := d; k >= -d; k -= 2 {
		x, ok := pickForwardX(vf, offset, k, d, n, m)
		if !ok {
			vf[offset+k] = -1
			continue
		}

		snakeX := x
		y := x - k
		snakeY := y

		for x < n && y < m && a[x] == b[y] {
			x++
			y++
		}

		vf[offset+k] = x

		if odd {
			r := k - delta
			if r >= -(d-1) && r <= d-1 && x >= vb[offset+r] {
				return middleSnake{x: snakeX, y: snakeY, u: x, v: y}, true
			}
		}
	}

	return middleSnake{}, false
}

// pickForwardX chooses the furthest-reaching in-bounds x coordinate on
// diagonal k at forward edit distance d.
func pickForwardX(vf []int, offset, k, d, n, m int) (int, bool) {
	if d == 0 {
		return 0, true
	}

	downOK := k != d && vf[offset+k+1] >= 0 && vf[offset+k+1]-k <= m
	rightOK := k != -d && vf[offset+k-1] >= 0 && vf[offset+k-1]+1 <= n

	switch {
	case downOK && rightOK:
		if vf[offset+k-1] < vf[offset+k+1] {
			return vf[offset+k+1], true
		}

		return vf[offset+k-1] + 1, true
	case downOK:
		return vf[offset+k+1], true
	case rightOK:
		return vf[offset+k-1] + 1, true
	default:
		return -1, false
	}
}

// myersReverseStep advances the reverse search frontier by one edit distance d
// and checks for overlap with the forward frontier when delta is even.
func myersReverseStep(a, b []string, d, delta int, odd bool, offset int, vf, vb []int) (middleSnake, bool) {
	n := len(a)

	// Iterate from d down to -d so equal-cost ties prefer deletes before inserts.
	for r := d; r >= -d; r -= 2 {
		k := r + delta

		x, ok := pickReverseX(vb, offset, r, k, d, n)
		if !ok {
			vb[offset+r] = n + 1
			continue
		}

		y := x - k
		snakeU := x
		snakeV := y

		for x > 0 && y > 0 && a[x-1] == b[y-1] {
			x--
			y--
		}

		vb[offset+r] = x

		if !odd && k >= -d && k <= d && vf[offset+k] >= x {
			return middleSnake{x: x, y: y, u: snakeU, v: snakeV}, true
		}
	}

	return middleSnake{}, false
}

// pickReverseX chooses the furthest-reaching (minimum) in-bounds x coordinate
// on reverse diagonal r (forward diagonal k) at reverse edit distance d.
func pickReverseX(vb []int, offset, r, k, d, n int) (int, bool) {
	if d == 0 {
		return n, true
	}

	upOK := r != -d && vb[offset+r-1] <= n && vb[offset+r-1]-k >= 0
	leftOK := r != d && vb[offset+r+1] <= n && vb[offset+r+1]-1 >= 0

	switch {
	case upOK && leftOK:
		if vb[offset+r-1] < vb[offset+r+1] {
			return vb[offset+r-1], true
		}

		return vb[offset+r+1] - 1, true
	case upOK:
		return vb[offset+r-1], true
	case leftOK:
		return vb[offset+r+1] - 1, true
	default:
		return n + 1, false
	}
}

// fallbackFullReplace produces a valid delete-all then insert-all edit script
// for one-sided diffs or when Myers' search exceeds maxMyersEditDist.
func fallbackFullReplace(a, b []string) []diffLine {
	ops := make([]diffLine, 0, len(a)+len(b))
	appendFullReplace(&ops, a, b)

	return ops
}

// appendFullReplace appends delete-all then insert-all operations for a and b.
func appendFullReplace(ops *[]diffLine, a, b []string) {
	for _, line := range a {
		*ops = append(*ops, diffLine{op: opDelete, text: line})
	}

	for _, line := range b {
		*ops = append(*ops, diffLine{op: opInsert, text: line})
	}
}

// buildHunks groups non-equal operations into merged unified diff hunks with
// up to context unchanged lines on either side.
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

// makeHunk constructs a diffHunk for ops[start:end] using unified-diff start
// line conventions (decrementing start by 1 when count == 0, yielding 0 for an
// empty side).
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
