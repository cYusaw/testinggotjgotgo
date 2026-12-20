package completion

import (
	"fmt"
	"slices"
	"strings"

	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	// ShellBash identifies the Bash shell completion target.
	ShellBash = "bash"

	// ShellZsh identifies the Zsh shell completion target.
	ShellZsh = "zsh"

	// ShellFish identifies the Fish shell completion target.
	ShellFish = "fish"

	// ShellPowerShell identifies the PowerShell shell completion target.
	ShellPowerShell = "powershell"
)

var (
	allShells = []string{ShellBash, ShellZsh, ShellFish, ShellPowerShell}

	canonicalCommands = []CommandMeta{
		{Name: "add"},
		{Name: "backups", Aliases: []string{"backup"}},
		{Name: "budget"},
		{Name: "completion"},
		{Name: "config"},
		{Name: "disable"},
		{Name: "doctor"},
		{Name: "edit"},
		{Name: "enable"},
		{Name: "find"},
		{Name: "help"},
		{Name: "import"},
		{Name: "init"},
		{Name: "link"},
		{Name: "lint"},
		{Name: "list", Aliases: []string{"ls", "search"}},
		{Name: "new"},
		{Name: "path"},
		{Name: "profile", Aliases: []string{"profiles"}},
		{Name: "projects", Aliases: []string{"project"}},
		{Name: "remove", Aliases: []string{"rm"}},
		{Name: "restore"},
		{Name: "show"},
		{Name: "status", Aliases: []string{"st"}},
		{Name: "sync"},
		{Name: "targets", Aliases: []string{"target"}},
		{Name: "update", Aliases: []string{"up"}},
		{Name: "version"},
	}

	globalFlags = []string{
		"--dry-run", "-n", "--json", "--yes", "-y", "--quiet", "-q",
		"--verbose", "-v", "--no-color", "--home", "--cwd", "-C",
		"--help", "-h", "--version", "-V",
	}

	ignoreModeValues = []string{"exclude", "gitignore", "none"}
	onConflictValues = []string{"skip", "rename", "replace"}
	kindValues       = []string{"git", "local", "linked", "authored"}
	sortValues       = []string{"name", "tokens", "updated"}
)

// UnsupportedShellError reports an unrecognized shell argument to Script.
type UnsupportedShellError struct {
	Shell string
}

// Error implements the error interface.
func (e *UnsupportedShellError) Error() string {
	return fmt.Sprintf("unsupported shell %q (expected one of: %s)", e.Shell, strings.Join(allShells, ", "))
}

// CommandMeta describes a visible top-level CLI command and its aliases.
type CommandMeta struct {
	Name    string
	Aliases []string
}

// CanonicalCommands returns a copy of the canonical visible top-level commands
// and their aliases.
func CanonicalCommands() []CommandMeta {
	out := make([]CommandMeta, len(canonicalCommands))
	for i, c := range canonicalCommands {
		out[i] = CommandMeta{
			Name:    c.Name,
			Aliases: slices.Clone(c.Aliases),
		}
	}

	return out
}

// CanonicalGlobalFlags returns a copy of the canonical global CLI flag tokens.
func CanonicalGlobalFlags() []string {
	return slices.Clone(globalFlags)
}

func canonicalCommandAndAliasLists() ([]string, []string) {
	cmds := make([]string, 0, len(canonicalCommands))

	var aliases []string

	for _, c := range canonicalCommands {
		cmds = append(cmds, c.Name)
		aliases = append(aliases, c.Aliases...)
	}

	slices.Sort(cmds)
	slices.Sort(aliases)

	return cmds, aliases
}

// AllShells returns a copy of the supported shell names in canonical order.
func AllShells() []string {
	return slices.Clone(allShells)
}

// Script returns the self-contained static completion script for shell.
func Script(shell string) (string, error) {
	switch shell {
	case ShellBash:
		return renderScript(bashTemplate, false), nil
	case ShellZsh:
		return renderScript(zshTemplate, false), nil
	case ShellFish:
		return renderScript(fishTemplate, false), nil
	case ShellPowerShell:
		return renderScript(powerShellTemplate, true), nil
	default:
		return "", &UnsupportedShellError{Shell: shell}
	}
}

func renderScript(tmpl string, psArray bool) string {
	topCommands, topAliases := canonicalCommandAndAliasLists()
	allCmds := make([]string, 0, len(topCommands)+len(topAliases))
	allCmds = append(allCmds, topCommands...)
	allCmds = append(allCmds, topAliases...)
	slices.Sort(allCmds)

	format := func(items []string) string {
		if psArray {
			return "'" + strings.Join(items, "','") + "'"
		}

		return strings.Join(items, " ")
	}

	replacer := strings.NewReplacer(
		"{{COMMANDS}}", format(topCommands),
		"{{COMMANDS_ALL}}", format(allCmds),
		"{{GLOBAL_FLAGS}}", format(globalFlags),
		"{{SHELLS}}", format(allShells),
		"{{IGNORE_MODES}}", format(ignoreModeValues),
		"{{ON_CONFLICT}}", format(onConflictValues),
		"{{KINDS}}", format(kindValues),
		"{{SORTS}}", format(sortValues),
		"{{CONFIG_KEYS}}", format(schema.AllConfigKeys()),
		"{{LINT_RULES}}", format(naming.AllLintRuleIDs()),
		"{{DOCTOR_CHECKS}}", format(naming.AllDoctorCheckIDs()),
	)

	return replacer.Replace(tmpl)
}

