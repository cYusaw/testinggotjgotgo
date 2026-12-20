// File cmd_targets.go implements the "ars targets" (alias "target") command
// with list, add, and rm/remove subcommands.

package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	targetsSubList   = "list"
	targetsSubAdd    = "add"
	targetsSubRm     = "rm"
	targetsSubRemove = "remove"
)

// targetsSubcommands lists supported "ars targets" subcommands in display order.
var targetsSubcommands = []string{
	targetsSubList,
	targetsSubAdd,
	targetsSubRm,
	targetsSubRemove,
}

// TargetsListOutput is the JSON response payload for "ars targets [list] --json".
type TargetsListOutput struct {
	Targets []project.TargetInfo `json:"targets"`
}

// targetsCommandSpec returns the commandSpec for "ars targets".
func targetsCommandSpec() commandSpec {
	return commandSpec{
		name:    "targets",
		aliases: []string{"target"},
		summary: "Manage project target skill directories",
		usage:   "ars targets [list|add <path...>|rm <path...>]",
		run:     runTargets,
	}
}

// runTargets dispatches "ars targets" subcommands, defaulting to "list".
func runTargets(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	sub := targetsSubList
	args := parsed.Positionals

	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}

	switch sub {
	case targetsSubList:
		return runTargetsList(env, args)
	case targetsSubAdd:
		return runTargetsAdd(ctx, env, args)
	case targetsSubRm, targetsSubRemove:
		return runTargetsRm(ctx, env, args)
	default:
		return &UsageError{
			Message:     fmt.Sprintf("unknown targets subcommand %q", sub),
			Suggestions: naming.Suggest(sub, targetsSubcommands, 3),
			Hint:        "valid subcommands: list, add, rm",
		}
	}
}

// runTargetsList displays configured targets with managed and unmanaged counts.
func runTargetsList(env *runEnv, args []string) error {
	if len(args) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("targets list does not accept positional arguments (got %q)", args[0]),
			Hint:    "usage: ars targets [list]",
		}
	}

	projectRoot, err := findProjectRootForCLI(env.global)
	if err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	m, err := schema.LoadManifest(filepath.Join(projectRoot, project.ManifestFilename))
	if err != nil {
		return &RuntimeError{Message: err.Error(), Err: err}
	}

	items, err := project.ListTargets(projectRoot, homeDir, m)
	if err != nil {
		return &RuntimeError{Message: err.Error(), Err: err}
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, TargetsListOutput{Targets: items}, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	return writeTargetsListHuman(env, items)
}

// writeTargetsListHuman renders configured targets in aligned columns.
func writeTargetsListHuman(env *runEnv, items []project.TargetInfo) error {
	if len(items) == 0 {
		if _, err := fmt.Fprintln(env.stdout, "No targets configured."); err != nil {
			return fmt.Errorf("write targets list: %w", err)
		}

		return nil
	}

	tw := tabwriter.NewWriter(
		env.stdout,
		0,
		0,
		2,
		' ',
		0,
	)
	if _, err := fmt.Fprintln(tw, "TARGET\tMANAGED\tUNMANAGED"); err != nil {
		return fmt.Errorf("write targets header: %w", err)
	}

	for _, item := range items {
		if _, err := fmt.Fprintf(
			tw,
			"%s\t%d\t%d\n",
			item.Path,
			item.Managed,
			item.Unmanaged,
		); err != nil {
			return fmt.Errorf("write target row: %w", err)
		}
	}

	if err := tw.Flush(); err != nil {
		return fmt.Errorf("flush targets table: %w", err)
	}

	return nil
}

// runTargetsAdd validates and adds one or more target paths to ars.json.
func runTargetsAdd(ctx context.Context, env *runEnv, args []string) error {
	return runTargetsMutation(
		ctx,
		env,
		args,
		targetsSubAdd,
		project.AddTargets,
	)
}

// runTargetsRm removes one or more configured target paths from ars.json.
func runTargetsRm(ctx context.Context, env *runEnv, args []string) error {
	return runTargetsMutation(
		ctx,
		env,
		args,
		targetsSubRm,
		project.RemoveTargets,
	)
}

