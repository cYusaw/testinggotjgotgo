// File registry.go manages the advisory ~/.ars/projects.json registry and
// read-only project discovery helpers that skip stale or corrupt entries.

package project

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
)

// ProjectsFilename is the advisory project registry file under ARS_HOME.
const ProjectsFilename = schema.ProjectsFilename

// RegisteredProject pairs a valid canonical project root from projects.json
// with its loaded manifest and last-synced timestamp.
type RegisteredProject struct {
	Root       string
	Manifest   *schema.Manifest
	LastSynced string
}

// PreflightRegistry verifies that <homeDir>/projects.json (when present) is a
// regular, parseable registry file before mutating ars.json.
func PreflightRegistry(homeDir string) error {
	projectsPath := filepath.Join(homeDir, ProjectsFilename)

	info, err := os.Lstat(projectsPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("lstat projects registry: %w", err)
	}

	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf(
			"%s: %w: refusing to overwrite non-regular file",
			projectsPath,
			schema.ErrCorruptJSON,
		)
	}

	if _, err := schema.LoadProjectsFile(projectsPath); err != nil {
		return fmt.Errorf("load projects registry: %w", err)
	}

	return nil
}

// RegisterProject canonicalizes projectRoot and updates its lastSynced entry
// in <homeDir>/projects.json. Callers must hold the library lock.
func RegisterProject(homeDir, projectRoot string, now time.Time) error {
	return RegisterProjects(homeDir, []string{projectRoot}, now)
}

// RegisterProjects canonicalizes every root in projectRoots and updates their
// lastSynced entries in <homeDir>/projects.json in a single load/save cycle.
// Callers must hold the library lock.
func RegisterProjects(homeDir string, projectRoots []string, now time.Time) error {
	if len(projectRoots) == 0 {
		return nil
	}

	canonRoots := make([]string, 0, len(projectRoots))
	for _, projectRoot := range projectRoots {
		canonRoot, err := CanonicalRoot(projectRoot)
		if err != nil {
			return fmt.Errorf("canonicalize project root %q: %w", projectRoot, err)
		}

		canonRoots = append(canonRoots, canonRoot)
	}

	projectsPath := filepath.Join(homeDir, ProjectsFilename)

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		return fmt.Errorf("load projects registry: %w", err)
	}

	if now.IsZero() {
		now = time.Now().UTC()
	}

	ts := now.UTC().Format(time.RFC3339)
	for _, canonRoot := range canonRoots {
		entry := pf.Projects[canonRoot]
		entry.LastSynced = ts
		pf.Projects[canonRoot] = entry
	}

	if err := schema.SaveProjectsFile(projectsPath, pf); err != nil {
		return fmt.Errorf("save projects registry: %w", err)
	}

	return nil
}

// AllProjects reads <homeDir>/projects.json and returns all valid registered
// projects sorted by canonical root path. Deleted, inaccessible, or corrupt
// project manifests are skipped gracefully without failing the caller.
func AllProjects(homeDir string) ([]RegisteredProject, error) {
	valid, _, err := scanRegisteredProjects(homeDir)
	if err != nil {
		return nil, err
	}

	return valid, nil
}

// ReferenceIndex holds an in-memory map from active skill name to sorted
// canonical project roots alongside sorted stale registry entries, built from
// a single scan of projects.json and registered project manifests.
type ReferenceIndex struct {
	bySkill map[string][]string
	stale   []string
}

// LoadReferenceIndex scans <homeDir>/projects.json and every valid registered
// project manifest once, resolving active skills against cfg to build a
// reusable skill-to-projects index.
func LoadReferenceIndex(homeDir string, cfg *schema.Config) (*ReferenceIndex, error) {
	valid, stale, err := scanRegisteredProjects(homeDir)
	if err != nil {
		return nil, err
	}

	bySkill := make(map[string][]string)

	// scanRegisteredProjects returns valid projects sorted by unique canonical
	// root, so appending p.Root for each active skill keeps every slice sorted
	// and deduplicated without a second sort pass.
	for _, p := range valid {
		res := ResolveActive(p.Manifest, cfg)
		for _, skill := range res.Active {
			bySkill[skill] = append(bySkill[skill], p.Root)
		}
	}

	return &ReferenceIndex{
		bySkill: bySkill,
		stale:   stale,
	}, nil
}

