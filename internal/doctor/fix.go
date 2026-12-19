// File fix.go applies safe, local, reversible fixes for doctor findings under
// the library advisory lock while strictly preserving unmanaged entries.

package doctor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// tempLinkRandomBytes is the entropy length (16 hex chars) for atomic symlink
// replacement temporary names.
const tempLinkRandomBytes = 8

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
	target        string
	stagingLock   string
	projectKey    string
	effectiveMode string
	activeSkills  []string
	description   string
}

// applyOrPreviewFixes either records dry-run verbose logs (writing nothing to
// disk and keeping Fixed=false) or acquires the library lock and applies all
// pending safe local fixes.
func applyOrPreviewFixes(ctx context.Context, st *runState, dryRun bool) ([]string, []string, error) {
	if !hasPendingFixes(st.findings) {
		return nil, nil, nil
	}

	if dryRun {
		return previewFixLogs(st.findings), nil, nil
	}

	lk, err := acquireDoctorLock(ctx, st.homeDir)
	if err != nil {
		return nil, nil, err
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

		logs = append(logs, "[dry-run] would "+fx.description)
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
func applyFixesLocked(ctx context.Context, st *runState) ([]string, []string, error) {
	logs := make([]string, 0)
	warnings := make([]string, 0)

	var staleProjectIndices []int

	for i := range st.findings {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}

		fx := st.findings[i].fix
		if fx == nil {
			continue
		}

		if fx.kind == fixRemoveStaleProject {
			staleProjectIndices = append(staleProjectIndices, i)

			continue
		}

		applied, logLine, warning, err := applySingleFix(ctx, st, fx)
		if err != nil {
			return nil, nil, err
		}

		if applied {
			st.findings[i].finding.Fixed = true
		}

		if logLine != "" {
			logs = append(logs, logLine)
		}

		if warning != "" {
			warnings = append(warnings, warning)
		}
	}

	if len(staleProjectIndices) > 0 {
		prunedLogs, err := applyStaleProjectFixes(st, staleProjectIndices)
		if err != nil {
			return nil, nil, err
		}

		logs = append(logs, prunedLogs...)
	}

	return logs, warnings, nil
}

// applySingleFix executes one non-registry fix and reports whether it was
// applied along with optional verbose diagnostic and warning messages.
func applySingleFix(ctx context.Context, st *runState, fx *pendingFix) (bool, string, string, error) {
	switch fx.kind {
	case fixUnlinkManaged:
		applied, logLine, err := applyUnlinkManaged(st.storeDir, fx)

		return applied, logLine, "", err
	case fixCreateTargetSymlink:
		applied, logLine, err := applyCreateTargetSymlink(st, fx)

		return applied, logLine, "", err
	case fixRepairManagedSymlink:
		applied, logLine, err := applyRepairManagedSymlink(st.storeDir, fx)

		return applied, logLine, "", err
	case fixRefreshGitHygiene:
		return applyRefreshGitHygiene(ctx, st, fx)
	case fixRemoveOrphanedStaging:
		applied, logLine, err := applyRemoveOrphanedStaging(fx)

		return applied, logLine, "", err
	case fixRemoveStaleProject:
		return false, "", "", nil
	default:
		return false, "", "", nil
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

// applyCreateTargetSymlink re-verifies target containment under projectRoot
// and creates a missing target symlink only if the entry is still absent.
func applyCreateTargetSymlink(st *runState, fx *pendingFix) (bool, string, error) {
	_, targetDir, err := project.ResolveContainedTargetDir(st.projectRoot, fx.target)
	if err != nil {
		return false, "", fmt.Errorf("re-verify target %q: %w", fx.target, err)
	}

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return false, "", fmt.Errorf("create target directory %s: %w", targetDir, err)
	}

	kind, _, err := fsx.ClassifyTargetEntry(fx.path, st.storeDir)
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

// applyRepairManagedSymlink atomically replaces a mispointed managed symlink
// via a sibling temporary symlink + rename after re-verifying it is managed.
func applyRepairManagedSymlink(storeDir string, fx *pendingFix) (bool, string, error) {
	kind, _, err := fsx.ClassifyTargetEntry(fx.path, storeDir)
	if err != nil {
		return false, "", fmt.Errorf("re-classify %s: %w", fx.path, err)
	}

	if kind != fsx.EntryManagedWrongDest {
		return false, fmt.Sprintf("skipped %s (no longer a mispointed managed symlink)", fx.path), nil
	}

	if err := atomicReplaceSymlink(fx.path, fx.dest); err != nil {
		return false, "", err
	}

	return true, fx.description, nil
}

// atomicReplaceSymlink creates a temporary sibling symlink pointing to dest
// and renames it over linkPath so failure never leaves linkPath deleted.
func atomicReplaceSymlink(linkPath, dest string) error {
	var raw [tempLinkRandomBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Errorf("generate temporary symlink name: %w", err)
	}

	tmpPath := filepath.Join(filepath.Dir(linkPath), ".ars-link-tmp-"+hex.EncodeToString(raw[:]))
	if err := os.Symlink(dest, tmpPath); err != nil {
		return fmt.Errorf("create temporary symlink %s -> %s: %w", tmpPath, dest, err)
	}

	if err := os.Rename(tmpPath, linkPath); err != nil {
		_ = os.Remove(tmpPath)

		return fmt.Errorf("replace symlink %s -> %s: %w", linkPath, dest, err)
	}

	return nil
}

// applyRefreshGitHygiene rewrites the managed Git ignore block for the project
// and returns any linked-worktree warning emitted by RefreshGitHygiene.
func applyRefreshGitHygiene(ctx context.Context, st *runState, fx *pendingFix) (bool, string, string, error) {
	res, err := project.RefreshGitHygiene(
		ctx,
		st.projectRoot,
		st.manifest.Targets,
		fx.activeSkills,
		fx.effectiveMode,
		false,
	)
	if err != nil {
		return false, "", "", fmt.Errorf("refresh git hygiene: %w", err)
	}

	return true, fx.description, res.WorktreeWarning, nil
}

// applyRemoveOrphanedStaging acquires the per-staging lock non-blockingly,
// removes the staging directory and unlinks the lock file while still holding
// the lock to avoid an unlock-then-unlink race.
func applyRemoveOrphanedStaging(fx *pendingFix) (bool, string, error) {
	lk, acquired, err := fsx.TryLock(fx.stagingLock)
	if err != nil {
		return false, "", fmt.Errorf("lock staging directory %s: %w", fx.path, err)
	}

	if !acquired {
		return false, fmt.Sprintf("skipped active staging directory %s (lock held)", fx.path), nil
	}

	if removeErr := os.RemoveAll(fx.path); removeErr != nil {
		_ = lk.Unlock()

		return false, "", fmt.Errorf("remove orphaned staging directory %s: %w", fx.path, removeErr)
	}

	// Unlink the lock file while still holding the advisory lock on Unix to
	// avoid an unlock-then-unlink race; retry after Unlock on Windows where
	// open handles block deletion.
	lockRemoveErr := os.Remove(fx.stagingLock)
	unlockErr := lk.Unlock()

	if lockRemoveErr != nil && !isNotExist(lockRemoveErr) {
		lockRemoveErr = os.Remove(fx.stagingLock)
	}

	if lockRemoveErr != nil && !isNotExist(lockRemoveErr) {
		return false, "", fmt.Errorf("remove staging lock %s: %w", fx.stagingLock, lockRemoveErr)
	}

	if unlockErr != nil {
		return false, "", fmt.Errorf("unlock staging lock %s: %w", fx.stagingLock, unlockErr)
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
