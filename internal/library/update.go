// File update.go implements library skill updates with deduplicated Git
// fetches, multi-skill ref/unpin operations, explicit local sourcePath
// refreshes, local-edit guards, read-only diff/dry-run previews, single-batch
// executable-change pre-flight checks, and locked two-step store swaps.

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
	"sync"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

// UpdateStatus describes the outcome for a single skill during Update.
type UpdateStatus string

const (
	// UpdateStatusUpdated indicates the skill was updated (or would be under
	// --dry-run / --diff).
	UpdateStatusUpdated UpdateStatus = "updated"

	// UpdateStatusUpToDate indicates the skill already matched upstream.
	UpdateStatusUpToDate UpdateStatus = "up-to-date"

	// UpdateStatusPinned indicates a pinned git skill was skipped without
	// --ref or --unpin.
	UpdateStatusPinned UpdateStatus = "pinned"

	// UpdateStatusSkippedNonGit indicates a non-git skill was skipped during
	// bare update (or an authored/linked skill with no upstream).
	UpdateStatusSkippedNonGit UpdateStatus = "skipped-non-git"

	// UpdateStatusSkippedEdited indicates a locally modified skill was skipped
	// because --force was not set.
	UpdateStatusSkippedEdited UpdateStatus = "skipped-edited"

	// UpdateStatusSkippedExec indicates a skill with executable file changes
	// was skipped after the user declined confirmation.
	UpdateStatusSkippedExec UpdateStatus = "skipped-exec"

	// UpdateStatusSkippedError indicates a per-skill fetch, subpath,
	// sourcePath, or validation error prevented updating the skill.
	UpdateStatusSkippedError UpdateStatus = "skipped-error"

	// UpdateStatusSkippedDrift indicates concurrent lock or store drift was
	// detected under the library lock.
	UpdateStatusSkippedDrift UpdateStatus = "skipped-drift"
)

// UpdateOutcome classifies the domain-level outcome of an update operation or
// individual skill update, independent of CLI exit codes.
type UpdateOutcome string

const (
	// UpdateOutcomeOK indicates all operations succeeded with no findings.
	UpdateOutcomeOK UpdateOutcome = "ok"
	// UpdateOutcomeFindings indicates partial or skipped findings (e.g. local edits or drift).
	UpdateOutcomeFindings UpdateOutcome = "findings"
	// UpdateOutcomeUsage indicates a usage or validation failure.
	UpdateOutcomeUsage UpdateOutcome = "usage"
	// UpdateOutcomeRuntime indicates a runtime or I/O failure.
	UpdateOutcomeRuntime UpdateOutcome = "runtime"
)

// ExecChangeItem describes a skill whose staged update adds or modifies
// executable (0755) files.
type ExecChangeItem struct {
	Skill string
	Files []string
}

// UpdateUsageError is returned when update flags or arguments violate usage
// constraints (mapped to exit 2).
type UpdateUsageError struct {
	Message     string
	Hint        string
	Suggestions []string
}

// Error implements error.
func (e *UpdateUsageError) Error() string {
	return e.Message
}

// ExecChangeApprovalError is returned in non-interactive mode when one or more
// non-skipped skills introduce added or modified executable (0755) files and
// neither --yes nor --force was provided (mapped to exit 2 with zero store
// mutations).
type ExecChangeApprovalError struct {
	Items []ExecChangeItem
}

// Error implements error.
func (e *ExecChangeApprovalError) Error() string {
	parts := make([]string, 0, len(e.Items))
	for _, item := range e.Items {
		parts = append(parts, fmt.Sprintf("%s (%s)", item.Skill, strings.Join(item.Files, ", ")))
	}

	return fmt.Sprintf(
		"update introduces executable (0755) file changes in %s; pass --yes or --force to approve",
		strings.Join(parts, "; "),
	)
}

// FetchFunc matches gitx.Fetch and allows deterministic offline testing.
type FetchFunc func(ctx context.Context, repoURL, ref, destDir string) (string, string, error)

// ProbeRemoteRefFunc matches gitx.ProbeRemoteRef and allows deterministic
// offline testing of the lightweight remote commit pre-check.
type ProbeRemoteRefFunc func(ctx context.Context, repoURL, ref string) (string, string, bool)

// UpdateOptions configures Update.
type UpdateOptions struct {
	HomeDir string
	Skills  []string
	Ref     string
	Unpin   bool
	Force   bool
	Yes     bool
	Diff    bool
	DryRun  bool
	Now     func() time.Time

	// ConfirmExecChanges is called once per batch before any store swap when
	// one or more non-skipped skills add or modify executable (0755) files and
	// neither Yes nor Force nor DryRun/Diff is set. Nil signals non-interactive
	// mode and causes Update to return *ExecChangeApprovalError before mutating
	// any skill.
	ConfirmExecChanges func(items []ExecChangeItem) (bool, error)

	// FetchFunc optionally overrides gitx.Fetch for testing.
	FetchFunc FetchFunc

	// ProbeRemoteRefFunc optionally overrides gitx.ProbeRemoteRef for testing.
	// When FetchFunc is set and ProbeRemoteRefFunc is nil, the remote pre-check
	// is skipped so custom offline fetchers do not contact external remotes.
	ProbeRemoteRefFunc ProbeRemoteRefFunc

	// BeforeLockHook is an optional test hook invoked after staging and before
	// acquiring the library lock.
	BeforeLockHook func() error
}

