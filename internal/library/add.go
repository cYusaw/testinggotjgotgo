// File add.go implements skill installation from local directories and remote
// Git repositories with multi-skill discovery, collision handling, remote
// safety review, stage-then-lock store swaps, and optional project enablement.

package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

const (
	addStatusInstalled  = "installed"
	addStatusUpdated    = "updated"
	addStatusNoop       = "noop"
	addStatusRefUpdated = "ref-updated"
	actionKindInstall   = "install"
)

// SelectedCandidate pairs a discovered skill with an optional store-name
// override chosen interactively (for example via inline conflict rename).
type SelectedCandidate struct {
	Candidate  DiscoveredSkill
	ChosenName string
}

// ReviewedSkill summarizes one remote skill in a single-batch safety review.
type ReviewedSkill struct {
	StoreName       string
	OriginalName    string
	Description     string
	FileCount       int
	TotalBytes      int64
	ExecutableFiles []string
}

// RemoteReviewSummary aggregates all remote skills about to be installed so
// callers can present one combined confirmation prompt.
type RemoteReviewSummary struct {
	SourceURL string
	Ref       string
	Commit    string
	Skills    []ReviewedSkill
}

// AddOptions configures installing one or more skills into the library store.
type AddOptions struct {
	HomeDir          string
	RawSource        string
	NameOverride     string
	Ref              string
	Subpath          string
	Cwd              string
	ProjectRoot      string
	Skills           []string
	All              bool
	Enable           bool
	Force            bool
	Yes              bool
	DryRun           bool
	Now              func() time.Time
	ProjectRefs      ProjectRefs
	SelectCandidates func(candidates []DiscoveredSkill, existingNames map[string]struct{}) ([]SelectedCandidate, error)
	ReviewRemote     func(review RemoteReviewSummary) error
	BeforeLockHook   func() error
}

// AddSkillResult reports the outcome for a single selected skill during Add.
type AddSkillResult struct {
	Skill            string
	OriginalName     string
	StorePath        string
	Kind             schema.SkillKind
	Status           string
	BackupTimestamp  string
	AffectedProjects []string
	Source           string
	Subpath          string
	Ref              string
	Commit           string
	Pinned           bool
	SourcePath       string
	ContentHash      string
}

// AddResult summarizes a completed or dry-run Add operation.
type AddResult struct {
	DryRun             bool
	SourceKind         gitx.SourceKind
	SourceURL          string
	Ref                string
	Commit             string
	Pinned             bool
	Notes              []string
	Skills             []AddSkillResult
	Enabled            bool
	EnableResult       *project.ActivateResult
	OutsideProjectHint string
	InsideProjectHint  string
	Actions            []Action
	Warnings           []string
}

// plannedAddItem holds the validated, pre-lock installation plan for one skill.
type plannedAddItem struct {
	candidate    DiscoveredSkill
	storeName    string
	originalName string
	contentHash  string
	preSnap      StoreSnapshot
	status       string
	overwrite    bool
	refUpdate    bool
	stagedDir    *StageDir
}

// resolvedAddSource holds the fetched or local discovery root plus cleanup.
type resolvedAddSource struct {
	parsed         gitx.ParsedSource
	discoveryRoot  string
	resolvedRef    string
	resolvedCommit string
	cleanup        func()
}

// Add installs one or more skills from a local directory or remote Git source
// into <homeDir>/store, recording metadata in lock.json and optionally
// enabling them in opts.ProjectRoot.
func Add(ctx context.Context, opts AddOptions) (AddResult, error) {
	parsed, selectors, cfg, lf, err := preflightAdd(ctx, opts)
	if err != nil {
		return AddResult{}, err
	}

	src, err := prepareAddSource(ctx, opts, parsed)
	if err != nil {
		return AddResult{}, err
	}

	defer src.cleanup()

	sourceInfo := buildDiscoverSourceInfo(opts.HomeDir, src)

	candidates, err := DiscoverSkills(src.discoveryRoot, sourceInfo, lf)
	if err != nil {
		return AddResult{}, err
	}

	if len(candidates) == 0 {
		return AddResult{}, &NoSkillsFoundError{Source: opts.RawSource}
	}

	selected, err := chooseAddCandidates(opts, selectors, candidates, lf)
	if err != nil {
		return AddResult{}, err
	}

	plans, err := buildAddPlans(opts, src, sourceInfo, selected, lf)
	if err != nil {
		return AddResult{}, err
	}

	if err := runRemoteReviewIfNeeded(opts, src, plans); err != nil {
		return AddResult{}, err
	}

	if opts.DryRun {
		return buildAddDryRun(ctx, opts, src, plans, cfg)
	}

	return executeAdd(ctx, opts, src, plans)
}

