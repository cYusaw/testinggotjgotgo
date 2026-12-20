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
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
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
	EnableResult        *project.ActivateResult
	OutsideProjectHint  string
	WorktreeWarning     string
	ExcludeSkippedNoGit bool
	Actions             []Action
	SymlinkActions      []project.SymlinkAction
	Conflicts           []project.SymlinkConflict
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

// moveProjectContext carries validated project metadata when --move is active.
type moveProjectContext struct {
	projectRoot  string
	manifestPath string
	manifest     *schema.Manifest
	targetDirs   map[string]string // normTarget -> canonical abs path
	targets      []string
}

// Import discovers and imports local skills from opts.Path into the ars store.
func Import(ctx context.Context, opts ImportOptions) (ImportResult, error) {
	if err := validateImportOptions(opts); err != nil {
		return ImportResult{}, err
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	absPath, err := resolveImportInputPath(opts.Path, opts.Cwd)
	if err != nil {
		return ImportResult{}, err
	}

	moveCtx, err := prepareMoveContext(opts, absPath)
	if err != nil {
		return ImportResult{}, err
	}

	res := newImportResult(opts)

	plan, done, err := prepareImportPlan(ctx, opts, absPath, moveCtx, &res)
	if err != nil || done {
		return res, err
	}

	if opts.DryRun {
		return finishImportDryRun(opts, moveCtx, plan, res)
	}

	return commitImportPlan(ctx, opts, moveCtx, plan, res, nowFn)
}

// newImportResult constructs an initialized ImportResult with non-nil slices.
func newImportResult(opts ImportOptions) ImportResult {
	return ImportResult{
		DryRun:         opts.DryRun,
		Moved:          opts.Move,
		Skills:         make([]ImportSkillResult, 0),
		Actions:        make([]Action, 0),
		SymlinkActions: make([]project.SymlinkAction, 0),
		Conflicts:      make([]project.SymlinkConflict, 0),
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
	moveCtx *moveProjectContext,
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

	selectedTargets, err := validateMoveTargetsForSelected(selected, moveCtx, opts.Path)
	if err != nil {
		return nil, false, err
	}

	if err := validateImportTrees(selected); err != nil {
		return nil, false, err
	}

	if err := confirmMoveGitTracked(ctx, opts, moveCtx, selected); err != nil {
		return nil, false, err
	}

	plan, err := buildImportPlan(opts, lf, selected, linkFlags, selectedTargets)
	if err != nil {
		return nil, false, err
	}

	return plan, false, nil
}

// validateImportOptions checks upfront flag validity for Import.
func validateImportOptions(opts ImportOptions) error {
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

// resolveImportInputPath resolves opts.Path relative to cwd and verifies it
// exists.
func resolveImportInputPath(rawPath, cwd string) (string, error) {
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

// prepareMoveContext resolves project root and target directories when --move
// is active and project updates are not delegated to a caller.
func prepareMoveContext(opts ImportOptions, absPath string) (*moveProjectContext, error) {
	if !opts.Move || opts.SkipProjectUpdate {
		return nil, nil
	}

	root, err := resolveMoveProjectRoot(opts)
	if err != nil {
		return nil, err
	}

	manifestPath := filepath.Join(root, project.ManifestFilename)

	manifest, err := schema.LoadManifest(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("load manifest: %w", err)
	}

	targetDirs := make(map[string]string, len(manifest.Targets))
	for _, t := range manifest.Targets {
		norm, absTarget, err := project.ResolveContainedTargetDir(root, t)
		if err != nil {
			return nil, err
		}

		targetDirs[norm] = canonicalizeExistingOrParent(absTarget)
	}

	mctx := &moveProjectContext{
		projectRoot:  root,
		manifestPath: manifestPath,
		manifest:     manifest,
		targetDirs:   targetDirs,
		targets:      slices.Clone(manifest.Targets),
	}

	if _, ok := matchPathInTargets(absPath, mctx.targetDirs); !ok {
		return nil, &ImportMoveOutsideTargetError{
			Path:      opts.Path,
			InProject: true,
			Targets:   mctx.targets,
		}
	}

	return mctx, nil
}

// resolveMoveProjectRoot finds the enclosing project root for --move imports.
func resolveMoveProjectRoot(opts ImportOptions) (string, error) {
	if opts.ProjectRoot != "" {
		return opts.ProjectRoot, nil
	}

	base := opts.Cwd
	if base == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get working directory: %w", err)
		}

		base = wd
	}

	found, err := project.FindProjectRoot(base)
	if err != nil {
		if errors.Is(err, project.ErrNotInProject) {
			return "", &ImportMoveOutsideTargetError{Path: opts.Path, InProject: false}
		}

		return "", err
	}

	return found, nil
}

// canonicalizeExistingOrParent resolves symlinks on path or its deepest
// existing ancestor so target containment checks are stable across symlinked
// temp roots.
func canonicalizeExistingOrParent(path string) string {
	cleaned := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}

	parent := filepath.Dir(cleaned)
	if parent != cleaned {
		if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Join(resolvedParent, filepath.Base(cleaned))
		}
	}

	return cleaned
}

