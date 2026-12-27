// File import.go implements "ars import" for importing existing local skill
// directories into the ars store with live-hash deduplication, conflict
// resolution (skip, rename, replace), optional --move replacement with managed
// symlinks (including Git-tracking confirmation), and optional --enable.

package library

import (
	"cmp"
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

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

// ConflictMode controls how import handles a store name collision with
// different content.
type ConflictMode string

const (
	// ConflictModeUnset defers to interactive prompting in a TTY or skip otherwise.
	ConflictModeUnset ConflictMode = ""
	// ConflictSkip leaves the existing store entry untouched and skips the skill.
	ConflictSkip ConflictMode = "skip"
	// ConflictRename installs the imported skill under an unused suffixed name.
	ConflictRename ConflictMode = "rename"
	// ConflictReplace backs up and replaces the existing store entry.
	ConflictReplace ConflictMode = "replace"
)

// IsValidConflictMode reports whether mode is a supported --on-conflict value.
func IsValidConflictMode(mode string) bool {
	switch ConflictMode(mode) {
	case ConflictSkip, ConflictRename, ConflictReplace:
		return true
	case ConflictModeUnset:
		return false
	default:
		return false
	}
}

// ImportStatus describes the per-skill outcome of an import operation.
type ImportStatus string

const (
	// ImportStatusImported indicates a new skill was copied into the store.
	ImportStatusImported ImportStatus = "imported"
	// ImportStatusDeduplicated indicates identical content was already in the store.
	ImportStatusDeduplicated ImportStatus = "deduplicated"
	// ImportStatusRenamed indicates a colliding skill was imported under a new name.
	ImportStatusRenamed ImportStatus = "renamed"
	// ImportStatusReplaced indicates an existing store entry was backed up and replaced.
	ImportStatusReplaced ImportStatus = "replaced"
	// ImportStatusSkipped indicates a colliding skill was skipped.
	ImportStatusSkipped ImportStatus = "skipped"
)

// InvalidConflictModeError is returned when --on-conflict receives an unknown value.
type InvalidConflictModeError struct {
	Mode string
}

// Error implements the error interface.
func (e *InvalidConflictModeError) Error() string {
	return fmt.Sprintf("invalid --on-conflict value %q (must be skip, rename, or replace)", e.Mode)
}

// ImportPathError is returned when the user-supplied import path does not
// exist, cannot be followed (broken symlink or loop), or is not a directory.
type ImportPathError struct {
	Path   string
	Detail string
	Err    error
}

// Error implements the error interface.
func (e *ImportPathError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s %q: %v", e.Detail, e.Path, e.Err)
	}

	return fmt.Sprintf("%s %q", e.Detail, e.Path)
}

// Unwrap returns the underlying filesystem error, if any.
func (e *ImportPathError) Unwrap() error {
	return e.Err
}

// ImportMoveOutsideTargetError is returned when import --move targets a path
// outside an initialized project's configured target directories.
type ImportMoveOutsideTargetError struct {
	Path      string
	InProject bool
	Targets   []string
}

// Error implements the error interface.
func (e *ImportMoveOutsideTargetError) Error() string {
	if !e.InProject {
		return fmt.Sprintf("cannot use --move outside an initialized project for %q", e.Path)
	}

	return fmt.Sprintf(
		"path %q is outside configured project targets (%s)",
		e.Path,
		strings.Join(e.Targets, ", "),
	)
}

// GitTrackedConfirmError is returned when --move or init --adopt encounters
// Git-tracked skill directories in a non-interactive terminal without --yes or --force.
type GitTrackedConfirmError struct {
	TrackedPaths []string
	CommandHint  string
}

// Error implements the error interface.
func (e *GitTrackedConfirmError) Error() string {
	return fmt.Sprintf(
		"refusing to move %d Git-tracked skill path(s) in non-interactive mode without --yes or --force",
		len(e.TrackedPaths),
	)
}

// ConflictResolverFunc resolves a store name collision interactively in a TTY.
// When returning ConflictRename, chosenName may override suggestedRename.
type ConflictResolverFunc func(
	skill, suggestedRename string,
	existingKind schema.SkillKind,
	reserved map[string]struct{},
) (ConflictMode, string, error)

// MoveSymlinkAction records one planned or applied symlink mutation during
// import --move.
type MoveSymlinkAction struct {
	Kind     string
	Target   string
	Skill    string
	LinkPath string
	Detail   string
}

// MoveSymlinkConflict records an unmanaged entry blocking symlink creation
// during import --move.
type MoveSymlinkConflict struct {
	Target    string
	Skill     string
	LinkPath  string
	EntryKind fsx.EntryKind
	Hint      string
}

// ImportMoveTargets supplies optional validated target metadata when --move
// is coordinated by a higher-level package (such as internal/syncer).
type ImportMoveTargets struct {
	ProjectRoot string
	Targets     []string
	TargetDirs  map[string]string // normTarget -> canonical abs path
}

// ImportMovedSource identifies one original directory or symlink to replace
// during --move activation.
type ImportMovedSource struct {
	AbsDir string
	IsLink bool
}

// ImportOptions configures an Import operation.
type ImportOptions struct {
	HomeDir           string
	Path              string
	NameOverride      string
	Cwd               string
	ProjectRoot       string
	Skills            []string
	All               bool
	Move              bool
	Enable            bool
	Yes               bool
	Force             bool
	DryRun            bool
	OnConflict        ConflictMode
	OmitSourcePath    bool
	SkipProjectUpdate bool
	MoveTargets       *ImportMoveTargets
	Now               func() time.Time
	ConfirmGitTracked func(trackedPaths []string) error
	ResolveConflict   ConflictResolverFunc
	BeforeLockHook    func() error
}

