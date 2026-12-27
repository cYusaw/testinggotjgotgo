// File sync.go implements "ars sync" (--fetch, --prune, --apply,
// --refresh-snapshots, --all-projects), enforcing pre-flight manifest source
// validation, single combined remote safety review before any mutations,
// cross-project source deduplication/conflict detection, and idempotent target
// reconciliation.

package syncer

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
	"sync"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
	"github.com/not-lucky/ars/internal/storelock"
)

// ProjectSyncStatus represents the per-project outcome in SyncResult.
type ProjectSyncStatus string

const (
	// ProjectStatusSynced indicates reconciliation completed cleanly.
	ProjectStatusSynced ProjectSyncStatus = "synced"
	// ProjectStatusSkipped indicates a registered project path was missing or unreadable.
	ProjectStatusSkipped ProjectSyncStatus = "skipped"
	// ProjectStatusConflict indicates unmanaged conflicts, missing skills, or source conflicts.
	ProjectStatusConflict ProjectSyncStatus = "conflict"
	// ProjectStatusError indicates a runtime error reconciling the project.
	ProjectStatusError ProjectSyncStatus = "error"
)

// SyncAction records one planned or applied mutation during Sync.
type SyncAction struct {
	Kind    string
	Target  string
	Detail  string
	Project string
}

// ProjectSyncResult reports the reconciliation outcome for one project.
type ProjectSyncResult struct {
	Path                string
	Status              ProjectSyncStatus
	Detail              string
	Actions             []SyncAction
	Conflicts           []project.SymlinkConflict
	MissingFetchable    []string
	MissingUnfetchable  []string
	StaleCount          int
	ProfileDrifts       []project.ProfileDrift
	WorktreeWarning     string
	ExcludeSkippedNoGit bool
	Warnings            []string
	Errors              []string
}

// SyncOptions configures a Sync operation.
type SyncOptions struct {
	HomeDir          string
	ProjectRoot      string
	Fetch            bool
	Prune            bool
	Apply            bool
	RefreshSnapshots bool
	AllProjects      bool
	Yes              bool
	DryRun           bool
	Now              func() time.Time
	ReviewRemote     func(reviews []library.RemoteReviewSummary) error
	FetchFunc        library.FetchFunc
	BeforeLockHook   func() error
}

// SyncResult summarizes the outcome of Sync across one or all projects.
type SyncResult struct {
	DryRun          bool
	AllProjects     bool
	EmptyRegistry   bool
	Projects        []ProjectSyncResult
	Actions         []SyncAction
	Warnings        []string
	Errors          []string
	HasFindings     bool
	HasRuntimeError bool
}

// syncProjectTarget holds a loaded project ready for reconciliation.
type syncProjectTarget struct {
	root         string
	manifestPath string
	manifest     *schema.Manifest
}

// desiredFetch represents a validated missing skill to fetch from a manifest
// sources entry.
type desiredFetch struct {
	skill        string
	repoURL      string
	canonicalURL string
	subpath      string
	ref          string
	pinned       bool
	projects     []string
}

// stagedFetch holds a fetched and validated skill ready to commit under lock.
type stagedFetch struct {
	desired      desiredFetch
	resolvedRef  string
	commit       string
	originalName string
	contentHash  string
	stagedDir    string
	snapshot     library.StoreSnapshot
	review       library.ReviewedSkill
}

// Sync reconciles target symlinks, optional remote fetches, optional stale
// symlink pruning, optional snapshot/source refresh, Git hygiene, and
// projects.json for a single project or all registered projects.
func Sync(ctx context.Context, opts SyncOptions) (SyncResult, error) {
	cfg, lf, nowFn, fetchFn, err := loadSyncDefaults(opts)
	if err != nil {
		return SyncResult{}, err
	}

	doFetch := opts.Fetch || opts.Apply
	doPrune := opts.Prune || opts.Apply
	res := newSyncResult(opts)

	targets, skipped, emptyReg, err := loadSyncTargets(opts)
	if err != nil {
		return SyncResult{}, err
	}

	if emptyReg {
		res.EmptyRegistry = true

		return res, nil
	}

	res.Projects = append(res.Projects, skipped...)
	for _, s := range skipped {
		res.Warnings = append(res.Warnings, s.Warnings...)
	}

	if len(targets) == 0 {
		return res, nil
	}

	staged, stageCleanup, conflictProjects, err := preflightSyncFetches(
		ctx,
		opts,
		doFetch,
		targets,
		cfg,
		lf,
		fetchFn,
		&res,
	)
	if stageCleanup != nil {
		defer stageCleanup()
	}

	if err != nil {
		return SyncResult{}, err
	}

	if opts.BeforeLockHook != nil && !opts.DryRun {
		if err := opts.BeforeLockHook(); err != nil {
			return SyncResult{}, err
		}
	}

	return commitSync(
		ctx,
		opts,
		doPrune,
		targets,
		cfg,
		lf,
		staged,
		conflictProjects,
		res,
		nowFn(),
	)
}

// loadSyncDefaults validates HomeDir, resolves default callbacks, and loads
// config.json and lock.json.
func loadSyncDefaults(opts SyncOptions) (*schema.Config, *schema.LockFile, func() time.Time, library.FetchFunc, error) {
	if opts.HomeDir == "" {
		return nil, nil, nil, nil, errors.New("home directory must not be empty")
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	fetchFn := opts.FetchFunc
	if fetchFn == nil {
		fetchFn = gitx.Fetch
	}

	cfg, err := schema.LoadConfig(library.ConfigFilePath(opts.HomeDir))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("load config: %w", err)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(opts.HomeDir))
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("load lockfile: %w", err)
	}

	return cfg, lf, nowFn, fetchFn, nil
}

// newSyncResult returns a SyncResult with initialized non-nil slices.
func newSyncResult(opts SyncOptions) SyncResult {
	return SyncResult{
		DryRun:      opts.DryRun,
		AllProjects: opts.AllProjects,
		Projects:    make([]ProjectSyncResult, 0),
		Actions:     make([]SyncAction, 0),
		Warnings:    make([]string, 0),
		Errors:      make([]string, 0),
	}
}

