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

	topCommands = []string{
		"add", "backups", "budget", "completion", "config", "disable", "doctor",
		"edit", "enable", "find", "help", "import", "init", "link", "lint",
		"list", "new", "path", "profile", "projects", "remove", "restore",
		"show", "status", "sync", "targets", "update", "version",
	}

	topAliases = []string{
		"backup", "ls", "profiles", "project", "rm", "search", "st", "target", "up",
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
      --home=*|--cwd=*)
        ctx_args+=("${COMP_WORDS[i]}")
        ;;
    esac
    ((i++))
  done
  ars "${ctx_args[@]}" __complete "$topic" 2>/dev/null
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

  local i=1
  while [[ $i -lt $COMP_CWORD ]]; do
    local w="${COMP_WORDS[i]}"
    case "$w" in
      --home|--cwd|-C) ((i += 2)); continue ;;
      -*) ((i++)); continue ;;
    esac
    if [[ -z "$cmd" ]]; then
      cmd="$w"
    elif [[ -z "$subcmd" ]]; then
      subcmd="$w"
      break
    fi
    ((i++))
  done

  case "$prev" in
    --home|--cwd|-C|--dir|--targets|--target)
      COMPREPLY=( $(compgen -d -- "$cur") )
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
      COMPREPLY=( $(compgen -f -- "$cur") )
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
        COMPREPLY=( $(compgen -d -- "$cur") )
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
        if [[ "$prev" == "$subcmd" ]]; then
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
      elif [[ "$prev" == "lint.ignoreRules" ]]; then
        COMPREPLY=( $(compgen -W "{{LINT_RULES}}" -- "$cur") )
      elif [[ "$prev" == "ignoreMode" ]]; then
        COMPREPLY=( $(compgen -W "{{IGNORE_MODES}}" -- "$cur") )
      elif [[ "$subcmd" == "get" || "$subcmd" == "set" || "$subcmd" == "add" || "$subcmd" == "rm" || "$subcmd" == "remove" || "$subcmd" == "unset" ]]; then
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
      --home=*|--cwd=*)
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
  local i=2
  while (( i < CURRENT )); do
    local w="${words[i]}"
    case "$w" in
      --home|--cwd|-C) (( i += 2 )); continue ;;
      -*) (( i++ )); continue ;;
    esac
    if [[ -z "$cmd" ]]; then
      cmd="$w"
    elif [[ -z "$subcmd" ]]; then
      subcmd="$w"
      break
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
        if [[ "$prev" == "$subcmd" ]]; then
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
      elif [[ "$prev" == "lint.ignoreRules" ]]; then
        compadd -a lint_rules
      elif [[ "$prev" == "ignoreMode" ]]; then
        compadd -a ignore_modes
      else
        compadd -a config_keys
      fi
      ;;
  esac
}

compdef _ars ars
`

const fishTemplate = `# fish completion for ars

function __ars_dynamic --argument-names topic
  ars __complete $topic 2>/dev/null
end

complete -c ars -f
complete -c ars -n '__fish_use_subcommand' -a '{{COMMANDS_ALL}}'

# Global flags
complete -c ars -s n -l dry-run -d 'Preview changes without writing to disk'
complete -c ars -l json -d 'Emit machine-readable JSON output'
complete -c ars -s y -l yes -d 'Skip interactive confirmation prompts'
complete -c ars -s q -l quiet -d 'Suppress non-essential output'
complete -c ars -s v -l verbose -d 'Log detailed operations to stderr'
complete -c ars -l no-color -d 'Disable ANSI color output'
complete -c ars -l home -r -F -d 'Override library home directory'
complete -c ars -s C -l cwd -r -F -d 'Run as if started in directory'
complete -c ars -s h -l help -d 'Show help'
complete -c ars -s V -l version -d 'Print version'

# Static enums and subcommands
complete -c ars -n '__fish_seen_subcommand_from completion' -a '{{SHELLS}}'
complete -c ars -n '__fish_seen_subcommand_from help' -a '{{COMMANDS}}'
complete -c ars -n '__fish_seen_subcommand_from backups backup' -a 'list prune'
complete -c ars -n '__fish_seen_subcommand_from projects project' -a 'list'
complete -c ars -n '__fish_seen_subcommand_from targets target' -a 'list add rm remove'
complete -c ars -n '__fish_seen_subcommand_from profile profiles' -a 'list show create add rm remove delete'
complete -c ars -n '__fish_seen_subcommand_from config' -a 'list get set add rm remove unset path'
complete -c ars -n '__fish_seen_subcommand_from config' -a '{{CONFIG_KEYS}}'

