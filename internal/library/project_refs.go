// File project_refs.go defines optional read-only project-registry callbacks
// temporarily retained for import.go until import project coordination moves
// into internal/syncer.

package library

import "github.com/not-lucky/ars/internal/schema"

// ProjectRefs supplies optional read-only project-registry queries.
type ProjectRefs struct {
	// PreflightRegistry validates projects.json readability and schemaVersion.
	PreflightRegistry func(homeDir string) error
	// ReferencingProjects returns registered project roots referencing skill.
	ReferencingProjects func(homeDir, skill string, cfg *schema.Config) ([]string, error)
	// ReferencingProjectsWithStale returns referencing project roots and stale
	// registry paths whose directories or manifests are missing.
	ReferencingProjectsWithStale func(homeDir, skill string, cfg *schema.Config) (refs, stale []string, err error)
}

func (p ProjectRefs) referencing(homeDir, skill string, cfg *schema.Config) ([]string, error) {
	if p.ReferencingProjects == nil {
		return nil, nil
	}

	return p.ReferencingProjects(homeDir, skill, cfg)
}
