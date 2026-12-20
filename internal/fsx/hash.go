// Deterministic SHA-256 content hashing and shared noise-filtered skill entry
// enumeration (reused by DiffDirs).
//
// Each entry is encoded with explicit type tags ("F" or "L"), NUL delimiters,
// normalized permissions (0644/0755), and byte length so distinct directory
// layouts cannot collide in the hash stream.

package fsx

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// hashEntry describes a single non-noise regular file or symlink discovered
// while walking a skill directory.
type hashEntry struct {
	relPath   string
	fullPath  string
	isSymlink bool
	mode      fs.FileMode
}

// HashSkillDir computes a deterministic sha256:<hex> content hash over all
// non-noise regular files and internal symbolic links in dir, sorted
// lexicographically by POSIX-normalized relative path. The root dir is
// canonicalized if symlinked, empty directories are ignored, and non-regular
// files return ErrNotRegularFile. Regular files hash their relative path,
// normalized mode (0755 or 0644), size, and bytes; symbolic links hash their
// relative path and normalized target string without dereferencing.
func HashSkillDir(dir string) (string, error) {
	entries, err := collectSkillEntries(dir)
	if err != nil {
		return "", err
	}

	h := sha256.New()

	for _, entry := range entries {
		if err := hashSingleEntry(h, entry); err != nil {
			return "", err
		}
	}

	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// collectSkillEntries walks dir (shared by HashSkillDir and DiffDirs), skipping
// OS/Python/Git noise entries and directories, rejecting non-regular files with
// ErrNotRegularFile, and returning entries sorted by POSIX relative path.
func collectSkillEntries(dir string) ([]hashEntry, error) {
	// Resolve the root directory itself so callers passing a symlinked skill
	// directory (such as a linked store entry) still walk its contents.
	canonDir, err := resolveCanonicalDir(dir)
	if err != nil {
		return nil, err
	}

	var entries []hashEntry

	err = filepath.WalkDir(canonDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if path == canonDir {
			return nil
		}

		if IsNoiseEntry(d.Name(), d.IsDir(), d.Type()&fs.ModeSymlink != 0) {
			if d.IsDir() {
				return fs.SkipDir
			}

			return nil
		}

		if d.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(canonDir, path)
		if err != nil {
			return fmt.Errorf("relative path for %s: %w", path, err)
		}

		posixRel := filepath.ToSlash(rel)

		if d.Type()&fs.ModeSymlink != 0 {
			entries = append(entries, hashEntry{
				relPath:   posixRel,
				fullPath:  path,
				isSymlink: true,
			})

			return nil
		}

		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", path, err)
		}

		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: %s", ErrNotRegularFile, posixRel)
		}

		entries = append(entries, hashEntry{
			relPath:  posixRel,
			fullPath: path,
			mode:     normalizeExecMode(info.Mode()),
		})

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk skill directory %s: %w", dir, err)
	}

	slices.SortFunc(entries, func(a, b hashEntry) int {
		return cmp.Compare(a.relPath, b.relPath)
	})

	return entries, nil
}

// hashSingleEntry writes one domain-separated record into w:
//   - Symlink: "L\x00<posixRel>\x00<normTarget>\x00"
//   - Regular file: "F\x00<posixRel>\x00<0644|0755>\x00<size>\x00<bytes>\x00"
//
// NUL delimiters, type tags, and explicit byte length prevent boundary
// ambiguity between paths, modes, and file contents.
func hashSingleEntry(w io.Writer, entry hashEntry) error {
	if entry.isSymlink {
		target, err := os.Readlink(entry.fullPath)
		if err != nil {
			return fmt.Errorf("readlink %s: %w", entry.relPath, err)
		}

		normTarget := filepath.ToSlash(filepath.Clean(target))
		_, err = fmt.Fprintf(w, "L\x00%s\x00%s\x00", entry.relPath, normTarget)

		return err
	}

	f, err := os.Open(entry.fullPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", entry.relPath, err)
	}

	defer func() {
		_ = f.Close()
	}()

	// Re-stat the opened FD to prevent TOCTOU swaps to non-regular files and
	// ensure the framed size and mode match the opened file.
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", entry.relPath, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrNotRegularFile, entry.relPath)
	}

	modeStr := "0644"
	if normalizeExecMode(info.Mode()) == skillExecPerm {
		modeStr = "0755"
	}

	if _, err := fmt.Fprintf(w, "F\x00%s\x00%s\x00%d\x00", entry.relPath, modeStr, info.Size()); err != nil {
		return err
	}

	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("hash %s: %w", entry.relPath, err)
	}

	_, err = io.WriteString(w, "\x00")

	return err
}

// IsNoiseEntry reports whether an entry is platform/build detritus (.git,
// __pycache__, .DS_Store, Thumbs.db, macOS AppleDouble ._*, *.pyc) that should
// not affect skill content hashes or diffs.
func IsNoiseEntry(name string, isDir, isSymlink bool) bool {
	if name == ".git" {
		// Skip .git directories and regular worktree pointer files, but never
		// skip a .git symlink so tree validation and hashing stay honest.
		return !isSymlink
	}

	if isDir {
		return name == "__pycache__"
	}

	if name == ".DS_Store" || name == "Thumbs.db" {
		return true
	}

	return strings.HasPrefix(name, "._") || strings.HasSuffix(name, ".pyc")
}