// UpdatedSkillItem captures the per-skill outcome of an Update call.
type UpdatedSkillItem struct {
	Skill            string
	Kind             schema.SkillKind
	Status           UpdateStatus
	OldRef           string
	NewRef           string
	OldCommit        string
	NewCommit        string
	SourcePath       string
	FilesChanged     int
	ExecChanged      []string
	Diff             string
	BackupTimestamp  string
	AffectedProjects []string
	Reason           string
	Hint             string
	Outcome          UpdateOutcome
}

// UpdateResult summarizes an Update invocation.
type UpdateResult struct {
	DryRun        bool
	Diff          bool
	Items         []UpdatedSkillItem
	Actions       []Action
	Warnings      []string
	Errors        []string
	StaleProjects []string
	Outcome       UpdateOutcome
}

// updatePlan tracks internal staging state for a single skill across phases.
type updatePlan struct {
	skill            string
	entry            schema.LockEntry
	targetRef        string
	willBePinned     bool
	resolvedRef      string
	resolvedCommit   string
	snapshot         StoreSnapshot
	wasLocallyEdited bool
	stagedDir        *StageDir
	readOnlyStageDir string
	newHash          string
	diffSummary      fsx.DiffSummary
	item             UpdatedSkillItem
	readyToCommit    bool
}

// gitFetchGroup batches multiple git skills sharing the same canonical repo
// URL and target ref into a single fetch.
type gitFetchGroup struct {
	canonicalURL string
	repoURL      string
	targetRef    string
	planIndices  []int
}

// Update refreshes installed library skills from their Git upstreams or
// explicitly named local sourcePath directories.
func Update(ctx context.Context, opts UpdateOptions) (UpdateResult, error) {
	if err := ctx.Err(); err != nil {
		return UpdateResult{}, err
	}

	if opts.HomeDir == "" {
		return UpdateResult{}, errors.New("home directory is required")
	}

	if err := validateUpdateFlags(opts); err != nil {
		return UpdateResult{}, err
	}

	_, lf, err := loadUpdateState(opts.HomeDir)
	if err != nil {
		return UpdateResult{}, err
	}

	targetSkills, explicit, err := resolveUpdateTargets(opts, lf)
	if err != nil {
		return UpdateResult{}, err
	}

	readOnly := opts.DryRun || opts.Diff

	plans := buildInitialUpdatePlans(targetSkills, lf, opts, explicit)

	defer cleanupUpdatePlans(plans)

	if err := stageUpdatePlans(ctx, opts, lf, plans, readOnly); err != nil {
		return UpdateResult{}, err
	}

	if readOnly {
		return finalizeUpdateResult(plans, opts, nil, nil), nil
	}

	if err := runExecChangeGate(opts, plans); err != nil {
		return UpdateResult{}, err
	}

	if _, err := commitUpdatePlans(ctx, opts, plans); err != nil {
		return UpdateResult{}, err
	}

	return finalizeUpdateResult(plans, opts, nil, nil), nil
}

// validateUpdateFlags checks flag-level constraints before inspecting the store.
func validateUpdateFlags(opts UpdateOptions) error {
	if opts.Ref != "" && opts.Unpin {
		return &UpdateUsageError{
			Message: "--ref and --unpin are mutually exclusive",
			Hint:    "use --ref <new> to pin to a specific ref, or --unpin to track the default branch",
		}
	}

	if opts.Ref != "" {
		if err := ValidateUpdateRef(opts.Ref); err != nil {
			return err
		}
	}

	if len(opts.Skills) == 0 && (opts.Ref != "" || opts.Unpin) {
		flagName := "--unpin"
		if opts.Ref != "" {
			flagName = "--ref"
		}

		return &UpdateUsageError{
			Message: flagName + " requires at least one explicit skill name",
			Hint:    "pass one or more skill names: ars update <skill...> " + flagName,
		}
	}

	return nil
}

// ValidateUpdateRef rejects malformed or option-injecting --ref values.
func ValidateUpdateRef(ref string) error {
	if err := gitx.ValidateRef(ref); err != nil {
		return &UpdateUsageError{
			Message: fmt.Sprintf("invalid --ref %q: %v", ref, err),
			Hint:    "pass a valid Git branch, tag, or commit SHA",
		}
	}

	return nil
}

// loadUpdateState validates config.json and loads lock.json.
func loadUpdateState(homeDir string) (*schema.Config, *schema.LockFile, error) {
	cfg, err := preflightLibraryConfig(homeDir)
	if err != nil {
		return nil, nil, err
	}

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		return nil, nil, fmt.Errorf("load lock.json: %w", err)
	}

	return cfg, lf, nil
}

// resolveUpdateTargets validates explicit skill arguments (including --ref and
// --unpin eligibility) or returns all known lockfile skills for bare update.
func resolveUpdateTargets(opts UpdateOptions, lf *schema.LockFile) ([]string, bool, error) {
	if len(opts.Skills) == 0 {
		return slices.Sorted(maps.Keys(lf.Skills)), false, nil
	}

	deduped := deduplicateOrdered(opts.Skills)

	knownNames := slices.Sorted(maps.Keys(lf.Skills))

	for _, name := range deduped {
		if _, ok := lf.Skills[name]; !ok {
			return nil, false, &SkillNotFoundError{
				Skill:       name,
				Suggestions: naming.Suggest(name, knownNames, 3),
			}
		}
	}

	if err := validateTargetedFlagKinds(opts, deduped, lf); err != nil {
		return nil, false, err
	}

	return deduped, true, nil
}

