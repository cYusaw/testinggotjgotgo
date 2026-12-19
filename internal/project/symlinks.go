// File symlinks.go implements target symlink projection, in-place repair of
// mispointed managed symlinks, unmanaged-conflict reporting, target inspection,
// and safe managed-only target removal.

package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
)

// StoreDirName is the skill store subdirectory under ARS_HOME.
const StoreDirName = "store"

// SymlinkAction records a single filesystem mutation (or dry-run plan)
// performed by the project engine.
type SymlinkAction struct {
	Kind     string
	Target   string
	Skill    string
	LinkPath string
	DestPath string
	Detail   string
}

// SymlinkConflict records an unmanaged entry blocking a target symlink.
type SymlinkConflict struct {
	Target    string
	Skill     string
	LinkPath  string
	EntryKind fsx.EntryKind
	Hint      string
}

// LinkResult aggregates symlink actions, unmanaged conflicts, and skills
// missing from the local store.
type LinkResult struct {
	Actions      []SymlinkAction
	Conflicts    []SymlinkConflict
	MissingStore []string
}

// CanonicalStoreDir returns the canonicalized absolute path to
// <homeDir>/store without dereferencing individual skill entries.
func CanonicalStoreDir(homeDir string) (string, error) {
	return CanonicalRoot(filepath.Join(homeDir, StoreDirName))
}

// resolveContainedTargetDir validates target and verifies that no existing path
// component between projectRoot and the target directory is a symbolic link,
// preventing target operations from escaping projectRoot.
func resolveContainedTargetDir(projectRoot, target string) (string, string, error) {
	norm, err := naming.NormalizeTargetPath(target)
	if err != nil {
		return "", "", &InvalidTargetError{Target: target, Err: err}
	}

	cur := filepath.Clean(projectRoot)
	for seg := range strings.SplitSeq(norm, "/") {
		cur = filepath.Join(cur, seg)

		info, statErr := os.Lstat(cur)
		if statErr != nil {
			if errors.Is(statErr, fs.ErrNotExist) {
				continue
			}

			return "", "", fmt.Errorf("lstat %s: %w", cur, statErr)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", fmt.Errorf("%w: target path %q traverses symlink at %s", fsx.ErrPathEscape, norm, cur)
		}

		if !info.IsDir() {
			return "", "", fmt.Errorf("target path component %s is not a directory", cur)
		}
	}

	return norm, cur, nil
}

// preflightTargets verifies target path containment for every target and
// optionally probes native symlink capability before persisting ars.json.
func preflightTargets(projectRoot string, targets []string, probeSymlink bool) error {
	for _, target := range sortedUniqueStrings(targets) {
		if _, _, err := resolveContainedTargetDir(projectRoot, target); err != nil {
			return err
		}
	}

	if probeSymlink && len(targets) > 0 {
		if err := fsx.CheckSymlinkCapability(projectRoot); err != nil {
			return err
		}
	}

	return nil
}

// LinkSkillsToTargets projects each installed skill into every configured
// target directory via absolute symlinks pointing to <canonical-store>/<skill>
// without dereferencing <skill>. Mispointed managed symlinks are repaired in
// place, while unmanaged entries are left untouched and reported as conflicts.
func LinkSkillsToTargets(
	projectRoot, homeDir string,
	targets, skills []string,
	dryRun bool,
) (LinkResult, error) {
	res := LinkResult{
		Actions:      []SymlinkAction{},
		Conflicts:    []SymlinkConflict{},
		MissingStore: []string{},
	}

	if len(targets) == 0 || len(skills) == 0 {
		return res, nil
	}

	storeDir := filepath.Join(homeDir, StoreDirName)

	canonStoreDir, err := CanonicalStoreDir(homeDir)
	if err != nil {
		return res, fmt.Errorf("resolve store directory: %w", err)
	}

	sortedSkills := sortedUniqueStrings(skills)

	installable, missing, err := partitionStoreSkills(storeDir, sortedSkills)
	if err != nil {
		return res, err
	}

	res.MissingStore = missing
	if len(installable) == 0 {
		return res, nil
	}

	if !dryRun {
		if err := fsx.CheckSymlinkCapability(projectRoot); err != nil {
			return res, err
		}
	}

	for _, target := range sortedUniqueStrings(targets) {
		if err := linkTargetSkills(
			projectRoot,
			storeDir,
			canonStoreDir,
			target,
			installable,
			dryRun,
			&res,
		); err != nil {
			return res, err
		}
	}

	return res, nil
}

