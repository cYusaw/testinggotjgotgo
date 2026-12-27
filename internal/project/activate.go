// File activate.go implements project-level skill and profile activation
// (enable and disable), including manifest mutations, source synchronization,
// target symlink reconciliation, Git hygiene, registry updates, portability
// notes, and metadata token budget deltas.

package project

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

// ActivateOptions configures Enable and Disable operations.
type ActivateOptions struct {
	HomeDir           string
	ProjectRoot       string
	Skills            []string
	Profiles          []string
	DryRun            bool
	Now               time.Time
	PreflightSnapshot *ActivateSnapshot
}

// ActivateSnapshot holds preflight-loaded activation state along with file stat
// fingerprints so locked Enable/Disable execution can reuse the loaded files
// safely when nothing changed on disk.
type ActivateSnapshot struct {
	homeDir      string
	projectRoot  string
	state        *activateState
	fingerprints activateFingerprints
	consumed     bool
}

type fileFingerprint struct {
	info fs.FileInfo
}

type activateFingerprints struct {
	valid    bool
	manifest fileFingerprint
	config   fileFingerprint
	lockFile fileFingerprint
	storeDir fileFingerprint
}

// PortabilityNote records an enabled skill whose provenance has no remote
// source and therefore cannot be fetched by teammates via "ars sync --fetch".
type PortabilityNote struct {
	Skill string
	Kind  schema.SkillKind
}

// UnknownItem records a single unknown skill or profile argument along with
// fuzzy suggestions and a recovery hint.
type UnknownItem struct {
	Kind        string
	Name        string
	Suggestions []string
	Hint        string
}

// ActivateResult reports the full outcome of an Enable or Disable operation.
type ActivateResult struct {
	EnabledSkills       []string
	DisabledSkills      []string
	AttachedProfiles    []string
	DetachedProfiles    []string
	MutedFromAttached   []string
	UnknownItems        []UnknownItem
	Actions             []SymlinkAction
	Conflicts           []SymlinkConflict
	MissingStore        []string
	MissingStoreSources map[string]string
	PortabilityNotes    []PortabilityNote
	BeforeActive        []string
	AfterActive         []string
	Sources             map[string]schema.SourceEntry
	TokenBudget         *schema.TokenBudgetConfig
	WorktreeWarning     string
	InGit               bool
	ExcludeSkippedNoGit bool
}

// InvalidSkillNameError is returned when a skill argument fails naming
// validation.
type InvalidSkillNameError struct {
	Skill string
	Err   error
}

// Error implements the error interface.
func (e *InvalidSkillNameError) Error() string {
	return fmt.Sprintf("invalid skill name %q: %v", e.Skill, e.Err)
}

// Unwrap returns the underlying validation error.
func (e *InvalidSkillNameError) Unwrap() error {
	return e.Err
}

// InvalidProfileNameError is returned when a profile argument fails naming
// validation.
type InvalidProfileNameError struct {
	Profile string
	Err     error
}

// Error implements the error interface.
func (e *InvalidProfileNameError) Error() string {
	return fmt.Sprintf("invalid profile name %q: %v", e.Profile, e.Err)
}

// Unwrap returns the underlying validation error.
func (e *InvalidProfileNameError) Unwrap() error {
	return e.Err
}

// AllUnknownActivateError is returned when every requested skill and profile
// argument is unknown and zero items succeeded.
type AllUnknownActivateError struct {
	Items []UnknownItem
}

// Error implements the error interface.
func (e *AllUnknownActivateError) Error() string {
	if len(e.Items) == 1 {
		item := e.Items[0]

		return fmt.Sprintf("unknown %s %q", item.Kind, item.Name)
	}

	names := make([]string, 0, len(e.Items))
	for _, item := range e.Items {
		names = append(names, fmt.Sprintf("%q", item.Name))
	}

	return "unknown skills/profiles: " + strings.Join(names, ", ")
}

// ValidateActivateArgs validates skill and profile argument syntax without
// touching disk or acquiring locks.
func ValidateActivateArgs(skills, profiles []string) error {
	for _, s := range skills {
		if err := naming.ValidateSkillName(s); err != nil {
			return &InvalidSkillNameError{Skill: s, Err: err}
		}
	}

	for _, p := range profiles {
		if err := naming.ValidateProfileName(p); err != nil {
			return &InvalidProfileNameError{Profile: p, Err: err}
		}
	}

	return nil
}

// PreflightEnable validates arguments, manifest/config/lock readability, and
// checks for all-unknown inputs without creating homeDir or acquiring locks.
func PreflightEnable(opts ActivateOptions) error {
	_, err := PreflightEnableWithSnapshot(opts)

	return err
}

