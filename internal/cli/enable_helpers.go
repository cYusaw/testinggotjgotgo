// File enable_helpers.go orchestrates optional --enable activation and dry-run
// link previews after central library mutations (add, new, link) so
// internal/library stays decoupled from internal/project.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// enableOutcome holds the post-mutation --enable result and any inside/outside
// project hint surfaced to human and JSON output.
type enableOutcome struct {
	Enabled            bool
	Result             *project.ActivateResult
	OutsideProjectHint string
	InsideProjectHint  string
}

func applyAddEnableForCLI(
	ctx context.Context,
	homeDir, projectRoot string,
	enable, dryRun bool,
	skillNames []string,
	skillKinds map[string]schema.SkillKind,
) (enableOutcome, error) {
	if len(skillNames) == 0 {
		return enableOutcome{}, nil
	}

	joined := strings.Join(skillNames, " ")

	if !enable {
		if projectRoot != "" {
			return enableOutcome{
				InsideProjectHint: fmt.Sprintf("Run 'ars enable %s' to activate in this project", joined),
			}, nil
		}

		return enableOutcome{}, nil
	}

	if projectRoot == "" {
		return enableOutcome{
			OutsideProjectHint: fmt.Sprintf("Run 'ars init && ars enable %s'", joined),
		}, nil
	}

	now := time.Now().UTC()

	if dryRun {
		enableRes, err := previewEnableSkillBatchForCLI(ctx, homeDir, projectRoot, skillNames, skillKinds, now)
		if err != nil {
			return enableOutcome{}, err
		}

		return enableOutcome{Enabled: true, Result: &enableRes}, nil
	}

	enableRes, err := project.Enable(ctx, project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Skills:      skillNames,
		Now:         now,
	})
	if err != nil {
		return enableOutcome{}, fmt.Errorf("skills installed in store, but enabling failed (run 'ars enable %s'): %w", joined, err)
	}

	return enableOutcome{Enabled: true, Result: &enableRes}, nil
}

func applySingleEnableForCLI(
	ctx context.Context,
	homeDir, projectRoot, skillName string,
	kind schema.SkillKind,
	enable, dryRun bool,
) (enableOutcome, error) {
	if !enable {
		return enableOutcome{}, nil
	}

	if projectRoot == "" {
		return enableOutcome{
			OutsideProjectHint: fmt.Sprintf("Run 'ars init && ars enable %s'", skillName),
		}, nil
	}

	now := time.Now().UTC()

	var (
		enableRes project.ActivateResult
		err       error
	)

	if dryRun {
		enableRes, err = previewEnableSkillForCLI(ctx, homeDir, projectRoot, skillName, kind, now)
	} else {
		enableRes, err = project.Enable(ctx, project.ActivateOptions{
			HomeDir:     homeDir,
			ProjectRoot: projectRoot,
			Skills:      []string{skillName},
			Now:         now,
		})
	}

	if err != nil {
		return enableOutcome{}, err
	}

	return enableOutcome{Enabled: true, Result: &enableRes}, nil
}

func previewEnableSkillBatchForCLI(
	ctx context.Context,
	homeDir, projectRoot string,
	skillNames []string,
	skillKinds map[string]schema.SkillKind,
	now time.Time,
) (project.ActivateResult, error) {
	combined := project.ActivateResult{
		EnabledSkills: make([]string, 0, len(skillNames)),
	}

	for _, name := range skillNames {
		one, err := previewEnableSkillForCLI(ctx, homeDir, projectRoot, name, skillKinds[name], now)
		if err != nil {
			return project.ActivateResult{}, err
		}

		combined.EnabledSkills = append(combined.EnabledSkills, one.EnabledSkills...)
		combined.Actions = append(combined.Actions, one.Actions...)
		combined.Conflicts = append(combined.Conflicts, one.Conflicts...)
		combined.PortabilityNotes = append(combined.PortabilityNotes, one.PortabilityNotes...)

		if len(combined.BeforeActive) == 0 && len(one.BeforeActive) > 0 {
			combined.BeforeActive = one.BeforeActive
		}

		combined.AfterActive = append(combined.AfterActive, one.AfterActive...)

		if combined.WorktreeWarning == "" && one.WorktreeWarning != "" {
			combined.WorktreeWarning = one.WorktreeWarning
		}
	}

	return combined, nil
}

func previewEnableSkillForCLI(
	ctx context.Context,
	homeDir, projectRoot, skillName string,
	kind schema.SkillKind,
	now time.Time,
) (project.ActivateResult, error) {
	opts := project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Skills:      []string{skillName},
		DryRun:      true,
		Now:         now,
	}

	res, err := project.Enable(ctx, opts)
	if err != nil {
		if _, isAllUnknown := errors.AsType[*project.AllUnknownActivateError](err); isAllUnknown {
			actions, conflicts, prevErr := project.PreviewSkillLinksForManifest(projectRoot, homeDir, skillName)
			if prevErr != nil {
				return project.ActivateResult{}, prevErr
			}

			return project.ActivateResult{
				EnabledSkills: []string{skillName},
				PortabilityNotes: []project.PortabilityNote{
					{Skill: skillName, Kind: kind},
				},
				Actions:   actions,
				Conflicts: conflicts,
			}, nil
		}

		return project.ActivateResult{}, err
	}

	return res, nil
}
