// Package cli implements the ars command-line interface, including interspersed
// flag parsing, command dispatch, JSON and human output formatting, interactive
// selection prompts, stdin piping, and OS signal exit-code mapping.
//
// Exit codes follow fixed conventions across all commands: ExitOK (0),
// ExitRuntime (1), ExitUsage (2), ExitFindings (3), ExitSIGINT (130), and
// ExitSIGTERM (143). When --json is active, machine-readable payloads (including
// structured error envelopes) are written to stdout while human diagnostics
// remain on stderr.
package cli

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/naming"
)

//go:embed version.txt
var embeddedVersion string

// Version is overridden at build time via ldflags; when unset it defaults to
// the version stored in internal/cli/version.txt.
var Version string

func init() {
	if Version == "" {
		Version = strings.TrimSpace(embeddedVersion)
	}
}

// cmdVersionName is the canonical name of the built-in version command.
const cmdVersionName = "version"

// commandSpec registers a top-level subcommand, its help metadata, and handler.
type commandSpec struct {
	name    string
	aliases []string
	hidden  bool
	summary string
	usage   string
	flags   []FlagDef
	run     func(ctx context.Context, env *runEnv, parsed *ParsedFlags) error
}

// runOptions configures streams, optional TTY overrides, and environment
// lookups for runWithOptions. Nil TTY pointers fall back to os.ModeCharDevice
// detection on the stream; a nil getenv falls back to os.Getenv.
type runOptions struct {
	stdin       io.Reader
	stdout      io.Writer
	stderr      io.Writer
	stdinIsTTY  *bool
	stdoutIsTTY *bool
	getenv      func(string) string
}

// runEnv carries resolved I/O streams, TTY state, environment lookup, global
// flags, and the command registry for a single CLI invocation.
type runEnv struct {
	stdin        io.Reader
	stdinScanner *bufio.Scanner
	stdout       io.Writer
	stderr       io.Writer
	stdinIsTTY   bool
	stdoutIsTTY  bool
	getenv       func(string) string
	global       GlobalOptions
	registry     map[string]commandSpec
}

// scanner returns a shared bufio.Scanner over e.stdin so sequential
// interactive prompts (such as a picker followed by confirmation) do not lose
// buffered input lines.
func (e *runEnv) scanner() *bufio.Scanner {
	if e.stdinScanner == nil {
		r := e.stdin
		if r == nil {
			r = strings.NewReader("")
		}

		e.stdinScanner = bufio.NewScanner(r)
	}

	return e.stdinScanner
}

// Run executes the ars CLI and returns a process exit code.
//
// args must exclude the program name (argv[0]). TTY status for stdin and stdout
// is auto-detected via os.ModeCharDevice when the underlying stream is an
// *os.File. If ctx is canceled by a signal captured via WithSignalContext
// before or during dispatch, the corresponding signal exit code (ExitSIGINT or
// ExitSIGTERM) takes precedence over the command's return code.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runWithOptions(ctx, args, runOptions{
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	})
}

// runWithOptions executes a CLI invocation with explicit stream and TTY
// overrides, allowing tests to simulate interactive and non-interactive modes.
func runWithOptions(ctx context.Context, args []string, opts runOptions) int {
	if code, ok := signalExitCode(ctx); ok {
		return code
	}

	getenv := opts.getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	ctx = gitx.WithEnvLookup(ctx, getenv)

	env := &runEnv{
		stdin:       opts.stdin,
		stdout:      opts.stdout,
		stderr:      opts.stderr,
		stdinIsTTY:  resolveTTY(opts.stdin, opts.stdinIsTTY),
		stdoutIsTTY: resolveTTY(opts.stdout, opts.stdoutIsTTY),
		getenv:      getenv,
		registry:    defaultRegistry(),
	}

	code := dispatch(ctx, env, args)
	if sigCode, ok := signalExitCode(ctx); ok {
		return sigCode
	}

	return code
}

// resolveTTY returns *override when non-nil, otherwise reports whether stream
// is an *os.File connected to a character device.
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

