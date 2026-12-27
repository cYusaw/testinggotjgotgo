// File hygiene.go implements Git ignore hygiene management for ars-managed
// symlinks across .git/info/exclude, .gitignore, nested monorepo manifests,
// linked worktrees, and read-only staleness detection.

package project

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	gitignoreFilename = ".gitignore"
	worktreeHintText  = "git info/exclude is shared across linked worktrees; " +
		"run 'ars config --project set ignoreMode gitignore' for per-worktree isolation"
)

// ErrCorruptIgnoreBlock indicates that an ignore file contains an unclosed
// ars managed block marker, so ars refuses to modify it to avoid deleting
// surrounding user rules.
var ErrCorruptIgnoreBlock = errors.New("unclosed ars managed block")

var gitignoreSegmentEscaper = strings.NewReplacer(
	`\`, `\\`,
	`*`, `\*`,
	`?`, `\?`,
	`[`, `\[`,
	`]`, `\]`,
)

// HygieneResult describes the ignore-file updates performed (or planned under
// dry-run) and any linked-worktree warning.
type HygieneResult struct {
	Actions             []SymlinkAction
	WorktreeWarning     string
	InGit               bool
	ExcludeSkippedNoGit bool
}

// hygienePlan holds the computed target file paths and desired block contents
// for a single Git hygiene evaluation.
type hygienePlan struct {
	effectiveMode    string
	relRoot          string
	excludeBaseDir   string
	excludePath      string
	gitignoreBaseDir string
	gitignorePath    string
	inGit            bool
	isLinkedWorktree bool
	excludeEntries   []string
	gitignoreEntries []string
	writeExclude     bool
	writeGitignore   bool
}

// buildHygienePlanFn is an unexported hook overridden in package tests to
// verify that activation computes Git hygiene plans at most once.
var buildHygienePlanFn = buildHygienePlan

// RefreshGitHygiene updates the active ignore file for effectiveMode and
// removes ars's scoped delimited block from any inactive ignore file without
// modifying surrounding user content.
func RefreshGitHygiene(
	ctx context.Context,
	projectRoot string,
	targets, activeSkills []string,
	effectiveMode string,
	dryRun bool,
) (HygieneResult, error) {
	plan, err := buildHygienePlanFn(
		ctx,
		projectRoot,
		targets,
		activeSkills,
		effectiveMode,
	)
	if err != nil {
		return HygieneResult{}, err
	}

	return applyHygienePlan(plan, dryRun)
}

// validateHygienePlan performs a dry-run evaluation of plan to verify ignore
// files are regular, readable, and free of corrupt managed blocks.
func validateHygienePlan(plan hygienePlan) (HygieneResult, error) {
	return applyHygienePlan(plan, true)
}

// applyHygienePlan applies a precomputed hygienePlan to disk (or computes the
// planned HygieneResult when dryRun is true) without re-running git commands.
func applyHygienePlan(plan hygienePlan, dryRun bool) (HygieneResult, error) {
	res := HygieneResult{
		Actions:             []SymlinkAction{},
		InGit:               plan.inGit,
		ExcludeSkippedNoGit: plan.effectiveMode == schema.IgnoreModeExclude && !plan.inGit,
	}

	warnLinkedWorktree := plan.writeExclude && plan.inGit && plan.isLinkedWorktree
	if warnLinkedWorktree {
		res.WorktreeWarning = worktreeHintText
	}

	if plan.inGit && plan.excludePath != "" {
		action, err := applyIgnoreBlock(
			plan.excludeBaseDir,
			plan.excludePath,
			plan.relRoot,
			plan.excludeEntries,
			plan.writeExclude,
			dryRun,
		)
		if err != nil {
			return HygieneResult{}, err
		}

		if action != nil {
			res.Actions = append(res.Actions, *action)
		}
	}

	action, err := applyIgnoreBlock(
		plan.gitignoreBaseDir,
		plan.gitignorePath,
		plan.relRoot,
		plan.gitignoreEntries,
		plan.writeGitignore,
		dryRun,
	)
	if err != nil {
		return HygieneResult{}, err
	}

	if action != nil {
		res.Actions = append(res.Actions, *action)
	}

	return res, nil
}

// IsGitHygieneStale performs a read-only check comparing on-disk ignore files
// against the expected managed blocks for effectiveMode without writing to
// disk.
func IsGitHygieneStale(
	ctx context.Context,
	projectRoot string,
	m *schema.Manifest,
	activeSkills []string,
	effectiveMode string,
) (bool, string, error) {
	var targets []string
	if m != nil {
		targets = m.Targets
	}

	plan, err := buildHygienePlan(
		ctx,
		projectRoot,
		targets,
		activeSkills,
		effectiveMode,
	)
	if err != nil {
		return false, "", err
	}

	if plan.inGit && plan.excludePath != "" {
		stale, reason, err := checkIgnoreFileStale(
			plan.excludeBaseDir,
			plan.excludePath,
			plan.relRoot,
			plan.excludeEntries,
			plan.writeExclude,
		)
		if err != nil || stale {
			return stale, reason, err
		}
	}

	return checkIgnoreFileStale(
		plan.gitignoreBaseDir,
		plan.gitignorePath,
		plan.relRoot,
		plan.gitignoreEntries,
		plan.writeGitignore,
	)
}

// buildHygienePlan computes the ignore file paths, relative manifest root, and
// desired per-skill ignore entries for effectiveMode.
func buildHygienePlan(
	ctx context.Context,
	projectRoot string,
	targets, activeSkills []string,
	effectiveMode string,
) (hygienePlan, error) {
	excludeInfo, err := gitx.ResolveExcludeInfo(ctx, projectRoot)
	if err != nil {
		return hygienePlan{}, fmt.Errorf("inspect git exclude info: %w", err)
	}

	relRoot := "."
	repoRoot := ""

	if excludeInfo.InGit && excludeInfo.RepoRoot != "" {
		repoRoot = excludeInfo.RepoRoot
		relRoot = computeRelRoot(projectRoot, repoRoot)
	}

	excludeBaseDir := resolveExcludeBaseDir(repoRoot, excludeInfo.ExcludePath)

	plan := hygienePlan{
		effectiveMode:    effectiveMode,
		relRoot:          relRoot,
		excludeBaseDir:   excludeBaseDir,
		excludePath:      excludeInfo.ExcludePath,
		gitignoreBaseDir: filepath.Clean(projectRoot),
		gitignorePath:    filepath.Join(projectRoot, gitignoreFilename),
		inGit:            excludeInfo.InGit,
		isLinkedWorktree: excludeInfo.IsLinkedWorktree,
	}

	switch effectiveMode {
	case schema.IgnoreModeExclude:
		plan.writeExclude = excludeInfo.InGit
		if excludeInfo.InGit {
			plan.excludeEntries = buildIgnoreEntries(targets, activeSkills, relRoot)
		}
	case schema.IgnoreModeGitignore:
		plan.writeGitignore = true
		plan.gitignoreEntries = buildIgnoreEntries(targets, activeSkills, ".")
	case schema.IgnoreModeNone:
		// Both inactive; cleanup only.
	default:
		return hygienePlan{}, fmt.Errorf("unsupported ignoreMode %q", effectiveMode)
	}

	return plan, nil
}

// resolveExcludeBaseDir returns the trusted directory anchor for validating
// every component leading to excludePath (<commonDir>/info/exclude). For normal
// repositories it anchors at repoRoot so .git, info, and exclude are all
// checked; for linked worktrees whose commonDir lies outside the worktree, it
// anchors at commonDir (gitx.ExcludeInfo already validated .git, gitDir, and
// commonDir).
func resolveExcludeBaseDir(repoRoot, excludePath string) string {
	if excludePath == "" {
		return ""
	}

	commonDir := filepath.Dir(filepath.Dir(filepath.Clean(excludePath)))
	if repoRoot == "" {
		return commonDir
	}

	canonRepo, err := CanonicalRoot(repoRoot)
	if err != nil {
		canonRepo = filepath.Clean(repoRoot)
	}

	rel, relErr := filepath.Rel(canonRepo, commonDir)
	if relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return canonRepo
	}

	return commonDir
}

// computeRelRoot returns the POSIX path of projectRoot relative to repoRoot, or
// "." when they are the same directory or relative resolution fails.
func computeRelRoot(projectRoot, repoRoot string) string {
	canonProject, err := CanonicalRoot(projectRoot)
	if err != nil {
		canonProject = filepath.Clean(projectRoot)
	}

	canonRepo, err := CanonicalRoot(repoRoot)
	if err != nil {
		canonRepo = filepath.Clean(repoRoot)
	}

	rel, err := filepath.Rel(canonRepo, canonProject)

	isRootOrOutside := err != nil || rel == "" || rel == "." || strings.HasPrefix(rel, "..")
	if isRootOrOutside {
		return "."
	}

	return filepath.ToSlash(rel)
}

// buildIgnoreEntries produces sorted, deduplicated per-skill ignore patterns
// prefixed by relPrefix (when not ".") so committed project-owned skills in
// target directories remain tracked.
func buildIgnoreEntries(targets, activeSkills []string, relPrefix string) []string {
	sortedTargets := sortedUniqueStrings(targets)
	sortedSkills := sortedUniqueStrings(activeSkills)

	if len(sortedTargets) == 0 || len(sortedSkills) == 0 {
		return nil
	}

	entries := make([]string, 0, len(sortedTargets)*len(sortedSkills))

	escapedPrefix := ""
	if relPrefix != "" && relPrefix != "." {
		escapedPrefix = gitignoreSegmentEscaper.Replace(relPrefix)
	}

	for _, target := range sortedTargets {
		for _, skill := range sortedSkills {
			if escapedPrefix != "" {
				entries = append(entries, "/"+escapedPrefix+"/"+target+"/"+skill)
			} else {
				entries = append(entries, "/"+target+"/"+skill)
			}
		}
	}

	return sortedUniqueStrings(entries)
}

// applyIgnoreBlock upserts or removes the ars managed block in path and
// returns an action describing the change when the file content differs.
func applyIgnoreBlock(
	baseDir, path, relRoot string,
	entries []string,
	active bool,
	dryRun bool,
) (*SymlinkAction, error) {
	existing, exists, err := readIgnoreFileNoFollow(baseDir, path)
	if err != nil {
		return nil, err
	}

	var (
		updated string
		changed bool
	)

	if active && len(entries) > 0 {
		updated, changed, err = upsertManagedBlock(existing, relRoot, entries)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	} else {
		if !exists {
			return nil, nil
		}

		updated, changed, err = removeManagedBlock(existing, relRoot)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}

	if !changed {
		return nil, nil
	}

	if !dryRun {
		if err := mkdirAllNoFollow(baseDir, filepath.Dir(path), 0o750); err != nil {
			return nil, fmt.Errorf("create parent directory for %s: %w", path, err)
		}

		if err := validateIgnorePathNoFollow(baseDir, path); err != nil {
			return nil, err
		}

		if err := fsx.WriteFileAtomic(
			path,
			[]byte(updated),
			0o644,
			true,
		); err != nil {
			return nil, fmt.Errorf("write %s: %w", path, err)
		}
	}

	kind := "hygiene-update"
	detail := "updated " + path

	if !active || len(entries) == 0 {
		kind = "hygiene-clean"
		detail = "cleaned ars managed block from " + path
	}

	return &SymlinkAction{
		Kind:     kind,
		Target:   path,
		LinkPath: path,
		Detail:   detail,
	}, nil
}

// checkIgnoreFileStale checks whether path differs from its desired managed
// block state without mutating disk.
func checkIgnoreFileStale(baseDir, path, relRoot string, entries []string, active bool) (bool, string, error) {
	existing, exists, err := readIgnoreFileNoFollow(baseDir, path)
	if err != nil {
		return false, "", err
	}

	if active && len(entries) > 0 {
		_, changed, err := upsertManagedBlock(existing, relRoot, entries)
		if err != nil {
			return false, "", fmt.Errorf("%s: %w", path, err)
		}

		if changed {
			return true, fmt.Sprintf("%s is out of date for root %s", path, relRoot), nil
		}

		return false, "", nil
	}

	if !exists {
		return false, "", nil
	}

	_, changed, err := removeManagedBlock(existing, relRoot)
	if err != nil {
		return false, "", fmt.Errorf("%s: %w", path, err)
	}

	if changed {
		return true, fmt.Sprintf(
			"inactive ignore file %s still contains ars managed block for root %s",
			path,
			relRoot,
		), nil
	}

	return false, "", nil
}

// readIgnoreFileNoFollow validates every component from baseDir to path with
// os.Lstat and reads path only if it is a regular file (never following
// symlinked parent directories or files). A missing directory or file returns
// ("", false, nil).
func readIgnoreFileNoFollow(baseDir, path string) (string, bool, error) {
	if err := validateIgnorePathNoFollow(baseDir, path); err != nil {
		return "", false, err
	}

	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("lstat %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("%w: refusing to follow symlinked ignore file %s", fsx.ErrPathEscape, path)
	}

	if !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("%w: ignore file %s", fsx.ErrNotRegularFile, path)
	}

	data, err := os.ReadFile(path) //nolint:gosec // path and parent components verified non-symlink .gitignore or git info/exclude
	if err != nil {
		return "", false, fmt.Errorf("read %s: %w", path, err)
	}

	return string(data), true, nil
}

// validateIgnorePathNoFollow walks every path component from baseDir to path
// via os.Lstat, rejecting any symlinked component with fsx.ErrPathEscape, any
// non-directory parent component, and any non-regular existing leaf file.
// Missing trailing components (such as an absent info/ directory or ignore
// file) are permitted.
func validateIgnorePathNoFollow(baseDir, path string) error {
	cleanBase := filepath.Clean(baseDir)
	cleanPath := filepath.Clean(path)

	rel, err := filepath.Rel(cleanBase, cleanPath)
	if err != nil || rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: ignore path %s escapes %s", fsx.ErrPathEscape, cleanPath, cleanBase)
	}

	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := cleanBase

	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}

		cur = filepath.Join(cur, seg)

		info, lstatErr := os.Lstat(cur)
		if lstatErr != nil {
			if errors.Is(lstatErr, fs.ErrNotExist) {
				return nil
			}

			return fmt.Errorf("lstat %s: %w", cur, lstatErr)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: refusing to follow symlinked ignore path component %s", fsx.ErrPathEscape, cur)
		}

		isLeaf := i == len(parts)-1
		if !isLeaf && !info.IsDir() {
			return fmt.Errorf("ignore path component %s is not a directory", cur)
		}

		if isLeaf && !info.Mode().IsRegular() {
			return fmt.Errorf("%w: ignore file %s", fsx.ErrNotRegularFile, cur)
		}
	}

	return nil
}

// mkdirAllNoFollow creates targetDir beneath baseDir one component at a time,
// verifying via os.Lstat that no existing or newly created component is a
// symbolic link.
func mkdirAllNoFollow(baseDir, targetDir string, perm fs.FileMode) error {
	cleanBase := filepath.Clean(baseDir)
	cleanTarget := filepath.Clean(targetDir)

	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: directory %s escapes %s", fsx.ErrPathEscape, cleanTarget, cleanBase)
	}

	if rel == "." || rel == "" {
		return nil
	}

	cur := cleanBase

	for seg := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}

		cur = filepath.Join(cur, seg)

		info, lstatErr := os.Lstat(cur)
		if lstatErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: refusing to traverse symlinked directory %s", fsx.ErrPathEscape, cur)
			}

			if !info.IsDir() {
				return fmt.Errorf("path component %s is not a directory", cur)
			}

			continue
		}

		if !errors.Is(lstatErr, fs.ErrNotExist) {
			return fmt.Errorf("lstat %s: %w", cur, lstatErr)
		}

		if mkErr := os.Mkdir(cur, perm); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return fmt.Errorf("mkdir %s: %w", cur, mkErr)
		}

		info, lstatErr = os.Lstat(cur)
		if lstatErr != nil {
			return fmt.Errorf("lstat %s: %w", cur, lstatErr)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: refusing to traverse symlinked directory %s", fsx.ErrPathEscape, cur)
		}

		if !info.IsDir() {
			return fmt.Errorf("path component %s is not a directory", cur)
		}
	}

	return nil
}

// blockStartMarker returns the exact opening delimiter for relRoot.
func blockStartMarker(relRoot string) string {
	return "# >>> ars managed (root: " + relRoot + ") >>>"
}

// blockEndMarker returns the exact closing delimiter for relRoot.
func blockEndMarker(relRoot string) string {
	return "# <<< ars managed (root: " + relRoot + ") <<<"
}

// rawLine stores a single line's content without its trailing line ending plus
// its original newline terminator ("\n", "\r\n", or "" for EOF without newline).
type rawLine struct {
	text string
	eol  string
}

// splitRawLines splits content into lines while preserving each line's exact
// line ending so surrounding user content is never altered.
func splitRawLines(content string) []rawLine {
	if content == "" {
		return nil
	}

	var lines []rawLine

	rest := content
	for rest != "" {
		segment, after, found := strings.Cut(rest, "\n")
		if !found {
			lines = append(lines, rawLine{text: segment, eol: ""})

			break
		}

		eol := "\n"

		if trimmed, hadCR := strings.CutSuffix(segment, "\r"); hadCR {
			segment = trimmed
			eol = "\r\n"
		}

		lines = append(lines, rawLine{text: segment, eol: eol})
		rest = after
	}

	return lines
}

// joinRawLines concatenates rawLines preserving each line's original terminator.
func joinRawLines(lines []rawLine) string {
	if len(lines) == 0 {
		return ""
	}

	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.text)
		b.WriteString(l.eol)
	}

	return b.String()
}

// detectLineEnding returns "\r\n" when content contains CRLF lines, else "\n".
func detectLineEnding(content string) string {
	if strings.Contains(content, "\r\n") {
		return "\r\n"
	}

	return "\n"
}

// formatManagedBlock renders the delimited block lines for relRoot and entries
// using eol as the line terminator.
func formatManagedBlock(relRoot string, entries []string, eol string) []rawLine {
	lines := make([]rawLine, 0, len(entries)+2)
	lines = append(lines, rawLine{text: blockStartMarker(relRoot), eol: eol})

	for _, entry := range entries {
		lines = append(lines, rawLine{text: entry, eol: eol})
	}

	lines = append(lines, rawLine{text: blockEndMarker(relRoot), eol: eol})

	return lines
}

// upsertManagedBlock inserts or replaces the delimited block for relRoot in
// content while leaving all surrounding lines and their line endings untouched.
// Any duplicate complete blocks for relRoot are collapsed into the first block.
func upsertManagedBlock(content, relRoot string, entries []string) (string, bool, error) {
	eol := detectLineEnding(content)
	blockLines := formatManagedBlock(relRoot, entries, eol)
	lines := splitRawLines(content)

	ranges, err := findBlockRanges(lines, relRoot)
	if err != nil {
		return "", false, err
	}

	if len(ranges) == 0 {
		out := appendManagedBlock(lines, blockLines, eol)
		updated := joinRawLines(out)

		return updated, updated != content, nil
	}

	// Strip any duplicate blocks from back to front first, then replace the
	// first block in place.
	cleaned := removeRanges(lines, ranges[1:])
	first := ranges[0]

	out := make([]rawLine, 0, len(cleaned)-(first[1]-first[0]+1)+len(blockLines))
	out = append(out, cleaned[:first[0]]...)
	out = append(out, blockLines...)
	out = append(out, cleaned[first[1]+1:]...)
	updated := joinRawLines(out)

	return updated, updated != content, nil
}

// appendManagedBlock appends blockLines to lines, ensuring a trailing newline
// and single blank separator line when lines is non-empty.
func appendManagedBlock(lines, blockLines []rawLine, eol string) []rawLine {
	out := slices.Clone(lines)
	if len(out) > 0 {
		if out[len(out)-1].eol == "" {
			out[len(out)-1].eol = eol
		}

		if out[len(out)-1].text != "" {
			out = append(out, rawLine{text: "", eol: eol})
		}
	}

	return append(out, blockLines...)
}

// removeManagedBlock removes all complete delimited blocks for relRoot from
// content without modifying surrounding user content or line endings.
func removeManagedBlock(content, relRoot string) (string, bool, error) {
	lines := splitRawLines(content)

	ranges, err := findBlockRanges(lines, relRoot)
	if err != nil {
		return "", false, err
	}

	if len(ranges) == 0 {
		return content, false, nil
	}

	out := removeRanges(lines, ranges)
	updated := joinRawLines(out)

	return updated, updated != content, nil
}

// removeRanges removes sorted, non-overlapping inclusive line ranges from lines
// back-to-front, trimming a single separator blank line when appropriate.
func removeRanges(lines []rawLine, ranges [][2]int) []rawLine {
	out := slices.Clone(lines)

	for _, r := range slices.Backward(ranges) {
		startIdx, endIdx := r[0], r[1]
		before := out[:startIdx]
		after := out[endIdx+1:]

		// Trim a single separator blank line that ars inserted before the block
		// when the block was at the end of the file or followed by another blank line.
		hasTrailingBlank := len(before) > 0 && before[len(before)-1].text == ""

		followedByBoundary := len(after) == 0 || after[0].text == ""
		if hasTrailingBlank && followedByBoundary {
			before = before[:len(before)-1]
		}

		next := make([]rawLine, 0, len(before)+len(after))
		next = append(next, before...)
		next = append(next, after...)
		out = next
	}

	return out
}

// findBlockRanges locates all complete inclusive [start, end] line ranges for
// relRoot. An unclosed start marker returns ErrCorruptIgnoreBlock so ars never
// silently consumes surrounding user rules.
func findBlockRanges(lines []rawLine, relRoot string) ([][2]int, error) {
	startMarker := blockStartMarker(relRoot)
	endMarker := blockEndMarker(relRoot)
	startIdx := -1

	var ranges [][2]int

	for i, line := range lines {
		if startIdx < 0 {
			if line.text == startMarker {
				startIdx = i
			}

			continue
		}

		if line.text == startMarker {
			return nil, fmt.Errorf("%w for root %q", ErrCorruptIgnoreBlock, relRoot)
		}

		if line.text == endMarker {
			ranges = append(ranges, [2]int{startIdx, i})
			startIdx = -1
		}
	}

	if startIdx >= 0 {
		return nil, fmt.Errorf("%w for root %q", ErrCorruptIgnoreBlock, relRoot)
	}

	return ranges, nil
}