// ImportSkillResult records the outcome for one imported or skipped skill.
type ImportSkillResult struct {
	Skill            string
	OriginalName     string
	SourceDir        string
	Target           string
	Kind             schema.SkillKind
	Status           ImportStatus
	BackupTimestamp  string
	ContentHash      string
	SourcePath       string
	AffectedProjects []string
}

// ImportResult summarizes the outcome of Import.
type ImportResult struct {
	DryRun              bool
	Moved               bool
	Enabled             bool
	Skills              []ImportSkillResult
	SkippedCount        int
	OutsideProjectHint  string
	WorktreeWarning     string
	ExcludeSkippedNoGit bool
	Actions             []Action
	SymlinkActions      []MoveSymlinkAction
	Conflicts           []MoveSymlinkConflict
	Warnings            []string
	Errors              []string
}

// importPlanItem tracks staged state for a single skill during Import.
type importPlanItem struct {
	candidate    DiscoveredSkill
	sourceIsLink bool
	target       string
	finalName    string
	originalName string
	status       ImportStatus
	contentHash  string
	sourcePath   string
	stagedDir    string
	snapshot     StoreSnapshot
	isReplace    bool
	existingKind schema.SkillKind
}

// PreparedImport holds pre-lock discovery, validation, staged skill copies,
// and store snapshots ready for atomic execution under storelock.
type PreparedImport struct {
	opts     ImportOptions
	plan     []importPlanItem
	res      ImportResult
	stageDir *StageDir
	deferred []DeferredCleanup
	done     bool
}

// Cleanup removes any temporary staging directory created by PrepareImport and
// executes any unrun deferred swap cleanups.
func (p *PreparedImport) Cleanup() {
	if p == nil {
		return
	}

	if p.stageDir != nil {
		_ = p.stageDir.Cleanup()
		p.stageDir = nil
	}

	_ = p.RunDeferredCleanups()
}

// RunDeferredCleanups executes any deferred swap cleanups collected during
// CommitImportLocked and clears the pending list. Callers should invoke this
// after releasing ~/.ars/.lock.
func (p *PreparedImport) RunDeferredCleanups() []string {
	if p == nil || len(p.deferred) == 0 {
		return nil
	}

	cleanups := p.deferred
	p.deferred = nil

	return CleanupDeferred(cleanups)
}

// Done reports whether the import already completed during preparation (for
// example, a dry-run or a no-op where only managed symlinks were found).
func (p *PreparedImport) Done() bool {
	return p != nil && p.done
}

// Result returns the prepared ImportResult (populated for dry-run or no-op).
func (p *PreparedImport) Result() ImportResult {
	if p == nil {
		return ImportResult{}
	}

	return p.res
}

// HasNonSkipped reports whether at least one planned item will be imported,
// deduplicated, renamed, or replaced.
func (p *PreparedImport) HasNonSkipped() bool {
	if p == nil {
		return false
	}

	for _, item := range p.plan {
		if item.status != ImportStatusSkipped {
			return true
		}
	}

	return false
}

// MovedSources returns the original source paths for all non-skipped items in
// the prepared plan.
func (p *PreparedImport) MovedSources() []ImportMovedSource {
	if p == nil {
		return nil
	}

	sources := make([]ImportMovedSource, 0, len(p.plan))
	for _, item := range p.plan {
		if item.status == ImportStatusSkipped {
			continue
		}

		sources = append(sources, ImportMovedSource{
			AbsDir: item.candidate.AbsDir,
			IsLink: item.sourceIsLink,
		})
	}

	return sources
}

// PrepareImport runs pre-lock validation, discovery, conflict resolution,
// staging, and store-snapshot capture for an import operation.
func PrepareImport(ctx context.Context, opts ImportOptions) (*PreparedImport, error) {
	if err := ValidateImportOptions(opts); err != nil {
		return nil, err
	}

	absPath, err := ResolveImportInputPath(opts.Path, opts.Cwd)
	if err != nil {
		return nil, err
	}

	var moveTargets *ImportMoveTargets
	if opts.Move && !opts.SkipProjectUpdate && opts.MoveTargets != nil {
		moveTargets = opts.MoveTargets
		if _, ok := MatchPathInTargets(absPath, moveTargets.TargetDirs); !ok {
			return nil, &ImportMoveOutsideTargetError{
				Path:      opts.Path,
				InProject: true,
				Targets:   moveTargets.Targets,
			}
		}
	}

	res := newImportResult(opts)

	plan, done, err := prepareImportPlan(ctx, opts, absPath, moveTargets, &res)
	if err != nil {
		return nil, err
	}

	if done {
		return &PreparedImport{opts: opts, res: res, done: true}, nil
	}

	if opts.DryRun {
		dryRes, dryErr := finishImportDryRun(opts, moveTargets, plan, res)
		if dryErr != nil {
			return nil, dryErr
		}

		return &PreparedImport{opts: opts, plan: plan, res: dryRes, done: true}, nil
	}

	stageDir, err := stageAndSnapshotImport(opts, plan)
	if err != nil {
		return nil, err
	}

	return &PreparedImport{
		opts:     opts,
		plan:     plan,
		res:      res,
		stageDir: stageDir,
	}, nil
}

// stageAndSnapshotImport stages copies outside ~/.ars/.lock, captures pre-lock
// store snapshots, and runs any BeforeLockHook, cleaning up on error.
func stageAndSnapshotImport(opts ImportOptions, plan []importPlanItem) (*StageDir, error) {
	stageDir, err := stageImportPlan(opts.HomeDir, plan)
	if err != nil {
		return nil, err
	}

	if err := captureImportSnapshots(opts.HomeDir, plan); err != nil {
		cleanupStageDir(stageDir)

		return nil, err
	}

	if opts.BeforeLockHook != nil {
		if err := opts.BeforeLockHook(); err != nil {
			cleanupStageDir(stageDir)

			return nil, err
		}
	}

	return stageDir, nil
}

