// File targets.go implements target listing, addition, and safe removal for
// an initialized ars project.

package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

// TargetInfo summarizes a configured project target directory.
type TargetInfo struct {
	Path      string `json:"path"`
	Managed   int    `json:"managed"`
	Unmanaged int    `json:"unmanaged"`
}

// TargetsOptions configures AddTargets or RemoveTargets.
type TargetsOptions struct {
	HomeDir     string
	ProjectRoot string
	Targets     []string
	DryRun      bool
	Now         time.Time
}

// TargetsResult reports the outcome of AddTargets or RemoveTargets.
type TargetsResult struct {
	Added               []string
	Removed             []string
	UnknownTargets      []string
	Actions             []SymlinkAction
	Conflicts           []SymlinkConflict
	MissingStore        []string
	MissingStoreSources map[string]string
	EmptyTargetsWarning bool
	WorktreeWarning     string
	InGit               bool
	ExcludeSkippedNoGit bool
}

// UnknownTargetsError is returned by RemoveTargets when none of the requested
// paths match any configured target in ars.json.
type UnknownTargetsError struct {
	Unknown     []string
	Suggestions []string
}

// Error implements the error interface.
func (e *UnknownTargetsError) Error() string {
	if len(e.Unknown) == 1 {
		return fmt.Sprintf("target %q is not configured in ars.json", e.Unknown[0])
	}

	return fmt.Sprintf("none of the specified targets are configured in ars.json (%d unknown)", len(e.Unknown))
}

// ListTargets inspects every configured target in m and returns its managed
// symlink and unmanaged entry counts.
func ListTargets(projectRoot, homeDir string, m *schema.Manifest) ([]TargetInfo, error) {
	if m == nil || len(m.Targets) == 0 {
		return []TargetInfo{}, nil
	}

	storeDir := filepath.Join(homeDir, StoreDirName)

	classifier, err := fsx.NewTargetClassifier(storeDir)
	if err != nil {
		return nil, err
	}

	sortedTargets := sortedUniqueStrings(m.Targets)
	out := make([]TargetInfo, 0, len(sortedTargets))

	for _, target := range sortedTargets {
		snap, err := scanTargetWithClassifier(projectRoot, target, classifier, os.ReadDir)
		if err != nil {
			return nil, err
		}

		out = append(out, TargetInfo{
			Path:      target,
			Managed:   snap.Managed,
			Unmanaged: snap.Unmanaged,
		})
	}

	return out, nil
}

// AddTargets validates and adds target paths to ars.json, immediately links
// active skills into newly added targets, refreshes Git hygiene, and updates
// projects.json. Existing targets are treated as idempotent no-ops.
func AddTargets(ctx context.Context, opts TargetsOptions) (TargetsResult, error) {
	normalized, m, cfg, err := loadTargetsMutationState(opts)
	if err != nil {
		return TargetsResult{}, err
	}

	added := appendNewTargets(m, normalized)
	res := newTargetsResult(added, nil, nil)

	if len(added) == 0 {
		return res, nil
	}

	resolved := ResolveActive(m, cfg)

	if err := preflightTargetMutation(ctx, targetPreflightReq{
		opts:           opts,
		checkTargets:   added,
		finalTargets:   m.Targets,
		manifest:       m,
		cfg:            cfg,
		active:         resolved.Active,
		willCreateDirs: !opts.DryRun && len(resolved.Active) > 0,
	}); err != nil {
		return TargetsResult{}, err
	}

	if err := saveManifestIfLive(opts, m); err != nil {
		return TargetsResult{}, err
	}

	for _, t := range added {
		res.Actions = append(res.Actions, SymlinkAction{
			Kind:   "add-target",
			Target: t,
			Detail: "added target " + t,
		})
	}

	linkRes, err := LinkSkillsToTargets(
		opts.ProjectRoot,
		opts.HomeDir,
		added,
		resolved.Active,
		opts.DryRun,
	)
	if err != nil {
		return TargetsResult{}, err
	}

	res.Actions = append(res.Actions, linkRes.Actions...)
	res.Conflicts = linkRes.Conflicts
	res.MissingStore = linkRes.MissingStore

	for _, skill := range linkRes.MissingStore {
		if entry, ok := m.Sources[skill]; ok && entry.Source != "" {
			res.MissingStoreSources[skill] = entry.Source
		}
	}

	if err := finalizeTargetMutation(
		ctx,
		opts,
		m,
		cfg,
		resolved.Active,
		&res,
	); err != nil {
		return TargetsResult{}, err
	}

	return res, nil
}

