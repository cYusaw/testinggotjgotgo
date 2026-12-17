// Package fsx provides OS-level filesystem safety primitives for ars:
// atomic file replacement, root-contained tree validation/copying/reading,
// deterministic SHA-256 skill directory hashing, unified directory diffs,
// cross-platform advisory file locks with holder diagnostics, and managed
// symlink classification.
package fsx

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// defaultPrivatePerm is the fallback mode for private library files when
	// perm == 0 and preserveMode is false.
	defaultPrivatePerm fs.FileMode = 0o600

	// defaultSharedPerm is the fallback mode (subject to umask) for shared
	// repository files when perm == 0 and preserveMode is true.
	defaultSharedPerm fs.FileMode = 0o644

	// tempOpenAttempts bounds O_EXCL retries on the extremely rare event of a
	// 64-bit random suffix collision.
	tempOpenAttempts = 16

	// tempRandomBytes is the entropy length (16 hex chars) for temp filenames.
	tempRandomBytes = 8
)

// WriteFileAtomic writes data to path atomically via a same-directory temporary
// file, fsync of the temp file (not the parent directory), and rename. It
// rejects empty paths, trailing path separators, and existing directories
// before creating any temp file.
//
// When perm == 0, it defaults to 0644 if preserveMode is true and 0600
// otherwise. When preserveMode is true and path already exists as a regular
// (non-symlink) file, its existing permission bits are preserved; existing
// symlinks are not dereferenced and are atomically replaced by rename. For new
// files with restricted permissions (no group/other bits), os.CreateTemp is
// used; for shared permissions (such as 0644), O_CREATE|O_EXCL|O_WRONLY is used
// with a random suffix so the OS applies the process umask naturally.
func WriteFileAtomic(path string, data []byte, perm fs.FileMode, preserveMode bool) error {
	if path == "" {
		return errors.New("write atomic: path must not be empty")
	}

	if strings.HasSuffix(path, "/") || strings.HasSuffix(path, string(filepath.Separator)) {
		return fmt.Errorf("write atomic: path %q refers to a directory", path)
	}

	existingPerm, hasExisting, err := existingFilePerm(path, preserveMode)
	if err != nil {
		return err
	}

	targetPerm := resolveAtomicPerm(perm, preserveMode)

	tmpFile, tmpPath, err := openAtomicTemp(filepath.Dir(path), filepath.Base(path), targetPerm, hasExisting)
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", path, err)
	}

	committed := false

	defer func() {
		if !committed {
			// Ensure read-only temp files (e.g. 0400/0444) can be removed on Windows.
			_ = os.Chmod(tmpPath, defaultPrivatePerm)
			_ = os.Remove(tmpPath)
		}
	}()

	if err := applyAtomicTempMode(tmpFile, path, targetPerm, existingPerm, hasExisting); err != nil {
		_ = tmpFile.Close()
		return err
	}

	if err := writeAndSync(tmpFile, data); err != nil {
		return fmt.Errorf("write temp file for %s: %w", path, err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp file to %s: %w", path, err)
	}

	committed = true

	return nil
}

// resolveAtomicPerm applies the default mode when perm == 0: 0644 when
// preserveMode is true, or 0600 when false.
func resolveAtomicPerm(perm fs.FileMode, preserveMode bool) fs.FileMode {
	if perm != 0 {
		return perm
	}

	if preserveMode {
		return defaultSharedPerm
	}

	return defaultPrivatePerm
}

// applyAtomicTempMode sets permissions on the newly created temp file:
// preserved modes are applied explicitly via Chmod, restricted modes other than
// 0600 (e.g. 0400) override os.CreateTemp's 0600, and shared modes are left
// untouched so the umask applied by OpenFile is respected.
func applyAtomicTempMode(f *os.File, path string, targetPerm, existingPerm fs.FileMode, hasExisting bool) error {
	if hasExisting {
		if err := f.Chmod(existingPerm); err != nil {
			return fmt.Errorf("preserve mode on temp file for %s: %w", path, err)
		}

		return nil
	}

	// os.CreateTemp always creates files with mode 0600; only Chmod when an
	// owner-only mode other than 0600 (such as 0400 or 0700) was requested.
	if targetPerm&0o077 == 0 && targetPerm != defaultPrivatePerm {
		if err := f.Chmod(targetPerm); err != nil {
			return fmt.Errorf("chmod temp file for %s: %w", path, err)
		}
	}

	return nil
}

// existingFilePerm inspects path via Lstat to reject directories and capture
// existing permission bits when preserveMode is enabled.
func existingFilePerm(path string, preserveMode bool) (fs.FileMode, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, false, nil
		}

		return 0, false, fmt.Errorf("lstat %s: %w", path, err)
	}

	if info.IsDir() {
		return 0, false, fmt.Errorf("write atomic: target %q is a directory", path)
	}

	// Do not preserve symlink mode bits (0777 on Linux) or dereference
	// the link; atomic rename replaces the symlink itself.
	if !preserveMode || info.Mode()&os.ModeSymlink != 0 {
		return 0, false, nil
	}

	return info.Mode().Perm(), true, nil
}

// openAtomicTemp creates a same-directory temp file. Existing-mode updates and
// restricted modes start private (0600) via os.CreateTemp to avoid any brief
// over-permissive window before Chmod; shared modes use O_EXCL with a random
// suffix so the process umask applies naturally without symlink races.
func openAtomicTemp(dir, base string, perm fs.FileMode, hasExisting bool) (*os.File, string, error) {
	if hasExisting || perm&0o077 == 0 {
		f, err := os.CreateTemp(dir, "."+base+".tmp-*")
		if err != nil {
			return nil, "", fmt.Errorf("os.CreateTemp: %w", err)
		}

		return f, f.Name(), nil
	}

	var raw [tempRandomBytes]byte

	for range tempOpenAttempts {
		if _, err := rand.Read(raw[:]); err != nil {
			return nil, "", fmt.Errorf("generate temp suffix: %w", err)
		}

		candidate := filepath.Join(dir, "."+base+".tmp-"+hex.EncodeToString(raw[:]))

		//nolint:gosec // candidate is strictly inside dir with a random suffix and O_EXCL prevents symlink races.
		f, err := os.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if err == nil {
			return f, candidate, nil
		}

		if !errors.Is(err, fs.ErrExist) {
			return nil, "", fmt.Errorf("open temp file: %w", err)
		}
	}

	return nil, "", errors.New("exhausted unique temp file attempts")
}

// writeAndSync writes data, flushes it to storage with f.Sync, and closes f,
// joining any close error on failure.
func writeAndSync(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		closeErr := f.Close()
		return errors.Join(err, closeErr)
	}

	if err := f.Sync(); err != nil {
		closeErr := f.Close()
		return errors.Join(err, closeErr)
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	return nil
}
