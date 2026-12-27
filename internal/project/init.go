// File init.go implements project initialization (root resolution, existing
// manifest guard, target/profile/ignoreMode setup, immediate active-skill
// linking, unmanaged skill discovery, Git hygiene, and registry registration).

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
	"time"

	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

// InitOptions configures a project initialization operation.
type InitOptions struct {
	HomeDir      string
	WorkDir      string
	DirFlag      string
	Targets      []string
	Profiles     []string
	ExtraEnabled []string
	IgnoreMode   string
	Force        bool
	DryRun       bool
	Now          time.Time
}

// InitResult reports the outcome of Init, including all planned or applied
// actions, symlink conflicts, uninstalled profile skills, and user hints.
type InitResult struct {
	ProjectRoot         string
	ManifestPath        string
	Manifest            *schema.Manifest
	Actions             []SymlinkAction
	Conflicts           []SymlinkConflict
	MissingStore        []string
	UnmanagedCount      int
	UnmanagedTargets    []string
	StaleSymlinksHint   bool
	WorktreeWarning     string
	InGit               bool
	ExcludeSkippedNoGit bool
}

// Init initializes an ars project manifest, links active skills from any
// attached profiles, refreshes Git hygiene, and registers the project in
// projects.json. Callers must hold the library lock when DryRun is false.
func Init(ctx context.Context, opts InitOptions) (InitResult, error) {
	projectRoot, err := resolveInitRoot(ctx, opts.WorkDir, opts.DirFlag)
	if err != nil {
		return InitResult{}, err
	}

	manifestPath := filepath.Join(projectRoot, ManifestFilename)

	// Guard against overwriting an existing or non-regular manifest before any
	// discovery or mutation (matching SaveManifest even under --dry-run).
	if err := preflightInitManifest(manifestPath, opts.Force); err != nil {
		return InitResult{}, err
	}

	cfg, err := schema.LoadConfig(filepath.Join(opts.HomeDir, schema.ConfigFilename))
	if err != nil {
		return InitResult{}, fmt.Errorf("load config: %w", err)
	}

	lockFile, err := schema.LoadLockFile(filepath.Join(opts.HomeDir, schema.LockFilename))
	if err != nil {
		return InitResult{}, fmt.Errorf("load lockfile: %w", err)
	}

	manifest, active, err := buildInitManifest(opts, cfg, lockFile)
	if err != nil {
		return InitResult{}, err
	}

	res := InitResult{
		ProjectRoot:      projectRoot,
		ManifestPath:     manifestPath,
		Manifest:         manifest,
		Actions:          []SymlinkAction{},
		Conflicts:        []SymlinkConflict{},
		MissingStore:     []string{},
		UnmanagedTargets: []string{},
	}

	if err := applyInitMutations(
		ctx,
		opts,
		cfg,
		manifest,
		active,
		&res,
	); err != nil {
		return InitResult{}, err
	}

	return res, nil
}

// preflightInitManifest checks ars.json with Lstat so existing files, dangling
// symlinks, directories, and corrupt manifests fail consistently under live and
// dry-run executions.
func preflightInitManifest(manifestPath string, force bool) error {
	info, err := os.Lstat(manifestPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return fmt.Errorf("lstat %s: %w", manifestPath, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf(
			"%s: %w: refusing to overwrite non-regular file",
			manifestPath,
			schema.ErrCorruptJSON,
		)
	}

	if !force {
		return fmt.Errorf("%w: %s", ErrManifestExists, manifestPath)
	}

	if err := schema.CheckManifestWritable(manifestPath); err != nil {
		return fmt.Errorf("inspect existing manifest: %w", err)
	}

	return nil
}

// preflightInitState validates target containment, ignore-file health, and
// projects.json readability before Init writes ars.json to disk.
func preflightInitState(
	ctx context.Context,
	opts InitOptions,
	projectRoot string,
	targets, active []string,
	effectiveMode string,
) error {
	if _, err := preflightTargets(projectRoot, targets, !opts.DryRun && len(active) > 0); err != nil {
		return err
	}

	if _, err := RefreshGitHygiene(
		ctx,
		projectRoot,
		targets,
		active,
		effectiveMode,
		true,
	); err != nil {
		return err
	}

	if err := PreflightRegistry(opts.HomeDir); err != nil {
		return err
	}

	return nil
}

// resolveInitRoot determines the target project directory: --dir when provided,
// otherwise the Git repository root of workDir, falling back to workDir itself.
func resolveInitRoot(ctx context.Context, workDir, dirFlag string) (string, error) {
	if dirFlag != "" {
		abs, err := filepath.Abs(dirFlag)
		if err != nil {
			return "", fmt.Errorf("resolve --dir %q: %w", dirFlag, err)
		}

		info, err := os.Stat(abs)
		if err != nil {
			return "", &InvalidDirError{
				Dir:     dirFlag,
				Message: fmt.Sprintf("invalid --dir directory %q: %v", dirFlag, err),
			}
		}

		if !info.IsDir() {
			return "", &InvalidDirError{
				Dir:     dirFlag,
				Message: fmt.Sprintf("--dir path %q is not a directory", dirFlag),
			}
		}

		return filepath.Clean(abs), nil
	}

	base := workDir
	if base == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get working directory: %w", err)
		}

		base = wd
	}

	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", fmt.Errorf("resolve directory %q: %w", base, err)
	}

	if repoRoot, ok := gitx.RepoRoot(ctx, absBase); ok {
		return filepath.Clean(repoRoot), nil
	}

	return filepath.Clean(absBase), nil
}

