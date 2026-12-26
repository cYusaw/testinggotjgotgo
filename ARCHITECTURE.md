# Architecture

`ars` is a Go CLI structured around a thin command layer (`internal/cli`) over cohesive, acyclic domain packages (`internal/*`).

## Package Map

| Package | Responsibility | Internal Dependencies |
| --- | --- | --- |
| `cmd/ars` | Process entry point (`main.go`): installs signal cancellation via `cli.WithSignalContext` and exits with `cli.Run`'s exit code. | `internal/cli` |
| `internal/cli` | Argument/flag parsing, command dispatch, stdin sentinel (`-`), line-oriented interactive picker, human and `--json` envelopes, exit codes, and OS signal handling. | `budget`, `completion`, `doctor`, `fsx`, `gitx`, `inspect`, `library`, `lint`, `naming`, `project`, `schema`, `skillssh`, `syncer` |
| `internal/syncer` | Cross-domain orchestration above `library`, `project`, and `doctor`: project reconciliation (`sync`), adoption (`init --adopt`), project-aware library mutations (`add`, `link`, `edit`, `restore`, `update`, `remove`, `import --move`), and safe `doctor --fix` execution under `storelock`. | `doctor`, `fsx`, `gitx`, `library`, `naming`, `project`, `schema`, `skill`, `storelock` |
| `internal/library` | Project-blind central library operations: `add`, `update`, `remove`, `import`, `new`, `link`, `edit`, `path`, staging and orphaned-staging cleanup (`RemoveOrphanedStaging`), atomic store swaps, backups, restore, and safe script execute-bit repair (`FixScriptPermissions`). | `fsx`, `gitx`, `naming`, `schema`, `skill`, `storelock` |
| `internal/doctor` | Read-only local health diagnostics (`ars doctor`): symlink preflight, 15 check IDs, `--ignore`, `--strict`, and declarative `FixAction` plans (executed by `syncer` when `--fix` is requested). | `fsx`, `naming`, `project`, `schema` |
| `internal/inspect` | Read-only library and project inspection views (`list`, `show`, `status`, `projects`), drift summary, and 9-tier `nextAction` selection. | `budget`, `fsx`, `lint`, `naming`, `project`, `schema`, `skill` |
| `internal/completion` | Canonical command/alias/global-flag metadata, static shell completion scripts (`bash`, `zsh`, `fish`, `powershell`), and read-only dynamic `__complete` queries. | `naming`, `project`, `schema` |
| `internal/skillssh` | Read-only zero-telemetry `skills.sh` directory HTTP client with HTTPS/size caps and installed-skill matching (`ars find`). | `gitx`, `naming`, `schema` |
| `internal/project` | Project root discovery, project registry, locked config/manifest/profile/target/activation mutations, skill resolution, atomic managed symlink operations, and `.gitignore` / `.git/info/exclude` hygiene. | `fsx`, `gitx`, `naming`, `schema`, `storelock` |
| `internal/lint` | Read-only skill validation rules, Markdown link containment checking (via `goldmark`), and pairwise description overlap detection (TF-IDF cosine similarity). | `fsx`, `naming`, `schema`, `skill` |
| `internal/budget` | Read-only metadata token usage calculation, budget deltas, number formatting, and heaviest-skill ranking. | `fsx`, `schema`, `skill` |
| `internal/storelock` | Shared advisory library lock acquisition (`<homeDir>/.lock`), with a fixed wait of `fsx.DefaultLockTimeout` (5s). | `fsx`, `schema` |
| `internal/schema` | Raw-map JSON persistence preserving unknown keys, deterministic formatting, `schemaVersion` guards, non-colliding migration backups, config key mutation helpers, editor precedence, and centralized on-disk layout names/canonical path helpers. | `fsx`, `naming`, `sourceurl` |
| `internal/gitx` | Hardened `git` subprocess execution (sanitized environment, disabled hooks/ext transport/submodules, bounded output buffers, timeouts) and remote source parsing. | `fsx`, `naming`, `sourceurl` |
| `internal/sourceurl` | Pure leaf URL, shorthand, SCP, host, path, and ref validation shared by `schema` and `gitx` (zero disk/exec I/O). | `naming` |
| `internal/skill` | `SKILL.md` YAML frontmatter parsing (via `go.yaml.in/yaml/v3`), lint-clean scaffolding, and deterministic token estimation (`ceil(bytes / 4)`). | none (external: `yaml/v3`) |
| `internal/fsx` | OS-level filesystem safety primitives: atomic file replacement, canonical path helpers, `os.Root`-contained tree validation/copy/read, `SKILL.md` presence checks, SHA-256 directory hashing, unified Myers directory diffs, advisory file locks, and symlink classification. | none (stdlib only) |
| `internal/naming` | Pure identifier validation/normalization, target path canonicalization, backup timestamp layouts/parsing/sorting, rule/check ID registries, and Levenshtein suggestions. | none (stdlib only) |