// matchPathInTargets reports which normalized target directory contains absPath
// (either equal to the target directory or strictly nested within it).
func matchPathInTargets(absPath string, targetDirs map[string]string) (string, bool) {
	cand := canonicalizeParentOnly(absPath)

	for _, target := range slices.Sorted(maps.Keys(targetDirs)) {
		tDir := targetDirs[target]
		if cand == tDir || strings.HasPrefix(cand, tDir+string(filepath.Separator)) {
			return target, true
		}
	}

	return "", false
}

// canonicalizeParentOnly canonicalizes the parent directory of path without
// dereferencing path itself, preserving symlink leaf identity.
func canonicalizeParentOnly(path string) string {
	cleaned := filepath.Clean(path)
	parent := filepath.Dir(cleaned)

	if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
		return filepath.Join(resolvedParent, filepath.Base(cleaned))
	}

	return cleaned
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
	moveCtx *moveProjectContext,
	rawPath string,
) (map[string]string, error) {
	targets := make(map[string]string, len(selected))
	if moveCtx == nil {
		return targets, nil
	}

	for _, cand := range selected {
		target, ok := matchPathInTargets(cand.AbsDir, moveCtx.targetDirs)
		if !ok {
			return nil, &ImportMoveOutsideTargetError{
				Path:      rawPath,
				InProject: true,
				Targets:   moveCtx.targets,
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
	moveCtx *moveProjectContext,
	selected []DiscoveredSkill,
) error {
	skipCheck := !opts.Move || opts.SkipProjectUpdate || moveCtx == nil || opts.DryRun || opts.Yes || opts.Force
	if skipCheck {
		return nil
	}

	tracked, err := findTrackedSkillPaths(ctx, moveCtx.projectRoot, selected)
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
	canonRepo := canonicalizeExistingOrParent(repoRoot)

	for _, cand := range selected {
		canonSkill := canonicalizeParentOnly(cand.AbsDir)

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
	reserved := buildReservedStoreNames(opts.HomeDir, lf)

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
			suggested := nextAvailableRename(item.finalName, reserved)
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
		chosenName = nextAvailableRename(item.finalName, reserved)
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
	names := buildReservedStoreNames(homeDir, lf)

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

// buildReservedStoreNames returns the set of all store names currently present
// in lock.json or on disk under ~/.ars/store/.
func buildReservedStoreNames(homeDir string, lf *schema.LockFile) map[string]struct{} {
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

// nextAvailableRename returns the first unused <base>-2, <base>-3, ... name.
func nextAvailableRename(base string, reserved map[string]struct{}) string {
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
	moveCtx *moveProjectContext,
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

	if opts.Move && moveCtx != nil && len(importedNames) > 0 {
		for _, item := range plan {
			if item.status == ImportStatusSkipped {
				continue
			}

			for _, target := range moveCtx.targets {
				res.SymlinkActions = append(res.SymlinkActions, project.SymlinkAction{
					Kind:     "link",
					Target:   target + "/" + item.finalName,
					Skill:    item.finalName,
					LinkPath: filepath.Join(moveCtx.projectRoot, target, item.finalName),
					Detail:   fmt.Sprintf("link %s into %s", item.finalName, target),
				})
			}
		}

		res.Enabled = true
	} else if opts.Enable && !opts.Move && len(importedNames) > 0 {
		res = applyImportEnableDryRun(opts, importedNames, res)
	}

	return res, nil
}

// applyImportEnableDryRun previews --enable activation for dry-run imports.
func applyImportEnableDryRun(
	opts ImportOptions,
	skills []string,
	res ImportResult,
) ImportResult {
	root := opts.ProjectRoot
	if root == "" {
		found, err := project.FindProjectRoot(cmp.Or(opts.Cwd, "."))
		if err != nil {
			res.OutsideProjectHint = fmt.Sprintf(
				"Run 'ars init && ars enable %s' inside a project to enable imported skills",
				strings.Join(skills, " "),
			)

			return res
		}

		root = found
	}

	res.Enabled = true
	res.Actions = append(res.Actions, Action{
		Kind:   "enable",
		Target: root,
		Detail: fmt.Sprintf("enable %s in %s", strings.Join(skills, ", "), root),
	})

	return res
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

// commitImportPlan stages copies outside ~/.ars/.lock, acquires the lock,
// verifies snapshots, swaps entries into the store, and performs --move or
// --enable project updates.
func commitImportPlan(
	ctx context.Context,
	opts ImportOptions,
	moveCtx *moveProjectContext,
	plan []importPlanItem,
	res ImportResult,
	nowFn func() time.Time,
) (ImportResult, error) {
	stageDir, err := stageImportPlan(opts.HomeDir, plan)
	if err != nil {
		return ImportResult{}, err
	}

	if stageDir != nil {
		defer func() { _ = stageDir.Cleanup() }()
	}

	if err := captureImportSnapshots(opts.HomeDir, plan); err != nil {
		return ImportResult{}, err
	}

	if opts.BeforeLockHook != nil {
		if err := opts.BeforeLockHook(); err != nil {
			return ImportResult{}, err
		}
	}

	res, importedNames, err := executeImportLocked(ctx, opts, moveCtx, plan, res, nowFn())
	if err != nil {
		return ImportResult{}, err
	}

	if opts.Enable && !opts.Move && !opts.SkipProjectUpdate && len(importedNames) > 0 {
		if err := applyImportEnable(ctx, opts, importedNames, &res, nowFn()); err != nil {
			return ImportResult{}, err
		}
	}

	return res, nil
}

// executeImportLocked acquires the library lock, commits staged store entries,
// applies --move project updates when active, and releases the lock.
func executeImportLocked(
	ctx context.Context,
	opts ImportOptions,
	moveCtx *moveProjectContext,
	plan []importPlanItem,
	res ImportResult,
	now time.Time,
) (ImportResult, []string, error) {
	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "import")
	if err != nil {
		return ImportResult{}, nil, err
	}

	unlocked := false

	defer func() {
		if !unlocked {
			_ = lock.Unlock()
		}
	}()

	moveActive := shouldApplyImportMoveUpdates(opts, moveCtx)
	if moveActive && hasNonSkippedPlanItems(plan) {
		if err := preflightMoveWritableAndSymlinks(moveCtx); err != nil {
			return ImportResult{}, nil, err
		}
	}

	res, importedNames, err := commitImportUnderLock(opts, plan, res, now)
	if err != nil {
		return ImportResult{}, nil, err
	}

	if moveActive {
		if err := applyImportMoveUpdates(ctx, opts, moveCtx, plan, importedNames, &res, now); err != nil {
			return ImportResult{}, nil, err
		}
	}

	if err := lock.Unlock(); err != nil {
		return ImportResult{}, nil, fmt.Errorf("unlock library: %w", err)
	}

	unlocked = true

	return res, importedNames, nil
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
) (ImportResult, []string, error) {
	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return ImportResult{}, nil, fmt.Errorf("reload lockfile: %w", err)
	}

	cfg, err := schema.LoadConfig(ConfigFilePath(opts.HomeDir))
	if err != nil {
		return ImportResult{}, nil, fmt.Errorf("load config: %w", err)
	}

	for _, item := range plan {
		if item.status == ImportStatusSkipped || item.status == ImportStatusDeduplicated {
			continue
		}

		if err := VerifyStoreSnapshot(opts.HomeDir, lf, item.snapshot); err != nil {
			return ImportResult{}, nil, err
		}
	}

	nowStr := now.UTC().Format(time.RFC3339)
	importedNames := make([]string, 0, len(plan))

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

		skillRes, swapWarnings, err := swapImportedSkill(opts.HomeDir, item, lf, cfg, now, nowStr)
		if err != nil {
			return ImportResult{}, nil, err
		}

		importedNames = append(importedNames, item.finalName)
		res.Skills = append(res.Skills, skillRes)
		res.Warnings = append(res.Warnings, swapWarnings...)
		res.Actions = append(res.Actions, buildImportAction(item))
	}

	return res, importedNames, nil
}

// swapImportedSkill executes SwapStoreEntry for one imported or replaced skill.
func swapImportedSkill(
	homeDir string,
	item importPlanItem,
	lf *schema.LockFile,
	cfg *schema.Config,
	now time.Time,
	nowStr string,
) (ImportSkillResult, []string, error) {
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
		return ImportSkillResult{}, nil, err
	}

	var affected []string

	if item.isReplace {
		var refErr error

		affected, refErr = project.ReferencingProjects(homeDir, item.finalName, cfg)
		if refErr != nil {
			swapRes.Warnings = append(
				swapRes.Warnings,
				fmt.Sprintf("Could not check projects referencing %q: %v", item.finalName, refErr),
			)
		}
	}

	return ImportSkillResult{
		Skill:            item.finalName,
		OriginalName:     item.originalName,
		SourceDir:        item.candidate.AbsDir,
		Target:           item.target,
		Kind:             schema.KindLocal,
		Status:           item.status,
		BackupTimestamp:  swapRes.BackupTimestamp,
		ContentHash:      item.contentHash,
		SourcePath:       item.sourcePath,
		AffectedProjects: affected,
	}, swapRes.Warnings, nil
}

// applyImportMoveUpdates removes original moved directories, updates ars.json,
// links skills across all project targets, refreshes Git hygiene, and updates
// projects.json while holding ~/.ars/.lock.
func applyImportMoveUpdates(
	ctx context.Context,
	opts ImportOptions,
	moveCtx *moveProjectContext,
	plan []importPlanItem,
	importedNames []string,
	res *ImportResult,
	now time.Time,
) error {
	if len(importedNames) == 0 {
		return nil
	}

	cfg, lf, manifest, err := preflightMoveUpdateState(opts.HomeDir, moveCtx)
	if err != nil {
		return err
	}

	stashed, err := stashMovedOriginals(plan)
	if err != nil {
		return err
	}

	committed := false

	defer func() {
		if !committed {
			restoreStashedOriginals(stashed)
		}
	}()

	addSkillsToManifest(manifest, cfg, importedNames)

	resolved := project.ResolveActive(manifest, cfg)
	if err := project.SyncManifestSources(manifest, resolved.Active, lf); err != nil {
		return err
	}

	if err := schema.SaveManifest(moveCtx.manifestPath, opts.HomeDir, manifest); err != nil {
		return fmt.Errorf("save manifest: %w", err)
	}

	linkRes, err := project.LinkSkillsToTargets(
		moveCtx.projectRoot,
		opts.HomeDir,
		manifest.Targets,
		resolved.Active,
		false,
	)
	if err != nil {
		return err
	}

	res.SymlinkActions = append(res.SymlinkActions, linkRes.Actions...)
	res.Conflicts = append(res.Conflicts, linkRes.Conflicts...)
	res.Enabled = true

	effectiveMode, _ := project.ResolveIgnoreMode(manifest, cfg)

	hygieneRes, err := project.RefreshGitHygiene(
		ctx,
		moveCtx.projectRoot,
		manifest.Targets,
		resolved.Active,
		effectiveMode,
		false,
	)
	if err != nil {
		return err
	}

	res.SymlinkActions = append(res.SymlinkActions, hygieneRes.Actions...)
	res.WorktreeWarning = hygieneRes.WorktreeWarning
	res.ExcludeSkippedNoGit = hygieneRes.ExcludeSkippedNoGit

	if err := project.RegisterProject(opts.HomeDir, moveCtx.projectRoot, now); err != nil {
		return err
	}

	committed = true

	res.Warnings = append(res.Warnings, cleanupStashedOriginals(stashed)...)

	return nil
}

// shouldApplyImportMoveUpdates reports whether --move project updates should run.
func shouldApplyImportMoveUpdates(opts ImportOptions, moveCtx *moveProjectContext) bool {
	return opts.Move && moveCtx != nil && !opts.SkipProjectUpdate
}

// hasNonSkippedPlanItems reports whether at least one item in plan will be
// imported, deduplicated, renamed, or replaced.
func hasNonSkippedPlanItems(plan []importPlanItem) bool {
	for _, item := range plan {
		if item.status != ImportStatusSkipped {
			return true
		}
	}

	return false
}

// preflightMoveWritableAndSymlinks checks manifest writability and symlink
// capability before mutating the store during --move.
func preflightMoveWritableAndSymlinks(moveCtx *moveProjectContext) error {
	if err := schema.CheckManifestWritable(moveCtx.manifestPath); err != nil {
		return fmt.Errorf("check manifest writable: %w", err)
	}

	if err := fsx.CheckSymlinkCapability(moveCtx.projectRoot); err != nil {
		return err
	}

	return nil
}

// preflightMoveUpdateState checks manifest writability and symlink capability
// and reloads config, lockfile, and manifest before removing moved originals.
func preflightMoveUpdateState(
	homeDir string,
	moveCtx *moveProjectContext,
) (*schema.Config, *schema.LockFile, *schema.Manifest, error) {
	if err := preflightMoveWritableAndSymlinks(moveCtx); err != nil {
		return nil, nil, nil, err
	}

	cfg, err := schema.LoadConfig(ConfigFilePath(homeDir))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load config: %w", err)
	}

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load lockfile: %w", err)
	}

	manifest, err := schema.LoadManifest(moveCtx.manifestPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("reload manifest: %w", err)
	}

	return cfg, lf, manifest, nil
}

// stashedOriginal records a moved-aside skill directory or unlinked symlink
// so it can be restored if post-swap project updates fail.
type stashedOriginal struct {
	origPath   string
	backupPath string
	isLink     bool
	linkTarget string
}

// stashMovedOriginals moves each non-skipped original directory aside on the
// same filesystem (or records and unlinks symlinks) so failures can restore them.
func stashMovedOriginals(plan []importPlanItem) ([]stashedOriginal, error) {
	stashed := make([]stashedOriginal, 0, len(plan))

	for _, item := range plan {
		if item.status == ImportStatusSkipped {
			continue
		}

		entry, err := stashSingleOriginal(item.candidate.AbsDir, item.sourceIsLink)
		if err != nil {
			restoreStashedOriginals(stashed)

			return nil, err
		}

		stashed = append(stashed, entry)
	}

	return stashed, nil
}

// stashSingleOriginal reversibly moves aside one directory or unlinks one symlink.
func stashSingleOriginal(absDir string, isLink bool) (stashedOriginal, error) {
	if isLink {
		target, err := os.Readlink(absDir)
		if err != nil {
			return stashedOriginal{}, fmt.Errorf("read moved skill symlink %q: %w", absDir, err)
		}

		if err := fsx.UnlinkOnly(absDir); err != nil {
			return stashedOriginal{}, fmt.Errorf("unlink moved skill symlink %q: %w", absDir, err)
		}

		return stashedOriginal{origPath: absDir, isLink: true, linkTarget: target}, nil
	}

	backupDir, err := os.MkdirTemp(filepath.Dir(absDir), ".ars-move-bak-*")
	if err != nil {
		return stashedOriginal{}, fmt.Errorf("create move backup dir for %q: %w", absDir, err)
	}

	backupPath := filepath.Join(backupDir, filepath.Base(absDir))
	if err := os.Rename(absDir, backupPath); err != nil {
		_ = os.RemoveAll(backupDir)

		return stashedOriginal{}, fmt.Errorf("move aside original skill directory %q: %w", absDir, err)
	}

	return stashedOriginal{origPath: absDir, backupPath: backupPath}, nil
}

// restoreStashedOriginals best-effort restores previously stashed originals.
func restoreStashedOriginals(stashed []stashedOriginal) {
	for _, s := range slices.Backward(stashed) {
		if s.isLink {
			_ = os.Symlink(s.linkTarget, s.origPath)

			continue
		}

		if err := os.Rename(s.backupPath, s.origPath); err == nil {
			_ = os.RemoveAll(filepath.Dir(s.backupPath))
		}
	}
}

// cleanupStashedOriginals permanently deletes backed-up originals after commit
// and returns warnings for any backup directories that could not be removed.
func cleanupStashedOriginals(stashed []stashedOriginal) []string {
	var warnings []string

	for _, s := range stashed {
		if s.isLink || s.backupPath == "" {
			continue
		}

		bakDir := filepath.Dir(s.backupPath)
		if err := os.RemoveAll(bakDir); err != nil {
			warnings = append(warnings, fmt.Sprintf("could not remove temporary move backup %s: %v", bakDir, err))
		}
	}

	return warnings
}

// addSkillsToManifest activates skills in manifest, unmuting profile-provided
// skills instead of redundantly adding them to enabled.
func addSkillsToManifest(m *schema.Manifest, cfg *schema.Config, skills []string) {
	prov := project.SkillProfileProvenance(m, cfg)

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

// applyImportEnable enables imported skills in the current project when
// --enable is passed without --move.
func applyImportEnable(
	ctx context.Context,
	opts ImportOptions,
	skills []string,
	res *ImportResult,
	now time.Time,
) error {
	root := opts.ProjectRoot
	if root == "" {
		found, err := project.FindProjectRoot(cmp.Or(opts.Cwd, "."))
		if err != nil {
			if errors.Is(err, project.ErrNotInProject) {
				res.OutsideProjectHint = fmt.Sprintf(
					"Run 'ars init && ars enable %s' inside a project to enable imported skills",
					strings.Join(skills, " "),
				)

				return nil
			}

			return err
		}

		root = found
	}

	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "import")
	if err != nil {
		return err
	}

	defer func() { _ = lock.Unlock() }()

	actRes, err := project.Enable(ctx, project.ActivateOptions{
		HomeDir:     opts.HomeDir,
		ProjectRoot: root,
		Skills:      skills,
		DryRun:      opts.DryRun,
		Now:         now,
	})
	if err != nil {
		return err
	}

	res.Enabled = true
	res.EnableResult = &actRes
	res.SymlinkActions = append(res.SymlinkActions, actRes.Actions...)
	res.Conflicts = append(res.Conflicts, actRes.Conflicts...)
	res.WorktreeWarning = actRes.WorktreeWarning
	res.ExcludeSkippedNoGit = actRes.ExcludeSkippedNoGit

	return nil
}
