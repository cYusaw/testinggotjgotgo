// File status.go implements read-only project status inspection ("ars status"
// / "ars st"), drift detection, and deterministic 9-tier next-action selection.

package inspect

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/not-lucky/ars/internal/budget"
	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// StatusOptions configures a read-only project status check.
type StatusOptions struct {
	HomeDir     string
	ProjectRoot string
}

// StatusTarget summarizes managed and unmanaged entries in a configured target.
type StatusTarget struct {
	Path      string `json:"path"`
	Managed   int    `json:"managed"`
	Unmanaged int    `json:"unmanaged"`
}

// StatusProfile summarizes an attached profile and any drift from its snapshot.
type StatusProfile struct {
	Name    string   `json:"name"`
	Drifted bool     `json:"drifted"`
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

// StatusBudget summarizes active metadata token usage against the configured cap.
type StatusBudget struct {
	MetadataTokens    int  `json:"metadataTokens"`
	MaxMetadataTokens int  `json:"maxMetadataTokens"`
	Exceeded          bool `json:"exceeded"`
}

// StatusDrift reports project-to-store sync status and informational drift.
type StatusDrift struct {
	InSync          bool     `json:"inSync"`
	GitHygieneStale bool     `json:"gitHygieneStale"`
	MissingSymlinks []string `json:"missingSymlinks"`
	StaleSymlinks   []string `json:"staleSymlinks"`
	Conflicts       []string `json:"conflicts"`
	MissingStore    []string `json:"missingStore"`
	LocallyEdited   []string `json:"locallyEdited"`
}

// StatusResult holds the full project status report.
type StatusResult struct {
	ProjectRoot  string          `json:"projectRoot"`
	ManifestPath string          `json:"manifestPath"`
	Targets      []StatusTarget  `json:"targets"`
	Profiles     []StatusProfile `json:"profiles"`
	ActiveCount  int             `json:"activeCount"`
	MutedCount   int             `json:"mutedCount"`
	Budget       StatusBudget    `json:"budget"`
	Drift        StatusDrift     `json:"drift"`
	NextAction   string          `json:"nextAction"`
}

// driftDetails captures both the exported StatusDrift fields and internal
// distinctions needed to select the exact nextAction tier.
type driftDetails struct {
	drift              StatusDrift
	hasStaleOrDangling bool
	hasMispointed      bool
	gitHygieneCorrupt  bool
	fetchableMissing   []string
	unfetchableMissing []string
}

// LibrarySummary returns the total skill count and profile count in the local
// library for the outside-project status diagnostic.
func LibrarySummary(homeDir string) (int, int, error) {
	cfg, lockFile, err := loadLibraryConfigAndLock(homeDir)
	if err != nil {
		return 0, 0, err
	}

	skills, err := DiscoverLibrarySkills(storeDirPath(homeDir), lockFile)
	if err != nil {
		return 0, 0, err
	}

	profileCount := 0
	if cfg != nil {
		profileCount = len(cfg.Profiles)
	}

	return len(skills), profileCount, nil
}

// Status inspects an initialized project and returns targets, profiles, active
// counts, token budget, drift details, and the highest-priority nextAction.
func Status(ctx context.Context, opts StatusOptions) (StatusResult, error) {
	if err := ctx.Err(); err != nil {
		return StatusResult{}, err
	}

	cfg, lockFile, err := loadLibraryConfigAndLock(opts.HomeDir)
	if err != nil {
		return StatusResult{}, err
	}

	manifestPath := filepath.Join(opts.ProjectRoot, project.ManifestFilename)

	manifest, err := schema.LoadManifest(manifestPath)
	if err != nil {
		return StatusResult{}, fmt.Errorf("load project manifest: %w", err)
	}

	return buildStatusResult(ctx, opts.HomeDir, opts.ProjectRoot, manifestPath, manifest, cfg, lockFile)
}

type targetScannerFunc func(projectRoot, homeDir string, targets []string) ([]project.TargetSnapshot, error)

// buildStatusResult evaluates status from an already-loaded manifest, config,
// and lockfile (shared by Status and Projects).
func buildStatusResult(
	ctx context.Context,
	homeDir, projectRoot, manifestPath string,
	manifest *schema.Manifest,
	cfg *schema.Config,
	lockFile *schema.LockFile,
) (StatusResult, error) {
	return buildStatusResultWithScanner(
		ctx,
		homeDir,
		projectRoot,
		manifestPath,
		manifest,
		cfg,
		lockFile,
		project.ScanTargets,
	)
}

func buildStatusResultWithScanner(
	ctx context.Context,
	homeDir, projectRoot, manifestPath string,
	manifest *schema.Manifest,
	cfg *schema.Config,
	lockFile *schema.LockFile,
	scanTargets targetScannerFunc,
) (StatusResult, error) {
	res := project.ResolveActive(manifest, cfg)

	snapshots, err := scanTargets(projectRoot, homeDir, manifest.Targets)
	if err != nil {
		return StatusResult{}, fmt.Errorf("inspect targets: %w", err)
	}

	targets := make([]StatusTarget, 0, len(snapshots))
	for _, snap := range snapshots {
		targets = append(targets, StatusTarget{
			Path:      snap.Target,
			Managed:   snap.Managed,
			Unmanaged: snap.Unmanaged,
		})
	}

	profiles, hasDriftedProfiles := buildStatusProfiles(manifest, res.Drifts)

	budgetRes, err := budget.Calculate(budget.Options{
		HomeDir:     homeDir,
		Skills:      res.Active,
		TokenBudget: tokenBudgetConfig(cfg),
		Sources:     manifest.Sources,
	})
	if err != nil {
		return StatusResult{}, fmt.Errorf("calculate budget: %w", err)
	}

	details, err := evaluateProjectDriftWithSnapshots(
		ctx,
		homeDir,
		projectRoot,
		manifest,
		res.Active,
		cfg,
		lockFile,
		snapshots,
	)
	if err != nil {
		return StatusResult{}, err
	}

	nextAction := selectNextAction(details, hasDriftedProfiles)

	return StatusResult{
		ProjectRoot:  projectRoot,
		ManifestPath: manifestPath,
		Targets:      targets,
		Profiles:     profiles,
		ActiveCount:  len(res.Active),
		MutedCount:   len(manifest.Disabled),
		Budget: StatusBudget{
			MetadataTokens:    budgetRes.TotalMetadataTokens,
			MaxMetadataTokens: budgetRes.MaxMetadataTokens,
			Exceeded:          budgetRes.Exceeded,
		},
		Drift:      details.drift,
		NextAction: nextAction,
	}, nil
}

// buildStatusProfiles formats attached profiles and flags any snapshot drift.
func buildStatusProfiles(
	manifest *schema.Manifest,
	drifts []project.ProfileDrift,
) ([]StatusProfile, bool) {
	driftMap := make(map[string]project.ProfileDrift, len(drifts))
	for _, d := range drifts {
		driftMap[d.Profile] = d
	}

	out := make([]StatusProfile, 0, len(manifest.Profiles))
	hasDrifted := false

	for _, name := range manifest.Profiles {
		sp := StatusProfile{
			Name:    name,
			Added:   []string{},
			Removed: []string{},
		}

		if d, ok := driftMap[name]; ok {
			sp.Drifted = true
			hasDrifted = true

			if len(d.Added) > 0 {
				sp.Added = slices.Clone(d.Added)
			}

			if len(d.Removed) > 0 {
				sp.Removed = slices.Clone(d.Removed)
			}
		}

		out = append(out, sp)
	}

	return out, hasDrifted
}

// evaluateProjectSync inspects store presence, active target symlinks, and
// stale managed symlinks, computing InSync from those four collections only.
func evaluateProjectSync(
	ctx context.Context,
	homeDir, projectRoot string,
	manifest *schema.Manifest,
	activeSkills []string,
) (driftDetails, error) {
	if err := ctx.Err(); err != nil {
		return driftDetails{}, err
	}

	snapshots, err := project.ScanTargets(projectRoot, homeDir, manifest.Targets)
	if err != nil {
		return driftDetails{}, fmt.Errorf("inspect targets: %w", err)
	}

	return evaluateProjectSyncWithSnapshots(ctx, homeDir, manifest, activeSkills, snapshots)
}

// evaluateProjectSyncWithSnapshots evaluates core sync status from pre-scanned
// target snapshots without re-reading or re-classifying target directories.
func evaluateProjectSyncWithSnapshots(
	ctx context.Context,
	homeDir string,
	manifest *schema.Manifest,
	activeSkills []string,
	snapshots []project.TargetSnapshot,
) (driftDetails, error) {
	if err := ctx.Err(); err != nil {
		return driftDetails{}, err
	}

	storeDir := storeDirPath(homeDir)

	installable, missingStore, err := partitionActiveStoreSkills(storeDir, activeSkills)
	if err != nil {
		return driftDetails{}, err
	}

	fetchableMissing, unfetchableMissing := partitionMissingBySource(missingStore, manifest.Sources)

	missingSet := make(map[string]struct{})
	staleSet := make(map[string]struct{})
	conflictSet := make(map[string]struct{})

	hasMispointed := false
	hasStaleOrDangling := false

	evaluateTargetSnapshots(
		snapshots,
		activeSkills,
		installable,
		missingStore,
		missingSet,
		staleSet,
		conflictSet,
		&hasMispointed,
		&hasStaleOrDangling,
	)

	missingSymlinks := sortedKeysOrEmpty(missingSet)
	staleSymlinks := sortedKeysOrEmpty(staleSet)
	conflicts := sortedKeysOrEmpty(conflictSet)

	inSync := len(missingSymlinks) == 0 &&
		len(staleSymlinks) == 0 &&
		len(conflicts) == 0 &&
		len(missingStore) == 0

	return driftDetails{
		drift: StatusDrift{
			InSync:          inSync,
			MissingSymlinks: missingSymlinks,
			StaleSymlinks:   staleSymlinks,
			Conflicts:       conflicts,
			MissingStore:    missingStore,
			LocallyEdited:   []string{},
		},
		hasStaleOrDangling: hasStaleOrDangling,
		hasMispointed:      hasMispointed,
		fetchableMissing:   fetchableMissing,
		unfetchableMissing: unfetchableMissing,
	}, nil
}

// evaluateProjectDriftWithSnapshots evaluates project drift from pre-scanned
// target snapshots, adding git hygiene and locally edited git skill checks on
// top of core sync evaluation.
func evaluateProjectDriftWithSnapshots(
	ctx context.Context,
	homeDir, projectRoot string,
	manifest *schema.Manifest,
	activeSkills []string,
	cfg *schema.Config,
	lockFile *schema.LockFile,
	snapshots []project.TargetSnapshot,
) (driftDetails, error) {
	details, err := evaluateProjectSyncWithSnapshots(ctx, homeDir, manifest, activeSkills, snapshots)
	if err != nil {
		return driftDetails{}, err
	}

	effectiveMode, _ := project.ResolveIgnoreMode(manifest, cfg)

	gitHygieneCorrupt := false

	gitHygieneStale, _, err := project.IsGitHygieneStale(ctx, projectRoot, manifest, activeSkills, effectiveMode)
	if err != nil {
		if !errors.Is(err, project.ErrCorruptIgnoreBlock) {
			return driftDetails{}, fmt.Errorf("check git hygiene: %w", err)
		}

		gitHygieneStale = true
		gitHygieneCorrupt = true
	}

	locallyEdited, err := collectLocallyEditedActive(ctx, storeDirPath(homeDir), activeSkills, lockFile)
	if err != nil {
		return driftDetails{}, err
	}

	details.drift.GitHygieneStale = gitHygieneStale
	details.drift.LocallyEdited = locallyEdited
	details.gitHygieneCorrupt = gitHygieneCorrupt

	return details, nil
}

// partitionActiveStoreSkills separates active skills into those present in the
// store (via Lstat so linked skills count as present) and those missing.
func partitionActiveStoreSkills(storeDir string, activeSkills []string) ([]string, []string, error) {
	installable := make([]string, 0, len(activeSkills))
	missing := make([]string, 0)

	for _, name := range activeSkills {
		storePath := filepath.Join(storeDir, name)

		_, err := os.Lstat(storePath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, name)

				continue
			}

			return nil, nil, fmt.Errorf("lstat store entry %s: %w", storePath, err)
		}

		installable = append(installable, name)
	}

	slices.Sort(installable)
	slices.Sort(missing)

	return installable, missing, nil
}