// PreflightEnableWithSnapshot validates arguments, manifest/config/lock
// readability, and checks for all-unknown inputs without creating homeDir or
// acquiring locks, returning a reusable snapshot for locked Enable execution.
func PreflightEnableWithSnapshot(opts ActivateOptions) (*ActivateSnapshot, error) {
	if err := ValidateActivateArgs(opts.Skills, opts.Profiles); err != nil {
		return nil, err
	}

	state, fps, err := loadActivateStateWithFingerprints(opts)
	if err != nil {
		return nil, err
	}

	validProfiles, unknownProfiles := partitionEnableProfiles(opts.Profiles, state.cfg)
	combinedProfiles := slices.Concat(state.manifest.Profiles, validProfiles)
	attachedSkills := profileSkillUnion(combinedProfiles, state.manifest, state.cfg)
	validSkills, unknownSkills := partitionEnableSkills(opts.Skills, state, attachedSkills)
	unknowns := slices.Concat(unknownProfiles, unknownSkills)

	allUnknown := len(validProfiles) == 0 && len(validSkills) == 0 && len(unknowns) > 0
	if allUnknown {
		return nil, &AllUnknownActivateError{Items: unknowns}
	}

	return &ActivateSnapshot{
		homeDir:      opts.HomeDir,
		projectRoot:  opts.ProjectRoot,
		state:        state,
		fingerprints: fps,
	}, nil
}

// PreflightDisable validates arguments, manifest/config/lock readability, and
// checks for all-unknown inputs without creating homeDir or acquiring locks.
func PreflightDisable(opts ActivateOptions) error {
	_, err := PreflightDisableWithSnapshot(opts)

	return err
}

// PreflightDisableWithSnapshot validates arguments, manifest/config/lock
// readability, and checks for all-unknown inputs without creating homeDir or
// acquiring locks, returning a reusable snapshot for locked Disable execution.
func PreflightDisableWithSnapshot(opts ActivateOptions) (*ActivateSnapshot, error) {
	if err := ValidateActivateArgs(opts.Skills, opts.Profiles); err != nil {
		return nil, err
	}

	state, fps, err := loadActivateStateWithFingerprints(opts)
	if err != nil {
		return nil, err
	}

	beforeRes := ResolveActive(state.manifest, state.cfg)
	validProfiles, unknownProfiles := partitionDisableProfiles(opts.Profiles, state.manifest, state.cfg)
	validSkills, unknownSkills := partitionDisableSkills(opts.Skills, state, beforeRes.Active)
	unknowns := slices.Concat(unknownProfiles, unknownSkills)

	allUnknown := len(validProfiles) == 0 && len(validSkills) == 0 && len(unknowns) > 0
	if allUnknown {
		return nil, &AllUnknownActivateError{Items: unknowns}
	}

	return &ActivateSnapshot{
		homeDir:      opts.HomeDir,
		projectRoot:  opts.ProjectRoot,
		state:        state,
		fingerprints: fps,
	}, nil
}

// Enable activates skills and/or attaches profiles in an initialized project,
// updates ars.json sources and profileSnapshots, links active skills into all
// configured targets, refreshes Git hygiene, and updates projects.json.
// Callers must hold the library lock when opts.DryRun is false.
func Enable(ctx context.Context, opts ActivateOptions) (ActivateResult, error) {
	if err := ValidateActivateArgs(opts.Skills, opts.Profiles); err != nil {
		return ActivateResult{}, err
	}

	state, err := loadOrReuseActivateState(opts)
	if err != nil {
		return ActivateResult{}, err
	}

	validProfiles, unknownProfiles := partitionEnableProfiles(opts.Profiles, state.cfg)
	combinedProfiles := slices.Concat(state.manifest.Profiles, validProfiles)
	attachedSkills := profileSkillUnion(combinedProfiles, state.manifest, state.cfg)
	validSkills, unknownSkills := partitionEnableSkills(opts.Skills, state, attachedSkills)
	unknowns := slices.Concat(unknownProfiles, unknownSkills)

	allUnknown := len(validProfiles) == 0 && len(validSkills) == 0 && len(unknowns) > 0
	if allUnknown {
		return ActivateResult{}, &AllUnknownActivateError{Items: unknowns}
	}

	beforeRes := ResolveActive(state.manifest, state.cfg)

	res := newActivateResult(unknowns)
	applyEnableMutations(state, activateMutationInput{
		validProfiles: validProfiles,
		validSkills:   validSkills,
	}, &res)

	afterRes := ResolveActive(state.manifest, state.cfg)
	if err := SyncManifestSources(state.manifest, afterRes.Active, state.lockFile); err != nil {
		return ActivateResult{}, err
	}

	res.BeforeActive = beforeRes.Active
	res.AfterActive = afterRes.Active
	res.Sources = cloneSourceEntries(state.manifest.Sources)
	res.TokenBudget = cloneTokenBudgetConfig(state.cfg)
	res.PortabilityNotes = collectPortabilityNotes(
		validSkills,
		validProfiles,
		state,
		afterRes.Active,
	)

	preflightRes, err := preflightActivateMutation(ctx, activatePreflightReq{
		opts:         opts,
		manifest:     state.manifest,
		cfg:          state.cfg,
		active:       afterRes.Active,
		probeSymlink: !opts.DryRun && len(afterRes.Active) > 0,
	})
	if err != nil {
		return ActivateResult{}, err
	}

	if err := applyEnableDiskOps(ctx, activateDiskReq{
		opts:      opts,
		state:     state,
		active:    afterRes.Active,
		preflight: preflightRes,
	}, &res); err != nil {
		return ActivateResult{}, err
	}

	return res, nil
}

