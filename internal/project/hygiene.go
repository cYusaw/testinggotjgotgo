// File hygiene.go implements Git ignore hygiene management for ars-managed
// symlinks across .git/info/exclude, .gitignore, nested monorepo manifests,
// linked worktrees, and read-only staleness detection.

package project

import (
	"ars/internal/fsx"
	"ars/internal/gitx"
	"ars/internal/schema"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	gitignoreFilename = ".gitignore"
	worktreeHintText  = "git info/exclude is shared across linked worktrees; run 'ars config --project set ignoreMode gitignore' for per-worktree isolation"
)

// HygieneResult describes the ignore-file updates performed (or planned under
// dry-run) and any linked-worktree warning.
type HygieneResult struct {
	Actions         []SymlinkAction
	WorktreeWarning string
	InGit           bool
}

// hygienePlan holds the computed target file paths and desired block contents
// for a single Git hygiene evaluation.
type hygienePlan struct {
	relRoot          string
	excludePath      string
	gitignorePath    string
	inGit            bool
	isLinkedWorktree bool
	excludeEntries   []string
	gitignoreEntries []string
	writeExclude     bool
	writeGitignore   bool
}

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
	plan, err := buildHygienePlan(ctx, projectRoot, targets, activeSkills, effectiveMode)
	if err != nil {
		return HygieneResult{}, err
	}

	res := HygieneResult{
		Actions: []SymlinkAction{},
		InGit:   plan.inGit,
	}

	if plan.writeExclude && plan.inGit && plan.isLinkedWorktree {
		res.WorktreeWarning = worktreeHintText
	}

	if plan.inGit && plan.excludePath != "" {
		action, err := applyIgnoreBlock(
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

	plan, err := buildHygienePlan(ctx, projectRoot, targets, activeSkills, effectiveMode)
	if err != nil {
		return false, "", err
	}

	if plan.inGit && plan.excludePath != "" {
		stale, reason, err := checkIgnoreFileStale(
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
	excludePath, isLinkedWorktree, inGit, err := gitx.ExcludeInfo(ctx, projectRoot)
	if err != nil {
		return hygienePlan{}, fmt.Errorf("inspect git exclude info: %w", err)
	}

	relRoot := "."

	if inGit {
		if repoRoot, ok := gitx.RepoRoot(ctx, projectRoot); ok {
			relRoot = computeRelRoot(projectRoot, repoRoot)
		}
	}

	plan := hygienePlan{
		relRoot:          relRoot,
		excludePath:      excludePath,
		gitignorePath:    filepath.Join(projectRoot, gitignoreFilename),
		inGit:            inGit,
		isLinkedWorktree: isLinkedWorktree,
	}

	switch effectiveMode {
	case schema.IgnoreModeExclude:
		plan.writeExclude = inGit
		if inGit {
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
	if err != nil || rel == "" || rel == "." || strings.HasPrefix(rel, "..") {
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

	for _, target := range sortedTargets {
		for _, skill := range sortedSkills {
			if relPrefix != "" && relPrefix != "." {
				entries = append(entries, "/"+relPrefix+"/"+target+"/"+skill)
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
	path, relRoot string,
	entries []string,
	active bool,
	dryRun bool,
) (*SymlinkAction, error) {
	existing, exists, err := readIgnoreFile(path)
	if err != nil {
		return nil, err
	}

	var (
		updated string
		changed bool
	)

	if active && len(entries) > 0 {
		updated, changed = upsertManagedBlock(existing, relRoot, entries)
	} else {
		if !exists {
			return nil, nil
		}

		updated, changed = removeManagedBlock(existing, relRoot)
	}

	if !changed {
		return nil, nil
	}

	if !dryRun {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, fmt.Errorf("create parent directory for %s: %w", path, err)
		}

		if err := fsx.WriteFileAtomic(path, []byte(updated), 0o644, true); err != nil {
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
func checkIgnoreFileStale(path, relRoot string, entries []string, active bool) (bool, string, error) {
	existing, exists, err := readIgnoreFile(path)
	if err != nil {
		return false, "", err
	}

	if active && len(entries) > 0 {
		_, changed := upsertManagedBlock(existing, relRoot, entries)
		if changed {
			return true, fmt.Sprintf("%s is out of date for root %s", path, relRoot), nil
		}

		return false, "", nil
	}

	if !exists {
		return false, "", nil
	}

	_, changed := removeManagedBlock(existing, relRoot)
	if changed {
		return true, fmt.Sprintf("inactive ignore file %s still contains ars managed block for root %s", path, relRoot), nil
	}

	return false, "", nil
}

// readIgnoreFile reads path, returning ("", false, nil) if it does not exist.
func readIgnoreFile(path string) (string, bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is resolved .gitignore or git info/exclude
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("read %s: %w", path, err)
	}

	return string(data), true, nil
}

// blockStartMarker returns the exact opening delimiter for relRoot.
func blockStartMarker(relRoot string) string {
	return "# >>> ars managed (root: " + relRoot + ") >>>"
}

// blockEndMarker returns the exact closing delimiter for relRoot.
func blockEndMarker(relRoot string) string {
	return "# <<< ars managed (root: " + relRoot + ") <<<"
}

// formatManagedBlock renders the delimited block lines for relRoot and entries.
func formatManagedBlock(relRoot string, entries []string) []string {
	lines := make([]string, 0, len(entries)+2)
	lines = append(lines, blockStartMarker(relRoot))
	lines = append(lines, entries...)
	lines = append(lines, blockEndMarker(relRoot))

	return lines
}

// upsertManagedBlock inserts or replaces the delimited block for relRoot in
// content while leaving all surrounding lines untouched.
func upsertManagedBlock(content, relRoot string, entries []string) (string, bool) {
	blockLines := formatManagedBlock(relRoot, entries)
	lines := splitLinesPreserve(content)
	startIdx, endIdx := findBlockRange(lines, relRoot)

	var out []string

	if startIdx >= 0 && endIdx >= startIdx {
		out = make([]string, 0, len(lines)-(endIdx-startIdx+1)+len(blockLines))
		out = append(out, lines[:startIdx]...)
		out = append(out, blockLines...)
		out = append(out, lines[endIdx+1:]...)
	} else {
		out = append([]string(nil), lines...)
		if len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, "")
		}

		out = append(out, blockLines...)
	}

	updated := joinLinesWithTrailingNewline(out)

	return updated, updated != content
}

// removeManagedBlock removes the delimited block for relRoot from content
// without modifying surrounding user content.
func removeManagedBlock(content, relRoot string) (string, bool) {
	lines := splitLinesPreserve(content)
	startIdx, endIdx := findBlockRange(lines, relRoot)

	if startIdx < 0 || endIdx < startIdx {
		return content, false
	}

	before := lines[:startIdx]
	after := lines[endIdx+1:]

	// Trim a single separator blank line that ars inserted before the block
	// when the block was at the end of the file or followed by another blank line.
	if len(before) > 0 && before[len(before)-1] == "" && (len(after) == 0 || after[0] == "") {
		before = before[:len(before)-1]
	}

	out := make([]string, 0, len(before)+len(after))
	out = append(out, before...)
	out = append(out, after...)

	updated := joinLinesWithTrailingNewline(out)

	return updated, updated != content
}

// findBlockRange locates the inclusive [start, end] line indices of the
// delimited block for relRoot, or (-1, -1) if no complete block exists.
func findBlockRange(lines []string, relRoot string) (int, int) {
	startMarker := blockStartMarker(relRoot)
	endMarker := blockEndMarker(relRoot)
	startIdx := -1

	for i, line := range lines {
		if startIdx < 0 {
			if line == startMarker {
				startIdx = i
			}

			continue
		}

		if line == endMarker {
			return startIdx, i
		}
	}

	return -1, -1
}

// splitLinesPreserve splits content on "\n", normalizing CRLF and dropping a
// single trailing empty element produced by a final newline.
func splitLinesPreserve(content string) []string {
	if content == "" {
		return nil
	}

	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.TrimSuffix(normalized, "\n")

	return strings.Split(normalized, "\n")
}

// joinLinesWithTrailingNewline joins lines with "\n" and appends a trailing
// newline when non-empty.
func joinLinesWithTrailingNewline(lines []string) string {
	if len(lines) == 0 {
		return ""
	}

	return strings.Join(lines, "\n") + "\n"
}