// partitionMissingBySource splits missing store skills into those with a
// manifest source entry (fetchable) and those without (unfetchable).
func partitionMissingBySource(
	missingStore []string,
	sources map[string]schema.SourceEntry,
) ([]string, []string) {
	fetchable := make([]string, 0)
	unfetchable := make([]string, 0)

	for _, name := range missingStore {
		if _, ok := sources[name]; ok {
			fetchable = append(fetchable, name)
		} else {
			unfetchable = append(unfetchable, name)
		}
	}

	return fetchable, unfetchable
}

// evaluateTargetSnapshots derives missing symlinks, mispointed symlinks,
// unmanaged conflicts, and stale managed symlinks from pre-scanned target
// snapshots and the already-computed missingStore partition.
func evaluateTargetSnapshots(
	snapshots []project.TargetSnapshot,
	activeSkills, installable, missingStore []string,
	missingSet, staleSet, conflictSet map[string]struct{},
	hasMispointed, hasStaleOrDangling *bool,
) {
	activeSet := make(map[string]struct{}, len(activeSkills))
	for _, name := range activeSkills {
		activeSet[name] = struct{}{}
	}

	missingStoreSet := make(map[string]struct{}, len(missingStore))
	for _, name := range missingStore {
		missingStoreSet[name] = struct{}{}
	}

	for _, snap := range snapshots {
		inspectInstallableTargetLinks(snap, installable, missingSet, staleSet, conflictSet, hasMispointed)
		inspectMissingStoreConflicts(snap, missingStore, conflictSet)
		inspectStaleTargetLinks(snap, activeSet, missingStoreSet, staleSet, hasStaleOrDangling)
	}
}