// partitionStoreSkills separates skills into those present in storeDir (via
// os.Lstat so linked skills are preserved) and those missing from storeDir.
func partitionStoreSkills(storeDir string, skills []string) ([]string, []string, error) {
	installable := make([]string, 0, len(skills))
	missing := make([]string, 0)

	for _, skill := range skills {
		if err := naming.ValidateSkillName(skill); err != nil {
			return nil, nil, fmt.Errorf("%w: invalid skill name %q: %w", fsx.ErrInvalidPath, skill, err)
		}

		storePath := filepath.Join(storeDir, skill)

		_, err := os.Lstat(storePath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, skill)

				continue
			}

			return nil, nil, fmt.Errorf("lstat store entry %s: %w", storePath, err)
		}

		installable = append(installable, skill)
	}

	return installable, missing, nil
}

// linkTargetSkills links all installable skills into a single target directory.
func linkTargetSkills(
	projectRoot, storeDir, canonStoreDir, target string,
	installable []string,
	dryRun bool,
	res *LinkResult,
) error {
	normTarget, targetDir, err := resolveContainedTargetDir(projectRoot, target)
	if err != nil {
		return err
	}

	if !dryRun {
		if err := os.MkdirAll(targetDir, 0o750); err != nil {
			return fmt.Errorf("create target directory %s: %w", targetDir, err)
		}
	}

	for _, skill := range installable {
		linkPath := filepath.Join(targetDir, skill)
		wantDest := filepath.Join(canonStoreDir, skill)

		if err := ensureSingleSymlink(
			normTarget,
			skill,
			linkPath,
			wantDest,
			storeDir,
			dryRun,
			res,
		); err != nil {
			return err
		}
	}

	return nil
}

// ensureSingleSymlink classifies linkPath and creates, repairs, skips, or
// records a conflict for a single skill symlink.
func ensureSingleSymlink(
	target, skill, linkPath, wantDest, storeDir string,
	dryRun bool,
	res *LinkResult,
) error {
	kind, _, err := fsx.ClassifyTargetEntry(linkPath, storeDir)
	if err != nil {
		return fmt.Errorf("classify %s: %w", linkPath, err)
	}

	switch kind {
	case fsx.EntryMissing:
		if !dryRun {
			if err := os.Symlink(wantDest, linkPath); err != nil {
				return fmt.Errorf(
					"create symlink %s -> %s: %w",
					linkPath,
					wantDest,
					err,
				)
			}
		}

		res.Actions = append(res.Actions, SymlinkAction{
			Kind:     "link",
			Target:   target + "/" + skill,
			Skill:    skill,
			LinkPath: linkPath,
			DestPath: wantDest,
			Detail: fmt.Sprintf(
				"linked %s/%s -> %s",
				target,
				skill,
				wantDest,
			),
		})

		return nil

	case fsx.EntryManaged, fsx.EntryManagedDangling:
		// If the existing managed symlink already has the exact canonical
		// target (including a linked skill whose external target is missing),
		// this is an idempotent no-op.
		rawDest, readErr := os.Readlink(linkPath)
		if readErr == nil && rawDest == wantDest {
			return nil
		}

		return repairManagedSymlink(
			target,
			skill,
			linkPath,
			wantDest,
			dryRun,
			res,
		)

	case fsx.EntryManagedWrongDest:
		return repairManagedSymlink(
			target,
			skill,
			linkPath,
			wantDest,
			dryRun,
			res,
		)

	case fsx.EntryUnmanagedFile, fsx.EntryUnmanagedDir, fsx.EntryUnmanagedSymlink:
		res.Conflicts = append(res.Conflicts, SymlinkConflict{
			Target:    target,
			Skill:     skill,
			LinkPath:  linkPath,
			EntryKind: kind,
			Hint: fmt.Sprintf(
				"Run 'ars import %s/%s --move --on-conflict replace' to adopt it, or rename/remove it manually",
				target,
				skill,
			),
		})

		return nil

	default:
		return fmt.Errorf("unexpected target entry kind %s for %s", kind, linkPath)
	}
}

// repairManagedSymlink replaces a mispointed or non-canonical managed symlink
// in place without touching its target.
func repairManagedSymlink(
	target, skill, linkPath, wantDest string,
	dryRun bool,
	res *LinkResult,
) error {
	if !dryRun {
		if err := fsx.UnlinkOnly(linkPath); err != nil {
			return fmt.Errorf("unlink mispointed symlink %s: %w", linkPath, err)
		}

		if err := os.Symlink(wantDest, linkPath); err != nil {
			return fmt.Errorf("recreate symlink %s -> %s: %w", linkPath, wantDest, err)
		}
	}

	res.Actions = append(res.Actions, SymlinkAction{
		Kind:     "repair-link",
		Target:   target + "/" + skill,
		Skill:    skill,
		LinkPath: linkPath,
		DestPath: wantDest,
		Detail: fmt.Sprintf(
			"repaired %s/%s -> %s",
			target,
			skill,
			wantDest,
		),
	})

	return nil
}

