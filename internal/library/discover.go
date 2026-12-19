// File discover.go implements multi-skill discovery, candidate classification,
// and selector matching for local and fetched Git sources.

package library

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

// CandidateStatus classifies a discovered skill relative to the current store
// and lock.json.
type CandidateStatus string

const (
	// StatusNew indicates the store name is not currently installed.
	StatusNew CandidateStatus = "new"
	// StatusInstalled indicates the store already has the same source and content.
	StatusInstalled CandidateStatus = "installed"
	// StatusUpdateAvailable indicates the store has the same source with different content.
	StatusUpdateAvailable CandidateStatus = "update available"
	// StatusConflictDifferentSource indicates the store name is occupied by another source.
	StatusConflictDifferentSource CandidateStatus = "conflict: different source"
)

// DiscoverSourceInfo carries canonical source metadata used to classify
// discovered skills against existing lock.json entries.
type DiscoverSourceInfo struct {
	HomeDir       string
	Kind          gitx.SourceKind
	RepoURL       string
	BaseSubpath   string
	LocalRootPath string
}

// DiscoveredSkill describes a single skill directory found under a source root.
type DiscoveredSkill struct {
	StoreName       string
	DirName         string
	RelSubpath      string
	FullSubpath     string
	AbsDir          string
	FrontmatterName string
	Description     string
	ContentHash     string
	Status          CandidateStatus
	ExistingKind    schema.SkillKind
	FileCount       int
	TotalBytes      int64
	ExecutableFiles []string
	NormalizeErr    error
}

// DiscoverSkills walks rootDir to find skill directories containing SKILL.md,
// stopping descent into a directory once SKILL.md is found and skipping .git,
// node_modules, and .venv directories.
func DiscoverSkills(rootDir string, info DiscoverSourceInfo, lf *schema.LockFile) ([]DiscoveredSkill, error) {
	if rootDir == "" {
		return nil, errors.New("discovery root directory must not be empty")
	}

	if lf == nil {
		lf = schema.NewLockFile()
	}

	var candidates []DiscoveredSkill

	walkErr := filepath.WalkDir(rootDir, func(curPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if !d.IsDir() {
			return nil
		}

		if curPath != rootDir && isDiscoverySkippedDir(d.Name()) {
			return filepath.SkipDir
		}

		hasMD, mdErr := dirHasSkillMD(curPath)
		if mdErr != nil {
			return mdErr
		}

		if !hasMD {
			return nil
		}

		cand, buildErr := buildDiscoveredSkill(rootDir, curPath, info, lf)
		if buildErr != nil {
			return buildErr
		}

		candidates = append(candidates, cand)

		// Stop descending once SKILL.md is found to avoid nested example skills.
		return filepath.SkipDir
	})
	if walkErr != nil {
		return nil, fmt.Errorf("discover skills in %q: %w", rootDir, walkErr)
	}

	slices.SortFunc(candidates, func(a, b DiscoveredSkill) int {
		if c := cmp.Compare(a.RelSubpath, b.RelSubpath); c != 0 {
			return c
		}

		return cmp.Compare(a.StoreName, b.StoreName)
	})

	return candidates, nil
}

// SelectDiscoveredSkills filters discovered candidates using explicit
// selectors (--skill or skills.sh 3rd segment) or --all. Selectors are
// enforced even when only one skill was discovered.
func SelectDiscoveredSkills(
	candidates []DiscoveredSkill,
	selectors []string,
	selectAll bool,
) ([]DiscoveredSkill, error) {
	if len(selectors) > 0 && selectAll {
		return nil, &SelectorFlagConflictError{}
	}

	if selectAll {
		return slices.Clone(candidates), nil
	}

	if len(selectors) == 0 {
		if len(candidates) == 1 {
			return slices.Clone(candidates), nil
		}

		return nil, &SelectorRequiredError{Candidates: candidateLabels(candidates)}
	}

	available := candidateLabels(candidates)
	selected := make([]DiscoveredSkill, 0, len(selectors))
	seen := make(map[string]struct{}, len(selectors))

	for _, rawSel := range selectors {
		matches := matchCandidateSelector(candidates, rawSel)
		if len(matches) == 0 {
			return nil, &SkillSelectorError{
				Selector:  rawSel,
				Available: available,
			}
		}

		if len(matches) > 1 {
			relPaths := make([]string, 0, len(matches))
			for _, m := range matches {
				relPaths = append(relPaths, cmp.Or(m.RelSubpath, m.DirName))
			}

			return nil, &SkillSelectorError{
				Selector: rawSel,
				Matches:  relPaths,
			}
		}

		m := matches[0]
		if _, dup := seen[m.AbsDir]; dup {
			continue
		}

		seen[m.AbsDir] = struct{}{}
		selected = append(selected, m)
	}

	return selected, nil
}

