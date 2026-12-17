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
	maxSymlinkHops             = 40
	skillDirPerm   fs.FileMode = 0o750
	skillFilePerm  fs.FileMode = 0o644
	skillExecPerm  fs.FileMode = 0o755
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

// ValidateSkillTree walks dir and rejects any symbolic link that escapes dir,
// uses an absolute target, or forms a cycle (including ancestor-directory loops).
// The .git directory is skipped.
func ValidateSkillTree(dir string) error {
	canonRoot, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolve skill root %s: %w", dir, err)
	}

	canonRoot = filepath.Clean(canonRoot)

	rootInfo, err := os.Stat(canonRoot)
	if err != nil {
		return fmt.Errorf("stat skill root %s: %w", canonRoot, err)
	}

	if !rootInfo.IsDir() {
		return fmt.Errorf("skill root %s is not a directory", canonRoot)
	}

	return filepath.WalkDir(canonRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}

		if d.Type()&fs.ModeSymlink != 0 {
			return validateContainedSymlink(canonRoot, path)
		}

		return nil
	})
}

// CopyDirContained copies regular files (normalizing permissions to 0755 or
// 0644) and valid internal symbolic links from src to dst using os.Root
// containment. It validates src first and skips .git directories.
func CopyDirContained(src, dst string) error {
	if err := ValidateSkillTree(src); err != nil {
		return fmt.Errorf("validate source tree %s: %w", src, err)
	}

	if err := os.MkdirAll(dst, skillDirPerm); err != nil {
		return fmt.Errorf("create destination directory %s: %w", dst, err)
	}

	srcRoot, err := os.OpenRoot(src)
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

	return filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}

		rel, err := filepath.Rel(src, path)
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
// containment. It rejects empty, absolute, escaping, directory, and non-regular
// file paths.
func ReadFileContained(rootDir, relPath string) ([]byte, error) {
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

	f, err := root.Open(cleanRel)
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

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", relPath, err)
	}

	return data, nil
}

// OpenOrCreateContained opens or creates relPath inside rootDir using os.Root
// with O_CREATE|O_WRONLY (never truncating existing files), creating missing
// parent directories as needed. It rejects empty, absolute, trailing-separator,
// directory, non-regular, and escaping paths, and returns the canonical
// absolute path to the file.
func OpenOrCreateContained(rootDir, relPath string) (string, error) {
	if strings.HasSuffix(relPath, "/") || strings.HasSuffix(relPath, string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q refers to a directory", ErrInvalidPath, relPath)
	}

	cleanRel, err := normalizeContainedRelPath(relPath)
	if err != nil {
		return "", err
	}

	canonRoot, err := filepath.EvalSymlinks(rootDir)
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

	if parent := filepath.Dir(cleanRel); parent != "." {
		if err := root.MkdirAll(parent, skillDirPerm); err != nil {
			return "", classifyRootError(relPath, err)
		}
	}

	f, err := root.OpenFile(cleanRel, os.O_CREATE|os.O_WRONLY, skillFilePerm)
	if err != nil {
		return "", classifyRootError(relPath, err)
	}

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

	return filepath.Join(filepath.Clean(canonRoot), cleanRel), nil
}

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

	if err := out.Chmod(mode); err != nil {
		closeErr := out.Close()
		return errors.Join(fmt.Errorf("chmod %s: %w", rel, err), closeErr)
	}

	if err := out.Close(); err != nil {
		return fmt.Errorf("close destination %s: %w", rel, err)
	}

	return nil
}

func validateContainedSymlink(canonRoot, linkPath string) error {
	relFromRoot, err := filepath.Rel(canonRoot, linkPath)
	if err != nil {
		return fmt.Errorf("relative path for %s: %w", linkPath, err)
	}

	base := canonRoot
	remaining := splitPathParts(relFromRoot)
	visited := map[string]struct{}{}

	for len(remaining) > 0 {
		part := remaining[0]
		remaining = remaining[1:]

		if part == "" || part == "." {
			continue
		}

		if part == ".." {
			if base == canonRoot {
				return fmt.Errorf("%w: %s", ErrPathEscape, relFromRoot)
			}

			base = filepath.Dir(base)

			continue
		}

		next := filepath.Join(base, part)

		done, nextBase, nextRem, stepErr := stepSymlinkPath(canonRoot, linkPath, next, remaining, relFromRoot, visited)
		if stepErr != nil {
			return stepErr
		}

		if done {
			return nil
		}

		base = nextBase
		remaining = nextRem
	}

	if base == canonRoot || isStrictAncestor(base, linkPath) {
		return fmt.Errorf("%w: %s", ErrSymlinkCycle, relFromRoot)
	}

	return nil
}

func stepSymlinkPath(
	canonRoot string,
	linkPath string,
	next string,
	remaining []string,
	origRel string,
	visited map[string]struct{},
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

	if _, seen := visited[next]; seen || len(visited) >= maxSymlinkHops {
		return false, "", nil, fmt.Errorf("%w: %s", ErrSymlinkCycle, origRel)
	}

	visited[next] = struct{}{}

	target, err := os.Readlink(next)
	if err != nil {
		return false, "", nil, fmt.Errorf("readlink %s: %w", next, err)
	}

	if filepath.IsAbs(target) {
		return false, "", nil, fmt.Errorf("%w: %s -> %s", ErrPathEscape, origRel, target)
	}

	targetParts := splitPathParts(target)
	nextRem := append(slices.Clip(targetParts), remaining...)

	return false, filepath.Dir(next), nextRem, nil
}

func validateUnresolvedTail(canonRoot, linkPath, current string, remaining []string, origRel string) error {
	parts := make([]string, 0, len(remaining)+1)
	parts = append(parts, current)
	parts = append(parts, remaining...)

	final := filepath.Clean(filepath.Join(parts...))
	if !isWithinRoot(canonRoot, final) {
		return fmt.Errorf("%w: %s", ErrPathEscape, origRel)
	}

	if final == canonRoot || isStrictAncestor(final, linkPath) {
		return fmt.Errorf("%w: %s", ErrSymlinkCycle, origRel)
	}

	return nil
}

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

func classifyRootError(relPath string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("open %s: %w", relPath, err)
	}

	if strings.Contains(err.Error(), "path escapes from parent") {
		return fmt.Errorf("%w: %s: %w", ErrPathEscape, relPath, err)
	}

	return fmt.Errorf("open %s: %w", relPath, err)
}

func splitPathParts(p string) []string {
	slash := filepath.ToSlash(p)
	if slash == "" {
		return []string{}
	}

	return strings.Split(slash, "/")
}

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

func normalizeExecMode(mode fs.FileMode) fs.FileMode {
	if mode&0o111 != 0 {
		return skillExecPerm
	}

	return skillFilePerm
}
