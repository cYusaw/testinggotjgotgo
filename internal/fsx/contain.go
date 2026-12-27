// Root-contained skill tree validation, copying, reading, and file creation.
//
// All operations enforce strict directory containment via os.Root and manual
// hop-by-hop symlink traversal so malicious or misconfigured skill trees cannot
// escape their root, follow absolute/volume-rooted links, form directory cycles,
// or block on pre-existing special files (FIFOs/devices) or read non-regular
// files after a TOCTOU swap.

package fsx

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// maxSymlinkHops matches Linux's 40-hop symlink limit (MAXSYMLINKS) to bound
	// symlink expansion.
	maxSymlinkHops = 40

	// skillDirPerm is the permission mode for created skill subdirectories.
	skillDirPerm fs.FileMode = 0o750

	// skillFilePerm is the normalized mode for non-executable skill files.
	skillFilePerm fs.FileMode = 0o644

	// skillExecPerm is the normalized mode for executable skill scripts.
	skillExecPerm fs.FileMode = 0o755
)

var (
	// ErrPathEscape indicates a relative path or symbolic link resolves outside the root directory.
	ErrPathEscape = errors.New("path escapes root directory")

	// ErrSymlinkCycle indicates a symbolic link cycle or ancestor-directory loop was detected.
	ErrSymlinkCycle = errors.New("symlink cycle detected")

	// ErrInvalidPath indicates an empty, absolute, or malformed relative path.
	ErrInvalidPath = errors.New("invalid relative path")

	// ErrNotRegularFile indicates an entry is a directory or special file rather than a regular file.
	ErrNotRegularFile = errors.New("entry is not a regular file")
)

// dirSymlinkEdge records a validated symlink that resolves to a directory
// inside the skill root, used by detectDirGraphCycle to find mutual cycles.
type dirSymlinkEdge struct {
	fromDir string
	toDir   string
	origRel string
}

// ValidateSkillTree walks dir and rejects any symbolic link that escapes dir,
// uses an absolute target, or forms a cycle (including ancestor-directory loops
// and mutual sibling-directory cycles). The .git directory is skipped, whereas
// a .git symlink is still validated.
func ValidateSkillTree(dir string) error {
	canonRoot, err := resolveCanonicalDir(dir)
	if err != nil {
		return err
	}

	dirGraph := map[string][]string{}

	var symlinkEdges []dirSymlinkEdge

	err = filepath.WalkDir(canonRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}

		if d.IsDir() && path != canonRoot {
			parent := filepath.Dir(path)
			dirGraph[parent] = append(dirGraph[parent], path)

			return nil
		}

		if d.Type()&fs.ModeSymlink != 0 {
			resolved, isDir, err := validateContainedSymlink(canonRoot, path)
			if err != nil {
				return err
			}

			if isDir {
				rel, _ := filepath.Rel(canonRoot, path)
				symlinkEdges = append(symlinkEdges, dirSymlinkEdge{
					fromDir: filepath.Dir(path),
					toDir:   resolved,
					origRel: rel,
				})
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	return detectDirGraphCycle(dirGraph, symlinkEdges)
}

// detectDirGraphCycle runs a 3-color DFS over real parent->child directory
// edges combined with resolved directory-symlink edges to detect mutual
// sibling-directory cycles (e.g. dirA/to-b -> ../dirB and dirB/to-a -> ../dirA).
func detectDirGraphCycle(dirGraph map[string][]string, symlinkEdges []dirSymlinkEdge) error {
	if len(symlinkEdges) == 0 {
		return nil
	}

	for _, edge := range symlinkEdges {
		dirGraph[edge.fromDir] = append(dirGraph[edge.fromDir], edge.toDir)
	}

	const (
		unvisited uint8 = 0
		visiting  uint8 = 1
		visited   uint8 = 2
	)

	state := map[string]uint8{}

	var dfs func(node string) bool

	dfs = func(node string) bool {
		state[node] = visiting

		for _, next := range dirGraph[node] {
			switch state[next] {
			case visiting:
				return true
			case unvisited:
				if dfs(next) {
					return true
				}
			}
		}

		state[node] = visited

		return false
	}

	for _, edge := range symlinkEdges {
		if state[edge.fromDir] == unvisited && dfs(edge.fromDir) {
			return fmt.Errorf("%w: %s", ErrSymlinkCycle, edge.origRel)
		}
	}

	return nil
}

// CopyDirContained copies regular files (normalizing permissions to 0755 or
// 0644) and valid internal symbolic links from src to dst using os.Root
// containment. It validates src before creating dst so failed validation never
// leaves a partial destination directory, and skips .git directories and
// regular .git worktree pointer files.
func CopyDirContained(src, dst string) error {
	canonSrc, err := resolveCanonicalDir(src)
	if err != nil {
		return fmt.Errorf("validate source tree %s: %w", src, err)
	}

	if err := ValidateSkillTree(canonSrc); err != nil {
		return fmt.Errorf("validate source tree %s: %w", src, err)
	}

	if err := os.MkdirAll(dst, skillDirPerm); err != nil {
		return fmt.Errorf("create destination directory %s: %w", dst, err)
	}

	srcRoot, err := os.OpenRoot(canonSrc)
	if err != nil {
		return fmt.Errorf("open source root %s: %w", src, err)
	}

	defer func() {
		_ = srcRoot.Close()
	}()

	dstRoot, err := os.OpenRoot(dst)
	if err != nil {
		return fmt.Errorf("open destination root %s: %w", dst, err)
	}

	defer func() {
		_ = dstRoot.Close()
	}()

	return filepath.WalkDir(canonSrc, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}

			if d.Type().IsRegular() {
				return nil
			}
		}

		rel, err := filepath.Rel(canonSrc, path)
		if err != nil {
			return fmt.Errorf("relative path for %s: %w", path, err)
		}

		if rel == "." {
			return nil
		}

		return copyEntryContained(srcRoot, dstRoot, rel, d)
	})
}