// preflightAdd validates basic options, parses source and selectors, and loads
// preflight config/registry/lock state before fetching or staging.
func preflightAdd(
	ctx context.Context,
	opts AddOptions,
) (gitx.ParsedSource, []string, *schema.Config, *schema.LockFile, error) {
	if err := ctx.Err(); err != nil {
		return gitx.ParsedSource{}, nil, nil, nil, err
	}

	if opts.HomeDir == "" {
		return gitx.ParsedSource{}, nil, nil, nil, errors.New("library home directory must not be empty")
	}

	if len(opts.Skills) > 0 && opts.All {
		return gitx.ParsedSource{}, nil, nil, nil, &SelectorFlagConflictError{}
	}

	parsed, selectors, err := parseAddSourceAndSelectors(opts)
	if err != nil {
		return gitx.ParsedSource{}, nil, nil, nil, err
	}

	cfg, err := preflightLibraryConfig(opts.HomeDir)
	if err != nil {
		return gitx.ParsedSource{}, nil, nil, nil, err
	}

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return gitx.ParsedSource{}, nil, nil, nil, fmt.Errorf("load lock.json: %w", err)
	}

	return parsed, selectors, cfg, lf, nil
}

// parseAddSourceAndSelectors parses opts.RawSource and validates selector
// compatibility (such as 3-segment skills.sh URLs vs --skill/--all).
func parseAddSourceAndSelectors(opts AddOptions) (gitx.ParsedSource, []string, error) {
	parsed, err := gitx.ParseSource(opts.RawSource, opts.Ref, opts.Subpath, opts.Cwd)
	if err != nil {
		return gitx.ParsedSource{}, nil, err
	}

	if parsed.SkillSelector != "" {
		if len(opts.Skills) > 0 || opts.All {
			return gitx.ParsedSource{}, nil, &gitx.SourceError{
				Message: "skills.sh skill URL cannot be combined with --skill or --all",
				Hint:    "pass the repository URL without a skill segment to use --skill or --all",
			}
		}

		return parsed, []string{parsed.SkillSelector}, nil
	}

	return parsed, opts.Skills, nil
}

// prepareAddSource resolves a local directory or fetches a remote Git source
// into a temporary staging directory (outside ~/.ars when DryRun is true).
func prepareAddSource(ctx context.Context, opts AddOptions, parsed gitx.ParsedSource) (resolvedAddSource, error) {
	if parsed.Kind == gitx.SourceKindLocal {
		return prepareLocalAddSource(opts.HomeDir, parsed)
	}

	return prepareGitAddSource(ctx, opts, parsed)
}

// prepareLocalAddSource validates and canonicalizes a local source directory.
func prepareLocalAddSource(homeDir string, parsed gitx.ParsedSource) (resolvedAddSource, error) {
	info, err := os.Stat(parsed.LocalPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return resolvedAddSource{}, &gitx.SourceError{
				Message: fmt.Sprintf("local path %q does not exist", parsed.LocalPath),
			}
		}

		return resolvedAddSource{}, fmt.Errorf("stat local source %q: %w", parsed.LocalPath, err)
	}

	if !info.IsDir() {
		return resolvedAddSource{}, &gitx.SourceError{
			Message: fmt.Sprintf("local source %q is not a directory", parsed.LocalPath),
			Hint:    "pass a directory containing SKILL.md or nested skill directories",
		}
	}

	canonical, err := schema.CanonicalRoot(parsed.LocalPath)
	if err != nil {
		return resolvedAddSource{}, fmt.Errorf("canonicalize local source %q: %w", parsed.LocalPath, err)
	}

	canonicalStore, err := schema.CanonicalStoreDir(homeDir)
	if err != nil {
		return resolvedAddSource{}, fmt.Errorf("canonicalize store dir: %w", err)
	}

	if isPathWithin(canonical, canonicalStore) {
		return resolvedAddSource{}, &gitx.SourceError{
			Message: fmt.Sprintf("local source %q cannot be inside the ars store", parsed.LocalPath),
			Hint:    "pass a local directory outside ~/.ars/store/",
		}
	}

	return resolvedAddSource{
		parsed:        parsed,
		discoveryRoot: canonical,
		cleanup:       func() {},
	}, nil
}