// InspectTarget counts managed symlinks and unmanaged entries inside a single
// target directory. A missing directory yields (0, 0, nil).
func InspectTarget(projectRoot, homeDir, target string) (int, int, error) {
	_, targetDir, err := resolveContainedTargetDir(projectRoot, target)
	if err != nil {
		return 0, 0, err
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, 0, nil
		}

		return 0, 0, fmt.Errorf("read target directory %s: %w", targetDir, err)
	}

	storeDir := filepath.Join(homeDir, StoreDirName)

	var managed, unmanaged int

	for _, entry := range entries {
		entryPath := filepath.Join(targetDir, entry.Name())

		kind, _, err := fsx.ClassifyTargetEntry(entryPath, storeDir)
		if err != nil {
			return 0, 0, fmt.Errorf("classify %s: %w", entryPath, err)
		}

		if isManagedKind(kind) {
			managed++
		} else if kind != fsx.EntryMissing {
			unmanaged++
		}
	}

	return managed, unmanaged, nil
}

// DiscoverUnmanagedSkills scans targets for unmanaged directories or symlinks
// containing a SKILL.md file, returning the total count and the sorted target
// paths that contain at least one unmanaged skill.
func DiscoverUnmanagedSkills(projectRoot, homeDir string, targets []string) (int, []string, error) {
	storeDir := filepath.Join(homeDir, StoreDirName)
	total := 0
	foundTargets := make([]string, 0)

	for _, target := range sortedUniqueStrings(targets) {
		normTarget, targetDir, err := resolveContainedTargetDir(projectRoot, target)
		if err != nil {
			return 0, nil, err
		}

		entries, err := os.ReadDir(targetDir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}

			return 0, nil, fmt.Errorf("read target directory %s: %w", targetDir, err)
		}

		targetCount := 0

		for _, entry := range entries {
			entryPath := filepath.Join(targetDir, entry.Name())

			kind, _, err := fsx.ClassifyTargetEntry(entryPath, storeDir)
			if err != nil {
				return 0, nil, fmt.Errorf("classify %s: %w", entryPath, err)
			}

			if kind != fsx.EntryUnmanagedDir && kind != fsx.EntryUnmanagedSymlink {
				continue
			}

			if hasSkillMD(entryPath) {
				targetCount++
			}
		}

		if targetCount > 0 {
			total += targetCount

			foundTargets = append(foundTargets, normTarget)
		}
	}

	return total, foundTargets, nil
}

// HasStaleManagedSymlinks reports whether any configured target contains a
// managed symlink whose skill name is not in activeSkills.
func HasStaleManagedSymlinks(projectRoot, homeDir string, targets, activeSkills []string) (bool, error) {
	storeDir := filepath.Join(homeDir, StoreDirName)
	activeSet := toStringSet(activeSkills)

	for _, target := range sortedUniqueStrings(targets) {
		_, targetDir, err := resolveContainedTargetDir(projectRoot, target)
		if err != nil {
			return false, err
		}

		entries, err := os.ReadDir(targetDir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}

			return false, fmt.Errorf("read target directory %s: %w", targetDir, err)
		}

		for _, entry := range entries {
			if _, ok := activeSet[entry.Name()]; ok {
				continue
			}

			entryPath := filepath.Join(targetDir, entry.Name())

			kind, _, err := fsx.ClassifyTargetEntry(entryPath, storeDir)
			if err != nil {
				return false, fmt.Errorf("classify %s: %w", entryPath, err)
			}

			if isManagedKind(kind) {
				return true, nil
			}
		}
	}

	return false, nil
}

// RemoveTarget unlinks all managed symlinks in target and removes the target
// directory itself only if it is empty afterward. Unmanaged entries are never
// modified or deleted.
func RemoveTarget(projectRoot, homeDir, target string, dryRun bool) ([]SymlinkAction, error) {
	normTarget, targetDir, err := resolveContainedTargetDir(projectRoot, target)
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(targetDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []SymlinkAction{}, nil
		}

		return nil, fmt.Errorf("read target directory %s: %w", targetDir, err)
	}

	storeDir := filepath.Join(homeDir, StoreDirName)
	actions := make([]SymlinkAction, 0)
	unmanagedRemaining := 0

	for _, entry := range entries {
		name := entry.Name()
		entryPath := filepath.Join(targetDir, name)

		kind, _, err := fsx.ClassifyTargetEntry(entryPath, storeDir)
		if err != nil {
			return nil, fmt.Errorf("classify %s: %w", entryPath, err)
		}

		if !isManagedKind(kind) {
			unmanagedRemaining++

			continue
		}

		if !dryRun {
			if err := fsx.UnlinkOnly(entryPath); err != nil {
				return nil, fmt.Errorf("unlink %s: %w", entryPath, err)
			}
		}

		actions = append(actions, SymlinkAction{
			Kind:     "unlink",
			Target:   normTarget + "/" + name,
			Skill:    name,
			LinkPath: entryPath,
			Detail:   fmt.Sprintf("unlinked %s/%s", normTarget, name),
		})
	}

	if unmanagedRemaining == 0 {
		removed, err := removeEmptyTargetDir(targetDir, dryRun)
		if err != nil {
			return nil, err
		}

		if removed {
			actions = append(actions, SymlinkAction{
				Kind:     "remove-target-dir",
				Target:   normTarget,
				LinkPath: targetDir,
				Detail:   "removed empty target directory " + normTarget,
			})
		}
	}

	return actions, nil
}