// validateTargetedFlagKinds verifies --ref and --unpin constraints against
// every explicitly named skill.
func validateTargetedFlagKinds(opts UpdateOptions, skills []string, lf *schema.LockFile) error {
	if opts.Ref == "" && !opts.Unpin {
		return nil
	}

	var firstCanonical string

	var firstSkill string

	for _, name := range skills {
		entry := lf.Skills[name]
		if entry.Kind != schema.KindGit {
			flagName := "--unpin"
			if opts.Ref != "" {
				flagName = "--ref"
			}

			return &UpdateUsageError{
				Message: fmt.Sprintf("%s can only be used with git skills, but %q is %s", flagName, name, entry.Kind),
			}
		}

		if opts.Ref == "" {
			continue
		}

		canon := gitx.CanonicalRepoURL(entry.Source)
		if firstCanonical == "" {
			firstCanonical = canon
			firstSkill = name

			continue
		}

		if canon != firstCanonical {
			return &UpdateUsageError{
				Message: fmt.Sprintf(
					"--ref requires all named skills to share the same remote repository (%q is from %s, %q is from %s)",
					firstSkill,
					firstCanonical,
					name,
					canon,
				),
				Hint: "run separate 'ars update <skills> --ref <new>' commands per repository",
			}
		}
	}

	return nil
}

// deduplicateOrdered removes duplicate strings while preserving first-seen order.
func deduplicateOrdered(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))

	for _, s := range in {
		if _, dup := seen[s]; dup {
			continue
		}

		seen[s] = struct{}{}
		out = append(out, s)
	}

	return out
}

// buildInitialUpdatePlans classifies each skill before any remote fetch or
// filesystem staging occurs.
func buildInitialUpdatePlans(
	skills []string,
	lf *schema.LockFile,
	opts UpdateOptions,
	explicit bool,
) []updatePlan {
	plans := make([]updatePlan, 0, len(skills))

	for _, name := range skills {
		entry := lf.Skills[name]
		plans = append(plans, classifyInitialPlan(name, entry, opts, explicit))
	}

	return plans
}

// classifyInitialPlan creates the initial plan for one skill based on its kind,
// pinned status, and update flags.
func classifyInitialPlan(
	name string,
	entry schema.LockEntry,
	opts UpdateOptions,
	explicit bool,
) updatePlan {
	plan := updatePlan{
		skill: name,
		entry: entry,
		item: UpdatedSkillItem{
			Skill:      name,
			Kind:       entry.Kind,
			OldRef:     entry.Ref,
			OldCommit:  entry.Commit,
			SourcePath: entry.SourcePath,
		},
	}

	switch entry.Kind {
	case schema.KindGit:
		if entry.Pinned && opts.Ref == "" && !opts.Unpin {
			plan.item.Status = UpdateStatusPinned
			plan.item.Reason = "pinned at " + entry.Ref
			plan.item.Hint = fmt.Sprintf(
				"Run 'ars update %s --ref <new>' to change ref, or 'ars update %s --unpin' to track the default branch",
				name,
				name,
			)

			return plan
		}

		switch {
		case opts.Ref != "":
			plan.targetRef = opts.Ref
			plan.willBePinned = true
		case opts.Unpin:
			plan.targetRef = ""
			plan.willBePinned = false
		default:
			plan.targetRef = entry.Ref
			plan.willBePinned = false
		}

		return plan

	case schema.KindLocal:
		if !explicit {
			plan.item.Status = UpdateStatusSkippedNonGit
			plan.item.Reason = "local skill skipped during bare update"

			if localSourcePathExists(entry.SourcePath) {
				plan.item.Hint = fmt.Sprintf("Run 'ars update %s' to refresh from %s", name, entry.SourcePath)
			}

			return plan
		}

		return plan

	case schema.KindLinked, schema.KindAuthored:
		plan.item.Status = UpdateStatusSkippedNonGit
		plan.item.Reason = fmt.Sprintf("%s skill has no remote upstream", entry.Kind)

		return plan
	}

	plan.item.Status = UpdateStatusSkippedNonGit
	plan.item.Reason = fmt.Sprintf("unsupported skill kind %q", entry.Kind)

	return plan
}

// localSourcePathExists reports whether p is non-empty and currently points to
// an existing directory.
func localSourcePathExists(p string) bool {
	if p == "" {
		return false
	}

	info, err := os.Stat(p)

	return err == nil && info.IsDir()
}

// stageUpdatePlans captures pre-lock snapshots, executes deduplicated Git
// fetches and explicit local sourcePath refreshes, validates containment, and
// computes diffs and local-edit guards.
func stageUpdatePlans(
	ctx context.Context,
	opts UpdateOptions,
	lf *schema.LockFile,
	plans []updatePlan,
	readOnly bool,
) error {
	groups := groupGitPlans(plans)
	fetchFn := opts.FetchFunc
	probeFn := opts.ProbeRemoteRefFunc

	if fetchFn == nil {
		fetchFn = gitx.Fetch
		if probeFn == nil {
			probeFn = gitx.ProbeRemoteRef
		}
	}

	if err := stageGitGroupsParallel(ctx, opts, lf, plans, groups, probeFn, fetchFn, readOnly); err != nil {
		return err
	}

	for i := range plans {
		if plans[i].item.Status != "" || plans[i].entry.Kind != schema.KindLocal {
			continue
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		stageLocalPlan(opts, lf, &plans[i], readOnly)
	}

	return nil
}

// stageGitGroupsParallel probes and stages deduplicated Git groups concurrently
// using a bounded worker pool while recording results into disjoint indices of
// the pre-allocated plans slice.
func stageGitGroupsParallel(
	ctx context.Context,
	opts UpdateOptions,
	lf *schema.LockFile,
	plans []updatePlan,
	groups []gitFetchGroup,
	probeFn ProbeRemoteRefFunc,
	fetchFn FetchFunc,
	readOnly bool,
) error {
	if len(groups) == 0 {
		return nil
	}

	workerCount := min(len(groups), gitx.DefaultFetchConcurrency)

	groupCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan int, len(groups))
	for i := range len(groups) {
		jobs <- i
	}

	close(jobs)

	groupErrs := make([]error, len(groups))

	var wg sync.WaitGroup
	for range workerCount {
		wg.Go(func() {
			for i := range jobs {
				if err := groupCtx.Err(); err != nil {
					groupErrs[i] = err

					continue
				}

				if err := stageGitGroup(groupCtx, opts, lf, plans, groups[i], probeFn, fetchFn, readOnly); err != nil {
					groupErrs[i] = err
					cancel()
				}
			}
		})
	}

	wg.Wait()

	return selectParallelError(ctx, groupErrs)
}