// prepareGitAddSource probes the default branch when needed, fetches the
// repository into a staging or temp directory, and resolves any subpath.
func prepareGitAddSource(ctx context.Context, opts AddOptions, parsed gitx.ParsedSource) (resolvedAddSource, error) {
	if parsed.NeedsDefaultBranchCheck && parsed.Ref != "" {
		if defaultBranch, ok := gitx.DefaultBranch(ctx, parsed.RepoURL); ok && defaultBranch != "" {
			parsed.Pinned = parsed.Ref != defaultBranch
		}
	}

	fetchDir, cleanup, err := allocateFetchDir(opts.HomeDir, opts.DryRun)
	if err != nil {
		return resolvedAddSource{}, err
	}

	resolvedRef, resolvedCommit, err := gitx.Fetch(ctx, parsed.RepoURL, parsed.Ref, fetchDir)
	if err != nil {
		cleanup()

		return resolvedAddSource{}, err
	}

	discoveryRoot, err := resolveContainedSubpath(fetchDir, parsed.Subpath)
	if err != nil {
		cleanup()

		return resolvedAddSource{}, err
	}

	return resolvedAddSource{
		parsed:         parsed,
		discoveryRoot:  discoveryRoot,
		resolvedRef:    resolvedRef,
		resolvedCommit: resolvedCommit,
		cleanup:        cleanup,
	}, nil
}

// allocateFetchDir creates a temporary directory under os.TempDir() for dry
// runs (leaving ~/.ars/ untouched) or under ~/.ars/.staging/ for real runs.
func allocateFetchDir(homeDir string, dryRun bool) (string, func(), error) {
	if dryRun {
		tmpDir, err := os.MkdirTemp("", "ars-add-dryrun-*")
		if err != nil {
			return "", nil, fmt.Errorf("create dry-run temp dir: %w", err)
		}

		return tmpDir, func() { _ = os.RemoveAll(tmpDir) }, nil
	}

	stage, err := NewStageDir(homeDir)
	if err != nil {
		return "", nil, err
	}

	return stage.Path, func() { _ = stage.Cleanup() }, nil
}

// resolveContainedSubpath validates that subpath stays strictly within
// fetchDir (rejecting escaping symlinks) and resolves to a directory.
func resolveContainedSubpath(fetchDir, subpath string) (string, error) {
	if subpath == "" {
		return fetchDir, nil
	}

	root, err := os.OpenRoot(fetchDir)
	if err != nil {
		return "", fmt.Errorf("open fetched repo root: %w", err)
	}

	defer func() {
		_ = root.Close()
	}()

	cur := ""
	for seg := range strings.SplitSeq(subpath, "/") {
		if cur == "" {
			cur = seg
		} else {
			cur += "/" + seg
		}

		if err := verifySubpathComponent(root, subpath, cur); err != nil {
			return "", err
		}
	}

	return filepath.Join(fetchDir, filepath.FromSlash(subpath)), nil
}

// verifySubpathComponent checks that one path prefix inside root exists, is
// not a symlink, and is a directory.
func verifySubpathComponent(root *os.Root, fullSubpath, prefix string) error {
	info, err := root.Lstat(prefix)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &gitx.SourceError{
				Message: fmt.Sprintf("subpath %q does not exist in repository", fullSubpath),
			}
		}

		return &gitx.SourceError{
			Message: fmt.Sprintf("invalid subpath %q: %v", fullSubpath, err),
		}
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return &gitx.SourceError{
			Message: fmt.Sprintf("subpath %q must not traverse a symlink", fullSubpath),
			Hint:    "pass the real directory path inside the repository",
		}
	}

	if !info.IsDir() {
		return &gitx.SourceError{
			Message: fmt.Sprintf("subpath %q is not a directory", fullSubpath),
		}
	}

	return nil
}

// buildDiscoverSourceInfo constructs DiscoverSourceInfo from a resolved source.
func buildDiscoverSourceInfo(homeDir string, src resolvedAddSource) DiscoverSourceInfo {
	info := DiscoverSourceInfo{
		HomeDir:     homeDir,
		Kind:        src.parsed.Kind,
		RepoURL:     src.parsed.RepoURL,
		BaseSubpath: src.parsed.Subpath,
	}
	if src.parsed.Kind == gitx.SourceKindLocal {
		info.LocalRootPath = src.discoveryRoot
	}

	return info
}

// chooseAddCandidates applies --skill/--all, single-skill auto-selection, or
// the interactive TTY picker callback when multiple skills are discovered.
func chooseAddCandidates(
	opts AddOptions,
	selectors []string,
	candidates []DiscoveredSkill,
	lf *schema.LockFile,
) ([]SelectedCandidate, error) {
	if len(selectors) > 0 || opts.All || len(candidates) == 1 {
		selected, err := SelectDiscoveredSkills(candidates, selectors, opts.All)
		if err != nil {
			return nil, err
		}

		out := make([]SelectedCandidate, 0, len(selected))
		for _, c := range selected {
			out = append(out, SelectedCandidate{Candidate: c})
		}

		return out, nil
	}

	if opts.SelectCandidates == nil {
		return nil, &SelectorRequiredError{Candidates: candidateLabels(candidates)}
	}

	existing := make(map[string]struct{}, len(lf.Skills))
	for name := range lf.Skills {
		existing[name] = struct{}{}
	}

	if names, err := StoreSkillNames(opts.HomeDir); err == nil {
		for _, name := range names {
			existing[name] = struct{}{}
		}
	}

	return opts.SelectCandidates(candidates, existing)
}

