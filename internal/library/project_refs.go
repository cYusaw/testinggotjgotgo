// File project_refs.go defines optional read-only project-registry callbacks so
// library operations can enforce reference guards and report affected projects
// without importing internal/project.

package library

import "github.com/not-lucky/ars/internal/schema"

// ProjectRefs supplies optional read-only project-registry queries to library
// operations. Nil callbacks are treated as no project references.
type ProjectRefs struct {
	// PreflightRegistry validates projects.json readability and schemaVersion.
	PreflightRegistry func(homeDir string) error
	// ReferencingProjects returns registered project roots referencing skill.
	ReferencingProjects func(homeDir, skill string, cfg *schema.Config) ([]string, error)
	// ReferencingProjectsWithStale returns referencing project roots and stale
	// registry paths whose directories or manifests are missing.
	ReferencingProjectsWithStale func(homeDir, skill string, cfg *schema.Config) (refs, stale []string, err error)
}

func (p ProjectRefs) preflight(homeDir string) error {
	if p.PreflightRegistry == nil {
		return nil
	}

	return p.PreflightRegistry(homeDir)
}

func (p ProjectRefs) referencing(homeDir, skill string, cfg *schema.Config) ([]string, error) {
	if p.ReferencingProjects == nil {
		return nil, nil
	}

	return p.ReferencingProjects(homeDir, skill, cfg)
}

func (p ProjectRefs) referencingWithStale(homeDir, skill string, cfg *schema.Config) ([]string, []string, error) {
	if p.ReferencingProjectsWithStale == nil {
		return nil, nil, nil
	}

	return p.ReferencingProjectsWithStale(homeDir, skill, cfg)
}