// PreflightRemoveTargets validates target paths and verifies at least one
// matches ars.json without creating homeDir or acquiring locks.
func PreflightRemoveTargets(projectRoot string, rawTargets []string) error {
	normalized, err := normalizeTargetList(rawTargets)
	if err != nil {
		return err
	}

	m, err := schema.LoadManifest(filepath.Join(projectRoot, ManifestFilename))
	if err != nil {
		return fmt.Errorf("load manifest: %w", err)
	}

	matched, unknown := partitionConfiguredTargets(m.Targets, normalized)
	if len(matched) == 0 {
		var suggestions []string
		if len(unknown) > 0 {
			suggestions = naming.Suggest(unknown[0], m.Targets, 3)
		}

		return &UnknownTargetsError{
			Unknown:     unknown,
			Suggestions: suggestions,
		}
	}

	return nil
}

// RemoveTargets removes matched targets from ars.json, unlinks their managed
// symlinks, deletes target directories only if empty afterward, refreshes Git
// hygiene, and updates projects.json. If zero requested paths match configured
// targets, it returns *UnknownTargetsError without mutating disk.
func RemoveTargets(ctx context.Context, opts TargetsOptions) (TargetsResult, error) {
	normalized, m, cfg, err := loadTargetsMutationState(opts)
	if err != nil {
		return TargetsResult{}, err
	}

	matched, unknown := partitionConfiguredTargets(m.Targets, normalized)
	if len(matched) == 0 {
		var suggestions []string
		if len(unknown) > 0 {
			suggestions = naming.Suggest(unknown[0], m.Targets, 3)
		}

		return TargetsResult{}, &UnknownTargetsError{
			Unknown:     unknown,
			Suggestions: suggestions,
		}
	}

	remaining := dropTargets(m.Targets, matched)
	resolved := ResolveActive(m, cfg)

	if err := preflightTargetMutation(ctx, targetPreflightReq{
		opts:         opts,
		checkTargets: matched,
		finalTargets: remaining,
		manifest:     m,
		cfg:          cfg,
		active:       resolved.Active,
	}); err != nil {
		return TargetsResult{}, err
	}

	res := newTargetsResult(nil, matched, unknown)

	m.Targets = remaining
	res.EmptyTargetsWarning = len(m.Targets) == 0

	// Persist manifest before mutating target directories so a failed write
	// never leaves disk out of sync with ars.json (matching AddTargets).
	if err := saveManifestIfLive(opts, m); err != nil {
		return TargetsResult{}, err
	}

	for _, t := range matched {
		rmActions, rmErr := RemoveTarget(
			opts.ProjectRoot,
			opts.HomeDir,
			t,
			opts.DryRun,
		)
		if rmErr != nil {
			return TargetsResult{}, rmErr
		}

		res.Actions = append(res.Actions, rmActions...)
		res.Actions = append(res.Actions, SymlinkAction{
			Kind:   "remove-target",
			Target: t,
			Detail: "removed target " + t,
		})
	}

	if err := finalizeTargetMutation(
		ctx,
		opts,
		m,
		cfg,
		resolved.Active,
		&res,
	); err != nil {
		return TargetsResult{}, err
	}

	return res, nil
}

// loadTargetsMutationState validates requested target paths and loads ars.json
// and config.json.
func loadTargetsMutationState(opts TargetsOptions) ([]string, *schema.Manifest, *schema.Config, error) {
	normalized, err := normalizeTargetList(opts.Targets)
	if err != nil {
		return nil, nil, nil, err
	}

	m, err := schema.LoadManifest(filepath.Join(opts.ProjectRoot, ManifestFilename))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load manifest: %w", err)
	}

	cfg, err := schema.LoadConfig(filepath.Join(opts.HomeDir, schema.ConfigFilename))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load config: %w", err)
	}

	return normalized, m, cfg, nil
}

