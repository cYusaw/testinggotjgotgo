// File cmd_config_project.go implements the project-scoped "ars config --project"
// subcommands (list, get, set, unset, path) restricted strictly to ignoreMode
// with immediate Git hygiene refresh on mutation.

package cli

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

// flagProject names the --project flag that scopes config operations to ars.json.
const flagProject = "project"

// runConfigProject dispatches "ars config --project" subcommands, enforcing
// project-scope restrictions (only ignoreMode; no add/rm).
func runConfigProject(ctx context.Context, env *runEnv, homeDir, sub string, args []string) error {
	switch sub {
	case configSubAdd, configSubRm, configSubRemove:
		return &UsageError{
			Message: fmt.Sprintf("config --project does not support %q", sub),
			Hint:    "Project config only supports list, get, set, unset, and path for ignoreMode.",
		}
	case configSubList:
		return runConfigProjectList(env, homeDir, args)
	case configSubGet:
		return runConfigProjectGet(env, homeDir, args)
	case configSubSet:
		return runConfigProjectSet(
			ctx,
			env,
			homeDir,
			args,
		)
	case configSubUnset:
		return runConfigProjectUnset(
			ctx,
			env,
			homeDir,
			args,
		)
	case configSubPath:
		return runConfigProjectPath(env, args)
	default:
		return &UsageError{
			Message: fmt.Sprintf("unknown config subcommand %q", sub),
			Suggestions: naming.Suggest(
				sub,
				[]string{configSubList, configSubGet, configSubSet, configSubUnset, configSubPath},
				3,
			),
			Hint: "valid project config subcommands: list, get, set, unset, path",
		}
	}
}

// runConfigProjectList displays project-scoped ignoreMode and its provenance.
func runConfigProjectList(env *runEnv, homeDir string, args []string) error {
	if len(args) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("config --project list does not accept positional arguments (got %q)", args[0]),
			Hint:    "usage: ars config --project [list]",
		}
	}

	projectRoot, err := findProjectRootForCLI(env.global)
	if err != nil {
		return err
	}

	m, cfg, err := loadProjectAndConfigForCLI(projectRoot, homeDir)
	if err != nil {
		return err
	}

	mode, src := project.ResolveIgnoreMode(m, cfg)

	if env.global.JSON {
		return WriteJSON(
			env.stdout,
			ConfigListOutput{
				Scope:        "project",
				Values:       map[string]any{schema.KeyIgnoreMode: mode},
				EnvOverrides: map[string]string{},
			},
			env.stdoutIsTTY,
		)
	}

	if env.global.Quiet {
		return nil
	}

	if _, err := fmt.Fprintf(
		env.stdout,
		"%-30s = %s (%s)\n",
		schema.KeyIgnoreMode,
		mode,
		src,
	); err != nil {
		return fmt.Errorf("write project config list: %w", err)
	}

	return nil
}

// runConfigProjectGet prints the effective project ignoreMode. It intentionally
// ignores --quiet so scripts can capture the value directly.
func runConfigProjectGet(env *runEnv, homeDir string, args []string) error {
	if len(args) != 1 {
		return &UsageError{
			Message: "config --project get requires exactly one key",
			Hint:    "usage: ars config --project get ignoreMode",
		}
	}

	if err := validateProjectConfigKey(args[0]); err != nil {
		return err
	}

	projectRoot, err := findProjectRootForCLI(env.global)
	if err != nil {
		return err
	}

	m, cfg, err := loadProjectAndConfigForCLI(projectRoot, homeDir)
	if err != nil {
		return err
	}

	mode, src := project.ResolveIgnoreMode(m, cfg)

	if env.global.JSON {
		return WriteJSON(
			env.stdout,
			ConfigGetOutput{
				Key:    schema.KeyIgnoreMode,
				Value:  mode,
				Source: string(src),
			},
			env.stdoutIsTTY,
		)
	}

	if _, err := fmt.Fprintln(env.stdout, mode); err != nil {
		return fmt.Errorf("write project config value: %w", err)
	}

	return nil
}