// selectParallelError returns parent context cancellation first, or the first
// deterministic non-cancellation error across worker results.
func selectParallelError(ctx context.Context, errs []error) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	for _, err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}

	for _, err := range errs {
		if err != nil {
			return err
		}
	}

	return nil
}

// groupGitPlans groups active git update plans by (canonicalRepoURL, targetRef)
// preserving deterministic first-seen order.
func groupGitPlans(plans []updatePlan) []gitFetchGroup {
	type key struct {
		canonical string
		ref       string
	}

	idxByKey := make(map[key]int)
	groups := make([]gitFetchGroup, 0)

	for i := range plans {
		if plans[i].item.Status != "" || plans[i].entry.Kind != schema.KindGit {
			continue
		}

		canon := gitx.CanonicalRepoURL(plans[i].entry.Source)
		k := key{canonical: canon, ref: plans[i].targetRef}

		if gIdx, ok := idxByKey[k]; ok {
			groups[gIdx].planIndices = append(groups[gIdx].planIndices, i)

			continue
		}

		idxByKey[k] = len(groups)
		groups = append(groups, gitFetchGroup{
			canonicalURL: canon,
			repoURL:      plans[i].entry.Source,
			targetRef:    plans[i].targetRef,
			planIndices:  []int{i},
		})
	}

	return groups
}

// stageGitGroup probes the remote ref when available, skips cloning if every
// member skill is already up to date and unedited, and otherwise performs a
// single fetch for the deduplicated Git group and stages each member skill.
func stageGitGroup(
	ctx context.Context,
	opts UpdateOptions,
	lf *schema.LockFile,
	plans []updatePlan,
	grp gitFetchGroup,
	probeFn ProbeRemoteRefFunc,
	fetchFn FetchFunc,
	readOnly bool,
) error {
	if probeFn != nil {
		resolvedRef, resolvedCommit, ok := probeFn(ctx, grp.repoURL, grp.targetRef)
		if err := ctx.Err(); err != nil {
			return err
		}

		if ok && trySkipUnchangedGitGroup(opts, lf, plans, grp, resolvedRef, resolvedCommit) {
			return nil
		}
	}

	fetchDir, cleanupFetch, err := allocateFetchDir(opts.HomeDir, readOnly)
	if err != nil {
		return err
	}

	defer cleanupFetch()

	resolvedRef, resolvedCommit, fetchErr := fetchFn(ctx, grp.repoURL, grp.targetRef, fetchDir)
	if fetchErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		for _, idx := range grp.planIndices {
			markPlanError(&plans[idx], UpdateOutcomeRuntime, fmt.Sprintf("fetch %s: %v", grp.repoURL, fetchErr))
		}

		return nil
	}

	for _, idx := range grp.planIndices {
		stageSingleGitPlan(opts, lf, &plans[idx], fetchDir, resolvedRef, resolvedCommit, readOnly)
	}

	return nil
}

// trySkipUnchangedGitGroup verifies that every skill in grp matches the probed
// ref, commit SHA, pin state, and recorded store content hash with no local
// edits. Only when all members match are they marked up-to-date without cloning.
func trySkipUnchangedGitGroup(
	opts UpdateOptions,
	lf *schema.LockFile,
	plans []updatePlan,
	grp gitFetchGroup,
	resolvedRef, resolvedCommit string,
) bool {
	for _, idx := range grp.planIndices {
		plan := &plans[idx]
		if !canSkipGitPlan(opts.HomeDir, lf, plan, resolvedRef, resolvedCommit) {
			return false
		}
	}

	for _, idx := range grp.planIndices {
		plan := &plans[idx]
		plan.resolvedRef = resolvedRef
		plan.resolvedCommit = resolvedCommit
		plan.item.NewRef = resolvedRef
		plan.item.NewCommit = resolvedCommit
		plan.item.Status = UpdateStatusUpToDate
		plan.item.Reason = "already up to date"
	}

	return true
}

// canSkipGitPlan reports whether a single Git skill plan matches the probed
// remote state and has an unedited store directory matching its lockfile hash.
func canSkipGitPlan(
	homeDir string,
	lf *schema.LockFile,
	plan *updatePlan,
	resolvedRef, resolvedCommit string,
) bool {
	if plan.entry.Ref != resolvedRef ||
		plan.entry.Commit == "" ||
		plan.entry.Commit != resolvedCommit ||
		plan.willBePinned != plan.entry.Pinned ||
		plan.entry.ContentHash == "" {
		return false
	}

	snap, err := CaptureStoreSnapshot(homeDir, plan.skill, lf, true)
	if err != nil || !snap.OnDisk || !snap.IsDir {
		return false
	}

	return snap.DiskHash == plan.entry.ContentHash
}