// ReadFileContained reads relPath from within rootDir using os.Root
// containment. It rejects empty, absolute, trailing-separator, escaping,
// directory, and non-regular file paths.
func ReadFileContained(rootDir, relPath string) ([]byte, error) {
	if hasTrailingPathSeparator(relPath) {
		return nil, fmt.Errorf("%w: %q refers to a directory", ErrInvalidPath, relPath)
	}

	cleanRel, err := normalizeContainedRelPath(relPath)
	if err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, fmt.Errorf("open root %s: %w", rootDir, err)
	}

	defer func() {
		_ = root.Close()
	}()

	// Stat before Open so special files such as FIFOs are rejected without
	// blocking indefinitely in open(2).
	preInfo, err := root.Stat(cleanRel)
	if err != nil {
		return nil, classifyRootError(relPath, err)
	}

	if !preInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, relPath)
	}

	f, err := root.Open(cleanRel)
	if err != nil {
		return nil, classifyRootError(relPath, err)
	}

	defer func() {
		_ = f.Close()
	}()

	// Re-stat the opened descriptor to close the TOCTOU window between
	// root.Stat and root.Open.
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", relPath, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, relPath)
	}

	data, err := readRegularFile(f, info.Size())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relPath, err)
	}

	return data, nil
}

// StoreReader reads contained files from skill directories under a single store
// directory while reusing one os.Root handle for regular non-symlink entries.
// Symlinked skill directories (such as linked skills), symlinked target files,
// and multi-component relative paths fall back to per-skill ReadFileContained
// so per-skill containment is always preserved.
type StoreReader struct {
	storeDir string
	root     *os.Root
}

// OpenStoreReader opens a reusable os.Root handle for storeDir. Callers must
// call Close when done.
func OpenStoreReader(storeDir string) (*StoreReader, error) {
	root, err := os.OpenRoot(storeDir)
	if err != nil {
		return nil, fmt.Errorf("open root %s: %w", storeDir, err)
	}

	return &StoreReader{
		storeDir: storeDir,
		root:     root,
	}, nil
}