// runConfigProjectPath prints the resolved absolute path of <project-root>/ars.json.
// It intentionally ignores --quiet so scripts can consume the path directly.
func runConfigProjectPath(env *runEnv, args []string) error {
	if len(args) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("config --project path does not accept positional arguments (got %q)", args[0]),
			Hint:    "usage: ars config --project path",
		}
	}

	projectRoot, err := findProjectRootForCLI(env.global)
	if err != nil {
		return err
	}

	manifestPath, err := filepath.Abs(filepath.Join(projectRoot, project.ManifestFilename))
	if err != nil {
		return &RuntimeError{
			Message: fmt.Sprintf("resolve manifest path: %v", err),
			Err:     err,
		}
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, ConfigPathOutput{Path: manifestPath}, env.stdoutIsTTY)
	}

	if _, err := fmt.Fprintln(env.stdout, manifestPath); err != nil {
		return fmt.Errorf("write project config path: %w", err)
	}

	return nil
}

// runConfigProjectSet persists ignoreMode in ars.json and immediately
// refreshes Git hygiene.
func runConfigProjectSet(ctx context.Context, env *runEnv, homeDir string, args []string) error {
	if len(args) != 2 {
		return &UsageError{
			Message: "config --project set requires a key and a value",
			Hint:    "usage: ars config --project set ignoreMode <exclude|gitignore|none>",
		}
	}

	key, val := args[0], args[1]
	if err := validateProjectConfigKey(key); err != nil {
		return err
	}

	if !schema.IsValidIgnoreMode(val) {
		return &UsageError{
			Message: fmt.Sprintf("invalid value %q for %s (must be exclude, gitignore, or none)", val, key),
		}
	}

	return mutateProjectIgnoreMode(
		ctx,
		env,
		homeDir,
		"config set",
		func(m *schema.Manifest) (bool, ActionItem, string) {
			if m.IgnoreMode != nil && *m.IgnoreMode == val {
				return false, ActionItem{}, key + " unchanged"
			}

			m.IgnoreMode = new(val)
			detail := fmt.Sprintf("set %s = %s", key, val)

			return true, ActionItem{Kind: "set", Target: key, Detail: detail}, fmt.Sprintf("%s = %s", key, val)
		},
	)
}

// runConfigProjectUnset clears ignoreMode from ars.json and immediately
// refreshes Git hygiene.
func runConfigProjectUnset(ctx context.Context, env *runEnv, homeDir string, args []string) error {
	if len(args) != 1 {
		return &UsageError{
			Message: "config --project unset requires exactly one key",
			Hint:    "usage: ars config --project unset ignoreMode",
		}
	}

	key := args[0]
	if err := validateProjectConfigKey(key); err != nil {
		return err
	}

	return mutateProjectIgnoreMode(
		ctx,
		env,
		homeDir,
		"config unset",
		func(m *schema.Manifest) (bool, ActionItem, string) {
			if m.IgnoreMode == nil {
				return false, ActionItem{}, key + " already unset"
			}

			m.IgnoreMode = nil
			detail := "unset " + key

			return true, ActionItem{Kind: "unset", Target: key, Detail: detail}, detail
		},
	)
}

// mutateProjectIgnoreMode runs a project-manifest ignoreMode update under the
// library lock (skipped on --dry-run) and immediately refreshes Git hygiene.
func mutateProjectIgnoreMode(
	ctx context.Context,
	env *runEnv,
	homeDir, cmdName string,
	mutate func(m *schema.Manifest) (changed bool, action ActionItem, summary string),
) (retErr error) {
	projectRoot, err := findProjectRootForCLI(env.global)
	if err != nil {
		return err
	}

	var lock *fsx.Lock

	if !env.global.DryRun {
		lock, err = acquireLibraryLockRuntime(ctx, homeDir, cmdName)
		if err != nil {
			return err
		}

		defer func() {
			if lock != nil {
				releaseConfigLock(env, lock, &retErr)
			}
		}()
	}

	m, cfg, err := loadProjectAndConfigForCLI(projectRoot, homeDir)
	if err != nil {
		return err
	}

	changed, action, summary := mutate(m)
	manifestPath := filepath.Join(projectRoot, project.ManifestFilename)
	resolved := project.ResolveActive(m, cfg)
	effectiveMode, _ := project.ResolveIgnoreMode(m, cfg)

	hygieneRes, err := applyProjectIgnoreModeAndHygiene(ctx, projectIgnoreModeOp{
		dryRun:        env.global.DryRun,
		projectRoot:   projectRoot,
		homeDir:       homeDir,
		manifestPath:  manifestPath,
		manifest:      m,
		active:        resolved.Active,
		effectiveMode: effectiveMode,
		changed:       changed,
	})
	if err != nil {
		return mapProjectError(err)
	}

	if lock != nil {
		unlockErr := lock.Unlock()
		lock = nil

		if unlockErr != nil {
			return &RuntimeError{Message: unlockErr.Error(), Err: unlockErr}
		}
	}

	if env.global.Verbose {
		logVerboseConfigMutation(
			env,
			manifestPath,
			changed,
			summary,
		)
		emitVerboseSymlinkActions(env, hygieneRes.Actions)
		emitVerboseExcludeSkippedNoGit(env, hygieneRes.ExcludeSkippedNoGit)
	}

	emitWorktreeWarning(env, hygieneRes.WorktreeWarning)

	return writeProjectConfigMutationOutput(
		env,
		cmdName,
		changed,
		action,
		hygieneRes.Actions,
		summary,
	)
}

