// File cmd_init.go implements the "ars init" command for initializing a
// project manifest, optionally adopting existing in-target skills (--adopt or
// interactive TTY offer), attaching profiles, linking active skills, updating
// Git hygiene, and registering the project in projects.json.

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/syncer"
)

const (
	flagTargets = "targets"
	flagTarget  = "target"
	flagDir     = "dir"
	flagForce   = "force"
	flagAdopt   = "adopt"
)

// initCommandSpec returns the commandSpec for "ars init".
func initCommandSpec() commandSpec {
	return commandSpec{
		name:    "init",
		summary: "Initialize ars.json in the current project",
		usage:   "ars init [--targets <path>...] [--profile|-p <p>...] [--ignore <mode>] [--dir <path>] [--adopt] [--on-conflict skip|rename|replace] [--force|-f]",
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
			{Long: flagAdopt, Kind: FlagBool, Usage: "Adopt existing unmanaged in-target skills into ~/.ars"},
			{Long: flagOnConflict, Kind: FlagString, Usage: "Conflict policy with --adopt (skip, rename, replace)"},
			{Long: flagForce, Short: "f", Kind: FlagBool, Usage: "Overwrite an existing ars.json (and confirm Git-tracked adoption)"},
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

	rawTargets := append(
		splitCommaFlags(parsed.StringSlices[flagTargets]),
		splitCommaFlags(parsed.StringSlices[flagTarget])...,
	)

	opts := syncer.InitAdoptOptions{
		HomeDir:    homeDir,
		WorkDir:    workDir,
		DirFlag:    parsed.Strings[flagDir],
		Targets:    rawTargets,
		Profiles:   parsed.StringSlices[flagProfile],
		IgnoreMode: parsed.Strings[flagIgnore],
		Adopt:      parsed.Bools[flagAdopt],
		Yes:        env.global.Yes,
		Force:      parsed.Bools[flagForce],
		DryRun:     env.global.DryRun,
		OnConflict: library.ConflictMode(parsed.Strings[flagOnConflict]),
		Now:        func() time.Time { return time.Now().UTC() },
	}

	attachInitInteractiveCallbacks(env, &opts)

	res, err := syncer.InitWithAdopt(ctx, opts)
	if err != nil {
		return mapInitAdoptError(env, err)
	}

	emitVerboseLibraryActions(env, res.ImportActions, env.global.DryRun)
	emitVerboseSymlinkActions(env, res.Init.Actions)
	emitVerboseExcludeSkippedNoGit(env, res.Init.ExcludeSkippedNoGit)

	return writeInitOutput(env, res)
}

// attachInitInteractiveCallbacks attaches TTY-only offer, Git-tracked, and
// conflict prompts when stdin is interactive and --json is off.
func attachInitInteractiveCallbacks(env *runEnv, opts *syncer.InitAdoptOptions) {
	if !env.stdinIsTTY || env.global.JSON {
		return
	}

	if !opts.Adopt && !opts.Yes && !opts.DryRun {
		opts.OfferAdopt = func(count int, targets []string) (bool, error) {
			return promptOfferAdopt(env, count, targets)
		}
	}

	opts.ConfirmGitTracked = func(tracked []string) error {
		return promptGitTrackedConfirm(env, tracked, "Adopting")
	}
	opts.ResolveConflict = func(
		skill, suggested string,
		existingKind schema.SkillKind,
		reserved map[string]struct{},
	) (library.ConflictMode, string, error) {
		return promptImportConflict(env, skill, suggested, existingKind, reserved)
	}
}

// promptOfferAdopt prompts once in an interactive TTY to adopt discovered
// unmanaged skills, defaulting to No (Enter or n leaves them untouched and
// completes init with exit 0).
func promptOfferAdopt(env *runEnv, count int, targets []string) (bool, error) {
	_, _ = fmt.Fprintf(
		env.stderr,
		"Found %d existing skill(s) in %s — adopt into ~/.ars now? [y/N]: ",
		count,
		strings.Join(targets, ", "),
	)

	scanner := env.scanner()
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return false, &RuntimeError{Message: fmt.Sprintf("read adopt confirmation: %v", err), Err: err}
		}

		return false, nil
	}

	ans := strings.ToLower(strings.TrimSpace(scanner.Text()))

	return ans == "y" || ans == "yes", nil
}