// loadSyncTargets loads either the single project at opts.ProjectRoot or all
// valid registered projects from projects.json.
func loadSyncTargets(opts SyncOptions) ([]syncProjectTarget, []ProjectSyncResult, bool, error) {
	if !opts.AllProjects {
		if opts.ProjectRoot == "" {
			return nil, nil, false, project.ErrNotInProject
		}

		manifestPath := filepath.Join(opts.ProjectRoot, project.ManifestFilename)

		m, err := schema.LoadManifest(manifestPath)
		if err != nil {
			return nil, nil, false, fmt.Errorf("load manifest: %w", err)
		}

		return []syncProjectTarget{{
			root:         opts.ProjectRoot,
			manifestPath: manifestPath,
			manifest:     m,
		}}, nil, false, nil
	}

	pf, err := schema.LoadProjectsFile(filepath.Join(opts.HomeDir, project.ProjectsFilename))
	if err != nil {
		return nil, nil, false, fmt.Errorf("load projects registry: %w", err)
	}

	if len(pf.Projects) == 0 {
		return nil, nil, true, nil
	}

	targets := make([]syncProjectTarget, 0, len(pf.Projects))
	skipped := make([]ProjectSyncResult, 0)

	for _, root := range slices.Sorted(maps.Keys(pf.Projects)) {
		manifestPath := filepath.Join(root, project.ManifestFilename)

		m, loadErr := schema.LoadManifest(manifestPath)
		if loadErr != nil {
			if errors.Is(loadErr, schema.ErrUnsupportedSchemaVersion) {
				return nil, nil, false, loadErr
			}

			warn := fmt.Sprintf(
				"Skipping registered project %s (%v) — run 'ars doctor --fix' to clean stale entries",
				root,
				loadErr,
			)
			skipped = append(skipped, ProjectSyncResult{
				Path:     root,
				Status:   ProjectStatusSkipped,
				Detail:   loadErr.Error(),
				Actions:  make([]SyncAction, 0),
				Warnings: []string{warn},
				Errors:   make([]string, 0),
			})

			continue
		}

		targets = append(targets, syncProjectTarget{
			root:         root,
			manifestPath: manifestPath,
			manifest:     m,
		})
	}

	return targets, skipped, false, nil
}

// preflightSyncFetches validates manifest sources, detects cross-project
// incompatibilities, fetches missing remote skills outside ~/.ars/.lock, and
// runs the single combined remote safety review BEFORE any mutations occur.
func preflightSyncFetches(
	ctx context.Context,
	opts SyncOptions,
	doFetch bool,
	targets []syncProjectTarget,
	cfg *schema.Config,
	lf *schema.LockFile,
	fetchFn library.FetchFunc,
	res *SyncResult,
) ([]stagedFetch, func(), map[string]bool, error) {
	conflictProjects := make(map[string]bool)
	if !doFetch {
		return nil, nil, conflictProjects, nil
	}

	desired, err := collectDesiredFetches(opts.HomeDir, targets, cfg, conflictProjects, res)
	if err != nil {
		return nil, nil, nil, err
	}

	if len(desired) == 0 {
		return nil, nil, conflictProjects, nil
	}

	if !opts.DryRun && !opts.Yes && opts.ReviewRemote == nil {
		return nil, nil, nil, &library.RemoteReviewRequiredError{
			Hint: buildSyncRerunHint(opts),
		}
	}

	staged, reviews, cleanup, err := fetchAndStageSkills(ctx, opts, desired, lf, fetchFn)
	if err != nil {
		return nil, cleanup, nil, err
	}

	if !opts.DryRun && !opts.Yes {
		if err := opts.ReviewRemote(reviews); err != nil {
			return nil, cleanup, nil, err
		}
	}

	return staged, cleanup, conflictProjects, nil
}

// collectDesiredFetches inspects all valid projects for missing active skills
// that have manifest sources entries, validates every source entry, and filters
// out cross-project incompatible definitions.
func collectDesiredFetches(
	homeDir string,
	targets []syncProjectTarget,
	cfg *schema.Config,
	conflictProjects map[string]bool,
	res *SyncResult,
) ([]desiredFetch, error) {
	bySkill := make(map[string]*desiredFetch)
	conflicted := make(map[string]bool)

	for _, t := range targets {
		for _, srcSkill := range slices.Sorted(maps.Keys(t.manifest.Sources)) {
			if _, err := validateAndParseManifestSource(srcSkill, t.manifest.Sources[srcSkill]); err != nil {
				return nil, err
			}
		}

		resolved := project.ResolveActive(t.manifest, cfg)
		for _, skillName := range resolved.Active {
			if isSkillInstalledInStore(homeDir, skillName) {
				continue
			}

			srcEntry, hasSource := t.manifest.Sources[skillName]
			if !hasSource {
				continue
			}

			parsed, err := validateAndParseManifestSource(skillName, srcEntry)
			if err != nil {
				return nil, err
			}

			if conflicted[skillName] {
				conflictProjects[t.root] = true

				continue
			}

			existing, seen := bySkill[skillName]
			if !seen {
				bySkill[skillName] = &desiredFetch{
					skill:        skillName,
					repoURL:      parsed.RepoURL,
					canonicalURL: gitx.CanonicalRepoURL(parsed.RepoURL),
					subpath:      parsed.Subpath,
					ref:          parsed.Ref,
					pinned:       parsed.Pinned,
					projects:     []string{t.root},
				}

				continue
			}

			if !sameDesiredSource(existing, parsed) {
				conflicted[skillName] = true

				conflictProjects[t.root] = true
				for _, p := range existing.projects {
					conflictProjects[p] = true
				}

				warn := fmt.Sprintf(
					"Skipping %q: incompatible sources across %s (%s) and %s (%s)",
					skillName,
					existing.projects[0],
					formatSourceDesc(existing.canonicalURL, existing.subpath, existing.ref),
					t.root,
					formatSourceDesc(gitx.CanonicalRepoURL(parsed.RepoURL), parsed.Subpath, parsed.Ref),
				)
				res.Warnings = append(res.Warnings, warn)
				res.HasFindings = true

				delete(bySkill, skillName)

				continue
			}

			existing.projects = append(existing.projects, t.root)
		}
	}

	out := make([]desiredFetch, 0, len(bySkill))
	for _, name := range slices.Sorted(maps.Keys(bySkill)) {
		out = append(out, *bySkill[name])
	}

	return out, nil
}