External dependencies in `go.mod` are intentionally minimal: `github.com/yuin/goldmark` (Markdown AST parsing for link validation) and `go.yaml.in/yaml/v3` (YAML frontmatter parsing).

## Core Safety Invariants

- **Ownership boundaries**: Project operations only mutate symlinks managed by `ars` (pointing into the library store). Non-managed entries are reported rather than deleted.
- **No deletion through symlinks**: Removing a linked skill deletes only the symlink in `~/.ars/store/`, never the external target directory.
- **Idempotence**: Re-running project reconciliation (`ars sync`) or activation commands against an already-converged state produces no additional mutations.
- **Preview and confirmation**: Every mutating command supports `--dry-run` / `-n`. Remote installs, executable changes, destructive restores, and other risky operations require confirmation or explicit force/yes flags.
- **Inert skill content**: `ars` never executes skill files. Editors are invoked via `exec.CommandContext` without shell interpolation, and Git runs with `protocol.ext.allow=never`, `core.hooksPath=/dev/null`, `submodule.recurse=false`, `GIT_TERMINAL_PROMPT=0`, and bounded stdout/stderr buffers.
- **Path containment**: Tree reads, copies, and file validation use `os.OpenRoot` / `Lstat` and re-stat opened file descriptors where TOCTOU swaps to non-regular files could occur.

## Data Persistence & Locking

- JSON files (`config.json`, `lock.json`, `projects.json`, `ars.json`, `lock-entry.json`) are decoded through raw JSON maps using Go's `encoding/json/v2` and `encoding/json/jsontext` so unknown keys survive round-trips.
- Writes go through `internal/fsx.WriteFileAtomic` (temp file in target directory, write, temp file `fsync`, atomic rename). Existing hygiene files (`.gitignore`, `.git/info/exclude`) and `ars.json` pass `preserveMode=true` to keep their existing file permissions on update, while library JSON files use `preserveMode=false` (`0o600`).
- Concurrent library mutations are serialized with advisory locks in `~/.ars/.lock` via `internal/storelock` wrapping `internal/fsx` (`flock` on Unix, Win32 `LockFileEx` on Windows) with metadata diagnostics and a fixed 5s lock timeout (`fsx.DefaultLockTimeout`).
- Schema validation rejects unsupported `schemaVersion` values fail-closed and writes timestamped non-colliding migration backups before upgrading.

## Key Execution Flows

1. **CLI startup and dispatch**: `cmd/ars/main.go` wraps `context.Background()` with `cli.WithSignalContext`, then calls `cli.Run`. `internal/cli` parses global and command flags (with interspersed positional support), dispatches to the registered command handler, formats stdout/stderr or `--json` envelopes, and returns an explicit exit code.
2. **Remote skill install (`ars add`)**: `internal/gitx` parses and validates the source URL/shorthand (via `internal/sourceurl`), fetches into an isolated staging directory under `~/.ars/.staging/`, `internal/fsx` validates containment and hashes contents, `internal/library` presents safety review metadata, and store entries are swapped atomically with `lock.json` updated under `~/.ars/.lock`.
3. **Project reconciliation (`ars sync`)**: `internal/syncer` validates `ars.json` sources up front, computes desired active skills across enabled skills and profiles (with snapshot fallbacks), optionally fetches missing remote skills after a single combined review prompt, and delegates symlink creation/pruning and hygiene updates to `internal/project`.

## Error Handling & Concurrency Model

- Sentinel errors and typed errors (`*cli.UsageError`, `*cli.RuntimeError`, `*gitx.SourceError`, `*skill.FrontmatterError`, `*fsx.LockTimeoutError`, `*schema.UnsupportedVersionError`) flow from domain packages to `internal/cli`, which maps them to exit codes and structured `--json` error envelopes. `*cli.AbortError` and `*cli.FindingsError` return exit code `3` without emitting an error envelope.
- All CLI streams (`stdin`, `stdout`, `stderr`) are injected into `cli.Run` rather than reading `os.Stdin`/`os.Stdout`/`os.Stderr` directly, enabling parallel deterministic testing.
- Signal handling uses `context.WithCancelCause` with a buffered channel and `sync.OnceFunc` cleanup so `SIGINT` and `SIGTERM` map cleanly to exit codes `130` and `143` without leaking goroutines.
- Subprocess execution in `internal/gitx` enforces `ARS_GIT_TIMEOUT` via `context.WithTimeout`, sets `cmd.WaitDelay`, strips repository-override environment variables (`GIT_DIR`, `GIT_WORK_TREE`, etc.), and caps captured output to 16 MiB per stream.