// buildAddPlans validates store names, duplicate names, skill tree symlink
// containment, and store collision rules for every selected skill.
func buildAddPlans(
	opts AddOptions,
	src resolvedAddSource,
	sourceInfo DiscoverSourceInfo,
	selected []SelectedCandidate,
	lf *schema.LockFile,
) ([]plannedAddItem, error) {
	if opts.NameOverride != "" && len(selected) > 1 {
		return nil, &NameOverrideMultipleError{Count: len(selected)}
	}

	type namedCandidate struct {
		cand         DiscoveredSkill
		storeName    string
		originalName string
	}

	named := make([]namedCandidate, 0, len(selected))
	seenNames := make(map[string][]string, len(selected))

	for _, sel := range selected {
		storeName, originalName, err := resolveSelectedStoreName(sel, opts.NameOverride)
		if err != nil {
			return nil, err
		}

		relLabel := cmp.Or(sel.Candidate.RelSubpath, sel.Candidate.DirName)
		seenNames[storeName] = append(seenNames[storeName], relLabel)
		named = append(named, namedCandidate{
			cand:         sel.Candidate,
			storeName:    storeName,
			originalName: originalName,
		})
	}

	for _, name := range slices.Sorted(maps.Keys(seenNames)) {
		if len(seenNames[name]) > 1 {
			return nil, &DuplicateStoreNameError{
				StoreName: name,
				RelPaths:  seenNames[name],
			}
		}
	}

	plans := make([]plannedAddItem, 0, len(named))

	for _, item := range named {
		if err := fsx.ValidateSkillTree(item.cand.AbsDir); err != nil {
			return nil, fmt.Errorf("unsafe skill %q: %w", item.storeName, err)
		}

		contentHash := item.cand.ContentHash
		if contentHash == "" {
			var err error

			contentHash, err = fsx.HashSkillDir(item.cand.AbsDir)
			if err != nil {
				return nil, fmt.Errorf("hash skill %q: %w", item.storeName, err)
			}
		}

		plan, err := classifyAddPlan(opts, src, sourceInfo, item.cand, item.storeName, item.originalName, contentHash, lf)
		if err != nil {
			return nil, err
		}

		plans = append(plans, plan)
	}

	return plans, nil
}

// resolveSelectedStoreName determines the final validated store name and
// optional originalName for a selected candidate.
func resolveSelectedStoreName(sel SelectedCandidate, nameOverride string) (string, string, error) {
	var storeName string

	switch {
	case nameOverride != "":
		if err := naming.ValidateSkillName(nameOverride); err != nil {
			return "", "", &InvalidSkillNameError{Name: nameOverride, Err: err}
		}

		storeName = nameOverride
	case sel.ChosenName != "":
		if err := naming.ValidateSkillName(sel.ChosenName); err != nil {
			return "", "", &InvalidSkillNameError{Name: sel.ChosenName, Err: err}
		}

		storeName = sel.ChosenName
	default:
		if sel.Candidate.NormalizeErr != nil || sel.Candidate.StoreName == "" {
			return "", "", &InvalidSkillNameError{
				Name: sel.Candidate.DirName,
				Err:  sel.Candidate.NormalizeErr,
			}
		}

		storeName = sel.Candidate.StoreName
	}

	originalName := ""
	if storeName != sel.Candidate.DirName {
		originalName = sel.Candidate.DirName
	}

	return storeName, originalName, nil
}