// isSkillInstalledInStore reports whether skillName is present on disk under
// ~/.ars/store/.
func isSkillInstalledInStore(homeDir, skillName string) bool {
	_, err := os.Lstat(library.SkillStorePath(homeDir, skillName))

	return err == nil
}

// validateAndParseManifestSource enforces manifest source transport allowlist,
// ref syntax, and subpath safety.
func validateAndParseManifestSource(skillName string, entry schema.SourceEntry) (gitx.ParsedSource, error) {
	if err := naming.ValidateSkillName(skillName); err != nil {
		return gitx.ParsedSource{}, &library.InvalidSkillNameError{Name: skillName, Err: err}
	}

	if err := gitx.ValidateManifestSource(entry.Source); err != nil {
		return gitx.ParsedSource{}, err
	}

	if entry.Ref != "" {
		if err := gitx.ValidateRef(entry.Ref); err != nil {
			return gitx.ParsedSource{}, err
		}
	}

	if strings.HasPrefix(entry.Subpath, "-") || hasDotDotSegment(entry.Subpath) {
		return gitx.ParsedSource{}, &gitx.SourceError{
			Message: fmt.Sprintf("invalid subpath %q for skill %q", entry.Subpath, skillName),
			Err:     gitx.ErrInvalidSource,
		}
	}

	parsed, err := gitx.ParseSource(entry.Source, entry.Ref, entry.Subpath, "")
	if err != nil {
		return gitx.ParsedSource{}, err
	}

	if parsed.Kind != gitx.SourceKindGit {
		return gitx.ParsedSource{}, &gitx.SourceError{
			Message: fmt.Sprintf("manifest source %q for %q is not a remote Git repository", entry.Source, skillName),
			Err:     gitx.ErrInvalidSource,
		}
	}

	return parsed, nil
}

// hasDotDotSegment reports whether a slash-separated path contains a ".."
// segment (allowing literal ".." inside segment names such as "v1..v2").
func hasDotDotSegment(subpath string) bool {
	return slices.Contains(strings.Split(strings.ReplaceAll(subpath, "\\", "/"), "/"), "..")
}

// sameDesiredSource compares two manifest source definitions for compatibility.
func sameDesiredSource(a *desiredFetch, b gitx.ParsedSource) bool {
	return a.canonicalURL == gitx.CanonicalRepoURL(b.RepoURL) &&
		a.subpath == b.Subpath &&
		a.ref == b.Ref
}

// formatSourceDesc formats a concise source identifier for conflict warnings.
func formatSourceDesc(repoURL, subpath, ref string) string {
	s := repoURL
	if subpath != "" {
		s += ":" + subpath
	}

	if ref != "" {
		s += "@" + ref
	}

	return s
}

// repoFetchKey deduplicates remote Git fetches within a single sync run.
type repoFetchKey struct {
	canonicalURL string
	ref          string
}

// fetchedRepo stores the checkout location and resolved Git metadata.
type fetchedRepo struct {
	checkoutDir string
	resolvedRef string
	commit      string
}

// uniqueRepoFetch identifies a single deduplicated remote fetch job.
type uniqueRepoFetch struct {
	key         repoFetchKey
	repoURL     string
	checkoutDir string
}

// fetchAndStageSkills deduplicates unique (canonicalURL, ref) pairs up front,
// fetches them concurrently with a bounded worker pool, validates each skill
// tree for containment, stages copies, and builds combined remote review
// summaries in deterministic original desired order.
func fetchAndStageSkills(
	ctx context.Context,
	opts SyncOptions,
	desired []desiredFetch,
	lf *schema.LockFile,
	fetchFn library.FetchFunc,
) ([]stagedFetch, []library.RemoteReviewSummary, func(), error) {
	workRoot, cleanup, err := createSyncWorkDir(opts.HomeDir, opts.DryRun)
	if err != nil {
		return nil, nil, nil, err
	}

	uniqueRepos := deduplicateRepoFetches(desired, workRoot)

	repos, err := fetchUniqueRepos(ctx, uniqueRepos, fetchFn)
	if err != nil {
		return nil, nil, cleanup, err
	}

	staged := make([]stagedFetch, 0, len(desired))
	reviewByKey := make(map[repoFetchKey]*library.RemoteReviewSummary, len(uniqueRepos))
	reviewOrder := make([]repoFetchKey, 0, len(uniqueRepos))

	for i, d := range desired {
		key := repoFetchKey{canonicalURL: d.canonicalURL, ref: d.ref}
		fr := repos[key]

		sf, err := stageFetchedSkill(opts, workRoot, i, d, fr, lf)
		if err != nil {
			return nil, nil, cleanup, err
		}

		staged = append(staged, sf)

		rev, exists := reviewByKey[key]
		if !exists {
			rev = &library.RemoteReviewSummary{
				SourceURL: d.canonicalURL,
				Ref:       fr.resolvedRef,
				Commit:    fr.commit,
				Skills:    make([]library.ReviewedSkill, 0),
			}
			reviewByKey[key] = rev
			reviewOrder = append(reviewOrder, key)
		}

		rev.Skills = append(rev.Skills, sf.review)
	}

	reviews := make([]library.RemoteReviewSummary, 0, len(reviewOrder))
	for _, k := range reviewOrder {
		reviews = append(reviews, *reviewByKey[k])
	}

	return staged, reviews, cleanup, nil
}