// runTargetsMutation executes a targets add/rm operation under the library
// lock (skipped on --dry-run) and writes formatted output.
func runTargetsMutation(
	ctx context.Context,
	env *runEnv,
	args []string,
	sub string,
	op func(context.Context, project.TargetsOptions) (project.TargetsResult, error),
) (retErr error) {
	cmdName := "targets " + sub
	if len(args) == 0 {
		return &UsageError{
			Message: cmdName + " requires at least one target path",
			Hint:    fmt.Sprintf("usage: ars %s <path...>", cmdName),
		}
	}

	projectRoot, err := preflightTargetsMutationArgs(env, sub, args)
	if err != nil {
		return err
	}

	homeDir, err := resolveHomeDir(env.global)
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

	res, err := op(ctx, project.TargetsOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Targets:     args,
		DryRun:      env.global.DryRun,
		Now:         time.Now().UTC(),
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

	emitTargetsVerboseLogs(env, sub, res)

	return writeTargetsMutationOutput(env, cmdName, res)
}

// writeTargetsMutationOutput emits JSON or human output for targets add/rm and
// returns *FindingsError (exit 3) on unmanaged conflicts or partial unknowns.
func writeTargetsMutationOutput(env *runEnv, cmdName string, res project.TargetsResult) error {
	warnings, errMsgs := collectTargetsDiagnostics(res)

	if env.global.JSON {
		envelope := NewMutatingEnvelope(cmdName, env.global.DryRun)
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
		if err := writeTargetsHumanSummary(
			env,
			cmdName,
			res,
			warnings,
		); err != nil {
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

// collectTargetsDiagnostics gathers warnings and conflict/partial-failure
// messages from a TargetsResult.
func collectTargetsDiagnostics(res project.TargetsResult) ([]string, []string) {
	warnings := make([]string, 0)
	errMsgs := make([]string, 0)

	if res.EmptyTargetsWarning {
		warnings = append(
			warnings,
			"targets is now empty; skills will not be linked anywhere until a target is added",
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

	for _, u := range res.UnknownTargets {
		errMsgs = append(errMsgs, fmt.Sprintf("target %q is not configured in ars.json", u))
	}

	for _, skill := range res.MissingStore {
		if src, ok := res.MissingStoreSources[skill]; ok && src != "" {
			errMsgs = append(
				errMsgs,
				fmt.Sprintf(
					"skill %q is not installed in store; run 'ars sync --fetch' (or 'ars add %s')",
					skill,
					src,
				),
			)
		} else {
			errMsgs = append(
				errMsgs,
				fmt.Sprintf("skill %q is not installed in store; run 'ars add <source>'", skill),
			)
		}
	}

	return warnings, errMsgs
}

// writeTargetsHumanSummary writes the human summary line and warnings for
// targets add/rm.
func writeTargetsHumanSummary(env *runEnv, cmdName string, res project.TargetsResult, warnings []string) error {
	prefix := ""
	if env.global.DryRun {
		prefix = dryRunPrefix
	}

	switch cmdName {
	case "targets add":
		if len(res.Added) == 0 {
			if _, err := fmt.Fprintf(env.stdout, "%stargets unchanged\n", prefix); err != nil {
				return fmt.Errorf("write targets output: %w", err)
			}
		} else {
			if _, err := fmt.Fprintf(
				env.stdout,
				"%sAdded target(s): %s\n",
				prefix,
				strings.Join(res.Added, ", "),
			); err != nil {
				return fmt.Errorf("write targets output: %w", err)
			}
		}
	case "targets rm":
		if _, err := fmt.Fprintf(
			env.stdout,
			"%sRemoved target(s): %s\n",
			prefix,
			strings.Join(res.Removed, ", "),
		); err != nil {
			return fmt.Errorf("write targets output: %w", err)
		}
	}

	for _, w := range warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", w)
	}

	return nil
}

// emitTargetsVerboseLogs writes verbose symlink, hygiene, and no-op diagnostics
// to stderr when --verbose is active.
func emitTargetsVerboseLogs(env *runEnv, sub string, res project.TargetsResult) {
	emitVerboseSymlinkActions(env, res.Actions)
	emitVerboseExcludeSkippedNoGit(env, res.ExcludeSkippedNoGit)

	isNoOpAdd := sub == targetsSubAdd && len(res.Added) == 0
	if env.global.Verbose && isNoOpAdd {
		_, _ = fmt.Fprintln(env.stderr, "verbose: targets unchanged")
	}
}

// preflightTargetsMutationArgs validates target path syntax, locates the
// project root, and pre-validates targets rm arguments before locking homeDir.
func preflightTargetsMutationArgs(env *runEnv, sub string, args []string) (string, error) {
	for _, raw := range args {
		if _, err := naming.NormalizeTargetPath(raw); err != nil {
			return "", &UsageError{Message: fmt.Sprintf("invalid target path %q: %v", raw, err)}
		}
	}

	projectRoot, err := findProjectRootForCLI(env.global)
	if err != nil {
		return "", err
	}

	if sub == targetsSubRm {
		if err := project.PreflightRemoveTargets(projectRoot, args); err != nil {
			return "", mapProjectError(err)
		}
	}

	return projectRoot, nil
}
