// File cmd_init.go implements the "ars init" command for initializing a
// project manifest, attaching profiles, linking active skills, updating Git
// hygiene, and registering the project in projects.json.

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	flagTargets = "targets"
	flagTarget  = "target"
	flagDir     = "dir"
	flagForce   = "force"
)

// initCommandSpec returns the commandSpec for "ars init".
func initCommandSpec() commandSpec {
	return commandSpec{
		name:    "init",
		summary: "Initialize ars.json in the current project",
		usage:   "ars init [--targets <path>...] [--profile|-p <p>...] [--ignore <mode>] [--dir <path>] [--force|-f]",
		flags: []FlagDef{
			{Long: flagTargets, Kind: FlagStringSlice, Usage: "Target skill directory (repeatable, comma-separated)"},
			{Long: flagTarget, Kind: FlagStringSlice, Usage: "Alias for --targets"},
			{
				Long:  flagProfile,
				Short: "p",
				Kind:  FlagStringSlice,
				Usage: "Attach a named profile and link its skills (repeatable)",
			},
			{Long: flagIgnore, Kind: FlagString, Usage: "Project ignoreMode override (exclude, gitignore, none)"},
			{Long: flagDir, Kind: FlagString, Usage: "Initialize ars.json in this exact directory"},
			{Long: flagForce, Short: "f", Kind: FlagBool, Usage: "Overwrite an existing ars.json"},
		},
		run: runInit,
	}
}

// runInit executes "ars init".
func runInit(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if err := validateInitFlags(env, parsed); err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	workDir, err := resolveWorkDir(env.global)
	if err != nil {
		return err
	}

	if err := project.PreflightInitProfiles(homeDir, parsed.StringSlices[flagProfile]); err != nil {
		return mapProjectError(err)
	}

	res, err := executeInitWithLock(
		ctx,
		env,
		parsed,
		homeDir,
		workDir,
	)
	if err != nil {
		if errors.Is(err, project.ErrManifestExists) {
			return emitInitManifestExists(env, err)
		}

		return err
	}

	emitVerboseSymlinkActions(env, res.Actions)

	emitVerboseExcludeSkippedNoGit(env, res.ExcludeSkippedNoGit)

	return writeInitOutput(env, res)
}

// executeInitWithLock acquires the library lock (unless --dry-run) and invokes
// project.Init.
func executeInitWithLock(
	ctx context.Context,
	env *runEnv,
	parsed *ParsedFlags,
	homeDir, workDir string,
) (res project.InitResult, retErr error) {
	var lock *fsx.Lock

	if !env.global.DryRun {
		var err error

		lock, err = acquireConfigLock(ctx, homeDir, "init")
		if err != nil {
			return project.InitResult{}, err
		}

		defer func() {
			if lock != nil {
				releaseConfigLock(env, lock, &retErr)
			}
		}()
	}

	rawTargets := append(
		splitCommaFlags(parsed.StringSlices[flagTargets]),
		splitCommaFlags(parsed.StringSlices[flagTarget])...,
	)

	res, err := project.Init(ctx, project.InitOptions{
		HomeDir:    homeDir,
		WorkDir:    workDir,
		DirFlag:    parsed.Strings[flagDir],
		Targets:    rawTargets,
		Profiles:   parsed.StringSlices[flagProfile],
		IgnoreMode: parsed.Strings[flagIgnore],
		Force:      parsed.Bools[flagForce],
		DryRun:     env.global.DryRun,
		Now:        time.Now().UTC(),
	})
	if err != nil {
		if errors.Is(err, project.ErrManifestExists) {
			return project.InitResult{}, err
		}

		return project.InitResult{}, mapProjectError(err)
	}

	if lock != nil {
		unlockErr := lock.Unlock()
		lock = nil

		if unlockErr != nil {
			return project.InitResult{}, &RuntimeError{Message: unlockErr.Error(), Err: unlockErr}
		}
	}

	return res, nil
}

// validateInitFlags checks init-specific flag combinations, value validity,
// and --dir existence before touching disk or acquiring the library lock.
func validateInitFlags(env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("init does not accept positional arguments (got %q)", parsed.Positionals[0]),
			Hint:    "Use --dir <path> to specify a target project directory.",
		}
	}

	if dirFlag, hasDir := parsed.Strings[flagDir]; hasDir {
		if err := validateInitDirFlag(env.global.Cwd, dirFlag); err != nil {
			return err
		}
	}

	if mode, hasIgnore := parsed.Strings[flagIgnore]; hasIgnore && !schema.IsValidIgnoreMode(mode) {
		return &UsageError{
			Message: fmt.Sprintf("invalid --ignore value %q", mode),
			Hint:    "Valid values: exclude, gitignore, none.",
		}
	}

	rawTargets := append(
		splitCommaFlags(parsed.StringSlices[flagTargets]),
		splitCommaFlags(parsed.StringSlices[flagTarget])...,
	)
	for _, raw := range rawTargets {
		if _, err := naming.NormalizeTargetPath(raw); err != nil {
			return &UsageError{Message: fmt.Sprintf("invalid target path %q: %v", raw, err)}
		}
	}

	return nil
}

