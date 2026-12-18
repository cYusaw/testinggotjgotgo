// File tokens.go implements deterministic token estimation shared across
// budget, inspection, and interactive views.

package skill

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
)

// EstimateTokens estimates the token count for nBytes of UTF-8 text using
// ceil(nBytes / 4). Non-positive byte lengths return 0.
func EstimateTokens(nBytes int) int {
	if nBytes <= 0 {
		return 0
	}

	return (nBytes-1)/4 + 1
}

// EstimateMetadataTokens estimates the metadata token overhead for a skill's
// extracted frontmatter name and description using
// ceil(len(utf8(name + "\n" + description)) / 4).
//
// When both name and description are empty (for example, when frontmatter is
// missing or invalid), it returns 0.
func EstimateMetadataTokens(name, description string) int {
	if name == "" && description == "" {
		return 0
	}

	return EstimateTokens(len(name) + 1 + len(description))
}

// EstimateBodyTokens estimates the token count of SKILL.md body bytes using
// ceil(len(body) / 4).
func EstimateBodyTokens(body []byte) int {
	return EstimateTokens(len(body))
}

// EstimateReferencesTokens walks references/ inside skillDir using os.Root
// containment and returns the estimated token count over all regular files
// under references/. If references/ does not exist, it returns 0, nil.
func EstimateReferencesTokens(skillDir string) (int, error) {
	root, err := os.OpenRoot(skillDir)
	if err != nil {
		return 0, fmt.Errorf("open skill directory %s: %w", skillDir, err)
	}
	defer func() { _ = root.Close() }()

	ok, err := hasContainedDir(root, "references")
	if err != nil {
		return 0, fmt.Errorf("stat references in %s: %w", skillDir, err)
	}

	if !ok {
		return 0, nil
	}

	totalBytes, err := sumReferenceBytes(root)
	if err != nil {
		return 0, fmt.Errorf("walk references in %s: %w", skillDir, err)
	}

	if totalBytes > math.MaxInt-3 {
		return 0, fmt.Errorf("references size in %s exceeds maximum supported byte count", skillDir)
	}

	return EstimateTokens(int(totalBytes)), nil
}

// sumReferenceBytes sums the byte lengths of all regular files (and valid
// internal regular-file symlinks) under references/ inside root. Dangling or
// escaping symlinks are safely skipped rather than failing budget estimation.
func sumReferenceBytes(root *os.Root) (int64, error) {
	var totalBytes int64

	err := fs.WalkDir(root.FS(), "references", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() {
			return nil
		}

		isSymlink := d.Type()&fs.ModeSymlink != 0

		size, err := regularFileSize(root, path, isSymlink)
		if err != nil {
			return err
		}

		totalBytes += size

		return nil
	})
	if err != nil {
		return 0, err
	}

	return totalBytes, nil
}

// regularFileSize returns the byte length of path inside root if it resolves
// to a regular file within root. Dangling or escaping symlinks return 0, nil.
func regularFileSize(root *os.Root, path string, isSymlink bool) (int64, error) {
	info, err := root.Stat(path)
	if err != nil {
		if isSymlink {
			return 0, nil
		}

		return 0, err
	}

	if !info.Mode().IsRegular() || info.Size() < 0 {
		return 0, nil
	}

	return info.Size(), nil
}

// hasContainedDir reports whether name exists inside root as a directory
// (or a contained symlink to a directory), safely returning (false, nil) when
// absent, non-directory, or a dangling/escaping symlink.
func hasContainedDir(root *os.Root, name string) (bool, error) {
	linfo, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, err
	}

	if linfo.Mode()&os.ModeSymlink != 0 {
		info, statErr := root.Stat(name)

		return statErr == nil && info.IsDir(), nil
	}

	return linfo.IsDir(), nil
}
