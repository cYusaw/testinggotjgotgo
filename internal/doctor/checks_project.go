// File checks_project.go implements project-scoped health checks for active
// store skills, target symlinks, unmanaged entries, Git hygiene, and profile
// snapshot drift.

package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
)

// runProjectChecks executes all health checks scoped to the current project.
func runProjectChecks(ctx context.Context, st *runState) error {
	res := project.ResolveActive(st.manifest, st.cfg)

	if err := checkProjectMissingStoreSkills(st, res.Active); err != nil {
		return err
	}

	if err := checkProjectTargets(ctx, st, res.Active); err != nil {
		return err
	}

	if err := checkProjectGitHygiene(ctx, st, res.Active); err != nil {
		return err
	}

	checkProfileSnapshotDrift(st, res.Drifts)

	return nil
}

// checkProjectMissingStoreSkills reports active project skills (from manifest
// enabled list or attached profiles) that do not exist in the store.
func checkProjectMissingStoreSkills(st *runState, activeSkills []string) error {
	if st.isIgnored(CheckMissingStoreSkill) {
		return nil
	}

	for _, skillName := range activeSkills {
		storePath := filepath.Join(st.storeDir, skillName)

		_, err := os.Lstat(storePath)
		if err == nil {
			continue
		}

		if !isNotExist(err) {
			return fmt.Errorf("lstat store skill %s: %w", storePath, err)
		}

		hint := fmt.Sprintf("Run 'ars add <source>' to install %q.", skillName)
		if _, hasSource := st.manifest.Sources[skillName]; hasSource {
			hint = "Run 'ars sync --fetch' to install missing skills from ars.json sources."
		}

		st.addFinding(CheckFinding{
			Check:    CheckMissingStoreSkill,
			Severity: SeverityError,
			Message:  fmt.Sprintf("project skill %q is missing from the store", skillName),
			Hint:     hint,
		}, nil)
	}

	return nil
}

// checkProjectTargets inspects every configured target directory in the
// project for symlink health and unmanaged entries.
func checkProjectTargets(ctx context.Context, st *runState, activeSkills []string) error {
	activeSet := make(map[string]bool, len(activeSkills))
	for _, s := range activeSkills {
		activeSet[s] = true
	}

	targets := slices.Clone(st.manifest.Targets)
	slices.Sort(targets)
	targets = slices.Compact(targets)

	if len(targets) == 0 {
		return nil
	}

	classifier, err := fsx.NewTargetClassifier(st.storeDir)
	if err != nil {
		return fmt.Errorf("create target classifier: %w", err)
	}

	for _, rawTarget := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}

		normTarget, targetDir, err := project.ResolveContainedTargetDir(st.projectRoot, rawTarget)
		if err != nil {
			return fmt.Errorf("resolve target %q: %w", rawTarget, err)
		}

		if err := inspectSingleTarget(st, classifier, normTarget, targetDir, activeSkills, activeSet); err != nil {
			return err
		}
	}

	return nil
}

// inspectSingleTarget scans existing entries in targetDir and verifies that
// every healthy active skill has a symlink present.
func inspectSingleTarget(
	st *runState,
	classifier *fsx.TargetClassifier,
	normTarget, targetDir string,
	activeSkills []string,
	activeSet map[string]bool,
) error {
	present := make(map[string]bool)

	entries, err := os.ReadDir(targetDir)
	if err != nil && !isNotExist(err) {
		return fmt.Errorf("read target directory %s: %w", targetDir, err)
	}

	for _, entry := range entries {
		name := entry.Name()
		present[name] = true

		if err := classifyAndRecordTargetEntry(st, classifier, normTarget, targetDir, entry, activeSet); err != nil {
			return err
		}
	}

	checkMissingTargetSymlinks(st, normTarget, targetDir, activeSkills, present)

	return nil
}