// inspectInstallableTargetLinks checks installable skills against a target
// snapshot to record missing symlinks, mispointed symlinks, and conflicts.
func inspectInstallableTargetLinks(
	snap project.TargetSnapshot,
	installable []string,
	missingSet, staleSet, conflictSet map[string]struct{},
	hasMispointed *bool,
) {
	for _, skillName := range installable {
		kind := fsx.EntryMissing
		if entry, ok := snap.ByName[skillName]; ok {
			kind = entry.Kind
		}

		key := snap.Target + "/" + skillName

		switch kind {
		case fsx.EntryMissing:
			missingSet[key] = struct{}{}
		case fsx.EntryManagedWrongDest:
			staleSet[key] = struct{}{}
			*hasMispointed = true
		case fsx.EntryUnmanagedFile, fsx.EntryUnmanagedDir, fsx.EntryUnmanagedSymlink:
			conflictSet[key] = struct{}{}
		case fsx.EntryManaged, fsx.EntryManagedDangling:
			// Managed symlink is in place.
		}
	}
}

// inspectMissingStoreConflicts records unmanaged target entries blocking
// active skills that are missing from the local store.
func inspectMissingStoreConflicts(
	snap project.TargetSnapshot,
	missingStore []string,
	conflictSet map[string]struct{},
) {
	for _, skillName := range missingStore {
		entry, ok := snap.ByName[skillName]
		if !ok {
			continue
		}

		if entry.Kind == fsx.EntryUnmanagedFile ||
			entry.Kind == fsx.EntryUnmanagedDir ||
			entry.Kind == fsx.EntryUnmanagedSymlink {
			conflictSet[snap.Target+"/"+skillName] = struct{}{}
		}
	}
}