// cleanupStageDir removes stageDir when non-nil.
func cleanupStageDir(stageDir *StageDir) {
	if stageDir != nil {
		_ = stageDir.Cleanup()
	}
}

// CommitImportLocked verifies pre-lock snapshots and swaps staged skills into
// the store. The caller must hold ~/.ars/.lock and call prep.RunDeferredCleanups
// after releasing the lock.
func CommitImportLocked(prep *PreparedImport, now time.Time) (ImportResult, []string, error) {
	res, importedNames, deferred, err := commitImportUnderLock(prep.opts, prep.plan, prep.res, now)
	prep.deferred = append(prep.deferred, deferred...)

	return res, importedNames, err
}

// Import discovers and imports local skills from opts.Path into the ars store.
func Import(ctx context.Context, opts ImportOptions) (ImportResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	prep, err := PrepareImport(ctx, opts)
	if err != nil {
		return ImportResult{}, err
	}

	defer prep.Cleanup()

	if prep.Done() {
		return prep.Result(), nil
	}

	lock, err := storelock.Acquire(ctx, opts.HomeDir, "import")
	if err != nil {
		return ImportResult{}, err
	}

	unlocked := false

	defer func() {
		if !unlocked {
			_ = lock.Unlock()
		}
	}()

	res, _, err := CommitImportLocked(prep, nowFn())
	if err != nil {
		return ImportResult{}, err
	}

	if err := lock.Unlock(); err != nil {
		return ImportResult{}, fmt.Errorf("unlock library: %w", err)
	}

	unlocked = true

	res.Warnings = append(res.Warnings, prep.RunDeferredCleanups()...)

	return res, nil
}

// newImportResult constructs an initialized ImportResult with non-nil slices.
func newImportResult(opts ImportOptions) ImportResult {
	return ImportResult{
		DryRun:         opts.DryRun,
		Moved:          opts.Move,
		Skills:         make([]ImportSkillResult, 0),
		Actions:        make([]Action, 0),
		SymlinkActions: make([]MoveSymlinkAction, 0),
		Conflicts:      make([]MoveSymlinkConflict, 0),
		Warnings:       make([]string, 0),
		Errors:         make([]string, 0),
	}
}

// prepareImportPlan discovers, selects, validates, confirms Git tracking, and
// builds the per-skill import plan.
func prepareImportPlan(
	ctx context.Context,
	opts ImportOptions,
	absPath string,
	moveTargets *ImportMoveTargets,
	res *ImportResult,
) ([]importPlanItem, bool, error) {
	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return nil, false, fmt.Errorf("load lockfile: %w", err)
	}

	discovered, linkFlags, skippedManaged, err := discoverImportCandidates(absPath, opts.HomeDir, lf)
	if err != nil {
		return nil, false, err
	}

	if len(discovered) == 0 {
		if skippedManaged > 0 {
			res.Warnings = append(
				res.Warnings,
				fmt.Sprintf("Skipped %d already-managed symlink(s)", skippedManaged),
			)

			return nil, true, nil
		}

		return nil, false, &NoSkillsFoundError{Source: opts.Path}
	}

	selected, err := selectImportCandidates(discovered, opts.Skills, opts.All)
	if err != nil {
		return nil, false, err
	}

	if opts.NameOverride != "" && len(selected) > 1 {
		return nil, false, &NameOverrideMultipleError{Count: len(selected)}
	}

	selectedTargets, err := validateMoveTargetsForSelected(selected, moveTargets, opts.Path)
	if err != nil {
		return nil, false, err
	}

	if err := validateImportTrees(selected); err != nil {
		return nil, false, err
	}

	if err := confirmMoveGitTracked(ctx, opts, moveTargets, selected); err != nil {
		return nil, false, err
	}

	plan, err := buildImportPlan(opts, lf, selected, linkFlags, selectedTargets)
	if err != nil {
		return nil, false, err
	}

	return plan, false, nil
}

// ValidateImportOptions checks upfront flag validity for Import.
func ValidateImportOptions(opts ImportOptions) error {
	if opts.HomeDir == "" {
		return errors.New("home directory must not be empty")
	}

	if strings.TrimSpace(opts.Path) == "" {
		return errors.New("import path must not be empty")
	}

	if len(opts.Skills) > 0 && opts.All {
		return &SelectorFlagConflictError{}
	}

	if opts.OnConflict != ConflictModeUnset && !IsValidConflictMode(string(opts.OnConflict)) {
		return &InvalidConflictModeError{Mode: string(opts.OnConflict)}
	}

	if opts.NameOverride != "" {
		if err := naming.ValidateSkillName(opts.NameOverride); err != nil {
			return &InvalidSkillNameError{Name: opts.NameOverride, Err: err}
		}
	}

	return nil
}

// ResolveImportInputPath resolves opts.Path relative to cwd and verifies it
// exists.
func ResolveImportInputPath(rawPath, cwd string) (string, error) {
	p := rawPath
	if !filepath.IsAbs(p) && cwd != "" {
		p = filepath.Join(cwd, p)
	}

	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve import path %q: %w", rawPath, err)
	}

	if _, err := os.Lstat(abs); err != nil {
		return "", &ImportPathError{Path: rawPath, Detail: "inspect import path", Err: err}
	}

	return filepath.Clean(abs), nil
}

// MatchPathInTargets reports which normalized target directory contains absPath
// (either equal to the target directory or strictly nested within it).
func MatchPathInTargets(absPath string, targetDirs map[string]string) (string, bool) {
	cand := fsx.CanonicalParentPath(absPath)

	for _, target := range slices.Sorted(maps.Keys(targetDirs)) {
		tDir := targetDirs[target]
		if cand == tDir || strings.HasPrefix(cand, tDir+string(filepath.Separator)) {
			return target, true
		}
	}

	return "", false
}