// Close releases the underlying store os.Root handle.
func (r *StoreReader) Close() error {
	if r == nil || r.root == nil {
		return nil
	}

	return r.root.Close()
}

// ReadSkillFile reads relPath inside skillName under the store root. Regular
// non-symlink skill directories and single-component regular files are read
// directly through the shared store os.Root without reopening a root handle.
// Linked skills, symlinked files, and multi-component paths fall back to
// per-skill ReadFileContained to enforce strict per-skill containment.
func (r *StoreReader) ReadSkillFile(skillName, relPath string) ([]byte, error) {
	if err := validateStoreSkillName(skillName); err != nil {
		return nil, err
	}

	if hasTrailingPathSeparator(relPath) {
		return nil, fmt.Errorf("%w: %q refers to a directory", ErrInvalidPath, relPath)
	}

	cleanRel, err := normalizeContainedRelPath(relPath)
	if err != nil {
		return nil, err
	}

	skillDir := filepath.Join(r.storeDir, skillName)
	if r == nil || r.root == nil || strings.ContainsRune(cleanRel, filepath.Separator) {
		return ReadFileContained(skillDir, relPath)
	}

	dirInfo, err := r.root.Lstat(skillName)
	if err != nil {
		return nil, classifyRootError(skillName, err)
	}

	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return ReadFileContained(skillDir, relPath)
	}

	joined := filepath.Join(skillName, cleanRel)

	fileLinfo, err := r.root.Lstat(joined)
	if err != nil {
		return nil, classifyRootError(relPath, err)
	}

	if fileLinfo.Mode()&os.ModeSymlink != 0 {
		return ReadFileContained(skillDir, relPath)
	}

	if !fileLinfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, relPath)
	}

	return r.openAndReadRegular(joined, relPath, skillDir, fileLinfo)
}

// openAndReadRegular opens joined through r.root, re-stats the descriptor to
// close the TOCTOU window (falling back to per-skill ReadFileContained if the
// entry was swapped), and returns the file bytes.
func (r *StoreReader) openAndReadRegular(
	joined, relPath, skillDir string,
	expectedInfo fs.FileInfo,
) ([]byte, error) {
	f, err := r.root.Open(joined)
	if err != nil {
		return nil, classifyRootError(relPath, err)
	}

	defer func() {
		_ = f.Close()
	}()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", relPath, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s", ErrNotRegularFile, relPath)
	}

	if !os.SameFile(expectedInfo, info) {
		return ReadFileContained(skillDir, relPath)
	}

	data, err := readRegularFile(f, info.Size())
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relPath, err)
	}

	return data, nil
}

// validateStoreSkillName verifies that skillName is a single non-traversal path
// segment within a store directory.
func validateStoreSkillName(skillName string) error {
	if skillName == "" || skillName == "." {
		return fmt.Errorf("%w: skill name %q must be a single path segment", ErrInvalidPath, skillName)
	}

	if skillName == ".." || strings.ContainsAny(skillName, "/\\") || filepath.Base(skillName) != skillName {
		return fmt.Errorf("%w: %q", ErrPathEscape, skillName)
	}

	return nil
}

// readRegularFile reads all bytes from f using sizeHint to pre-size the
// destination buffer and avoid repeated slice growth on typical SKILL.md files.
func readRegularFile(f *os.File, sizeHint int64) ([]byte, error) {
	const (
		minReadBuf = 512
		maxHintBuf = 1 << 20
	)

	var capacity int
	if sizeHint > 0 && sizeHint < maxHintBuf {
		capacity = int(sizeHint) + 1
	} else {
		capacity = minReadBuf
	}

	buf := make([]byte, 0, capacity)

	for {
		n, err := f.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]

		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}

			return nil, err
		}

		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
	}
}