// Disable deactivates skills and/or detaches profiles in an initialized
// project, updates ars.json sources and profileSnapshots, unlinks managed
// symlinks for deactivated skills without touching unmanaged entries or the
// library store, refreshes Git hygiene, and updates projects.json.
// Callers must hold the library lock when opts.DryRun is false.
func Disable(ctx context.Context, opts ActivateOptions) (ActivateResult, error) {
	if err := ValidateActivateArgs(opts.Skills, opts.Profiles); err != nil {
		return ActivateResult{}, err
	}

	state, err := loadOrReuseActivateState(opts)
	if err != nil {
		return ActivateResult{}, err
	}

	beforeRes := ResolveActive(state.manifest, state.cfg)
	validProfiles, unknownProfiles := partitionDisableProfiles(opts.Profiles, state.manifest, state.cfg)
	validSkills, unknownSkills := partitionDisableSkills(opts.Skills, state, beforeRes.Active)
	unknowns := slices.Concat(unknownProfiles, unknownSkills)

	allUnknown := len(validProfiles) == 0 && len(validSkills) == 0 && len(unknowns) > 0
	if allUnknown {
		return ActivateResult{}, &AllUnknownActivateError{Items: unknowns}
	}

	res := newActivateResult(unknowns)
	applyDisableMutations(state, activateMutationInput{
		validProfiles: validProfiles,
		validSkills:   validSkills,
	}, &res)

	afterRes := ResolveActive(state.manifest, state.cfg)
	if err := SyncManifestSources(state.manifest, afterRes.Active, state.lockFile); err != nil {
		return ActivateResult{}, err
	}

	res.BeforeActive = beforeRes.Active
	res.AfterActive = afterRes.Active
	res.Sources = cloneSourceEntries(state.manifest.Sources)
	res.TokenBudget = cloneTokenBudgetConfig(state.cfg)

	preflightRes, err := preflightActivateMutation(ctx, activatePreflightReq{
		opts:         opts,
		manifest:     state.manifest,
		cfg:          state.cfg,
		active:       afterRes.Active,
		probeSymlink: false,
	})
	if err != nil {
		return ActivateResult{}, err
	}

	if err := persistActivateManifest(opts, state.manifest); err != nil {
		return ActivateResult{}, err
	}

	toUnlink := deactivatedSkills(beforeRes.Active, afterRes.Active, validSkills)

	unlinkActions, err := UnlinkSkillsFromTargets(UnlinkOptions{
		ProjectRoot: opts.ProjectRoot,
		HomeDir:     opts.HomeDir,
		Targets:     state.manifest.Targets,
		Skills:      toUnlink,
		DryRun:      opts.DryRun,
	})
	if err != nil {
		return ActivateResult{}, err
	}

	res.Actions = append(res.Actions, unlinkActions...)

	if err := finalizeActivateMutation(ctx, activateDiskReq{
		opts:      opts,
		state:     state,
		active:    afterRes.Active,
		preflight: preflightRes,
	}, &res); err != nil {
		return ActivateResult{}, err
	}

	return res, nil
}

// ListStoreSkills returns the sorted names of valid skill entries currently
// present in <homeDir>/store (including linked symlinks).
func ListStoreSkills(homeDir string) ([]string, error) {
	storeDir := filepath.Join(homeDir, StoreDirName)

	entries, err := os.ReadDir(storeDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []string{}, nil
		}

		return nil, fmt.Errorf("read store directory: %w", err)
	}

	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if naming.ValidateSkillName(e.Name()) == nil {
			out = append(out, e.Name())
		}
	}

	slices.Sort(out)

	return out, nil
}

// activateState holds the loaded manifest, config, lockfile, and store index
// for a single Enable or Disable invocation.
type activateState struct {
	manifest    *schema.Manifest
	cfg         *schema.Config
	lockFile    *schema.LockFile
	storeSkills map[string]struct{}
}

// activateMutationInput bundles validated profile and skill lists for manifest
// mutation helpers.
type activateMutationInput struct {
	validProfiles []string
	validSkills   []string
}

// activateDiskReq bundles inputs for disk-side activation finalization helpers.
type activateDiskReq struct {
	opts      ActivateOptions
	state     *activateState
	active    []string
	preflight activatePreflightResult
}

// activatePreflightResult carries validated preflight state into disk-side
// activation helpers so symlink probing and git hygiene planning run once.
type activatePreflightResult struct {
	hygienePlan   hygienePlan
	hygieneDryRun HygieneResult
	symlinkProbed bool
}

