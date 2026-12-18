// File registry.go manages the advisory ~/.ars/projects.json registry and
// read-only project discovery helpers that skip stale or corrupt entries.

package project

import (
	"ars/internal/schema"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// ProjectsFilename is the advisory project registry file under ARS_HOME.
const ProjectsFilename = "projects.json"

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
	canonRoot, err := CanonicalRoot(projectRoot)
	if err != nil {
		return fmt.Errorf("canonicalize project root %q: %w", projectRoot, err)
	}

	projectsPath := filepath.Join(homeDir, ProjectsFilename)

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		return fmt.Errorf("load projects registry: %w", err)
	}

	if now.IsZero() {
		now = time.Now().UTC()
	}

	entry := pf.Projects[canonRoot]
	entry.LastSynced = now.UTC().Format(time.RFC3339)
	pf.Projects[canonRoot] = entry

	if err := schema.SaveProjectsFile(projectsPath, pf); err != nil {
		return fmt.Errorf("save projects registry: %w", err)
	}

	return nil
}

// AllProjects reads <homeDir>/projects.json and returns all valid registered
// projects sorted by canonical root path. Deleted, inaccessible, or corrupt
// project manifests are skipped gracefully without failing the caller.
func AllProjects(homeDir string) ([]RegisteredProject, error) {
	projectsPath := filepath.Join(homeDir, ProjectsFilename)

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		return nil, fmt.Errorf("load projects registry: %w", err)
	}

	roots := slices.Sorted(maps.Keys(pf.Projects))
	out := make([]RegisteredProject, 0, len(roots))

	for _, root := range roots {
		manifestPath := filepath.Join(root, ManifestFilename)

		m, err := schema.LoadManifest(manifestPath)
		if err != nil {
			continue
		}

		out = append(out, RegisteredProject{
			Root:       root,
			Manifest:   m,
			LastSynced: pf.Projects[root].LastSynced,
		})
	}

	return out, nil
}

// ReferencingProjects returns the sorted canonical roots of all valid
// registered projects where skill is in the resolved active set.
func ReferencingProjects(homeDir, skill string, cfg *schema.Config) ([]string, error) {
	projects, err := AllProjects(homeDir)
	if err != nil {
		return nil, err
	}

	out := make([]string, 0)

	for _, p := range projects {
		res := ResolveActive(p.Manifest, cfg)
		if slices.Contains(res.Active, skill) {
			out = append(out, p.Root)
		}
	}

	return out, nil
}

// ProjectsUsingProfile returns the sorted canonical roots of all valid
// registered projects whose manifest attaches profile.
func ProjectsUsingProfile(homeDir, profile string) ([]string, error) {
	projects, err := AllProjects(homeDir)
	if err != nil {
		return nil, err
	}

	out := make([]string, 0)

	for _, p := range projects {
		if slices.Contains(p.Manifest.Profiles, profile) {
			out = append(out, p.Root)
		}
	}

	return out, nil
}

// ProjectsUsingProfileWithStale returns the sorted canonical roots of existing
// registered projects whose manifest attaches profile, along with the sorted
// roots of stale registry entries whose directories or ars.json manifests no
// longer exist on disk.
func ProjectsUsingProfileWithStale(homeDir, profile string) ([]string, []string, error) {
	projectsPath := filepath.Join(homeDir, ProjectsFilename)

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		return nil, nil, fmt.Errorf("load projects registry: %w", err)
	}

	roots := slices.Sorted(maps.Keys(pf.Projects))
	using := make([]string, 0)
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

		if slices.Contains(m.Profiles, profile) {
			using = append(using, root)
		}
	}

	return using, stale, nil
}