// mapInitAdoptError maps syncer.InitWithAdopt errors to CLI exit codes.
func mapInitAdoptError(env *runEnv, err error) error {
	if errors.Is(err, project.ErrManifestExists) {
		return emitInitManifestExists(env, err)
	}

	if _, ok := errors.AsType[*AbortError](err); ok {
		return err
	}

	if _, ok := errors.AsType[*syncer.OnConflictWithoutAdoptError](err); ok {
		return &UsageError{
			Message: err.Error(),
			Hint:    "Pass --adopt alongside --on-conflict.",
		}
	}

	if gtErr, ok := errors.AsType[*library.GitTrackedConfirmError](err); ok {
		return &UsageError{
			Message: fmt.Sprintf("Non-interactive terminal: re-run '%s'", gtErr.CommandHint),
			Hint:    fmt.Sprintf("Tracked path(s): %s (or pass --force).", strings.Join(gtErr.TrackedPaths, ", ")),
		}
	}

	if _, ok := errors.AsType[*library.InvalidConflictModeError](err); ok {
		return &UsageError{Message: err.Error(), Hint: hintConflictVals}
	}

	if _, ok := errors.AsType[*library.LockDriftError](err); ok {
		return handleLibraryMutationError(env, "init", env.global.DryRun, err)
	}

	if mapped := mapImportUsageError(err); mapped != nil {
		return mapped
	}

	if skillErr, ok := errors.AsType[*library.InvalidSkillNameError](err); ok {
		return &UsageError{Message: skillErr.Error()}
	}

	return mapProjectError(err)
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

	if mode, hasConflict := parsed.Strings[flagOnConflict]; hasConflict {
		if !parsed.Bools[flagAdopt] {
			return &UsageError{
				Message: "--on-conflict requires --adopt",
				Hint:    "Pass --adopt alongside --on-conflict.",
			}
		}

		if !library.IsValidConflictMode(mode) {
			return &UsageError{
				Message: fmt.Sprintf("invalid --on-conflict value %q", mode),
				Hint:    hintConflictVals,
			}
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
// returns *FindingsError (exit 3) when conflicts, skipped adoptions, or missing
// store skills occur.
func writeInitOutput(env *runEnv, res syncer.InitAdoptResult) error {
	warnings, errMsgs := collectInitDiagnostics(res)
	hasFindings := res.SkippedCount > 0 || len(errMsgs) > 0

	if env.global.JSON {
		envelope := NewMutatingEnvelope("init", env.global.DryRun)

		envelope.Actions = append(toLibraryActionItems(res.ImportActions), toActionItems(res.Init.Actions)...)
		envelope.Warnings = warnings
		envelope.Errors = errMsgs

		if err := WriteJSON(env.stdout, envelope, env.stdoutIsTTY); err != nil {
			return err
		}

		if hasFindings {
			return &FindingsError{}
		}

		return nil
	}

	emitWorktreeWarning(env, res.Init.WorktreeWarning)

	if !env.global.Quiet {
		if err := writeInitHumanSummary(env, res, warnings); err != nil {
			return err
		}
	}

	for _, msg := range errMsgs {
		_, _ = fmt.Fprintf(env.stderr, "error: %s\n", msg)
	}

	if hasFindings {
		return &FindingsError{}
	}

	return nil
}

// collectInitDiagnostics builds the warnings and conflict/missing-skill error
// lists for an InitAdoptResult.
func collectInitDiagnostics(res syncer.InitAdoptResult) ([]string, []string) {
	warnings := make([]string, 0, len(res.Warnings)+2)
	warnings = append(warnings, res.Warnings...)

	errMsgs := make([]string, 0, len(res.Errors)+len(res.Init.MissingStore)+len(res.Init.Conflicts))
	errMsgs = append(errMsgs, res.Errors...)

	if res.Init.UnmanagedCount > 0 && !res.DeclinedOffer {
		targetList := strings.Join(res.Init.UnmanagedTargets, ", ")
		firstTarget := res.Init.UnmanagedTargets[0]

		if res.Adopted {
			warnings = append(
				warnings,
				fmt.Sprintf(
					"%d unmanaged skill(s) remain in %s — run 'ars import %s --move --on-conflict rename|replace' to adopt them",
					res.Init.UnmanagedCount,
					targetList,
					firstTarget,
				),
			)
		} else {
			warnings = append(
				warnings,
				fmt.Sprintf(
					"Found %d existing skill(s) in %s — run 'ars import %s --move' to adopt them",
					res.Init.UnmanagedCount,
					targetList,
					firstTarget,
				),
			)
		}
	}

	if res.Init.StaleSymlinksHint {
		warnings = append(
			warnings,
			"Previously managed symlinks outside the new active set remain; run 'ars sync --prune' to remove them",
		)
	}

	for _, skill := range res.Init.MissingStore {
		errMsgs = append(
			errMsgs,
			fmt.Sprintf(
				"profile skill %q is not installed in the store — run 'ars add <source>' to install it",
				skill,
			),
		)
	}

	for _, c := range res.Init.Conflicts {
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
func writeInitHumanSummary(env *runEnv, res syncer.InitAdoptResult, warnings []string) error {
	prefix := ""
	if env.global.DryRun {
		prefix = dryRunPrefix
	}

	for _, s := range res.ImportResults {
		if _, err := fmt.Fprintln(env.stdout, formatImportSkillLine(prefix, s)); err != nil {
			return fmt.Errorf("write init output: %w", err)
		}
	}

	if _, err := fmt.Fprintf(
		env.stdout,
		"%sInitialized %s\n",
		prefix,
		res.Init.ManifestPath,
	); err != nil {
		return fmt.Errorf("write init output: %w", err)
	}

	for _, w := range warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	return nil
}