// loadOrReuseActivateState returns the preflight-loaded state when
// opts.PreflightSnapshot is present, unconsumed, matches opts paths, and all
// file stat fingerprints still match on disk; otherwise it reloads fresh state.
func loadOrReuseActivateState(opts ActivateOptions) (*activateState, error) {
	snap := opts.PreflightSnapshot
	if snap != nil &&
		!snap.consumed &&
		snap.state != nil &&
		snap.fingerprints.valid &&
		snap.homeDir == opts.HomeDir &&
		snap.projectRoot == opts.ProjectRoot {
		current := captureActivateFingerprints(opts)
		if current.valid && fingerprintsEqual(snap.fingerprints, current) {
			snap.consumed = true

			return snap.state, nil
		}
	}

	return loadActivateState(opts)
}

// loadActivateStateWithFingerprints captures file stat fingerprints before
// reading state so concurrent writes during preflight invalidate the snapshot.
func loadActivateStateWithFingerprints(opts ActivateOptions) (*activateState, activateFingerprints, error) {
	fps := captureActivateFingerprints(opts)

	state, err := loadActivateState(opts)
	if err != nil {
		return nil, activateFingerprints{}, err
	}

	return state, fps, nil
}

// captureActivateFingerprints stats ars.json, config.json, lock.json, and the
// store directory. Missing files are represented with a nil FileInfo; any other
// stat error marks the fingerprint set invalid so locked execution reloads.
func captureActivateFingerprints(opts ActivateOptions) activateFingerprints {
	manifestFP, ok := statFingerprint(filepath.Join(opts.ProjectRoot, ManifestFilename))
	if !ok {
		return activateFingerprints{}
	}

	configFP, ok := statFingerprint(filepath.Join(opts.HomeDir, schema.ConfigFilename))
	if !ok {
		return activateFingerprints{}
	}

	lockFP, ok := statFingerprint(filepath.Join(opts.HomeDir, schema.LockFilename))
	if !ok {
		return activateFingerprints{}
	}

	storeFP, ok := statFingerprint(filepath.Join(opts.HomeDir, StoreDirName))
	if !ok {
		return activateFingerprints{}
	}

	return activateFingerprints{
		valid:    true,
		manifest: manifestFP,
		config:   configFP,
		lockFile: lockFP,
		storeDir: storeFP,
	}
}

// statFingerprint stats path and returns (fp, true) for an existing file or
// fs.ErrNotExist. Any unexpected stat error returns (zero, false).
func statFingerprint(path string) (fileFingerprint, bool) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fileFingerprint{}, true
		}

		return fileFingerprint{}, false
	}

	return fileFingerprint{info: info}, true
}

// fingerprintsEqual reports whether every tracked file/directory matches.
func fingerprintsEqual(a, b activateFingerprints) bool {
	return fileFingerprintEqual(a.manifest, b.manifest) &&
		fileFingerprintEqual(a.config, b.config) &&
		fileFingerprintEqual(a.lockFile, b.lockFile) &&
		fileFingerprintEqual(a.storeDir, b.storeDir)
}

// fileFingerprintEqual checks existence, OS file identity (catching atomic
// rename replacements), size, modification time, and file mode.
func fileFingerprintEqual(a, b fileFingerprint) bool {
	if a.info == nil || b.info == nil {
		return a.info == nil && b.info == nil
	}

	return os.SameFile(a.info, b.info) &&
		a.info.Size() == b.info.Size() &&
		a.info.ModTime().Equal(b.info.ModTime()) &&
		a.info.Mode() == b.info.Mode()
}

// loadActivateState loads ars.json, config.json, lock.json, and store skill names.
func loadActivateState(opts ActivateOptions) (*activateState, error) {
	manifestPath := filepath.Join(opts.ProjectRoot, ManifestFilename)

	m, err := schema.LoadManifest(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("load manifest: %w", err)
	}

	cfg, err := schema.LoadConfig(filepath.Join(opts.HomeDir, schema.ConfigFilename))
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	lockFile, err := schema.LoadLockFile(filepath.Join(opts.HomeDir, schema.LockFilename))
	if err != nil {
		return nil, fmt.Errorf("load lockfile: %w", err)
	}

	storeNames, err := ListStoreSkills(opts.HomeDir)
	if err != nil {
		return nil, err
	}

	return &activateState{
		manifest:    m,
		cfg:         cfg,
		lockFile:    lockFile,
		storeSkills: toStringSet(storeNames),
	}, nil
}

// newActivateResult initializes an ActivateResult with non-nil slices and maps.
func newActivateResult(unknowns []UnknownItem) ActivateResult {
	if unknowns == nil {
		unknowns = []UnknownItem{}
	}

	return ActivateResult{
		EnabledSkills:       []string{},
		DisabledSkills:      []string{},
		AttachedProfiles:    []string{},
		DetachedProfiles:    []string{},
		MutedFromAttached:   []string{},
		UnknownItems:        unknowns,
		Actions:             []SymlinkAction{},
		Conflicts:           []SymlinkConflict{},
		MissingStore:        []string{},
		MissingStoreSources: map[string]string{},
		PortabilityNotes:    []PortabilityNote{},
		BeforeActive:        []string{},
		AfterActive:         []string{},
	}
}

