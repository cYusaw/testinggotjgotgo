// File flags.go implements interspersed CLI flag parsing, global option
// resolution, and terminal color detection.

package cli

import (
	"cmp"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/not-lucky/ars/internal/naming"
)

// cmdHelpName is the canonical name of the built-in help command.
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

// flagParser holds lookup tables and accumulated state for a single ParseFlags
// pass.
type flagParser struct {
	args     []string
	byLong   map[string]FlagDef
	byShort  map[string]FlagDef
	allNames []string
	res      *ParsedFlags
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
		{Long: cmdVersionName, Short: "V", Kind: FlagBool, Usage: "Print version"},
	}
}

// ResolveGlobalOptions extracts GlobalOptions from parsed flags and environment
// variables, validating mutually exclusive flags such as -q and -v. The --home
// flag takes precedence over ARS_HOME; Cwd has no environment fallback. A nil
// getenv falls back to os.Getenv.
func ResolveGlobalOptions(parsed *ParsedFlags, getenv func(string) string) (GlobalOptions, error) {
	if getenv == nil {
		getenv = os.Getenv
	}

	if home, ok := parsed.Strings["home"]; ok && strings.TrimSpace(home) == "" {
		return GlobalOptions{}, &UsageError{
			Message: "--home cannot be empty",
			Hint:    "Pass a non-empty directory path or omit --home.",
		}
	}

	if cwd, ok := parsed.Strings["cwd"]; ok && strings.TrimSpace(cwd) == "" {
		return GlobalOptions{}, &UsageError{
			Message: "--cwd (-C) cannot be empty",
			Hint:    "Pass a non-empty directory path or omit -C/--cwd.",
		}
	}

	opts := GlobalOptions{
		DryRun:  parsed.Bools["dry-run"],
		JSON:    parsed.Bools["json"],
		Yes:     parsed.Bools["yes"],
		Quiet:   parsed.Bools["quiet"],
		Verbose: parsed.Bools["verbose"],
		NoColor: parsed.Bools["no-color"],
		Home:    cmp.Or(parsed.Strings["home"], getenv("ARS_HOME")),
		Cwd:     parsed.Strings["cwd"],
		Help:    parsed.Bools[cmdHelpName],
		Version: parsed.Bools[cmdVersionName],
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
// does not. Color is also disabled on non-TTY stdout or TERM=dumb. A nil getenv
// falls back to os.Getenv.
func (g GlobalOptions) ColorEnabled(stdoutIsTTY bool, getenv func(string) string) bool {
	if g.NoColor || g.JSON || !stdoutIsTTY {
		return false
	}

	if getenv == nil {
		getenv = os.Getenv
	}

	if getenv("NO_COLOR") != "" {
		return false
	}

	if getenv("TERM") == "dumb" {
		return false
	}

	return true
}

// ParseFlags parses interspersed flags and positional arguments according to
// defs. Flags may appear before or after positionals; "--" terminates flag
// parsing; single "-" is preserved as a positional argument; short flags must
// be passed individually (bundled short flags like "-ny" are rejected).
//
// Scalar flags (FlagBool, FlagString, FlagInt) use last-wins semantics and
// accept inline "=value" syntax (including "--flag=false" for booleans).
// FlagStringSlice appends each occurrence in order. Unknown flags return
// *UsageError with up to three naming.Suggest matches; missing or invalid
// values also return *UsageError.
func ParseFlags(args []string, defs []FlagDef) (*ParsedFlags, error) {
	byLong, byShort, allNames := indexFlagDefs(defs)
	p := &flagParser{
		args:     args,
		byLong:   byLong,
		byShort:  byShort,
		allNames: allNames,
		res: &ParsedFlags{
			Bools:        make(map[string]bool),
			Strings:      make(map[string]string),
			StringSlices: make(map[string][]string),
			Ints:         make(map[string]int),
		},
	}

	for i := 0; i < len(args); i++ {
		tok := args[i]

		if tok == "--" {
			p.res.Positionals = append(p.res.Positionals, args[i+1:]...)

			break
		}

		if tok == "-" || !strings.HasPrefix(tok, "-") {
			p.res.Positionals = append(p.res.Positionals, tok)

			continue
		}

		consumed, err := p.parseToken(i)
		if err != nil {
			return nil, err
		}

		i += consumed
	}

	return p.res, nil
}

// indexFlagDefs builds long-name and short-name lookup maps along with the
// "--<long>" candidate list used for unknown-flag suggestions.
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

// parseToken dispatches a single flag token at idx to long or short parsing
// and returns the number of additional argument tokens consumed.
func (p *flagParser) parseToken(idx int) (int, error) {
	if strings.HasPrefix(p.args[idx], "--") {
		return p.parseLong(idx)
	}

	return p.parseShort(idx)
}

// parseLong parses a "--name" or "--name=value" flag token at idx.
func (p *flagParser) parseLong(idx int) (int, error) {
	raw := strings.TrimPrefix(p.args[idx], "--")
	name, eqVal, hasEq := strings.Cut(raw, "=")

	def, ok := p.byLong[name]
	if !ok {
		return 0, &UsageError{
			Message:     fmt.Sprintf("unknown flag %q", "--"+name),
			Suggestions: naming.Suggest("--"+name, p.allNames, 3),
		}
	}

	return p.applyValue(def, "--"+name, idx, eqVal, hasEq)
}

// parseShort parses a single-character "-x" or "-x=value" flag token at idx.
func (p *flagParser) parseShort(idx int) (int, error) {
	raw := strings.TrimPrefix(p.args[idx], "-")
	name, eqVal, hasEq := strings.Cut(raw, "=")

	// Short flags must be passed individually; reject bundled forms like "-ny"
	// so typos or combined flags fail explicitly with a hint.
	if len(name) != 1 {
		return 0, &UsageError{
			Message: fmt.Sprintf("unknown or bundled short flag %q", "-"+name),
			Hint:    "pass short flags individually (for example, '-n -y' instead of '-ny')",
		}
	}

	def, ok := p.byShort[name]
	if !ok {
		return 0, &UsageError{
			Message:     fmt.Sprintf("unknown flag %q", "-"+name),
			Suggestions: naming.Suggest("--"+name, p.allNames, 3),
		}
	}

	return p.applyValue(def, "-"+name, idx, eqVal, hasEq)
}

// applyValue parses and stores a flag's value, consuming the next token when
// a non-boolean flag was not given an inline "=value".
func (p *flagParser) applyValue(
	def FlagDef,
	display string,
	idx int,
	eqVal string,
	hasEq bool,
) (int, error) {
	if def.Kind == FlagBool {
		return p.applyBool(def.Long, display, eqVal, hasEq)
	}

	val := eqVal
	consumed := 0

	if !hasEq {
		if idx+1 >= len(p.args) {
			return 0, &UsageError{
				Message: fmt.Sprintf("flag %s requires a value", display),
			}
		}

		// Consume the next token unconditionally so values beginning with "-"
		// (such as negative integers or paths) work without requiring "=".
		val = p.args[idx+1]
		consumed = 1
	}

	switch def.Kind {
	case FlagBool:
		// Handled above; kept so the switch remains exhaustive over FlagKind.
		return 0, nil
	case FlagString:
		p.res.Strings[def.Long] = val
	case FlagStringSlice:
		p.res.StringSlices[def.Long] = append(p.res.StringSlices[def.Long], val)
	case FlagInt:
		n, err := strconv.Atoi(val)
		if err != nil {
			return 0, &UsageError{
				Message: fmt.Sprintf("invalid integer value %q for flag %s", val, display),
			}
		}

		p.res.Ints[def.Long] = n
	}

	return consumed, nil
}

// applyBool sets a boolean flag to true when bare, or parses eqVal when given
// as "--flag=<bool>".
func (p *flagParser) applyBool(
	longName string,
	display string,
	eqVal string,
	hasEq bool,
) (int, error) {
	if !hasEq {
		p.res.Bools[longName] = true

		return 0, nil
	}

	parsed, err := strconv.ParseBool(eqVal)
	if err != nil {
		return 0, &UsageError{
			Message: fmt.Sprintf("invalid boolean value %q for flag %s", eqVal, display),
		}
	}

	p.res.Bools[longName] = parsed

	return 0, nil
}