// discoverImportCandidates discovers skills at absPath while skipping
// ars-managed symlinks cleanly as no-ops.
func discoverImportCandidates(
	absPath, homeDir string,
	lf *schema.LockFile,
) ([]DiscoveredSkill, map[string]bool, int, error) {
	storeDir := StoreDir(homeDir)

	kind, _, err := fsx.ClassifyTargetEntry(absPath, storeDir)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("classify %q: %w", absPath, err)
	}

	if isManagedEntryKind(kind) {
		return nil, nil, 1, nil
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return nil, nil, 0, &ImportPathError{Path: absPath, Detail: "cannot access import path", Err: err}
	}

	if !info.IsDir() {
		return nil, nil, 0, &ImportPathError{Path: absPath, Detail: "import path is not a directory"}
	}

	linkFlags := make(map[string]bool)
	if kind == fsx.EntryUnmanagedSymlink {
		linkFlags[absPath] = true
	}

	hasMD, err := dirHasSkillMD(absPath)
	if err != nil {
		return nil, nil, 0, err
	}

	if hasMD {
		cand, err := buildDiscoveredSkill(absPath, absPath, DiscoverSourceInfo{
			HomeDir:       homeDir,
			Kind:          gitx.SourceKindLocal,
			LocalRootPath: absPath,
		}, lf)
		if err != nil {
			return nil, nil, 0, err
		}

		return []DiscoveredSkill{cand}, linkFlags, 0, nil
	}

	return discoverImportParentDir(absPath, homeDir, storeDir, lf)
}

// discoverImportParentDir walks a parent directory for skill subdirectories,
// skipping managed symlinks and honoring discovery skip rules.
func discoverImportParentDir(
	rootDir, homeDir, storeDir string,
	lf *schema.LockFile,
) ([]DiscoveredSkill, map[string]bool, int, error) {
	candidates := make([]DiscoveredSkill, 0)
	linkFlags := make(map[string]bool)
	skippedManaged := 0
	srcInfo := DiscoverSourceInfo{
		HomeDir:       homeDir,
		Kind:          gitx.SourceKindLocal,
		LocalRootPath: rootDir,
	}

	walkErr := filepath.WalkDir(rootDir, func(curPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if curPath == rootDir {
			return nil
		}

		if d.Type()&os.ModeSymlink != 0 {
			return handleImportSymlinkEntry(
				rootDir,
				curPath,
				storeDir,
				srcInfo,
				lf,
				&candidates,
				linkFlags,
				&skippedManaged,
			)
		}

		if !d.IsDir() {
			return nil
		}

		if isDiscoverySkippedDir(d.Name()) {
			return filepath.SkipDir
		}

		hasMD, mdErr := dirHasSkillMD(curPath)
		if mdErr != nil {
			return mdErr
		}

		if !hasMD {
			return nil
		}

		cand, buildErr := buildDiscoveredSkill(rootDir, curPath, srcInfo, lf)
		if buildErr != nil {
			return buildErr
		}

		candidates = append(candidates, cand)

		return filepath.SkipDir
	})
	if walkErr != nil {
		return nil, nil, 0, fmt.Errorf("discover skills in %q: %w", rootDir, walkErr)
	}

	slices.SortFunc(candidates, func(a, b DiscoveredSkill) int {
		if c := cmp.Compare(a.RelSubpath, b.RelSubpath); c != 0 {
			return c
		}

		return cmp.Compare(a.StoreName, b.StoreName)
	})

	return candidates, linkFlags, skippedManaged, nil
}

// handleImportSymlinkEntry skips managed symlinks cleanly and discovers
// unmanaged symlinks pointing to directories containing SKILL.md.
func handleImportSymlinkEntry(
	rootDir, curPath, storeDir string,
	srcInfo DiscoverSourceInfo,
	lf *schema.LockFile,
	candidates *[]DiscoveredSkill,
	linkFlags map[string]bool,
	skippedManaged *int,
) error {
	kind, _, err := fsx.ClassifyTargetEntry(curPath, storeDir)
	if err != nil {
		return fmt.Errorf("classify %q: %w", curPath, err)
	}

	if isManagedEntryKind(kind) {
		*skippedManaged++

		return nil
	}

	stat, statErr := os.Stat(curPath)
	if statErr != nil {
		// Dangling or unreadable unmanaged symlinks are skipped during discovery.
		return nil //nolint:nilerr // unreadable unmanaged symlinks are non-fatal during discovery
	}

	if !stat.IsDir() {
		return nil
	}

	hasMD, mdErr := dirHasSkillMD(curPath)
	if mdErr != nil || !hasMD {
		return mdErr
	}

	cand, buildErr := buildDiscoveredSkill(rootDir, curPath, srcInfo, lf)
	if buildErr != nil {
		return buildErr
	}

	*candidates = append(*candidates, cand)
	linkFlags[curPath] = true

	return nil
}

// isManagedEntryKind reports whether kind is an ars-managed symlink.
func isManagedEntryKind(kind fsx.EntryKind) bool {
	return kind == fsx.EntryManaged ||
		kind == fsx.EntryManagedWrongDest ||
		kind == fsx.EntryManagedDangling
}

// selectImportCandidates selects all discovered skills by default, or filters
// by explicit --skill selectors when provided.
func selectImportCandidates(
	discovered []DiscoveredSkill,
	selectors []string,
	selectAll bool,
) ([]DiscoveredSkill, error) {
	if len(selectors) == 0 {
		return slices.Clone(discovered), nil
	}

	return SelectDiscoveredSkills(discovered, selectors, selectAll)
}