// partitionEnableProfiles splits requested profile names into those defined in
// cfg.Profiles and those unknown.
func partitionEnableProfiles(requested []string, cfg *schema.Config) ([]string, []UnknownItem) {
	valid := make([]string, 0, len(requested))
	unknown := make([]UnknownItem, 0)
	candidates := profileNamesFromConfig(cfg)

	for _, p := range sortedUniqueStrings(requested) {
		if cfg != nil && cfg.Profiles != nil {
			if _, ok := cfg.Profiles[p]; ok {
				valid = append(valid, p)

				continue
			}
		}

		unknown = append(unknown, UnknownItem{
			Kind:        "profile",
			Name:        p,
			Suggestions: naming.Suggest(p, candidates, 3),
			Hint:        "Run 'ars profile list'",
		})
	}

	return valid, unknown
}

// partitionEnableSkills splits requested skill names into known skills and
// unknown skills (with fuzzy suggestions).
func partitionEnableSkills(
	requested []string,
	state *activateState,
	attachedSkills map[string]struct{},
) ([]string, []UnknownItem) {
	valid := make([]string, 0, len(requested))
	unknown := make([]UnknownItem, 0)
	knownSet := collectKnownSkills(state, attachedSkills)
	candidates := slices.Sorted(maps.Keys(knownSet))

	for _, s := range sortedUniqueStrings(requested) {
		if _, ok := knownSet[s]; ok {
			valid = append(valid, s)

			continue
		}

		unknown = append(unknown, UnknownItem{
			Kind:        "skill",
			Name:        s,
			Suggestions: naming.Suggest(s, candidates, 3),
			Hint:        "Run 'ars add <source>'",
		})
	}

	return valid, unknown
}

// partitionDisableProfiles splits requested profile names into known profiles
// (attached, snapshotted, or defined in config) and unknown profiles.
func partitionDisableProfiles(requested []string, m *schema.Manifest, cfg *schema.Config) ([]string, []UnknownItem) {
	valid := make([]string, 0, len(requested))
	unknown := make([]UnknownItem, 0)

	knownSet := toStringSet(m.Profiles)
	for p := range m.ProfileSnapshots {
		knownSet[p] = struct{}{}
	}

	if cfg != nil {
		for p := range cfg.Profiles {
			knownSet[p] = struct{}{}
		}
	}

	candidates := slices.Sorted(maps.Keys(knownSet))

	for _, p := range sortedUniqueStrings(requested) {
		if _, ok := knownSet[p]; ok {
			valid = append(valid, p)

			continue
		}

		unknown = append(unknown, UnknownItem{
			Kind:        "profile",
			Name:        p,
			Suggestions: naming.Suggest(p, candidates, 3),
			Hint:        "Run 'ars profile list'",
		})
	}

	return valid, unknown
}

// partitionDisableSkills splits requested skill names into known skills and
// unknown skills for disable.
func partitionDisableSkills(
	requested []string,
	state *activateState,
	beforeActive []string,
) ([]string, []UnknownItem) {
	valid := make([]string, 0, len(requested))
	unknown := make([]UnknownItem, 0)
	knownSet := collectKnownSkills(state, toStringSet(beforeActive))
	candidates := slices.Sorted(maps.Keys(knownSet))

	for _, s := range sortedUniqueStrings(requested) {
		if _, ok := knownSet[s]; ok {
			valid = append(valid, s)

			continue
		}

		unknown = append(unknown, UnknownItem{
			Kind:        "skill",
			Name:        s,
			Suggestions: naming.Suggest(s, candidates, 3),
			Hint:        "Run 'ars add <source>'",
		})
	}

	return valid, unknown
}

// collectKnownSkills builds the union of store skills, lockfile skills,
// manifest enabled/disabled skills, and extra contextual skills.
func collectKnownSkills(state *activateState, extra map[string]struct{}) map[string]struct{} {
	known := maps.Clone(state.storeSkills)
	if known == nil {
		known = make(map[string]struct{})
	}

	if state.lockFile != nil {
		for s := range state.lockFile.Skills {
			known[s] = struct{}{}
		}
	}

	for _, s := range state.manifest.Enabled {
		known[s] = struct{}{}
	}

	for _, s := range state.manifest.Disabled {
		known[s] = struct{}{}
	}

	for s := range extra {
		known[s] = struct{}{}
	}

	return known
}

// profileSkillUnion computes the set of skills provided by the given profiles
// using local config first and manifest profileSnapshots as fallback.
func profileSkillUnion(profiles []string, m *schema.Manifest, cfg *schema.Config) map[string]struct{} {
	out := make(map[string]struct{})

	for _, p := range profiles {
		skills, found, _ := resolveProfileForProject(p, m, cfg)
		if !found {
			continue
		}

		for _, s := range skills {
			out[s] = struct{}{}
		}
	}

	return out
}