// validateInitDirFlag validates --dir mutual exclusion with -C and verifies
// that the path is non-empty and refers to an existing directory.
func validateInitDirFlag(cwd, dirFlag string) error {
	if cwd != "" {
		return &UsageError{
			Message: "flags --cwd (-C) and --dir are mutually exclusive",
			Hint:    "Pass either -C/--cwd or --dir, not both.",
		}
	}

	if dirFlag == "" {
		return &UsageError{
			Message: "--dir cannot be empty",
			Hint:    "Pass a non-empty directory path or omit --dir.",
		}
	}

	abs, err := filepath.Abs(dirFlag)
	if err != nil {
		return &UsageError{Message: fmt.Sprintf("invalid --dir directory %q: %v", dirFlag, err)}
	}

	info, err := os.Stat(abs)
	if err != nil {
		return &UsageError{Message: fmt.Sprintf("invalid --dir directory %q: %v", dirFlag, err)}
	}

	if !info.IsDir() {
		return &UsageError{Message: fmt.Sprintf("--dir path %q is not a directory", dirFlag)}
	}

	return nil
}

// emitInitManifestExists reports an existing-manifest guard refusal with exit 3.
func emitInitManifestExists(env *runEnv, err error) error {
	msg := err.Error() + " (pass --force to overwrite)"

	if env.global.JSON {
		envelope := NewMutatingEnvelope("init", env.global.DryRun)
		envelope.Errors = append(envelope.Errors, msg)

		if writeErr := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); writeErr != nil {
			return writeErr
		}

		return &FindingsError{}
	}

	_, _ = fmt.Fprintf(env.stderr, "error: %s\n", msg)

	return &FindingsError{}
}

// writeInitOutput writes JSON or human-readable output for "ars init" and
// returns *FindingsError (exit 3) when conflicts or missing store skills occur.
func writeInitOutput(env *runEnv, res project.InitResult) error {
	warnings, errMsgs := collectInitDiagnostics(res)

	if env.global.JSON {
		envelope := NewMutatingEnvelope("init", env.global.DryRun)
		envelope.Actions = toActionItems(res.Actions)
		envelope.Warnings = warnings
		envelope.Errors = errMsgs

		if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
			return err
		}

		if len(errMsgs) > 0 {
			return &FindingsError{}
		}

		return nil
	}

	emitWorktreeWarning(env, res.WorktreeWarning)

	if !env.global.Quiet {
		if err := writeInitHumanSummary(env, res, warnings); err != nil {
			return err
		}
	}

	for _, msg := range errMsgs {
		_, _ = fmt.Fprintf(env.stderr, "error: %s\n", msg)
	}

	if len(errMsgs) > 0 {
		return &FindingsError{}
	}

	return nil
}

// collectInitDiagnostics builds the warnings and conflict/missing-skill error
// lists for an InitResult.
func collectInitDiagnostics(res project.InitResult) ([]string, []string) {
	warnings := make([]string, 0)
	errMsgs := make([]string, 0)

	if res.UnmanagedCount > 0 {
		targetList := strings.Join(res.UnmanagedTargets, ", ")
		firstTarget := res.UnmanagedTargets[0]
		warnings = append(
			warnings,
			fmt.Sprintf(
				"Found %d existing skill(s) in %s — run 'ars import %s --move' to adopt them",
				res.UnmanagedCount,
				targetList,
				firstTarget,
			),
		)
	}

	if res.StaleSymlinksHint {
		warnings = append(
			warnings,
			"Previously managed symlinks outside the new active set remain; run 'ars sync --prune' to remove them",
		)
	}

	for _, skill := range res.MissingStore {
		errMsgs = append(
			errMsgs,
			fmt.Sprintf(
				"profile skill %q is not installed in the store — run 'ars add <source>' to install it",
				skill,
			),
		)
	}

	for _, c := range res.Conflicts {
		errMsgs = append(
			errMsgs,
			fmt.Sprintf(
				"unmanaged %s at %s/%s: %s",
				c.EntryKind,
				c.Target,
				c.Skill,
				c.Hint,
			),
		)
	}

	return warnings, errMsgs
}

// writeInitHumanSummary writes human-readable output and hints for "ars init".
func writeInitHumanSummary(env *runEnv, res project.InitResult, warnings []string) error {
	prefix := ""
	if env.global.DryRun {
		prefix = dryRunPrefix
	}

	if _, err := fmt.Fprintf(
		env.stdout,
		"%sInitialized %s\n",
		prefix,
		res.ManifestPath,
	); err != nil {
		return fmt.Errorf("write init output: %w", err)
	}

	for _, w := range warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	return nil
}