// validateMoveTargetsForSelected verifies every selected skill directory sits
// inside a configured project target when --move is enabled.
func validateMoveTargetsForSelected(
	selected []DiscoveredSkill,
	moveTargets *ImportMoveTargets,
	rawPath string,
) (map[string]string, error) {
	targets := make(map[string]string, len(selected))
	if moveTargets == nil {
		return targets, nil
	}

	for _, cand := range selected {
		target, ok := MatchPathInTargets(cand.AbsDir, moveTargets.TargetDirs)
		if !ok {
			return nil, &ImportMoveOutsideTargetError{
				Path:      rawPath,
				InProject: true,
				Targets:   moveTargets.Targets,
			}
		}

		targets[cand.AbsDir] = target
	}

	return targets, nil
}

// validateImportTrees checks path containment and symlink safety for every
// selected skill directory.
func validateImportTrees(selected []DiscoveredSkill) error {
	for _, cand := range selected {
		realDir, err := filepath.EvalSymlinks(cand.AbsDir)
		if err != nil {
			return fmt.Errorf("resolve skill directory %q: %w", cand.AbsDir, err)
		}

		if err := fsx.ValidateSkillTree(realDir); err != nil {
			return fmt.Errorf("validate skill %q: %w", cand.DirName, err)
		}
	}

	return nil
}

// confirmMoveGitTracked runs a single combined Git-tracking check across all
// selected skill directories under --move and gates on confirmation or --yes/--force.
func confirmMoveGitTracked(
	ctx context.Context,
	opts ImportOptions,
	moveTargets *ImportMoveTargets,
	selected []DiscoveredSkill,
) error {
	skipCheck := !opts.Move || opts.SkipProjectUpdate || moveTargets == nil || opts.DryRun || opts.Yes || opts.Force
	if skipCheck {
		return nil
	}

	tracked, err := findTrackedSkillPaths(ctx, moveTargets.ProjectRoot, selected)
	if err != nil || len(tracked) == 0 {
		return err
	}

	if opts.ConfirmGitTracked == nil {
		return &GitTrackedConfirmError{
			TrackedPaths: tracked,
			CommandHint:  fmt.Sprintf("ars import %s --move --yes", ShellQuoteArg(opts.Path)),
		}
	}

	return opts.ConfirmGitTracked(tracked)
}

// findTrackedSkillPaths returns Git-tracked relative paths among selected skills.
func findTrackedSkillPaths(ctx context.Context, projectRoot string, selected []DiscoveredSkill) ([]string, error) {
	repoRoot, inGit := gitx.RepoRoot(ctx, projectRoot)
	if !inGit {
		return nil, nil
	}

	relPaths := make([]string, 0, len(selected))
	canonRepo := fsx.CanonicalPath(repoRoot)

	for _, cand := range selected {
		canonSkill := fsx.CanonicalParentPath(cand.AbsDir)

		rel, err := filepath.Rel(canonRepo, canonSkill)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}

		relPaths = append(relPaths, filepath.ToSlash(rel))
	}

	if len(relPaths) == 0 {
		return nil, nil
	}

	tracked, err := gitx.TrackedPaths(ctx, repoRoot, relPaths)
	if err != nil {
		return nil, fmt.Errorf("check Git tracking: %w", err)
	}

	return tracked, nil
}

// buildImportPlan computes live store hashes, applies deduplication and
// conflict resolution, and returns the ordered per-skill plan.
func buildImportPlan(
	opts ImportOptions,
	lf *schema.LockFile,
	selected []DiscoveredSkill,
	linkFlags map[string]bool,
	selectedTargets map[string]string,
) ([]importPlanItem, error) {
	liveByName, liveByHash := computeLiveStoreHashes(opts.HomeDir, lf)
	reserved := BuildReservedStoreNames(opts.HomeDir, lf)

	if err := checkDuplicateImportNames(selected, opts.NameOverride); err != nil {
		return nil, err
	}

	plan := make([]importPlanItem, 0, len(selected))

	for _, cand := range selected {
		item, err := planSingleImportItem(
			opts,
			lf,
			cand,
			linkFlags[cand.AbsDir],
			selectedTargets[cand.AbsDir],
			liveByName,
			liveByHash,
			reserved,
		)
		if err != nil {
			return nil, err
		}

		plan = append(plan, item)
	}

	return plan, nil
}

// checkDuplicateImportNames ensures two selected skills in the same import
// batch do not normalize to the same store name.
func checkDuplicateImportNames(selected []DiscoveredSkill, nameOverride string) error {
	if nameOverride != "" {
		return nil
	}

	byName := make(map[string][]string, len(selected))

	for _, cand := range selected {
		if cand.NormalizeErr != nil {
			return fmt.Errorf(
				"cannot normalize skill directory %q: %w (pass --name <valid-name>)",
				cand.DirName,
				cand.NormalizeErr,
			)
		}

		label := cmp.Or(cand.RelSubpath, cand.DirName)
		byName[cand.StoreName] = append(byName[cand.StoreName], label)
	}

	for _, name := range slices.Sorted(maps.Keys(byName)) {
		if len(byName[name]) > 1 {
			return &DuplicateStoreNameError{
				StoreName: name,
				RelPaths:  byName[name],
			}
		}
	}

	return nil
}