// classifyAddPlan captures the pre-lock store snapshot and enforces the
// same-source vs different-source collision matrix.
func classifyAddPlan(
	opts AddOptions,
	src resolvedAddSource,
	sourceInfo DiscoverSourceInfo,
	cand DiscoveredSkill,
	storeName, originalName, contentHash string,
	lf *schema.LockFile,
) (plannedAddItem, error) {
	preSnap, err := CaptureStoreSnapshot(opts.HomeDir, storeName, lf, false)
	if err != nil {
		return plannedAddItem{}, err
	}

	plan := plannedAddItem{
		candidate:    cand,
		storeName:    storeName,
		originalName: originalName,
		contentHash:  contentHash,
		preSnap:      preSnap,
		status:       addStatusInstalled,
	}

	if !preSnap.OnDisk && !preSnap.InLock {
		return plan, nil
	}

	sameSrc := preSnap.InLock && isSameSource(preSnap.LockEntry, sourceInfo, cand.FullSubpath, cand.AbsDir)
	if !sameSrc {
		return plannedAddItem{}, &AddCollisionError{
			Skill:        storeName,
			SameSource:   false,
			ExistingKind: preSnap.LockEntry.Kind,
			Hint:         fmt.Sprintf("re-run with '--name <alt-name>' to install %q under a different name", storeName),
		}
	}

	if preSnap.OnDisk && preSnap.LockEntry.ContentHash == contentHash {
		plan.status = addStatusNoop
		if src.parsed.Kind == gitx.SourceKindGit && src.parsed.Pinned &&
			(preSnap.LockEntry.Ref != src.resolvedRef || !preSnap.LockEntry.Pinned) {
			plan.status = addStatusRefUpdated
			plan.refUpdate = true
		}

		return plan, nil
	}

	if !opts.Force {
		return plannedAddItem{}, &AddCollisionError{
			Skill:         storeName,
			SameSource:    true,
			ExistingKind:  preSnap.LockEntry.Kind,
			ChangeSummary: sameSourceChangeSummary(preSnap.OnDisk),
			Hint:          sameSourceCollisionHint(opts, src, storeName),
		}
	}

	plan.status = addStatusUpdated
	plan.overwrite = true

	return plan, nil
}

// sameSourceChangeSummary describes why a same-source store entry differs.
func sameSourceChangeSummary(onDisk bool) string {
	if !onDisk {
		return "missing from store directory"
	}

	return "content hash changed"
}

// sameSourceCollisionHint formats the recovery hint when a same-source skill
// has different content and --force was not passed.
func sameSourceCollisionHint(opts AddOptions, src resolvedAddSource, storeName string) string {
	if src.parsed.Kind == gitx.SourceKindGit {
		if src.parsed.Pinned && src.resolvedRef != "" {
			return fmt.Sprintf("run 'ars update %s --ref %s' or re-run with '--force'", storeName, ShellQuoteArg(src.resolvedRef))
		}

		return fmt.Sprintf("run 'ars update %s' or re-run with '--force'", storeName)
	}

	quoted := ShellQuoteArg(opts.RawSource)

	return fmt.Sprintf(
		"re-run 'ars add %s --force' or run 'ars import %s --on-conflict replace'",
		quoted,
		quoted,
	)
}

// runRemoteReviewIfNeeded executes the single-batch remote safety review
// prompt when installing or overwriting skills from a remote Git source.
func runRemoteReviewIfNeeded(opts AddOptions, src resolvedAddSource, plans []plannedAddItem) error {
	if src.parsed.Kind != gitx.SourceKindGit || opts.Yes || opts.DryRun {
		return nil
	}

	reviewed := make([]ReviewedSkill, 0, len(plans))
	for _, p := range plans {
		if p.status == addStatusNoop || p.status == addStatusRefUpdated {
			continue
		}

		reviewed = append(reviewed, ReviewedSkill{
			StoreName:       p.storeName,
			OriginalName:    p.originalName,
			Description:     p.candidate.Description,
			FileCount:       p.candidate.FileCount,
			TotalBytes:      p.candidate.TotalBytes,
			ExecutableFiles: slices.Clone(p.candidate.ExecutableFiles),
		})
	}

	if len(reviewed) == 0 {
		return nil
	}

	if opts.ReviewRemote == nil {
		return &RemoteReviewRequiredError{
			Hint: fmt.Sprintf("re-run with '--yes': ars add %s --yes", ShellQuoteArg(opts.RawSource)),
		}
	}

	return opts.ReviewRemote(RemoteReviewSummary{
		SourceURL: src.parsed.RepoURL,
		Ref:       src.resolvedRef,
		Commit:    src.resolvedCommit,
		Skills:    reviewed,
	})
}

// buildAddDryRun builds the complete dry-run preview without modifying disk.
func buildAddDryRun(
	ctx context.Context,
	opts AddOptions,
	src resolvedAddSource,
	plans []plannedAddItem,
	cfg *schema.Config,
) (AddResult, error) {
	res := newAddResult(opts.DryRun, src)
	skillNames := make([]string, 0, len(plans))
	skillKinds := make(map[string]schema.SkillKind, len(plans))

	for _, p := range plans {
		kind := lockKindForSource(src.parsed.Kind)

		skillNames = append(skillNames, p.storeName)
		skillKinds[p.storeName] = kind

		affected := []string{}

		if p.overwrite {
			var err error

			affected, err = affectedProjectsStrict(opts.HomeDir, p.storeName, cfg, opts.ProjectRefs)
			if err != nil {
				return AddResult{}, err
			}
		}

		res.Skills = append(res.Skills, buildAddSkillResult(opts.HomeDir, src, p, kind, "", affected))
		res.Actions = append(res.Actions, buildAddItemActions(opts.HomeDir, p, "", true)...)
	}

	if err := applyAddEnableOutcome(ctx, opts, skillNames, skillKinds, resolveNow(opts.Now), &res); err != nil {
		return AddResult{}, err
	}

	return res, nil
}