// buildInitManifest validates targets, ignoreMode, and profiles, then builds
// the new manifest and resolves its active skills.
func buildInitManifest(
	opts InitOptions,
	cfg *schema.Config,
	lockFile *schema.LockFile,
) (*schema.Manifest, []string, error) {
	targets, err := resolveInitTargets(opts.Targets, cfg)
	if err != nil {
		return nil, nil, err
	}

	if opts.IgnoreMode != "" && !schema.IsValidIgnoreMode(opts.IgnoreMode) {
		return nil, nil, fmt.Errorf("invalid ignoreMode %q (must be exclude, gitignore, or none)", opts.IgnoreMode)
	}

	profiles, err := validateProfilesExist(opts.Profiles, cfg)
	if err != nil {
		return nil, nil, err
	}

	m := schema.NewManifest()
	m.Targets = targets
	m.Profiles = profiles

	if len(opts.ExtraEnabled) > 0 {
		prov := SkillProfileProvenance(m, cfg)
		filtered := make([]string, 0, len(opts.ExtraEnabled))

		for _, name := range sortedUniqueStrings(opts.ExtraEnabled) {
			if len(prov[name]) > 0 {
				continue
			}

			filtered = append(filtered, name)
		}

		m.Enabled = filtered
	}

	if opts.IgnoreMode != "" {
		m.IgnoreMode = new(opts.IgnoreMode)
	}

	UpdateProfileSnapshots(m, cfg)

	resolved := ResolveActive(m, cfg)
	if err := SyncManifestSources(m, resolved.Active, lockFile); err != nil {
		return nil, nil, err
	}

	return m, resolved.Active, nil
}

// applyInitMutations persists ars.json, links active skills, inspects unmanaged
// and stale entries, refreshes Git hygiene, and updates projects.json.
func applyInitMutations(
	ctx context.Context,
	opts InitOptions,
	cfg *schema.Config,
	manifest *schema.Manifest,
	active []string,
	res *InitResult,
) error {
	effectiveMode, _ := ResolveIgnoreMode(manifest, cfg)

	if err := preflightInitState(
		ctx,
		opts,
		res.ProjectRoot,
		manifest.Targets,
		active,
		effectiveMode,
	); err != nil {
		return err
	}

	if !opts.DryRun {
		if err := schema.SaveManifest(res.ManifestPath, opts.HomeDir, manifest); err != nil {
			return fmt.Errorf("save manifest: %w", err)
		}
	}

	res.Actions = append(res.Actions, SymlinkAction{
		Kind:     "write-manifest",
		Target:   ManifestFilename,
		LinkPath: res.ManifestPath,
		Detail:   "wrote " + res.ManifestPath,
	})

	linkRes, err := LinkSkillsToTargets(
		res.ProjectRoot,
		opts.HomeDir,
		manifest.Targets,
		active,
		opts.DryRun,
	)
	if err != nil {
		return err
	}

	res.Actions = append(res.Actions, linkRes.Actions...)
	res.Conflicts = linkRes.Conflicts
	res.MissingStore = linkRes.MissingStore

	unmanagedCount, unmanagedTargets, err := DiscoverUnmanagedSkills(res.ProjectRoot, opts.HomeDir, manifest.Targets)
	if err != nil {
		return err
	}

	res.UnmanagedCount = unmanagedCount
	res.UnmanagedTargets = unmanagedTargets

	if opts.Force {
		stale, staleErr := HasStaleManagedSymlinks(
			res.ProjectRoot,
			opts.HomeDir,
			manifest.Targets,
			active,
		)
		if staleErr != nil {
			return staleErr
		}

		res.StaleSymlinksHint = stale
	}

	hygieneRes, err := RefreshGitHygiene(
		ctx,
		res.ProjectRoot,
		manifest.Targets,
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
		if err := RegisterProject(opts.HomeDir, res.ProjectRoot, opts.Now); err != nil {
			return err
		}
	}

	return nil
}