// OpenOrCreateContained opens or creates relPath inside rootDir using os.Root
// with O_CREATE|O_WRONLY (never truncating existing files), creating missing
// parent directories as needed. It rejects empty, absolute, trailing-separator,
// directory, non-regular, and escaping paths, and returns the canonical
// absolute path to the file.
func OpenOrCreateContained(rootDir, relPath string) (string, error) {
	if hasTrailingPathSeparator(relPath) {
		return "", fmt.Errorf("%w: %q refers to a directory", ErrInvalidPath, relPath)
	}

	cleanRel, err := normalizeContainedRelPath(relPath)
	if err != nil {
		return "", err
	}

	canonRoot, err := resolveCanonicalDir(rootDir)
	if err != nil {
		return "", fmt.Errorf("resolve root %s: %w", rootDir, err)
	}

	root, err := os.OpenRoot(canonRoot)
	if err != nil {
		return "", fmt.Errorf("open root %s: %w", canonRoot, err)
	}

	defer func() {
		_ = root.Close()
	}()

	if err := ensureRegularOrAbsent(root, cleanRel, relPath); err != nil {
		return "", err
	}

	if parent := filepath.Dir(cleanRel); parent != "." {
		if err := root.MkdirAll(parent, skillDirPerm); err != nil {
			return "", classifyRootError(relPath, err)
		}
	}

	f, err := root.OpenFile(cleanRel, os.O_CREATE|os.O_WRONLY, skillFilePerm)
	if err != nil {
		return "", classifyRootError(relPath, err)
	}

	// Re-stat the opened descriptor to verify a regular file was opened and
	// guard against a TOCTOU swap after ensureRegularOrAbsent.
	info, statErr := f.Stat()
	closeErr := f.Close()

	if statErr != nil {
		return "", errors.Join(fmt.Errorf("stat %s: %w", relPath, statErr), closeErr)
	}

	if !info.Mode().IsRegular() {
		return "", errors.Join(fmt.Errorf("%w: %s", ErrNotRegularFile, relPath), closeErr)
	}

	if closeErr != nil {
		return "", fmt.Errorf("close %s: %w", relPath, closeErr)
	}

	return canonicalContainedPath(canonRoot, cleanRel)
}

// ensureRegularOrAbsent verifies that cleanRel either does not exist yet or
// refers to a regular file, rejecting directories and special files before open.
func ensureRegularOrAbsent(root *os.Root, cleanRel, origRel string) error {
	info, err := root.Stat(cleanRel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return classifyRootError(origRel, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrNotRegularFile, origRel)
	}

	return nil
}

// canonicalContainedPath resolves cleanRel under canonRoot and confirms the
// final canonical path remains within canonRoot.
func canonicalContainedPath(canonRoot, cleanRel string) (string, error) {
	joined := filepath.Join(canonRoot, cleanRel)

	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", cleanRel, err)
	}

	absResolved := absClean(resolved)
	if !isWithinRoot(canonRoot, absResolved) {
		return "", fmt.Errorf("%w: %s", ErrPathEscape, cleanRel)
	}

	return absResolved, nil
}

// resolveCanonicalDir resolves dir to a clean, absolute, symlink-free
// directory path and verifies that it exists and is a directory.
func resolveCanonicalDir(dir string) (string, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("abs %s: %w", dir, err)
	}

	canonRoot, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return "", fmt.Errorf("resolve skill root %s: %w", dir, err)
	}

	canonRoot = absClean(canonRoot)

	rootInfo, err := os.Stat(canonRoot)
	if err != nil {
		return "", fmt.Errorf("stat skill root %s: %w", canonRoot, err)
	}

	if !rootInfo.IsDir() {
		return "", fmt.Errorf("skill root %s is not a directory", canonRoot)
	}

	return canonRoot, nil
}