// defaultRegistry builds the built-in top-level command table.
func defaultRegistry() map[string]commandSpec {
	return map[string]commandSpec{
		"__complete": hiddenCompleteCommandSpec(),
		"add":        addCommandSpec(),
		"backups":    backupsCommandSpec(),
		"budget":     budgetCommandSpec(),
		"completion": completionCommandSpec(),
		"config":     configCommandSpec(),
		"disable":    disableCommandSpec(),
		"doctor":     doctorCommandSpec(),
		"edit":       editCommandSpec(),
		"enable":     enableCommandSpec(),
		"find":       findCommandSpec(),
		"import":     importCommandSpec(),
		"init":       initCommandSpec(),
		"link":       linkCommandSpec(),
		"lint":       lintCommandSpec(),
		"list":       listCommandSpec(),
		"new":        newCommandSpec(),
		"path":       pathCommandSpec(),
		"profile":    profileCommandSpec(),
		"projects":   projectsCommandSpec(),
		"remove":     removeCommandSpec(),
		"restore":    restoreCommandSpec(),
		"show":       showCommandSpec(),
		"status":     statusCommandSpec(),
		"sync":       syncCommandSpec(),
		"targets":    targetsCommandSpec(),
		"update":     updateCommandSpec(),
		cmdHelpName: {
			name:    cmdHelpName,
			summary: "Show help for ars or a specific command",
			usage:   "ars help [command]",
			run:     runHelp,
		},
		cmdVersionName: {
			name:    cmdVersionName,
			summary: "Print the ars version",
			usage:   "ars version [--json]",
			run:     runVersion,
		},
	}
}

// dispatch locates the target subcommand, parses combined global and command
// flags, handles per-command --help short-circuiting, and runs the handler.
func dispatch(ctx context.Context, env *runEnv, args []string) int {
	cmdName, leadingFlags, rest := extractCommandName(args)
	if cmdName == "" {
		return dispatchNoCommand(ctx, env, args)
	}

	spec, ok := lookupCommand(env.registry, cmdName)
	if !ok {
		// Validate leading flags before reporting an unknown command so
		// "ars --bad foo" surfaces the invalid flag rather than treating "foo"
		// as the primary error.
		if len(leadingFlags) > 0 {
			if _, err := ParseFlags(leadingFlags, GlobalFlagDefs()); err != nil {
				return handleCommandError(ctx, env, err, hasJSONFlag(args, GlobalFlagDefs()))
			}
		}

		return dispatchUnknownCommand(ctx, env, cmdName, args)
	}

	defs := append(GlobalFlagDefs(), spec.flags...)

	if spec.hidden {
		return dispatchHiddenCommand(ctx, env, spec, rest, defs)
	}

	parsed, err := ParseFlags(rest, defs)
	if err != nil {
		return handleCommandError(ctx, env, err, hasJSONFlag(rest, defs))
	}

	global, err := ResolveGlobalOptions(parsed, env.getenv)
	if err != nil {
		return handleCommandError(ctx, env, err, parsed.Bools["json"])
	}

	env.global = global

	// --help short-circuits before spec.run and still rejects --json for
	// consistency with "ars help --json".
	if global.Help {
		return dispatchCommandHelp(ctx, env, spec, global.JSON)
	}

	if global.Version && spec.name != cmdVersionName {
		if err := writeVersionOutput(env); err != nil {
			return handleCommandError(ctx, env, err, global.JSON)
		}

		return ExitOK
	}

	if err := spec.run(ctx, env, parsed); err != nil {
		return handleCommandError(ctx, env, err, global.JSON)
	}

	return ExitOK
}

// dispatchHiddenCommand executes a hidden internal command (such as __complete)
// while upholding its silent-failure contract on invalid flags or --help, while
// still rejecting --json with ExitUsage.
func dispatchHiddenCommand(ctx context.Context, env *runEnv, spec commandSpec, rest []string, defs []FlagDef) int {
	if hasJSONFlag(rest, defs) {
		return handleCommandError(ctx, env, &UsageError{
			Message: fmt.Sprintf("command %q does not support --json", spec.name),
		}, true)
	}

	parsed, err := ParseFlags(rest, defs)
	if err != nil {
		return ExitOK
	}

	global, err := ResolveGlobalOptions(parsed, env.getenv)
	if err != nil || global.Help || global.Version {
		return ExitOK
	}

	env.global = global

	if err := spec.run(ctx, env, parsed); err != nil {
		return ExitOK
	}

	return ExitOK
}

// dispatchCommandHelp prints per-command help or rejects --help --json.
func dispatchCommandHelp(ctx context.Context, env *runEnv, spec commandSpec, jsonMode bool) int {
	if jsonMode {
		return handleCommandError(
			ctx,
			env,
			&UsageError{Message: "command \"help\" does not support --json"},
			true,
		)
	}

	if err := printCommandHelp(env.stdout, spec); err != nil {
		return handleCommandError(ctx, env, err, false)
	}

	return ExitOK
}