const bashTemplate = `# bash completion for ars

_ars_dynamic() {
  local topic="$1"
  local -a ctx_args=()
  local i=1
  while [[ $i -lt $COMP_CWORD ]]; do
    case "${COMP_WORDS[i]}" in
      --home|--cwd|-C)
        if [[ $((i + 1)) -lt $COMP_CWORD ]]; then
          ctx_args+=("${COMP_WORDS[i]}" "${COMP_WORDS[i+1]}")
          ((i += 2))
          continue
        fi
        ;;
      --home=*|--cwd=*|-C=*)
        ctx_args+=("${COMP_WORDS[i]}")
        ;;
    esac
    ((i++))
  done
  ars "${ctx_args[@]}" __complete "$topic" 2>/dev/null
}

_ars_compgen_paths() {
  local mode="$1"
  local cur="$2"
  local line
  COMPREPLY=()
  while IFS= read -r line; do
    COMPREPLY+=("$line")
  done < <(compgen "$mode" -- "$cur")
}

_ars() {
  local cur prev cmd subcmd
  cur="${COMP_WORDS[COMP_CWORD]}"
  prev=""
  if [[ $COMP_CWORD -gt 0 ]]; then
    prev="${COMP_WORDS[COMP_CWORD-1]}"
  fi

  local global_flags="{{GLOBAL_FLAGS}}"
  local commands="{{COMMANDS_ALL}}"

  local i=1 pos_after_sub=0
  while [[ $i -lt $COMP_CWORD ]]; do
    local w="${COMP_WORDS[i]}"
    case "$w" in
      --home|--cwd|-C|--name|--skill|-s|--ref|--subpath|--owner|--limit|--backup|--file|--description|--keep|--max|--rule|--ignore|--on-conflict|--kind|--sort|--dir|--targets|--target|-p|--profile) ((i += 2)); continue ;;
      -*) ((i++)); continue ;;
    esac
    if [[ -z "$cmd" ]]; then
      cmd="$w"
    elif [[ -z "$subcmd" ]]; then
      subcmd="$w"
    else
      ((pos_after_sub++))
    fi
    ((i++))
  done

  case "$prev" in
    --home|--cwd|-C|--dir|--targets|--target)
      _ars_compgen_paths -d "$cur"
      return 0
      ;;
    -p|--profile)
      COMPREPLY=( $(compgen -W "$(_ars_dynamic profiles)" -- "$cur") )
      return 0
      ;;
    --on-conflict)
      COMPREPLY=( $(compgen -W "{{ON_CONFLICT}}" -- "$cur") )
      return 0
      ;;
    --kind)
      COMPREPLY=( $(compgen -W "{{KINDS}}" -- "$cur") )
      return 0
      ;;
    --sort)
      COMPREPLY=( $(compgen -W "{{SORTS}}" -- "$cur") )
      return 0
      ;;
    --rule)
      COMPREPLY=( $(compgen -W "{{LINT_RULES}}" -- "$cur") )
      return 0
      ;;
    --ignore)
      case "$cmd" in
        init) COMPREPLY=( $(compgen -W "{{IGNORE_MODES}}" -- "$cur") ); return 0 ;;
        lint) COMPREPLY=( $(compgen -W "{{LINT_RULES}}" -- "$cur") ); return 0 ;;
        doctor) COMPREPLY=( $(compgen -W "{{DOCTOR_CHECKS}}" -- "$cur") ); return 0 ;;
      esac
      ;;
  esac

  if [[ -z "$cmd" ]]; then
    if [[ "$cur" == -* ]]; then
      COMPREPLY=( $(compgen -W "$global_flags" -- "$cur") )
    else
      COMPREPLY=( $(compgen -W "$commands" -- "$cur") )
    fi
    return 0
  fi

  if [[ "$cur" == -* ]]; then
    local cmd_flags=""
    case "$cmd" in
      add) cmd_flags="--name --skill -s --all -a --ref --subpath --enable -e --force -f" ;;
      backups|backup) cmd_flags="--keep --all -a --force -f" ;;
      budget) cmd_flags="--profile -p --all -a --include-references --max --strict" ;;
      config) cmd_flags="--project" ;;
      disable|enable) cmd_flags="--profile -p" ;;
      doctor) cmd_flags="--fix --strict --ignore" ;;
      edit) cmd_flags="--create" ;;
      find) cmd_flags="--owner --limit --uninstalled --add --enable -e" ;;
      import) cmd_flags="--move --enable -e --name --skill -s --all -a --on-conflict --force -f" ;;
      init) cmd_flags="--targets --target --profile -p --ignore --dir --adopt --on-conflict --force -f" ;;
      link) cmd_flags="--name --enable -e --force -f" ;;
      lint) cmd_flags="--all -a --rule --ignore --fix --strict" ;;
      list|ls|search) cmd_flags="--enabled --disabled --muted --profile -p --kind --edited --unused --names-only --sort --reverse -r" ;;
      new) cmd_flags="--description --edit --enable -e" ;;
      profile|profiles) cmd_flags="--from-project --force -f" ;;
      remove|rm) cmd_flags="--force -f --no-backup" ;;
      restore) cmd_flags="--backup --diff --force -f" ;;
      show) cmd_flags="--readme --file" ;;
      status|st) cmd_flags="--check" ;;
      sync) cmd_flags="--fetch --prune --apply --refresh-snapshots --all-projects" ;;
      update|up) cmd_flags="--diff --force -f --ref --unpin" ;;
    esac
    COMPREPLY=( $(compgen -W "$cmd_flags $global_flags" -- "$cur") )
    return 0
  fi

  case "$cmd" in
    completion)
      COMPREPLY=( $(compgen -W "{{SHELLS}}" -- "$cur") )
      ;;
    help)
      COMPREPLY=( $(compgen -W "{{COMMANDS}}" -- "$cur") )
      ;;
    add|import|link)
      _ars_compgen_paths -f "$cur"
      ;;
    enable|disable|remove|rm|update|up|show|edit|path|lint|budget)
      COMPREPLY=( $(compgen -W "$(_ars_dynamic skills)" -- "$cur") )
      ;;
    restore)
      COMPREPLY=( $(compgen -W "$(_ars_dynamic backup-skills)" -- "$cur") )
      ;;
    backups|backup)
      if [[ -z "$subcmd" ]]; then
        COMPREPLY=( $(compgen -W "list prune $(_ars_dynamic backup-skills)" -- "$cur") )
      else
        COMPREPLY=( $(compgen -W "$(_ars_dynamic backup-skills)" -- "$cur") )
      fi
      ;;
    projects|project)
      if [[ -z "$subcmd" ]]; then
        COMPREPLY=( $(compgen -W "list" -- "$cur") )
      fi
      ;;
    targets|target)
      if [[ -z "$subcmd" ]]; then
        COMPREPLY=( $(compgen -W "list add rm remove" -- "$cur") )
      elif [[ "$subcmd" == "add" ]]; then
        _ars_compgen_paths -d "$cur"
      elif [[ "$subcmd" == "rm" || "$subcmd" == "remove" ]]; then
        COMPREPLY=( $(compgen -W "$(_ars_dynamic targets)" -- "$cur") )
      fi
      ;;
    profile|profiles)
      if [[ -z "$subcmd" ]]; then
        COMPREPLY=( $(compgen -W "list show create add rm remove delete" -- "$cur") )
      elif [[ "$subcmd" == "show" || "$subcmd" == "delete" ]]; then
        COMPREPLY=( $(compgen -W "$(_ars_dynamic profiles)" -- "$cur") )
      elif [[ "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" ]]; then
        if [[ $pos_after_sub -eq 0 ]]; then
          COMPREPLY=( $(compgen -W "$(_ars_dynamic profiles)" -- "$cur") )
        else
          COMPREPLY=( $(compgen -W "$(_ars_dynamic skills)" -- "$cur") )
        fi
      # end profile subcmd
      fi
      ;;
    config)
      if [[ -z "$subcmd" ]]; then
        COMPREPLY=( $(compgen -W "list get set add rm remove unset path" -- "$cur") )
      elif [[ "$prev" == "lint.ignoreRules" && ( "$subcmd" == "set" || "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" ) ]]; then
        COMPREPLY=( $(compgen -W "{{LINT_RULES}}" -- "$cur") )
      elif [[ "$prev" == "ignoreMode" && ( "$subcmd" == "set" || "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" ) ]]; then
        COMPREPLY=( $(compgen -W "{{IGNORE_MODES}}" -- "$cur") )
      elif [[ $pos_after_sub -eq 0 && ( "$subcmd" == "get" || "$subcmd" == "set" || "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" || "$subcmd" == "unset" ) ]]; then
        COMPREPLY=( $(compgen -W "{{CONFIG_KEYS}}" -- "$cur") )
      fi
      ;;
  esac
}

complete -F _ars ars
`

