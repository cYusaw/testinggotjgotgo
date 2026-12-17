// Package fsx provides OS-level filesystem safety, advisory locking, symlink
// classification, root-contained file operations, deterministic hashing, and
// unified directory diffs.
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
	defaultPrivatePerm fs.FileMode = 0o600
	defaultSharedPerm  fs.FileMode = 0o644
	tempOpenAttempts               = 16
	tempRandomBytes                = 8
)

// WriteFileAtomic writes data to path atomically via a same-directory temporary
// file, fsync, and rename. When preserveMode is true and path already exists as
// a non-symlink file, its existing permission bits are preserved. For new files
// with restricted permissions (no group/other bits), os.CreateTemp is used. For
// new files with shared permissions (such as 0644), O_CREATE|O_EXCL|O_WRONLY is
// used with a random suffix so the OS applies the process umask naturally.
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

func resolveAtomicPerm(perm fs.FileMode, preserveMode bool) fs.FileMode {
	if perm != 0 {
		return perm
	}

	if preserveMode {
		return defaultSharedPerm
	}

	return defaultPrivatePerm
}

func applyAtomicTempMode(f *os.File, path string, targetPerm, existingPerm fs.FileMode, hasExisting bool) error {
	if hasExisting {
		if err := f.Chmod(existingPerm); err != nil {
			return fmt.Errorf("preserve mode on temp file for %s: %w", path, err)
		}

		return nil
	}

	if targetPerm&0o077 == 0 && targetPerm != defaultPrivatePerm {
		if err := f.Chmod(targetPerm); err != nil {
			return fmt.Errorf("chmod temp file for %s: %w", path, err)
		}
	}

	return nil
}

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

	if !preserveMode || info.Mode()&os.ModeSymlink != 0 {
		return 0, false, nil
	}

	return info.Mode().Perm(), true, nil
}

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