// dispatchNoCommand handles invocations without a subcommand before "--"
// (such as "ars", "ars --help", "ars --version", or "ars -- unknown").
func dispatchNoCommand(ctx context.Context, env *runEnv, args []string) int {
	parsed, err := ParseFlags(args, GlobalFlagDefs())
	if err != nil {
		return handleCommandError(ctx, env, err, hasJSONFlag(args, GlobalFlagDefs()))
	}

	global, err := ResolveGlobalOptions(parsed, env.getenv)
	if err != nil {
		return handleCommandError(ctx, env, err, parsed.Bools["json"])
	}

	env.global = global

	if global.Help {
		return dispatchRootHelp(ctx, env, global.JSON)
	}

	if global.Version {
		if err := runVersion(ctx, env, parsed); err != nil {
			return handleCommandError(ctx, env, err, global.JSON)
		}

		return ExitOK
	}

	if len(parsed.Positionals) > 0 {
		return dispatchUnknownCommand(ctx, env, parsed.Positionals[0], args)
	}

	return dispatchRootHelp(ctx, env, global.JSON)
}

// dispatchRootHelp prints root usage or rejects --json for help.
func dispatchRootHelp(ctx context.Context, env *runEnv, jsonMode bool) int {
	if jsonMode {
		return handleCommandError(
			ctx,
			env,
			&UsageError{Message: "command \"help\" does not support --json"},
			true,
		)
	}

	if err := printRootUsage(env.stdout, env.registry); err != nil {
		return handleCommandError(ctx, env, err, false)
	}

	return ExitOK
}

// dispatchUnknownCommand reports an unknown subcommand with up to three
// spelling suggestions from the command registry.
func dispatchUnknownCommand(ctx context.Context, env *runEnv, cmdName string, args []string) int {
	allNames := registeredCommandNames(env.registry)
	candidates := make([]string, 0, len(allNames))

	for _, name := range allNames {
		if name != cmdName {
			candidates = append(candidates, name)
		}
	}

	err := &UsageError{
		Message:     fmt.Sprintf("unknown command %q", cmdName),
		Suggestions: naming.Suggest(cmdName, candidates, 3),
	}

	return handleCommandError(ctx, env, err, hasJSONFlag(args, GlobalFlagDefs()))
}

// extractCommandName scans args for the first non-flag token (the subcommand),
// returning the command name, any flags preceding it, and the remaining args
// with the command token removed.
func extractCommandName(args []string) (string, []string, []string) {
	globalByLong, globalByShort, _ := indexFlagDefs(GlobalFlagDefs())

	for i := 0; i < len(args); i++ {
		tok := args[i]
		// Stop at "--" and return an empty command so dispatchNoCommand parses
		// leading flags and reports any post-"--" token as an unknown command.
		if tok == "--" {
			return "", args[:i], args
		}

		if tok == "-" || !hasFlagPrefix(tok) {
			rest := make([]string, 0, len(args)-1)
			rest = append(rest, args[:i]...)
			rest = append(rest, args[i+1:]...)

			return tok, args[:i], rest
		}

		// Skip the value token of value-taking global flags so invocations like
		// "ars --home /path version" resolve "version" rather than "/path".
		if flagTakesSeparateValue(tok, globalByLong, globalByShort) {
			i++
		}
	}

	return "", args, args
}

// hasFlagPrefix reports whether tok begins with "-" and has at least one
// following character (excluding the lone "-" stdin sentinel).
func hasFlagPrefix(tok string) bool {
	return len(tok) > 1 && tok[0] == '-'
}

// flagTakesSeparateValue reports whether tok is a known non-boolean flag in
// byLong or byShort that consumes the next argument token as its value.
func flagTakesSeparateValue(tok string, byLong, byShort map[string]FlagDef) bool {
	if name, ok := strings.CutPrefix(tok, "--"); ok && name != "" {
		if strings.Contains(name, "=") {
			return false
		}

		def, exists := byLong[name]

		return exists && def.Kind != FlagBool
	}

	if len(tok) == 2 && tok[0] == '-' {
		def, exists := byShort[tok[1:]]

		return exists && def.Kind != FlagBool
	}

	return false
}

// hasJSONFlag performs a lightweight pre-parse scan of args to determine
// whether --json is enabled when flag parsing or command lookup fails early.
// It stops at "--", applies last-wins semantics for --json=<bool>, and skips
// values belonging to value-taking flags in defs (for example "--rule --json").
func hasJSONFlag(args []string, defs []FlagDef) bool {
	byLong, byShort, _ := indexFlagDefs(defs)
	jsonMode := false

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			break
		}

		if tok == "--json" {
			jsonMode = true

			continue
		}

		if val, ok := strings.CutPrefix(tok, "--json="); ok {
			if parsed, err := strconv.ParseBool(val); err == nil {
				jsonMode = parsed
			}

			continue
		}

		if flagTakesSeparateValue(tok, byLong, byShort) {
			i++
		}
	}

	return jsonMode
}