// writeProjectConfigMutationOutput emits JSON or human output for a project
// config mutation.
func writeProjectConfigMutationOutput(
	env *runEnv,
	cmdName string,
	changed bool,
	action ActionItem,
	hygieneActions []project.SymlinkAction,
	summary string,
) error {
	if env.global.JSON {
		envelope := NewMutatingEnvelope(cmdName, env.global.DryRun)
		if changed {
			envelope.Actions = append(envelope.Actions, action)
		}

		envelope.Actions = append(envelope.Actions, toActionItems(hygieneActions)...)

		return WriteJSON(env.stdout, envelope, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	prefix := ""
	if env.global.DryRun {
		prefix = dryRunPrefix
	}

	if _, err := fmt.Fprintf(
		env.stdout,
		"%s%s\n",
		prefix,
		summary,
	); err != nil {
		return fmt.Errorf("write project config output: %w", err)
	}

	return nil
}

// validateProjectConfigKey enforces that project-scoped config only operates
// on ignoreMode, returning a UsageError with suggestions otherwise.
func validateProjectConfigKey(key string) error {
	if key == schema.KeyIgnoreMode {
		return nil
	}

	return &UsageError{
		Message: fmt.Sprintf(
			"key %q is not supported with --project (only %q is project-scoped)",
			key,
			schema.KeyIgnoreMode,
		),
		Suggestions: naming.Suggest(key, []string{schema.KeyIgnoreMode}, 1),
		Hint:        "Project config only supports ignoreMode.",
	}
}

// loadProjectAndConfigForCLI loads ars.json and config.json, mapping errors to
// *RuntimeError.
func loadProjectAndConfigForCLI(projectRoot, homeDir string) (*schema.Manifest, *schema.Config, error) {
	m, err := schema.LoadManifest(filepath.Join(projectRoot, project.ManifestFilename))
	if err != nil {
		return nil, nil, &RuntimeError{Message: err.Error(), Err: err}
	}

	cfg, err := loadConfigForCLI(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return nil, nil, err
	}

	return m, cfg, nil
}

// projectIgnoreModeOp bundles the inputs for applyProjectIgnoreModeAndHygiene.
type projectIgnoreModeOp struct {
	dryRun        bool
	projectRoot   string
	homeDir       string
	manifestPath  string
	manifest      *schema.Manifest
	active        []string
	effectiveMode string
	changed       bool
}

// applyProjectIgnoreModeAndHygiene preflights Git hygiene before saving
// ars.json and then refreshes ignore files when not in dry-run mode.
func applyProjectIgnoreModeAndHygiene(ctx context.Context, op projectIgnoreModeOp) (project.HygieneResult, error) {
	hygieneRes, err := project.RefreshGitHygiene(
		ctx,
		op.projectRoot,
		op.manifest.Targets,
		op.active,
		op.effectiveMode,
		true,
	)
	if err != nil || op.dryRun {
		return hygieneRes, err
	}

	if op.changed {
		if err := schema.SaveManifest(op.manifestPath, op.homeDir, op.manifest); err != nil {
			return project.HygieneResult{}, err
		}
	}

	return project.RefreshGitHygiene(
		ctx,
		op.projectRoot,
		op.manifest.Targets,
		op.active,
		op.effectiveMode,
		false,
	)
}
