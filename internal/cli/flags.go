package cli

import (
	"ars/internal/naming"
	"cmp"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const cmdHelpName = "help"

// FlagKind identifies the value type of a CLI flag definition.
type FlagKind int

const (
	// FlagBool represents a boolean flag.
	FlagBool FlagKind = iota
	// FlagString represents a single string value flag.
	FlagString
	// FlagStringSlice represents a repeatable string flag.
	FlagStringSlice
	// FlagInt represents a single integer value flag.
	FlagInt
)

// FlagDef describes a command or global flag accepted by ParseFlags.
type FlagDef struct {
	Long  string
	Short string
	Kind  FlagKind
	Usage string
}

// ParsedFlags holds values parsed by ParseFlags along with positional args.
type ParsedFlags struct {
	Bools        map[string]bool
	Strings      map[string]string
	StringSlices map[string][]string
	Ints         map[string]int
	Positionals  []string
}

// GlobalOptions holds resolved global flags and environment settings.
type GlobalOptions struct {
	DryRun  bool
	JSON    bool
	Yes     bool
	Quiet   bool
	Verbose bool
	NoColor bool
	Home    string
	Cwd     string
	Help    bool
	Version bool
}

// GlobalFlagDefs returns the shared global flag definitions accepted before or
// after any subcommand.
func GlobalFlagDefs() []FlagDef {
	return []FlagDef{
		{Long: "dry-run", Short: "n", Kind: FlagBool, Usage: "Preview changes without writing to disk"},
		{Long: "json", Kind: FlagBool, Usage: "Emit machine-readable JSON on stdout"},
		{Long: "yes", Short: "y", Kind: FlagBool, Usage: "Skip interactive confirmation prompts"},
		{Long: "quiet", Short: "q", Kind: FlagBool, Usage: "Suppress non-essential output"},
		{Long: "verbose", Short: "v", Kind: FlagBool, Usage: "Log detailed operations to stderr"},
		{Long: "no-color", Kind: FlagBool, Usage: "Disable ANSI color output"},
		{Long: "home", Kind: FlagString, Usage: "Override ~/.ars library directory"},
		{Long: "cwd", Short: "C", Kind: FlagString, Usage: "Run as if started in directory"},
		{Long: cmdHelpName, Short: "h", Kind: FlagBool, Usage: "Show help"},
		{Long: "version", Short: "V", Kind: FlagBool, Usage: "Print version"},
	}
}

// ResolveGlobalOptions extracts GlobalOptions from parsed flags and environment
// variables, validating mutually exclusive flags such as -q and -v.
func ResolveGlobalOptions(parsed *ParsedFlags) (GlobalOptions, error) {
	opts := GlobalOptions{
		DryRun:  parsed.Bools["dry-run"],
		JSON:    parsed.Bools["json"],
		Yes:     parsed.Bools["yes"],
		Quiet:   parsed.Bools["quiet"],
		Verbose: parsed.Bools["verbose"],
		NoColor: parsed.Bools["no-color"],
		Home:    cmp.Or(parsed.Strings["home"], os.Getenv("ARS_HOME")),
		Cwd:     parsed.Strings["cwd"],
		Help:    parsed.Bools[cmdHelpName],
		Version: parsed.Bools["version"],
	}

	if opts.Quiet && opts.Verbose {
		return GlobalOptions{}, &UsageError{
			Message: "flags --quiet (-q) and --verbose (-v) are mutually exclusive",
		}
	}

	return opts, nil
}

// ColorEnabled reports whether ANSI color output should be enabled for stdout.
// Per no-color.org, a non-empty NO_COLOR disables color while empty NO_COLOR=""
// does not. Color is also disabled on non-TTY stdout or TERM=dumb.
func (g GlobalOptions) ColorEnabled(stdoutIsTTY bool) bool {
	if g.NoColor || g.JSON || !stdoutIsTTY {
		return false
	}

	if os.Getenv("NO_COLOR") != "" {
		return false
	}

	if os.Getenv("TERM") == "dumb" {
		return false
	}

	return true
}

// ParseFlags parses interspersed flags and positional arguments according to
// defs. Flags may appear before or after positionals; "--" terminates flag
// parsing; single "-" is preserved as a positional argument; short flags must
// be passed individually (bundled short flags like "-ny" are rejected).
func ParseFlags(args []string, defs []FlagDef) (*ParsedFlags, error) {
	byLong, byShort, allNames := indexFlagDefs(defs)
	res := &ParsedFlags{
		Bools:        make(map[string]bool),
		Strings:      make(map[string]string),
		StringSlices: make(map[string][]string),
		Ints:         make(map[string]int),
	}

	for i := 0; i < len(args); i++ {
		tok := args[i]

		if tok == "--" {
			res.Positionals = append(res.Positionals, args[i+1:]...)

			break
		}

		if tok == "-" || !strings.HasPrefix(tok, "-") {
			res.Positionals = append(res.Positionals, tok)

			continue
		}

		consumed, err := parseFlagToken(args, i, byLong, byShort, allNames, res)
		if err != nil {
			return nil, err
		}

		i += consumed
	}

	return res, nil
}

func indexFlagDefs(defs []FlagDef) (map[string]FlagDef, map[string]FlagDef, []string) {
	byLong := make(map[string]FlagDef, len(defs))
	byShort := make(map[string]FlagDef, len(defs))
	names := make([]string, 0, len(defs))

	for _, d := range defs {
		byLong[d.Long] = d
		names = append(names, "--"+d.Long)

		if d.Short != "" {
			byShort[d.Short] = d
		}
	}

	return byLong, byShort, names
}

func parseFlagToken(
	args []string,
	idx int,
	byLong, byShort map[string]FlagDef,
	allNames []string,
	res *ParsedFlags,
) (int, error) {
	tok := args[idx]

	if strings.HasPrefix(tok, "--") {
		return parseLongFlag(args, idx, byLong, allNames, res)
	}

	return parseShortFlag(args, idx, byShort, allNames, res)
}

func parseLongFlag(
	args []string,
	idx int,
	byLong map[string]FlagDef,
	allNames []string,
	res *ParsedFlags,
) (int, error) {
	raw := strings.TrimPrefix(args[idx], "--")
	name, eqVal, hasEq := strings.Cut(raw, "=")

	def, ok := byLong[name]
	if !ok {
		return 0, &UsageError{
			Message:     fmt.Sprintf("unknown flag %q", "--"+name),
			Suggestions: naming.Suggest("--"+name, allNames, 3),
		}
	}

	return applyFlagValue(def, "--"+name, args, idx, eqVal, hasEq, res)
}

func parseShortFlag(
	args []string,
	idx int,
	byShort map[string]FlagDef,
	allNames []string,
	res *ParsedFlags,
) (int, error) {
	raw := strings.TrimPrefix(args[idx], "-")
	name, eqVal, hasEq := strings.Cut(raw, "=")

	if len(name) != 1 {
		return 0, &UsageError{
			Message: fmt.Sprintf("unknown or bundled short flag %q", "-"+name),
			Hint:    "pass short flags individually (for example, '-n -y' instead of '-ny')",
		}
	}

	def, ok := byShort[name]
	if !ok {
		return 0, &UsageError{
			Message:     fmt.Sprintf("unknown flag %q", "-"+name),
			Suggestions: naming.Suggest("--"+name, allNames, 3),
		}
	}

	return applyFlagValue(def, "-"+name, args, idx, eqVal, hasEq, res)
}

func applyFlagValue(
	def FlagDef,
	display string,
	args []string,
	idx int,
	eqVal string,
	hasEq bool,
	res *ParsedFlags,
) (int, error) {
	if def.Kind == FlagBool {
		return applyBoolFlag(def.Long, display, eqVal, hasEq, res)
	}

	val := eqVal
	consumed := 0

	if !hasEq {
		if idx+1 >= len(args) {
			return 0, &UsageError{
				Message: fmt.Sprintf("flag %s requires a value", display),
			}
		}

		val = args[idx+1]
		consumed = 1
	}

	switch def.Kind {
	case FlagBool:
		return 0, nil
	case FlagString:
		res.Strings[def.Long] = val
	case FlagStringSlice:
		res.StringSlices[def.Long] = append(res.StringSlices[def.Long], val)
	case FlagInt:
		n, err := strconv.Atoi(val)
		if err != nil {
			return 0, &UsageError{
				Message: fmt.Sprintf("invalid integer value %q for flag %s", val, display),
			}
		}

		res.Ints[def.Long] = n
	}

	return consumed, nil
}

func applyBoolFlag(longName, display, eqVal string, hasEq bool, res *ParsedFlags) (int, error) {
	if !hasEq {
		res.Bools[longName] = true

		return 0, nil
	}

	parsed, err := strconv.ParseBool(eqVal)
	if err != nil {
		return 0, &UsageError{
			Message: fmt.Sprintf("invalid boolean value %q for flag %s", eqVal, display),
		}
	}

	res.Bools[longName] = parsed

	return 0, nil
}