// deduplicateRepoFetches returns unique (canonicalURL, ref) fetch jobs in
// deterministic first-seen order with distinct checkout directories under
// workRoot.
func deduplicateRepoFetches(desired []desiredFetch, workRoot string) []uniqueRepoFetch {
	seen := make(map[repoFetchKey]struct{}, len(desired))
	unique := make([]uniqueRepoFetch, 0, len(desired))

	for _, d := range desired {
		key := repoFetchKey{canonicalURL: d.canonicalURL, ref: d.ref}
		if _, ok := seen[key]; ok {
			continue
		}

		seen[key] = struct{}{}
		unique = append(unique, uniqueRepoFetch{
			key:         key,
			repoURL:     d.repoURL,
			checkoutDir: filepath.Join(workRoot, fmt.Sprintf("repo-%d", len(unique))),
		})
	}

	return unique
}

// fetchUniqueRepos executes deduplicated remote fetches concurrently using a
// bounded worker pool and returns a map keyed by (canonicalURL, ref).
func fetchUniqueRepos(
	ctx context.Context,
	uniqueRepos []uniqueRepoFetch,
	fetchFn library.FetchFunc,
) (map[repoFetchKey]fetchedRepo, error) {
	if len(uniqueRepos) == 0 {
		return make(map[repoFetchKey]fetchedRepo), nil
	}

	workerCount := min(len(uniqueRepos), gitx.DefaultFetchConcurrency)

	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan int, len(uniqueRepos))
	for i := range len(uniqueRepos) {
		jobs <- i
	}

	close(jobs)

	results := make([]fetchedRepo, len(uniqueRepos))
	fetchErrs := make([]error, len(uniqueRepos))

	var wg sync.WaitGroup
	for range workerCount {
		wg.Go(func() {
			for idx := range jobs {
				if err := fetchCtx.Err(); err != nil {
					fetchErrs[idx] = err

					continue
				}

				u := uniqueRepos[idx]

				resolvedRef, commit, fetchErr := fetchFn(fetchCtx, u.repoURL, u.key.ref, u.checkoutDir)
				if fetchErr != nil {
					fetchErrs[idx] = fmt.Errorf("fetch %s: %w", u.repoURL, fetchErr)
					cancel()

					continue
				}

				results[idx] = fetchedRepo{
					checkoutDir: u.checkoutDir,
					resolvedRef: cmp.Or(resolvedRef, u.key.ref),
					commit:      commit,
				}
			}
		})
	}

	wg.Wait()

	if err := selectSyncFetchError(ctx, fetchErrs); err != nil {
		return nil, err
	}

	repos := make(map[repoFetchKey]fetchedRepo, len(uniqueRepos))
	for i, u := range uniqueRepos {
		repos[u.key] = results[i]
	}

	return repos, nil
}

// selectSyncFetchError returns parent context cancellation first, or the first
// deterministic non-cancellation fetch error across worker results.
func selectSyncFetchError(ctx context.Context, errs []error) error {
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

// createSyncWorkDir creates either an OS temp dir (for --dry-run, avoiding any
// writes under ~/.ars/) or a locked StageDir under ~/.ars/.staging/.
func createSyncWorkDir(homeDir string, dryRun bool) (string, func(), error) {
	if dryRun {
		tmp, err := os.MkdirTemp("", "ars-sync-dry-*")
		if err != nil {
			return "", nil, fmt.Errorf("create dry-run temp dir: %w", err)
		}

		return tmp, func() { _ = os.RemoveAll(tmp) }, nil
	}

	stage, err := library.NewStageDir(homeDir)
	if err != nil {
		return "", nil, err
	}

	return stage.Path, func() { _ = stage.Cleanup() }, nil
}

// stageFetchedSkill locates a skill inside a fetched checkout, validates its
// tree for containment, copies it into a staged directory, and builds its
// review metadata and pre-lock snapshot.
func stageFetchedSkill(
	opts SyncOptions,
	workRoot string,
	idx int,
	d desiredFetch,
	fr fetchedRepo,
	lf *schema.LockFile,
) (stagedFetch, error) {
	skillDir, dirName, err := locateFetchedSkillDir(fr.checkoutDir, d)
	if err != nil {
		return stagedFetch{}, err
	}

	if err := fsx.ValidateSkillTree(skillDir); err != nil {
		return stagedFetch{}, fmt.Errorf("validate fetched skill %q: %w", d.skill, err)
	}

	contentHash, err := fsx.HashSkillDir(skillDir)
	if err != nil {
		return stagedFetch{}, fmt.Errorf("hash fetched skill %q: %w", d.skill, err)
	}

	fileCount, totalBytes, execFiles, desc, err := inspectFetchedSkill(skillDir)
	if err != nil {
		return stagedFetch{}, err
	}

	stagedDir := ""
	if !opts.DryRun {
		stagedDir = filepath.Join(workRoot, fmt.Sprintf("skill-%d-%s", idx, d.skill))
		if err := fsx.CopyDirContained(skillDir, stagedDir); err != nil {
			return stagedFetch{}, fmt.Errorf("stage fetched skill %q: %w", d.skill, err)
		}
	}

	snap, err := library.CaptureStoreSnapshot(opts.HomeDir, d.skill, lf, false)
	if err != nil {
		return stagedFetch{}, err
	}

	origName := ""
	if dirName != "" && dirName != d.skill {
		origName = dirName
	}

	return stagedFetch{
		desired:      d,
		resolvedRef:  fr.resolvedRef,
		commit:       fr.commit,
		originalName: origName,
		contentHash:  contentHash,
		stagedDir:    stagedDir,
		snapshot:     snap,
		review: library.ReviewedSkill{
			StoreName:       d.skill,
			OriginalName:    origName,
			Description:     desc,
			FileCount:       fileCount,
			TotalBytes:      totalBytes,
			ExecutableFiles: execFiles,
		},
	}, nil
}

// locateFetchedSkillDir resolves the skill directory inside checkoutDir using
// d.subpath when set, or multi-skill discovery matching d.skill otherwise.
func locateFetchedSkillDir(checkoutDir string, d desiredFetch) (string, string, error) {
	if d.subpath != "" {
		return locateSubpathSkillDir(checkoutDir, d)
	}

	discovered, err := library.DiscoverSkills(checkoutDir, library.DiscoverSourceInfo{
		Kind:    gitx.SourceKindGit,
		RepoURL: d.canonicalURL,
	}, nil)
	if err != nil {
		return "", "", err
	}

	if len(discovered) == 0 {
		return "", "", &library.NoSkillsFoundError{Source: d.canonicalURL}
	}

	if len(discovered) == 1 {
		return discovered[0].AbsDir, discovered[0].DirName, nil
	}

	matched, err := library.SelectDiscoveredSkills(discovered, []string{d.skill}, false)
	if err != nil {
		return "", "", err
	}

	return matched[0].AbsDir, matched[0].DirName, nil
}

// locateSubpathSkillDir resolves d.subpath inside checkoutDir while enforcing
// symlink containment strictly within checkoutDir.
func locateSubpathSkillDir(checkoutDir string, d desiredFetch) (string, string, error) {
	cleanSub := filepath.Clean(filepath.FromSlash(d.subpath))
	if filepath.IsAbs(cleanSub) || strings.HasPrefix(cleanSub, "..") {
		return "", "", fmt.Errorf("%w: subpath %q escapes checkout directory", fsx.ErrPathEscape, d.subpath)
	}

	candDir := filepath.Join(checkoutDir, cleanSub)

	resolvedCheckout, err := filepath.EvalSymlinks(checkoutDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve checkout directory: %w", err)
	}

	resolvedCand, err := filepath.EvalSymlinks(candDir)
	if err != nil {
		return "", "", fmt.Errorf("skill %q not found at subpath %q in %s", d.skill, d.subpath, d.canonicalURL)
	}

	relCheck, err := filepath.Rel(resolvedCheckout, resolvedCand)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%w: subpath %q escapes checkout directory", fsx.ErrPathEscape, d.subpath)
	}

	ok, err := fsx.CheckSkillManifest(resolvedCand, fsx.SkillManifestFollowSymlink)
	if err != nil || !ok {
		return "", "", fmt.Errorf("skill %q not found at subpath %q in %s", d.skill, d.subpath, d.canonicalURL)
	}

	origName := filepath.Base(candDir)
	if cleanSub == "." {
		origName = ""
	}

	return resolvedCand, origName, nil
}

