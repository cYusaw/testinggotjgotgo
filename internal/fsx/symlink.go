// Native symlink capability probing, managed vs. unmanaged target entry
// classification, safe symlink-only unlinking, and ancestor-aware path
// canonicalization.

package fsx

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// probeRandomBytes is the entropy length (16 hex chars) for symlink probe names.
const probeRandomBytes = 8

var (
	// ErrSymlinkUnsupported indicates the filesystem or OS policy does not permit native symlinks.
	ErrSymlinkUnsupported = errors.New("native symlinks are not supported")

	// ErrNotSymlink indicates UnlinkOnly was called on an entry that is not a symbolic link.
	ErrNotSymlink = errors.New("entry is not a symbolic link")
)

// EntryKind classifies an entry inside a project target directory relative to
// the library store directory.
type EntryKind int

const (
	// EntryMissing indicates no entry exists at the target path.
	EntryMissing EntryKind = iota
	// EntryManaged indicates a valid managed symlink pointing to <store>/<skill>.
	EntryManaged
	// EntryManagedWrongDest indicates a managed symlink pointing into <store>/ but to a different skill name.
	EntryManagedWrongDest
	// EntryManagedDangling indicates a managed symlink whose store entry or linked target does not exist.
	EntryManagedDangling
	// EntryUnmanagedSymlink indicates a symlink pointing outside the library store.
	EntryUnmanagedSymlink
	// EntryUnmanagedDir indicates a real directory in the target folder.
	EntryUnmanagedDir
	// EntryUnmanagedFile indicates a real non-directory, non-symlink file in the target folder.
	EntryUnmanagedFile
)

// String returns a human-readable label for EntryKind.
func (k EntryKind) String() string {
	switch k {
	case EntryMissing:
		return "missing"
	case EntryManaged:
		return "managed"
	case EntryManagedWrongDest:
		return "managed-wrong-dest"
	case EntryManagedDangling:
		return "managed-dangling"
	case EntryUnmanagedSymlink:
		return "unmanaged-symlink"
	case EntryUnmanagedDir:
		return "unmanaged-dir"
	case EntryUnmanagedFile:
		return "unmanaged-file"
	default:
		return fmt.Sprintf("unknown(%d)", int(k))
	}
}

// CheckSymlinkCapability probes native os.Symlink creation in dir and always
// removes the probe symlink before returning. On failure (including when dir
// does not exist), it wraps ErrSymlinkUnsupported with an actionable hint for
// Windows Developer Mode or symlink privileges.
func CheckSymlinkCapability(dir string) error {
	if dir == "" {
		return errors.New("check symlink capability: dir must not be empty")
	}

	var raw [probeRandomBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Errorf("generate symlink probe name: %w", err)
	}

	probePath := filepath.Join(dir, ".ars-symlink-probe-"+hex.EncodeToString(raw[:]))

	defer func() {
		_ = os.Remove(probePath)
	}()

	if err := os.Symlink(".", probePath); err != nil {
		return fmt.Errorf(
			"%w in %s (on Windows, enable Developer Mode or run with symlink creation privileges): %w",
			ErrSymlinkUnsupported,
			dir,
			err,
		)
	}

	info, err := os.Lstat(probePath)
	if err != nil {
		return fmt.Errorf("verify symlink probe in %s: %w", dir, err)
	}

	// Verify ModeSymlink via Lstat to catch filesystems or compatibility layers
	// that silently emulate os.Symlink by copying.
	if info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("%w in %s: probe entry is not a symbolic link", ErrSymlinkUnsupported, dir)
	}

	return nil
}

// TargetEntryInfo holds the classification result for a single target entry,
// including both the canonical resolved path and the raw os.Readlink target
// for symbolic links.
type TargetEntryInfo struct {
	Kind      EntryKind
	Resolved  string
	RawTarget string
}

// TargetClassifier classifies target directory entries relative to a single
// library store directory. It resolves storeDir's canonical path once and
// caches canonicalized parent directories for the lifetime of the instance.
type TargetClassifier struct {
	cleanStore   string
	canonStore   string
	parentCache  map[string]string
	canonicalize func(string) string
}

// NewTargetClassifier constructs a TargetClassifier for storeDir, resolving
// storeDir's absolute and canonical paths once.
func NewTargetClassifier(storeDir string) (*TargetClassifier, error) {
	return newTargetClassifierWithCanonicalizer(storeDir, CanonicalPath)
}

func newTargetClassifierWithCanonicalizer(storeDir string, canonicalize func(string) string) (*TargetClassifier, error) {
	if storeDir == "" {
		return nil, errors.New("classify target entry: store dir must not be empty")
	}

	if canonicalize == nil {
		canonicalize = CanonicalPath
	}

	cleanStore := absClean(storeDir)
	canonStore := canonicalize(cleanStore)

	return &TargetClassifier{
		cleanStore:   cleanStore,
		canonStore:   canonStore,
		parentCache:  make(map[string]string),
		canonicalize: canonicalize,
	}, nil
}

