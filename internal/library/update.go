// File update.go implements library skill updates with deduplicated Git
// fetches, multi-skill ref/unpin operations, explicit local sourcePath
// refreshes, local-edit guards, read-only diff/dry-run previews, single-batch
// executable-change pre-flight checks, and locked two-step store swaps.

package library

import (
	"ars/internal/fsx"
	"ars/internal/gitx"
	"ars/internal/naming"
	"ars/internal/project"
	"ars/internal/schema"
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
	"unicode"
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

const (
	exitCodeOK       = 0
	exitCodeRuntime  = 1
	exitCodeUsage    = 2
	exitCodeFindings = 3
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
	LintWarning      string
	Reason           string
	Hint             string
	ExitCode         int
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
	ExitCode      int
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
	unifiedDiff      string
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

	cfg, lf, err := loadUpdateState(opts.HomeDir)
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
		return finalizeUpdateResult(plans, opts, nil), nil
	}

	if err := runExecChangeGate(opts, plans); err != nil {
		return UpdateResult{}, err
	}

	committedIndices, lockedLF, err := commitUpdatePlans(ctx, opts, plans)
	if err != nil {
		return UpdateResult{}, err
	}

	stale := enrichCommittedUpdates(ctx, opts, cfg, lockedLF, plans, committedIndices)

	return finalizeUpdateResult(plans, opts, stale), nil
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
	if strings.HasPrefix(ref, "-") {
		return &UpdateUsageError{
			Message: fmt.Sprintf("invalid --ref %q: ref must not start with '-'", ref),
			Hint:    "pass a valid Git branch, tag, or commit SHA",
		}
	}

	for _, r := range ref {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return &UpdateUsageError{
				Message: fmt.Sprintf("invalid --ref %q: ref must not contain whitespace or control characters", ref),
				Hint:    "pass a valid Git branch, tag, or commit SHA",
			}
		}
	}

	return nil
}

// loadUpdateState validates config.json, projects.json, and loads lock.json.
func loadUpdateState(homeDir string) (*schema.Config, *schema.LockFile, error) {
	cfg, err := preflightRestore(homeDir)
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

	if fetchFn == nil {
		fetchFn = gitx.Fetch
	}

	for _, grp := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}

		if err := stageGitGroup(ctx, opts, lf, plans, grp, fetchFn, readOnly); err != nil {
			return err
		}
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

// stageGitGroup performs a single fetch for a deduplicated Git group and stages
// each member skill individually.
func stageGitGroup(
	ctx context.Context,
	opts UpdateOptions,
	lf *schema.LockFile,
	plans []updatePlan,
	grp gitFetchGroup,
	fetchFn FetchFunc,
	readOnly bool,
) error {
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
			markPlanError(&plans[idx], exitCodeRuntime, fmt.Sprintf("fetch %s: %v", grp.repoURL, fetchErr))
		}

		return nil
	}

	for _, idx := range grp.planIndices {
		stageSingleGitPlan(opts, lf, &plans[idx], fetchDir, resolvedRef, resolvedCommit, readOnly)
	}

	return nil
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
		markPlanError(plan, exitCodeFindings, fmt.Sprintf("missing or invalid upstream subpath: %v", err))

		return
	}

	if err := verifySkillManifestExists(srcDir); err != nil {
		markPlanError(plan, exitCodeFindings, err.Error())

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
		markPlanError(plan, exitCodeFindings, err.Error())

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

	info, err := os.Stat(sourcePath)
	if err != nil {
		return "", fmt.Errorf("sourcePath %q is inaccessible: %w", sourcePath, err)
	}

	if !info.IsDir() {
		return "", fmt.Errorf("sourcePath %q is not a directory", sourcePath)
	}

	if inside, err := pathResolvesInsideStore(homeDir, sourcePath); err != nil {
		return "", fmt.Errorf("resolve sourcePath %q: %w", sourcePath, err)
	} else if inside {
		return "", fmt.Errorf("sourcePath %q resolves inside library store", sourcePath)
	}

	if err := verifySkillManifestExists(sourcePath); err != nil {
		return "", fmt.Errorf("sourcePath %q: %w", sourcePath, err)
	}

	return sourcePath, nil
}