const zshTemplate = `#compdef ars

_ars_dynamic() {
  local topic="$1"
  local -a ctx_args
  local i=2
  while (( i < CURRENT )); do
    case "${words[i]}" in
      --home|--cwd|-C)
        if (( i + 1 < CURRENT )); then
          ctx_args+=("${words[i]}" "${words[i+1]}")
          (( i += 2 ))
          continue
        fi
        ;;
      --home=*|--cwd=*|-C=*)
        ctx_args+=("${words[i]}")
        ;;
    esac
    (( i++ ))
  done
  local -a vals
  vals=(${(f)"$(ars "${ctx_args[@]}" __complete "$topic" 2>/dev/null)"})
  compadd -a vals
}

_ars() {
  local cur="${words[CURRENT]}"
  local prev="${words[CURRENT-1]}"
  local cmd="" subcmd=""
  local i=2 pos_after_sub=0
  while (( i < CURRENT )); do
    local w="${words[i]}"
    case "$w" in
      --home|--cwd|-C|--name|--skill|-s|--ref|--subpath|--owner|--limit|--backup|--file|--description|--keep|--max|--rule|--ignore|--on-conflict|--kind|--sort|--dir|--targets|--target|-p|--profile) (( i += 2 )); continue ;;
      -*) (( i++ )); continue ;;
    esac
    if [[ -z "$cmd" ]]; then
      cmd="$w"
    elif [[ -z "$subcmd" ]]; then
      subcmd="$w"
    else
      (( pos_after_sub++ ))
    fi
    (( i++ ))
  done

  local -a global_flags=({{GLOBAL_FLAGS}})
  local -a commands=({{COMMANDS_ALL}})
  local -a shells=({{SHELLS}})
  local -a ignore_modes=({{IGNORE_MODES}})
  local -a on_conflict=({{ON_CONFLICT}})
  local -a kinds=({{KINDS}})
  local -a sorts=({{SORTS}})
  local -a config_keys=({{CONFIG_KEYS}})
  local -a lint_rules=({{LINT_RULES}})
  local -a doctor_checks=({{DOCTOR_CHECKS}})

  case "$prev" in
    --home|--cwd|-C|--dir|--targets|--target) _files -/; return ;;
    -p|--profile) _ars_dynamic profiles; return ;;
    --on-conflict) compadd -a on_conflict; return ;;
    --kind) compadd -a kinds; return ;;
    --sort) compadd -a sorts; return ;;
    --rule) compadd -a lint_rules; return ;;
    --ignore)
      case "$cmd" in
        init) compadd -a ignore_modes; return ;;
        lint) compadd -a lint_rules; return ;;
        doctor) compadd -a doctor_checks; return ;;
      esac
      ;;
  esac

  if [[ -z "$cmd" ]]; then
    if [[ "$cur" == -* ]]; then
      compadd -a global_flags
    else
      compadd -a commands
    fi
    return
  fi

  if [[ "$cur" == -* ]]; then
    local -a cmd_flags
    case "$cmd" in
      add) cmd_flags=(--name --skill -s --all -a --ref --subpath --enable -e --force -f) ;;
      backups|backup) cmd_flags=(--keep --all -a --force -f) ;;
      budget) cmd_flags=(--profile -p --all -a --include-references --max --strict) ;;
      config) cmd_flags=(--project) ;;
      disable|enable) cmd_flags=(--profile -p) ;;
      doctor) cmd_flags=(--fix --strict --ignore) ;;
      edit) cmd_flags=(--create) ;;
      find) cmd_flags=(--owner --limit --uninstalled --add --enable -e) ;;
      import) cmd_flags=(--move --enable -e --name --skill -s --all -a --on-conflict --force -f) ;;
      init) cmd_flags=(--targets --target --profile -p --ignore --dir --adopt --on-conflict --force -f) ;;
      link) cmd_flags=(--name --enable -e --force -f) ;;
      lint) cmd_flags=(--all -a --rule --ignore --fix --strict) ;;
      list|ls|search) cmd_flags=(--enabled --disabled --muted --profile -p --kind --edited --unused --names-only --sort --reverse -r) ;;
      new) cmd_flags=(--description --edit --enable -e) ;;
      profile|profiles) cmd_flags=(--from-project --force -f) ;;
      remove|rm) cmd_flags=(--force -f --no-backup) ;;
      restore) cmd_flags=(--backup --diff --force -f) ;;
      show) cmd_flags=(--readme --file) ;;
      status|st) cmd_flags=(--check) ;;
      sync) cmd_flags=(--fetch --prune --apply --refresh-snapshots --all-projects) ;;
      update|up) cmd_flags=(--diff --force -f --ref --unpin) ;;
    esac
    compadd -a cmd_flags global_flags
    return
  fi

  case "$cmd" in
    completion) compadd -a shells ;;
    help) compadd -- {{COMMANDS}} ;;
    add|import|link) _files ;;
    enable|disable|remove|rm|update|up|show|edit|path|lint|budget) _ars_dynamic skills ;;
    restore) _ars_dynamic backup-skills ;;
    backups|backup)
      if [[ -z "$subcmd" ]]; then
        compadd -- list prune
      fi
      _ars_dynamic backup-skills
      ;;
    projects|project)
      [[ -z "$subcmd" ]] && compadd -- list
      ;;
    targets|target)
      if [[ -z "$subcmd" ]]; then
        compadd -- list add rm remove
      elif [[ "$subcmd" == "add" ]]; then
        _files -/
      elif [[ "$subcmd" == "rm" || "$subcmd" == "remove" ]]; then
        _ars_dynamic targets
      fi
      ;;
    profile|profiles)
      if [[ -z "$subcmd" ]]; then
        compadd -- list show create add rm remove delete
      elif [[ "$subcmd" == "show" || "$subcmd" == "delete" ]]; then
        _ars_dynamic profiles
      elif [[ "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" ]]; then
        if (( pos_after_sub == 0 )); then
          _ars_dynamic profiles
        else
          _ars_dynamic skills
        fi
      # end profile subcmd
      fi
      ;;
    config)
      if [[ -z "$subcmd" ]]; then
        compadd -- list get set add rm remove unset path
      elif [[ "$prev" == "lint.ignoreRules" && ( "$subcmd" == "set" || "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" ) ]]; then
        compadd -a lint_rules
      elif [[ "$prev" == "ignoreMode" && ( "$subcmd" == "set" || "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" ) ]]; then
        compadd -a ignore_modes
      elif (( pos_after_sub == 0 )) && [[ "$subcmd" == "get" || "$subcmd" == "set" || "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" || "$subcmd" == "unset" ]]; then
        compadd -a config_keys
      fi
      ;;
  esac
}

compdef _ars ars
`