// isDiscoverySkippedDir reports whether a directory name should be skipped
// during multi-skill discovery.
func isDiscoverySkippedDir(name string) bool {
	return name == ".git" || name == "node_modules" || name == ".venv" ||
		strings.HasPrefix(name, ".ars-move-bak-") ||
		strings.HasPrefix(name, ".ars-adopt-bak-")
}

// dirHasSkillMD reports whether dir directly contains a SKILL.md regular file
// or symlink (symlinks are later validated by fsx.ValidateSkillTree).
func dirHasSkillMD(dir string) (bool, error) {
	info, err := os.Lstat(filepath.Join(dir, skillMDFilename))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("stat %s in %q: %w", skillMDFilename, dir, err)
	}

	if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return true, nil
	}

	return false, nil
}

// buildDiscoveredSkill collects metadata, stats, hash, and collision status
// for a single discovered skill directory.
func buildDiscoveredSkill(
	rootDir, skillDir string,
	info DiscoverSourceInfo,
	lf *schema.LockFile,
) (DiscoveredSkill, error) {
	rel, err := filepath.Rel(rootDir, skillDir)
	if err != nil {
		return DiscoveredSkill{}, fmt.Errorf("relative path for %q: %w", skillDir, err)
	}

	relSubpath := ""
	if rel != "." {
		relSubpath = filepath.ToSlash(rel)
	}

	fullSubpath := joinPOSIXSubpath(info.BaseSubpath, relSubpath)
	dirName := deriveSkillDirName(skillDir, relSubpath, info)

	storeName, normErr := naming.NormalizeSkillName(dirName)
	fmName, desc := readSkillFrontmatterBestEffort(skillDir)

	fileCount, totalBytes, execFiles, statErr := collectSkillStats(skillDir)
	if statErr != nil {
		return DiscoveredSkill{}, statErr
	}

	contentHash, hashErr := fsx.HashSkillDir(skillDir)
	if hashErr != nil {
		// Hashing may fail on invalid trees (e.g. broken internal files); leave
		// empty so ValidateSkillTree surfaces the authoritative safety error.
		contentHash = ""
	}

	status, existingKind, classErr := classifyCandidate(storeName, contentHash, fullSubpath, skillDir, info, lf)
	if classErr != nil {
		return DiscoveredSkill{}, classErr
	}

	return DiscoveredSkill{
		StoreName:       storeName,
		DirName:         dirName,
		RelSubpath:      relSubpath,
		FullSubpath:     fullSubpath,
		AbsDir:          skillDir,
		FrontmatterName: fmName,
		Description:     desc,
		ContentHash:     contentHash,
		Status:          status,
		ExistingKind:    existingKind,
		FileCount:       fileCount,
		TotalBytes:      totalBytes,
		ExecutableFiles: execFiles,
		NormalizeErr:    normErr,
	}, nil
}

// deriveSkillDirName resolves the original directory name for a discovered
// skill, avoiding temp staging directory names when a Git repo root itself is
// a single skill.
func deriveSkillDirName(skillDir, relSubpath string, info DiscoverSourceInfo) string {
	if relSubpath != "" {
		return path.Base(relSubpath)
	}

	if info.BaseSubpath != "" {
		return path.Base(info.BaseSubpath)
	}

	if info.Kind == gitx.SourceKindLocal && info.LocalRootPath != "" {
		return filepath.Base(info.LocalRootPath)
	}

	if info.Kind == gitx.SourceKindGit && info.RepoURL != "" {
		return repoNameFromURL(info.RepoURL)
	}

	return filepath.Base(skillDir)
}

// repoNameFromURL extracts the repository name segment from a Git URL.
func repoNameFromURL(rawURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	trimmed = strings.TrimSuffix(trimmed, ".git")

	if _, after, ok := strings.CutLast(trimmed, "/"); ok && after != "" {
		return after
	}

	if _, after, ok := strings.CutLast(trimmed, ":"); ok && after != "" {
		return after
	}

	return trimmed
}

// readSkillFrontmatterBestEffort extracts frontmatter name and one-line
// description from SKILL.md without failing discovery on malformed YAML.
func readSkillFrontmatterBestEffort(skillDir string) (string, string) {
	data, err := fsx.ReadFileContained(skillDir, skillMDFilename)
	if err != nil {
		return "", ""
	}

	parsed, err := skill.ParseSkillMD(data)
	if err != nil {
		return "", ""
	}

	desc := strings.Join(strings.Fields(parsed.Description), " ")

	return strings.TrimSpace(parsed.Name), desc
}