// inspectStaleTargetLinks records managed symlinks outside activeSet or
// dangling because their store entry is in missingStoreSet.
func inspectStaleTargetLinks(
	snap project.TargetSnapshot,
	activeSet, missingStoreSet map[string]struct{},
	staleSet map[string]struct{},
	hasStaleOrDangling *bool,
) {
	for _, entry := range snap.Entries {
		if !project.IsManagedKind(entry.Kind) {
			continue
		}

		if _, active := activeSet[entry.Name]; !active {
			staleSet[snap.Target+"/"+entry.Name] = struct{}{}
			*hasStaleOrDangling = true

			continue
		}

		if entry.Kind != fsx.EntryManagedDangling {
			continue
		}

		if _, missing := missingStoreSet[entry.Name]; missing {
			staleSet[snap.Target+"/"+entry.Name] = struct{}{}
			*hasStaleOrDangling = true
		}
	}
}

// collectLocallyEditedActive returns the sorted active git skills whose store
// directory hash differs from lock.json.
func collectLocallyEditedActive(
	ctx context.Context,
	storeDir string,
	activeSkills []string,
	lockFile *schema.LockFile,
) ([]string, error) {
	edited := make([]string, 0)
	if lockFile == nil {
		return edited, nil
	}

	for _, name := range activeSkills {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		entry, ok := lockFile.Skills[name]
		if !ok {
			continue
		}

		mod, err := isLocallyEdited(filepath.Join(storeDir, name), entry)
		if err != nil {
			return nil, err
		}

		if mod {
			edited = append(edited, name)
		}
	}

	slices.Sort(edited)

	return edited, nil
}

// selectNextAction returns the single highest-priority next-action command
// following the deterministic 9-tier precedence order.
func selectNextAction(d driftDetails, hasDriftedProfiles bool) string {
	switch {
	case len(d.drift.Conflicts) > 0:
		return fmt.Sprintf("ars import %s --move --on-conflict replace", d.drift.Conflicts[0])
	case len(d.fetchableMissing) > 0 && d.hasStaleOrDangling:
		return "ars sync --apply"
	case len(d.fetchableMissing) > 0:
		return "ars sync --fetch"
	case len(d.unfetchableMissing) > 0:
		return "ars add <source>"
	case d.hasStaleOrDangling:
		return "ars sync --prune"
	case len(d.drift.MissingSymlinks) > 0 || d.hasMispointed:
		return "ars sync"
	case d.gitHygieneCorrupt:
		return "ars doctor"
	case d.drift.GitHygieneStale:
		return "ars doctor --fix"
	case hasDriftedProfiles:
		return "ars sync --refresh-snapshots"
	default:
		return ""
	}
}

// sortedKeysOrEmpty returns sorted map keys or a non-nil empty slice.
func sortedKeysOrEmpty(m map[string]struct{}) []string {
	if len(m) == 0 {
		return []string{}
	}

	return slices.Sorted(maps.Keys(m))
}

// tokenBudgetConfig returns cfg.TokenBudget when cfg is non-nil.
func tokenBudgetConfig(cfg *schema.Config) *schema.TokenBudgetConfig {
	if cfg == nil {
		return nil
	}

	return cfg.TokenBudget
}