// copyEntryContained copies one directory, symlink, or regular file entry from
// srcRoot to dstRoot, rejecting special files with ErrNotRegularFile.
func copyEntryContained(srcRoot, dstRoot *os.Root, rel string, d fs.DirEntry) error {
	if d.IsDir() {
		if err := dstRoot.Mkdir(rel, skillDirPerm); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("mkdir %s: %w", rel, err)
		}

		return nil
	}

	if d.Type()&fs.ModeSymlink != 0 {
		target, err := srcRoot.Readlink(rel)
		if err != nil {
			return fmt.Errorf("readlink %s: %w", rel, err)
		}

		if err := dstRoot.Symlink(target, rel); err != nil {
			return fmt.Errorf("symlink %s: %w", rel, err)
		}

		return nil
	}

	info, err := d.Info()
	if err != nil {
		return fmt.Errorf("stat %s: %w", rel, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrNotRegularFile, rel)
	}

	return copyRegularFileContained(srcRoot, dstRoot, rel, normalizeExecMode(info.Mode()))
}

// copyRegularFileContained copies a regular file's bytes from srcRoot to
// dstRoot and enforces the exact normalized mode (0644 or 0755).
func copyRegularFileContained(srcRoot, dstRoot *os.Root, rel string, mode fs.FileMode) error {
	in, err := srcRoot.Open(rel)
	if err != nil {
		return fmt.Errorf("open source %s: %w", rel, err)
	}

	defer func() {
		_ = in.Close()
	}()

	out, err := dstRoot.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return fmt.Errorf("create destination %s: %w", rel, err)
	}

	if _, err := io.Copy(out, in); err != nil {
		closeErr := out.Close()
		return errors.Join(fmt.Errorf("copy %s: %w", rel, err), closeErr)
	}

	// Explicitly Chmod after OpenFile so the process umask cannot strip bits
	// from normalized 0644/0755 skill permissions.
	if err := out.Chmod(mode); err != nil {
		closeErr := out.Close()
		return errors.Join(fmt.Errorf("chmod %s: %w", rel, err), closeErr)
	}

	if err := out.Close(); err != nil {
		return fmt.Errorf("close destination %s: %w", rel, err)
	}

	return nil
}

// validateContainedSymlink walks linkPath manually component-by-component
// instead of calling filepath.EvalSymlinks so intermediate escapes that
// re-enter canonRoot (e.g. missing/../../root/file), absolute or volume-rooted
// targets, excessive hops, and ancestor cycles are all caught even for dangling
// symlinks. Returns (resolvedPath, isDir, err).
func validateContainedSymlink(canonRoot, linkPath string) (string, bool, error) {
	relFromRoot, err := filepath.Rel(canonRoot, linkPath)
	if err != nil {
		return "", false, fmt.Errorf("relative path for %s: %w", linkPath, err)
	}

	base := canonRoot
	remaining := splitPathParts(relFromRoot)
	hops := 0

	for len(remaining) > 0 {
		part := remaining[0]
		remaining = remaining[1:]

		if part == "" || part == "." {
			continue
		}

		if part == ".." {
			if base == canonRoot {
				return "", false, fmt.Errorf("%w: %s", ErrPathEscape, relFromRoot)
			}

			base = filepath.Dir(base)

			continue
		}

		next := filepath.Join(base, part)

		done, nextBase, nextRem, stepErr := stepSymlinkPath(canonRoot, linkPath, next, remaining, relFromRoot, &hops)
		if stepErr != nil {
			return "", false, stepErr
		}

		if done {
			return "", false, nil
		}

		base = nextBase
		remaining = nextRem
	}

	if base == canonRoot || isStrictAncestor(base, linkPath) {
		return "", false, fmt.Errorf("%w: %s", ErrSymlinkCycle, relFromRoot)
	}

	info, err := os.Lstat(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return base, false, nil
		}

		return "", false, fmt.Errorf("lstat %s: %w", base, err)
	}

	return base, info.IsDir(), nil
}

