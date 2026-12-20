// Package doctor implements read-only local health diagnostics and safe
// remediation planning for the ars skill library and initialized projects.
package doctor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// Stable doctor check IDs matching naming.AllDoctorCheckIDs.
const (
	CheckDanglingManagedSymlink    = "dangling-managed-symlink"
	CheckBrokenLinkedSkill         = "broken-linked-skill"
	CheckMissingStoreSkill         = "missing-store-skill"
	CheckMissingTargetSymlink      = "missing-target-symlink"
	CheckMispointedManagedSymlink  = "mispointed-managed-symlink"
	CheckStaleManagedSymlink       = "stale-managed-symlink"
	CheckUnmanagedSymlink          = "unmanaged-symlink"
	CheckGitHygieneStale           = "git-hygiene-stale"
	CheckLockStoreMismatch         = "lock-store-mismatch"
	CheckCorruptRegisteredManifest = "corrupt-registered-manifest"
	CheckOrphanedStaging           = "orphaned-staging"
	CheckProfileSnapshotDrift      = "profile-snapshot-drift"
	CheckLocallyEditedGitSkill     = "locally-edited-git-skill"
	CheckUnmanagedTargetDir        = "unmanaged-target-dir"
	CheckStaleProjectEntry         = "stale-project-entry"
)

// Library layout filenames under HomeDir.
const (
	configFilename = schema.ConfigFilename
	lockFilename   = schema.LockFilename
	stagingDirName = schema.StagingDirName
	stagingLockExt = schema.LibraryLockName
	maxSuggestions = 3
)

// Severity classifies the impact level of a doctor check finding.
type Severity string

// Supported doctor finding severities.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

// UnknownCheckError is returned when a caller passes an unrecognized doctor
// check ID to --ignore.
type UnknownCheckError struct {
	Check       string
	Suggestions []string
}

// Error implements the error interface.
func (e *UnknownCheckError) Error() string {
	return fmt.Sprintf("unknown doctor check %q", e.Check)
}

// CheckFinding describes a single health check finding.
type CheckFinding struct {
	Check    string   `json:"check"`
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
	Fixed    bool     `json:"fixed"`
	Hint     string   `json:"hint"`
}

// Result holds the complete output of a doctor diagnostic run.
type Result struct {
	DryRun       bool           `json:"dryRun"`
	Checks       []CheckFinding `json:"checks"`
	ErrorCount   int            `json:"errorCount"`
	WarningCount int            `json:"warningCount"`
	InfoCount    int            `json:"infoCount"`
	Fixes        []FixAction    `json:"-"`
	VerboseLogs  []string       `json:"-"`
	Warnings     []string       `json:"-"`
}

// HasBlockingFindings reports whether the doctor run has any remaining unfixed
// error findings (or unfixed warning findings when strict is true).
func (r Result) HasBlockingFindings(strict bool) bool {
	return r.ErrorCount > 0 || (strict && r.WarningCount > 0)
}

// Options configures a read-only doctor diagnostic run.
type Options struct {
	HomeDir      string
	ProjectRoot  string
	Ignore       []string
	DryRun       bool
	CheckSymlink func(dir string) error
}

// trackedFinding pairs a user-visible CheckFinding with an optional local fix.
type trackedFinding struct {
	finding CheckFinding
	fix     *FixAction
}

// runState holds shared loaded state for a single doctor execution.
type runState struct {
	homeDir       string
	storeDir      string
	canonStoreDir string
	projectRoot   string
	ignored       map[string]bool
	cfg           *schema.Config
	lockFile      *schema.LockFile
	projectsFile  *schema.ProjectsFile
	manifest      *schema.Manifest
	findings      []trackedFinding
}

// ValidateIgnoreFilters validates every check ID in ignore against the
// canonical doctor check registry.
func ValidateIgnoreFilters(ignore []string) error {
	allIDs := naming.AllDoctorCheckIDs()

	for _, id := range ignore {
		if !naming.IsValidDoctorCheckID(id) {
			return &UnknownCheckError{
				Check:       id,
				Suggestions: naming.Suggest(id, allIDs, maxSuggestions),
			}
		}
	}

	return nil
}

// Run performs native symlink preflight and read-only library/project health
// diagnostics, returning deterministic findings and planned FixActions.
func Run(ctx context.Context, opts Options) (Result, error) {
	if err := ValidateIgnoreFilters(opts.Ignore); err != nil {
		return Result{}, err
	}

	if err := preflightSymlinkCapability(opts); err != nil {
		return Result{}, err
	}

	st, err := loadRunState(opts)
	if err != nil {
		return Result{}, err
	}

	if err := runLibraryChecks(ctx, st); err != nil {
		return Result{}, err
	}

	if st.manifest != nil {
		if err := runProjectChecks(ctx, st); err != nil {
			return Result{}, err
		}
	}

	return buildResult(opts.DryRun, st.findings), nil
}

