// File doctor_fix.go executes safe, local remediation actions planned by
// internal/doctor under the library advisory lock, dispatching library staging
// cleanup to internal/library and project/registry fixes to internal/project.

package syncer

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/not-lucky/ars/internal/doctor"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

const doctorFixCmdName = "doctor --fix"

// ApplyDoctorFixes either previews planned fixes (when res.DryRun is true,
// writing nothing to disk and leaving Fixed=false) or acquires the library
// advisory lock and executes every planned FixAction on res.
func ApplyDoctorFixes(ctx context.Context, homeDir, projectRoot string, res *doctor.Result) error {
	if res == nil || len(res.Fixes) == 0 {
		return nil
	}

	if res.DryRun {
		res.VerboseLogs = previewDoctorFixLogs(res.Fixes)

		return nil
	}

	lk, err := storelock.Acquire(ctx, homeDir, doctorFixCmdName)
	if err != nil {
		return err
	}

	defer func() {
		_ = lk.Unlock()
	}()

	return applyDoctorFixesLocked(ctx, homeDir, projectRoot, res)
}

// previewDoctorFixLogs builds verbose preview lines for doctor --fix --dry-run
// without mutating any files on disk.
func previewDoctorFixLogs(fixes []doctor.FixAction) []string {
	logs := make([]string, 0, len(fixes))
	for _, fx := range fixes {
		logs = append(logs, "[dry-run] would "+fx.Description)
	}

	return logs
}

// applyDoctorFixesLocked executes all planned doctor fixes while holding
// ~/.ars/.lock.
func applyDoctorFixesLocked(ctx context.Context, homeDir, projectRoot string, res *doctor.Result) error {
	storeDir := filepath.Join(homeDir, schema.StoreDirName)
	logs := make([]string, 0, len(res.Fixes))
	warnings := make([]string, 0)

	var staleProjectFixes []doctor.FixAction

	for _, fx := range res.Fixes {
		if err := ctx.Err(); err != nil {
			return err
		}

		if fx.Kind == doctor.FixRemoveStaleProject {
			staleProjectFixes = append(staleProjectFixes, fx)

			continue
		}

		applied, logLine, warning, err := applySingleDoctorFix(ctx, storeDir, projectRoot, fx)
		if err != nil {
			return err
		}

		if applied {
			res.MarkFixed(fx.FindingIndex)
		}

		if logLine != "" {
			logs = append(logs, logLine)
		}

		if warning != "" {
			warnings = append(warnings, warning)
		}
	}

	if len(staleProjectFixes) > 0 {
		prunedLogs, err := applyStaleProjectDoctorFixes(homeDir, staleProjectFixes, res)
		if err != nil {
			return err
		}

		logs = append(logs, prunedLogs...)
	}

	res.VerboseLogs = append(res.VerboseLogs, logs...)
	res.Warnings = append(res.Warnings, warnings...)

	return nil
}

// applySingleDoctorFix executes one non-registry doctor remediation action.
func applySingleDoctorFix(
	ctx context.Context,
	storeDir, projectRoot string,
	fx doctor.FixAction,
) (bool, string, string, error) {
	switch fx.Kind {
	case doctor.FixUnlinkManaged:
		ok, detail, err := project.UnlinkManagedSymlink(storeDir, fx.Path)
		if err != nil {
			return false, "", "", err
		}

		return ok, pickFixLog(detail, fx.Description), "", nil
	case doctor.FixCreateTargetSymlink:
		ok, detail, err := project.CreateTargetSymlink(projectRoot, fx.Target, storeDir, fx.Path, fx.Dest)
		if err != nil {
			return false, "", "", err
		}

		return ok, pickFixLog(detail, fx.Description), "", nil
	case doctor.FixRepairManagedSymlink:
		ok, detail, err := project.RepairManagedSymlink(storeDir, fx.Path, fx.Dest)
		if err != nil {
			return false, "", "", err
		}

		return ok, pickFixLog(detail, fx.Description), "", nil
	case doctor.FixRefreshGitHygiene:
		hygieneRes, err := project.RefreshGitHygiene(
			ctx,
			projectRoot,
			fx.Targets,
			fx.ActiveSkills,
			fx.EffectiveMode,
			false,
		)
		if err != nil {
			return false, "", "", fmt.Errorf("refresh git hygiene: %w", err)
		}

		return true, fx.Description, hygieneRes.WorktreeWarning, nil
	case doctor.FixRemoveOrphanedStaging:
		ok, detail, err := library.RemoveOrphanedStaging(fx.Path, fx.StagingLock)
		if err != nil {
			return false, "", "", err
		}

		return ok, detail, "", nil
	case doctor.FixRemoveStaleProject:
		return false, "", "", nil
	default:
		return false, "", "", nil
	}
}

// pickFixLog returns detail when non-empty, otherwise fallback.
func pickFixLog(detail, fallback string) string {
	if detail != "" {
		return detail
	}

	return fallback
}

// applyStaleProjectDoctorFixes prunes stale project entries from projects.json
// and marks the corresponding findings as fixed.
func applyStaleProjectDoctorFixes(
	homeDir string,
	fixes []doctor.FixAction,
	res *doctor.Result,
) ([]string, error) {
	keys := make([]string, 0, len(fixes))
	for _, fx := range fixes {
		keys = append(keys, fx.ProjectKey)
	}

	removed, err := project.PruneStaleProjects(homeDir, keys)
	if err != nil {
		return nil, err
	}

	removedSet := make(map[string]bool, len(removed))
	for _, key := range removed {
		removedSet[key] = true
	}

	logs := make([]string, 0, len(removed))

	for _, fx := range fixes {
		if !removedSet[fx.ProjectKey] {
			continue
		}

		res.MarkFixed(fx.FindingIndex)
		logs = append(logs, fmt.Sprintf("removed stale project %s from projects.json", fx.ProjectKey))
	}

	return logs, nil
}