// resolveInitTargets selects and normalizes target directories using the
// precedence: explicit --targets -> config.json defaultTargets -> [".agents/skills"].
func resolveInitTargets(explicit []string, cfg *schema.Config) ([]string, error) {
	if len(explicit) > 0 {
		return normalizeTargetList(explicit)
	}

	hasDefaultTargets := cfg != nil && cfg.DefaultTargets != nil && len(*cfg.DefaultTargets) > 0
	if hasDefaultTargets {
		return normalizeTargetList(*cfg.DefaultTargets)
	}

	return []string{schema.DefaultTarget}, nil
}

// normalizeTargetList validates, normalizes, deduplicates, and sorts target paths.
func normalizeTargetList(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))

	for _, item := range raw {
		norm, err := naming.NormalizeTargetPath(item)
		if err != nil {
			return nil, &InvalidTargetError{Target: item, Err: err}
		}

		out = append(out, norm)
	}

	return sortedUniqueStrings(out), nil
}

// PreflightInitProfiles performs a read-only check that every requested profile
// exists in <homeDir>/config.json without creating homeDir or acquiring locks.
func PreflightInitProfiles(homeDir string, profiles []string) error {
	if len(profiles) == 0 {
		return nil
	}

	cfg, err := schema.LoadConfig(filepath.Join(homeDir, schema.ConfigFilename))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	_, err = validateProfilesExist(profiles, cfg)

	return err
}

// validateProfilesExist verifies that every requested profile exists in
// cfg.Profiles, returning *UnknownProfileError with fuzzy suggestions on the
// first missing profile.
func validateProfilesExist(requested []string, cfg *schema.Config) ([]string, error) {
	if len(requested) == 0 {
		return []string{}, nil
	}

	var available []string
	if cfg != nil && cfg.Profiles != nil {
		available = slices.Sorted(maps.Keys(cfg.Profiles))
	}

	for _, name := range requested {
		if cfg == nil || cfg.Profiles == nil {
			return nil, &UnknownProfileError{
				Profile:     name,
				Suggestions: naming.Suggest(name, available, 3),
			}
		}

		if _, ok := cfg.Profiles[name]; !ok {
			return nil, &UnknownProfileError{
				Profile:     name,
				Suggestions: naming.Suggest(name, available, 3),
			}
		}
	}

	return sortedUniqueStrings(requested), nil
}

// ResolveInitRoot determines the target project directory: --dir when provided,
// otherwise the Git repository root of workDir, falling back to workDir itself.
func ResolveInitRoot(ctx context.Context, workDir, dirFlag string) (string, error) {
	return resolveInitRoot(ctx, workDir, dirFlag)
}

// PreflightInitManifest verifies that manifestPath can be created or
// overwritten (returning ErrManifestExists when force is false).
func PreflightInitManifest(manifestPath string, force bool) error {
	return preflightInitManifest(manifestPath, force)
}

// ResolveInitTargets selects and normalizes target directories using the
// precedence: explicit --targets -> config.json defaultTargets -> [".agents/skills"].
func ResolveInitTargets(explicit []string, cfg *schema.Config) ([]string, error) {
	return resolveInitTargets(explicit, cfg)
}

// PreflightInitState validates target containment, symlink capability,
// ignore-file health, and projects.json readability before any init mutations.
func PreflightInitState(
	ctx context.Context,
	opts InitOptions,
	projectRoot string,
	targets, active []string,
	effectiveMode string,
) error {
	return preflightInitState(ctx, opts, projectRoot, targets, active, effectiveMode)
}
