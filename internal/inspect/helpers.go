// Package inspect implements read-only inspection views over the ars library
// and initialized projects: list, show, status, and projects.
//
// All operations in this package are strictly read-only; they never acquire the
// library lock or mutate files on disk.
package inspect

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const (
	skillMDName = "SKILL.md"

	stateEnabled = "enabled"
	stateMuted   = "muted"
	stateNone    = "-"

	shortSHALen = 7
)

// UnknownSkillError reports a requested skill name that does not exist in the
// library, together with optional fuzzy suggestions.
type UnknownSkillError struct {
	Skill       string
	Suggestions []string
}

// Error implements error.
func (e *UnknownSkillError) Error() string {
	return fmt.Sprintf("unknown skill %q", e.Skill)
}

// DanglingLinkedSkillError reports a linked skill whose external target
// directory does not exist or is not a directory.
type DanglingLinkedSkillError struct {
	Skill  string
	Target string
}

// Error implements error.
func (e *DanglingLinkedSkillError) Error() string {
	if e.Target != "" {
		return fmt.Sprintf("linked skill %q points to missing target %q", e.Skill, e.Target)
	}

	return fmt.Sprintf("linked skill %q points to a missing target", e.Skill)
}

// MissingStoreDirError reports a skill recorded in lock.json whose directory
// is missing from ~/.ars/store/.
type MissingStoreDirError struct {
	Skill     string
	StorePath string
}

// Error implements error.
func (e *MissingStoreDirError) Error() string {
	return fmt.Sprintf("skill %q is missing from library store (%s)", e.Skill, e.StorePath)
}

// InvalidSkillFileError reports an invalid, missing, non-regular, or escaping
// relative path requested via --file or --readme.
type InvalidSkillFileError struct {
	Skill   string
	RelPath string
	Reason  string
	Err     error
}

// Error implements error.
func (e *InvalidSkillFileError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("skill %q file %q: %s", e.Skill, e.RelPath, e.Reason)
	}

	return fmt.Sprintf("skill %q file %q: %v", e.Skill, e.RelPath, e.Err)
}

// Unwrap returns the underlying filesystem or containment error.
func (e *InvalidSkillFileError) Unwrap() error {
	return e.Err
}

// InvalidFilterError reports an invalid or conflicting query/filter option.
type InvalidFilterError struct {
	Message string
	Hint    string
}

// Error implements error.
func (e *InvalidFilterError) Error() string {
	return e.Message
}

// FileEntry describes a single regular file or internal symlink within a skill
// directory.
type FileEntry struct {
	Path       string `json:"path"`
	SizeBytes  int64  `json:"sizeBytes"`
	Executable bool   `json:"executable"`
}

// storeDirPath returns <homeDir>/store.
func storeDirPath(homeDir string) string {
	return filepath.Join(homeDir, project.StoreDirName)
}

// loadLibraryConfigAndLock loads config.json and lock.json read-only.
func loadLibraryConfigAndLock(homeDir string) (*schema.Config, *schema.LockFile, error) {
	cfg, err := schema.LoadConfig(filepath.Join(homeDir, schema.ConfigFilename))
	if err != nil {
		return nil, nil, fmt.Errorf("load config: %w", err)
	}

	lockFile, err := schema.LoadLockFile(filepath.Join(homeDir, schema.LockFilename))
	if err != nil {
		return nil, nil, fmt.Errorf("load lockfile: %w", err)
	}

	return cfg, lockFile, nil
}

// DiscoverLibrarySkills returns the sorted union of valid skill names recorded
// in lockFile and entries present in storeDir.
func DiscoverLibrarySkills(storeDir string, lockFile *schema.LockFile) ([]string, error) {
	return discoverLibrarySkills(storeDir, lockFile, true)
}

// DiscoverAllLibrarySkills returns the sorted union of skill names recorded in
// lockFile and all non-dotfile entries present in storeDir, including entries
// whose directory names fail skill-name validation (used by lint).
func DiscoverAllLibrarySkills(storeDir string, lockFile *schema.LockFile) ([]string, error) {
	return discoverLibrarySkills(storeDir, lockFile, false)
}