// ClassifyEntry inspects entryPath via os.Lstat and a single-hop os.Readlink
// without dereferencing the final skill segment, reusing pre-resolved store
// and parent paths.
func (c *TargetClassifier) ClassifyEntry(entryPath string) (EntryKind, string, error) {
	info, err := c.ClassifyEntryInfo(entryPath)

	return info.Kind, info.Resolved, err
}

// ClassifyEntryInfo inspects entryPath via os.Lstat and a single-hop
// os.Readlink without dereferencing the final skill segment, returning the
// EntryKind, canonical resolved path, and raw symlink target.
func (c *TargetClassifier) ClassifyEntryInfo(entryPath string) (TargetEntryInfo, error) {
	if entryPath == "" {
		return TargetEntryInfo{Kind: EntryMissing}, errors.New("classify target entry: entry path must not be empty")
	}

	// Clean before Lstat so a trailing "/" does not cause POSIX lstat to
	// dereference the symlink instead of inspecting the link itself.
	cleanEntry := filepath.Clean(entryPath)

	info, err := os.Lstat(cleanEntry)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return TargetEntryInfo{Kind: EntryMissing}, nil
		}

		return TargetEntryInfo{Kind: EntryMissing}, fmt.Errorf("lstat %s: %w", cleanEntry, err)
	}

	if info.Mode()&os.ModeSymlink == 0 {
		if info.IsDir() {
			return TargetEntryInfo{Kind: EntryUnmanagedDir}, nil
		}

		return TargetEntryInfo{Kind: EntryUnmanagedFile}, nil
	}

	return c.classifySymlinkTarget(cleanEntry, false)
}

// ClassifyDirEntry classifies a directory entry already obtained from
// os.ReadDir without issuing a redundant os.Lstat call.
func (c *TargetClassifier) ClassifyDirEntry(dir string, entry os.DirEntry) (EntryKind, string, error) {
	info, err := c.ClassifyDirEntryInfo(dir, entry)

	return info.Kind, info.Resolved, err
}

// ClassifyDirEntryInfo classifies a directory entry already obtained from
// os.ReadDir without issuing a redundant os.Lstat call, returning the
// EntryKind, canonical resolved path, and raw symlink target.
func (c *TargetClassifier) ClassifyDirEntryInfo(dir string, entry os.DirEntry) (TargetEntryInfo, error) {
	if dir == "" {
		return TargetEntryInfo{Kind: EntryMissing}, errors.New("classify target entry: dir must not be empty")
	}

	if entry == nil {
		return TargetEntryInfo{Kind: EntryMissing}, errors.New("classify target entry: dir entry must not be nil")
	}

	mode := entry.Type()
	if mode&os.ModeSymlink == 0 {
		if mode.IsDir() {
			return TargetEntryInfo{Kind: EntryUnmanagedDir}, nil
		}

		return TargetEntryInfo{Kind: EntryUnmanagedFile}, nil
	}

	cleanEntry := filepath.Clean(filepath.Join(dir, entry.Name()))

	return c.classifySymlinkTarget(cleanEntry, true)
}

// ClassifyTargetEntry inspects entryPath via os.Lstat and a single-hop
// os.Readlink without dereferencing the final skill segment, so linked skills
// in storeDir remain classified as managed. It returns the EntryKind, the
// canonical store target path for EntryManaged* kinds (or the raw Readlink
// target for EntryUnmanagedSymlink, and "" for non-symlinks), and any
// unexpected I/O error.
func ClassifyTargetEntry(entryPath, storeDir string) (EntryKind, string, error) {
	if entryPath == "" {
		return EntryMissing, "", errors.New("classify target entry: entry path must not be empty")
	}

	classifier, err := NewTargetClassifier(storeDir)
	if err != nil {
		return EntryMissing, "", err
	}

	return classifier.ClassifyEntry(entryPath)
}

