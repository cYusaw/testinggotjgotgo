// Package cli implements the ars command-line interface.
package cli

import (
	"ars/internal/naming"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
)

// Version is overridden at build time via ldflags.
var Version = "0.1.0-dev"

type commandSpec struct {
	name    string
	summary string
	usage   string
	flags   []FlagDef
	run     func(ctx context.Context, env *runEnv, parsed *ParsedFlags) error
}

type runOptions struct {
	stdin       io.Reader
	stdout      io.Writer
	stderr      io.Writer
	stdinIsTTY  *bool
	stdoutIsTTY *bool
}

type runEnv struct {
	stdin       io.Reader
	stdout      io.Writer
	stderr      io.Writer
	stdinIsTTY  bool
	stdoutIsTTY bool
	global      GlobalOptions
	registry    map[string]commandSpec
}

// Run executes the ars CLI and returns a process exit code.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runWithOptions(ctx, args, runOptions{
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	})
}

func runWithOptions(ctx context.Context, args []string, opts runOptions) int {
	if code, ok := signalExitCode(ctx); ok {
		return code
	}

	env := &runEnv{
		stdin:       opts.stdin,
		stdout:      opts.stdout,
		stderr:      opts.stderr,
		stdinIsTTY:  resolveTTY(opts.stdin, opts.stdinIsTTY),
		stdoutIsTTY: resolveTTY(opts.stdout, opts.stdoutIsTTY),
		registry:    defaultRegistry(),
	}

	code := dispatch(ctx, env, args)
	if sigCode, ok := signalExitCode(ctx); ok {
		return sigCode
	}

	return code
}

func resolveTTY(stream any, override *bool) bool {
	if override != nil {
		return *override
	}

	f, ok := stream.(*os.File)
	if !ok {
		return false
	}

	info, err := f.Stat()
	if err != nil {
		return false
	}

	return (info.Mode() & os.ModeCharDevice) != 0
}

func defaultRegistry() map[string]commandSpec {
	return map[string]commandSpec{
		cmdHelpName: {
			name:    cmdHelpName,
			summary: "Show help for ars or a specific command",
			usage:   "ars help [command]",
			run:     runHelp,
		},
		"version": {
			name:    "version",
			summary: "Print the ars version",
			usage:   "ars version [--json]",
			run:     runVersion,
		},
	}
}

func dispatch(ctx context.Context, env *runEnv, args []string) int {
	cmdName, rest := extractCommandName(args, env.registry)
	if cmdName == "" {
		return dispatchNoCommand(ctx, env, args)
	}

	spec, ok := env.registry[cmdName]
	if !ok {
		return dispatchUnknownCommand(env, cmdName, args)
	}

	defs := append(GlobalFlagDefs(), spec.flags...)

	parsed, err := ParseFlags(rest, defs)
	if err != nil {
		return handleCommandError(env, err, hasJSONFlag(args))
	}

	global, err := ResolveGlobalOptions(parsed)
	if err != nil {
		return handleCommandError(env, err, parsed.Bools["json"])
	}

	env.global = global

	if global.Help && spec.name != cmdHelpName {
		if global.JSON {
			return handleCommandError(env, &UsageError{
				Message: "command \"help\" does not support --json",
			}, true)
		}

		if err := printCommandHelp(env.stdout, spec); err != nil {
			return handleCommandError(env, err, false)
		}

		return ExitOK
	}

	if err := spec.run(ctx, env, parsed); err != nil {
		return handleCommandError(env, err, global.JSON)
	}

	return ExitOK
}

func dispatchNoCommand(ctx context.Context, env *runEnv, args []string) int {
	parsed, err := ParseFlags(args, GlobalFlagDefs())
	if err != nil {
		return handleCommandError(env, err, hasJSONFlag(args))
	}

	global, err := ResolveGlobalOptions(parsed)
	if err != nil {
		return handleCommandError(env, err, parsed.Bools["json"])
	}

	env.global = global

	if global.Version {
		if err := runVersion(ctx, env, parsed); err != nil {
			return handleCommandError(env, err, global.JSON)
		}

		return ExitOK
	}

	if global.JSON {
		return handleCommandError(env, &UsageError{
			Message: "command \"help\" does not support --json",
		}, true)
	}

	if err := printRootUsage(env.stdout, env.registry); err != nil {
		return handleCommandError(env, err, false)
	}

	return ExitOK
}

func dispatchUnknownCommand(env *runEnv, cmdName string, args []string) int {
	candidates := registeredCommandNames(env.registry)
	err := &UsageError{
		Message:     fmt.Sprintf("unknown command %q", cmdName),
		Suggestions: naming.Suggest(cmdName, candidates, 3),
	}

	return handleCommandError(env, err, hasJSONFlag(args))
}