// preflightSymlinkCapability verifies native symlink creation on every active
// filesystem (project root and library home) before running checks.
func preflightSymlinkCapability(opts Options) error {
	checkFn := opts.CheckSymlink
	if checkFn == nil {
		checkFn = fsx.CheckSymlinkCapability
	}

	for _, probeDir := range resolveSymlinkProbeDirs(opts.ProjectRoot, opts.HomeDir) {
		if err := checkFn(probeDir); err != nil {
			return err
		}
	}

	return nil
}

// resolveSymlinkProbeDirs returns deduplicated existing directories for
// symlink probing across projectRoot and homeDir without mutating uninitialized
// directories.
func resolveSymlinkProbeDirs(projectRoot, homeDir string) []string {
	dirs := make([]string, 0, 2)

	for _, candidate := range []string{projectRoot, homeDir} {
		dir := existingDirOrAncestor(candidate)
		if dir == "" || slices.Contains(dirs, dir) {
			continue
		}

		dirs = append(dirs, dir)
	}

	if len(dirs) == 0 {
		return []string{os.TempDir()}
	}

	return dirs
}

// existingDirOrAncestor walks up from path until it finds an existing directory.
func existingDirOrAncestor(path string) string {
	if path == "" {
		return ""
	}

	cur := filepath.Clean(path)

	for {
		info, err := os.Stat(cur)
		if err == nil && info.IsDir() {
			return cur
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}

		cur = parent
	}
}

// loadRunState loads library JSON files and, when ProjectRoot is set, the
// current project's ars.json manifest.
func loadRunState(opts Options) (*runState, error) {
	cfg, err := schema.LoadConfig(filepath.Join(opts.HomeDir, configFilename))
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	lockFile, err := schema.LoadLockFile(filepath.Join(opts.HomeDir, lockFilename))
	if err != nil {
		return nil, fmt.Errorf("load lockfile: %w", err)
	}

	projectsFile, err := schema.LoadProjectsFile(filepath.Join(opts.HomeDir, project.ProjectsFilename))
	if err != nil {
		return nil, fmt.Errorf("load projects registry: %w", err)
	}

	canonStore, err := schema.CanonicalStoreDir(opts.HomeDir)
	if err != nil {
		return nil, fmt.Errorf("resolve store directory: %w", err)
	}

	var manifest *schema.Manifest

	if opts.ProjectRoot != "" {
		loaded, loadErr := schema.LoadManifest(filepath.Join(opts.ProjectRoot, project.ManifestFilename))
		if loadErr != nil {
			return nil, fmt.Errorf("load project manifest: %w", loadErr)
		}

		manifest = loaded
	}

	ignored := make(map[string]bool, len(opts.Ignore))
	for _, id := range opts.Ignore {
		ignored[id] = true
	}

	return &runState{
		homeDir:       opts.HomeDir,
		storeDir:      filepath.Join(opts.HomeDir, project.StoreDirName),
		canonStoreDir: canonStore,
		projectRoot:   opts.ProjectRoot,
		ignored:       ignored,
		cfg:           cfg,
		lockFile:      lockFile,
		projectsFile:  projectsFile,
		manifest:      manifest,
	}, nil
}

// isIgnored reports whether checkID was excluded via --ignore.
func (s *runState) isIgnored(checkID string) bool {
	return s.ignored[checkID]
}

// addFinding appends a finding (and optional fix) unless checkID is ignored.
func (s *runState) addFinding(f CheckFinding, fix *FixAction) {
	if s.isIgnored(f.Check) {
		return
	}

	s.findings = append(s.findings, trackedFinding{
		finding: f,
		fix:     fix,
	})
}

// buildResult sorts findings deterministically, binds each planned FixAction to
// its sorted finding index, and tallies unfixed counts.
func buildResult(dryRun bool, tracked []trackedFinding) Result {
	sorted := slices.Clone(tracked)

	slices.SortFunc(sorted, func(a, b trackedFinding) int {
		return cmp.Or(
			cmp.Compare(severityRank(a.finding.Severity), severityRank(b.finding.Severity)),
			cmp.Compare(a.finding.Check, b.finding.Check),
			cmp.Compare(a.finding.Message, b.finding.Message),
		)
	})

	checks := make([]CheckFinding, 0, len(sorted))
	fixes := make([]FixAction, 0)

	for i, item := range sorted {
		checks = append(checks, item.finding)

		if item.fix != nil {
			fx := *item.fix
			fx.FindingIndex = i
			fixes = append(fixes, fx)
		}
	}

	res := Result{
		DryRun: dryRun,
		Checks: checks,
		Fixes:  fixes,
	}

	for _, c := range checks {
		if c.Fixed {
			continue
		}

		switch c.Severity {
		case SeverityError:
			res.ErrorCount++
		case SeverityWarning:
			res.WarningCount++
		case SeverityInfo:
			res.InfoCount++
		}
	}

	return res
}

// severityRank orders error < warning < info for deterministic reporting.
func severityRank(s Severity) int {
	switch s {
	case SeverityError:
		return 0
	case SeverityWarning:
		return 1
	case SeverityInfo:
		return 2
	default:
		return 3
	}
}

// isNotExist reports whether err represents a missing filesystem entry.
func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}