// planSingleImportItem resolves deduplication, conflicts, and target naming
// for one skill in an import batch.
func planSingleImportItem(
	opts ImportOptions,
	lf *schema.LockFile,
	cand DiscoveredSkill,
	sourceIsLink bool,
	target string,
	liveByName map[string]string,
	liveByHash map[string]string,
	reserved map[string]struct{},
) (importPlanItem, error) {
	baseName := cand.StoreName
	if opts.NameOverride != "" {
		baseName = opts.NameOverride
	}

	if err := naming.ValidateSkillName(baseName); err != nil {
		return importPlanItem{}, &InvalidSkillNameError{Name: baseName, Err: err}
	}

	realDir, err := filepath.EvalSymlinks(cand.AbsDir)
	if err != nil {
		return importPlanItem{}, fmt.Errorf("resolve skill directory %q: %w", cand.AbsDir, err)
	}

	contentHash := cand.ContentHash
	if contentHash == "" {
		contentHash, err = fsx.HashSkillDir(realDir)
		if err != nil {
			return importPlanItem{}, fmt.Errorf("hash skill %q: %w", cand.DirName, err)
		}
	}

	srcPath := ""
	if !opts.Move && !opts.OmitSourcePath {
		srcPath = filepath.Clean(realDir)
	}

	item := importPlanItem{
		candidate:    cand,
		sourceIsLink: sourceIsLink,
		target:       target,
		finalName:    baseName,
		contentHash:  contentHash,
		sourcePath:   srcPath,
	}

	// Live-hash deduplication.
	if dedupName, ok := matchImportDedup(baseName, contentHash, opts.Move, liveByName, liveByHash); ok {
		item.finalName = dedupName
		item.status = ImportStatusDeduplicated
		item.existingKind = lf.Skills[dedupName].Kind

		return item, nil
	}

	// Check whether baseName already exists in store or lock.json.
	_, inLock := lf.Skills[baseName]
	_, statErr := os.Lstat(SkillStorePath(opts.HomeDir, baseName))
	existsOnDisk := statErr == nil

	if !inLock && !existsOnDisk {
		item.status = ImportStatusImported
		if baseName != cand.DirName {
			item.originalName = cand.DirName
		}

		reserved[baseName] = struct{}{}
		liveByName[baseName] = contentHash

		if _, exists := liveByHash[contentHash]; !exists {
			liveByHash[contentHash] = baseName
		}

		return item, nil
	}

	return resolveImportConflictItem(opts, lf, item, liveByName, liveByHash, reserved)
}

// matchImportDedup applies live-hash deduplication rules: outside --move any
// matching store entry deduplicates; under --move only a same-name match
// deduplicates so target symlink names never silently change.
func matchImportDedup(
	baseName, contentHash string,
	moveMode bool,
	liveByName, liveByHash map[string]string,
) (string, bool) {
	if contentHash == "" {
		return "", false
	}

	if existingHash, ok := liveByName[baseName]; ok && existingHash == contentHash {
		return baseName, true
	}

	if moveMode {
		return "", false
	}

	if existingName, ok := liveByHash[contentHash]; ok {
		return existingName, true
	}

	return "", false
}

// resolveImportConflictItem applies --on-conflict or interactive conflict
// resolution when baseName is already occupied with different content.
func resolveImportConflictItem(
	opts ImportOptions,
	lf *schema.LockFile,
	item importPlanItem,
	liveByName, liveByHash map[string]string,
	reserved map[string]struct{},
) (importPlanItem, error) {
	mode := opts.OnConflict
	chosenName := ""

	if mode == ConflictModeUnset {
		if opts.ResolveConflict != nil && !opts.DryRun {
			suggested := NextAvailableRename(item.finalName, reserved)
			existingKind := lf.Skills[item.finalName].Kind

			var err error

			mode, chosenName, err = opts.ResolveConflict(item.finalName, suggested, existingKind, reserved)
			if err != nil {
				return importPlanItem{}, err
			}
		} else {
			mode = ConflictSkip
		}
	}

	switch mode {
	case ConflictSkip:
		item.status = ImportStatusSkipped

		return item, nil

	case ConflictRename:
		return applyImportRename(item, chosenName, liveByName, liveByHash, reserved)

	case ConflictReplace:
		item.status = ImportStatusReplaced
		item.isReplace = true

		if item.finalName != item.candidate.DirName {
			item.originalName = item.candidate.DirName
		}

		prevHash := liveByName[item.finalName]
		if prevHash != "" && liveByHash[prevHash] == item.finalName {
			delete(liveByHash, prevHash)
		}

		liveByName[item.finalName] = item.contentHash

		if _, exists := liveByHash[item.contentHash]; !exists {
			liveByHash[item.contentHash] = item.finalName
		}

		return item, nil

	case ConflictModeUnset:
		return importPlanItem{}, &InvalidConflictModeError{Mode: string(mode)}

	default:
		return importPlanItem{}, &InvalidConflictModeError{Mode: string(mode)}
	}
}

// applyImportRename validates chosenName against reserved names and configures
// item as a renamed import.
func applyImportRename(
	item importPlanItem,
	chosenName string,
	liveByName, liveByHash map[string]string,
	reserved map[string]struct{},
) (importPlanItem, error) {
	if chosenName == "" {
		chosenName = NextAvailableRename(item.finalName, reserved)
	}

	if err := naming.ValidateSkillName(chosenName); err != nil {
		return importPlanItem{}, &InvalidSkillNameError{Name: chosenName, Err: err}
	}

	if _, used := reserved[chosenName]; used {
		return importPlanItem{}, &DuplicateStoreNameError{
			StoreName: chosenName,
			RelPaths:  []string{cmp.Or(item.candidate.RelSubpath, item.candidate.DirName)},
		}
	}

	item.finalName = chosenName
	item.originalName = item.candidate.DirName
	item.status = ImportStatusRenamed
	reserved[chosenName] = struct{}{}
	liveByName[chosenName] = item.contentHash

	if _, exists := liveByHash[item.contentHash]; !exists {
		liveByHash[item.contentHash] = chosenName
	}

	return item, nil
}