// executeAdd stages all selected skills outside the library lock, acquires the
// lock, verifies snapshots, commits store swaps and lock.json updates, and
// applies optional project enablement.
func executeAdd(
	ctx context.Context,
	opts AddOptions,
	src resolvedAddSource,
	plans []plannedAddItem,
) (AddResult, error) {
	defer cleanupPlannedStages(plans)

	if err := stageAllAddPlans(opts.HomeDir, plans, opts.BeforeLockHook); err != nil {
		return AddResult{}, err
	}

	lock, err := storelock.Acquire(ctx, opts.HomeDir, "add")
	if err != nil {
		return AddResult{}, err
	}

	defer func() {
		_ = lock.Unlock()
	}()

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return AddResult{}, fmt.Errorf("reload lock.json: %w", err)
	}

	for _, p := range plans {
		if err := VerifyStoreSnapshot(opts.HomeDir, lf, p.preSnap); err != nil {
			return AddResult{}, err
		}
	}

	now := resolveNow(opts.Now)
	res := newAddResult(false, src)
	skillNames := make([]string, 0, len(plans))
	skillKinds := make(map[string]schema.SkillKind, len(plans))

	cfg, err := schema.LoadConfig(ConfigFilePath(opts.HomeDir))
	if err != nil {
		return AddResult{}, fmt.Errorf("reload config.json: %w", err)
	}

	affectedBySkill := make(map[string][]string, len(plans))

	for _, p := range plans {
		if !p.overwrite {
			continue
		}

		affected, affErr := affectedProjectsStrict(opts.HomeDir, p.storeName, cfg, opts.ProjectRefs)
		if affErr != nil {
			return AddResult{}, affErr
		}

		affectedBySkill[p.storeName] = affected
	}

	for _, p := range plans {
		kind := lockKindForSource(src.parsed.Kind)

		skillNames = append(skillNames, p.storeName)
		skillKinds[p.storeName] = kind

		itemRes, itemActions, itemWarnings, commitErr := commitAddPlan(
			opts.HomeDir,
			src,
			p,
			kind,
			now,
			affectedBySkill[p.storeName],
			lf,
		)
		if commitErr != nil {
			return res, commitErr
		}

		res.Skills = append(res.Skills, itemRes)
		res.Actions = append(res.Actions, itemActions...)
		res.Warnings = append(res.Warnings, itemWarnings...)
	}

	if err := applyAddEnableOutcome(ctx, opts, skillNames, skillKinds, now, &res); err != nil {
		return res, err
	}

	return res, nil
}

// stageAllAddPlans stages every non-noop, non-ref-only skill into
// <homeDir>/.staging and runs beforeLockHook if configured.
func stageAllAddPlans(homeDir string, plans []plannedAddItem, beforeLockHook func() error) error {
	for i := range plans {
		if plans[i].status == addStatusNoop || plans[i].refUpdate {
			continue
		}

		stage, hash, err := stageSkillCopy(homeDir, plans[i].candidate.AbsDir, plans[i].storeName)
		if err != nil {
			return err
		}

		plans[i].stagedDir = stage
		plans[i].contentHash = hash
	}

	if beforeLockHook != nil {
		return beforeLockHook()
	}

	return nil
}

// stageSkillCopy copies srcDir into a fresh staging directory under
// <homeDir>/.staging using contained copying and returns its contentHash.
func stageSkillCopy(homeDir, srcDir, storeName string) (*StageDir, string, error) {
	stage, err := NewStageDir(homeDir)
	if err != nil {
		return nil, "", err
	}

	if err := fsx.CopyDirContained(srcDir, stage.Path); err != nil {
		_ = stage.Cleanup()

		return nil, "", fmt.Errorf("stage skill %q: %w", storeName, err)
	}

	hash, err := fsx.HashSkillDir(stage.Path)
	if err != nil {
		_ = stage.Cleanup()

		return nil, "", fmt.Errorf("hash staged skill %q: %w", storeName, err)
	}

	return stage, hash, nil
}

// cleanupPlannedStages removes any remaining staging directories on return.
func cleanupPlannedStages(plans []plannedAddItem) {
	for i := range plans {
		if plans[i].stagedDir != nil {
			_ = plans[i].stagedDir.Cleanup()
		}
	}
}