// pathResolvesInsideStore reports whether targetPath resolves to or inside
// <homeDir>/store after resolving symlinks.
func pathResolvesInsideStore(homeDir, targetPath string) (bool, error) {
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return false, err
	}

	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return false, err
	}

	absStore, err := filepath.Abs(StoreDir(homeDir))
	if err != nil {
		return false, err
	}

	realStore, err := filepath.EvalSymlinks(absStore)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			realStore = absStore
		} else {
			return false, err
		}
	}

	rel, err := filepath.Rel(realStore, realTarget)
	if err != nil {
		return false, err
	}

	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".."), nil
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
		markPlanError(plan, exitCodeRuntime, fmt.Sprintf("inspect store copy: %v", err))

		return
	}

	if !snap.OnDisk || !snap.IsDir {
		markPlanError(plan, exitCodeFindings, fmt.Sprintf("store directory for %q is missing or not a directory", plan.skill))

		return
	}

	plan.snapshot = snap

	stagedPath, err := stageCandidateDir(opts.HomeDir, srcDir, plan, readOnly)
	if err != nil {
		code := exitCodeRuntime
		if isContainmentError(err) {
			code = exitCodeFindings
		}

		markPlanError(plan, code, err.Error())

		return
	}

	storePath := SkillStorePath(opts.HomeDir, plan.skill)

	summary, unified, err := fsx.DiffDirs(storePath, stagedPath)
	if err != nil {
		markPlanError(plan, exitCodeRuntime, fmt.Sprintf("diff skill %q: %v", plan.skill, err))

		return
	}

	plan.diffSummary = summary
	plan.unifiedDiff = unified
	plan.item.FilesChanged = summary.TotalChanged()
	plan.item.ExecChanged = summary.ExecChanged()

	if opts.Diff {
		plan.item.Diff = unified
	}

	if plan.entry.ContentHash != "" && snap.DiskHash != plan.entry.ContentHash {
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
			plan.item.Status = UpdateStatusUpdated
			plan.item.Reason = "local edits detected in store"
			plan.item.Hint = fmt.Sprintf(
				"Run 'ars update %s --force' to back up and overwrite local edits",
				plan.skill,
			)

			return
		}

		plan.item.Status = UpdateStatusSkippedEdited
		plan.item.ExitCode = exitCodeFindings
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
		plans[idx].item.ExitCode = exitCodeFindings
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
		plans[idx].item.ExitCode = exitCodeUsage
		plans[idx].item.Reason = execErr.Error()
	}

	return nil
}

// hasRuntimePlanError reports whether any plan already recorded a runtime
// failure (exit 1) during staging.
func hasRuntimePlanError(plans []updatePlan) bool {
	for i := range plans {
		if plans[i].item.ExitCode == exitCodeRuntime {
			return true
		}
	}

	return false
}

// commitUpdatePlans acquires the library lock, re-verifies each ready skill's
// pre-lock snapshot, backs up the prior store copy, swaps in the staged copy,
// and persists lock.json.
func commitUpdatePlans(
	ctx context.Context,
	opts UpdateOptions,
	plans []updatePlan,
) ([]int, *schema.LockFile, error) {
	hasWork := false

	for i := range plans {
		if plans[i].readyToCommit {
			hasWork = true

			break
		}
	}

	if !hasWork {
		return nil, nil, nil
	}

	if opts.BeforeLockHook != nil {
		if err := opts.BeforeLockHook(); err != nil {
			return nil, nil, err
		}
	}

	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "update")
	if err != nil {
		return nil, nil, err
	}

	defer func() {
		_ = lock.Unlock()
	}()

	lockedLF, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return nil, nil, fmt.Errorf("reload lock.json under lock: %w", err)
	}

	now := resolveNow(opts.Now)
	committed := make([]int, 0)

	for i := range plans {
		if !plans[i].readyToCommit {
			continue
		}

		ok, swapErr := commitSingleUpdatePlan(opts.HomeDir, &plans[i], lockedLF, now, opts.Force)
		if swapErr != nil {
			return nil, nil, swapErr
		}

		if ok {
			committed = append(committed, i)
		}
	}

	return committed, lockedLF, nil
}