// computeLiveStoreHashes computes live content hashes for all existing skills
// in the store so IDE-edited local/authored skills are matched accurately.
func computeLiveStoreHashes(homeDir string, lf *schema.LockFile) (map[string]string, map[string]string) {
	byName := make(map[string]string)
	byHash := make(map[string]string)
	names := BuildReservedStoreNames(homeDir, lf)

	for _, name := range slices.Sorted(maps.Keys(names)) {
		storePath := SkillStorePath(homeDir, name)

		realPath, err := filepath.EvalSymlinks(storePath)
		if err != nil {
			continue
		}

		h, err := fsx.HashSkillDir(realPath)
		if err != nil || h == "" {
			continue
		}

		byName[name] = h
		if _, exists := byHash[h]; !exists {
			byHash[h] = name
		}
	}

	return byName, byHash
}

// BuildReservedStoreNames returns the set of all store names currently present
// in lock.json or on disk under ~/.ars/store/.
func BuildReservedStoreNames(homeDir string, lf *schema.LockFile) map[string]struct{} {
	reserved := make(map[string]struct{})

	if lf != nil {
		for name := range lf.Skills {
			reserved[name] = struct{}{}
		}
	}

	entries, err := os.ReadDir(StoreDir(homeDir))
	if err == nil {
		for _, e := range entries {
			reserved[e.Name()] = struct{}{}
		}
	}

	return reserved
}

// NextAvailableRename returns the first unused <base>-2, <base>-3, ... name.
func NextAvailableRename(base string, reserved map[string]struct{}) string {
	for n := 2; ; n++ {
		suffix := fmt.Sprintf("-%d", n)
		prefix := base

		if len(prefix)+len(suffix) > naming.MaxIdentifierLength {
			prefix = strings.TrimRight(prefix[:naming.MaxIdentifierLength-len(suffix)], "-")
		}

		cand := prefix + suffix
		if _, used := reserved[cand]; !used && naming.ValidateSkillName(cand) == nil {
			return cand
		}
	}
}

// finishImportDryRun populates planned actions and results without writing to disk.
func finishImportDryRun(
	opts ImportOptions,
	moveTargets *ImportMoveTargets,
	plan []importPlanItem,
	res ImportResult,
) (ImportResult, error) {
	importedNames := make([]string, 0, len(plan))

	for _, item := range plan {
		skillKind := schema.KindLocal
		if item.status == ImportStatusDeduplicated {
			skillKind = cmp.Or(item.existingKind, schema.KindLocal)
		}

		res.Skills = append(res.Skills, ImportSkillResult{
			Skill:        item.finalName,
			OriginalName: item.originalName,
			SourceDir:    item.candidate.AbsDir,
			Target:       item.target,
			Kind:         skillKind,
			Status:       item.status,
			ContentHash:  item.contentHash,
			SourcePath:   item.sourcePath,
		})

		if item.status == ImportStatusSkipped {
			res.SkippedCount++
			res.Warnings = append(
				res.Warnings,
				fmt.Sprintf("Skipped %q (already exists in store; use --on-conflict rename|replace)", item.finalName),
			)

			continue
		}

		importedNames = append(importedNames, item.finalName)
		res.Actions = append(res.Actions, buildImportAction(item))
	}

	if opts.Move && moveTargets != nil && len(importedNames) > 0 {
		for _, item := range plan {
			if item.status == ImportStatusSkipped {
				continue
			}

			for _, target := range moveTargets.Targets {
				res.SymlinkActions = append(res.SymlinkActions, MoveSymlinkAction{
					Kind:     "link",
					Target:   target + "/" + item.finalName,
					Skill:    item.finalName,
					LinkPath: filepath.Join(moveTargets.ProjectRoot, target, item.finalName),
					Detail:   fmt.Sprintf("link %s into %s", item.finalName, target),
				})
			}
		}

		res.Enabled = true
	}

	return res, nil
}

// buildImportAction returns a descriptive Action for a single planned item.
func buildImportAction(item importPlanItem) Action {
	switch item.status {
	case ImportStatusDeduplicated:
		return Action{
			Kind:   "deduplicate",
			Target: item.finalName,
			Detail: fmt.Sprintf("deduplicated %q to existing store entry %q", item.candidate.DirName, item.finalName),
		}
	case ImportStatusReplaced:
		return Action{
			Kind:   "import-replace",
			Target: item.finalName,
			Detail: fmt.Sprintf("replaced store skill %q from %s", item.finalName, item.candidate.AbsDir),
		}
	case ImportStatusRenamed:
		return Action{
			Kind:   "import-rename",
			Target: item.finalName,
			Detail: fmt.Sprintf("imported %q as %q from %s", item.candidate.DirName, item.finalName, item.candidate.AbsDir),
		}
	case ImportStatusSkipped:
		return Action{
			Kind:   "skip",
			Target: item.finalName,
			Detail: fmt.Sprintf("skipped %q (already exists in store)", item.finalName),
		}
	case ImportStatusImported:
		return Action{
			Kind:   "import",
			Target: item.finalName,
			Detail: fmt.Sprintf("imported %q from %s", item.finalName, item.candidate.AbsDir),
		}
	default:
		return Action{
			Kind:   "import",
			Target: item.finalName,
			Detail: fmt.Sprintf("imported %q from %s", item.finalName, item.candidate.AbsDir),
		}
	}
}

// captureImportSnapshots captures pre-lock store snapshots for every mutated
// item in plan so concurrent drift is caught immediately after locking.
func captureImportSnapshots(homeDir string, plan []importPlanItem) error {
	preLockLF, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		return fmt.Errorf("load lockfile: %w", err)
	}

	for i := range plan {
		if plan[i].status == ImportStatusSkipped || plan[i].status == ImportStatusDeduplicated {
			continue
		}

		snap, snapErr := CaptureStoreSnapshot(homeDir, plan[i].finalName, preLockLF, false)
		if snapErr != nil {
			return snapErr
		}

		plan[i].snapshot = snap
	}

	return nil
}