const fishTemplate = `# fish completion for ars

function __ars_dynamic --argument-names topic
  set -l tokens (commandline -opc)
  set -l ctx_args
  set -l i 2
  while test $i -le (count $tokens)
    set -l tok $tokens[$i]
    switch $tok
      case --home --cwd -C
        set -l next_i (math $i + 1)
        if test $next_i -le (count $tokens)
          set -a ctx_args $tok $tokens[$next_i]
          set i (math $i + 2)
          continue
        end
      # end flag value check
      case '--home=*' '--cwd=*' '-C=*'
        set -a ctx_args $tok
    end
    set i (math $i + 1)
  end
  ars $ctx_args __complete $topic 2>/dev/null
end

function __ars_positionals
  set -l tokens (commandline -opc)
  set -l i 2
  while test $i -le (count $tokens)
    set -l tok $tokens[$i]
    switch $tok
      case --home --cwd -C --name --skill -s --ref --subpath --owner --limit --backup --file --description --keep --max --rule --ignore --on-conflict --kind --sort --dir --targets --target -p --profile
        set i (math $i + 2)
        continue
      case '-*'
        set i (math $i + 1)
        continue
    end
    echo $tok
    set i (math $i + 1)
  end
  return 0
end

function __ars_no_cmd
  test (count (__ars_positionals)) -eq 0
end

function __ars_is_cmd
  set -l pos (__ars_positionals)
  test (count $pos) -ge 1; and contains -- $pos[1] $argv
end

function __ars_no_subcmd
  set -l pos (__ars_positionals)
  test (count $pos) -eq 1; and contains -- $pos[1] $argv
end

function __ars_is_subcmd --argument-names cmd
  set -l pos (__ars_positionals)
  test (count $pos) -ge 2; and test "$pos[1]" = "$cmd"; and contains -- $pos[2] $argv[2..-1]
end

function __ars_pos_count
  count (__ars_positionals)
end

function __ars_prev_is --argument-names want
  set -l tokens (commandline -opc)
  test (count $tokens) -ge 2; and test "$tokens[-1]" = "$want"
end

complete -c ars -f
complete -c ars -n '__ars_no_cmd' -a '{{COMMANDS_ALL}}'

# Global flags
complete -c ars -s n -l dry-run -d 'Preview changes without writing to disk'
complete -c ars -l json -d 'Emit machine-readable JSON output'
complete -c ars -s y -l yes -d 'Skip interactive confirmation prompts'
complete -c ars -s q -l quiet -d 'Suppress non-essential output'
complete -c ars -s v -l verbose -d 'Log detailed operations to stderr'
complete -c ars -l no-color -d 'Disable ANSI color output'
complete -c ars -l home -r -a '(__fish_complete_directories)' -d 'Override library home directory'
complete -c ars -s C -l cwd -r -a '(__fish_complete_directories)' -d 'Run as if started in directory'
complete -c ars -s h -l help -d 'Show help'
complete -c ars -s V -l version -d 'Print version'

# Static subcommands and enums
complete -c ars -n '__ars_no_subcmd completion' -a '{{SHELLS}}'
complete -c ars -n '__ars_no_subcmd help' -a '{{COMMANDS}}'
complete -c ars -n '__ars_no_subcmd backups backup' -a 'list prune'
complete -c ars -n '__ars_no_subcmd projects project' -a 'list'
complete -c ars -n '__ars_no_subcmd targets target' -a 'list add rm remove'
complete -c ars -n '__ars_no_subcmd profile profiles' -a 'list show create add rm remove delete'
complete -c ars -n '__ars_no_subcmd config' -a 'list get set add rm remove unset path'
complete -c ars -n '__ars_is_subcmd config get set add rm remove unset; and test (__ars_pos_count) -eq 2' -a '{{CONFIG_KEYS}}'
complete -c ars -n '__ars_is_subcmd config set add rm remove; and __ars_prev_is lint.ignoreRules' -a '{{LINT_RULES}}'
complete -c ars -n '__ars_is_subcmd config set add rm remove; and __ars_prev_is ignoreMode' -a '{{IGNORE_MODES}}'

# add
complete -c ars -n '__ars_is_cmd add' -F
complete -c ars -n '__ars_is_cmd add' -l name -r
complete -c ars -n '__ars_is_cmd add' -s s -l skill -r
complete -c ars -n '__ars_is_cmd add' -s a -l all
complete -c ars -n '__ars_is_cmd add' -l ref -r
complete -c ars -n '__ars_is_cmd add' -l subpath -r
complete -c ars -n '__ars_is_cmd add' -s e -l enable
complete -c ars -n '__ars_is_cmd add' -s f -l force

# import
complete -c ars -n '__ars_is_cmd import' -F
complete -c ars -n '__ars_is_cmd import' -l move
complete -c ars -n '__ars_is_cmd import' -s e -l enable
complete -c ars -n '__ars_is_cmd import' -l name -r
complete -c ars -n '__ars_is_cmd import' -s s -l skill -r
complete -c ars -n '__ars_is_cmd import' -s a -l all
complete -c ars -n '__ars_is_cmd import' -l on-conflict -r -a '{{ON_CONFLICT}}'
complete -c ars -n '__ars_is_cmd import' -s f -l force

# init
complete -c ars -n '__ars_is_cmd init' -l targets -r -a '(__fish_complete_directories)'
complete -c ars -n '__ars_is_cmd init' -l target -r -a '(__fish_complete_directories)'
complete -c ars -n '__ars_is_cmd init' -s p -l profile -r -a '(__ars_dynamic profiles)'
complete -c ars -n '__ars_is_cmd init' -l ignore -r -a '{{IGNORE_MODES}}'
complete -c ars -n '__ars_is_cmd init' -l dir -r -a '(__fish_complete_directories)'
complete -c ars -n '__ars_is_cmd init' -l adopt
complete -c ars -n '__ars_is_cmd init' -l on-conflict -r -a '{{ON_CONFLICT}}'
complete -c ars -n '__ars_is_cmd init' -s f -l force

# link
complete -c ars -n '__ars_is_cmd link' -F
complete -c ars -n '__ars_is_cmd link' -l name -r
complete -c ars -n '__ars_is_cmd link' -s e -l enable
complete -c ars -n '__ars_is_cmd link' -s f -l force

# list / ls / search
complete -c ars -n '__ars_is_cmd list ls search' -l enabled
complete -c ars -n '__ars_is_cmd list ls search' -l disabled
complete -c ars -n '__ars_is_cmd list ls search' -l muted
complete -c ars -n '__ars_is_cmd list ls search' -s p -l profile -r -a '(__ars_dynamic profiles)'
complete -c ars -n '__ars_is_cmd list ls search' -l kind -r -a '{{KINDS}}'
complete -c ars -n '__ars_is_cmd list ls search' -l edited
complete -c ars -n '__ars_is_cmd list ls search' -l unused
complete -c ars -n '__ars_is_cmd list ls search' -l names-only
complete -c ars -n '__ars_is_cmd list ls search' -l sort -r -a '{{SORTS}}'
complete -c ars -n '__ars_is_cmd list ls search' -s r -l reverse

# find
complete -c ars -n '__ars_is_cmd find' -l owner -r
complete -c ars -n '__ars_is_cmd find' -l limit -r
complete -c ars -n '__ars_is_cmd find' -l uninstalled
complete -c ars -n '__ars_is_cmd find' -l add
complete -c ars -n '__ars_is_cmd find' -s e -l enable

# lint
complete -c ars -n '__ars_is_cmd lint' -s a -l all
complete -c ars -n '__ars_is_cmd lint' -l rule -r -a '{{LINT_RULES}}'
complete -c ars -n '__ars_is_cmd lint' -l ignore -r -a '{{LINT_RULES}}'
complete -c ars -n '__ars_is_cmd lint' -l fix
complete -c ars -n '__ars_is_cmd lint' -l strict

# doctor
complete -c ars -n '__ars_is_cmd doctor' -l fix
complete -c ars -n '__ars_is_cmd doctor' -l strict
complete -c ars -n '__ars_is_cmd doctor' -l ignore -r -a '{{DOCTOR_CHECKS}}'

# budget
complete -c ars -n '__ars_is_cmd budget' -s p -l profile -r -a '(__ars_dynamic profiles)'
complete -c ars -n '__ars_is_cmd budget' -s a -l all
complete -c ars -n '__ars_is_cmd budget' -l include-references
complete -c ars -n '__ars_is_cmd budget' -l max -r
complete -c ars -n '__ars_is_cmd budget' -l strict

# enable / disable
complete -c ars -n '__ars_is_cmd enable disable' -s p -l profile -r -a '(__ars_dynamic profiles)'

# sync / status / show / edit / new
complete -c ars -n '__ars_is_cmd sync' -l fetch
complete -c ars -n '__ars_is_cmd sync' -l prune
complete -c ars -n '__ars_is_cmd sync' -l apply
complete -c ars -n '__ars_is_cmd sync' -l refresh-snapshots
complete -c ars -n '__ars_is_cmd sync' -l all-projects
complete -c ars -n '__ars_is_cmd status st' -l check
complete -c ars -n '__ars_is_cmd show' -l readme
complete -c ars -n '__ars_is_cmd show' -l file -r
complete -c ars -n '__ars_is_cmd edit' -l create
complete -c ars -n '__ars_is_cmd new' -l description -r
complete -c ars -n '__ars_is_cmd new' -l edit
complete -c ars -n '__ars_is_cmd new' -s e -l enable

# remove / update / restore / backups / config / profile / targets
complete -c ars -n '__ars_is_cmd remove rm' -s f -l force
complete -c ars -n '__ars_is_cmd remove rm' -l no-backup
complete -c ars -n '__ars_is_cmd update up' -l diff
complete -c ars -n '__ars_is_cmd update up' -s f -l force
complete -c ars -n '__ars_is_cmd update up' -l ref -r
complete -c ars -n '__ars_is_cmd update up' -l unpin
complete -c ars -n '__ars_is_cmd restore' -l backup -r
complete -c ars -n '__ars_is_cmd restore' -l diff
complete -c ars -n '__ars_is_cmd restore' -s f -l force
complete -c ars -n '__ars_is_cmd backups backup' -l keep -r
complete -c ars -n '__ars_is_cmd backups backup' -s a -l all
complete -c ars -n '__ars_is_cmd backups backup' -s f -l force
complete -c ars -n '__ars_is_cmd config' -l project
complete -c ars -n '__ars_is_cmd profile profiles' -l from-project
complete -c ars -n '__ars_is_cmd profile profiles' -s f -l force
complete -c ars -n '__ars_is_subcmd targets add; or __ars_is_subcmd target add' -a '(__fish_complete_directories)'

# Dynamic positional completions via ars __complete
complete -c ars -n '__ars_is_cmd enable disable remove rm update up show edit path lint budget' -a '(__ars_dynamic skills)'
complete -c ars -n '__ars_is_cmd restore backups backup' -a '(__ars_dynamic backup-skills)'
complete -c ars -n '__ars_is_subcmd profile show delete; or __ars_is_subcmd profiles show delete' -a '(__ars_dynamic profiles)'
complete -c ars -n 'begin; __ars_is_subcmd profile add rm remove; or __ars_is_subcmd profiles add rm remove; end; and test (__ars_pos_count) -eq 2' -a '(__ars_dynamic profiles)'
complete -c ars -n 'begin; __ars_is_subcmd profile add rm remove; or __ars_is_subcmd profiles add rm remove; end; and test (__ars_pos_count) -ge 3' -a '(__ars_dynamic skills)'
complete -c ars -n '__ars_is_subcmd targets rm remove; or __ars_is_subcmd target rm remove' -a '(__ars_dynamic targets)'
`