func extractCommandName(args []string, _ map[string]commandSpec) (string, []string) {
	globalByLong, globalByShort, _ := indexFlagDefs(GlobalFlagDefs())

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			return "", args
		}

		if tok == "-" || !hasFlagPrefix(tok) {
			rest := make([]string, 0, len(args)-1)
			rest = append(rest, args[:i]...)
			rest = append(rest, args[i+1:]...)

			return tok, rest
		}

		if flagTakesSeparateValue(tok, globalByLong, globalByShort) {
			i++
		}
	}

	return "", args
}

func hasFlagPrefix(tok string) bool {
	return len(tok) > 1 && tok[0] == '-'
}

func flagTakesSeparateValue(tok string, byLong, byShort map[string]FlagDef) bool {
	if len(tok) > 2 && tok[:2] == "--" {
		name := tok[2:]
		for j := range len(name) {
			if name[j] == '=' {
				return false
			}
		}

		def, ok := byLong[name]

		return ok && def.Kind != FlagBool
	}

	if len(tok) == 2 && tok[0] == '-' {
		def, ok := byShort[tok[1:]]

		return ok && def.Kind != FlagBool
	}

	return false
}

func hasJSONFlag(args []string) bool {
	for _, tok := range args {
		if tok == "--" {
			return false
		}

		if tok == "--json" || tok == "--json=true" {
			return true
		}
	}

	return false
}

func handleCommandError(env *runEnv, err error, jsonMode bool) int {
	if errors.Is(err, ErrEmptyStdinSelection) {
		return ExitOK
	}

	if _, ok := errors.AsType[*AbortError](err); ok {
		return ExitFindings
	}

	if usageErr, ok := errors.AsType[*UsageError](err); ok {
		return writeErrorOutput(
			env.stdout,
			env.stderr,
			ExitUsage,
			ErrorBody{
				Message:     usageErr.Message,
				Hint:        usageErr.Hint,
				Suggestions: usageErr.Suggestions,
			},
			jsonMode,
			env.stdoutIsTTY,
		)
	}

	if rtErr, ok := errors.AsType[*RuntimeError](err); ok {
		return writeErrorOutput(
			env.stdout,
			env.stderr,
			ExitRuntime,
			ErrorBody{
				Message: rtErr.Message,
				Hint:    rtErr.Hint,
			},
			jsonMode,
			env.stdoutIsTTY,
		)
	}

	return writeErrorOutput(
		env.stdout,
		env.stderr,
		ExitRuntime,
		ErrorBody{Message: err.Error()},
		jsonMode,
		env.stdoutIsTTY,
	)
}

func runHelp(_ context.Context, env *runEnv, parsed *ParsedFlags) error {
	if env.global.JSON {
		return &UsageError{Message: "command \"help\" does not support --json"}
	}

	if len(parsed.Positionals) == 0 {
		return printRootUsage(env.stdout, env.registry)
	}

	if len(parsed.Positionals) > 1 {
		return &UsageError{
			Message: "help accepts at most one command name",
			Hint:    "usage: ars help [command]",
		}
	}

	target := parsed.Positionals[0]

	spec, ok := env.registry[target]
	if !ok {
		return &UsageError{
			Message:     fmt.Sprintf("unknown command %q", target),
			Suggestions: naming.Suggest(target, registeredCommandNames(env.registry), 3),
		}
	}

	return printCommandHelp(env.stdout, spec)
}

func runVersion(_ context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("version does not accept positional arguments (got %q)", parsed.Positionals[0]),
		}
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, VersionOutput{Version: Version}, env.stdoutIsTTY)
	}

	if _, err := fmt.Fprintf(env.stdout, "ars %s\n", Version); err != nil {
		return fmt.Errorf("write version: %w", err)
	}

	return nil
}

func registeredCommandNames(registry map[string]commandSpec) []string {
	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}

	slices.Sort(names)

	return names
}

func printRootUsage(w io.Writer, registry map[string]commandSpec) error {
	if _, err := fmt.Fprint(
		w,
		"ars — local-first skill manager for AI coding agents\n\n"+
			"Usage: ars <command> [flags]\n\n"+
			"Commands:\n",
	); err != nil {
		return fmt.Errorf("write usage: %w", err)
	}

	for _, name := range registeredCommandNames(registry) {
		spec := registry[name]
		if _, err := fmt.Fprintf(w, "  %-10s %s\n", spec.name, spec.summary); err != nil {
			return fmt.Errorf("write usage: %w", err)
		}
	}

	if _, err := fmt.Fprint(w, "\nRun 'ars help <command>' for command details.\n"); err != nil {
		return fmt.Errorf("write usage: %w", err)
	}

	return nil
}

func printCommandHelp(w io.Writer, spec commandSpec) error {
	if _, err := fmt.Fprintf(w, "%s — %s\n\nUsage: %s\n", spec.name, spec.summary, spec.usage); err != nil {
		return fmt.Errorf("write command help: %w", err)
	}

	return nil
}