// stageSingleGitPlan resolves the skill subpath inside a fetched repo, copies
// and validates the skill tree, and evaluates diffs and local edits.
func stageSingleGitPlan(
	opts UpdateOptions,
	lf *schema.LockFile,
	plan *updatePlan,
	fetchDir, resolvedRef, resolvedCommit string,
	readOnly bool,
) {
	plan.resolvedRef = resolvedRef
	plan.resolvedCommit = resolvedCommit
	plan.item.NewRef = resolvedRef
	plan.item.NewCommit = resolvedCommit

	srcDir, err := resolveContainedSubpath(fetchDir, plan.entry.Subpath)
	if err != nil {
		markPlanError(plan, UpdateOutcomeFindings, fmt.Sprintf("missing or invalid upstream subpath: %v", err))

		return
	}

	if err := verifySkillManifestExists(srcDir); err != nil {
		markPlanError(plan, UpdateOutcomeFindings, err.Error())

		return
	}

	evaluateStagedCandidate(opts, lf, plan, srcDir, readOnly)
}

// stageLocalPlan validates an explicitly named local skill's sourcePath and
// stages a fresh contained copy for diffing and swap.
func stageLocalPlan(
	opts UpdateOptions,
	lf *schema.LockFile,
	plan *updatePlan,
	readOnly bool,
) {
	srcDir, err := validateLocalSourcePath(opts.HomeDir, plan.entry.SourcePath)
	if err != nil {
		markPlanError(plan, UpdateOutcomeFindings, err.Error())

		return
	}

	evaluateStagedCandidate(opts, lf, plan, srcDir, readOnly)
}

// validateLocalSourcePath verifies that a local skill's recorded sourcePath is
// set, does not resolve inside ~/.ars/store/, is a directory, and contains
// SKILL.md as a regular file.
func validateLocalSourcePath(homeDir, sourcePath string) (string, error) {
	if strings.TrimSpace(sourcePath) == "" {
		return "", errors.New("local skill has no recorded sourcePath")
	}

	if !filepath.IsAbs(sourcePath) {
		return "", fmt.Errorf("sourcePath %q must be an absolute path", sourcePath)
	}

	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", fmt.Errorf("sourcePath %q is inaccessible: %w", sourcePath, err)
	}

	if !info.IsDir() {
		return "", fmt.Errorf("sourcePath %q is not a directory", sourcePath)
	}

	canonicalSource, err := schema.CanonicalRoot(sourcePath)
	if err != nil {
		return "", fmt.Errorf("resolve sourcePath %q: %w", sourcePath, err)
	}

	canonicalStore, err := schema.CanonicalStoreDir(homeDir)
	if err != nil {
		return "", fmt.Errorf("resolve library store: %w", err)
	}

	if isPathWithin(canonicalSource, canonicalStore) {
		return "", fmt.Errorf("sourcePath %q resolves inside library store", sourcePath)
	}

	if err := verifySkillManifestExists(canonicalSource); err != nil {
		return "", fmt.Errorf("sourcePath %q: %w", sourcePath, err)
	}

	return canonicalSource, nil
}

// verifySkillManifestExists checks that SKILL.md exists as a regular file
// directly inside dir without following an escaping symlink.
func verifySkillManifestExists(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open skill directory: %w", err)
	}

	defer func() {
		_ = root.Close()
	}()

	info, err := root.Lstat(skillMDFilename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("missing %s in upstream skill directory", skillMDFilename)
		}

		return fmt.Errorf("stat %s: %w", skillMDFilename, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file", skillMDFilename)
	}

	return nil
}

// evaluateStagedCandidate captures the pre-lock snapshot, stages srcDir with
// containment validation, computes diffs, detects local edits, and decides
// whether the skill is up to date, skipped, or ready to commit.
func evaluateStagedCandidate(
	opts UpdateOptions,
	lf *schema.LockFile,
	plan *updatePlan,
	srcDir string,
	readOnly bool,
) {
	snap, err := CaptureStoreSnapshot(opts.HomeDir, plan.skill, lf, true)
	if err != nil {
		markPlanError(plan, UpdateOutcomeRuntime, fmt.Sprintf("inspect store copy: %v", err))

		return
	}

	if !snap.OnDisk || !snap.IsDir {
		markPlanError(plan, UpdateOutcomeFindings, fmt.Sprintf("store directory for %q is missing or not a directory", plan.skill))

		return
	}

	plan.snapshot = snap

	stagedPath, err := stageCandidateDir(opts.HomeDir, srcDir, plan, readOnly)
	if err != nil {
		code := UpdateOutcomeRuntime
		if isContainmentError(err) {
			code = UpdateOutcomeFindings
		}

		markPlanError(plan, code, err.Error())

		return
	}

	storePath := SkillStorePath(opts.HomeDir, plan.skill)

	var (
		summary fsx.DiffSummary
		unified string
	)

	if opts.Diff {
		summary, unified, err = fsx.DiffDirs(storePath, stagedPath)
	} else {
		summary, err = fsx.DiffDirsSummary(storePath, stagedPath)
	}

	if err != nil {
		markPlanError(plan, UpdateOutcomeRuntime, fmt.Sprintf("diff skill %q: %v", plan.skill, err))

		return
	}

	plan.diffSummary = summary
	plan.item.FilesChanged = summary.TotalChanged()
	plan.item.ExecChanged = summary.ExecChanged()

	if opts.Diff {
		plan.item.Diff = unified
	}

	if plan.entry.ContentHash == "" || snap.DiskHash != plan.entry.ContentHash {
		plan.wasLocallyEdited = true
	}

	classifyEvaluatedPlan(opts, plan, readOnly)
}