const powerShellTemplate = `# PowerShell completion for ars

Register-ArgumentCompleter -Native -CommandName ars -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)

    $preceding = @()
    $elements = $commandAst.CommandElements
    for ($i = 1; $i -lt $elements.Count; $i++) {
        $el = $elements[$i]
        if ($el.Extent.EndOffset -gt $cursorPosition) { continue }
        if ($wordToComplete -ne '' -and $el.Extent.StartOffset -le $cursorPosition -and $el.Extent.EndOffset -ge $cursorPosition) { continue }
        $preceding += $el.Extent.Text
    }
    $globalFlags = @({{GLOBAL_FLAGS}})
    $commands = @({{COMMANDS_ALL}})
    $canonicalCommands = @({{COMMANDS}})
    $shells = @({{SHELLS}})
    $ignoreModes = @({{IGNORE_MODES}})
    $onConflict = @({{ON_CONFLICT}})
    $kinds = @({{KINDS}})
    $sorts = @({{SORTS}})
    $configKeys = @({{CONFIG_KEYS}})
    $lintRules = @({{LINT_RULES}})
    $doctorChecks = @({{DOCTOR_CHECKS}})
    $valueFlags = @('--home','--cwd','-C','--name','--skill','-s','--ref','--subpath','--owner','--limit','--backup','--file','--description','--keep','--max','--rule','--ignore','--on-conflict','--kind','--sort','--dir','--targets','--target','-p','--profile')

    $ctxArgs = @()
    for ($i = 0; $i -lt $preceding.Count; $i++) {
        $tok = $preceding[$i]
        if ($tok -in @('--home','--cwd','-C') -and ($i + 1) -lt $preceding.Count) {
            $ctxArgs += $tok
            $ctxArgs += $preceding[$i + 1]
            $i++
            continue
        }
        if ($tok.StartsWith('--home=') -or $tok.StartsWith('--cwd=') -or $tok.StartsWith('-C=')) {
            $ctxArgs += $tok
        }
    }

    function Get-ArsDynamic([string]$Topic) {
        try {
            & ars @ctxArgs __complete $Topic 2>$null
        } catch {
            @()
        }
    }

    $cmd = $null
    $subcmd = $null
    $posAfterSub = 0
    for ($i = 0; $i -lt $preceding.Count; $i++) {
        $t = $preceding[$i]
        if ($t -in $valueFlags) { $i++; continue }
        if ($t.StartsWith('-')) { continue }
        if (-not $cmd) { $cmd = $t }
        elseif (-not $subcmd) { $subcmd = $t }
        else { $posAfterSub++ }
    }

    $prev = ''
    if ($preceding.Count -ge 1) {
        $prev = $preceding[$preceding.Count - 1]
    }

    $candidates = @()
    switch ($prev) {
        { $_ -in @('-p','--profile') } { $candidates = Get-ArsDynamic 'profiles' }
        '--on-conflict' { $candidates = $onConflict }
        '--kind' { $candidates = $kinds }
        '--sort' { $candidates = $sorts }
        '--rule' { $candidates = $lintRules }
        '--ignore' {
            if ($cmd -eq 'init') { $candidates = $ignoreModes }
            elseif ($cmd -eq 'lint') { $candidates = $lintRules }
            elseif ($cmd -eq 'doctor') { $candidates = $doctorChecks }
        }
        { $_ -in @('--home','--cwd','-C','--dir','--targets','--target') } {
            return
        }
    }

    if ($candidates.Count -eq 0) {
        if (-not $cmd) {
            $candidates = if ($wordToComplete.StartsWith('-')) { $globalFlags } else { $commands }
        } elseif ($wordToComplete.StartsWith('-')) {
            $cmdFlags = switch ($cmd) {
                'add' { @('--name','--skill','-s','--all','-a','--ref','--subpath','--enable','-e','--force','-f') }
                { $_ -in @('backups','backup') } { @('--keep','--all','-a','--force','-f') }
                'budget' { @('--profile','-p','--all','-a','--include-references','--max','--strict') }
                'config' { @('--project') }
                { $_ -in @('disable','enable') } { @('--profile','-p') }
                'doctor' { @('--fix','--strict','--ignore') }
                'edit' { @('--create') }
                'find' { @('--owner','--limit','--uninstalled','--add','--enable','-e') }
                'import' { @('--move','--enable','-e','--name','--skill','-s','--all','-a','--on-conflict','--force','-f') }
                'init' { @('--targets','--target','--profile','-p','--ignore','--dir','--adopt','--on-conflict','--force','-f') }
                'link' { @('--name','--enable','-e','--force','-f') }
                'lint' { @('--all','-a','--rule','--ignore','--fix','--strict') }
                { $_ -in @('list','ls','search') } { @('--enabled','--disabled','--muted','--profile','-p','--kind','--edited','--unused','--names-only','--sort','--reverse','-r') }
                'new' { @('--description','--edit','--enable','-e') }
                { $_ -in @('profile','profiles') } { @('--from-project','--force','-f') }
                { $_ -in @('remove','rm') } { @('--force','-f','--no-backup') }
                'restore' { @('--backup','--diff','--force','-f') }
                'show' { @('--readme','--file') }
                { $_ -in @('status','st') } { @('--check') }
                'sync' { @('--fetch','--prune','--apply','--refresh-snapshots','--all-projects') }
                { $_ -in @('update','up') } { @('--diff','--force','-f','--ref','--unpin') }
                default { @() }
            }
            $candidates = $cmdFlags + $globalFlags
        } else {
            switch ($cmd) {
                'completion' { $candidates = $shells }
                'help' { $candidates = $canonicalCommands }
                { $_ -in @('add','import','link') } { return }
                { $_ -in @('enable','disable','remove','rm','update','up','show','edit','path','lint','budget') } { $candidates = Get-ArsDynamic 'skills' }
                'restore' { $candidates = Get-ArsDynamic 'backup-skills' }
                { $_ -in @('backups','backup') } { $candidates = if (-not $subcmd) { @('list','prune') + (Get-ArsDynamic 'backup-skills') } else { Get-ArsDynamic 'backup-skills' } }
                { $_ -in @('projects','project') } { if (-not $subcmd) { $candidates = @('list') } }
                { $_ -in @('targets','target') } {
                    if (-not $subcmd) { $candidates = @('list','add','rm','remove') }
                    elseif ($subcmd -eq 'add') { return }
                    elseif ($subcmd -in @('rm','remove')) { $candidates = Get-ArsDynamic 'targets' }
                }
                { $_ -in @('profile','profiles') } {
                    if (-not $subcmd) { $candidates = @('list','show','create','add','rm','remove','delete') }
                    elseif ($subcmd -in @('show','delete')) { $candidates = Get-ArsDynamic 'profiles' }
                    elseif ($subcmd -in @('add','rm','remove')) {
                        $candidates = if ($posAfterSub -eq 0) { Get-ArsDynamic 'profiles' } else { Get-ArsDynamic 'skills' }
                    }
                }
                'config' {
                    if (-not $subcmd) { $candidates = @('list','get','set','add','rm','remove','unset','path') }
                    elseif ($prev -eq 'lint.ignoreRules' -and $subcmd -in @('set','add','rm','remove')) { $candidates = $lintRules }
                    elseif ($prev -eq 'ignoreMode' -and $subcmd -in @('set','add','rm','remove')) { $candidates = $ignoreModes }
                    elseif ($posAfterSub -eq 0 -and $subcmd -in @('get','set','add','rm','remove','unset')) { $candidates = $configKeys }
                }
            }
        }
    }

    $candidates | Where-Object { $_.StartsWith($wordToComplete, [System.StringComparison]::OrdinalIgnoreCase) } | ForEach-Object {
        [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
    }
}
`