// classifyAndRecordTargetEntry classifies a single entry inside a target
// directory and emits the corresponding doctor finding.
func classifyAndRecordTargetEntry(
	st *runState,
	classifier *fsx.TargetClassifier,
	normTarget, targetDir string,
	entry os.DirEntry,
	activeSet map[string]bool,
) error {
	name := entry.Name()
	entryPath := filepath.Join(targetDir, name)

	kind, resolved, err := classifier.ClassifyDirEntry(targetDir, entry)
	if err != nil {
		return fmt.Errorf("classify %s: %w", entryPath, err)
	}

	switch kind {
	case fsx.EntryManagedDangling:
		if activeSet[name] && storeEntryExists(filepath.Join(st.storeDir, name)) {
			// Active linked skill whose external directory is temporarily missing:
			// reported by broken-linked-skill; keep the project symlink intact.
			return nil
		}

		st.addFinding(CheckFinding{
			Check:    CheckDanglingManagedSymlink,
			Severity: SeverityError,
			Message:  fmt.Sprintf("dangling managed symlink %s/%s -> %s", normTarget, name, resolved),
			Hint:     "Run 'ars doctor --fix' to remove the dangling managed symlink.",
		}, &FixAction{
			Kind:        FixUnlinkManaged,
			Path:        entryPath,
			Description: "remove dangling managed symlink " + entryPath,
		})
	case fsx.EntryManagedWrongDest:
		recordWrongDestEntry(st, normTarget, name, entryPath, resolved, activeSet[name])
	case fsx.EntryManaged:
		if !activeSet[name] {
			recordStaleManagedEntry(st, normTarget, name, entryPath)
		}
	case fsx.EntryUnmanagedSymlink:
		st.addFinding(CheckFinding{
			Check:    CheckUnmanagedSymlink,
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("unmanaged symlink %s/%s -> %s", normTarget, name, resolved),
			Hint:     "Left untouched; inspect or remove manually if unintended.",
		}, nil)
	case fsx.EntryUnmanagedDir:
		st.addFinding(CheckFinding{
			Check:    CheckUnmanagedTargetDir,
			Severity: SeverityInfo,
			Message:  fmt.Sprintf("unmanaged directory %s/%s", normTarget, name),
			Hint:     fmt.Sprintf("Run 'ars import %s --move' to adopt it into the library.", entryPath),
		}, nil)
	case fsx.EntryMissing, fsx.EntryUnmanagedFile:
		// Not flagged by doctor target checks.
	}

	return nil
}

// recordWrongDestEntry records either a mispointed-managed-symlink (for active
// skills) or a stale-managed-symlink (for inactive skills).
func recordWrongDestEntry(
	st *runState,
	normTarget, name, entryPath, resolved string,
	isActive bool,
) {
	if !isActive {
		recordStaleManagedEntry(st, normTarget, name, entryPath)

		return
	}

	wantDest := filepath.Join(st.canonStoreDir, name)

	var fix *FixAction

	hint := fmt.Sprintf("Restore or reinstall %q in the store, then run 'ars doctor --fix' to repair the symlink.", name)

	if isStoreSkillHealthy(filepath.Join(st.storeDir, name)) {
		fix = &FixAction{
			Kind:        FixRepairManagedSymlink,
			Path:        entryPath,
			Dest:        wantDest,
			Description: fmt.Sprintf("repair managed symlink %s -> %s", entryPath, wantDest),
		}
		hint = "Run 'ars doctor --fix' to repair the managed symlink in place."
	}

	st.addFinding(CheckFinding{
		Check:    CheckMispointedManagedSymlink,
		Severity: SeverityWarning,
		Message:  fmt.Sprintf("mispointed managed symlink %s/%s -> %s (expected %s)", normTarget, name, resolved, wantDest),
		Hint:     hint,
	}, fix)
}

// recordStaleManagedEntry records a managed symlink for a skill outside the
// active set.
func recordStaleManagedEntry(st *runState, normTarget, name, entryPath string) {
	st.addFinding(CheckFinding{
		Check:    CheckStaleManagedSymlink,
		Severity: SeverityWarning,
		Message:  fmt.Sprintf("stale managed symlink %s/%s is outside the active skill set", normTarget, name),
		Hint:     "Run 'ars doctor --fix' or 'ars sync --prune' to remove it.",
	}, &FixAction{
		Kind:        FixUnlinkManaged,
		Path:        entryPath,
		Description: "remove stale managed symlink " + entryPath,
	})
}

