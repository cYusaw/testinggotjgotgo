// File library_impact.go coordinates cross-domain affected-project reporting
// for library mutations (add, link, edit, restore, update) so internal/library
// remains completely blind to projects.json and internal/project.

package syncer

import (
	"context"
	"fmt"
	"slices"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const addStatusUpdated = "updated"

// Add preflights projects.json when overwriting, runs library.Add, and
// enriches any overwritten skill results with referencing registered projects.
func Add(ctx context.Context, opts library.AddOptions) (library.AddResult, error) {
	if opts.Force {
		if err := project.PreflightRegistry(opts.HomeDir); err != nil {
			return library.AddResult{}, fmt.Errorf("validate projects.json: %w", err)
		}
	}

	res, err := library.Add(ctx, opts)
	if len(res.Skills) > 0 {
		if enrichErr := enrichAddResult(opts.HomeDir, &res); enrichErr != nil && err == nil {
			if opts.DryRun {
				return library.AddResult{}, enrichErr
			}

			res.Warnings = append(res.Warnings, fmt.Sprintf("could not inspect registered projects: %v", enrichErr))
		}
	}

	if err != nil {
		return res, err
	}

	return res, nil
}

// Link preflights projects.json when forcing replacement, runs library.Link,
// and enriches replaced skills with referencing registered projects.
func Link(ctx context.Context, opts library.LinkOptions) (library.LinkResult, error) {
	if opts.Force {
		if err := project.PreflightRegistry(opts.HomeDir); err != nil {
			return library.LinkResult{}, fmt.Errorf("validate projects.json: %w", err)
		}
	}

	res, err := library.Link(ctx, opts)
	if err != nil {
		return library.LinkResult{}, err
	}

	if !res.Replaced {
		return res, nil
	}

	affected, affErr := affectedProjectsStrict(opts.HomeDir, res.Skill)
	if affErr != nil {
		if opts.DryRun {
			return library.LinkResult{}, affErr
		}

		res.Warnings = append(res.Warnings, fmt.Sprintf("could not inspect registered projects: %v", affErr))
		affected = []string{}
	}

	res.AffectedProjects = affected

	return res, nil
}

// Edit runs library.Edit and enriches changed or linked skills with
// referencing registered projects.
func Edit(ctx context.Context, opts library.EditOptions) (library.EditResult, error) {
	res, err := library.Edit(ctx, opts)
	if err != nil {
		return library.EditResult{}, err
	}

	if !res.Changed && res.Kind != schema.KindLinked {
		return res, nil
	}

	affected, affErr := affectedProjectsStrict(opts.HomeDir, res.Skill)
	if affErr != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("could not inspect registered projects: %v", affErr))
		affected = []string{}
	}

	res.AffectedProjects = affected

	return res, nil
}

// Restore validates projects.json (unless DiffOnly), runs library.Restore, and
// enriches the result with referencing registered projects and restore action
// details.
func Restore(ctx context.Context, opts library.RestoreOptions) (library.RestoreResult, error) {
	if !opts.DiffOnly {
		if err := project.PreflightRegistry(opts.HomeDir); err != nil {
			return library.RestoreResult{}, fmt.Errorf("validate projects.json: %w", err)
		}
	}

	res, err := library.Restore(ctx, opts)
	if err != nil {
		return library.RestoreResult{}, err
	}

	if opts.DiffOnly {
		return res, nil
	}

	affected, affErr := affectedProjectsStrict(opts.HomeDir, res.Skill)
	if affErr != nil {
		if opts.DryRun {
			return library.RestoreResult{}, affErr
		}

		res.Warnings = append(res.Warnings, fmt.Sprintf("could not inspect registered projects: %v", affErr))
		affected = []string{}
	}

	res.AffectedProjects = affected
	annotateRestoreAffectedAction(&res, len(affected))

	return res, nil
}

// Update runs library.Update and enriches updated skills with referencing
// registered projects and deduplicated stale project paths.
func Update(ctx context.Context, opts library.UpdateOptions) (library.UpdateResult, error) {
	res, err := library.Update(ctx, opts)
	if err != nil {
		return library.UpdateResult{}, err
	}

	if opts.DryRun || opts.Diff {
		return res, nil
	}

	cfg, err := schema.LoadConfig(library.ConfigFilePath(opts.HomeDir))
	if err != nil {
		return library.UpdateResult{}, fmt.Errorf("load config.json: %w", err)
	}

	staleSeen := make(map[string]struct{}, len(res.StaleProjects))
	for _, s := range res.StaleProjects {
		staleSeen[s] = struct{}{}
	}

	var refIdx *project.ReferenceIndex

	for i := range res.Items {
		if res.Items[i].Status != library.UpdateStatusUpdated {
			continue
		}

		if refIdx == nil {
			loaded, refErr := project.LoadReferenceIndex(opts.HomeDir, cfg)
			if refErr != nil {
				res.Warnings = append(
					res.Warnings,
					fmt.Sprintf("could not inspect projects.json for affected-project counts: %v", refErr),
				)

				break
			}

			refIdx = loaded

			for _, s := range refIdx.StaleProjects() {
				if _, dup := staleSeen[s]; dup {
					continue
				}

				staleSeen[s] = struct{}{}
				res.StaleProjects = append(res.StaleProjects, s)
			}
		}

		res.Items[i].AffectedProjects = refIdx.ReferencingProjects(res.Items[i].Skill)
	}

	slices.Sort(res.StaleProjects)

	return res, nil
}

// enrichAddResult populates AffectedProjects for every overwritten skill in res.
func enrichAddResult(homeDir string, res *library.AddResult) error {
	var refIdx *project.ReferenceIndex

	for i := range res.Skills {
		if res.Skills[i].Status != addStatusUpdated {
			continue
		}

		if refIdx == nil {
			cfg, err := schema.LoadConfig(library.ConfigFilePath(homeDir))
			if err != nil {
				return fmt.Errorf("load config.json: %w", err)
			}

			loaded, err := project.LoadReferenceIndex(homeDir, cfg)
			if err != nil {
				return fmt.Errorf("read registered projects: %w", err)
			}

			refIdx = loaded
		}

		res.Skills[i].AffectedProjects = refIdx.ReferencingProjects(res.Skills[i].Skill)
	}

	return nil
}

// affectedProjectsStrict loads config.json and returns registered projects
// referencing skill, propagating corrupt or unsupported projects.json errors.
func affectedProjectsStrict(homeDir, skillName string) ([]string, error) {
	cfg, err := schema.LoadConfig(library.ConfigFilePath(homeDir))
	if err != nil {
		return nil, fmt.Errorf("load config.json: %w", err)
	}

	roots, err := project.ReferencingProjects(homeDir, skillName, cfg)
	if err != nil {
		return nil, fmt.Errorf("read registered projects: %w", err)
	}

	if roots == nil {
		return []string{}, nil
	}

	return roots, nil
}

// annotateRestoreAffectedAction appends the affected-project count to the
// restore action summary line.
func annotateRestoreAffectedAction(res *library.RestoreResult, affectedCount int) {
	for i := range res.Actions {
		if res.Actions[i].Kind == "restore" {
			res.Actions[i].Detail = fmt.Sprintf("%s; affected projects: %d", res.Actions[i].Detail, affectedCount)

			return
		}
	}
}