// stepSymlinkPath advances one path component during symlink validation,
// expanding relative symlinks (up to maxSymlinkHops) or validating any
// dangling tail when a component does not exist on disk.
func stepSymlinkPath(
	canonRoot string,
	linkPath string,
	next string,
	remaining []string,
	origRel string,
	hops *int,
) (bool, string, []string, error) {
	info, err := os.Lstat(next)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return true, "", nil, validateUnresolvedTail(canonRoot, linkPath, next, remaining, origRel)
		}

		return false, "", nil, fmt.Errorf("lstat %s: %w", next, err)
	}

	if info.Mode()&os.ModeSymlink == 0 {
		return false, next, remaining, nil
	}

	if *hops >= maxSymlinkHops {
		return false, "", nil, fmt.Errorf("%w: %s", ErrSymlinkCycle, origRel)
	}

	*hops++

	target, err := os.Readlink(next)
	if err != nil {
		return false, "", nil, fmt.Errorf("readlink %s: %w", next, err)
	}

	if isNonRelativeSymlinkTarget(target) {
		return false, "", nil, fmt.Errorf("%w: %s -> %s", ErrPathEscape, origRel, target)
	}

	// Clip targetParts before appending remaining so the splice never aliases
	// or mutates a shared backing array across symlink hops.
	targetParts := splitPathParts(target)
	nextRem := append(slices.Clip(targetParts), remaining...)

	return false, filepath.Dir(next), nextRem, nil
}

// validateUnresolvedTail lexically walks remaining path components after a
// non-existent segment so dangling links still fail on root escapes or
// ancestor-directory cycles.
func validateUnresolvedTail(canonRoot, linkPath, current string, remaining []string, origRel string) error {
	cur := filepath.Clean(current)
	if !isWithinRoot(canonRoot, cur) {
		return fmt.Errorf("%w: %s", ErrPathEscape, origRel)
	}

	for _, part := range remaining {
		if part == "" || part == "." {
			continue
		}

		if part == ".." {
			if cur == canonRoot {
				return fmt.Errorf("%w: %s", ErrPathEscape, origRel)
			}

			cur = filepath.Dir(cur)

			continue
		}

		cur = filepath.Join(cur, part)
	}

	if cur == canonRoot || isStrictAncestor(cur, linkPath) {
		return fmt.Errorf("%w: %s", ErrSymlinkCycle, origRel)
	}

	return nil
}

// isNonRelativeSymlinkTarget reports whether target is absolute, volume-rooted,
// or slash/backslash-rooted across Unix and Windows conventions.
func isNonRelativeSymlinkTarget(target string) bool {
	return filepath.IsAbs(target) ||
		filepath.VolumeName(target) != "" ||
		strings.HasPrefix(target, "/") ||
		strings.HasPrefix(target, "\\")
}

// hasTrailingPathSeparator reports whether p ends with a directory indicator
// ("/", "/.", or "/..") before filepath.Clean could silently strip it.
func hasTrailingPathSeparator(p string) bool {
	slash := filepath.ToSlash(p)

	return strings.HasSuffix(slash, "/") ||
		strings.HasSuffix(slash, "/.") ||
		strings.HasSuffix(slash, "/..")
}

// normalizeContainedRelPath validates that relPath is a non-empty, local,
// relative path that does not refer to the root directory itself.
func normalizeContainedRelPath(relPath string) (string, error) {
	if relPath == "" {
		return "", fmt.Errorf("%w: path must not be empty", ErrInvalidPath)
	}

	if filepath.IsAbs(relPath) {
		return "", fmt.Errorf("%w: %q must be relative", ErrPathEscape, relPath)
	}

	if !filepath.IsLocal(relPath) {
		return "", fmt.Errorf("%w: %q", ErrPathEscape, relPath)
	}

	cleaned := filepath.Clean(relPath)
	if cleaned == "." || cleaned == "" {
		return "", fmt.Errorf("%w: %q refers to root directory", ErrInvalidPath, relPath)
	}

	return cleaned, nil
}