// checkMissingTargetSymlinks reports active skills that exist and are valid in
// the store but have no entry in targetDir.
func checkMissingTargetSymlinks(
	st *runState,
	normTarget, targetDir string,
	activeSkills []string,
	present map[string]bool,
) {
	if st.isIgnored(CheckMissingTargetSymlink) {
		return
	}

	for _, skillName := range activeSkills {
		if present[skillName] {
			continue
		}

		storePath := filepath.Join(st.storeDir, skillName)
		if !isStoreSkillHealthy(storePath) {
			continue
		}

		linkPath := filepath.Join(targetDir, skillName)
		wantDest := filepath.Join(st.canonStoreDir, skillName)

		st.addFinding(CheckFinding{
			Check:    CheckMissingTargetSymlink,
			Severity: SeverityWarning,
			Message:  fmt.Sprintf("active skill %q is missing symlink in target %s", skillName, normTarget),
			Hint:     "Run 'ars doctor --fix' or 'ars sync' to create the target symlink.",
		}, &FixAction{
			Kind:        FixCreateTargetSymlink,
			Path:        linkPath,
			Dest:        wantDest,
			Target:      normTarget,
			Description: fmt.Sprintf("create target symlink %s -> %s", linkPath, wantDest),
		})
	}
}

// storeEntryExists reports whether storePath exists via os.Lstat (so linked
// skills with a temporarily missing external target still return true).
func storeEntryExists(storePath string) bool {
	_, err := os.Lstat(storePath)

	return err == nil
}

// isStoreSkillHealthy reports whether storePath exists and resolves to an
// existing directory (so missing store skills, non-directory entries, and
// broken linked skills return false).
func isStoreSkillHealthy(storePath string) bool {
	info, err := os.Stat(storePath)

	return err == nil && info.IsDir()
}

// checkProjectGitHygiene checks whether the project's managed Git ignore block
// is missing or out of date.
func checkProjectGitHygiene(ctx context.Context, st *runState, activeSkills []string) error {
	if st.isIgnored(CheckGitHygieneStale) {
		return nil
	}

	effectiveMode, _ := project.ResolveIgnoreMode(st.manifest, st.cfg)

	stale, reason, err := project.IsGitHygieneStale(ctx, st.projectRoot, st.manifest, activeSkills, effectiveMode)
	if err != nil {
		if errors.Is(err, project.ErrCorruptIgnoreBlock) {
			st.addFinding(CheckFinding{
				Check:    CheckGitHygieneStale,
				Severity: SeverityWarning,
				Message:  fmt.Sprintf("git-hygiene block is corrupt (%v)", err),
				Hint:     "Repair or remove the mismatched '# >>> ars managed' / '# <<< ars managed' markers in the ignore file, then run 'ars doctor --fix' or 'ars sync'.",
			}, nil)

			return nil
		}

		return fmt.Errorf("check git hygiene: %w", err)
	}

	if !stale {
		return nil
	}

	msg := "git-hygiene block is missing or stale"
	if reason != "" {
		msg = fmt.Sprintf("git-hygiene block is stale (%s)", reason)
	}

	st.addFinding(CheckFinding{
		Check:    CheckGitHygieneStale,
		Severity: SeverityWarning,
		Message:  msg,
		Hint:     "Run 'ars doctor --fix' or 'ars sync' to rewrite the managed ignore block.",
	}, &FixAction{
		Kind:          FixRefreshGitHygiene,
		Targets:       slices.Clone(st.manifest.Targets),
		EffectiveMode: effectiveMode,
		ActiveSkills:  slices.Clone(activeSkills),
		Description:   fmt.Sprintf("rewrite git-hygiene block (%s)", effectiveMode),
	})

	return nil
}

// checkProfileSnapshotDrift reports attached profiles whose ars.json snapshot
// differs from the local config.json definition.
func checkProfileSnapshotDrift(st *runState, drifts []project.ProfileDrift) {
	if st.isIgnored(CheckProfileSnapshotDrift) {
		return
	}

	for _, d := range drifts {
		diff := formatProfileDrift(d)
		st.addFinding(CheckFinding{
			Check:    CheckProfileSnapshotDrift,
			Severity: SeverityInfo,
			Message:  fmt.Sprintf("profile %q snapshot drifted from local config.json (%s)", d.Profile, diff),
			Hint:     "Run 'ars sync --refresh-snapshots' to update ars.json profileSnapshots.",
		}, nil)
	}
}

// formatProfileDrift formats added and removed skills as an inline "+a, -b" diff.
func formatProfileDrift(d project.ProfileDrift) string {
	parts := make([]string, 0, len(d.Added)+len(d.Removed))

	for _, s := range d.Added {
		parts = append(parts, "+"+s)
	}

	for _, s := range d.Removed {
		parts = append(parts, "-"+s)
	}

	return strings.Join(parts, ", ")
}