// stageCandidateDir copies srcDir into either an OS temp dir (readOnly) or
// ~/.ars/.staging/ (real run), validates the tree, and records its contentHash.
func stageCandidateDir(homeDir, srcDir string, plan *updatePlan, readOnly bool) (string, error) {
	if readOnly {
		tmpDir, err := os.MkdirTemp("", "ars-update-dryrun-*")
		if err != nil {
			return "", fmt.Errorf("create dry-run stage dir: %w", err)
		}

		plan.readOnlyStageDir = tmpDir

		if err := fsx.CopyDirContained(srcDir, tmpDir); err != nil {
			return "", fmt.Errorf("validate skill %q: %w", plan.skill, err)
		}

		hash, err := fsx.HashSkillDir(tmpDir)
		if err != nil {
			return "", fmt.Errorf("hash staged skill %q: %w", plan.skill, err)
		}

		plan.newHash = hash

		return tmpDir, nil
	}

	stage, hash, err := stageSkillCopy(homeDir, srcDir, plan.skill)
	if err != nil {
		return "", err
	}

	plan.stagedDir = stage
	plan.newHash = hash

	return stage.Path, nil
}

// isContainmentError reports whether err stems from skill-tree symlink
// containment or cycle validation.
func isContainmentError(err error) bool {
	return errors.Is(err, fsx.ErrPathEscape) || errors.Is(err, fsx.ErrSymlinkCycle)
}

// classifyEvaluatedPlan sets the final pre-commit status for a staged skill.
func classifyEvaluatedPlan(opts UpdateOptions, plan *updatePlan, readOnly bool) {
	if plan.wasLocallyEdited && !opts.Force {
		if opts.Diff {
			if plan.diffSummary.HasChanges() {
				plan.item.Status = UpdateStatusUpdated
			} else {
				plan.item.Status = UpdateStatusUpToDate
			}

			plan.item.Reason = "local edits detected in store"
			plan.item.Hint = fmt.Sprintf(
				"Run 'ars update %s --force' to back up and overwrite local edits",
				plan.skill,
			)

			return
		}

		plan.item.Status = UpdateStatusSkippedEdited
		plan.item.Outcome = UpdateOutcomeFindings
		plan.item.Reason = "local edits detected in store"
		plan.item.Hint = fmt.Sprintf(
			"Run 'ars update %s --diff' to inspect, or 'ars update %s --force' to back up and overwrite",
			plan.skill,
			plan.skill,
		)

		return
	}

	if isAlreadyUpToDate(plan) {
		plan.item.Status = UpdateStatusUpToDate
		plan.item.Reason = "already up to date"

		return
	}

	plan.item.Status = UpdateStatusUpdated
	if !readOnly {
		plan.readyToCommit = true
	}
}

// isAlreadyUpToDate reports whether a staged skill has no content changes and
// no lock metadata changes (ref, commit, pinned) to apply.
func isAlreadyUpToDate(plan *updatePlan) bool {
	if plan.diffSummary.HasChanges() || plan.wasLocallyEdited {
		return false
	}

	if plan.newHash != plan.entry.ContentHash {
		return false
	}

	if plan.entry.Kind == schema.KindGit {
		if plan.resolvedCommit != plan.entry.Commit ||
			plan.resolvedRef != plan.entry.Ref ||
			plan.willBePinned != plan.entry.Pinned {
			return false
		}
	}

	return true
}

// runExecChangeGate inspects all staged non-skipped skills for added or
// modified executable (0755) files in a single pre-flight batch before any
// store swap occurs.
func runExecChangeGate(opts UpdateOptions, plans []updatePlan) error {
	if opts.Yes || opts.Force {
		return nil
	}

	execItems := make([]ExecChangeItem, 0)
	execPlanIndices := make([]int, 0)

	for i := range plans {
		if !plans[i].readyToCommit || !plans[i].diffSummary.HasExecChanges() {
			continue
		}

		execItems = append(execItems, ExecChangeItem{
			Skill: plans[i].skill,
			Files: plans[i].diffSummary.ExecChanged(),
		})
		execPlanIndices = append(execPlanIndices, i)
	}

	if len(execItems) == 0 {
		return nil
	}

	if opts.ConfirmExecChanges == nil {
		return handleNonTTYExecGate(plans, execItems, execPlanIndices)
	}

	approved, err := opts.ConfirmExecChanges(execItems)
	if err != nil {
		return err
	}

	if approved {
		return nil
	}

	for _, idx := range execPlanIndices {
		plans[idx].readyToCommit = false
		plans[idx].item.Status = UpdateStatusSkippedExec
		plans[idx].item.Outcome = UpdateOutcomeFindings
		plans[idx].item.Reason = "executable file changes declined"
	}

	return nil
}