// inspectFetchedSkill collects file count, total bytes, executable file paths,
// and frontmatter description for remote review output.
func inspectFetchedSkill(skillDir string) (int, int64, []string, string, error) {
	var (
		fileCount  int
		totalBytes int64
		execFiles  []string
	)

	walkErr := filepath.WalkDir(skillDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if p != skillDir && d.Name() == ".git" {
				return filepath.SkipDir
			}

			return nil
		}

		info, infoErr := d.Info()
		if infoErr != nil {
			return infoErr
		}

		fileCount++
		totalBytes += info.Size()

		if info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			rel, relErr := filepath.Rel(skillDir, p)
			if relErr == nil {
				execFiles = append(execFiles, filepath.ToSlash(rel))
			}
		}

		return nil
	})
	if walkErr != nil {
		return 0, 0, nil, "", fmt.Errorf("inspect fetched skill %q: %w", skillDir, walkErr)
	}

	slices.Sort(execFiles)

	desc := ""

	if data, err := fsx.ReadFileContained(skillDir, "SKILL.md"); err == nil {
		if parsed, parseErr := skill.ParseSkillMD(data); parseErr == nil {
			desc = parsed.Description
		}
	}

	return fileCount, totalBytes, execFiles, desc, nil
}

// buildSyncRerunHint builds the non-TTY re-run command hint with --yes.
func buildSyncRerunHint(opts SyncOptions) string {
	parts := []string{"ars", "sync"}
	if opts.Apply {
		parts = append(parts, "--apply")
	} else {
		if opts.Fetch {
			parts = append(parts, "--fetch")
		}

		if opts.Prune {
			parts = append(parts, "--prune")
		}
	}

	if opts.RefreshSnapshots {
		parts = append(parts, "--refresh-snapshots")
	}

	if opts.AllProjects {
		parts = append(parts, "--all-projects")
	}

	parts = append(parts, "--yes")

	return strings.Join(parts, " ")
}

// commitSync commits staged fetches under a brief library lock, reconciles
// every target project and refreshes Git hygiene unlocked, and finally updates
// projects.json in one short locked atomic write (unless DryRun).
func commitSync(
	ctx context.Context,
	opts SyncOptions,
	doPrune bool,
	targets []syncProjectTarget,
	cfg *schema.Config,
	lf *schema.LockFile,
	staged []stagedFetch,
	conflictProjects map[string]bool,
	res SyncResult,
	now time.Time,
) (SyncResult, error) {
	lf, fetchedSet, err := commitSyncFetches(ctx, opts, lf, staged, &res, now)
	if err != nil {
		return SyncResult{}, err
	}

	syncedRoots, err := reconcileAllSyncProjects(ctx, opts, doPrune, targets, cfg, lf, fetchedSet, conflictProjects, &res)
	if err != nil {
		return SyncResult{}, err
	}

	if !opts.DryRun && len(syncedRoots) > 0 {
		if err := registerSyncedProjects(ctx, opts.HomeDir, syncedRoots, now); err != nil {
			return SyncResult{}, err
		}
	}

	slices.SortFunc(res.Projects, func(a, b ProjectSyncResult) int {
		return strings.Compare(a.Path, b.Path)
	})

	return res, nil
}

