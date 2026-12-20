# ars

`ars` is a **local-first skill manager for AI coding agents**. It keeps every
skill you use in one central store on your machine (`~/.ars/store/`), records
where each skill came from in a lock file, and projects the skills you want
into each project as managed symlinks. A project therefore never owns skill
content — it owns a small `ars.json` manifest plus a set of symlinks, so the
same skill is available to every project without copies drifting apart, and a
teammate can reproduce your setup from a committed manifest.

The problem it solves: agent skills are scattered across repositories, chat
transcripts, and half-managed directories. Installing one means cloning,
copying, and hand-maintaining symlinks; keeping them up to date means
re-cloning by hand; sharing them with a teammate means explaining which
directory to copy. `ars` turns that into three explicit objects — a **store**,
a **project manifest**, and a **target directory** — with deterministic
install/update/remove semantics, automatic backups, and a lock file that makes
every mutation auditable.

---

## Table of contents

1. [What is a "skill"?](#1-what-is-a-skill)
2. [Features overview](#2-features-overview)
3. [Prerequisites](#3-prerequisites)
4. [Installation](#4-installation)
5. [Quick start](#5-quick-start)
6. [Core concepts](#6-core-concepts)
7. [Command reference](#7-command-reference)
8. [Configuration reference](#8-configuration-reference)
9. [Environment variables](#9-environment-variables)
10. [On-disk layout](#10-on-disk-layout)
11. [Workflows and recipes](#11-workflows-and-recipes)
12. [Quality tools](#12-quality-tools)
13. [JSON output](#13-json-output)
14. [Shell completion](#14-shell-completion)
15. [Exit codes](#15-exit-codes)
16. [Safety and security model](#16-safety-and-security-model)
17. [Troubleshooting](#17-troubleshooting)
18. [Uninstall and cleanup](#18-uninstall-and-cleanup)
19. [Development and contributing](#19-development-and-contributing)

---

## 1. What is a "skill"?

A **skill** is a directory containing a `SKILL.md` file. The directory may
contain additional supporting files (Markdown references, scripts, assets) —
they are copied, hashed, linted and symlinked, but never executed by `ars`.

### SKILL.md format

`SKILL.md` is a Markdown file with a YAML frontmatter block delimited by `---`
fences:

```markdown
---
name: pdf
description: Extract text and tables from PDF documents.
---

# pdf

## When to Use

Use this skill when the task involves reading or writing PDF files.

## Instructions

1. Open the PDF with the `pdftotext` tool.
2. ...
```

The frontmatter must be a YAML **mapping** between the fences. A byte-order
mark before the opening fence is tolerated.

| Field | Required | Meaning |
|---|---|---|
| `name` | Yes | The skill's identifier. Must match `^[a-z0-9]+(-[a-z0-9]+)*$` and be at most 64 bytes. |
| `description` | Yes | One-line summary of what the skill does and when to use it. This is the text agents match against, so it is also what the token-budget estimator charges for. |

Other top-level frontmatter keys are accepted and preserved, but `ars` does not
interpret them. Duplicate keys, a non-mapping frontmatter, a missing opening or
closing fence, a YAML syntax error, or multiple YAML documents are all parse
errors; `ars lint` reports them with a 1-indexed line number.

### Store name versus frontmatter name

These are **different** things and the distinction matters:

* The **store name** (the directory name under `~/.ars/store/`) is derived from
  the *source directory name*, normalised to kebab-case: ASCII uppercase is
  lowercased, runs of non-alphanumeric characters collapse to a single `-`, and
  leading/trailing hyphens are stripped. `"My Skill"` becomes `my-skill`,
  `"PDF"` becomes `pdf`. Use `--name` to override it.
* The frontmatter `name` is used as a **selector** (`--skill`), for
  skills.sh "already installed" detection, and by the `name-mismatch` lint
  rule. It does **not** rename the store entry. When the original directory
  name differs from the store name, the original is recorded as
  `originalName` in `lock.json`.

### Where skills come from

| Source | Store `kind` | How you get it |
|---|---|---|
| Local directory | `local` | `ars add ./path/to/skill`, `ars import ./path/to/skill` |
| Git repository | `git` | `ars add owner/repo`, `ars add https://github.com/owner/repo.git` |
| External working directory | `linked` | `ars link ~/work/my-skill` |
| Authored from scratch | `authored` | `ars new my-skill` |

### Accepted source syntax

`ars add` accepts exactly these forms:

| Form | Example | Notes |
|---|---|---|
| Explicit local path | `./skills`, `../x`, `/abs/path`, `~/x`, `.`, `..` | A bare `owner` without a `/` is rejected; prefix local directories with `./`. |
| GitHub shorthand | `owner/repo` | Canonicalised to `https://github.com/owner/repo.git`. |
| Shorthand with subpath | `owner/repo/skills/pdf` | Equivalent to `--subpath skills/pdf`. |
| Shorthand with ref | `owner/repo@v1.2.3` | Pins to that tag/branch/commit. |
| Shorthand with both | `owner/repo/skills/pdf@main` | |
| HTTPS Git URL | `https://github.com/owner/repo.git` | |
| HTTPS web URL | `https://github.com/owner/repo/tree/main/path` | Derives ref `main` and subpath `path`. |
| GitHub blob URL | `https://github.com/owner/repo/blob/main/path/SKILL.md` | The trailing `/SKILL.md` is stripped. |
| GitLab web URL | `https://gitlab.com/o/r/-/tree/main/path` | Supported. |
| SSH URL | `ssh://git@github.com/owner/repo.git` | |
| SCP-style SSH | `git@github.com:owner/repo.git` | |
| skills.sh URL | `https://skills.sh/<owner>/<repo>` | Resolved locally to the GitHub repo URL; no HTTP call is made. |
| skills.sh skill URL | `https://skills.sh/<owner>/<repo>/<skill>` | Same, plus a single-skill selector. |

Explicitly rejected: `http://…` (plain HTTP), `file://…`, `ext::…` transport
helpers, a scheme-less host such as `github.com/owner/repo`, sources
containing whitespace or control characters, sources starting with `-`,
URLs with embedded credentials, query strings, fragments, `..` segments or
percent-encoded separators, and refs containing `-` prefixes, whitespace,
`..`, `@{` or `~^:?*[]`.

### Multi-skill discovery

When you point `ars add` at a directory or repository, `ars` walks it and
treats **any directory containing a `SKILL.md`** as a skill. It stops
descending once it finds a `SKILL.md` (so example skills nested inside a skill
are not counted twice) and skips `.git`, `node_modules`, `.venv` and `ars`'s
own temporary backup directories.

In a terminal you get a multi-select picker. In a script you must be explicit:

```bash
ars add owner/repo --all          # install every discovered skill
ars add owner/repo --skill pdf    # install one specific skill
ars add owner/repo --skill pdf --skill docx
```

---

## 2. Features overview

* **One central store.** Every skill lives once under `~/.ars/store/<name>/`.
  Updating or replacing a store entry is immediately visible in every project.
* **Manifest-driven projects.** A project is a directory with an `ars.json`
  file that records enabled/disabled skills, attached profiles, target
  directories, and the source of each Git skill. `ars.json` is designed to be
  committed.
* **Managed symlinks.** `ars` creates absolute symlinks from project target
  directories into the store. It manages only symlinks that point into the
  store; anything else it finds is reported and left alone.
* **Git-aware.** Remote skills are cloned shallowly, pinned to a ref or a
  commit, and updated on demand. Git invocations are hardened (no hooks, no
  `ext::` transports, no credential prompts, sanitised environment).
* **Profiles.** Named groups of skills that can be attached to a project as a
  unit, with per-project snapshots so a project stays reproducible even if the
  shared profile later changes.
* **Backups and restore.** Every destructive operation takes an automatic
  timestamped backup first. `ars backups` lists them; `ars restore` puts one
  back.
* **Quality tooling.** `ars lint` validates frontmatter, links, script
  permissions and description overlap. `ars budget` estimates the metadata
  token overhead of the active skill set. `ars doctor` diagnoses the library
  and the project and can apply safe fixes.
* **Reproducible teammates.** `ars sync --fetch` installs the missing active
  skills declared in `ars.json`, so a fresh clone reaches the same state.
* **Safe by default.** `--dry-run` on every mutating command, confirmation
  prompts for destructive operations, path containment on every file operation,
  and a single advisory lock serialising all library mutations.
* **Scriptable.** `--json` on every command (except a few that print raw
  text), stable exit codes, and static shell completion for bash, zsh, fish and
  PowerShell.

---

## 3. Prerequisites

| Requirement | Detail |
|---|---|
| OS | Linux and macOS. The Nix flake publishes `x86_64-linux`, `aarch64-linux`, `x86_64-darwin`, `aarch64-darwin`. The Go code also builds and runs on Windows, with documented caveats around symlink creation (see [Troubleshooting](#17-troubleshooting)). |
| Go | 1.27.4 or newer, if you build from source (`go.mod` pins `go 1.27.4`). |
| Git | Required for remote skill sources and for the Nix test phase. |
| Nix | Optional; required only for the Nix install routes and the development shell. Flakes must be enabled. |
| CGO | Not required — the project is pure Go. |

Third-party Go dependencies (the only two):

```
github.com/yuin/goldmark v1.8.8
go.yaml.in/yaml/v3 v3.0.6
```

`ars` needs no database, no daemon, and no network access for local operations.
Network access is used only by `ars find` (the skills.sh directory) and by
installing or updating Git-sourced skills.

---

## 4. Installation

### 4.1 `nix run` — try it without installing

```sh
cd /path/to/ars
nix run . -- --version
# ars 0.1.0-dev
```

### 4.2 `nix build` — produce a store path

```sh
cd /path/to/ars
nix build --no-link          # --no-link leaves no ./result symlink in your tree
nix path-info .#default     # /nix/store/<hash>-ars-0.1.0-dev
"$(nix path-info .#default)/bin/ars" --version
```

Without `--no-link` Nix creates a `./result` symlink pointing at the build
output.

### 4.3 `nix profile` — install onto your `PATH`

```sh
cd /path/to/ars
nix profile add .           # 'nix profile install .' is the deprecated alias
ars --version
```

To install into a throwaway profile instead of mutating your user profile:

```sh
nix profile add --profile /tmp/ars-profile .
/tmp/ars-profile/bin/ars --version
```

Remove it again with `nix profile remove ars` (add
`--profile <path>` if you used a non-default profile).

### 4.4 `go build` — plain Go binary

```sh
cd /path/to/ars
go build -o ./ars ./cmd/ars
./ars --version
# ars 0.1.0-dev
```

Build into a scratch directory instead if you do not want a binary in your
working tree:

```sh
go build -o /tmp/ars ./cmd/ars
```

### 4.5 `go install` — into `GOBIN`

```sh
cd /path/to/ars
go install ./cmd/ars
"$(go env GOPATH)/bin/ars" --version
```

`GOBIN` is honoured if set; otherwise the binary lands in
`$(go env GOPATH)/bin`.

### 4.6 `go run` — developer loop

```sh
cd /path/to/ars
go run ./cmd/ars --version
```

### 4.7 Verifying the installation

```sh
ars --version
# ars 0.1.0-dev

ars version --json
# {"version":"0.1.0-dev"}

ars help
# prints the top-level command list

ars path
# prints the absolute path of the library home, e.g. /home/you/.ars
```

The version string is compiled in (`internal/cli.Version`, default
`0.1.0-dev`) and is **not** derived from git tags. The Nix flake injects the
same value at link time.

---

## 5. Quick start

This is a complete first run: initialise a project, add a skill, enable it,
see it land on disk, synchronise, and inspect the result.

```sh
# 0. (Optional) put the library somewhere else
export ARS_HOME="$HOME/.ars"

# 1. Create the project manifest and register the project
cd ~/work/my-project
ars init
# Initialized /home/you/work/my-project/ars.json

# 2. Install a skill into the central store
ars add https://github.com/anthropics/skills --skill pdf
# Installed "pdf" (git)

# 3. Enable it in this project — this creates the symlink
ars enable pdf
# Enabled skill(s): pdf
# Metadata budget: 0 → 111 / 4,000 tokens (+111, 3%)

# 4. Look at what landed
ls -l .agents/skills/
# lrwxrwxrwx .agents/skills/pdf -> /home/you/.ars/store/pdf

cat ars.json
# {
#   "disabled": [],
#   "enabled": ["pdf"],
#   "profileSnapshots": {},
#   "profiles": [],
#   "schemaVersion": 1,
#   "sources": { "pdf": { "source": "https://github.com/anthropics/skills.git", "subpath": "skills/pdf" } },
#   "targets": [".agents/skills"]
# }

# 5. Reconcile (idempotent; also used in CI)
ars sync
# Already up to date.

# 6. Inspect
ars status
ars list
ars show pdf
ars budget
```

Every one of those steps is covered in detail in [Workflows and
recipes](#11-workflows-and-recipes).

---

## 6. Core concepts

### 6.1 The library home

The **library home** is the single directory that holds all skill content and
all global state. It defaults to `~/.ars` and is resolved in this order:

1. the global `--home <dir>` flag,
2. the `ARS_HOME` environment variable,
3. `~/.ars`.

```sh
ars path              # -> /home/you/.ars
ars path my-skill     # -> /home/you/.ars/store/my-skill
ars config path       # -> /home/you/.ars/config.json
```

`ars` creates the home on demand with mode `0700`.

### 6.2 The central store

`~/.ars/store/<skill>/` holds the installed skill content. It contains real
directories, except for `linked` skills, whose store entry is a symlink to the
external working directory.

`~/.ars/lock.json` records the metadata for every installed skill: its `kind`
(`git`, `local`, `authored`, `linked`), where it came from (`source`,
`subpath`, `ref`, `commit`, `sourcePath`), whether it is pinned, the resolved
commit, the content hash, and install/update timestamps.

### 6.3 Projects

A **project** is any directory that contains an `ars.json` manifest. When you
run `ars` from inside a project, `ars` walks **upward** and uses the nearest
ancestor with a regular `ars.json` — so subdirectories of a project are part
of the project, and in a monorepo the nearest manifest wins.

`ars.json` is intended to be committed. It is written with mode `0644`
(existing permissions preserved), while all library-internal files are `0600`.

`~/.ars/projects.json` is an **advisory registry** of project roots you have
initialised, used by `ars projects`, `ars sync --all-projects`, and by
`ars remove`/`ars profile delete` to tell you which projects reference a
skill. Entries whose directory or manifest has disappeared are reported as
stale and skipped, not treated as errors.

### 6.4 Targets

A **target** is a project-relative directory into which skill symlinks are
projected. The default is `.agents/skills`. Common alternatives are
`.claude/skills` and `.cursor/skills`.

Target paths are validated strictly: relative only, characters limited to
`[A-Za-z0-9._/-]`, no empty/`.`/`..` segments, no `.git` segment, no leading
`-`, no trailing slash. Every existing path component between the project root
and the target is checked, and a symlinked component is rejected with
`path escapes root directory` — target operations can never leave the project.

Targets are set per project (`ars init --targets`, `ars targets add`) or
globally as a default (`ars config set defaultTargets ...`).

### 6.5 Managed symlinks

For each target and each active skill, `ars` maintains an **absolute
symlink**:

```
<project-root>/<target>/<skill>  ->  <canonical-home>/store/<skill>
```

Because the link points at the store *path* and not at an inode, replacing the
store directory (an update, a forced add, an import with `replace`) is
immediately visible in every project without rewriting a single symlink.

Two categories of entries can appear in a target directory:

* **Managed** — a symlink whose target resolves inside `~/.ars/store`. `ars`
  creates, repairs and removes these.
* **Unmanaged** — anything else: a plain file, a plain directory, or a symlink
  pointing elsewhere. `ars` **never modifies or deletes** unmanaged entries. It
  reports them as conflicts and suggests
  `ars import <target>/<skill> --move --on-conflict replace`.

### 6.6 The active set

```
active = ( ⋃ skills(attached profiles) ∪ enabled ) \ disabled
```

* `enabled` — skills explicitly enabled in `ars.json`.
* `disabled` — skills explicitly muted in `ars.json` (a *persisting* mute: it
  survives even if a profile would otherwise supply the skill).
* `profiles` — named groups attached to the project.

### 6.7 `lock.json` and `ars.json`

| File | Location | Purpose | Committed? |
|---|---|---|---|
| `lock.json` | `~/.ars/lock.json` | Per-skill install metadata: kind, source, ref, commit, content hash, timestamps. | No — machine-local. |
| `ars.json` | `<project>/ars.json` | Project manifest: schema version, targets, attached profiles, enabled/disabled skills, per-skill sources, profile snapshots, optional `ignoreMode`. | **Yes** — this is the reproducible part. |

Both carry a top-level integer `schemaVersion` (currently `1`). A file with a
higher version is never overwritten; `ars` fails closed and tells you to
upgrade.

### 6.8 Skills enabled per project

`ars enable <skill>` adds the skill to `ars.json`'s `enabled` list (and lifts
any mute), then creates or repairs the symlink in every target. `ars disable
<skill>` removes it from `enabled`, unlinks only the ars-managed symlinks, and
adds it to `disabled` if an attached profile still supplies it.

Enabling or disabling also refreshes `ars.json`'s `sources` map for the new
active set and prints a metadata-budget delta:

```
Metadata budget: 1,840 → 2,190 / 4,000 tokens (+350, 55%)
```

### 6.9 Profiles

A **profile** is a named group of skills stored in `~/.ars/config.json` under
`profiles`. Attaching a profile to a project also records a **snapshot** of its
members in `ars.json.profileSnapshots`. If the shared profile later changes,
the local definition wins and the drift is reported; if the profile is not
defined locally at all, the snapshot is used — which is what lets a teammate
without the profile definition keep the same skills active.

---

## 7. Command reference

`ars help` lists the top-level commands; `ars help <command>` prints a
command's summary, usage line and command-specific flags. Global flags are
accepted **before or after** the subcommand.

### 7.1 Global flags

| Long | Short | Type | Default | Effect |
|---|---|---|---|---|
| `--dry-run` | `-n` | bool | `false` | Preview changes without writing to disk. Mutating commands skip the lock, skip writes and skip prompts. Human lines are prefixed `[dry-run] `; JSON output carries `"dryRun": true`. |
| `--json` | — | bool | `false` | Emit machine-readable JSON on stdout. Forces colour off. Rejected by a few commands (see [§13](#13-json-output)). |
| `--yes` | `-y` | bool | `false` | Skip interactive confirmation prompts. Required in non-interactive terminals for remote installs, Git-tracked adoption/moves, and executable-file updates. |
| `--quiet` | `-q` | bool | `false` | Suppress non-essential success/summary output. Not honoured by `config get` and `config path` (so scripts can capture the value). |
| `--verbose` | `-v` | bool | `false` | Log detailed operations to stderr. Mutually exclusive with `--quiet`. |
| `--no-color` | — | bool | `false` | Disable ANSI colour output. (Colour is also disabled by `--json`, by a non-TTY stdout, by a non-empty `NO_COLOR`, and by `TERM=dumb`.) |
| `--home` | — | string | `""` | Override the library home. Takes precedence over `ARS_HOME`. Must not be empty. |
| `--cwd` | `-C` | string | `""` | Run as if started in this directory. Must be an existing directory. Mutually exclusive with `ars init --dir` and `ars sync --all-projects`. |
| `--help` | `-h` | bool | `false` | Show help. |
| `--version` | `-V` | bool | `false` | Print the version. With a subcommand, the version is printed and the command is **not** run. |

Flag-parsing rules:

* Flags may be interspersed with positionals.
* `--` terminates flag parsing; everything after it is positional.
* A lone `-` is **not** a flag — it is the stdin sentinel (see
  [§7.4](#74-stdin-selection)).
* Scalar flags use last-wins semantics and accept `--flag=value`
  (including `--flag=false`).
* Slice flags (`FlagStringSlice`) append each occurrence in order.
* **Bundled short flags are rejected**: `-ny` is an error; use `-n -y`.
* Unknown flags produce up to three "Did you mean" suggestions.
* `--quiet` and `--verbose` together are an error.

### 7.2 Command table

| Command | Aliases | Summary |
|---|---|---|
| `add` | — | Install one or more skills into the library from a local path or Git source |
| `backups` | `backup` | Inspect or prune saved skill backups |
| `budget` | — | Estimate metadata, body, and reference token overhead |
| `completion` | — | Generate static shell completion script |
| `config` | — | Inspect or modify ars configuration |
| `disable` | — | Disable skills or detach profiles in the current project |
| `doctor` | — | Diagnose library and project health and apply safe local fixes |
| `edit` | — | Open a skill's SKILL.md or relative file in your configured editor |
| `enable` | — | Enable skills or attach profiles in the current project |
| `find` | — | Search the public skills.sh directory |
| `help` | — | Show help for ars or a specific command |
| `import` | — | Import existing local skill directories into the ars library |
| `init` | — | Initialize ars.json in the current project |
| `link` | — | Link a local skill directory into the library store |
| `lint` | — | Validate skill frontmatter, links, scripts, and overlap |
| `list` | `ls`, `search` | List and filter skills in the local library |
| `new` | — | Scaffold a new authored skill in the library |
| `path` | — | Print canonical absolute path(s) to the library home or installed skills |
| `profile` | `profiles` | Manage named skill profiles |
| `projects` | `project` | List registered projects and their sync status |
| `remove` | `rm` | Remove one or more skills from the library store |
| `restore` | — | Restore a skill from a saved backup |
| `show` | — | Inspect details, files, tokens, and lint summary for one skill |
| `status` | `st` | Show current project targets, profiles, budget, drift, and next action |
| `sync` | — | Reconcile project target symlinks with ars.json |
| `targets` | `target` | Manage project target skill directories |
| `update` | `up` | Update installed Git skills or explicitly named local skills |
| `version` | — | Print the ars version |

There is also a hidden `__complete <skills|profiles|targets|backup-skills>`
helper used by the generated shell completion scripts. It prints newline-
separated candidates and always exits `0`.

### 7.3 Per-command reference

#### `ars init`

```
ars init [--targets <path>...] [--profile|-p <p>...] [--ignore <mode>] [--dir <path>] [--adopt] [--on-conflict skip|rename|replace] [--force|-f]
```

Initialise `ars.json` in the current project.

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--targets` | — | string slice | empty | Target skill directory (repeatable, comma-separated). |
| `--target` | — | string slice | empty | Alias for `--targets`. |
| `--profile` | `-p` | string slice | empty | Attach a named profile and link its skills (repeatable). |
| `--ignore` | — | string | unset | Project `ignoreMode` override: `exclude`, `gitignore`, or `none`. |
| `--dir` | — | string | unset | Initialise `ars.json` in this exact directory. Mutually exclusive with `-C/--cwd`. |
| `--adopt` | — | bool | `false` | Adopt existing unmanaged in-target skills into the store. |
| `--on-conflict` | — | string | unset | Conflict policy with `--adopt`: `skip`, `rename`, `replace`. |
| `--force` | `-f` | bool | `false` | Overwrite an existing `ars.json` (and confirm Git-tracked adoption). |

What it does, in order:

1. Resolves the project root: `--dir` wins, otherwise the Git repository root
   of the working directory, otherwise the working directory.
2. Refuses to clobber an existing `ars.json` (exit `3`, `pass --force to
   overwrite`). `--yes` does **not** authorise overwriting.
3. Resolves targets: explicit `--targets` → `config.json` `defaultTargets` →
   the built-in `.agents/skills`.
4. Resolves and attaches any `--profile` names (unknown profile → exit `2`).
5. Writes `ars.json` atomically.
6. Links active skills into every target.
7. Discovers unmanaged skills in the targets and reports them.
8. Refreshes Git hygiene (writes the managed ignore block).
9. Registers the project in `~/.ars/projects.json`.

In an interactive terminal `init` offers to adopt pre-existing unmanaged
skills: `Found N existing skill(s) in <targets> — adopt into ~/.ars now?
[y/N]:`. Declining is a clean success (exit `0`).

```sh
ars init
ars init --targets .agents/skills --targets .claude/skills
ars init --dir ~/work/other-project
ars init --adopt --yes
```

#### `ars add`

```
ars add <source> [--name <name>] [--skill <name>...] [--all] [--ref <ref>] [--subpath <dir>] [--enable] [--force]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--name` | — | string | unset | Override the installed store name (single skill only). |
| `--skill` | `-s` | string slice | empty | Select a skill from a multi-skill source (repeatable). |
| `--all` | `-a` | bool | `false` | Install all discovered skills. |
| `--ref` | — | string | unset | Git branch, tag, or commit SHA. |
| `--subpath` | — | string | unset | Relative subdirectory inside a Git repository. |
| `--enable` | `-e` | bool | `false` | Immediately enable the installed skill(s) in the current project. |
| `--force` | `-f` | bool | `false` | Back up and overwrite a same-source skill with changed content. |

Collision matrix:

| Situation | Behaviour |
|---|---|
| Name free | Install. |
| Same source, identical content | No-op: `Skill "x" is already installed`. |
| Same source, different content | Refused unless `--force`; with `--force` the old copy is backed up first and the status is `updated`. |
| Different source | **Always refused, even with `--force`.** Use `--name <alt>`. |
| Pinned Git skill, same content, ref differs from the remote default branch | Only the pin in `lock.json` is rewritten (`ref-updated`). |

Installing or overwriting from a **remote** source shows a combined safety
review in a terminal and asks `Install these skills? [y/N]:`. In a
non-interactive terminal the command refuses (exit `2`) with a copy-pasteable
re-run command ending in `--yes`.

```sh
ars add owner/repo
ars add owner/repo@v1.2.3
ars add owner/repo/skills/pdf --skill pdf
ars add https://github.com/anthropics/skills.git --all --yes
ars add ./local-skill-dir --enable
```

#### `ars update`

```
ars update [skill...] [--diff] [--force] [--ref <new>] [--unpin]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--diff` | — | bool | `false` | Print a unified diff as a read-only preview. |
| `--force` | `-f` | bool | `false` | Back up and overwrite locally edited skills; approve executable changes. |
| `--ref` | — | string | unset | Update named Git skill(s) from the same repo to a new ref. |
| `--unpin` | — | bool | `false` | Clear the pinned state on named Git skill(s) and track the default branch. |

* A **bare** `ars update` visits every skill in `lock.json`: pinned Git skills
  are skipped (`pinned`), local skills are skipped (refresh them by name),
  and linked/authored skills are skipped (`no remote upstream`).
* **Named** skills must exist in `lock.json` (unknown name → exit `2` with
  suggestions). A named **local** skill is refreshed from its recorded
  `sourcePath`.
* `--ref` and `--unpin` require explicit skill names, apply only to Git
  skills, and are mutually exclusive. `--ref` additionally requires all named
  skills to come from the same repository.
* The **local-edit guard**: if the store copy's hash differs from
  `lock.json`, the update is skipped (`skipped-edited`) unless `--force`.
* The **executable-change gate**: if the update adds or modifies `0755` files,
  one combined prompt is shown for the whole batch. In a non-interactive
  terminal without `--yes`/`--force` the command exits `2` with **zero**
  mutations.
* Fetches are deduplicated per `(repository, ref)`.

```sh
ars update                      # all updatable skills
ars update my-skill --diff      # read-only unified diff
ars update my-skill --dry-run   # status table
ars update my-skill --ref v2.0.0
ars update my-skill --unpin
```

#### `ars remove`

```
ars remove [skill...] [--force] [--no-backup]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--force` | `-f` | bool | `false` | Remove even if referenced by registered projects or profiles. |
| `--no-backup` | — | bool | `false` | Skip the automatic undo backup before deletion. |

A skill that is in the active set of any registered project, or that is a
member of any profile, cannot be removed:

```
error: cannot remove "myskill": still referenced by 1 project(s) and 0 profile(s)
Hint: Detach with: ars -C /path/to/project disable myskill
Hint: Or pass '--force' to remove "myskill" anyway
```

The reference set is re-checked under the library lock to close the race
window. Only the store entry and its `lock.json` entry are deleted — the
external target of a linked skill is never touched. Project symlinks are not
deleted; they become dangling managed symlinks, which `ars sync --prune`
removes.

```sh
ars remove my-skill
ars -C /path/to/project disable my-skill
ars remove my-skill
ars remove my-skill --force --no-backup
```

#### `ars import`

```
ars import <path> [--move] [--enable|-e] [--name <name>] [--skill|-s <name>...] [--all|-a] [--on-conflict skip|rename|replace] [--force|-f]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--move` | — | bool | `false` | Move in-target skills into the store and replace them with managed symlinks. |
| `--enable` | `-e` | bool | `false` | Enable the imported skills in the current project. |
| `--name` | — | string | unset | Override the store name (single skill only). |
| `--skill` | `-s` | string slice | empty | Import specific skill(s) from a parent directory (repeatable). |
| `--all` | `-a` | bool | `false` | Import all discovered skills in a parent directory. |
| `--on-conflict` | — | string | unset | Conflict policy when the store name exists: `skip`, `rename`, `replace`. |
| `--force` | `-f` | bool | `false` | Confirm moving Git-tracked skill directories. |

`<path>` may be a skill directory (contains `SKILL.md`) or a parent directory
of skills. By default the skill is **copied** into the store and its
`sourcePath` is recorded, so `ars update <name>` can refresh it later.

`--move` requires the source to sit inside a configured target of an
initialised project. The original directory is moved into the store and
replaced by a managed symlink; the move is reversible (the original is stashed
in a sibling `.ars-move-bak-*` directory and restored if a later step fails).

Identical content already in the store is deduplicated rather than duplicated.
Conflict handling without `--on-conflict`: a terminal prompts
`Choose [s]kip, [r]ename (<name>-2), [R]eplace, or [q]uit`; a non-interactive
run skips.

```sh
ars import ./skills/my-skill
ars import ./skills --all
ars import ./skills/my-skill --on-conflict rename
ars import ./.agents/skills/my-skill --move --yes
```

#### `ars new`

```
ars new <name> [--description <text>] [--edit] [--enable|-e]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--description` | — | string | unset | Starter `SKILL.md` description. |
| `--edit` | — | bool | `false` | Open the scaffolded `SKILL.md` in your configured editor. |
| `--enable` | `-e` | bool | `false` | Enable the newly created skill in the current project. |

Scaffolds `~/.ars/store/<name>/SKILL.md` and records it as kind `authored`:

```markdown
---
name: my-new-skill
description: Describe when and how to use this skill.
---

# my-new-skill

## When to Use

Describe the tasks and triggers where this skill applies.

## Instructions

Add step-by-step guidance for the agent here.
```

`--edit` requires a TTY and cannot be combined with `--json`;
`--dry-run --edit` prints the resolved editor command instead of running it.

#### `ars link`

```
ars link <path> [--name <name>] [--enable|-e] [--force|-f]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--name` | — | string | unset | Override the store name instead of deriving it from the directory name. |
| `--enable` | `-e` | bool | `false` | Enable the linked skill in the current project. |
| `--force` | `-f` | bool | `false` | Back up and replace an existing store entry with this link. |

The target must be a directory containing a regular `SKILL.md` and must not
resolve inside `~/.ars/store`. The store entry becomes a symlink to the
external directory (kind `linked`). Re-linking the same canonical target is an
idempotent no-op.

#### `ars edit`

```
ars edit [skill] [relpath] [--create]
```

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `--create` | bool | `false` | Create `[relpath]` (and missing parent directories) inside the skill directory if absent. |

Editor resolution: `ARS_EDITOR` → `config.json` `editor` → `$VISUAL` →
`$EDITOR`. The command string is tokenised **without a shell** (single quotes,
double quotes with `\"`/`\\`, and outside backslash escapes) and executed
directly — there is no shell interpolation, so wrappers such as `open -W -t`
work. The target path must be relative and contained inside the skill
directory; absolute paths, `..` escapes, symlink escapes and symlink cycles
are refused.

The library lock is not held while the editor runs; afterwards `ars`
re-acquires it and detects a concurrent removal or replacement (exit `3`).

#### `ars path`

```
ars path [skill...]
```

Prints the canonical absolute path of the library home (no arguments) or of
each named skill. For linked skills the resolved external target is printed.
Names may be piped in with `-`.

```sh
ars path
ars path my-skill
printf 'pdf\ndocx\n' | ars path -
```

#### `ars enable` / `ars disable`

```
ars enable  [skill...] [-p <profile>...]
ars disable [skill...] [-p <profile>...]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--profile` | `-p` | string slice | empty | Attach (enable) or detach (disable) a named profile (repeatable). |

`enable <skill>` adds the skill to `enabled` and lifts any mute. If the skill
comes from an attached profile it is not redundantly added to `enabled` —
only the mute is lifted.

`disable <skill>` removes it from `enabled`; if an attached profile still
supplies it, it is added to `disabled` as a persisting mute.

`enable -p <p>` attaches the profile and records a snapshot of its skills in
`ars.json.profileSnapshots`. `disable -p <p>` detaches the profile, deletes
its snapshot, and prunes `disabled` entries no remaining profile provides.

Both commands refresh Git hygiene, update `projects.json`, and print the
metadata-budget delta.

#### `ars profile`

```
ars profile list
ars profile show <profile>
ars profile create <profile> [skill...] [--from-project]
ars profile add  <profile> [skill...]
ars profile rm   <profile> [skill...]
ars profile delete <profile> [--force]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--from-project` | — | bool | `false` | Snapshot the current project's active skills into the new profile (create only). |
| `--force` | `-f` | bool | `false` | Delete a profile even when referenced by registered projects (delete only). |

`create --from-project` cannot be combined with explicit skill arguments.
`profile add` / `profile rm` are idempotent — removing a non-member is a
clean no-op. `profile delete` is refused (exit `3`) while a registered project
still attaches the profile, unless `--force`.

`profile show` lists members with their installed state, metadata token cost,
and the projects using the profile.

```sh
ars profile create team --from-project
ars profile add team pdf
ars profile rm team pdf
ars profile show team
ars profile delete team --force
```

#### `ars targets`

```
ars targets list
ars targets add <path...>
ars targets rm   <path...>       # alias: remove
```

No command-specific flags.

`list` prints per-target managed/unmanaged counts. `add` normalises the path,
adds it to `ars.json`, immediately links the active skills into it, and
refreshes Git hygiene. `rm` unlinks the managed symlinks in the removed target
and deletes the target directory **only if it is empty afterwards**; unmanaged
entries are never removed. Removing a target that is not configured is exit
`2`.

#### `ars sync`

```
ars sync [--fetch] [--prune] [--apply] [--refresh-snapshots] [--all-projects]
```

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `--fetch` | bool | `false` | Fetch missing active skills listed in `ars.json` sources. |
| `--prune` | bool | `false` | Remove stale ars-managed symlinks outside the active set. |
| `--apply` | bool | `false` | Shorthand for `--fetch --prune`. |
| `--refresh-snapshots` | bool | `false` | Update `profileSnapshots` and `sources` in `ars.json`. |
| `--all-projects` | bool | `false` | Reconcile every registered project in `projects.json`. |

A plain `ars sync` computes the active set, links every active skill that
exists in the store into every target (creating missing symlinks and
repairing mispointed ones), optionally prunes, refreshes Git hygiene, and
updates `projects.json`. It is idempotent — a converged project reports
`Already up to date.`

`--fetch` installs missing active skills that have a `sources` entry in
`ars.json`. Only Git sources can be fetched; a local/linked/authored skill
with no remote source is reported as
`active skill "x" is not installed and has no remote source (install manually)`.
Sources are validated up front and fetches are deduplicated per
`(repository, ref)`. If two registered projects declare the same skill name
with different sources, the skill is skipped for **all** projects with a
warning.

`--prune` removes ars-managed symlinks that are stale — the skill left the
active set, or its store entry is gone. A linked skill whose external
directory is missing is preserved. Unmanaged entries are never pruned.

`--all-projects` reconciles every valid registered project. Stale registry
entries are skipped with a hint to run `ars doctor --fix`.

`--all-projects` and `-C/--cwd` are mutually exclusive.

#### `ars lint`

```
ars lint [skill...] [--all|-a] [--rule <id>...] [--ignore <id>...] [--fix] [--strict]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--all` | `-a` | bool | `false` | Lint all skills in the library. |
| `--rule` | — | string slice | empty | Run only the specified lint rule ID (repeatable). |
| `--ignore` | — | string slice | empty | Skip the specified lint rule ID (repeatable). |
| `--fix` | — | bool | `false` | Apply safe local fixes (`chmod +x` on authored/local scripts). |
| `--strict` | — | bool | `false` | Treat warnings as blocking (exit `3`). |

`--rule` and `--ignore` cannot be combined. Unknown rule IDs are exit `2`
with suggestions. Comma-separated values are **not** split — repeat the flag.
With no selector, the scope is the current project's active skills.

#### `ars budget`

```
ars budget [skill...] [--profile|-p <p>...] [--all|-a] [--include-references] [--max <N>] [--strict]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--profile` | `-p` | string slice | empty | Include skills from a named profile (repeatable). |
| `--all` | `-a` | bool | `false` | Estimate the budget across all library skills. |
| `--include-references` | — | bool | `false` | Include `references/` files in token totals. |
| `--max` | — | int | `tokenBudget.maxMetadataTokens`, else `4000` | Override the maximum metadata token threshold. |
| `--strict` | — | bool | `false` | Exit `3` when the threshold is exceeded or store skills are missing. |

`--all` cannot be combined with explicit skill names or `--profile`.
`--max` must be a positive integer.

#### `ars doctor`

```
ars doctor [--fix] [--strict] [--ignore <id>...]
```

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `--fix` | bool | `false` | Apply safe, local, reversible fixes to managed entries. |
| `--strict` | bool | `false` | Treat warnings as blocking (exit `3`). |
| `--ignore` | string slice | empty | Skip the specified doctor check ID (repeatable). |

Unknown check IDs are exit `2` with suggestions. Comma-separated values are
not split — repeat the flag.

#### `ars list`

```
ars list [query] [--enabled|--disabled|--muted] [--profile|-p <p>...] [--kind <k>] [--edited] [--unused] [--names-only] [--sort name|tokens|updated] [--reverse|-r]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--enabled` | — | bool | `false` | Only skills active in the current project. |
| `--disabled` | — | bool | `false` | Only skills not active in the current project. |
| `--muted` | — | bool | `false` | Only skills explicitly muted in `ars.json`. |
| `--profile` | `-p` | string slice | empty | Filter by profile membership (repeatable). |
| `--kind` | — | string | unset | Filter by skill kind: `git`, `local`, `linked`, `authored`. |
| `--edited` | — | bool | `false` | Only locally edited Git skills. |
| `--unused` | — | bool | `false` | Only skills unreferenced by registered projects or profiles. |
| `--names-only` | — | bool | `false` | Print bare skill names, one per line. |
| `--sort` | — | string | `name` | Sort order: `name`, `tokens`, or `updated`. |
| `--reverse` | `-r` | bool | `false` | Reverse the primary sort order. |

`--enabled`, `--disabled` and `--muted` are mutually exclusive and all three
require an initialised project. `--names-only` cannot be combined with
`--json`. The positional query is a case-insensitive substring match against
the skill **name or description**.

#### `ars show`

```
ars show [skill] [--readme | --file <relpath>]
```

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `--readme` | bool | `false` | Print raw `SKILL.md` content to stdout. |
| `--file` | string | unset | Print a raw contained file inside the skill directory to stdout. |

`--readme` and `--file` are mutually exclusive, and neither can be combined
with `--json`. `--file` requires a non-empty relative path contained within
the skill directory.

#### `ars status`

```
ars status [--check]
```

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `--check` | bool | `false` | Exit `3` when the project is out of sync. |

Must be run inside an initialised project.

#### `ars projects`

```
ars projects [list]
```

Alias: `project`. Lists registered projects and their sync status. Columns:
`PATH`, `LAST SYNCED`, `ACTIVE`, `STATUS` (`in sync`, `out of sync`,
`missing`, `invalid`).

#### `ars find`

```
ars find <query> [--owner <owner>] [--limit <N>] [--uninstalled] [--add] [--enable]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--owner` | — | string | unset | Filter results to a specific GitHub owner (case-insensitive). |
| `--limit` | — | int | `10` | Maximum number of results to display (1–50). |
| `--uninstalled` | — | bool | `false` | Hide skills already installed in the local library. |
| `--add` | — | bool | `false` | Interactively select and install matching skills (TTY only). |
| `--enable` | `-e` | bool | `false` | Enable installed skill(s) in the current project (requires `--add`). |

`--limit` must be between 1 and 50. `--enable` requires `--add`; `--add`
requires a TTY and cannot be combined with `--json`.

#### `ars backups`

```
ars backups list [skill]
ars backups prune [skill] [--keep <N>] [--all] [--force]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--keep` | — | int | `5` | Number of newest backups to keep per skill. |
| `--all` | `-a` | bool | `false` | Delete all skill backups (equivalent to `--keep 0`). |
| `--force` | `-f` | bool | `false` | Confirm destructive prune without prompting. |

`--keep` and `--all` are mutually exclusive; `--keep` must be non-negative.
`--all`/`--keep 0` requires confirmation: satisfied by `--dry-run`, `--yes`,
`--force`, or an interactive prompt. Otherwise it is exit `2` with the hint
`re-run with: ars backups prune … --yes`.

#### `ars restore`

```
ars restore [skill] [--backup <timestamp|latest>] [--diff] [--force]
```

| Flag | Short | Type | Default | Meaning |
|---|---|---|---|---|
| `--backup` | — | string | `latest` | Backup timestamp, prefix, or `latest`. |
| `--diff` | — | bool | `false` | Preview a diff against the current store copy without restoring. |
| `--force` | `-f` | bool | `false` | Overwrite the existing store entry without prompting. |

The selector may be `latest`, a full `YYYYMMDDTHHMMSSZ[-N]` timestamp, or an
unambiguous timestamp prefix. `--diff` is fully read-only.

#### `ars config`

```
ars config [--project] [list|get <key>|set <key> <value>|add <key> <value...>|rm <key> <value...>|unset <key>|path]
```

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `--project` | bool | `false` | Operate on the project-scoped `ars.json` `ignoreMode`. |

Subcommands: `list` (default), `get`, `set`, `add`, `rm`/`remove`, `unset`,
`path`. `add`/`rm` are only valid for the array keys `defaultTargets` and
`lint.ignoreRules`. `config --project` supports only `list`, `get`, `set`,
`unset`, `path`, and only the key `ignoreMode`.

```sh
ars config list
ars config get tokenBudget.maxMetadataTokens
ars config set editor "code --wait"
ars config set tokenBudget.maxMetadataTokens 6000
ars config add defaultTargets .claude/skills
ars config rm lint.ignoreRules broken-link
ars config unset lint.maxBodyLines
ars config path
ars config --project set ignoreMode gitignore
```

#### `ars completion`

```
ars completion <bash|zsh|fish|powershell>
```

Prints a self-contained static completion script to stdout. No
command-specific flags. `--json` is rejected.

#### `ars version`

```
ars version [--json]
```

Prints the version. `--json` produces `{"version":"0.1.0-dev"}`.

#### `ars help`

```
ars help [command]
```

At most one command name. `--json` is rejected.

### 7.4 Stdin selection

Many commands accept `-` as the single positional argument, meaning "read
newline-delimited skill names from stdin":

```bash
printf 'pdf\ndocx\n' | ars enable -
printf 'pdf\n' | ars remove -
```

* `-` cannot be combined with other positional arguments.
* `-` is rejected on a TTY (it requires piped input).
* `\r` is stripped, lines are trimmed, and blank lines are skipped.
* Zero non-blank lines is a clean no-op with exit `0` (in `--json` mode an
  empty envelope is emitted).

Commands accepting `-`: `remove`/`rm`, `enable`, `disable`, `path`,
`update`/`up`, `lint`, `budget`, `profile add`, `profile rm`/`remove`.

### 7.5 Interactive pickers

In a terminal, commands with an optional skill list open a numbered picker on
stderr:

```
Select [number(s) e.g. 1,3-5, a=all, page 1/3: n=next, p=prev, /term=filter, /=clear, q=abort]:
```

Rows look like `  NN) <name> [badge] — <description> (<meta>)`. Twenty rows
per page. `q` or EOF aborts with exit `3`.

---

## 8. Configuration reference

### 8.1 Global configuration (`~/.ars/config.json`)

The CLI uses **dotted** key names; the JSON file is **nested**:

```json
{
  "schemaVersion": 1,
  "defaultTargets": [".agents/skills"],
  "ignoreMode": "exclude",
  "editor": "code --wait",
  "tokenBudget": { "maxMetadataTokens": 4000 },
  "lint": {
    "maxDescriptionChars": 1024,
    "maxBodyLines": 500,
    "overlapThreshold": 0.6,
    "ignoreRules": []
  }
}
```

| Key | Type | Default | Meaning |
|---|---|---|---|
| `defaultTargets` | array of strings | `[".agents/skills"]` | Default project target directories where skills are symlinked. Each entry must be a normalised relative path matching `^[A-Za-z0-9._/-]+$`; it may not be absolute, contain `.`/`..`/empty segments, target `.git` (case-insensitively), or start with `-`. Sorted and de-duplicated on save. Non-empty. |
| `ignoreMode` | string | `"exclude"` | Which ignore file `ars` manages: `exclude` (`.git/info/exclude`), `gitignore` (`.gitignore`), or `none`. |
| `editor` | string | `""` (falls through to `$VISUAL`/`$EDITOR`) | Editor command used by `ars edit` and `ars new --edit`. Stored shell-free: single/double quotes and backslash escapes are honoured, and the command is executed without a shell. Setting it to `""` unsets the key. |
| `tokenBudget.maxMetadataTokens` | integer > 0 | `4000` | Ceiling on total metadata tokens reported by `ars budget` and `ars status`. Overridden per invocation by `ars budget --max`. |
| `lint.maxDescriptionChars` | integer > 0 | `1024` | Maximum characters in a skill's frontmatter `description` before the `description-length` rule fires. |
| `lint.maxBodyLines` | integer > 0 | `500` | Maximum body lines of `SKILL.md` before the `body-too-long` rule fires. |
| `lint.overlapThreshold` | float in `(0, 1]` | `0.6` | Cosine-similarity threshold above which the `overlapping-trigger` rule fires. |
| `lint.ignoreRules` | array of rule IDs | `[]` | Lint rule IDs to suppress. See [§12.1](#121-lint-rules). |

`profiles` also lives in `config.json` (a map of profile name → array of
skill names) but is **managed by the `ars profile` commands**, not by
`ars config set/add/rm/unset`. Setting it through `ars config` is rejected
with a pointer to `ars profile`.

**Value sources.** `ars config list` prints each key with its origin
(`default`, `config`, `env`, or `project`):

* `editor` resolves as `ARS_EDITOR` → `config.json` `editor` → `$VISUAL` →
  `$EDITOR` → `""`.
* All other keys resolve as `config.json` value → built-in default.
* Project-scoped `ignoreMode` resolves as `ars.json` → `config.json` →
  `exclude`.

**Unknown keys** in `config.json` are preserved verbatim across round-trips.
An unknown key passed to `ars config set`/`get` is exit `2` with fuzzy
suggestions.

### 8.2 Project configuration (`<project>/ars.json`)

| Key | Type | Default | Meaning |
|---|---|---|---|
| `schemaVersion` | integer | `1` | Required. Version of this manifest. |
| `ignoreMode` | string | absent → inherits `config.json` → `exclude` | Project-scoped override of the global ignore mode. One of `exclude`, `gitignore`, `none`. |
| `targets` | array of strings | `[]` | Target directories (relative to the project root) where skill symlinks are projected. Sorted and de-duplicated. |
| `profiles` | array of profile names | `[]` | Profiles attached to this project. |
| `enabled` | array of skill names | `[]` | Explicitly enabled skills. |
| `disabled` | array of skill names | `[]` | Explicitly disabled (muted) skills. |
| `sources` | map: skill name → source | `{}` | Where each skill came from. On read it accepts the GitHub shorthand string (`"owner/repo[/subpath][@ref]"`) or a split object `{source, subpath?, ref?}`. On save it is always the normalised split object. Transport allowlist: `https://`, `ssh://`, `git@host:path`, or GitHub shorthand — `http://`, `file://`, `ext::`, local paths and skills.sh URLs are rejected. |
| `profileSnapshots` | map: profile name → array of skill names | `{}` | Snapshot of a profile's members at attach time, so a project stays reproducible if the shared profile later changes. |

Unknown top-level keys in `ars.json` are preserved across round-trips.

### 8.3 Setting configuration

```sh
# Global
ars config list
ars config get editor
ars config set editor "code --wait"
ars config set tokenBudget.maxMetadataTokens 6000
ars config set lint.maxBodyLines 300
ars config add defaultTargets .claude/skills
ars config add lint.ignoreRules broken-link
ars config rm lint.ignoreRules broken-link
ars config unset lint.maxBodyLines
ars config path

# Project (only ignoreMode is project-scoped)
ars config --project list
ars config --project get ignoreMode
ars config --project set ignoreMode gitignore
ars config --project unset ignoreMode
ars config --project path
```

Array values accept either JSON (`'["a","b"]'`) or comma-separated syntax
(`"a,b"`). `ars config rm` of the last `defaultTargets` entry fails — the
default set must not become empty.

---

## 9. Environment variables

| Variable | Default | Effect |
|---|---|---|
| `ARS_HOME` | unset → `~/.ars` | Library home directory. Overridden by `--home`. Listed in `ars config list` under "Active environment overrides" unless `--home` was given. |
| `ARS_EDITOR` | unset | Highest-priority editor override (beats `config.json` `editor`, `$VISUAL`, `$EDITOR`). Must be non-empty after trimming. |
| `ARS_GIT_TIMEOUT` | unset → `60s` | Per-invocation Git subprocess timeout. Parsed with Go duration syntax; must be a positive duration. |
| `ARS_SKILLS_SH_URL` | unset → `https://skills.sh` | Base URL for the skills.sh directory API used by `ars find`. Must be an `https://` URL (plain `http://` is allowed only for `localhost`, `127.0.0.1`, `::1`). |
| `ARS_HTTP_TIMEOUT` | unset → `15s` | HTTP timeout for `ars find` skills.sh requests. Must be a positive duration. |
| `NO_COLOR` | unset | A **non-empty** value disables ANSI colour. An empty `NO_COLOR=""` does not. |
| `EDITOR` | unset | Editor fallback (after `ARS_EDITOR` and `config.json`). |
| `VISUAL` | unset | Editor fallback, preferred over `EDITOR`. |
| `TERM` | unset | `TERM=dumb` disables ANSI colour. |

`ARS_HOME`, `ARS_GIT_TIMEOUT`, `ARS_EDITOR`, `ARS_SKILLS_SH_URL`,
`ARS_HTTP_TIMEOUT` and `NO_COLOR` are the variables reported by
`ars config list`.

There is **no** `ARS_LOCK_TIMEOUT` variable; the library lock wait is a fixed
5 seconds.

---

## 10. On-disk layout

### 10.1 Library home

```
~/.ars/                                     (0700)
├── config.json                             (0600)  global config
├── lock.json                               (0600)  skill lock file
├── projects.json                           (0600)  project registry
├── .lock                                   (0600)  advisory library lock
├── .lock.meta                              (0600)  current lock holder metadata
├── store/                                  (0700)
│   └── <skill>/                                      installed skill directory
│       └── SKILL.md, references/, scripts/, …        (or a symlink for linked skills)
├── .staging/                               (0700)
│   ├── stage-<random>/                             transient per-operation staging dir
│   └── stage-<random>.lock                         (0600) sibling advisory lock
└── backups/                                (0700)
    ├── skills/
    │   └── <skill>-<YYYYMMDDTHHMMSSZ>[-N]/ (0700)
    │       ├── lock-entry.json                    (0600) backup metadata
    │       └── content/                           backed-up skill directory
    │                                               (absent for linked skills)
    └── migrations/
        └── <name>-v<old>-<YYYYMMDDTHHMMSSZ>.json  (0600) pre-migration backups
```

`~/.ars/lock.json` per-skill entry:

```json
{
  "schemaVersion": 1,
  "skills": {
    "pdf": {
      "kind": "git",
      "source": "https://github.com/anthropics/skills.git",
      "subpath": "skills/pdf",
      "ref": "main",
      "pinned": true,
      "commit": "…",
      "contentHash": "…",
      "installedAt": "2026-01-01T00:00:00Z",
      "updatedAt": "2026-01-01T00:00:00Z"
    }
  }
}
```

`kind` is one of `git`, `local`, `authored`, `linked`. `pinned` is written
only when true; empty strings are omitted on save.

`~/.ars/projects.json`:

```json
{
  "schemaVersion": 1,
  "projects": {
    "/abs/canonical/project/root": { "lastSynced": "2026-01-01T00:00:00Z" }
  }
}
```

### 10.2 Project side

```
<project>/
├── ars.json                                (0644)  project manifest — commit this
├── .agents/skills/                          (0750)  default target
│   └── pdf -> /home/you/.ars/store/pdf               managed symlink
├── .claude/skills/                          (0750)  additional target
│   └── pdf -> /home/you/.ars/store/pdf
└── .git/info/exclude                                (default ignoreMode: exclude)
    # >>> ars managed (root: .) >>>
    /.agents/skills/pdf
    # <<< ars managed (root: .) <<<
```

The ignore block is delimited and owned by `ars`. The surrounding user lines
are preserved byte-for-byte, including their original line endings. If a
start marker has no matching end marker, `ars` refuses to modify the file
rather than risk swallowing your rules. Symlinked ignore files are refused.

Which file is used depends on the effective `ignoreMode`:

| `ignoreMode` | File | Notes |
|---|---|---|
| `exclude` (default) | `<repo>/.git/info/exclude` | Not written when the project is not inside a Git repo. The file is shared across linked worktrees, so `ars` warns and suggests `ignoreMode=gitignore`. |
| `gitignore` | `<project>/.gitignore` | Written even when the project is not in a Git repo. |
| `none` | neither | Cleanup only: `ars` removes its managed block from whichever file still contains it. |

---

## 11. Workflows and recipes

### 11.1 Adding a skill from GitHub shorthand

```sh
ars add owner/repo                      # latest default branch
ars add owner/repo@v1.2.3               # pinned to a tag
ars add owner/repo/skills/pdf --skill pdf
ars add owner/repo --all --yes          # every skill in the repo
```

### 11.2 Adding from a Git URL

```sh
ars add https://github.com/anthropics/skills.git --skill pdf
ars add https://github.com/anthropics/skills/tree/main/skills/pdf
ars add git@github.com:owner/repo.git --all --yes
ars add https://skills.sh/anthropics/skills/pdf
```

### 11.3 Updating

```sh
ars update                          # everything updatable
ars update pdf --diff               # read-only preview
ars update pdf --dry-run            # status table, no writes
ars update pdf --ref v2.0.0         # move to another ref (Git skills only)
ars update pdf --unpin              # follow the default branch again
ars update pdf --force              # overwrite local edits (backs up first)
```

If an update would introduce executable (`0755`) files, `ars` asks for
confirmation:

```
Executable (0755) file changes detected:
Apply updates containing executable file changes? [y/N]
```

### 11.4 Removing safely

```sh
ars remove pdf
# error: cannot remove "pdf": still referenced by 1 project(s) and 0 profile(s)
# Hint: Detach with: ars -C /path/to/project disable pdf
# Hint: Or pass '--force' to remove "pdf" anyway

ars -C /path/to/project disable pdf
ars remove pdf
```

Project symlinks are left behind as dangling managed symlinks; clean them up
with `ars sync --prune` or `ars doctor --fix`.

### 11.5 Authoring a new skill

```sh
ars new my-skill --description "Convert spreadsheets to CSV"
ars config set editor "code --wait"
ars edit my-skill
ars edit my-skill references/api.md --create
ars enable my-skill
```

The scaffolded file:

```markdown
---
name: my-skill
description: Convert spreadsheets to CSV
---

# my-skill

## When to Use

Describe the tasks and triggers where this skill applies.

## Instructions

Add step-by-step guidance for the agent here.
```

`ars lint my-skill` checks it.

### 11.6 Linking an existing directory

Use `ars link` when you are actively developing a skill in place and want
edits to show up immediately:

```sh
ars link ~/work/my-skill --enable
# Linked "my-skill" -> /home/you/work/my-skill
```

The store entry becomes a symlink to your working directory. `ars update`
reports it as having no remote upstream.

### 11.7 Importing existing in-project skills

```sh
# Copy a directory into the store
ars import ./skills/my-skill

# Adopt skills already living in a project target (inside an initialised project)
ars init --adopt --yes
ars import ./.agents/skills/my-skill --move --yes
```

`--move` requires the path to be inside a configured target of an initialised
project. Git-tracked paths are listed and confirmed before anything moves.

### 11.8 Backing up and restoring

Backups are automatic. `ars backups` lists them:

```sh
ars backups list
# bad  20261220T122233Z  remove          local   1 files  427 bytes
# Total: 1 backup(s), 427 bytes

ars backups list my-skill
ars backups prune --keep 3
ars backups prune --all --yes
```

Restoring:

```sh
ars restore my-skill --diff                 # read-only comparison
ars restore my-skill                        # latest backup
ars restore my-skill --backup 20261220T122233Z
ars restore my-skill --force                # overwrite an existing store entry
```

Backup retention is 5 per skill by default; older ones are pruned
automatically after each new backup.

### 11.9 Managing profiles

```sh
ars profile create team --from-project      # snapshot this project's active skills
ars profile add team pdf
ars profile rm team pdf
ars profile show team

ars enable -p team                          # attach + snapshot into ars.json
ars disable -p team                         # detach

ars profile delete team                     # refused while a project attaches it
ars profile delete team --force
```

### 11.10 Multi-project setup

```sh
# Project A
cd ~/work/project-a && ars init && ars enable pdf

# Project B, same skill
cd ~/work/project-b && ars init && ars enable pdf

# One update serves both
ars update pdf

# Reconcile every registered project at once
ars sync --all-projects

# See what is registered
ars projects
```

Because both projects symlink into the same store entry, one `ars update`
updates both.

### 11.11 CI usage

`ars` is designed so a teammate — or CI — can reproduce a project state.

```sh
#!/usr/bin/env bash
set -euo pipefail

export ARS_HOME="$RUNNER_TEMP/ars-home"

ars init --force                 # create ars.json if absent
ars sync --fetch --yes            # install missing skills declared in ars.json
ars lint --all --strict           # quality gate
ars budget --strict --max 4000    # metadata budget gate
ars status --check                # fail if the project drifted
```

For a committed `ars.json`, `ars sync --fetch --yes` is the single command
that brings a fresh checkout to the declared state. Note that `ars.json`
`enabled` entries only carry a `sources` entry for **Git** skills; local,
linked and authored skills have no remote source and must be installed
manually.

`ars sync --fetch` needs `--yes` in a non-interactive terminal (it presents a
remote safety review for the whole batch).

### 11.12 Shell-driven scripting

```sh
# Print the names of all enabled skills
ars list --enabled --names-only

# Fail if the metadata budget is exceeded
ars budget --strict || exit 1

# Fail if the project has drifted
ars status --check || exit 1

# Machine-readable project state
ars status --json | jq '.drift.inSync'
```

---

## 12. Quality tools

### 12.1 Lint rules

`ars lint` validates skills against ten rules.

| Rule ID | What it checks | Severity | Auto-fixable |
|---|---|---|---|
| `missing-from-store` | The skill is recorded but has no directory under the store. | error | no |
| `missing-skill-md` | No `SKILL.md` in the skill directory. | error | no |
| `invalid-frontmatter` | The YAML frontmatter fails to parse (missing fence, bad YAML). | error | no |
| `missing-field` | The frontmatter lacks a required `name` or `description`. | error | no |
| `name-mismatch` | The frontmatter `name` is not a valid identifier, or differs from the directory name. | warning; **info** when the difference is a recorded intentional rename | no |
| `description-length` | The frontmatter `description` exceeds `lint.maxDescriptionChars`. | warning | no |
| `broken-link` | A relative Markdown link/image target is missing, escapes the skill directory, or is inaccessible. | error | no |
| `script-not-executable` | A file under `scripts/` starts with `#!` but has no POSIX execute bit. | warning | yes, for `authored`/`local` skills only |
| `overlapping-trigger` | Two skill descriptions are too similar (TF-IDF cosine ≥ `lint.overlapThreshold`). | warning | no |
| `body-too-long` | The `SKILL.md` body exceeds `lint.maxBodyLines`. | info | no |

Notes:

* `--rule` runs **only** the listed rules and does **not** apply the
  `lint.ignoreRules` config list. `--ignore` removes rules from the default
  set.
* Rule IDs must be repeated individually — `--ignore a,b` is treated as one
  literal ID and rejected.
* `script-not-executable` is skipped entirely on Windows.
* `overlapping-trigger` needs at least two skills; it is never reported by
  `ars show`, which lints a single skill.
* `ars lint --fix` only applies `chmod +x` to `scripts/` entries of
  `authored` and `local` skills, and refreshes `contentHash` in `lock.json`
  for `authored` skills and for `local` skills without a `sourcePath`.

Example output:

```
bad
  [warning] name-mismatch (SKILL.md:2): frontmatter name "WRONG_Name" is not a valid skill identifier: …
    Hint: Use lowercase letters, digits, and hyphens (e.g. 'name: bad').
  [error] broken-link (SKILL.md:8): broken link target "nope.md" does not exist
    Hint: Create "nope.md" or update the link in SKILL.md.

Summary: 1 error(s), 1 warning(s), 0 info
```

### 12.2 Budget

`ars budget` estimates the token overhead of the active skill set. The unit is
an **estimated token** using a 4-bytes-per-token heuristic — it is not a
model-specific tokenizer, so treat the numbers as approximations.

* **Metadata tokens** = `ceil(len(name + "\n" + description) / 4)` — the
  frontmatter `name` and `description` joined by one newline, counted in
  bytes. If both are empty, the estimate is `0`.
* **Body tokens** = `ceil(len(body) / 4)` over the `SKILL.md` body.
* **Reference tokens** (only with `--include-references`) = `ceil(totalBytes / 4)`
  over all regular files under `references/`.

Only **metadata** tokens count against the cap. The cap resolves as
`--max` → `tokenBudget.maxMetadataTokens` → `4000`.

```
Metadata budget: 291 / 4000 tokens [#-------------------] 7%

SKILL       METADATA  SHARE   BODY
bad-skill   278       95.5%   7
demo-skill  13        4.5%    39
TOTAL       291       100.0%  46
```

When the budget is exceeded, the five heaviest skills are listed on stderr.
`ars enable`/`ars disable` print a before/after delta:

```
Metadata budget: 1,840 → 2,190 / 4,000 tokens (+350, 55%)
```

### 12.3 Doctor

`ars doctor` diagnoses the library and the current project. It is read-only
by default and never touches the network.

| Check ID | What it diagnoses | Severity | Auto-fixable by `--fix` |
|---|---|---|---|
| `dangling-managed-symlink` | A managed target symlink points at a store entry that no longer exists. | error | yes |
| `broken-linked-skill` | A `linked` skill's external directory was deleted or is not a directory. | error | no |
| `missing-store-skill` | An active project skill is absent from the store (error), or an unattached profile references a skill absent from the store (info). | error / info | no |
| `missing-target-symlink` | An active, healthy store skill has no symlink in a configured target. | warning | yes |
| `mispointed-managed-symlink` | A managed symlink points into the store but at the wrong skill name. | warning | conditionally (only when the store copy is healthy) |
| `stale-managed-symlink` | A managed symlink for a skill outside the active set. | warning | yes |
| `unmanaged-symlink` | A symlink in a target that does not point into the store. | warning | no — left untouched |
| `git-hygiene-stale` | The project's managed Git-ignore block is missing or out of date. A corrupt block (mismatched markers) shares this ID but is not auto-fixed. | warning | yes (non-corrupt case) |
| `lock-store-mismatch` | `lock.json` and the store disagree (either direction). | warning | no |
| `corrupt-registered-manifest` | A registered project's `ars.json` is unreadable or corrupt. | warning | no |
| `orphaned-staging` | A `~/.ars/.staging/*` directory whose sibling lock is not held. | info | yes |
| `profile-snapshot-drift` | An attached profile's `ars.json` snapshot differs from the local definition. | info | no — run `ars sync --refresh-snapshots` |
| `locally-edited-git-skill` | A `git` skill's on-disk content hash differs from `lock.json`. | info | no — review, or `ars update <name> --force` |
| `unmanaged-target-dir` | A real directory sits where `ars` manages symlinks. | info | no — `ars import <path> --move` |
| `stale-project-entry` | A `projects.json` entry whose root or `ars.json` no longer exists. | info | yes |

Example output:

```
[error] dangling-managed-symlink: dangling managed symlink .agents/skills/my-skill -> /home/you/.ars/store/my-skill
  Hint: Run 'ars doctor --fix' to remove the dangling managed symlink.

Summary: 1 error(s), 0 warning(s), 0 info
```

`ars doctor --fix` takes the library lock and applies only the safe, local,
reversible fixes listed above. `--dry-run` prints the plan without writing
anything. `ars doctor` never deletes unmanaged content, never reinstalls or
removes a skill, and never contacts the network.

### 12.4 Inspection commands

| Command | Purpose | Mutates disk? |
|---|---|---|
| `ars list` | List and filter library skills. | No |
| `ars show` | Inspect one skill in detail. | No |
| `ars status` | Project targets, profiles, budget, drift, and the next action. | No |
| `ars projects` | Registered projects and their sync status. | No |
| `ars lint` | Validate skill structure. | Only `chmod +x` under `--fix` |
| `ars budget` | Estimate token overhead. | No |
| `ars doctor` | Diagnose health. | Only planned fixes under `--fix` |

`ars status` is the command to reach for when something feels off: it lists
the drift (missing symlinks, stale symlinks, target conflicts, missing store
entries, stale Git hygiene, locally edited skills) and prints the single
recommended next command:

```
Status: out of sync
  Stale symlinks: 2 (.agents/skills/my-skill, .claude/skills/my-skill)
  Missing from store: 1 (my-skill)
Next: ars add <source>
```

The next-action suggestion is chosen deterministically, in this precedence
order: target conflicts (`ars import <path> --move --on-conflict replace`) →
`ars sync --apply` → `ars sync --fetch` → `ars add <source>` →
`ars sync --prune` → `ars sync` → `ars doctor` (corrupt
ignore block) → `ars doctor --fix` (stale ignore block) →
`ars sync --refresh-snapshots` (drifted profile snapshot) → nothing.

---

## 13. JSON output

### 13.1 Envelope shapes

Mutating commands emit a **mutating envelope**:

```json
{
  "command": "enable",
  "dryRun": false,
  "actions": [
    {
      "kind": "link",
      "target": ".agents/skills/pdf",
      "detail": "linked .agents/skills/pdf -> /home/you/.ars/store/pdf"
    }
  ],
  "projects": [
    { "path": "/home/you/work/my-project", "status": "synced" }
  ],
  "warnings": [],
  "errors": []
}
```

`actions` is always emitted (as `[]` when empty). `projects`, and the
`project`/`diff` fields of an action, are omitted when empty.

Errors (exit `1` and exit `2` under `--json`) emit an **error envelope** on
stdout while the human-readable diagnostic goes to stderr:

```json
{
  "error": {
    "code": 2,
    "message": "unknown skill \"nonexistent-skill\""
  }
}
```

`hint` and `suggestions` are omitted when empty.

### 13.2 Which commands support `--json`

| Command | Payload |
|---|---|
| `ars version` | `{"version":"0.1.0-dev"}` |
| `ars config list` | `{"scope":"global","values":{…},"envOverrides":{…}}` |
| `ars config get` | `{"key":"…","value":…,"source":"default\|config\|env\|project"}` |
| `ars config path` | `{"path":"…"}` |
| `ars profile list` | `{"profiles":[…]}` |
| `ars targets list` | `{"targets":[{"path":"…","managed":0,"unmanaged":0}]}` |
| `ars backups list` | `{"backups":[{…}],"totalSizeBytes":0}` |
| `ars path` | `{"paths":["…"]}` |
| `ars find` | `{"query":"…","results":[…]}` |
| `ars list` | `{"skills":[…]}` |
| `ars show` | Full skill detail (name, description, kind, version, provenance, tokens, files, lint summary, projects) |
| `ars status` | `{"projectRoot":…,"manifestPath":…,"targets":[…],"profiles":[…],"activeCount":…,"mutedCount":…,"budget":{…},"drift":{…},"nextAction":"…"}` |
| `ars projects` | `{"projects":[…]}` |
| `ars doctor` | `{"dryRun":false,"checks":[…],"errorCount":0,"warningCount":0,"infoCount":0}` |
| `ars lint` | `{"dryRun":false,"findings":[…],"errorCount":0,"warningCount":0,"infoCount":0}` |
| `ars budget` | `{"includeReferences":false,"skills":[…],"missingStore":[…],"totalMetadataTokens":0,"totalBodyTokens":0,"totalReferenceTokens":0,"maxMetadataTokens":4000,"exceeded":false}` |
| All mutating commands | The mutating envelope |

**Commands that reject `--json`:** `help` (and `ars --help`), `completion`,
`edit`, `new --edit`, `list --names-only`, `show --readme`, `show --file`,
`find --add`. Each is a usage error (exit `2`).

Output is a single JSON document followed by a newline. It is pretty-printed
with two-space indentation when stdout is a TTY and compact otherwise.

### 13.3 Consuming it in a script

```sh
#!/usr/bin/env bash
set -euo pipefail

# Fail if the project has drifted
if ! ars status --check --json > /tmp/status.json; then
  jq -r '.drift' /tmp/status.json
  exit 1
fi

# Names of enabled skills
ars list --enabled --names-only

# Machine-readable skill inventory
ars list --json | jq -r '.skills[] | select(.locallyEdited) | .name'

# Check the metadata budget
ars budget --all --json | jq -e '.exceeded == false' > /dev/null

# Read a single config value
cap=$(ars config get tokenBudget.maxMetadataTokens)
```

Note that `ars config get` and `ars config path` deliberately ignore
`--quiet` so scripts can always capture their output.

---

## 14. Shell completion

`ars completion <shell>` prints a self-contained static script to stdout for
`bash`, `zsh`, `fish`, and `powershell`. The scripts embed the command list,
all aliases, the flag names, and the value vocabularies (config keys, lint
rule IDs, doctor check IDs, skill kinds, ignore modes), and use the hidden
`ars __complete` helper for dynamic values (installed skill names, profile
names, project target paths, skills with backups).

### bash

```sh
ars completion bash > ~/.local/share/bash-completion/completions/ars
# or, for an immediate effect in the current shell:
source <(ars completion bash)
```

### zsh

```sh
ars completion zsh > ~/.zfunc/_ars
# ensure ~/.zfunc is on $fpath
fpath=(~/.zfunc $fpath)
autoload -U compinit && compinit
```

### fish

```sh
ars completion fish > ~/.config/fish/completions/ars.fish
```

### PowerShell

```powershell
ars completion powershell | Out-String | Invoke-Expression
# persist it:
ars completion powershell > $PROFILE\ars-completion.ps1
```

---

## 15. Exit codes

| Code | Meaning | Typical triggers |
|---|---|---|
| `0` | Success. | The command completed with no blocking findings. Also a clean no-op for an empty stdin selection, and for the hidden `__complete` helper. |
| `1` | Runtime or I/O failure. | Filesystem, Git, or network errors; a JSON write failure; a lock timeout; an unsafe skill tree; a corrupt or newer-schema data file; an editor exiting non-zero. |
| `2` | CLI usage error. | Bad flags, wrong argument counts, unknown command/flag/key/subcommand, empty `--home`/`--cwd`, mutually exclusive flags, and non-interactive guards (for example a remote install or a Git-tracked move without `--yes`). |
| `3` | Completed with findings, conflicts, or a user abort. | Lint/doctor/status/budget findings, store collisions, unmanaged target conflicts, missing store skills, lock drift, a skill still referenced by a project or profile, `init` on an existing `ars.json`, and aborting an interactive picker or confirmation prompt. |
| `130` | Terminated by SIGINT (128 + 2). | Ctrl-C. |
| `143` | Terminated by SIGTERM (128 + 15). | Unix only. |

Notes:

* `--strict` on `lint`, `doctor` and `budget` adds warnings to the blocking
  set. Errors always block.
* `status --check` exits `3` when the project is out of sync.
* A signal takes precedence over the command's own return code.
* A second Ctrl-C force-terminates the process.
* Under `--json`, the error envelope goes to **stdout** and the human
  diagnostic to **stderr**.

---

## 16. Safety and security model

### 16.1 Dry run

`--dry-run` / `-n` is global and honoured by every mutating command: `init`,
`add`, `update`, `remove`, `import`, `new`, `link`, `edit`, `enable`,
`disable`, `sync`, `targets add/rm`, `profile create/add/rm/delete`,
`config set/add/rm/unset`, `restore`, `backups prune`, and `doctor --fix`.

Under `--dry-run`:

* Human output lines are prefixed `[dry-run] `.
* Remote clones happen in an OS temp directory, so `~/.ars` is not written.
* No symlinks are created, no store swap happens, and no lock is taken.
* JSON output carries `"dryRun": true`.

```sh
ars add owner/repo --all --dry-run
ars init --dry-run
ars update pdf --dry-run
ars doctor --fix --dry-run
```

### 16.2 Confirmations

All prompts are `y/N` (default No) and are written to stderr:

| Prompt | Command |
|---|---|
| `Install these skills?` (remote review) | `ars add`, `ars sync --fetch` |
| `Apply updates containing executable file changes?` | `ars update` |
| `Overwrite existing store entry for "x" (a pre-restore backup will be saved)?` | `ars restore` |
| `Delete all skill backups?` | `ars backups prune --all` / `--keep 0` |
| `Move these Git-tracked skill(s) into ~/.ars?` | `ars import --move` |
| `Adopting these Git-tracked skill(s) into ~/.ars?` | `ars init --adopt` |
| `Choose [s]kip, [r]ename, [R]eplace, or [q]uit` | `ars import`, `ars init --adopt` |
| `Found N existing skill(s) in <targets> — adopt into ~/.ars now?` | `ars init` (offer, default No) |

`--yes` / `-y` skips them, and is **required** in a non-interactive terminal
for the remote-install, Git-tracked and executable-change paths.

### 16.3 Gates on irreversible operations

| Operation | Irreversible? | Gate |
|---|---|---|
| `ars add` of a remote source | no | remote review / `--yes` |
| `ars add` overwriting same-source content | yes | `--force` (old copy backed up first) |
| `ars add` where the name belongs to a different source | refused outright | use `--name <alt>` |
| `ars update` overwriting locally edited content | yes | `--force` (backs up first) |
| `ars update` introducing `0755` files | yes | confirmation / `--yes` / `--force` |
| `ars remove` | yes | `--force` if referenced; auto-backup unless `--no-backup` |
| `ars import --on-conflict replace` | yes | `--on-conflict replace` (backs up first) |
| `ars import --move`, `ars init --adopt` | yes (originals leave the project) | Git-tracked confirmation / `--yes` / `--force` |
| `ars link --force` | yes | `--force` (backs up first) |
| `ars restore` | yes | `--force` or confirmation; a pre-restore backup is taken |
| `ars backups prune --all` / `--keep 0` | yes | `--yes` / `--force` / TTY prompt |
| `ars init` over an existing `ars.json` | yes | `--force` (`--yes` is **not** enough) |
| `ars profile delete` | yes | `--force` if referenced |
| `ars sync --prune` | removes **managed** symlinks only | `--prune` / `--apply` |
| `ars targets rm` | unlinks managed symlinks; deletes the directory only if empty | — |
| `ars disable` | unlinks managed symlinks only | — |

### 16.4 Inert skill content

* **`ars` never executes skill files.** Skill trees are copied, hashed,
  diffed, linted and symlinked — never run.
* The **editor** is launched via `exec.CommandContext` with an argv list — no
  shell, no `sh -c`, no string interpolation. The command string is tokenised
  by `ars` (single quotes, double quotes with `\"`/`\\`, and outside backslash
  escapes; unclosed quotes and trailing backslashes are rejected).
* **Git is hardened.** Every `git` invocation uses
  `-c protocol.ext.allow=never`, `-c core.hooksPath=/dev/null`,
  `-c submodule.recurse=false`, and `GIT_TERMINAL_PROMPT=0` (so it never
  blocks on a credential prompt). The child environment is sanitised:
  `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`,
  `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_NAMESPACE`
  and `GIT_SUPER_PREFIX` are removed. Each invocation has a timeout
  (`ARS_GIT_TIMEOUT`, default 60 s), a 2 s wait delay, and a 16 MiB cap per
  output stream. Clones are shallow (`--depth 1 --single-branch`).
* **TLS is never disabled.** The skills.sh client enforces TLS ≥ 1.2 and
  HTTPS-only redirects (maximum 10, no credentials forwarded).

### 16.5 Path containment

* Every tree read, copy and create goes through `os.Root` plus manual
  hop-by-hop symlink traversal.
* `ars` rejects skill trees containing symlinks that escape the skill root,
  use an absolute or volume-rooted target, exceed 40 hops, or form a cycle.
  `.git` directories are skipped, but a `.git` **symlink** is still validated.
* Copied files are normalised to `0644` (or `0755` if any execute bit was
  set); special files (FIFOs, devices) are not copied.
* The store, backup and staging roots are verified with `Lstat` to be real
  directories, not symlinks.
* `ars edit` and `ars show --file` targets are relative paths validated
  against the skill root.
* Project target paths are verified component-by-component so they cannot
  traverse a symlink.
* Ignore files are read **without** following symlinks, so a committed
  symlinked `.gitignore` cannot exfiltrate external files.

### 16.6 Concurrency, atomicity and drift detection

* All library mutations are serialised by the advisory lock `~/.ars/.lock`
  (`flock` on Unix, `LockFileEx` on Windows). The wait is 5 seconds; on
  timeout you get an error naming the holder (PID, host, command) read from
  `~/.ars/.lock.meta`.
* **Stage-then-lock**: content is copied into `~/.ars/.staging/stage-*`
  (each with its own `stage-*.lock`) *before* the library lock is taken.
* **Two-step swap with rollback**: the existing store directory is moved aside
  (or backed up, or unlinked), then the staged directory is renamed into
  place. A failure in either step rolls both back.
* **Drift detection**: a pre-lock snapshot of the store and lock file is
  re-verified under the lock; a mismatch aborts the operation (exit `3`)
  instead of blindly overwriting.
* **Atomic writes**: every JSON file is written via temp file → `fsync` →
  atomic rename. Library files are `0600`; `ars.json` and ignore files
  preserve their existing mode (`0644`).
* **Schema guards** fail closed: a file with a newer `schemaVersion` is never
  overwritten, and a pre-migration backup is written before upgrading.

### 16.7 What `ars` never does

* It never executes skill content.
* It never modifies or deletes **unmanaged** files, directories or symlinks
  inside a target.
* It never writes outside the library home, the current project, and the
  project's ignore file.
* It never contacts skills.sh or a Git remote unless you explicitly ask for a
  remote operation (`add`, `update`, `find`, `sync --fetch`).
* It never disables TLS verification.
* It never blocks waiting for interactive credentials.
* It never deletes a skill that a project or profile still references without
  `--force`.
* It never writes ANSI colour escapes today — `--no-color` and `NO_COLOR` are
  accepted but the current output is plain text.

---

## 17. Troubleshooting

### Name collisions

`ars add` refuses to install over a name owned by a **different** source, even
with `--force`:

```
ars: skill "pdf" already exists from a different source (kind: local)
Hint: re-run with '--name <alt-name>' to install "pdf" under a different name
```

Use `--name` to install side by side, or `ars import --on-conflict
skip|rename|replace` for local directories. `ars import --on-conflict rename`
picks the first free `<base>-2`, `<base>-3`, …

Two selected skills that normalise to the same store name are rejected at
install time (exit `2`) with the hint
`install individually with '--skill <relpath> --name <alt>'`.

### Lock contention

```
ars: acquire library lock: timed out after 5s waiting for lock /home/you/.ars/.lock (held by pid=1234 host=myhost cmd=ars started=2026-01-01T00:00:00Z)
```

Another `ars` process is holding `~/.ars/.lock`. The wait is 5 seconds.
Inspect the holder with `cat ~/.ars/.lock.meta`; if that process is gone,
remove the stale `.lock` file. `ars` never holds the lock while your editor
runs, so a long editing session does not block other commands.

### Project drift

`ars status` reports drift explicitly:

```
Status: out of sync
  Missing symlinks: 1 (.agents/skills/pdf)
  Stale symlinks: 1 (.agents/skills/old)
  Missing from store: 1 (pdf)
  Git hygiene: stale
```

Fix it with the suggested command (`ars sync`, `ars sync --fetch`,
`ars sync --prune`, `ars doctor --fix`). `ars sync` is idempotent and safe
to run at any time.

### Missing skills

```
error: skill "pdf" is not installed in store; run 'ars add <source>'
```

If `ars.json` declares a source for the skill, `ars sync --fetch` can
reinstall it. Local, linked and authored skills have no remote source and
must be installed manually.

### Permission errors

* `~/.ars` and its private subdirectories are `0700`; library JSON files are
  `0600`. A different user on the same machine cannot read them — use a
  different `ARS_HOME` or `--home`.
* Project target directories are created with mode `0750`.
* `ars.json` and ignore files preserve their existing mode; a file you do not
  own will fail to write. Fix the ownership, or use `ars doctor --fix`, which
  only touches managed entries.

### Windows specifics

* Symlink creation requires Developer Mode or native symlink privileges.
  Without them, `ars doctor` fails with the hint `Enable Windows Developer
  Mode or run with native symlink creation privileges.`
* The `script-not-executable` lint rule is skipped entirely on Windows.
* The Windows build traps `os.Interrupt` only, so SIGTERM → `143` is a
  Unix-only behaviour.
* `.git/info/exclude` is shared across linked worktrees; `ars` warns and
  suggests `ars config --project set ignoreMode gitignore`.

### "No editor configured"

```
ars: No editor configured. Set one with 'ars config set editor <cmd>' or $EDITOR.
```

Set `editor` in the config, or export `ARS_EDITOR`, `VISUAL` or `EDITOR`.

### A remote install is refused in a script

```
ars: non-interactive terminal: remote install requires --yes
Hint: re-run: ars add owner/repo --skill pdf --yes
```

Pass `--yes` (or `--dry-run` to preview).

### An update is skipped

* `pinned` — the skill is pinned. Use `ars update <s> --ref <new>` or
  `ars update <s> --unpin`.
* `skipped-edited` — the store copy was locally modified. Review with
  `ars update <s> --diff`, then use `--force`.
* `skipped-non-git` — a local skill is only refreshed when named explicitly
  (`ars update <s>`), and linked and authored skills have no upstream at all.

### The Git-ignore block is wrong

If you hand-edited the block and broke the markers, `ars` refuses to touch
the file (`ErrCorruptIgnoreBlock`) rather than risk deleting your rules.
Repair the block by hand, or delete it and let `ars sync` rewrite it.

### A skill cannot be removed

```
error: cannot remove "pdf": still referenced by 1 project(s) and 0 profile(s)
```

Detach it first (`ars -C <project> disable pdf`, `ars disable -p <profile>`),
or pass `--force`.

### A source is rejected

| Input | Reason |
|---|---|
| `owner` | Needs `owner/repo`; prefix local directories with `./`. |
| `http://…` | Only `https://`, `ssh://`, `git@host:path` and shorthand are allowed. |
| `github.com/owner/repo` | Looks like a URL missing its scheme — use `https://github.com/owner/repo.git`. |
| `owner/repo@v1 --ref main` | Cannot combine `--ref` with an inline `@ref`. |
| a local path with `--ref`/`--subpath` | Point the path directly at the skill directory. |

### A stale registry entry

`ars projects` reports `missing` for a project whose directory or manifest
disappeared. Run `ars doctor --fix` to prune the entry.

---

## 18. Uninstall and cleanup

### 18.1 Remove the binary

* Nix: `nix profile remove ars` (add `--profile <path>` if you used a
  non-default profile).
* Go: delete `$(go env GOPATH)/bin/ars`.

### 18.2 Remove the library

The library home is self-contained. To delete everything `ars` owns:

```sh
rm -rf ~/.ars
```

Before doing that, make sure you have not lost anything unique:

```sh
ars list                 # what is installed
ars backups list         # undo points
ars path                 # where the library actually lives (may differ if ARS_HOME/--home is set)
```

To keep the store but drop the project registration:

```sh
ars doctor --fix         # prunes stale project entries
```

### 18.3 Clean up a project

```sh
ars sync --prune         # remove stale managed symlinks
ars targets rm .agents/skills   # unlink a target's managed symlinks
```

To remove the project from the registry without deleting its files, delete
`ars.json` and run `ars doctor --fix` (the registry entry becomes stale and
is pruned).

`ars` never deletes a project file you did not ask it to: unmanaged files in
a target directory are left alone, and `ars targets rm` only removes the
target directory when it is empty.

---

## 19. Development and contributing

### 19.1 Repository layout

```
.
├── cmd/ars/main.go          thin entry point: signal-aware context, cli.Run, os.Exit
├── internal/                the implementation
│   ├── cli/                 command registry, flag parsing, JSON envelopes, pickers
│   ├── library/             the central store: add, update, remove, import, link, backups
│   ├── project/             manifests, targets, symlinks, hygiene, registry, profiles
│   ├── syncer/              cross-project reconciliation and doctor fixes
│   ├── schema/              JSON documents: config, manifest, lock file, projects file
│   ├── lint/                the ten lint rules
│   ├── doctor/              the fifteen health checks
│   ├── inspect/             read-only list/show/status/projects
│   ├── budget/              token estimation and deltas
│   ├── skill/               SKILL.md parsing, scaffolding, token estimation
│   ├── gitx/                hardened Git execution and source parsing
│   ├── sourceurl/           remote URL validation
│   ├── skillssh/            skills.sh directory client
│   ├── fsx/                 filesystem primitives: atomic writes, locks, containment, hashing
│   ├── naming/              identifier validation, target path rules, fuzzy suggestions
│   ├── storelock/           the shared library lock
│   ├── completion/          static shell completion scripts
├── flake.nix                package, app, devShell, check, formatter
├── go.mod / go.sum          module definition (two dependencies)
├── .golangci.yml            golangci-lint v2 configuration
└── .agents/skills/          vendored agent skills
```

Tests live next to the code (`internal/<pkg>/*_test.go`); `cmd/ars` has no
test files.

### 19.2 Development shell

```sh
nix develop
```

Provides `go`, `gopls`, `golangci-lint`, `govulncheck`, `gotools`, `gotests`,
`gofumpt`, `delve`, `git` and `nixfmt`.

### 19.3 Build, test and lint

```sh
# Format
nix develop --command golangci-lint fmt
nix fmt flake.nix

# Lint
nix develop --command golangci-lint config verify
nix develop --command golangci-lint run ./...

# Static analysis and tests
nix develop --command go vet ./...
nix develop --command go test -race -v ./...

# Vulnerability scan
nix develop --command govulncheck ./...

# Nix formatting check
nix develop --command nixfmt --check flake.nix

# Full build + flake checks
nix build --no-link
nix flake check
nix run . -- --version
```

`nix flake check` runs `checks.<system>.build-and-test`, which is the package
build with an overridden `checkPhase` of `go test -v ./...` across **all**
packages. On a non-native host it only validates the current system; use
`nix flake check --all-systems` to cover every target (this needs emulation
for the foreign architectures).

### 19.4 Conventions

* Nix-only tooling: run everything through `nix develop --command ...`,
  `nix build`, `nix run` and `nix flake check`. Do not rely on global
  binaries, and do not `go install` global tools.
* Nix flakes only see Git-tracked files — `git add` new files before
  building.
* Prefer `nix build --no-link` so no `./result` symlink is left in the tree.
* Do not add Go dependencies or update `flake.lock` without approval. When a
  dependency is approved, run `nix develop --command go mod tidy` and refresh
  `vendorHash`; never hand-edit `go.sum` or `flake.lock`.
* Tests must be deterministic and offline: filesystem tests use
  `t.TempDir()` and `t.Setenv("ARS_HOME", …)`, Git tests use local
  repositories created in a temp directory, and no test may touch the
  developer's real `~/.ars`.
* The developer's own `~/.ars` must never be read or mutated by a test.

### 19.5 Known environment quirks

* A test in `internal/cli` asserts the default `editor` value and does not
  isolate `EDITOR`. In a shell where `EDITOR` is set, `go test ./...` fails
  for that test while the Nix `checkPhase` (a clean sandbox environment)
  passes. Workaround for local runs: `env -u EDITOR go test ./...`.
* `govulncheck ./...` reports vulnerabilities in the Go 1.27.4 standard
  library that are fixed in 1.27.5+; the pinned toolchain is `1.27.4`.
* The version string is hardcoded in two places (`internal/cli.Version` and
  `flake.nix`) and is not derived from Git tags — a release must bump both.
* There is no CI configuration in the repository; `nix flake check` is the
  only automated gate.

---

## Appendix: quick cheat sheet

```sh
# --- install / verify ---
nix run . -- --version
nix build --no-link
nix profile add .
go build -o ./ars ./cmd/ars
go install ./cmd/ars

# --- first run ---
ars init
ars add owner/repo --skill pdf
ars enable pdf
ars status

# --- inspect ---
ars list
ars show <skill>
ars status --check
ars budget
ars lint --all
ars doctor

# --- reconcile ---
ars sync
ars sync --fetch --yes
ars sync --prune
ars sync --all-projects

# --- change ---
ars update
ars update <skill> --diff
ars disable <skill>
ars remove <skill>
ars new <skill> --description "…"
ars link ~/work/<skill>

# --- profiles and targets ---
ars profile create team --from-project
ars enable -p team
ars disable -p team
ars targets list
ars targets add .claude/skills

# --- safety ---
ars <anything> --dry-run
ars <anything> --yes
```