// commitSingleUpdatePlan verifies concurrent drift for one skill and executes
// the two-step store swap with automatic backup.
func commitSingleUpdatePlan(
	homeDir string,
	plan *updatePlan,
	lockedLF *schema.LockFile,
	now time.Time,
	force bool,
) (bool, error) {
	if err := VerifyStoreSnapshot(homeDir, lockedLF, plan.snapshot); err != nil {
		if _, isDrift := errors.AsType[*LockDriftError](err); isDrift {
			plan.item.Status = UpdateStatusSkippedDrift
			plan.item.ExitCode = exitCodeFindings
			plan.item.Reason = err.Error()

			return false, nil
		}

		return false, err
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
		return false, fmt.Errorf("swap updated skill %q: %w", plan.skill, err)
	}

	plan.item.BackupTimestamp = swapRes.BackupTimestamp
	plan.item.Status = UpdateStatusUpdated

	return true, nil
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

// enrichCommittedUpdates computes affected registered projects and non-blocking
// lint warnings for each committed skill.
func enrichCommittedUpdates(
	ctx context.Context,
	opts UpdateOptions,
	cfg *schema.Config,
	lockedLF *schema.LockFile,
	plans []updatePlan,
	committedIndices []int,
) []string {
	staleSeen := make(map[string]struct{})
	staleAll := make([]string, 0)

	for _, idx := range committedIndices {
		skill := plans[idx].skill

		refs, stale, err := project.ReferencingProjectsWithStale(opts.HomeDir, skill, cfg)
		if err == nil {
			plans[idx].item.AffectedProjects = refs

			for _, s := range stale {
				if _, dup := staleSeen[s]; dup {
					continue
				}

				staleSeen[s] = struct{}{}
				staleAll = append(staleAll, s)
			}
		}

		plans[idx].item.LintWarning = postUpdateLintWarning(ctx, opts.HomeDir, skill, cfg, lockedLF)
	}

	slices.Sort(staleAll)

	return staleAll
}

// postUpdateLintWarning runs a non-blocking lint check on an updated skill and
// returns a one-line warning when lint errors are present.
func postUpdateLintWarning(
	ctx context.Context,
	homeDir, skill string,
	cfg *schema.Config,
	lf *schema.LockFile,
) string {
	msg := postRestoreLintWarning(ctx, homeDir, skill, cfg, lf)
	if msg == "" {
		return ""
	}

	return strings.Replace(msg, "restored skill ", "updated skill ", 1)
}

// finalizeUpdateResult assembles UpdateResult with non-nil slices, actions,
// warnings, errors, and exit-code precedence (1 > 2 > 3 > 0).
func finalizeUpdateResult(plans []updatePlan, opts UpdateOptions, staleProjects []string) UpdateResult {
	res := UpdateResult{
		DryRun:        opts.DryRun || opts.Diff,
		Diff:          opts.Diff,
		Items:         make([]UpdatedSkillItem, 0, len(plans)),
		Actions:       make([]Action, 0, len(plans)),
		Warnings:      make([]string, 0),
		Errors:        make([]string, 0),
		StaleProjects: staleProjects,
		ExitCode:      exitCodeOK,
	}

	if res.StaleProjects == nil {
		res.StaleProjects = make([]string, 0)
	}

	for i := range plans {
		item := plans[i].item
		res.Items = append(res.Items, item)
		res.ExitCode = mergeExitCode(res.ExitCode, item.ExitCode)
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

	if item.LintWarning != "" {
		res.Warnings = append(res.Warnings, item.LintWarning)
	}

	switch item.Status {
	case UpdateStatusSkippedEdited, UpdateStatusSkippedExec, UpdateStatusSkippedDrift:
		msg := fmt.Sprintf("%s: %s", item.Skill, item.Reason)
		if item.Hint != "" {
			msg += " (" + item.Hint + ")"
		}

		res.Warnings = append(res.Warnings, msg)
	case UpdateStatusSkippedError:
		msg := fmt.Sprintf("%s: %s", item.Skill, item.Reason)
		if item.ExitCode == exitCodeRuntime {
			res.Errors = append(res.Errors, msg)
		} else {
			res.Warnings = append(res.Warnings, msg)
		}
	case UpdateStatusUpdated:
		if item.Reason != "" {
			msg := fmt.Sprintf("%s: %s", item.Skill, item.Reason)
			if item.Hint != "" {
				msg += " (" + item.Hint + ")"
			}

			res.Warnings = append(res.Warnings, msg)
		}
	case UpdateStatusUpToDate, UpdateStatusPinned, UpdateStatusSkippedNonGit:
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

// mergeExitCode combines two exit codes according to precedence 1 > 2 > 3 > 0.
func mergeExitCode(cur, next int) int {
	if exitCodeRank(next) > exitCodeRank(cur) {
		return next
	}

	return cur
}

// exitCodeRank returns the precedence rank of an exit code (higher wins).
func exitCodeRank(code int) int {
	switch code {
	case exitCodeRuntime:
		return 3
	case exitCodeUsage:
		return 2
	case exitCodeFindings:
		return 1
	default:
		return 0
	}
}

// markPlanError records a per-skill failure status and exit code.
func markPlanError(plan *updatePlan, code int, reason string) {
	plan.item.Status = UpdateStatusSkippedError
	plan.item.ExitCode = code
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