// commitSyncFetches installs any staged fetches into the store. It reuses the
// already-loaded lockfile on dry runs and zero-fetch syncs unless
// BeforeLockHook is set, and acquires ~/.ars/.lock with a fresh lockfile reload
// only when mutating the store (non-dry-run with staged fetches).
func commitSyncFetches(
	ctx context.Context,
	opts SyncOptions,
	lf *schema.LockFile,
	staged []stagedFetch,
	res *SyncResult,
	now time.Time,
) (*schema.LockFile, map[string]bool, error) {
	if opts.DryRun || len(staged) == 0 {
		if opts.BeforeLockHook != nil {
			var err error

			lf, err = schema.LoadLockFile(library.LockFilePath(opts.HomeDir))
			if err != nil {
				return nil, nil, fmt.Errorf("reload lockfile: %w", err)
			}
		}

		fetchedSet, _, err := commitStagedFetches(ctx, opts, staged, lf, res, now)
		if err != nil {
			return nil, nil, err
		}

		return lf, fetchedSet, nil
	}

	lock, err := storelock.Acquire(ctx, opts.HomeDir, "sync")
	if err != nil {
		return nil, nil, err
	}

	lf, err = schema.LoadLockFile(library.LockFilePath(opts.HomeDir))
	if err != nil {
		unlockErr := lock.Unlock()

		return nil, nil, errors.Join(fmt.Errorf("reload lockfile: %w", err), unlockErr)
	}

	fetchedSet, deferred, commitErr := commitStagedFetches(ctx, opts, staged, lf, res, now)
	unlockErr := lock.Unlock()

	_ = library.CleanupDeferred(deferred)

	if commitErr != nil {
		return nil, nil, errors.Join(commitErr, unlockErr)
	}

	if unlockErr != nil {
		return nil, nil, fmt.Errorf("unlock library: %w", unlockErr)
	}

	return lf, fetchedSet, nil
}

// registerSyncedProjects acquires ~/.ars/.lock briefly to batch-update
// projects.json for all successfully reconciled projects in one atomic write.
func registerSyncedProjects(ctx context.Context, homeDir string, roots []string, now time.Time) error {
	lock, err := storelock.Acquire(ctx, homeDir, "sync")
	if err != nil {
		return err
	}

	regErr := project.RegisterProjects(homeDir, roots, now)
	unlockErr := lock.Unlock()

	if regErr != nil {
		return errors.Join(regErr, unlockErr)
	}

	if unlockErr != nil {
		return fmt.Errorf("unlock library: %w", unlockErr)
	}

	return nil
}

// reconcileAllSyncProjects reconciles each target project in order without
// holding ~/.ars/.lock, isolating per-project runtime errors under
// --all-projects, and returns the roots of projects that reconciled cleanly.
func reconcileAllSyncProjects(
	ctx context.Context,
	opts SyncOptions,
	doPrune bool,
	targets []syncProjectTarget,
	cfg *schema.Config,
	lf *schema.LockFile,
	fetchedSet map[string]bool,
	conflictProjects map[string]bool,
	res *SyncResult,
) ([]string, error) {
	syncedRoots := make([]string, 0, len(targets))

	for _, t := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		projRes, err := reconcileSyncProject(
			ctx,
			opts,
			doPrune,
			t,
			cfg,
			lf,
			fetchedSet,
			conflictProjects[t.root],
		)
		if err != nil {
			if !opts.AllProjects {
				return nil, err
			}

			errMsg := fmt.Sprintf("%s: %v", t.root, err)
			res.Projects = append(res.Projects, ProjectSyncResult{
				Path:     t.root,
				Status:   ProjectStatusError,
				Detail:   err.Error(),
				Actions:  make([]SyncAction, 0),
				Warnings: make([]string, 0),
				Errors:   []string{errMsg},
			})
			res.Errors = append(res.Errors, errMsg)
			res.HasRuntimeError = true

			continue
		}

		syncedRoots = append(syncedRoots, t.root)
		res.Projects = append(res.Projects, projRes)
		res.Actions = append(res.Actions, projRes.Actions...)
		res.Warnings = append(res.Warnings, projRes.Warnings...)
		res.Errors = append(res.Errors, projRes.Errors...)

		if projRes.Status == ProjectStatusConflict || projRes.Status == ProjectStatusError {
			res.HasFindings = true
		}
	}

	return syncedRoots, nil
}

// commitStagedFetches verifies snapshots and installs all staged fetched skills
// into the store while holding ~/.ars/.lock, returning any deferred cleanups to
// run after the lock is released.
func commitStagedFetches(
	ctx context.Context,
	opts SyncOptions,
	staged []stagedFetch,
	lf *schema.LockFile,
	res *SyncResult,
	now time.Time,
) (map[string]bool, []library.DeferredCleanup, error) {
	fetchedSet := make(map[string]bool, len(staged))
	if len(staged) == 0 {
		return fetchedSet, nil, nil
	}

	nowStr := now.UTC().Format(time.RFC3339)
	deferred := make([]library.DeferredCleanup, 0, len(staged))

	for _, sf := range staged {
		if err := ctx.Err(); err != nil {
			return nil, deferred, err
		}

		if opts.DryRun {
			fetchedSet[sf.desired.skill] = true
			res.Actions = append(res.Actions, SyncAction{
				Kind:   "fetch",
				Target: sf.desired.skill,
				Detail: fmt.Sprintf("would fetch %q from %s", sf.desired.skill, sf.desired.canonicalURL),
			})

			continue
		}

		if err := library.VerifyStoreSnapshot(opts.HomeDir, lf, sf.snapshot); err != nil {
			return nil, deferred, err
		}

		newEntry := schema.LockEntry{
			Kind:         schema.KindGit,
			Source:       sf.desired.canonicalURL,
			Subpath:      sf.desired.subpath,
			Ref:          sf.resolvedRef,
			Commit:       sf.commit,
			Pinned:       sf.desired.pinned,
			OriginalName: sf.originalName,
			ContentHash:  sf.contentHash,
			InstalledAt:  nowStr,
			UpdatedAt:    nowStr,
		}

		swapRes, err := library.SwapStoreEntry(library.SwapRequest{
			HomeDir:    opts.HomeDir,
			Skill:      sf.desired.skill,
			StagedDir:  sf.stagedDir,
			TargetKind: schema.KindGit,
			NewEntry:   newEntry,
			Now:        now,
		}, lf)
		if err != nil {
			return nil, deferred, err
		}

		deferred = append(deferred, swapRes.Deferred)
		fetchedSet[sf.desired.skill] = true
		res.Actions = append(res.Actions, SyncAction{
			Kind:   "fetch",
			Target: sf.desired.skill,
			Detail: fmt.Sprintf("fetched %q from %s", sf.desired.skill, sf.desired.canonicalURL),
		})
	}

	return fetchedSet, deferred, nil
}