// ReferencingProjects returns a sorted slice of canonical roots for all valid
// registered projects where skill is in the resolved active set. It always
// returns a non-nil slice.
func (idx *ReferenceIndex) ReferencingProjects(skill string) []string {
	if idx == nil {
		return []string{}
	}

	roots := idx.bySkill[skill]
	if len(roots) == 0 {
		return []string{}
	}

	return slices.Clone(roots)
}

// StaleProjects returns a sorted slice of canonical roots for stale registry
// entries whose directories or ars.json manifests no longer exist on disk. It
// always returns a non-nil slice.
func (idx *ReferenceIndex) StaleProjects() []string {
	if idx == nil || len(idx.stale) == 0 {
		return []string{}
	}

	return slices.Clone(idx.stale)
}

// ReferencingProjects returns the sorted canonical roots of all valid
// registered projects where skill is in the resolved active set.
func ReferencingProjects(homeDir, skill string, cfg *schema.Config) ([]string, error) {
	refs, _, err := ReferencingProjectsWithStale(homeDir, skill, cfg)
	if err != nil {
		return nil, err
	}

	return refs, nil
}

// ReferencingProjectsWithStale returns the sorted canonical roots of existing
// registered projects where skill is in the resolved active set, along with
// the sorted roots of stale registry entries whose directories or ars.json
// manifests no longer exist on disk.
func ReferencingProjectsWithStale(homeDir, skill string, cfg *schema.Config) ([]string, []string, error) {
	idx, err := LoadReferenceIndex(homeDir, cfg)
	if err != nil {
		return nil, nil, err
	}

	return idx.ReferencingProjects(skill), idx.StaleProjects(), nil
}

// ProjectsUsingProfile returns the sorted canonical roots of all valid
// registered projects whose manifest attaches profile.
func ProjectsUsingProfile(homeDir, profile string) ([]string, error) {
	using, _, err := ProjectsUsingProfileWithStale(homeDir, profile)
	if err != nil {
		return nil, err
	}

	return using, nil
}

// ProjectsUsingProfileWithStale returns the sorted canonical roots of existing
// registered projects whose manifest attaches profile, along with the sorted
// roots of stale registry entries whose directories or ars.json manifests no
// longer exist on disk.
func ProjectsUsingProfileWithStale(homeDir, profile string) ([]string, []string, error) {
	valid, stale, err := scanRegisteredProjects(homeDir)
	if err != nil {
		return nil, nil, err
	}

	using := make([]string, 0)

	for _, p := range valid {
		if slices.Contains(p.Manifest.Profiles, profile) {
			using = append(using, p.Root)
		}
	}

	return using, stale, nil
}

// scanRegisteredProjects loads projects.json and classifies entries into valid
// projects (sorted by root) and stale entries whose directories or ars.json
// files no longer exist on disk. Corrupt or inaccessible manifests are skipped.
func scanRegisteredProjects(homeDir string) ([]RegisteredProject, []string, error) {
	projectsPath := filepath.Join(homeDir, ProjectsFilename)

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		return nil, nil, fmt.Errorf("load projects registry: %w", err)
	}

	roots := slices.Sorted(maps.Keys(pf.Projects))
	valid := make([]RegisteredProject, 0, len(roots))
	stale := make([]string, 0)

	for _, root := range roots {
		info, statErr := os.Stat(root)

		isStaleDir := errors.Is(statErr, fs.ErrNotExist) || (statErr == nil && !info.IsDir())
		if isStaleDir {
			stale = append(stale, root)

			continue
		}

		if statErr != nil {
			continue
		}

		manifestPath := filepath.Join(root, ManifestFilename)

		m, loadErr := schema.LoadManifest(manifestPath)
		if loadErr != nil {
			if errors.Is(loadErr, fs.ErrNotExist) {
				stale = append(stale, root)
			}

			continue
		}

		valid = append(valid, RegisteredProject{
			Root:       root,
			Manifest:   m,
			LastSynced: pf.Projects[root].LastSynced,
		})
	}

	return valid, stale, nil
}

// RegisteredProjectStatus classifies the on-disk state of a registered project.
type RegisteredProjectStatus int