func discoverLibrarySkills(storeDir string, lockFile *schema.LockFile, validateNames bool) ([]string, error) {
	seen := make(map[string]struct{})

	if lockFile != nil {
		for name := range lockFile.Skills {
			seen[name] = struct{}{}
		}
	}

	entries, err := os.ReadDir(storeDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read store directory %s: %w", storeDir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if validateNames {
			if naming.ValidateSkillName(name) == nil {
				seen[name] = struct{}{}
			}

			continue
		}

		if strings.HasPrefix(name, ".") {
			continue
		}

		seen[name] = struct{}{}
	}

	if len(seen) == 0 {
		return []string{}, nil
	}

	return slices.Sorted(maps.Keys(seen)), nil
}

// formatVersion formats a skill's human and JSON version string.
func formatVersion(entry schema.LockEntry, hasEntry, locallyEdited bool) string {
	if !hasEntry {
		return string(schema.KindLocal)
	}

	if entry.Kind != schema.KindGit {
		return string(entry.Kind)
	}

	shortSHA := entry.Commit
	if len(shortSHA) > shortSHALen {
		shortSHA = shortSHA[:shortSHALen]
	}

	var version string

	switch {
	case entry.Pinned && entry.Ref != "" && shortSHA != "":
		version = fmt.Sprintf("%s (%s)", entry.Ref, shortSHA)
	case entry.Pinned && entry.Ref != "":
		version = entry.Ref
	case shortSHA != "":
		version = shortSHA
	default:
		version = string(schema.KindGit)
	}

	if locallyEdited {
		version += "*"
	}

	return version
}

// isLocallyEdited reports whether a git skill's live store directory hash
// differs from the contentHash recorded in lock.json. Missing or non-directory
// entries return (false, nil); unexpected stat or hashing errors are returned.
func isLocallyEdited(storePath string, entry schema.LockEntry) (bool, error) {
	return project.IsGitSkillLocallyEdited(storePath, entry)
}

// isDanglingLinked reports whether a linked skill's store symlink points to a
// missing or non-directory external path, along with its raw link target.
func isDanglingLinked(storePath string, entry schema.LockEntry) (bool, string, error) {
	broken, rawTarget, _, err := project.CheckLinkedSkillStatus(storePath, entry)
	if err != nil {
		return false, "", err
	}

	if broken {
		return true, cmp.Or(rawTarget, entry.Path), nil
	}

	return false, rawTarget, nil
}

// readSkillMeta extracts description and token estimates from a skill directory.
// Missing store directories, dangling linked skills, missing SKILL.md files,
// and malformed frontmatter return zero metadata without failing; unexpected
// containment or I/O errors are returned.
func readSkillMeta(storePath string, dangling bool) (string, int, int, error) {
	return readSkillMetaWithReader(nil, storePath, "", dangling)
}

// readSkillMetaWithReader extracts description and token estimates using a
// shared StoreReader when available, falling back to per-skill containment
// reads otherwise.
func readSkillMetaWithReader(
	storeReader *fsx.StoreReader,
	storePath, skillName string,
	dangling bool,
) (string, int, int, error) {
	if dangling {
		return "", 0, 0, nil
	}

	var (
		data []byte
		err  error
	)

	if storeReader != nil {
		data, err = storeReader.ReadSkillFile(skillName, skillMDName)
	} else {
		data, err = fsx.ReadFileContained(storePath, skillMDName)
	}

	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", 0, 0, nil
		}

		return "", 0, 0, fmt.Errorf("read %s in %s: %w", skillMDName, storePath, err)
	}

	meta, err := skill.ParseSkillMDMeta(data)
	if err != nil {
		return "", 0, skill.EstimateBodyTokens(data), nil //nolint:nilerr // malformed frontmatter falls back to zero metadata and body tokens
	}

	metaTokens := skill.EstimateMetadataTokens(meta.Name, meta.Description)
	bodyTokens := skill.EstimateTokens(meta.BodyBytes)

	return meta.Description, metaTokens, bodyTokens, nil
}