// applyEnableMutations mutates state.manifest for valid profiles and skills
// according to clean-unmute rules and records attached/enabled/muted items.
func applyEnableMutations(
	state *activateState,
	input activateMutationInput,
	res *ActivateResult,
) {
	m := state.manifest
	cfg := state.cfg

	if m.ProfileSnapshots == nil {
		m.ProfileSnapshots = make(map[string][]string)
	}

	disabledSet := toStringSet(m.Disabled)
	mutedSet := make(map[string]struct{})

	for _, p := range input.validProfiles {
		if !slices.Contains(m.Profiles, p) {
			m.Profiles = append(m.Profiles, p)
			res.AttachedProfiles = append(res.AttachedProfiles, p)
			res.Actions = append(res.Actions, SymlinkAction{
				Kind:   "attach-profile",
				Target: p,
				Detail: "attached profile " + p,
			})
			m.ProfileSnapshots[p] = sortedUniqueStrings(cfg.Profiles[p])
		} else if _, hasSnapshot := m.ProfileSnapshots[p]; !hasSnapshot {
			m.ProfileSnapshots[p] = sortedUniqueStrings(cfg.Profiles[p])
		}

		for _, s := range m.ProfileSnapshots[p] {
			if _, isMuted := disabledSet[s]; isMuted {
				mutedSet[s] = struct{}{}
			}
		}
	}

	profileSkills := profileSkillUnion(m.Profiles, m, cfg)
	validSkillSet := toStringSet(input.validSkills)

	// Explicitly enabled skills override any persisting mute from an attached profile.
	for s := range validSkillSet {
		delete(mutedSet, s)
	}

	if len(mutedSet) > 0 {
		res.MutedFromAttached = slices.Sorted(maps.Keys(mutedSet))
	}

	for _, s := range input.validSkills {
		delete(disabledSet, s)

		_, fromProfile := profileSkills[s]
		if !fromProfile && !slices.Contains(m.Enabled, s) {
			m.Enabled = append(m.Enabled, s)
		}

		res.EnabledSkills = append(res.EnabledSkills, s)
	}

	m.Profiles = sortedUniqueStrings(m.Profiles)
	m.Enabled = sortedUniqueStrings(m.Enabled)
	m.Disabled = slices.Sorted(maps.Keys(disabledSet))

	if m.Disabled == nil {
		m.Disabled = []string{}
	}
}

// applyDisableMutations mutates state.manifest for valid profiles and skills,
// pruning orphaned disabled entries only when a profile is detached and
// preserving explicit enabled entries.
func applyDisableMutations(
	state *activateState,
	input activateMutationInput,
	res *ActivateResult,
) {
	m := state.manifest
	cfg := state.cfg

	detachSet := toStringSet(input.validProfiles)
	remainingProfiles := make([]string, 0, len(m.Profiles))

	for _, p := range m.Profiles {
		if _, drop := detachSet[p]; drop {
			res.DetachedProfiles = append(res.DetachedProfiles, p)
			res.Actions = append(res.Actions, SymlinkAction{
				Kind:   "detach-profile",
				Target: p,
				Detail: "detached profile " + p,
			})

			delete(m.ProfileSnapshots, p)

			continue
		}

		remainingProfiles = append(remainingProfiles, p)
	}

	m.Profiles = sortedUniqueStrings(remainingProfiles)
	remainingProfileSkills := profileSkillUnion(m.Profiles, m, cfg)

	disabledSet := toStringSet(m.Disabled)
	if len(res.DetachedProfiles) > 0 {
		// Prune disabled entries no longer provided by any remaining attached profile.
		pruned := make(map[string]struct{}, len(disabledSet))

		for s := range disabledSet {
			if _, stillProvided := remainingProfileSkills[s]; stillProvided {
				pruned[s] = struct{}{}
			}
		}

		disabledSet = pruned
	}

	enabledSet := toStringSet(m.Enabled)
	for _, s := range input.validSkills {
		delete(enabledSet, s)

		if _, fromProfile := remainingProfileSkills[s]; fromProfile {
			disabledSet[s] = struct{}{}
		}

		res.DisabledSkills = append(res.DisabledSkills, s)
	}

	m.Enabled = slices.Sorted(maps.Keys(enabledSet))
	if m.Enabled == nil {
		m.Enabled = []string{}
	}

	m.Disabled = slices.Sorted(maps.Keys(disabledSet))
	if m.Disabled == nil {
		m.Disabled = []string{}
	}
}

// deactivatedSkills computes the sorted list of skills that left the active set
// or were explicitly requested for disable and are no longer active.
func deactivatedSkills(beforeActive, afterActive, validSkills []string) []string {
	afterSet := toStringSet(afterActive)
	unlinkSet := make(map[string]struct{})

	for _, s := range beforeActive {
		if _, stillActive := afterSet[s]; !stillActive {
			unlinkSet[s] = struct{}{}
		}
	}

	for _, s := range validSkills {
		if _, stillActive := afterSet[s]; !stillActive {
			unlinkSet[s] = struct{}{}
		}
	}

	if len(unlinkSet) == 0 {
		return []string{}
	}

	return slices.Sorted(maps.Keys(unlinkSet))
}