// handleNonTTYExecGate returns *ExecChangeApprovalError in non-interactive
// mode, or aborts all commits without masking an existing runtime (exit 1)
// failure so exit-code precedence (1 > 2 > 3 > 0) holds with zero mutations.
func handleNonTTYExecGate(plans []updatePlan, execItems []ExecChangeItem, execPlanIndices []int) error {
	execErr := &ExecChangeApprovalError{Items: execItems}
	if !hasRuntimePlanError(plans) {
		return execErr
	}

	for i := range plans {
		plans[i].readyToCommit = false
	}

	for _, idx := range execPlanIndices {
		plans[idx].item.Status = UpdateStatusSkippedExec
		plans[idx].item.Outcome = UpdateOutcomeUsage
		plans[idx].item.Reason = execErr.Error()
	}

	return nil
}

// hasRuntimePlanError reports whether any plan already recorded a runtime
// failure (exit 1) during staging.
func hasRuntimePlanError(plans []updatePlan) bool {
	for i := range plans {
		if plans[i].item.Outcome == UpdateOutcomeRuntime {
			return true
		}
	}

	return false
}

// commitUpdatePlans acquires and releases the library lock per ready skill,
// re-verifies each skill's pre-lock snapshot, backs up the prior store copy,
// swaps in the staged copy, persists lock.json, and runs deferred directory
// cleanup outside the lock.
func commitUpdatePlans(
	ctx context.Context,
	opts UpdateOptions,
	plans []updatePlan,
) ([]int, error) {
	hasWork := false

	for i := range plans {
		if plans[i].readyToCommit {
			hasWork = true

			break
		}
	}

	if !hasWork {
		return nil, nil
	}

	if opts.BeforeLockHook != nil {
		if err := opts.BeforeLockHook(); err != nil {
			return nil, err
		}
	}

	now := resolveNow(opts.Now)
	committed := make([]int, 0)

	for i := range plans {
		if !plans[i].readyToCommit {
			continue
		}

		ok, swapErr, fatalErr := commitUpdatePlanWithLock(ctx, opts.HomeDir, &plans[i], now, opts.Force)
		if fatalErr != nil {
			return committed, fatalErr
		}

		if swapErr != nil {
			markPlanError(&plans[i], UpdateOutcomeRuntime, swapErr.Error())

			continue
		}

		if ok {
			committed = append(committed, i)
		}
	}

	return committed, nil
}

// commitUpdatePlanWithLock acquires ~/.ars/.lock for a single skill commit,
// verifies its snapshot, swaps the store entry, releases the lock, and then
// performs any deferred recursive cleanup outside the lock.
func commitUpdatePlanWithLock(
	ctx context.Context,
	homeDir string,
	plan *updatePlan,
	now time.Time,
	force bool,
) (bool, error, error) {
	lock, err := storelock.Acquire(ctx, homeDir, "update")
	if err != nil {
		return false, nil, err
	}

	lockedLF, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		unlockErr := lock.Unlock()

		return false, nil, errors.Join(fmt.Errorf("reload lock.json under lock: %w", err), unlockErr)
	}

	ok, deferred, swapErr := commitSingleUpdatePlan(homeDir, plan, lockedLF, now, force)
	unlockErr := lock.Unlock()

	_ = deferred.Cleanup()

	if unlockErr != nil {
		return ok, swapErr, fmt.Errorf("unlock library: %w", unlockErr)
	}

	return ok, swapErr, nil
}

// commitSingleUpdatePlan verifies concurrent drift for one skill and executes
// the two-step store swap with automatic backup.
func commitSingleUpdatePlan(
	homeDir string,
	plan *updatePlan,
	lockedLF *schema.LockFile,
	now time.Time,
	force bool,
) (bool, DeferredCleanup, error) {
	if err := VerifyStoreSnapshot(homeDir, lockedLF, plan.snapshot); err != nil {
		if _, isDrift := errors.AsType[*LockDriftError](err); isDrift {
			plan.item.Status = UpdateStatusSkippedDrift
			plan.item.Outcome = UpdateOutcomeFindings
			plan.item.Reason = err.Error()

			return false, DeferredCleanup{}, nil
		}

		return false, DeferredCleanup{}, err
	}

	reason := schema.ReasonUpdate
	if plan.wasLocallyEdited && force {
		reason = schema.ReasonUpdateForce
	}

	newEntry := buildUpdatedLockEntry(plan, now)
	existingCopy := plan.entry

	swapRes, err := SwapStoreEntry(SwapRequest{
		HomeDir:       homeDir,
		Skill:         plan.skill,
		StagedDir:     plan.stagedDir.Path,
		TargetKind:    plan.entry.Kind,
		BackupReason:  reason,
		ExistingEntry: &existingCopy,
		NewEntry:      newEntry,
		Now:           now,
	}, lockedLF)
	if err != nil {
		return false, DeferredCleanup{}, fmt.Errorf("swap updated skill %q: %w", plan.skill, err)
	}

	plan.item.BackupTimestamp = swapRes.BackupTimestamp
	plan.item.Status = UpdateStatusUpdated

	return true, swapRes.Deferred, nil
}

// buildUpdatedLockEntry produces the updated LockEntry preserving installedAt
// and any unknown extension fields.
func buildUpdatedLockEntry(plan *updatePlan, now time.Time) schema.LockEntry {
	updated := plan.entry
	updated.ContentHash = plan.newHash
	updated.UpdatedAt = now.UTC().Format(time.RFC3339)

	if updated.Kind == schema.KindGit {
		updated.Ref = plan.resolvedRef
		updated.Commit = plan.resolvedCommit
		updated.Pinned = plan.willBePinned
	}

	return updated
}

