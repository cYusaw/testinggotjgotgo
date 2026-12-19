// File projects.go implements read-only inspection of registered projects in
// ~/.ars/projects.json ("ars projects" / "ars project").

package inspect

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// ProjectStatus summarizes a single registered project entry.
type ProjectStatus struct {
	Path        string `json:"path"`
	LastSynced  string `json:"lastSynced"`
	Exists      bool   `json:"exists"`
	Valid       bool   `json:"valid"`
	ActiveCount int    `json:"activeCount"`
	InSync      bool   `json:"inSync"`
}

// ProjectsResult holds all registered project statuses and whether any stale
// or invalid entries were found.
type ProjectsResult struct {
	Projects   []ProjectStatus `json:"projects"`
	HasStale   bool            `json:"-"`
	HasInvalid bool            `json:"-"`
}

// Projects reads ~/.ars/projects.json and evaluates each registered project's
// existence, manifest validity, active skill count, and sync status without
// ever aborting on missing or corrupt project entries.
func Projects(ctx context.Context, homeDir string) (ProjectsResult, error) {
	if err := ctx.Err(); err != nil {
		return ProjectsResult{}, err
	}

	cfg, lockFile, err := loadLibraryConfigAndLock(homeDir)
	if err != nil {
		return ProjectsResult{}, err
	}

	projectsPath := filepath.Join(homeDir, project.ProjectsFilename)

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		return ProjectsResult{}, fmt.Errorf("load projects registry: %w", err)
	}

	if len(pf.Projects) == 0 {
		return ProjectsResult{Projects: []ProjectStatus{}}, nil
	}

	roots := slices.Sorted(maps.Keys(pf.Projects))
	out := ProjectsResult{
		Projects: make([]ProjectStatus, 0, len(roots)),
	}

	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return ProjectsResult{}, err
		}

		entry := pf.Projects[root]

		status, err := inspectRegisteredProject(ctx, homeDir, root, entry.LastSynced, cfg, lockFile)
		if err != nil {
			return ProjectsResult{}, err
		}

		if !status.Exists {
			out.HasStale = true
		} else if !status.Valid {
			out.HasInvalid = true
		}

		out.Projects = append(out.Projects, status)
	}

	return out, nil
}

// inspectRegisteredProject checks a single project root and evaluates its
// manifest and sync predicate without returning errors for missing or corrupt
// project files.
func inspectRegisteredProject(
	ctx context.Context,
	homeDir, root, lastSynced string,
	cfg *schema.Config,
	lockFile *schema.LockFile,
) (ProjectStatus, error) {
	status := ProjectStatus{
		Path:       root,
		LastSynced: lastSynced,
	}

	dirInfo, dirErr := os.Stat(root)
	if dirErr != nil || !dirInfo.IsDir() {
		return status, nil //nolint:nilerr // missing project directory is reported as Exists=false
	}

	manifestPath := filepath.Join(root, project.ManifestFilename)
	if _, statErr := os.Lstat(manifestPath); statErr != nil {
		return status, nil //nolint:nilerr // missing ars.json is reported as Exists=false
	}

	status.Exists = true

	manifest, err := schema.LoadManifest(manifestPath)
	if err != nil {
		return status, nil //nolint:nilerr // corrupt ars.json is reported as Valid=false
	}

	status.Valid = true

	res := project.ResolveActive(manifest, cfg)
	status.ActiveCount = len(res.Active)

	details, err := evaluateProjectDrift(ctx, homeDir, root, manifest, res.Active, cfg, lockFile)
	if err != nil {
		if ctx.Err() != nil {
			return ProjectStatus{}, ctx.Err()
		}

		return status, nil
	}

	status.InSync = details.drift.InSync

	return status, nil
}
