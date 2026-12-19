// File fix.go applies safe, local, reversible fixes for doctor findings under
// the library advisory lock while strictly preserving unmanaged entries.

package doctor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// fixKind identifies a safe local doctor mutation.
type fixKind int

const (
	fixUnlinkManaged fixKind = iota + 1
	fixCreateTargetSymlink
	fixRepairManagedSymlink
	fixRefreshGitHygiene
	fixRemoveOrphanedStaging
	fixRemoveStaleProject
)

// pendingFix describes a single safe local mutation paired with a finding.
type pendingFix struct {
	kind          fixKind
	path          string
	dest          string
	targetDir     string
	stagingLock   string
	projectKey    string
	effectiveMode string
	activeSkills  []string
	description   string
}

// applyOrPreviewFixes either records dry-run verbose logs (writing nothing to
// disk and keeping Fixed=false) or acquires the library lock and applies all
// pending safe local fixes.
func applyOrPreviewFixes(ctx context.Context, st *runState, dryRun bool) ([]string, error) {
	if !hasPendingFixes(st.findings) {
		return nil, nil
	}

	if dryRun {
		return previewFixLogs(st.findings), nil
	}

	lk, err := acquireDoctorLock(ctx, st.homeDir)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = lk.Unlock()
	}()

	return applyFixesLocked(ctx, st)
}

// hasPendingFixes reports whether any finding has an attached safe fix.
func hasPendingFixes(findings []trackedFinding) bool {
	for i := range findings {
		if findings[i].fix != nil {
			return true
		}
	}

	return false
}

// previewFixLogs builds verbose log lines for --fix --dry-run without mutating
// any files on disk.
func previewFixLogs(findings []trackedFinding) []string {
	logs := make([]string, 0)

	for i := range findings {
		fx := findings[i].fix
		if fx == nil {
			continue
		}

		desc := fx.description
		if desc == "" {
			desc = "remove orphaned staging directory " + fx.path
		}

		logs = append(logs, "[dry-run] would "+desc)
	}

	return logs
}

// acquireDoctorLock ensures homeDir exists and acquires the library advisory
// lock with the standard timeout.
func acquireDoctorLock(ctx context.Context, homeDir string) (*fsx.Lock, error) {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create library home %s: %w", homeDir, err)
	}

	lockPath := filepath.Join(homeDir, libraryLockFile)

	lk, err := fsx.AcquireLock(ctx, lockPath, doctorFixCmdName, fsx.DefaultLockTimeout)
	if err != nil {
		return nil, fmt.Errorf("acquire library lock: %w", err)
	}

	return lk, nil
}

// applyFixesLocked executes all pending fixes while holding ~/.ars/.lock.
func applyFixesLocked(ctx context.Context, st *runState) ([]string, error) {
	logs := make([]string, 0)

	var staleProjectIndices []int

	for i := range st.findings {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		fx := st.findings[i].fix
		if fx == nil {
			continue
		}

		if fx.kind == fixRemoveStaleProject {
			staleProjectIndices = append(staleProjectIndices, i)

			continue
		}

		applied, logLine, err := applySingleFix(ctx, st, fx)
		if err != nil {
			return nil, err
		}

		if applied {
			st.findings[i].finding.Fixed = true
		}

		if logLine != "" {
			logs = append(logs, logLine)
		}
	}

	if len(staleProjectIndices) > 0 {
		prunedLogs, err := applyStaleProjectFixes(st, staleProjectIndices)
		if err != nil {
			return nil, err
		}

		logs = append(logs, prunedLogs...)
	}

	return logs, nil
}

// applySingleFix executes one non-registry fix and reports whether it was
// applied along with a verbose diagnostic message.
func applySingleFix(ctx context.Context, st *runState, fx *pendingFix) (bool, string, error) {
	switch fx.kind {
	case fixUnlinkManaged:
		return applyUnlinkManaged(st.storeDir, fx)
	case fixCreateTargetSymlink:
		return applyCreateTargetSymlink(st.storeDir, fx)
	case fixRepairManagedSymlink:
		return applyRepairManagedSymlink(st.storeDir, fx)
	case fixRefreshGitHygiene:
		return applyRefreshGitHygiene(ctx, st, fx)
	case fixRemoveOrphanedStaging:
		return applyRemoveOrphanedStaging(fx)
	case fixRemoveStaleProject:
		return false, "", nil
	default:
		return false, "", nil
	}
}

// applyUnlinkManaged re-verifies that fx.path is still a managed symlink
// before unlinking it so unmanaged entries are never touched.
func applyUnlinkManaged(storeDir string, fx *pendingFix) (bool, string, error) {
	kind, _, err := fsx.ClassifyTargetEntry(fx.path, storeDir)
	if err != nil {
		return false, "", fmt.Errorf("re-classify %s: %w", fx.path, err)
	}

	if kind == fsx.EntryMissing {
		return true, "already removed " + fx.path, nil
	}

	if kind != fsx.EntryManaged && kind != fsx.EntryManagedDangling && kind != fsx.EntryManagedWrongDest {
		return false, fmt.Sprintf("skipped %s (no longer a managed symlink)", fx.path), nil
	}

	if err := fsx.UnlinkOnly(fx.path); err != nil {
		return false, "", fmt.Errorf("unlink %s: %w", fx.path, err)
	}

	return true, fx.description, nil
}

