// Package project implements ars project discovery, active-skill and
// profile-drift resolution, project registry maintenance, target symlink
// projection, Git ignore hygiene, and project initialization and target
// management.
package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/not-lucky/ars/internal/schema"
)

// ManifestFilename is the project manifest filename located at a project root.
const ManifestFilename = "ars.json"

var (
	// ErrNotInProject indicates that no ars.json manifest was found in the
	// starting directory or any ancestor directory.
	ErrNotInProject = errors.New("not inside an initialized ars project")

	// ErrManifestExists indicates that ars.json already exists and --force was
	// not specified.
	ErrManifestExists = errors.New("ars.json already exists")
)

// UnknownProfileError reports that a requested profile is not defined in
// config.json, optionally carrying fuzzy spelling suggestions.
type UnknownProfileError struct {
	Profile     string
	Suggestions []string
}

// Error implements the error interface.
func (e *UnknownProfileError) Error() string {
	return fmt.Sprintf("unknown profile %q", e.Profile)
}

// InvalidTargetError reports that a configured or requested target path failed
// validation.
type InvalidTargetError struct {
	Target string
	Err    error
}

// Error implements the error interface.
func (e *InvalidTargetError) Error() string {
	return fmt.Sprintf("invalid target path %q: %v", e.Target, e.Err)
}

// Unwrap returns the underlying validation error.
func (e *InvalidTargetError) Unwrap() error {
	return e.Err
}

// InvalidDirError reports that an explicit --dir path does not exist or is not
// a directory.
type InvalidDirError struct {
	Dir     string
	Message string
}

// Error implements the error interface.
func (e *InvalidDirError) Error() string {
	return e.Message
}

// FindProjectRoot walks upward from startDir (or the current working directory
// when startDir is empty) to find the nearest ancestor containing a regular
// ars.json file. In monorepos, the nearest manifest wins.
func FindProjectRoot(startDir string) (string, error) {
	dir := startDir
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get working directory: %w", err)
		}

		dir = wd
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve directory %q: %w", dir, err)
	}

	cur := filepath.Clean(absDir)

	for {
		manifestPath := filepath.Join(cur, ManifestFilename)

		info, err := os.Lstat(manifestPath)
		if err == nil {
			if info.Mode().IsRegular() {
				return cur, nil
			}

			if !info.IsDir() {
				return "", fmt.Errorf(
					"%s: %w: refusing to follow non-regular manifest",
					manifestPath,
					schema.ErrCorruptJSON,
				)
			}
		}

		isUnexpectedStatErr := err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission)
		if isUnexpectedStatErr {
			return "", fmt.Errorf("stat %s: %w", manifestPath, err)
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return "", ErrNotInProject
		}

		cur = parent
	}
}

// CanonicalRoot resolves dir to an absolute path and evaluates symlinks on the
// longest existing ancestor, re-appending any non-existent trailing segments.
func CanonicalRoot(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("canonical root: directory must not be empty")
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path %q: %w", dir, err)
	}

	return canonicalizeWithAncestors(filepath.Clean(absDir)), nil
}

// canonicalizeWithAncestors resolves symlinks along the longest existing
// ancestor of absPath and re-appends missing trailing components.
func canonicalizeWithAncestors(absPath string) string {
	cur := filepath.Clean(absPath)

	var tail []string

	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			out := filepath.Clean(resolved)
			for _, part := range slices.Backward(tail) {
				out = filepath.Join(out, part)
			}

			return filepath.Clean(out)
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(absPath)
		}

		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}