// targetScannerFunc scans configured targets once per sync project.
type targetScannerFunc func(projectRoot, homeDir string, targets []string) ([]project.TargetSnapshot, error)

// reconcileSyncProject reconciles a single project's manifest snapshots,
// target symlinks, stale pruning, and Git hygiene without holding ~/.ars/.lock.
func reconcileSyncProject(
	ctx context.Context,
	opts SyncOptions,
	doPrune bool,
	t syncProjectTarget,
	cfg *schema.Config,
	lf *schema.LockFile,
	fetchedSet map[string]bool,
	hasCrossProjectConflict bool,
) (ProjectSyncResult, error) {
	return reconcileSyncProjectWithScanner(
		ctx,
		opts,
		doPrune,
		t,
		cfg,
		lf,
		fetchedSet,
		hasCrossProjectConflict,
		project.ScanTargets,
	)
}

func reconcileSyncProjectWithScanner(
	ctx context.Context,
	opts SyncOptions,
	doPrune bool,
	t syncProjectTarget,
	cfg *schema.Config,
	lf *schema.LockFile,
	fetchedSet map[string]bool,
	hasCrossProjectConflict bool,
	scanTargets targetScannerFunc,
) (ProjectSyncResult, error) {
	projTag := ""
	if opts.AllProjects {
		projTag = t.root
	}

	pr := ProjectSyncResult{
		Path:               t.root,
		Status:             ProjectStatusSynced,
		Actions:            make([]SyncAction, 0),
		Conflicts:          make([]project.SymlinkConflict, 0),
		MissingFetchable:   make([]string, 0),
		MissingUnfetchable: make([]string, 0),
		ProfileDrifts:      make([]project.ProfileDrift, 0),
		Warnings:           make([]string, 0),
		Errors:             make([]string, 0),
	}

	if opts.RefreshSnapshots {
		if err := refreshManifestSnapshots(opts, t, cfg, lf, projTag, &pr); err != nil {
			return ProjectSyncResult{}, err
		}
	}

	resolved := project.ResolveActive(t.manifest, cfg)
	pr.ProfileDrifts = resolved.Drifts

	for _, d := range resolved.Drifts {
		pr.Warnings = append(pr.Warnings, formatProfileDriftWarning(d))
	}

	snapshots, err := scanTargets(t.root, opts.HomeDir, t.manifest.Targets)
	if err != nil {
		return ProjectSyncResult{}, err
	}

	recRes, err := project.ReconcileTargetsFromSnapshots(project.ReconcileTargetsOptions{
		ProjectRoot: t.root,
		HomeDir:     opts.HomeDir,
		Targets:     t.manifest.Targets,
		Skills:      resolved.Active,
		Prune:       doPrune,
		DryRun:      opts.DryRun,
	}, snapshots)
	if err != nil {
		return ProjectSyncResult{}, err
	}

	for _, a := range recRes.Link.Actions {
		pr.Actions = append(pr.Actions, SyncAction{
			Kind:    a.Kind,
			Target:  a.Target,
			Detail:  a.Detail,
			Project: projTag,
		})
	}

	pr.Conflicts = append(pr.Conflicts, recRes.Link.Conflicts...)

	if err := classifyMissingSyncSkills(opts.HomeDir, t, recRes.Link.MissingStore, fetchedSet, opts.DryRun, projTag, &pr); err != nil {
		return ProjectSyncResult{}, err
	}

	applySyncStaleResult(doPrune, recRes, projTag, &pr)

	appendSyncHints(&pr)

	effectiveMode, _ := project.ResolveIgnoreMode(t.manifest, cfg)

	hygieneRes, err := project.RefreshGitHygiene(
		ctx,
		t.root,
		t.manifest.Targets,
		resolved.Active,
		effectiveMode,
		opts.DryRun,
	)
	if err != nil {
		return ProjectSyncResult{}, err
	}

	for _, a := range hygieneRes.Actions {
		pr.Actions = append(pr.Actions, SyncAction{
			Kind:    a.Kind,
			Target:  a.Target,
			Detail:  a.Detail,
			Project: projTag,
		})
	}

	pr.WorktreeWarning = hygieneRes.WorktreeWarning
	pr.ExcludeSkippedNoGit = hygieneRes.ExcludeSkippedNoGit

	finalizeProjectSyncStatus(&pr, hasCrossProjectConflict)

	return pr, nil
}

// refreshManifestSnapshots updates profileSnapshots (preserving teammate-only
// snapshots) and sources in ars.json when --refresh-snapshots is set, only
// writing and recording an action when the manifest actually changes.
func refreshManifestSnapshots(
	opts SyncOptions,
	t syncProjectTarget,
	cfg *schema.Config,
	lf *schema.LockFile,
	projTag string,
	pr *ProjectSyncResult,
) error {
	prevSnapshots := cloneProfileSnapshots(t.manifest.ProfileSnapshots)
	prevSources := maps.Clone(t.manifest.Sources)

	project.UpdateProfileSnapshots(t.manifest, cfg)

	resolved := project.ResolveActive(t.manifest, cfg)
	if err := project.SyncManifestSources(t.manifest, resolved.Active, lf); err != nil {
		return err
	}

	if profileSnapshotsEqual(prevSnapshots, t.manifest.ProfileSnapshots) &&
		manifestSourcesEqual(prevSources, t.manifest.Sources) {
		return nil
	}

	if !opts.DryRun {
		if err := schema.SaveManifest(t.manifestPath, opts.HomeDir, t.manifest); err != nil {
			return fmt.Errorf("save manifest %s: %w", t.manifestPath, err)
		}
	}

	pr.Actions = append(pr.Actions, SyncAction{
		Kind:    "refresh-snapshots",
		Target:  project.ManifestFilename,
		Detail:  "refreshed profileSnapshots and sources in " + t.manifestPath,
		Project: projTag,
	})

	return nil
}

// cloneProfileSnapshots returns a deep copy of a manifest's profileSnapshots map.
func cloneProfileSnapshots(src map[string][]string) map[string][]string {
	if src == nil {
		return nil
	}

	out := make(map[string][]string, len(src))
	for k, v := range src {
		out[k] = slices.Clone(v)
	}

	return out
}