// stageImportPlan copies all skills that need store installation into a
// StageDir outside ~/.ars/.lock.
func stageImportPlan(homeDir string, plan []importPlanItem) (*StageDir, error) {
	needsStage := false

	for _, item := range plan {
		if item.status != ImportStatusSkipped && item.status != ImportStatusDeduplicated {
			needsStage = true

			break
		}
	}

	if !needsStage {
		return nil, nil
	}

	stage, err := NewStageDir(homeDir)
	if err != nil {
		return nil, err
	}

	for i := range plan {
		if plan[i].status == ImportStatusSkipped || plan[i].status == ImportStatusDeduplicated {
			continue
		}

		realSrc, err := filepath.EvalSymlinks(plan[i].candidate.AbsDir)
		if err != nil {
			_ = stage.Cleanup()

			return nil, fmt.Errorf("resolve skill directory %q: %w", plan[i].candidate.AbsDir, err)
		}

		dst := filepath.Join(stage.Path, fmt.Sprintf("%d-%s", i, plan[i].finalName))
		if err := fsx.CopyDirContained(realSrc, dst); err != nil {
			_ = stage.Cleanup()

			return nil, fmt.Errorf("stage skill %q: %w", plan[i].finalName, err)
		}

		plan[i].stagedDir = dst
	}

	return stage, nil
}

// commitImportUnderLock verifies snapshots and swaps each staged skill into
// the store while holding ~/.ars/.lock.
func commitImportUnderLock(
	opts ImportOptions,
	plan []importPlanItem,
	res ImportResult,
	now time.Time,
) (ImportResult, []string, []DeferredCleanup, error) {
	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return ImportResult{}, nil, nil, fmt.Errorf("reload lockfile: %w", err)
	}

	for _, item := range plan {
		if item.status == ImportStatusSkipped || item.status == ImportStatusDeduplicated {
			continue
		}

		if err := VerifyStoreSnapshot(opts.HomeDir, lf, item.snapshot); err != nil {
			return ImportResult{}, nil, nil, err
		}
	}

	nowStr := now.UTC().Format(time.RFC3339)
	importedNames := make([]string, 0, len(plan))
	deferred := make([]DeferredCleanup, 0, len(plan))

	for _, item := range plan {
		if item.status == ImportStatusSkipped {
			res.SkippedCount++
			res.Skills = append(res.Skills, ImportSkillResult{
				Skill:       item.finalName,
				SourceDir:   item.candidate.AbsDir,
				Target:      item.target,
				Status:      ImportStatusSkipped,
				ContentHash: item.contentHash,
			})
			res.Warnings = append(
				res.Warnings,
				fmt.Sprintf("Skipped %q (already exists in store; use --on-conflict rename|replace)", item.finalName),
			)

			continue
		}

		if item.status == ImportStatusDeduplicated {
			importedNames = append(importedNames, item.finalName)
			res.Skills = append(res.Skills, ImportSkillResult{
				Skill:       item.finalName,
				SourceDir:   item.candidate.AbsDir,
				Target:      item.target,
				Kind:        lf.Skills[item.finalName].Kind,
				Status:      ImportStatusDeduplicated,
				ContentHash: item.contentHash,
			})
			res.Actions = append(res.Actions, buildImportAction(item))

			continue
		}

		skillRes, swapWarnings, dc, err := swapImportedSkill(opts.HomeDir, item, lf, now, nowStr)
		if err != nil {
			return ImportResult{}, nil, deferred, err
		}

		deferred = append(deferred, dc)
		importedNames = append(importedNames, item.finalName)
		res.Skills = append(res.Skills, skillRes)
		res.Warnings = append(res.Warnings, swapWarnings...)
		res.Actions = append(res.Actions, buildImportAction(item))
	}

	return res, importedNames, deferred, nil
}

// swapImportedSkill executes SwapStoreEntry for one imported or replaced skill.
func swapImportedSkill(
	homeDir string,
	item importPlanItem,
	lf *schema.LockFile,
	now time.Time,
	nowStr string,
) (ImportSkillResult, []string, DeferredCleanup, error) {
	newEntry := schema.LockEntry{
		Kind:         schema.KindLocal,
		SourcePath:   item.sourcePath,
		ContentHash:  item.contentHash,
		OriginalName: item.originalName,
		InstalledAt:  nowStr,
		UpdatedAt:    nowStr,
	}

	var existingEntry *schema.LockEntry
	if prev, ok := lf.Skills[item.finalName]; ok {
		existingEntry = new(prev)
	}

	var backupReason schema.BackupReason
	if item.isReplace {
		backupReason = schema.ReasonImportReplace
	}

	swapRes, err := SwapStoreEntry(SwapRequest{
		HomeDir:       homeDir,
		Skill:         item.finalName,
		StagedDir:     item.stagedDir,
		TargetKind:    schema.KindLocal,
		BackupReason:  backupReason,
		ExistingEntry: existingEntry,
		NewEntry:      newEntry,
		Now:           now,
	}, lf)
	if err != nil {
		return ImportSkillResult{}, nil, DeferredCleanup{}, err
	}

	return ImportSkillResult{
		Skill:           item.finalName,
		OriginalName:    item.originalName,
		SourceDir:       item.candidate.AbsDir,
		Target:          item.target,
		Kind:            schema.KindLocal,
		Status:          item.status,
		BackupTimestamp: swapRes.BackupTimestamp,
		ContentHash:     item.contentHash,
		SourcePath:      item.sourcePath,
	}, swapRes.Warnings, swapRes.Deferred, nil
}