// collectPortabilityNotes finds enabled skills with non-remote provenance
// (local, linked, authored) that cannot be fetched by teammates.
func collectPortabilityNotes(
	validSkills, validProfiles []string,
	state *activateState,
	afterActive []string,
) []PortabilityNote {
	if state.lockFile == nil || len(state.lockFile.Skills) == 0 {
		return []PortabilityNote{}
	}

	activeSet := toStringSet(afterActive)
	candidates := toStringSet(validSkills)

	for _, p := range validProfiles {
		for _, s := range state.cfg.Profiles[p] {
			candidates[s] = struct{}{}
		}
	}

	notes := make([]PortabilityNote, 0)

	for _, s := range slices.Sorted(maps.Keys(candidates)) {
		if _, isActive := activeSet[s]; !isActive {
			continue
		}

		entry, ok := state.lockFile.Skills[s]
		if !ok {
			continue
		}

		if isNonPortableKind(entry.Kind) {
			notes = append(notes, PortabilityNote{
				Skill: s,
				Kind:  entry.Kind,
			})
		}
	}

	return notes
}

// isNonPortableKind reports whether kind has no remote source for sync --fetch.
func isNonPortableKind(kind schema.SkillKind) bool {
	return kind == schema.KindLocal || kind == schema.KindLinked || kind == schema.KindAuthored
}

// cloneSourceEntries returns a shallow copy of sources so callers may inspect
// manifest provenance without aliasing internal maps.
func cloneSourceEntries(sources map[string]schema.SourceEntry) map[string]schema.SourceEntry {
	if len(sources) == 0 {
		return nil
	}

	out := make(map[string]schema.SourceEntry, len(sources))
	maps.Copy(out, sources)

	return out
}

// cloneTokenBudgetConfig returns a detached copy of cfg.TokenBudget so callers
// cannot alias internal config state.
func cloneTokenBudgetConfig(cfg *schema.Config) *schema.TokenBudgetConfig {
	if cfg == nil || cfg.TokenBudget == nil {
		return nil
	}

	if cfg.TokenBudget.MaxMetadataTokens == nil {
		return &schema.TokenBudgetConfig{}
	}

	maxTokens := *cfg.TokenBudget.MaxMetadataTokens

	return &schema.TokenBudgetConfig{MaxMetadataTokens: &maxTokens}
}

// activatePreflightReq bundles inputs for preflightActivateMutation.
type activatePreflightReq struct {
	opts         ActivateOptions
	manifest     *schema.Manifest
	cfg          *schema.Config
	active       []string
	probeSymlink bool
}

// preflightActivateMutation validates target containment, symlink capability,
// manifest writability, ignore-file health, and registry readability before
// mutating disk.
func preflightActivateMutation(ctx context.Context, req activatePreflightReq) (activatePreflightResult, error) {
	if !req.opts.DryRun {
		manifestPath := filepath.Join(req.opts.ProjectRoot, ManifestFilename)
		if err := schema.CheckManifestWritable(manifestPath); err != nil {
			return activatePreflightResult{}, fmt.Errorf("preflight manifest: %w", err)
		}
	}

	symlinkProbed, err := preflightTargets(req.opts.ProjectRoot, req.manifest.Targets, req.probeSymlink)
	if err != nil {
		return activatePreflightResult{}, err
	}

	effectiveMode, _ := ResolveIgnoreMode(req.manifest, req.cfg)

	plan, err := buildHygienePlanFn(
		ctx,
		req.opts.ProjectRoot,
		req.manifest.Targets,
		req.active,
		effectiveMode,
	)
	if err != nil {
		return activatePreflightResult{}, err
	}

	hygieneDryRun, err := validateHygienePlan(plan)
	if err != nil {
		return activatePreflightResult{}, err
	}

	if err := PreflightRegistry(req.opts.HomeDir); err != nil {
		return activatePreflightResult{}, err
	}

	return activatePreflightResult{
		hygienePlan:   plan,
		hygieneDryRun: hygieneDryRun,
		symlinkProbed: symlinkProbed,
	}, nil
}

// persistActivateManifest writes ars.json unless DryRun is active.
func persistActivateManifest(opts ActivateOptions, m *schema.Manifest) error {
	if opts.DryRun {
		return nil
	}

	manifestPath := filepath.Join(opts.ProjectRoot, ManifestFilename)
	if err := schema.SaveManifest(manifestPath, opts.HomeDir, m); err != nil {
		return fmt.Errorf("save manifest: %w", err)
	}

	return nil
}

// applyEnableDiskOps persists ars.json, links active skills into targets,
// refreshes Git hygiene, and updates projects.json.
func applyEnableDiskOps(
	ctx context.Context,
	req activateDiskReq,
	res *ActivateResult,
) error {
	if err := persistActivateManifest(req.opts, req.state.manifest); err != nil {
		return err
	}

	linkRes, err := linkSkillsToTargets(
		req.opts.ProjectRoot,
		req.opts.HomeDir,
		req.state.manifest.Targets,
		req.active,
		req.opts.DryRun,
		req.preflight.symlinkProbed,
	)
	if err != nil {
		return err
	}

	res.Actions = append(res.Actions, linkRes.Actions...)
	res.Conflicts = linkRes.Conflicts
	res.MissingStore = linkRes.MissingStore

	for _, skill := range linkRes.MissingStore {
		if entry, ok := req.state.manifest.Sources[skill]; ok && entry.Source != "" {
			res.MissingStoreSources[skill] = entry.Source
		}
	}

	return finalizeActivateMutation(ctx, req, res)
}

