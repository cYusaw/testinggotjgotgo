// File symlinks.go implements target symlink projection, in-place repair of
// mispointed managed symlinks, unmanaged-conflict reporting, target inspection,
// and safe managed-only target removal.

package project

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

// StoreDirName is the skill store subdirectory under ARS_HOME.
const StoreDirName = schema.StoreDirName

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

// checkSymlinkCapabilityFn is an unexported hook overridden in package tests
// to verify that activation probes symlink capability at most once.
var checkSymlinkCapabilityFn = fsx.CheckSymlinkCapability

// preflightTargets verifies target path containment for every target and
// optionally probes native symlink capability before persisting ars.json. It
// reports whether the symlink capability probe was performed.
func preflightTargets(projectRoot string, targets []string, probeSymlink bool) (bool, error) {
	for _, target := range sortedUniqueStrings(targets) {
		if _, _, err := resolveContainedTargetDir(projectRoot, target); err != nil {
			return false, err
		}
	}

	if probeSymlink && len(targets) > 0 {
		if err := checkSymlinkCapabilityFn(projectRoot); err != nil {
			return false, err
		}

		return true, nil
	}

	return false, nil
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
	return linkSkillsToTargets(projectRoot, homeDir, targets, skills, dryRun, false)
}

// linkSkillsToTargets implements LinkSkillsToTargets while allowing internal
// callers that already probed symlink capability during preflight to skip the
// redundant probe.
func linkSkillsToTargets(
	projectRoot, homeDir string,
	targets, skills []string,
	dryRun, symlinkProbed bool,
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

	canonStoreDir, err := schema.CanonicalStoreDir(homeDir)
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

	if !dryRun && !symlinkProbed {
		if err := checkSymlinkCapabilityFn(projectRoot); err != nil {
			return res, err
		}
	}

	classifier, err := fsx.NewTargetClassifier(storeDir)
	if err != nil {
		return res, err
	}

	for _, target := range sortedUniqueStrings(targets) {
		if err := linkTargetSkills(
			projectRoot,
			canonStoreDir,
			target,
			installable,
			classifier,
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
	projectRoot, canonStoreDir, target string,
	installable []string,
	classifier *fsx.TargetClassifier,
	dryRun bool,
	res *LinkResult,
) error {
	target, targetDir, err := resolveContainedTargetDir(projectRoot, target)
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
			target,
			skill,
			linkPath,
			wantDest,
			classifier,
			dryRun,
			res,
		); err != nil {
			return err
		}
	}

	return nil
}

// ensureSingleSymlink classifies linkPath with classifier and creates, repairs,
// skips, or records a conflict for a single skill symlink.
func ensureSingleSymlink(
	target, skill, linkPath, wantDest string,
	classifier *fsx.TargetClassifier,
	dryRun bool,
	res *LinkResult,
) error {
	info, err := classifier.ClassifyEntryInfo(linkPath)
	if err != nil {
		return fmt.Errorf("classify %s: %w", linkPath, err)
	}

	return reconcileSingleSymlink(target, skill, linkPath, wantDest, info, dryRun, res)
}

