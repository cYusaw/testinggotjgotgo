package library

import "github.com/not-lucky/ars/internal/project"

func testProjectRefs() ProjectRefs {
	return ProjectRefs{
		PreflightRegistry:            project.PreflightRegistry,
		ReferencingProjects:          project.ReferencingProjects,
		ReferencingProjectsWithStale: project.ReferencingProjectsWithStale,
	}
}