// finalizeActivateMutation refreshes Git hygiene and updates projects.json.
func finalizeActivateMutation(
	_ context.Context,
	req activateDiskReq,
	res *ActivateResult,
) error {
	var (
		hygiene HygieneResult
		err     error
	)

	if req.opts.DryRun {
		hygiene = req.preflight.hygieneDryRun
	} else {
		hygiene, err = applyHygienePlan(req.preflight.hygienePlan, false)
		if err != nil {
			return err
		}
	}

	applyHygieneToActivateResult(hygiene, res)

	if req.opts.DryRun {
		return nil
	}

	return RegisterProject(req.opts.HomeDir, req.opts.ProjectRoot, req.opts.Now)
}

// applyHygieneToActivateResult copies Git hygiene outputs onto res.
func applyHygieneToActivateResult(hygiene HygieneResult, res *ActivateResult) {
	res.Actions = append(res.Actions, hygiene.Actions...)
	res.WorktreeWarning = hygiene.WorktreeWarning
	res.InGit = hygiene.InGit
	res.ExcludeSkippedNoGit = hygiene.ExcludeSkippedNoGit
}

// profileNamesFromConfig returns the sorted profile names defined in cfg.
func profileNamesFromConfig(cfg *schema.Config) []string {
	if cfg == nil || len(cfg.Profiles) == 0 {
		return []string{}
	}

	return slices.Sorted(maps.Keys(cfg.Profiles))
}

// ImportedProjectResult holds the project-side updates applied after importing
// and moving local skills into the library store.
type ImportedProjectResult struct {
	SymlinkActions      []SymlinkAction
	Conflicts           []SymlinkConflict
	WorktreeWarning     string
	ExcludeSkippedNoGit bool
}

// ActivateImportedSkills activates imported skills in manifest (unmuting
// profile-provided skills rather than redundantly adding them to enabled),
// syncs manifest sources, persists ars.json, creates target symlinks, refreshes
// Git hygiene, and registers the project.
func ActivateImportedSkills(
	ctx context.Context,
	projectRoot, manifestPath, homeDir string,
	manifest *schema.Manifest,
	cfg *schema.Config,
	lf *schema.LockFile,
	skills []string,
	now time.Time,
) (ImportedProjectResult, error) {
	activateSkillsInManifest(manifest, cfg, skills)

	resolved := ResolveActive(manifest, cfg)
	if err := SyncManifestSources(manifest, resolved.Active, lf); err != nil {
		return ImportedProjectResult{}, err
	}

	if err := schema.SaveManifest(manifestPath, homeDir, manifest); err != nil {
		return ImportedProjectResult{}, fmt.Errorf("save manifest: %w", err)
	}

	linkRes, err := LinkSkillsToTargets(
		projectRoot,
		homeDir,
		manifest.Targets,
		resolved.Active,
		false,
	)
	if err != nil {
		return ImportedProjectResult{}, err
	}

	effectiveMode, _ := ResolveIgnoreMode(manifest, cfg)

	hygieneRes, err := RefreshGitHygiene(
		ctx,
		projectRoot,
		manifest.Targets,
		resolved.Active,
		effectiveMode,
		false,
	)
	if err != nil {
		return ImportedProjectResult{}, err
	}

	if err := RegisterProject(homeDir, projectRoot, now); err != nil {
		return ImportedProjectResult{}, err
	}

	actions := make([]SymlinkAction, 0, len(linkRes.Actions)+len(hygieneRes.Actions))
	actions = append(actions, linkRes.Actions...)
	actions = append(actions, hygieneRes.Actions...)

	return ImportedProjectResult{
		SymlinkActions:      actions,
		Conflicts:           linkRes.Conflicts,
		WorktreeWarning:     hygieneRes.WorktreeWarning,
		ExcludeSkippedNoGit: hygieneRes.ExcludeSkippedNoGit,
	}, nil
}

// activateSkillsInManifest activates skills in m, unmuting profile-provided
// skills instead of redundantly adding them to enabled.
func activateSkillsInManifest(m *schema.Manifest, cfg *schema.Config, skills []string) {
	prov := SkillProfileProvenance(m, cfg)

	for _, name := range skills {
		if idx := slices.Index(m.Disabled, name); idx >= 0 {
			m.Disabled = slices.Delete(m.Disabled, idx, idx+1)
		}

		if len(prov[name]) > 0 {
			continue
		}

		if !slices.Contains(m.Enabled, name) {
			m.Enabled = append(m.Enabled, name)
		}
	}

	slices.Sort(m.Enabled)
	slices.Sort(m.Disabled)
}