// commitAddPlan commits a single planned item under the held library lock.
func commitAddPlan(
	homeDir string,
	src resolvedAddSource,
	p plannedAddItem,
	kind schema.SkillKind,
	now time.Time,
	affected []string,
	lf *schema.LockFile,
) (AddSkillResult, []Action, []string, error) {
	ts := now.UTC().Format(time.RFC3339)

	if p.status == addStatusNoop {
		itemRes := buildAddSkillResult(homeDir, src, p, kind, "", []string{})

		return itemRes, buildAddItemActions(homeDir, p, "", false), nil, nil
	}

	if p.refUpdate {
		entry := p.preSnap.LockEntry
		entry.Ref = src.resolvedRef
		entry.Pinned = true
		entry.Commit = cmp.Or(src.resolvedCommit, entry.Commit)
		entry.UpdatedAt = ts
		lf.Skills[p.storeName] = entry

		if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
			lf.Skills[p.storeName] = p.preSnap.LockEntry

			return AddSkillResult{}, nil, nil, fmt.Errorf("update ref pin in lock.json for %q: %w", p.storeName, err)
		}

		itemRes := buildAddSkillResult(homeDir, src, p, kind, "", []string{})

		return itemRes, buildAddItemActions(homeDir, p, "", false), nil, nil
	}

	newEntry := buildAddLockEntry(src, p, kind, ts)

	swapReq := SwapRequest{
		HomeDir:    homeDir,
		Skill:      p.storeName,
		StagedDir:  p.stagedDir.Path,
		TargetKind: kind,
		NewEntry:   newEntry,
		Now:        now,
	}
	if p.overwrite {
		swapReq.BackupReason = schema.ReasonAddForce

		if p.preSnap.InLock {
			existing := p.preSnap.LockEntry
			swapReq.ExistingEntry = &existing
		}
	}

	swapRes, err := SwapStoreEntry(swapReq, lf)
	if err != nil {
		return AddSkillResult{}, nil, nil, err
	}

	itemRes := buildAddSkillResult(homeDir, src, p, kind, swapRes.BackupTimestamp, affected)

	return itemRes, buildAddItemActions(homeDir, p, swapRes.BackupTimestamp, false), swapRes.Warnings, nil
}

// buildAddLockEntry builds the LockEntry written to lock.json for a git or
// local installation.
func buildAddLockEntry(
	src resolvedAddSource,
	p plannedAddItem,
	kind schema.SkillKind,
	ts string,
) schema.LockEntry {
	installedAt := ts
	if p.overwrite && p.preSnap.InLock && p.preSnap.LockEntry.InstalledAt != "" {
		installedAt = p.preSnap.LockEntry.InstalledAt
	}

	entry := schema.LockEntry{
		Kind:         kind,
		OriginalName: p.originalName,
		ContentHash:  p.contentHash,
		InstalledAt:  installedAt,
		UpdatedAt:    ts,
	}

	if kind == schema.KindGit {
		entry.Source = gitx.CanonicalRepoURL(src.parsed.RepoURL)
		entry.Subpath = p.candidate.FullSubpath
		entry.Ref = src.resolvedRef
		entry.Pinned = src.parsed.Pinned
		entry.Commit = src.resolvedCommit
	} else {
		entry.SourcePath = p.candidate.AbsDir
	}

	return entry
}

// applyAddEnableOutcome handles --enable (inside or outside a project) and
// inside-project hints when --enable was not passed.
func applyAddEnableOutcome(
	ctx context.Context,
	opts AddOptions,
	skillNames []string,
	skillKinds map[string]schema.SkillKind,
	now time.Time,
	res *AddResult,
) error {
	if len(skillNames) == 0 {
		return nil
	}

	joined := strings.Join(skillNames, " ")

	if !opts.Enable {
		if opts.ProjectRoot != "" {
			res.InsideProjectHint = fmt.Sprintf("Run 'ars enable %s' to activate in this project", joined)
		}

		return nil
	}

	if opts.ProjectRoot == "" {
		res.OutsideProjectHint = fmt.Sprintf("Run 'ars init && ars enable %s'", joined)

		return nil
	}

	if opts.DryRun {
		enableRes, err := previewEnableSkillBatch(ctx, opts.HomeDir, opts.ProjectRoot, skillNames, skillKinds, now)
		if err != nil {
			return err
		}

		res.Enabled = true
		res.EnableResult = &enableRes

		return nil
	}

	enableRes, err := project.Enable(ctx, project.ActivateOptions{
		HomeDir:     opts.HomeDir,
		ProjectRoot: opts.ProjectRoot,
		Skills:      skillNames,
		Now:         now,
	})
	if err != nil {
		return fmt.Errorf("skills installed in store, but enabling failed (run 'ars enable %s'): %w", joined, err)
	}

	res.Enabled = true
	res.EnableResult = &enableRes

	return nil
}