// applyCreateTargetSymlink creates a missing target symlink only if the entry
// is still absent on disk.
func applyCreateTargetSymlink(storeDir string, fx *pendingFix) (bool, string, error) {
	if err := os.MkdirAll(fx.targetDir, 0o750); err != nil {
		return false, "", fmt.Errorf("create target directory %s: %w", fx.targetDir, err)
	}

	kind, _, err := fsx.ClassifyTargetEntry(fx.path, storeDir)
	if err != nil {
		return false, "", fmt.Errorf("re-classify %s: %w", fx.path, err)
	}

	if kind != fsx.EntryMissing {
		return false, fmt.Sprintf("skipped %s (entry already exists as %s)", fx.path, kind), nil
	}

	if err := os.Symlink(fx.dest, fx.path); err != nil {
		return false, "", fmt.Errorf("create symlink %s -> %s: %w", fx.path, fx.dest, err)
	}

	return true, fx.description, nil
}

// applyRepairManagedSymlink replaces a mispointed managed symlink in place
// after re-verifying it is still managed.
func applyRepairManagedSymlink(storeDir string, fx *pendingFix) (bool, string, error) {
	kind, _, err := fsx.ClassifyTargetEntry(fx.path, storeDir)
	if err != nil {
		return false, "", fmt.Errorf("re-classify %s: %w", fx.path, err)
	}

	if kind != fsx.EntryManagedWrongDest {
		return false, fmt.Sprintf("skipped %s (no longer a mispointed managed symlink)", fx.path), nil
	}

	if err := fsx.UnlinkOnly(fx.path); err != nil {
		return false, "", fmt.Errorf("unlink mispointed symlink %s: %w", fx.path, err)
	}

	if err := os.Symlink(fx.dest, fx.path); err != nil {
		return false, "", fmt.Errorf("recreate symlink %s -> %s: %w", fx.path, fx.dest, err)
	}

	return true, fx.description, nil
}

// applyRefreshGitHygiene rewrites the managed Git ignore block for the project.
func applyRefreshGitHygiene(ctx context.Context, st *runState, fx *pendingFix) (bool, string, error) {
	if _, err := project.RefreshGitHygiene(
		ctx,
		st.projectRoot,
		st.manifest.Targets,
		fx.activeSkills,
		fx.effectiveMode,
		false,
	); err != nil {
		return false, "", fmt.Errorf("refresh git hygiene: %w", err)
	}

	return true, fx.description, nil
}

// applyRemoveOrphanedStaging acquires the per-staging lock non-blockingly and
// deletes the directory only when no concurrent process holds the lock.
func applyRemoveOrphanedStaging(fx *pendingFix) (bool, string, error) {
	lk, acquired, err := fsx.TryLock(fx.stagingLock)
	if err != nil {
		return false, "", fmt.Errorf("lock staging directory %s: %w", fx.path, err)
	}

	if !acquired {
		return false, fmt.Sprintf("skipped active staging directory %s (lock held)", fx.path), nil
	}

	removeErr := os.RemoveAll(fx.path)
	unlockErr := lk.Unlock()
	lockRemoveErr := os.Remove(fx.stagingLock)

	if removeErr != nil {
		return false, "", fmt.Errorf("remove orphaned staging directory %s: %w", fx.path, removeErr)
	}

	if unlockErr != nil {
		return false, "", fmt.Errorf("unlock staging lock %s: %w", fx.stagingLock, unlockErr)
	}

	if lockRemoveErr != nil && !isNotExist(lockRemoveErr) {
		return false, "", fmt.Errorf("remove staging lock %s: %w", fx.stagingLock, lockRemoveErr)
	}

	return true, "removed orphaned staging directory " + fx.path, nil
}

// applyStaleProjectFixes reloads projects.json under ~/.ars/.lock, removes all
// stale project entries, and writes the updated registry atomically.
func applyStaleProjectFixes(st *runState, indices []int) ([]string, error) {
	projectsPath := filepath.Join(st.homeDir, project.ProjectsFilename)

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		return nil, fmt.Errorf("reload projects registry: %w", err)
	}

	logs := make([]string, 0, len(indices))

	for _, idx := range indices {
		key := st.findings[idx].fix.projectKey
		delete(pf.Projects, key)

		st.findings[idx].finding.Fixed = true

		logs = append(logs, fmt.Sprintf("removed stale project %s from projects.json", key))
	}

	if err := schema.SaveProjectsFile(projectsPath, pf); err != nil {
		return nil, fmt.Errorf("save projects registry: %w", err)
	}

	return logs, nil
}