// finalizeUpdateResult assembles UpdateResult with non-nil slices, actions,
// warnings, errors, and exit-code precedence (1 > 2 > 3 > 0).
func finalizeUpdateResult(plans []updatePlan, opts UpdateOptions, staleProjects, extraWarnings []string) UpdateResult {
	res := UpdateResult{
		DryRun:        opts.DryRun || opts.Diff,
		Diff:          opts.Diff,
		Items:         make([]UpdatedSkillItem, 0, len(plans)),
		Actions:       make([]Action, 0, len(plans)),
		Warnings:      append(make([]string, 0, len(extraWarnings)), extraWarnings...),
		Errors:        make([]string, 0),
		StaleProjects: staleProjects,
		Outcome:       UpdateOutcomeOK,
	}

	if res.StaleProjects == nil {
		res.StaleProjects = make([]string, 0)
	}

	for i := range plans {
		item := plans[i].item
		res.Items = append(res.Items, item)
		res.Outcome = mergeUpdateOutcome(res.Outcome, item.Outcome)
		appendPlanDiagnostics(&res, item, opts.DryRun || opts.Diff)
	}

	return res
}

// appendPlanDiagnostics adds Action, Warning, and Error entries for one skill.
func appendPlanDiagnostics(res *UpdateResult, item UpdatedSkillItem, readOnly bool) {
	action := Action{
		Kind:   string(item.Status),
		Target: item.Skill,
		Detail: describeUpdateItem(item, readOnly),
		Diff:   item.Diff,
	}
	res.Actions = append(res.Actions, action)

	switch item.Status {
	case UpdateStatusSkippedEdited, UpdateStatusSkippedExec, UpdateStatusSkippedDrift:
		msg := fmt.Sprintf("%s: %s", item.Skill, item.Reason)
		if item.Hint != "" {
			msg += " (" + item.Hint + ")"
		}

		res.Warnings = append(res.Warnings, msg)
	case UpdateStatusSkippedError:
		msg := fmt.Sprintf("%s: %s", item.Skill, item.Reason)
		if item.Outcome == UpdateOutcomeRuntime {
			res.Errors = append(res.Errors, msg)
		} else {
			res.Warnings = append(res.Warnings, msg)
		}
	case UpdateStatusUpdated, UpdateStatusUpToDate:
		if item.Reason != "" && item.Hint != "" {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s: %s (%s)", item.Skill, item.Reason, item.Hint))
		}
	case UpdateStatusPinned, UpdateStatusSkippedNonGit:
	}
}

// describeUpdateItem produces a concise detail string for Action logs and JSON.
func describeUpdateItem(item UpdatedSkillItem, readOnly bool) string {
	switch item.Status {
	case UpdateStatusUpdated:
		verb := "Updated"
		if readOnly {
			verb = "Would update"
		}

		if item.Kind == schema.KindGit {
			return fmt.Sprintf("%s %q (%s -> %s, %d file(s) changed)", verb, item.Skill, shortRefCommit(item.OldRef, item.OldCommit), shortRefCommit(item.NewRef, item.NewCommit), item.FilesChanged)
		}

		return fmt.Sprintf("%s %q from %s (%d file(s) changed)", verb, item.Skill, item.SourcePath, item.FilesChanged)
	case UpdateStatusUpToDate:
		return fmt.Sprintf("Skill %q is already up to date", item.Skill)
	case UpdateStatusPinned:
		return fmt.Sprintf("Skipped pinned skill %q (%s)", item.Skill, item.Reason)
	case UpdateStatusSkippedNonGit:
		return fmt.Sprintf("Skipped %q (%s)", item.Skill, item.Reason)
	case UpdateStatusSkippedEdited, UpdateStatusSkippedExec, UpdateStatusSkippedError, UpdateStatusSkippedDrift:
		return fmt.Sprintf("Skipped %q: %s", item.Skill, item.Reason)
	}

	return item.Skill
}

// shortRefCommit formats a ref and abbreviated commit SHA for status output.
func shortRefCommit(ref, commit string) string {
	shortSHA := commit
	if len(shortSHA) > 7 {
		shortSHA = shortSHA[:7]
	}

	if ref != "" && shortSHA != "" {
		return fmt.Sprintf("%s@%s", ref, shortSHA)
	}

	return cmp.Or(ref, shortSHA, "unknown")
}

// mergeUpdateOutcome combines two update outcomes according to precedence Runtime > Usage > Findings > OK.
func mergeUpdateOutcome(cur, next UpdateOutcome) UpdateOutcome {
	if updateOutcomeRank(next) > updateOutcomeRank(cur) {
		return next
	}

	return cur
}

// updateOutcomeRank returns the precedence rank of an update outcome (higher wins).
func updateOutcomeRank(outcome UpdateOutcome) int {
	switch outcome {
	case UpdateOutcomeRuntime:
		return 3
	case UpdateOutcomeUsage:
		return 2
	case UpdateOutcomeFindings:
		return 1
	case UpdateOutcomeOK:
		return 0
	default:
		return 0
	}
}

// markPlanError records a per-skill failure status and update outcome.
func markPlanError(plan *updatePlan, outcome UpdateOutcome, reason string) {
	plan.item.Status = UpdateStatusSkippedError
	plan.item.Outcome = outcome
	plan.item.Reason = reason
}

// cleanupUpdatePlans removes all temporary staging directories created during
// Update.
func cleanupUpdatePlans(plans []updatePlan) {
	for i := range plans {
		if plans[i].stagedDir != nil {
			_ = plans[i].stagedDir.Cleanup()
		}

		if plans[i].readOnlyStageDir != "" {
			_ = os.RemoveAll(plans[i].readOnlyStageDir)
		}
	}
}