// removeEmptyTargetDir removes targetDir if it is empty (or would be empty
// under dryRun).
func removeEmptyTargetDir(targetDir string, dryRun bool) (bool, error) {
	if dryRun {
		return true, nil
	}

	remaining, err := os.ReadDir(targetDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("re-read target directory %s: %w", targetDir, err)
	}

	if len(remaining) > 0 {
		return false, nil
	}

	if err := os.Remove(targetDir); err != nil {
		return false, fmt.Errorf("remove empty target directory %s: %w", targetDir, err)
	}

	return true, nil
}

// isManagedKind reports whether kind represents an ars-managed symlink.
func isManagedKind(kind fsx.EntryKind) bool {
	return slices.Contains(
		[]fsx.EntryKind{
			fsx.EntryManaged,
			fsx.EntryManagedWrongDest,
			fsx.EntryManagedDangling,
		},
		kind,
	)
}

// hasSkillMD reports whether dir contains a regular SKILL.md file.
func hasSkillMD(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "SKILL.md"))

	return err == nil && !info.IsDir()
}

// UnlinkOptions configures UnlinkSkillsFromTargets.
type UnlinkOptions struct {
	ProjectRoot string
	HomeDir     string
	Targets     []string
	Skills      []string
	DryRun      bool
}

// unlinkSkillReq bundles inputs for unlinkSingleSkill.
type unlinkSkillReq struct {
	normTarget string
	targetDir  string
	skill      string
	storeDir   string
	dryRun     bool
}

// UnlinkSkillsFromTargets removes managed symlinks for the given skills across
// every configured target directory. Unmanaged entries and missing target
// directories are left untouched.
func UnlinkSkillsFromTargets(opts UnlinkOptions) ([]SymlinkAction, error) {
	actions := make([]SymlinkAction, 0)
	if len(opts.Targets) == 0 || len(opts.Skills) == 0 {
		return actions, nil
	}

	sortedSkills := sortedUniqueStrings(opts.Skills)
	for _, skill := range sortedSkills {
		if err := naming.ValidateSkillName(skill); err != nil {
			return nil, fmt.Errorf(
				"%w: invalid skill name %q: %w",
				fsx.ErrInvalidPath,
				skill,
				err,
			)
		}
	}

	storeDir := filepath.Join(opts.HomeDir, StoreDirName)

	for _, target := range sortedUniqueStrings(opts.Targets) {
		normTarget, targetDir, err := resolveContainedTargetDir(opts.ProjectRoot, target)
		if err != nil {
			return nil, err
		}

		_, statErr := os.Lstat(targetDir)
		if errors.Is(statErr, fs.ErrNotExist) {
			continue
		}

		if statErr != nil {
			return nil, fmt.Errorf("lstat target directory %s: %w", targetDir, statErr)
		}

		for _, skill := range sortedSkills {
			action, ok, err := unlinkSingleSkill(unlinkSkillReq{
				normTarget: normTarget,
				targetDir:  targetDir,
				skill:      skill,
				storeDir:   storeDir,
				dryRun:     opts.DryRun,
			})
			if err != nil {
				return nil, err
			}

			if ok {
				actions = append(actions, action)
			}
		}
	}

	return actions, nil
}

// unlinkSingleSkill removes a single managed skill symlink if present, leaving
// unmanaged entries untouched.
func unlinkSingleSkill(req unlinkSkillReq) (SymlinkAction, bool, error) {
	linkPath := filepath.Join(req.targetDir, req.skill)

	kind, _, err := fsx.ClassifyTargetEntry(linkPath, req.storeDir)
	if err != nil {
		return SymlinkAction{}, false, fmt.Errorf("classify %s: %w", linkPath, err)
	}

	if !isManagedKind(kind) {
		return SymlinkAction{}, false, nil
	}

	if !req.dryRun {
		if err := fsx.UnlinkOnly(linkPath); err != nil {
			return SymlinkAction{}, false, fmt.Errorf("unlink %s: %w", linkPath, err)
		}
	}

	return SymlinkAction{
		Kind:     "unlink",
		Target:   req.normTarget + "/" + req.skill,
		Skill:    req.skill,
		LinkPath: linkPath,
		Detail:   fmt.Sprintf("unlinked %s/%s", req.normTarget, req.skill),
	}, true, nil
}