const (
	// ProjectStatusValid indicates the project root and ars.json loaded cleanly.
	ProjectStatusValid RegisteredProjectStatus = iota
	// ProjectStatusStale indicates the project root or ars.json no longer exists.
	ProjectStatusStale
	// ProjectStatusRootUnreadable indicates os.Stat failed on the root with a non-ENOENT error.
	ProjectStatusRootUnreadable
	// ProjectStatusManifestUnreadable indicates os.Lstat failed on ars.json with a non-ENOENT error.
	ProjectStatusManifestUnreadable
	// ProjectStatusManifestCorrupt indicates schema.LoadManifest failed on ars.json.
	ProjectStatusManifestCorrupt
)

// RegisteredProjectInspection describes the on-disk status of one registered project.
type RegisteredProjectInspection struct {
	Status       RegisteredProjectStatus
	ManifestPath string
	Manifest     *schema.Manifest
	Err          error
}

// InspectRegisteredProject checks whether a registered project root and its
// ars.json manifest exist and load cleanly.
func InspectRegisteredProject(root string) RegisteredProjectInspection {
	manifestPath := filepath.Join(root, ManifestFilename)

	rootInfo, rootErr := os.Stat(root)
	if rootErr != nil {
		if errors.Is(rootErr, os.ErrNotExist) {
			return RegisteredProjectInspection{Status: ProjectStatusStale, ManifestPath: manifestPath, Err: rootErr}
		}

		return RegisteredProjectInspection{Status: ProjectStatusRootUnreadable, ManifestPath: manifestPath, Err: rootErr}
	}

	if !rootInfo.IsDir() {
		return RegisteredProjectInspection{Status: ProjectStatusStale, ManifestPath: manifestPath}
	}

	if _, err := os.Lstat(manifestPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RegisteredProjectInspection{Status: ProjectStatusStale, ManifestPath: manifestPath, Err: err}
		}

		return RegisteredProjectInspection{Status: ProjectStatusManifestUnreadable, ManifestPath: manifestPath, Err: err}
	}

	manifest, err := schema.LoadManifest(manifestPath)
	if err != nil {
		return RegisteredProjectInspection{Status: ProjectStatusManifestCorrupt, ManifestPath: manifestPath, Err: err}
	}

	return RegisteredProjectInspection{
		Status:       ProjectStatusValid,
		ManifestPath: manifestPath,
		Manifest:     manifest,
	}
}

// PruneStaleProjects reloads projects.json, deletes the specified project keys,
// and writes the updated registry atomically. Callers must hold the library lock.
func PruneStaleProjects(homeDir string, projectKeys []string) ([]string, error) {
	projectsPath := filepath.Join(homeDir, ProjectsFilename)

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		return nil, fmt.Errorf("reload projects registry: %w", err)
	}

	removed := make([]string, 0, len(projectKeys))
	for _, key := range projectKeys {
		delete(pf.Projects, key)
		removed = append(removed, key)
	}

	if err := schema.SaveProjectsFile(projectsPath, pf); err != nil {
		return nil, fmt.Errorf("save projects registry: %w", err)
	}

	return removed, nil
}

// CheckLinkedSkillStatus inspects a linked store entry and reports whether its
// symlink target is missing or points to a non-directory.
func CheckLinkedSkillStatus(storePath string, entry schema.LockEntry) (bool, string, bool, error) {
	if entry.Kind != schema.KindLinked {
		return false, "", false, nil
	}

	info, err := os.Lstat(storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "", false, nil
		}

		return false, "", false, fmt.Errorf("lstat store entry %s: %w", storePath, err)
	}

	if info.Mode()&os.ModeSymlink == 0 {
		return false, "", false, nil
	}

	target, _ := os.Readlink(storePath)

	targetInfo, statErr := os.Stat(storePath)
	if statErr == nil && targetInfo.IsDir() {
		return false, target, false, nil
	}

	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return false, "", false, fmt.Errorf("stat linked skill %s: %w", storePath, statErr)
	}

	return true, target, statErr == nil, nil
}

// IsGitSkillLocallyEdited reports whether a git-installed skill directory on
// disk has a content hash differing from its lock.json entry.
func IsGitSkillLocallyEdited(storePath string, entry schema.LockEntry) (bool, error) {
	if entry.Kind != schema.KindGit || entry.ContentHash == "" {
		return false, nil
	}

	info, err := os.Lstat(storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("lstat git skill %s: %w", storePath, err)
	}

	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, nil
	}

	actualHash, err := fsx.HashSkillDir(storePath)
	if err != nil {
		return false, fmt.Errorf("hash git skill %s: %w", storePath, err)
	}

	return actualHash != entry.ContentHash, nil
}