// newTargetsResult constructs an initialized TargetsResult with non-nil slices.
func newTargetsResult(added, removed, unknown []string) TargetsResult {
	if added == nil {
		added = []string{}
	}

	if removed == nil {
		removed = []string{}
	}

	if unknown == nil {
		unknown = []string{}
	}

	return TargetsResult{
		Added:               added,
		Removed:             removed,
		UnknownTargets:      unknown,
		Actions:             []SymlinkAction{},
		Conflicts:           []SymlinkConflict{},
		MissingStore:        []string{},
		MissingStoreSources: map[string]string{},
	}
}

// appendNewTargets adds normalized paths not already in m.Targets, sorts
// m.Targets, and returns the newly added paths.
func appendNewTargets(m *schema.Manifest, normalized []string) []string {
	existingSet := toStringSet(m.Targets)
	added := make([]string, 0)

	for _, t := range normalized {
		if _, ok := existingSet[t]; !ok {
			added = append(added, t)
			m.Targets = append(m.Targets, t)
		}
	}

	if len(added) > 0 {
		m.Targets = sortedUniqueStrings(m.Targets)
	}

	return added
}

// partitionConfiguredTargets splits normalized paths into those configured in
// configured and those absent.
func partitionConfiguredTargets(configured, normalized []string) ([]string, []string) {
	configuredSet := toStringSet(configured)

	var matched, unknown []string

	for _, t := range normalized {
		if _, ok := configuredSet[t]; ok {
			matched = append(matched, t)
		} else {
			unknown = append(unknown, t)
		}
	}

	return matched, unknown
}

// dropTargets returns configured with all targets in drop removed.
func dropTargets(configured, drop []string) []string {
	dropSet := toStringSet(drop)
	remaining := make([]string, 0, len(configured))

	for _, t := range configured {
		if _, ok := dropSet[t]; !ok {
			remaining = append(remaining, t)
		}
	}

	return slices.Clip(remaining)
}

// saveManifestIfLive writes ars.json unless DryRun is set.
func saveManifestIfLive(opts TargetsOptions, m *schema.Manifest) error {
	if opts.DryRun {
		return nil
	}

	manifestPath := filepath.Join(opts.ProjectRoot, ManifestFilename)
	if err := schema.SaveManifest(manifestPath, opts.HomeDir, m); err != nil {
		return fmt.Errorf("save manifest: %w", err)
	}

	return nil
}

// finalizeTargetMutation refreshes Git hygiene and updates projects.json.
func finalizeTargetMutation(
	ctx context.Context,
	opts TargetsOptions,
	m *schema.Manifest,
	cfg *schema.Config,
	active []string,
	res *TargetsResult,
) error {
	effectiveMode, _ := ResolveIgnoreMode(m, cfg)

	hygieneRes, err := RefreshGitHygiene(
		ctx,
		opts.ProjectRoot,
		m.Targets,
		active,
		effectiveMode,
		opts.DryRun,
	)
	if err != nil {
		return err
	}

	res.Actions = append(res.Actions, hygieneRes.Actions...)
	res.WorktreeWarning = hygieneRes.WorktreeWarning
	res.InGit = hygieneRes.InGit
	res.ExcludeSkippedNoGit = hygieneRes.ExcludeSkippedNoGit

	if !opts.DryRun {
		if err := RegisterProject(opts.HomeDir, opts.ProjectRoot, opts.Now); err != nil {
			return err
		}
	}

	return nil
}

// targetPreflightReq bundles the inputs for preflightTargetMutation.
type targetPreflightReq struct {
	opts           TargetsOptions
	checkTargets   []string
	finalTargets   []string
	manifest       *schema.Manifest
	cfg            *schema.Config
	active         []string
	willCreateDirs bool
}

// preflightTargetMutation validates target containment, ignore-file health, and
// projects.json readability before mutating symlinks or ars.json.
func preflightTargetMutation(ctx context.Context, req targetPreflightReq) error {
	if _, err := preflightTargets(req.opts.ProjectRoot, req.checkTargets, req.willCreateDirs); err != nil {
		return err
	}

	effectiveMode, _ := ResolveIgnoreMode(req.manifest, req.cfg)

	if _, err := RefreshGitHygiene(
		ctx,
		req.opts.ProjectRoot,
		req.finalTargets,
		req.active,
		effectiveMode,
		true,
	); err != nil {
		return err
	}

	if err := PreflightRegistry(req.opts.HomeDir); err != nil {
		return err
	}

	return nil
}