// classifyRootError translates os.Root escape errors into ErrPathEscape.
func classifyRootError(relPath string, err error) error {
	// Stdlib os.Root returns an unexported error string for symlink escapes.
	if strings.Contains(err.Error(), "path escapes from parent") {
		return fmt.Errorf("%w: %s: %w", ErrPathEscape, relPath, err)
	}

	return fmt.Errorf("open %s: %w", relPath, err)
}

// splitPathParts splits a slash-normalized path into individual segments.
func splitPathParts(p string) []string {
	slash := filepath.ToSlash(p)
	if slash == "" {
		return []string{}
	}

	return strings.Split(slash, "/")
}

// isWithinRoot reports whether candidate is canonRoot or a descendant of it.
func isWithinRoot(canonRoot, candidate string) bool {
	rel, err := filepath.Rel(canonRoot, candidate)
	if err != nil {
		return false
	}

	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}

	return true
}

// isStrictAncestor reports whether ancestor is a strict ancestor directory of path.
func isStrictAncestor(ancestor, path string) bool {
	rel, err := filepath.Rel(ancestor, path)
	if err != nil {
		return false
	}

	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}

	return true
}

// normalizeExecMode collapses any executable permission bit (0111) to 0755 and
// all other regular file modes to 0644.
func normalizeExecMode(mode fs.FileMode) fs.FileMode {
	if mode&0o111 != 0 {
		return skillExecPerm
	}

	return skillFilePerm
}

const (
	// TempMoveBackupPrefix is the prefix for reversible temporary backup
	// directories created while moving local skills into the store.
	TempMoveBackupPrefix = ".ars-move-bak-"

	// TempAdoptBackupPrefix is the prefix for reversible temporary backup
	// directories created while adopting unmanaged project skills.
	TempAdoptBackupPrefix = ".ars-adopt-bak-"

	skillManifestName = "SKILL.md"
)

// IsTempBackupDirName reports whether a directory entry name is a temporary
// staging/backup directory created by ars move or adopt operations.
func IsTempBackupDirName(name string) bool {
	return strings.HasPrefix(name, TempMoveBackupPrefix) ||
		strings.HasPrefix(name, TempAdoptBackupPrefix)
}

// SkillManifestMode controls symlink handling when checking for SKILL.md inside
// a skill directory.
type SkillManifestMode int

const (
	// SkillManifestFollowSymlink follows symlinks (via os.Stat) and requires a
	// non-directory entry. Used when scanning project target directories where
	// unmanaged or linked entries may point to a skill via symlink.
	SkillManifestFollowSymlink SkillManifestMode = iota

	// SkillManifestAllowSymlink inspects SKILL.md without following symlinks
	// (via os.Lstat) and accepts either a regular file or a symlink so later
	// tree validation can report symlinked manifests explicitly.
	SkillManifestAllowSymlink

	// SkillManifestRegularContained opens dir via os.OpenRoot, inspects
	// SKILL.md via root.Lstat, and rejects symlinks or non-regular files.
	SkillManifestRegularContained
)

// CheckSkillManifest checks whether dir contains SKILL.md according to mode.
// For SkillManifestRegularContained, a non-regular or symlinked SKILL.md
// returns (false, err).
func CheckSkillManifest(dir string, mode SkillManifestMode) (bool, error) {
	switch mode {
	case SkillManifestFollowSymlink:
		info, err := os.Stat(filepath.Join(dir, skillManifestName))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}

			return false, err
		}

		return !info.IsDir(), nil

	case SkillManifestAllowSymlink:
		info, err := os.Lstat(filepath.Join(dir, skillManifestName))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}

			return false, err
		}

		return info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0, nil

	case SkillManifestRegularContained:
		return checkSkillManifestContained(dir)

	default:
		return false, fmt.Errorf("unknown skill manifest mode %d", mode)
	}
}

func checkSkillManifestContained(dir string) (bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}

	defer func() { _ = root.Close() }()

	info, err := root.Lstat(skillManifestName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, err
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, errors.New("SKILL.md must be a regular file")
	}

	return true, nil
}