// previewEnableSkillBatch previews enabling multiple skills during dry-run,
// synthesizing target conflict previews for skills not yet in the store.
func previewEnableSkillBatch(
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
		one, err := previewEnableSkill(ctx, homeDir, projectRoot, name, skillKinds[name], now)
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

// newAddResult initializes an AddResult with non-nil slices.
func newAddResult(dryRun bool, src resolvedAddSource) AddResult {
	notes := slices.Clone(src.parsed.Notes)
	if notes == nil {
		notes = []string{}
	}

	return AddResult{
		DryRun:     dryRun,
		SourceKind: src.parsed.Kind,
		SourceURL:  src.parsed.RepoURL,
		Ref:        src.resolvedRef,
		Commit:     src.resolvedCommit,
		Pinned:     src.parsed.Pinned,
		Notes:      notes,
		Skills:     []AddSkillResult{},
		Actions:    []Action{},
		Warnings:   []string{},
	}
}

// buildAddSkillResult constructs one AddSkillResult entry.
func buildAddSkillResult(
	homeDir string,
	src resolvedAddSource,
	p plannedAddItem,
	kind schema.SkillKind,
	backupTS string,
	affected []string,
) AddSkillResult {
	if affected == nil {
		affected = []string{}
	}

	item := AddSkillResult{
		Skill:            p.storeName,
		OriginalName:     p.originalName,
		StorePath:        SkillStorePath(homeDir, p.storeName),
		Kind:             kind,
		Status:           p.status,
		BackupTimestamp:  backupTS,
		AffectedProjects: affected,
		ContentHash:      p.contentHash,
	}

	if kind == schema.KindGit {
		item.Source = gitx.CanonicalRepoURL(src.parsed.RepoURL)
		item.Subpath = p.candidate.FullSubpath
		item.Ref = src.resolvedRef
		item.Commit = src.resolvedCommit
		item.Pinned = src.parsed.Pinned
	} else {
		item.SourcePath = p.candidate.AbsDir
	}

	return item
}

// buildAddItemActions constructs Action entries for one installed, updated,
// ref-updated, or no-op skill.
func buildAddItemActions(homeDir string, p plannedAddItem, backupTS string, dryRun bool) []Action {
	storePath := SkillStorePath(homeDir, p.storeName)

	switch p.status {
	case addStatusNoop:
		return []Action{
			{
				Kind:   actionKindNoop,
				Target: storePath,
				Detail: fmt.Sprintf("skill %q is already installed and up to date", p.storeName),
			},
		}
	case addStatusRefUpdated:
		verb := "updated"
		if dryRun {
			verb = "update"
		}

		return []Action{
			{
				Kind:   actionKindUpdate,
				Target: LockFilePath(homeDir),
				Detail: fmt.Sprintf("%s ref pin for %q in lock.json", verb, p.storeName),
			},
		}
	default:
		actions := make([]Action, 0, 3)

		if dryRun && p.overwrite {
			actions = append(actions, Action{
				Kind:   actionKindBackup,
				Target: p.storeName,
				Detail: fmt.Sprintf("back up existing %q (reason: %s)", p.storeName, schema.ReasonAddForce),
			})
		} else if backupTS != "" {
			actions = append(actions, Action{
				Kind:   actionKindBackup,
				Target: p.storeName,
				Detail: fmt.Sprintf("saved %s backup %s", schema.ReasonAddForce, backupTS),
			})
		}

		installKind := actionKindInstall
		verb := "installed"

		if p.overwrite {
			installKind = actionKindUpdate
			verb = "replaced"
		}

		if dryRun {
			if p.overwrite {
				verb = "replace"
			} else {
				verb = "install"
			}
		}

		actions = append(actions,
			Action{
				Kind:   installKind,
				Target: storePath,
				Detail: fmt.Sprintf("%s skill %q in store", verb, p.storeName),
			},
			Action{
				Kind:   actionKindUpdate,
				Target: LockFilePath(homeDir),
				Detail: fmt.Sprintf("record %q in lock.json", p.storeName),
			},
		)

		return actions
	}
}

// ShellQuoteArg POSIX-single-quotes s when it contains whitespace or shell
// metacharacters, leaving simple CLI tokens unquoted.
func ShellQuoteArg(s string) string {
	if s == "" {
		return "''"
	}

	if !strings.ContainsAny(s, " \t\n\r\"'\\$`&|;<>()*?[]{}!#~") {
		return s
	}

	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// lockKindForSource maps gitx.SourceKind to schema.SkillKind.
func lockKindForSource(kind gitx.SourceKind) schema.SkillKind {
	if kind == gitx.SourceKindGit {
		return schema.KindGit
	}

	return schema.KindLocal
}