// collectSkillStats counts non-.git files, total bytes, and sorted executable
// relative paths inside skillDir for remote safety review summaries.
func collectSkillStats(skillDir string) (int, int64, []string, error) {
	var (
		fileCount  int
		totalBytes int64
		execFiles  = make([]string, 0)
	)

	err := filepath.WalkDir(skillDir, func(cur string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if cur == skillDir {
			return nil
		}

		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}

			return nil
		}

		if d.IsDir() {
			return nil
		}

		info, lstatErr := os.Lstat(cur)
		if lstatErr != nil {
			return lstatErr
		}

		fileCount++

		if info.Mode().IsRegular() {
			totalBytes += info.Size()
			if info.Mode()&0o111 != 0 {
				rel, relErr := filepath.Rel(skillDir, cur)
				if relErr == nil {
					execFiles = append(execFiles, filepath.ToSlash(rel))
				}
			}
		}

		return nil
	})
	if err != nil {
		return 0, 0, nil, fmt.Errorf("stat skill directory %q: %w", skillDir, err)
	}

	slices.Sort(execFiles)

	return fileCount, totalBytes, execFiles, nil
}

// classifyCandidate determines whether storeName is new, already installed
// with identical content, updateable from the same source, or conflicting with
// a different source.
func classifyCandidate(
	storeName, contentHash, fullSubpath, skillDir string,
	info DiscoverSourceInfo,
	lf *schema.LockFile,
) (CandidateStatus, schema.SkillKind, error) {
	if storeName == "" || info.HomeDir == "" {
		return StatusNew, "", nil
	}

	entry, inLock := lf.Skills[storeName]
	storePath := SkillStorePath(info.HomeDir, storeName)

	_, lstatErr := os.Lstat(storePath)
	if lstatErr != nil && !errors.Is(lstatErr, os.ErrNotExist) {
		return "", "", fmt.Errorf("lstat store skill %q: %w", storePath, lstatErr)
	}

	onDisk := lstatErr == nil

	if !inLock && !onDisk {
		return StatusNew, "", nil
	}

	if inLock && isSameSource(entry, info, fullSubpath, skillDir) {
		if onDisk && contentHash != "" && entry.ContentHash == contentHash {
			return StatusInstalled, entry.Kind, nil
		}

		return StatusUpdateAvailable, entry.Kind, nil
	}

	return StatusConflictDifferentSource, entry.Kind, nil
}

// isSameSource reports whether an existing lock entry originated from the same
// canonical Git repository + subpath or canonical local sourcePath.
func isSameSource(
	entry schema.LockEntry,
	info DiscoverSourceInfo,
	fullSubpath, skillDir string,
) bool {
	switch info.Kind {
	case gitx.SourceKindGit:
		if entry.Kind != schema.KindGit {
			return false
		}

		return gitx.CanonicalRepoURL(entry.Source) == gitx.CanonicalRepoURL(info.RepoURL) &&
			normalizePOSIXSubpath(entry.Subpath) == normalizePOSIXSubpath(fullSubpath)
	case gitx.SourceKindLocal:
		if entry.Kind != schema.KindLocal || entry.SourcePath == "" {
			return false
		}

		return canonicalLocalPathOrClean(entry.SourcePath) == canonicalLocalPathOrClean(skillDir)
	default:
		return false
	}
}

// matchCandidateSelector matches a --skill selector against directory
// basename, relative subpath, or SKILL.md frontmatter name.
func matchCandidateSelector(candidates []DiscoveredSkill, rawSel string) []DiscoveredSkill {
	sel := strings.TrimSpace(rawSel)
	cleanSel := normalizePOSIXSubpath(sel)

	var matches []DiscoveredSkill

	for _, c := range candidates {
		if c.DirName == sel ||
			(cleanSel != "" && c.RelSubpath == cleanSel) ||
			(c.FrontmatterName != "" && c.FrontmatterName == sel) {
			matches = append(matches, c)
		}
	}

	return matches
}

// candidateLabels returns display names for discovered candidates, preferring
// relative subpaths when basenames collide.
func candidateLabels(candidates []DiscoveredSkill) []string {
	dirCounts := make(map[string]int, len(candidates))
	for _, c := range candidates {
		dirCounts[c.DirName]++
	}

	labels := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if dirCounts[c.DirName] > 1 && c.RelSubpath != "" {
			labels = append(labels, c.RelSubpath)
		} else {
			labels = append(labels, cmp.Or(c.StoreName, c.DirName))
		}
	}

	return labels
}

// joinPOSIXSubpath joins two optional POSIX relative subpaths cleanly.
func joinPOSIXSubpath(base, rel string) string {
	b := normalizePOSIXSubpath(base)
	r := normalizePOSIXSubpath(rel)

	switch {
	case b == "":
		return r
	case r == "":
		return b
	default:
		return path.Join(b, r)
	}
}

// normalizePOSIXSubpath normalizes a relative POSIX path, treating empty and
// "." as empty.
func normalizePOSIXSubpath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" || trimmed == "." {
		return ""
	}

	cleaned := path.Clean(strings.ReplaceAll(trimmed, "\\", "/"))
	if cleaned == "." {
		return ""
	}

	return strings.TrimPrefix(cleaned, "/")
}

// canonicalLocalPathOrClean returns the canonical symlink-resolved absolute path
// when the directory exists, falling back to filepath.Clean otherwise.
func canonicalLocalPathOrClean(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}

	return filepath.Clean(p)
}