// skillProfiles returns the sorted list of global profile names in cfg that
// contain skillName.
func skillProfiles(skillName string, cfg *schema.Config) []string {
	profiles := make([]string, 0)
	if cfg == nil || len(cfg.Profiles) == 0 {
		return profiles
	}

	for name, members := range cfg.Profiles {
		if slices.Contains(members, skillName) {
			profiles = append(profiles, name)
		}
	}

	slices.Sort(profiles)

	return profiles
}

// projectSkillState computes a skill's state ("enabled", "muted", or "-") and
// provenance string within an initialized project.
func projectSkillState(
	skillName string,
	m *schema.Manifest,
	activeSet map[string]struct{},
	provMap map[string][]string,
) (string, string) {
	if m == nil {
		return stateNone, ""
	}

	if slices.Contains(m.Disabled, skillName) {
		return stateMuted, stateMuted
	}

	if _, active := activeSet[skillName]; !active {
		return stateNone, ""
	}

	if profiles := provMap[skillName]; len(profiles) > 0 {
		parts := make([]string, 0, len(profiles))
		for _, p := range profiles {
			parts = append(parts, "profile:"+p)
		}

		return stateEnabled, strings.Join(parts, ",")
	}

	return stateEnabled, stateEnabled
}

// listSkillFiles enumerates non-noise regular files and internal symlinks in
// skillDir sorted lexicographically by POSIX relative path. Non-regular files
// (such as FIFOs or sockets) return fsx.ErrNotRegularFile.
func listSkillFiles(skillDir string) ([]FileEntry, error) {
	canonDir, err := filepath.EvalSymlinks(skillDir)
	if err != nil {
		return []FileEntry{}, err
	}

	info, err := os.Stat(canonDir)
	if err != nil || !info.IsDir() {
		return []FileEntry{}, fs.ErrNotExist
	}

	files := make([]FileEntry, 0)

	err = filepath.WalkDir(canonDir, func(path string, d fs.DirEntry, walkErr error) error {
		entry, include, err := buildSkillFileEntry(canonDir, path, d, walkErr)
		if err != nil {
			return err
		}

		if include {
			files = append(files, entry)
		}

		return nil
	})
	if err != nil {
		return []FileEntry{}, err
	}

	slices.SortFunc(files, func(a, b FileEntry) int {
		return cmp.Compare(a.Path, b.Path)
	})

	return files, nil
}

// buildSkillFileEntry converts one WalkDir entry into a FileEntry or skips it.
func buildSkillFileEntry(canonDir, path string, d fs.DirEntry, walkErr error) (FileEntry, bool, error) {
	if walkErr != nil {
		return FileEntry{}, false, walkErr
	}

	if path == canonDir {
		return FileEntry{}, false, nil
	}

	isSymlink := d.Type()&fs.ModeSymlink != 0
	if fsx.IsNoiseEntry(d.Name(), d.IsDir(), isSymlink) {
		if d.IsDir() {
			return FileEntry{}, false, fs.SkipDir
		}

		return FileEntry{}, false, nil
	}

	if d.IsDir() {
		return FileEntry{}, false, nil
	}

	rel, err := filepath.Rel(canonDir, path)
	if err != nil {
		return FileEntry{}, false, err
	}

	posixRel := filepath.ToSlash(rel)

	finfo, err := d.Info()
	if err != nil {
		return FileEntry{}, false, err
	}

	if !isSymlink && !finfo.Mode().IsRegular() {
		return FileEntry{}, false, fmt.Errorf("%w: %s", fsx.ErrNotRegularFile, posixRel)
	}

	return FileEntry{
		Path:       posixRel,
		SizeBytes:  finfo.Size(),
		Executable: !isSymlink && finfo.Mode()&0o111 != 0,
	}, true, nil
}