// manifestSourcesEqual reports whether two manifest sources maps have
// identical keys and Source/Subpath/Ref fields.
func manifestSourcesEqual(a, b map[string]schema.SourceEntry) bool {
	if len(a) != len(b) {
		return false
	}

	for k, av := range a {
		bv, ok := b[k]
		if !ok || av.Source != bv.Source || av.Subpath != bv.Subpath || av.Ref != bv.Ref {
			return false
		}
	}

	return true
}

// profileSnapshotsEqual reports whether two profileSnapshots maps have identical
// keys and skill slices.
func profileSnapshotsEqual(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}

	for k, av := range a {
		bv, ok := b[k]
		if !ok || !slices.Equal(av, bv) {
			return false
		}
	}

	return true
}

// classifyMissingSyncSkills separates missing store skills into fetchable vs
// unfetchable, and previews planned target symlinks for skills scheduled for
// dry-run fetch.
func classifyMissingSyncSkills(
	homeDir string,
	t syncProjectTarget,
	missing []string,
	fetchedSet map[string]bool,
	dryRun bool,
	projTag string,
	pr *ProjectSyncResult,
) error {
	for _, skillName := range missing {
		if dryRun && fetchedSet[skillName] {
			if err := appendDryRunFetchedLinks(t, homeDir, skillName, projTag, pr); err != nil {
				return err
			}

			continue
		}

		if _, hasSource := t.manifest.Sources[skillName]; hasSource {
			pr.MissingFetchable = append(pr.MissingFetchable, skillName)
		} else {
			pr.MissingUnfetchable = append(pr.MissingUnfetchable, skillName)
		}
	}

	return nil
}

// appendDryRunFetchedLinks previews planned target symlinks (or unmanaged
// conflicts) for a skill that --fetch --dry-run will install into the store.
func appendDryRunFetchedLinks(
	t syncProjectTarget,
	homeDir, skillName, projTag string,
	pr *ProjectSyncResult,
) error {
	actions, conflicts, err := project.PreviewSkillLinks(t.root, homeDir, t.manifest.Targets, skillName)
	if err != nil {
		return err
	}

	for _, act := range actions {
		detail := fmt.Sprintf("link %s into %s", skillName, act.Target)
		if act.Kind == "repair-link" {
			detail = fmt.Sprintf("repair managed symlink for %s in %s", skillName, act.Target)
		}

		pr.Actions = append(pr.Actions, SyncAction{
			Kind:    act.Kind,
			Target:  act.Target + "/" + skillName,
			Detail:  detail,
			Project: projTag,
		})
	}

	for _, c := range conflicts {
		c.Hint = fmt.Sprintf(
			"Run 'ars import %s/%s --move --on-conflict replace' to adopt it, or rename/remove it manually",
			c.Target,
			skillName,
		)
		pr.Conflicts = append(pr.Conflicts, c)
	}

	return nil
}

// applySyncStaleResult records either prune actions (under --prune) or the
// stale symlink count derived from the single-pass target snapshot.
func applySyncStaleResult(
	doPrune bool,
	recRes project.ReconcileTargetsResult,
	projTag string,
	pr *ProjectSyncResult,
) {
	if doPrune {
		for _, a := range recRes.PruneActions {
			pr.Actions = append(pr.Actions, SyncAction{
				Kind:    a.Kind,
				Target:  a.Target,
				Detail:  a.Detail,
				Project: projTag,
			})
		}

		return
	}

	pr.StaleCount = len(recRes.Stale)
}

// appendSyncHints adds actionable warnings for stale symlinks and fetchable or
// unfetchable missing skills.
func appendSyncHints(pr *ProjectSyncResult) {
	hasFetchable := len(pr.MissingFetchable) > 0
	hasStale := pr.StaleCount > 0

	switch {
	case hasFetchable && hasStale:
		pr.Warnings = append(
			pr.Warnings,
			fmt.Sprintf(
				"Run 'ars sync --apply' to install %d missing skill(s) and remove %d stale symlink(s)",
				len(pr.MissingFetchable),
				pr.StaleCount,
			),
		)
	case hasFetchable:
		pr.Warnings = append(
			pr.Warnings,
			fmt.Sprintf("Run 'ars sync --fetch' to install %d missing skill(s)", len(pr.MissingFetchable)),
		)
	case hasStale:
		pr.Warnings = append(
			pr.Warnings,
			fmt.Sprintf("Run 'ars sync --prune' to remove %d stale symlink(s)", pr.StaleCount),
		)
	}

	for _, s := range pr.MissingUnfetchable {
		pr.Errors = append(
			pr.Errors,
			fmt.Sprintf("active skill %q is not installed and has no remote source (install manually)", s),
		)
	}

	for _, s := range pr.MissingFetchable {
		pr.Errors = append(
			pr.Errors,
			fmt.Sprintf("active skill %q is not installed in the store", s),
		)
	}

	for _, c := range pr.Conflicts {
		pr.Errors = append(
			pr.Errors,
			fmt.Sprintf("unmanaged %s at %s/%s: %s", c.EntryKind, c.Target, c.Skill, c.Hint),
		)
	}
}

// finalizeProjectSyncStatus sets ProjectSyncResult.Status based on conflicts,
// missing skills, or cross-project source conflicts.
func finalizeProjectSyncStatus(pr *ProjectSyncResult, hasCrossProjectConflict bool) {
	if len(pr.Errors) > 0 || hasCrossProjectConflict {
		pr.Status = ProjectStatusConflict
	}
}

// formatProfileDriftWarning formats a human-readable profile drift message
// with inline +added, -removed diff.
func formatProfileDriftWarning(d project.ProfileDrift) string {
	parts := make([]string, 0, len(d.Added)+len(d.Removed))
	for _, a := range d.Added {
		parts = append(parts, "+"+a)
	}

	for _, r := range d.Removed {
		parts = append(parts, "-"+r)
	}

	return fmt.Sprintf("profile %q drifted from manifest snapshot (%s)", d.Profile, strings.Join(parts, ", "))
}