// handleCommandError maps a command error to its process exit code and emits
// diagnostics. Signal cancellations, ErrEmptyStdinSelection, and *AbortError
// intentionally emit no error envelope or additional stderr output (interactive
// aborts already printed "Aborted.").
func handleCommandError(ctx context.Context, env *runEnv, err error, jsonMode bool) int {
	if sigCode, ok := signalExitCode(ctx); ok {
		return sigCode
	}

	if errors.Is(err, ErrEmptyStdinSelection) {
		return ExitOK
	}

	if _, ok := errors.AsType[*AbortError](err); ok {
		return ExitFindings
	}

	if _, ok := errors.AsType[*FindingsError](err); ok {
		return ExitFindings
	}

	if repErr, ok := errors.AsType[*reportedExitError](err); ok {
		return repErr.code
	}

	if usageErr, ok := errors.AsType[*UsageError](err); ok {
		return env.writeErrorOutput(
			ExitUsage,
			ErrorBody{
				Message:     usageErr.Message,
				Hint:        usageErr.Hint,
				Suggestions: usageErr.Suggestions,
			},
			jsonMode,
		)
	}

	if rtErr, ok := errors.AsType[*RuntimeError](err); ok {
		return env.writeErrorOutput(
			ExitRuntime,
			ErrorBody{
				Message: rtErr.Message,
				Hint:    rtErr.Hint,
			},
			jsonMode,
		)
	}

	return env.writeErrorOutput(
		ExitRuntime,
		ErrorBody{Message: err.Error()},
		jsonMode,
	)
}

// runHelp prints root usage or detailed help for a single registered command.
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

	spec, ok := lookupCommand(env.registry, target)
	if !ok || spec.hidden {
		return &UsageError{
			Message:     fmt.Sprintf("unknown command %q", target),
			Suggestions: naming.Suggest(target, registeredCommandNames(env.registry), 3),
		}
	}

	return printCommandHelp(env.stdout, spec)
}

// runVersion writes the CLI version in human-readable or JSON format.
func runVersion(_ context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("version does not accept positional arguments (got %q)", parsed.Positionals[0]),
		}
	}

	return writeVersionOutput(env)
}

// writeVersionOutput emits the CLI version in JSON or plain-text format.
func writeVersionOutput(env *runEnv) error {
	if env.global.JSON {
		return WriteJSON(env.stdout, VersionOutput{Version: Version}, env.stdoutIsTTY)
	}

	if _, err := fmt.Fprintf(env.stdout, "ars %s\n", Version); err != nil {
		return fmt.Errorf("write version: %w", err)
	}

	return nil
}

// registeredCommandNames returns the sorted list of visible top-level command names.
func registeredCommandNames(registry map[string]commandSpec) []string {
	names := make([]string, 0, len(registry))
	for name, spec := range registry {
		if spec.hidden {
			continue
		}

		names = append(names, name)
	}

	slices.Sort(names)

	return names
}

// printRootUsage writes the top-level usage banner and sorted command summary.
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

// printCommandHelp writes the summary, usage line, and command-specific flags
// for a single subcommand.
func printCommandHelp(w io.Writer, spec commandSpec) error {
	if _, err := fmt.Fprintf(w, "%s — %s\n\nUsage: %s\n", spec.name, spec.summary, spec.usage); err != nil {
		return fmt.Errorf("write command help: %w", err)
	}

	if len(spec.flags) == 0 {
		return nil
	}

	if _, err := fmt.Fprint(w, "\nFlags:\n"); err != nil {
		return fmt.Errorf("write command help: %w", err)
	}

	for _, def := range spec.flags {
		if _, err := fmt.Fprintf(w, "  %-24s %s\n", formatFlagSpec(def), def.Usage); err != nil {
			return fmt.Errorf("write command help: %w", err)
		}
	}

	return nil
}

// formatFlagSpec formats a FlagDef's short and long names for help output.
func formatFlagSpec(def FlagDef) string {
	if def.Short != "" {
		return fmt.Sprintf("-%s, --%s", def.Short, def.Long)
	}

	return "    --" + def.Long
}

// lookupCommand finds a commandSpec by canonical name or registered alias.
func lookupCommand(registry map[string]commandSpec, name string) (commandSpec, bool) {
	if spec, ok := registry[name]; ok {
		return spec, true
	}

	for _, spec := range registry {
		if slices.Contains(spec.aliases, name) {
			return spec, true
		}
	}

	return commandSpec{}, false
}

// reportedExitError signals that command diagnostics (such as a JSON
// MutatingEnvelope containing errors) have already been written and the process
// should exit with code without emitting duplicate output.
type reportedExitError struct {
	code int
}

// Error implements the error interface.
func (e *reportedExitError) Error() string {
	return fmt.Sprintf("exit status %d", e.code)
}