// classifySymlinkTarget resolves a single symlink hop against the pre-resolved
// storeDir without dereferencing the final skill segment, distinguishing
// managed, wrong-dest, dangling, and unmanaged symlinks while preserving the
// raw os.Readlink target.
func (c *TargetClassifier) classifySymlinkTarget(cleanEntry string, missingOnNotExist bool) (TargetEntryInfo, error) {
	rawTarget, err := os.Readlink(cleanEntry)
	if err != nil {
		if missingOnNotExist && errors.Is(err, fs.ErrNotExist) {
			return TargetEntryInfo{Kind: EntryMissing}, nil
		}

		return TargetEntryInfo{Kind: EntryUnmanagedSymlink}, fmt.Errorf("readlink %s: %w", cleanEntry, err)
	}

	absEntry := cleanEntry
	if !filepath.IsAbs(absEntry) {
		absEntry, err = filepath.Abs(cleanEntry)
		if err != nil {
			return TargetEntryInfo{Kind: EntryUnmanagedSymlink, RawTarget: rawTarget}, fmt.Errorf("abs %s: %w", cleanEntry, err)
		}
	}

	resolved := rawTarget
	if !filepath.IsAbs(resolved) {
		// Canonicalize the symlink's parent directory before joining a relative
		// target so ancestor symlinks (e.g. /var -> /private/var) match OS
		// resolution rather than lexical .. collapsing.
		entryParent := c.canonicalParent(filepath.Dir(absEntry))
		resolved = filepath.Join(entryParent, resolved)
	}

	resolved = filepath.Clean(resolved)
	targetParent := filepath.Dir(resolved)
	targetName := filepath.Base(resolved)

	// Fast-path absolute/cleaned targets whose parent already matches the
	// canonical or cleaned store path without invoking EvalSymlinks.
	canonParent := c.canonicalParent(targetParent)

	// Compare only the parent directory against storeDir (never EvalSymlinks on
	// targetName) so linked skills inside storeDir remain classified as managed.
	pointsToStore := canonParent == c.canonStore || targetParent == c.cleanStore
	if !pointsToStore {
		return TargetEntryInfo{
			Kind:      EntryUnmanagedSymlink,
			Resolved:  rawTarget,
			RawTarget: rawTarget,
		}, nil
	}

	resolvedCanon := filepath.Join(canonParent, targetName)
	if targetName != filepath.Base(absEntry) {
		return TargetEntryInfo{
			Kind:      EntryManagedWrongDest,
			Resolved:  resolvedCanon,
			RawTarget: rawTarget,
		}, nil
	}

	// Use Stat (not Lstat) so both a missing store entry and a linked skill
	// whose external target was deleted are reported as EntryManagedDangling.
	if _, err := os.Stat(resolvedCanon); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return TargetEntryInfo{
				Kind:      EntryManagedDangling,
				Resolved:  resolvedCanon,
				RawTarget: rawTarget,
			}, nil
		}

		return TargetEntryInfo{
			Kind:      EntryManagedDangling,
			Resolved:  resolvedCanon,
			RawTarget: rawTarget,
		}, fmt.Errorf("stat managed target %s: %w", resolvedCanon, err)
	}

	return TargetEntryInfo{
		Kind:      EntryManaged,
		Resolved:  resolvedCanon,
		RawTarget: rawTarget,
	}, nil
}

// canonicalParent returns the canonical path of dir, fast-pathing store paths
// and caching other parent directories for the lifetime of c.
func (c *TargetClassifier) canonicalParent(dir string) string {
	if dir == c.canonStore || dir == c.cleanStore {
		return c.canonStore
	}

	if cached, ok := c.parentCache[dir]; ok {
		return cached
	}

	canon := c.canonicalize(dir)
	c.parentCache[dir] = canon

	return canon
}

// UnlinkOnly removes the symbolic link at path without traversing into or
// modifying its target. It returns ErrNotSymlink if path is not a symlink.
func UnlinkOnly(path string) error {
	if path == "" {
		return errors.New("unlink only: path must not be empty")
	}

	// Clean before Lstat so a trailing separator cannot dereference the link.
	cleanPath := filepath.Clean(path)

	info, err := os.Lstat(cleanPath)
	if err != nil {
		return fmt.Errorf("lstat %s: %w", cleanPath, err)
	}

	if info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("%w: %s", ErrNotSymlink, cleanPath)
	}

	if err := os.Remove(cleanPath); err != nil {
		return fmt.Errorf("unlink %s: %w", cleanPath, err)
	}

	return nil
}

// absClean returns a best-effort absolute, lexically cleaned path.
func absClean(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}

	return filepath.Clean(abs)
}

// CanonicalPath resolves the longest existing ancestor of path via
// filepath.EvalSymlinks and re-appends any missing trailing segments so paths
// under symlinked ancestors (such as /var -> /private/var) compare identically
// even when the leaf does not yet exist.
func CanonicalPath(dir string) string {
	cur := absClean(dir)

	var tail []string

	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			out := absClean(resolved)
			for _, part := range slices.Backward(tail) {
				out = filepath.Join(out, part)
			}

			return filepath.Clean(out)
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return absClean(dir)
		}

		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// CanonicalParentPath canonicalizes the parent directory of path via
// CanonicalPath without dereferencing path itself, preserving leaf symlink
// identity.
func CanonicalParentPath(path string) string {
	cleaned := absClean(path)
	parent := filepath.Dir(cleaned)

	if parent == cleaned {
		return cleaned
	}

	return filepath.Join(CanonicalPath(parent), filepath.Base(cleaned))
}