# Command flags and enum values
complete -c ars -n '__fish_seen_subcommand_from add' -l name -l skill -s s -l all -s a -l ref -l subpath -l enable -s e -l force -s f -F
complete -c ars -n '__fish_seen_subcommand_from import' -l move -l enable -s e -l name -l skill -s s -l all -s a -l force -s f -F
complete -c ars -n '__fish_seen_subcommand_from import init' -l on-conflict -r -a '{{ON_CONFLICT}}'
complete -c ars -n '__fish_seen_subcommand_from init' -l targets -r -F
complete -c ars -n '__fish_seen_subcommand_from init' -l target -r -F
complete -c ars -n '__fish_seen_subcommand_from init' -l dir -r -F
complete -c ars -n '__fish_seen_subcommand_from init' -l ignore -r -a '{{IGNORE_MODES}}'
complete -c ars -n '__fish_seen_subcommand_from init' -l adopt -l force -s f
complete -c ars -n '__fish_seen_subcommand_from link' -l name -l enable -s e -l force -s f -F
complete -c ars -n '__fish_seen_subcommand_from list ls search' -l kind -r -a '{{KINDS}}'
complete -c ars -n '__fish_seen_subcommand_from list ls search' -l sort -r -a '{{SORTS}}'
complete -c ars -n '__fish_seen_subcommand_from list ls search' -l enabled -l disabled -l muted -l edited -l unused -l names-only -l reverse -s r
complete -c ars -n '__fish_seen_subcommand_from find' -l owner -l limit -l uninstalled -l add -l enable -s e
complete -c ars -n '__fish_seen_subcommand_from lint' -l rule -r -a '{{LINT_RULES}}'
complete -c ars -n '__fish_seen_subcommand_from lint' -l ignore -r -a '{{LINT_RULES}}'
complete -c ars -n '__fish_seen_subcommand_from lint' -l all -s a -l fix -l strict
complete -c ars -n '__fish_seen_subcommand_from doctor' -l ignore -r -a '{{DOCTOR_CHECKS}}'
complete -c ars -n '__fish_seen_subcommand_from doctor' -l fix -l strict
complete -c ars -n '__fish_seen_subcommand_from budget' -l all -s a -l include-references -l max -l strict
complete -c ars -n '__fish_seen_subcommand_from sync' -l fetch -l prune -l apply -l refresh-snapshots -l all-projects
complete -c ars -n '__fish_seen_subcommand_from status st' -l check
complete -c ars -n '__fish_seen_subcommand_from show' -l readme -l file
complete -c ars -n '__fish_seen_subcommand_from edit' -l create
complete -c ars -n '__fish_seen_subcommand_from new' -l description -l edit -l enable -s e
complete -c ars -n '__fish_seen_subcommand_from remove rm' -l force -s f -l no-backup
complete -c ars -n '__fish_seen_subcommand_from update up' -l diff -l force -s f -l ref -l unpin
complete -c ars -n '__fish_seen_subcommand_from restore' -l backup -l diff -l force -s f
complete -c ars -n '__fish_seen_subcommand_from backups backup' -l keep -l all -s a -l force -s f
complete -c ars -n '__fish_seen_subcommand_from config' -l project
complete -c ars -n '__fish_seen_subcommand_from profile profiles' -l from-project -l force -s f
complete -c ars -n '__fish_seen_subcommand_from targets target; and __fish_seen_subcommand_from add' -F

# Dynamic completions via ars __complete
complete -c ars -n '__fish_seen_subcommand_from enable disable remove rm update up show edit path lint budget' -a '(__ars_dynamic skills)'
complete -c ars -n '__fish_seen_subcommand_from restore backups backup' -a '(__ars_dynamic backup-skills)'
complete -c ars -n '__fish_seen_subcommand_from init list ls search enable disable budget' -s p -l profile -r -a '(__ars_dynamic profiles)'
complete -c ars -n '__fish_seen_subcommand_from profile profiles; and __fish_seen_subcommand_from show add rm remove delete' -a '(__ars_dynamic profiles)'
complete -c ars -n '__fish_seen_subcommand_from profile profiles; and __fish_seen_subcommand_from add rm remove' -a '(__ars_dynamic skills)'
complete -c ars -n '__fish_seen_subcommand_from targets target; and __fish_seen_subcommand_from rm remove' -a '(__ars_dynamic targets)'
`

const powerShellTemplate = `# PowerShell completion for ars

Register-ArgumentCompleter -Native -CommandName ars -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)

    $tokens = $commandAst.CommandElements | ForEach-Object { $_.Extent.Text }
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

    function Get-ArsDynamic([string]$Topic) {
        try {
            & ars __complete $Topic 2>$null
        } catch {
            @()
        }
    }

    $cmd = $null
    $subcmd = $null
    for ($i = 1; $i -lt $tokens.Count; $i++) {
        $t = $tokens[$i]
        if ($t -eq $wordToComplete -and $i -eq ($tokens.Count - 1)) { break }
        if ($t -in @('--home','--cwd','-C')) { $i++; continue }
        if ($t.StartsWith('-')) { continue }
        if (-not $cmd) { $cmd = $t }
        elseif (-not $subcmd) { $subcmd = $t; break }
    }

    $prev = ''
    if ($tokens.Count -ge 2) {
        if ($wordToComplete -eq '') { $prev = $tokens[$tokens.Count - 1] }
        elseif ($tokens.Count -ge 3) { $prev = $tokens[$tokens.Count - 2] }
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
                        $candidates = if ($prev -eq $subcmd) { Get-ArsDynamic 'profiles' } else { Get-ArsDynamic 'skills' }
                    }
                }
                'config' {
                    if (-not $subcmd) { $candidates = @('list','get','set','add','rm','remove','unset','path') }
                    elseif ($prev -eq 'lint.ignoreRules') { $candidates = $lintRules }
                    elseif ($prev -eq 'ignoreMode') { $candidates = $ignoreModes }
                    else { $candidates = $configKeys }
                }
            }
        }
    }

    $candidates | Where-Object { $_ -like "$wordToComplete*" } | ForEach-Object {
        [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)
    }
}
`