// reconcileSingleSymlink creates, repairs, skips, or records a conflict for a
// single skill symlink from pre-classified entry metadata without issuing a
// second os.Readlink call.
func reconcileSingleSymlink(
	target, skill, linkPath, wantDest string,
	info fsx.TargetEntryInfo,
	dryRun bool,
	res *LinkResult,
) error {
	switch info.Kind {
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
		if info.RawTarget == wantDest {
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
			EntryKind: info.Kind,
			Hint: fmt.Sprintf(
				"Run 'ars import %s/%s --move --on-conflict replace' to adopt it, or rename/remove it manually",
				target,
				skill,
			),
		})

		return nil

	default:
		return fmt.Errorf("unexpected target entry kind %s for %s", info.Kind, linkPath)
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
		if err := atomicReplaceSymlink(linkPath, wantDest); err != nil {
			return err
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

// TargetEntrySnapshot holds the pre-classified metadata for a single entry
// discovered during a target directory scan.
type TargetEntrySnapshot struct {
	Name      string
	Path      string
	Kind      fsx.EntryKind
	Resolved  string
	RawTarget string
}

// TargetSnapshot holds the result of a single-pass scan of a configured
// target directory.
type TargetSnapshot struct {
	Target    string
	Dir       string
	Exists    bool
	Managed   int
	Unmanaged int
	Entries   []TargetEntrySnapshot
	ByName    map[string]TargetEntrySnapshot
}

// ScanTarget validates target containment once, reads directory entries once,
// and classifies each entry once with a fresh fsx.TargetClassifier. A missing
// target directory yields a snapshot with Exists=false and zero counts.
func ScanTarget(projectRoot, homeDir, target string) (TargetSnapshot, error) {
	storeDir := filepath.Join(homeDir, StoreDirName)

	classifier, err := fsx.NewTargetClassifier(storeDir)
	if err != nil {
		return TargetSnapshot{}, err
	}

	return scanTargetWithClassifier(projectRoot, target, classifier, os.ReadDir)
}

// ScanTargets scans every target in sorted unique order using a single shared
// fsx.TargetClassifier so store canonicalization and parent path resolution
// are reused across all targets and entries.
func ScanTargets(projectRoot, homeDir string, targets []string) ([]TargetSnapshot, error) {
	if len(targets) == 0 {
		return []TargetSnapshot{}, nil
	}

	storeDir := filepath.Join(homeDir, StoreDirName)

	classifier, err := fsx.NewTargetClassifier(storeDir)
	if err != nil {
		return nil, err
	}

	sortedTargets := sortedUniqueStrings(targets)
	snapshots := make([]TargetSnapshot, 0, len(sortedTargets))

	for _, target := range sortedTargets {
		snap, err := scanTargetWithClassifier(projectRoot, target, classifier, os.ReadDir)
		if err != nil {
			return nil, err
		}

		snapshots = append(snapshots, snap)
	}

	return snapshots, nil
}

// scanTargetWithClassifier validates target containment once, reads directory
// entries once, and classifies every entry once with classifier.
func scanTargetWithClassifier(
	projectRoot, target string,
	classifier *fsx.TargetClassifier,
	readDir func(string) ([]os.DirEntry, error),
) (TargetSnapshot, error) {
	norm, targetDir, err := resolveContainedTargetDir(projectRoot, target)
	if err != nil {
		return TargetSnapshot{}, err
	}

	if readDir == nil {
		readDir = os.ReadDir
	}

	entries, err := readDir(targetDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return TargetSnapshot{
				Target: norm,
				Dir:    targetDir,
				Exists: false,
			}, nil
		}

		return TargetSnapshot{}, fmt.Errorf("read target directory %s: %w", targetDir, err)
	}

	snap := TargetSnapshot{
		Target:  norm,
		Dir:     targetDir,
		Exists:  true,
		Entries: make([]TargetEntrySnapshot, 0, len(entries)),
		ByName:  make(map[string]TargetEntrySnapshot, len(entries)),
	}

	for _, entry := range entries {
		name := entry.Name()
		entryPath := filepath.Join(targetDir, name)

		info, err := classifier.ClassifyDirEntryInfo(targetDir, entry)
		if err != nil {
			return TargetSnapshot{}, fmt.Errorf("classify %s: %w", entryPath, err)
		}

		if info.Kind == fsx.EntryMissing {
			continue
		}

		item := TargetEntrySnapshot{
			Name:      name,
			Path:      entryPath,
			Kind:      info.Kind,
			Resolved:  info.Resolved,
			RawTarget: info.RawTarget,
		}
		snap.Entries = append(snap.Entries, item)
		snap.ByName[name] = item

		if IsManagedKind(info.Kind) {
			snap.Managed++
		} else {
			snap.Unmanaged++
		}
	}

	return snap, nil
}

// ReconcileTargetsOptions configures single-pass target symlink reconciliation.
type ReconcileTargetsOptions struct {
	ProjectRoot string
	HomeDir     string
	Targets     []string
	Skills      []string
	Prune       bool
	DryRun      bool
}

// ReconcileTargetsResult holds the linking outcome and stale managed symlink
// results derived from a single target scan pass.
type ReconcileTargetsResult struct {
	Link         LinkResult
	Stale        []StaleManagedSymlink
	PruneActions []SymlinkAction
}

// ReconcileTargets scans every configured target directory once via ScanTargets,
// links or repairs active skills using TargetSnapshot.ByName, and derives (and
// optionally prunes) stale managed symlinks from the same snapshots.
func ReconcileTargets(opts ReconcileTargetsOptions) (ReconcileTargetsResult, error) {
	if len(opts.Targets) == 0 {
		return ReconcileTargetsResult{
			Link: LinkResult{
				Actions:      []SymlinkAction{},
				Conflicts:    []SymlinkConflict{},
				MissingStore: []string{},
			},
			Stale:        []StaleManagedSymlink{},
			PruneActions: []SymlinkAction{},
		}, nil
	}

	snapshots, err := ScanTargets(opts.ProjectRoot, opts.HomeDir, opts.Targets)
	if err != nil {
		return ReconcileTargetsResult{}, err
	}

	return ReconcileTargetsFromSnapshots(opts, snapshots)
}

// ReconcileTargetsFromSnapshots reconciles active skill symlinks and stale
// managed symlinks from pre-scanned target snapshots without re-reading target
// directories.
func ReconcileTargetsFromSnapshots(
	opts ReconcileTargetsOptions,
	snapshots []TargetSnapshot,
) (ReconcileTargetsResult, error) {
	res := ReconcileTargetsResult{
		Link: LinkResult{
			Actions:      []SymlinkAction{},
			Conflicts:    []SymlinkConflict{},
			MissingStore: []string{},
		},
		Stale:        []StaleManagedSymlink{},
		PruneActions: []SymlinkAction{},
	}

	if len(snapshots) == 0 {
		return res, nil
	}

	storeDir := filepath.Join(opts.HomeDir, StoreDirName)
	sortedSkills := sortedUniqueStrings(opts.Skills)

	var (
		installable []string
		missing     []string
		missingSet  map[string]struct{}
	)

	if len(sortedSkills) > 0 {
		var err error

		installable, missing, err = partitionStoreSkills(storeDir, sortedSkills)
		if err != nil {
			return res, err
		}

		res.Link.MissingStore = missing
		missingSet = toStringSet(missing)
	}

	if len(installable) > 0 {
		if err := linkInstallableFromSnapshots(
			opts.ProjectRoot,
			opts.HomeDir,
			snapshots,
			installable,
			opts.DryRun,
			&res.Link,
		); err != nil {
			return res, err
		}
	}

	res.Stale = listStaleManagedSymlinksFromSnapshots(storeDir, snapshots, sortedSkills, missingSet)

	if opts.Prune {
		pruneActions, err := pruneStaleManagedSymlinks(res.Stale, opts.DryRun)
		if err != nil {
			return res, err
		}

		res.PruneActions = pruneActions
	}

	return res, nil
}

// linkInstallableFromSnapshots probes symlink capability when needed and links
// or repairs all installable skills across snapshots using TargetSnapshot.ByName.
func linkInstallableFromSnapshots(
	projectRoot, homeDir string,
	snapshots []TargetSnapshot,
	installable []string,
	dryRun bool,
	res *LinkResult,
) error {
	canonStoreDir, err := schema.CanonicalStoreDir(homeDir)
	if err != nil {
		return fmt.Errorf("resolve store directory: %w", err)
	}

	if !dryRun {
		if err := checkSymlinkCapabilityFn(projectRoot); err != nil {
			return err
		}
	}

	for _, snap := range snapshots {
		if !dryRun && !snap.Exists {
			if err := os.MkdirAll(snap.Dir, 0o750); err != nil {
				return fmt.Errorf("create target directory %s: %w", snap.Dir, err)
			}
		}

		for _, skill := range installable {
			linkPath := filepath.Join(snap.Dir, skill)
			wantDest := filepath.Join(canonStoreDir, skill)

			info := fsx.TargetEntryInfo{Kind: fsx.EntryMissing}
			if entry, ok := snap.ByName[skill]; ok {
				info = fsx.TargetEntryInfo{
					Kind:      entry.Kind,
					Resolved:  entry.Resolved,
					RawTarget: entry.RawTarget,
				}
			}

			if err := reconcileSingleSymlink(snap.Target, skill, linkPath, wantDest, info, dryRun, res); err != nil {
				return err
			}
		}
	}

	return nil
}

// InspectTarget counts managed symlinks and unmanaged entries inside a single
// target directory. A missing directory yields (0, 0, nil).
func InspectTarget(projectRoot, homeDir, target string) (int, int, error) {
	snap, err := ScanTarget(projectRoot, homeDir, target)
	if err != nil {
		return 0, 0, err
	}

	return snap.Managed, snap.Unmanaged, nil
}

// UnmanagedSkill describes an unmanaged skill directory or symlink discovered
// inside a configured project target directory.
type UnmanagedSkill struct {
	Target    string
	Name      string
	AbsPath   string
	EntryKind fsx.EntryKind
}

// StaleManagedSymlink describes an ars-managed symlink inside a target
// directory that is outside the active set or points to a missing store entry.
type StaleManagedSymlink struct {
	Target   string
	Skill    string
	LinkPath string
}

// ResolveContainedTargetDir normalizes target and returns both its normalized
// relative path and its absolute path inside projectRoot, verifying containment.
func ResolveContainedTargetDir(projectRoot, target string) (string, string, error) {
	return resolveContainedTargetDir(projectRoot, target)
}

// ListUnmanagedSkills scans targets for unmanaged directories or symlinks
// containing a SKILL.md file, returning them in deterministic sorted order.
func ListUnmanagedSkills(projectRoot, homeDir string, targets []string) ([]UnmanagedSkill, error) {
	snapshots, err := ScanTargets(projectRoot, homeDir, targets)
	if err != nil {
		return nil, err
	}

	found := make([]UnmanagedSkill, 0)

	for _, snap := range snapshots {
		for _, entry := range snap.Entries {
			if entry.Kind != fsx.EntryUnmanagedDir && entry.Kind != fsx.EntryUnmanagedSymlink {
				continue
			}

			if hasSkillMD(entry.Path) {
				found = append(found, UnmanagedSkill{
					Target:    snap.Target,
					Name:      entry.Name,
					AbsPath:   entry.Path,
					EntryKind: entry.Kind,
				})
			}
		}
	}

	return found, nil
}

// DiscoverUnmanagedSkills scans targets for unmanaged directories or symlinks
// containing a SKILL.md file, returning the total count and the sorted target
// paths that contain at least one unmanaged skill.
func DiscoverUnmanagedSkills(projectRoot, homeDir string, targets []string) (int, []string, error) {
	items, err := ListUnmanagedSkills(projectRoot, homeDir, targets)
	if err != nil {
		return 0, nil, err
	}

	foundTargets := make([]string, 0)
	seen := make(map[string]struct{})

	for _, item := range items {
		if _, ok := seen[item.Target]; !ok {
			seen[item.Target] = struct{}{}
			foundTargets = append(foundTargets, item.Target)
		}
	}

	return len(items), foundTargets, nil
}

// ListStaleManagedSymlinks returns all ars-managed symlinks across targets that
// are outside activeSkills or point to a missing store entry.
func ListStaleManagedSymlinks(
	projectRoot, homeDir string,
	targets, activeSkills []string,
) ([]StaleManagedSymlink, error) {
	snapshots, err := ScanTargets(projectRoot, homeDir, targets)
	if err != nil {
		return nil, err
	}

	storeDir := filepath.Join(homeDir, StoreDirName)

	return listStaleManagedSymlinksFromSnapshots(storeDir, snapshots, activeSkills, nil), nil
}

// listStaleManagedSymlinksFromSnapshots derives stale managed symlinks from
// pre-scanned target snapshots. When missingStoreSet is non-nil (populated
// from partitionStoreSkills for all activeSkills), store absence is checked
// without extra os.Lstat syscalls.
func listStaleManagedSymlinksFromSnapshots(
	storeDir string,
	snapshots []TargetSnapshot,
	activeSkills []string,
	missingStoreSet map[string]struct{},
) []StaleManagedSymlink {
	activeSet := toStringSet(activeSkills)
	stale := make([]StaleManagedSymlink, 0)

	for _, snap := range snapshots {
		for _, entry := range snap.Entries {
			if !IsManagedKind(entry.Kind) {
				continue
			}

			if _, ok := activeSet[entry.Name]; !ok {
				stale = append(stale, StaleManagedSymlink{
					Target:   snap.Target,
					Skill:    entry.Name,
					LinkPath: entry.Path,
				})

				continue
			}

			if entry.Kind != fsx.EntryManagedDangling {
				continue
			}

			// Preserve a linked skill whose external directory is missing, since
			// its store symlink still exists. Prune only when the store entry
			// itself is gone.
			storeMissing := false
			if missingStoreSet != nil {
				_, storeMissing = missingStoreSet[entry.Name]
			} else if _, statErr := os.Lstat(filepath.Join(storeDir, entry.Name)); errors.Is(statErr, fs.ErrNotExist) {
				storeMissing = true
			}

			if storeMissing {
				stale = append(stale, StaleManagedSymlink{
					Target:   snap.Target,
					Skill:    entry.Name,
					LinkPath: entry.Path,
				})
			}
		}
	}

	return stale
}

// PruneStaleManagedSymlinks removes all stale ars-managed symlinks across
// targets while leaving active managed symlinks and unmanaged entries untouched.
func PruneStaleManagedSymlinks(
	projectRoot, homeDir string,
	targets, activeSkills []string,
	dryRun bool,
) ([]SymlinkAction, error) {
	stale, err := ListStaleManagedSymlinks(projectRoot, homeDir, targets, activeSkills)
	if err != nil {
		return nil, err
	}

	return pruneStaleManagedSymlinks(stale, dryRun)
}

// pruneStaleManagedSymlinks unlinks each stale managed symlink (unless dryRun)
// and returns the corresponding prune actions.
func pruneStaleManagedSymlinks(stale []StaleManagedSymlink, dryRun bool) ([]SymlinkAction, error) {
	actions := make([]SymlinkAction, 0, len(stale))
	for _, item := range stale {
		if !dryRun {
			if err := fsx.UnlinkOnly(item.LinkPath); err != nil {
				return nil, fmt.Errorf("unlink %s: %w", item.LinkPath, err)
			}
		}

		actions = append(actions, SymlinkAction{
			Kind:     "prune",
			Target:   item.Target + "/" + item.Skill,
			Skill:    item.Skill,
			LinkPath: item.LinkPath,
			Detail:   fmt.Sprintf("pruned stale symlink %s/%s", item.Target, item.Skill),
		})
	}

	return actions, nil
}

// HasStaleManagedSymlinks reports whether any configured target contains a
// managed symlink outside activeSkills or pointing to a missing store entry.
func HasStaleManagedSymlinks(projectRoot, homeDir string, targets, activeSkills []string) (bool, error) {
	stale, err := ListStaleManagedSymlinks(projectRoot, homeDir, targets, activeSkills)
	if err != nil {
		return false, err
	}

	return len(stale) > 0, nil
}

// RemoveTarget unlinks all managed symlinks in target and removes the target
// directory itself only if it is empty afterward. Unmanaged entries are never
// modified or deleted.
func RemoveTarget(projectRoot, homeDir, target string, dryRun bool) ([]SymlinkAction, error) {
	snap, err := ScanTarget(projectRoot, homeDir, target)
	if err != nil {
		return nil, err
	}

	if !snap.Exists {
		return []SymlinkAction{}, nil
	}

	actions := make([]SymlinkAction, 0)
	unmanagedRemaining := 0

	for _, entry := range snap.Entries {
		if !isManagedKind(entry.Kind) {
			unmanagedRemaining++

			continue
		}

		if !dryRun {
			if err := fsx.UnlinkOnly(entry.Path); err != nil {
				return nil, fmt.Errorf("unlink %s: %w", entry.Path, err)
			}
		}

		actions = append(actions, SymlinkAction{
			Kind:     "unlink",
			Target:   snap.Target + "/" + entry.Name,
			Skill:    entry.Name,
			LinkPath: entry.Path,
			Detail:   fmt.Sprintf("unlinked %s/%s", snap.Target, entry.Name),
		})
	}

	if unmanagedRemaining == 0 {
		removed, err := removeEmptyTargetDir(snap.Dir, dryRun)
		if err != nil {
			return nil, err
		}

		if removed {
			actions = append(actions, SymlinkAction{
				Kind:     "remove-target-dir",
				Target:   snap.Target,
				LinkPath: snap.Dir,
				Detail:   "removed empty target directory " + snap.Target,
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

// IsManagedKind reports whether kind represents an ars-managed symlink.
func IsManagedKind(kind fsx.EntryKind) bool {
	switch kind {
	case fsx.EntryManaged, fsx.EntryManagedWrongDest, fsx.EntryManagedDangling:
		return true
	case fsx.EntryMissing, fsx.EntryUnmanagedSymlink, fsx.EntryUnmanagedDir, fsx.EntryUnmanagedFile:
		return false
	default:
		return false
	}
}

// isManagedKind reports whether kind represents an ars-managed symlink.
func isManagedKind(kind fsx.EntryKind) bool {
	return IsManagedKind(kind)
}

// hasSkillMD reports whether dir contains a non-directory SKILL.md entry.
func hasSkillMD(dir string) bool {
	ok, err := fsx.CheckSkillManifest(dir, fsx.SkillManifestFollowSymlink)

	return err == nil && ok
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
	target     string
	targetDir  string
	skill      string
	classifier *fsx.TargetClassifier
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

	classifier, err := fsx.NewTargetClassifier(storeDir)
	if err != nil {
		return nil, err
	}

	for _, target := range sortedUniqueStrings(opts.Targets) {
		target, targetDir, err := resolveContainedTargetDir(opts.ProjectRoot, target)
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
				target:     target,
				targetDir:  targetDir,
				skill:      skill,
				classifier: classifier,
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

	kind, _, err := req.classifier.ClassifyEntry(linkPath)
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
		Target:   req.target + "/" + req.skill,
		Skill:    req.skill,
		LinkPath: linkPath,
		Detail:   fmt.Sprintf("unlinked %s/%s", req.target, req.skill),
	}, true, nil
}

// PreviewSkillLinks classifies each target entry for skillName without
// requiring the skill to exist in the library store yet, using
// ResolveContainedTargetDir and a shared fsx.TargetClassifier so dry-run
// previews match LinkSkillsToTargets.
func PreviewSkillLinks(
	projectRoot, homeDir string,
	targets []string,
	skillName string,
) ([]SymlinkAction, []SymlinkConflict, error) {
	storeDir, err := schema.CanonicalStoreDir(homeDir)
	if err != nil {
		return nil, nil, err
	}

	classifier, err := fsx.NewTargetClassifier(storeDir)
	if err != nil {
		return nil, nil, err
	}

	wantDest := filepath.Join(storeDir, skillName)
	actions := make([]SymlinkAction, 0, len(targets))
	conflicts := make([]SymlinkConflict, 0)

	for _, target := range sortedUniqueStrings(targets) {
		normTarget, targetDir, err := ResolveContainedTargetDir(projectRoot, target)
		if err != nil {
			return nil, nil, err
		}

		linkPath := filepath.Join(targetDir, skillName)

		info, err := classifier.ClassifyEntryInfo(linkPath)
		if err != nil {
			return nil, nil, fmt.Errorf("inspect target %s/%s: %w", normTarget, skillName, err)
		}

		switch info.Kind {
		case fsx.EntryMissing:
			actions = append(actions, SymlinkAction{
				Kind:     "link",
				Target:   normTarget,
				Skill:    skillName,
				LinkPath: linkPath,
				DestPath: wantDest,
				Detail:   fmt.Sprintf("link %s/%s -> %s", normTarget, skillName, wantDest),
			})
		case fsx.EntryManaged, fsx.EntryManagedDangling:
			if info.RawTarget == wantDest {
				continue
			}

			actions = append(actions, SymlinkAction{
				Kind:     "repair-link",
				Target:   normTarget,
				Skill:    skillName,
				LinkPath: linkPath,
				DestPath: wantDest,
				Detail:   fmt.Sprintf("repair %s/%s -> %s", normTarget, skillName, wantDest),
			})
		case fsx.EntryManagedWrongDest:
			actions = append(actions, SymlinkAction{
				Kind:     "repair-link",
				Target:   normTarget,
				Skill:    skillName,
				LinkPath: linkPath,
				DestPath: wantDest,
				Detail:   fmt.Sprintf("repair %s/%s -> %s", normTarget, skillName, wantDest),
			})
		case fsx.EntryUnmanagedDir, fsx.EntryUnmanagedFile, fsx.EntryUnmanagedSymlink:
			conflicts = append(conflicts, SymlinkConflict{
				Target:    normTarget,
				Skill:     skillName,
				LinkPath:  linkPath,
				EntryKind: info.Kind,
				Hint:      "remove or move the unmanaged entry, or run 'ars import' to adopt it",
			})
		}
	}

	return actions, conflicts, nil
}

// PreviewSkillLinksForManifest loads projectRoot/ars.json and previews target
// symlinks and conflicts for skillName via PreviewSkillLinks.
func PreviewSkillLinksForManifest(
	projectRoot, homeDir, skillName string,
) ([]SymlinkAction, []SymlinkConflict, error) {
	m, err := schema.LoadManifest(filepath.Join(projectRoot, schema.ManifestFilename))
	if err != nil {
		return nil, nil, fmt.Errorf("load %s: %w", schema.ManifestFilename, err)
	}

	return PreviewSkillLinks(projectRoot, homeDir, m.Targets, skillName)
}

const tempLinkRandomBytes = 8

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

// CreateTargetSymlink verifies target containment under projectRoot, ensures
// the target directory exists, and creates linkPath -> destPath only if the
// entry is currently absent.
func CreateTargetSymlink(projectRoot, target, storeDir, linkPath, destPath string) (bool, string, error) {
	_, targetDir, err := ResolveContainedTargetDir(projectRoot, target)
	if err != nil {
		return false, "", fmt.Errorf("re-verify target %q: %w", target, err)
	}

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return false, "", fmt.Errorf("create target directory %s: %w", targetDir, err)
	}

	kind, _, err := fsx.ClassifyTargetEntry(linkPath, storeDir)
	if err != nil {
		return false, "", fmt.Errorf("re-classify %s: %w", linkPath, err)
	}

	if kind != fsx.EntryMissing {
		return false, fmt.Sprintf("skipped %s (entry already exists as %s)", linkPath, kind), nil
	}

	if err := os.Symlink(destPath, linkPath); err != nil {
		return false, "", fmt.Errorf("create symlink %s -> %s: %w", linkPath, destPath, err)
	}

	return true, "", nil
}

// RepairManagedSymlink atomically replaces a mispointed managed symlink via a
// sibling temporary symlink + rename after re-verifying it is still mispointed.
func RepairManagedSymlink(storeDir, linkPath, destPath string) (bool, string, error) {
	kind, _, err := fsx.ClassifyTargetEntry(linkPath, storeDir)
	if err != nil {
		return false, "", fmt.Errorf("re-classify %s: %w", linkPath, err)
	}

	if kind != fsx.EntryManagedWrongDest {
		return false, fmt.Sprintf("skipped %s (no longer a mispointed managed symlink)", linkPath), nil
	}

	if err := atomicReplaceSymlink(linkPath, destPath); err != nil {
		return false, "", err
	}

	return true, "", nil
}

// UnlinkManagedSymlink re-verifies that linkPath is an ars-managed symlink
// before unlinking it via fsx.UnlinkOnly. Missing entries return (true, detail, nil).
func UnlinkManagedSymlink(storeDir, linkPath string) (bool, string, error) {
	kind, _, err := fsx.ClassifyTargetEntry(linkPath, storeDir)
	if err != nil {
		return false, "", fmt.Errorf("re-classify %s: %w", linkPath, err)
	}

	if kind == fsx.EntryMissing {
		return true, "already removed " + linkPath, nil
	}

	if !isManagedKind(kind) {
		return false, fmt.Sprintf("skipped %s (no longer a managed symlink)", linkPath), nil
	}

	if err := fsx.UnlinkOnly(linkPath); err != nil {
		return false, "", fmt.Errorf("unlink %s: %w", linkPath, err)
	}

	return true, "", nil
}
