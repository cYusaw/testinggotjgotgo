# ars — Architecture & Domain Reference

Agent-facing map of the `ars` codebase: what the domain nouns are, how the
packages are layered, how to extend the system, and which guarantees must not
be broken.

## 1. Purpose, Scope and Precedence

| Document | Owns | Audience |
| --- | --- | --- |
| `AGENTS.md` | Universal engineering rules (scope, style, verification, security, approvals). Not project-specific. | Every agent, every repo. |
| `AGENTS.DEVELOPMENT.md` | Local toolchain and workflow: Nix-only commands, `nix develop --command …`, lint/test/vet/build invocations, dependency and lockfile rules, test isolation rules. | Agents working *in this checkout*. |
| `ARCHITECTURE.md` | High-level narrative: package map table, core safety invariants, persistence/locking summary, three key execution flows, error/concurrency model. | Human overview. |
| **`AGENTS.PROJECT.md` (this file)** | Architecture and domain depth: package-by-package responsibilities and allowed imports, the explicit dependency DAG, extension recipes with file paths, end-to-end call chains with `file:line` anchors, persistence/locking mechanics, the error model, testability conventions, an invariant checklist, naming conventions, and footguns. | Agents about to *change* this codebase. |

Precedence (from `AGENTS.md` §1): Hard Security > explicit user instruction >
nearest nested `AGENTS.md` / `AGENTS.PROJECT.md` / `AGENTS.DEVELOPMENT.md` >
`AGENTS.md` defaults. Where this file and `ARCHITECTURE.md` overlap, this file
adds detail and cites code; where they conflict, the code is the truth.

**What this document does not contain:** generic engineering rules already in
`AGENTS.md`, build/lint/test command recipes already in `AGENTS.DEVELOPMENT.md`,
and the full user-facing CLI flag matrix (the CLI surface is defined by
`internal/cli/cmd_*.go`; read those files).

**Discrepancies found while writing this file** (code wins, `ARCHITECTURE.md`
is stale on these points):

- `ARCHITECTURE.md` states `internal/storelock` handles `ARS_LOCK_TIMEOUT`.
  No such environment variable exists in the tree. The wait is the fixed
  `fsx.DefaultLockTimeout = 5 * time.Second` (`internal/fsx/lock.go:24`),
  and `storelock.Acquire` always passes it (`internal/storelock/storelock.go:19`).
- `ARCHITECTURE.md` called the `ars status` next-action logic an "8-tier"
  selection. `internal/inspect/status.go` produces **nine** non-empty
  outcomes plus an empty default. (Fixed 2026-01: `ARCHITECTURE.md` and the
  two `status.go` doc comments now say "9-tier". Treat the code as
  authoritative and describe the precedence order rather than a tier count.)
- `AGENTS.DEVELOPMENT.md` §2 lists the `internal/` packages but omits
  `sourceurl` and `storelock`, both of which exist.

## 2. What `ars` Is, and the Core Domain Nouns

`ars` is a local-first skill manager for AI coding agents. A *skill* is a
directory containing a `SKILL.md` file with YAML frontmatter (`name`,
`description`). `ars` installs skills into a single central store under
`~/.ars/store/<skill>/` and *projects* them into a project by creating
symlinks inside one or more project-relative **target** directories (default
`.agents/skills`). The store holds exactly one copy of each skill's content;
replacing the store directory is immediately visible in every project because
project entries are absolute symlinks to the store path, not to an inode.

```
~/.ars/store/<skill>/            ← content lives here (one copy)
        ▲
        │ absolute symlink
<project>/<target>/<skill>  ─────┘
```

### 2.1 Domain nouns and their exact on-disk representation

| Noun | Meaning | On-disk representation | Defined in |
| --- | --- | --- | --- |
| **skill** | A directory with `SKILL.md` + frontmatter, installable into the library. | `<home>/store/<skill>/` — a real directory, or a **symlink** to an external directory when the skill is `linked`. `SKILL.md` must sit directly in the skill directory. | `internal/skill/frontmatter.go`, `internal/library/discover.go` |
| **store** | The single content store for all installed skills. | `<home>/store/` (mode `0700`). | `internal/schema/paths.go:31` (`StoreDir`), `internal/library/paths.go` |
| **library home** | Root of all `ars`-owned global state. | `~/.ars`, overridable by `--home` then `ARS_HOME`. Mode `0700`. | `internal/cli/flags.go:116`, `internal/schema/rawjson.go:46` |
| **project** | Any directory containing an `ars.json` manifest. A project never owns skill content; it owns symlinks. | `<project-root>/ars.json`. Root discovery walks upward to the nearest ancestor with a **regular** `ars.json` (`project.FindProjectRoot`, `internal/project/root.go`). | `internal/schema/manifest.go:47` |
| **target** | A project-relative directory into which active-skill symlinks are projected. | `<project-root>/<target>/<skill>` → absolute symlink to `<canonical home>/store/<skill>`. Targets are relative, must match `^[A-Za-z0-9._/-]+$`, may not contain empty/`.`/`..` segments, may not contain a `.git` segment, may not start with `-`. | `internal/naming/naming.go:146` (`NormalizeTargetPath`) |
| **managed symlink** | A symlink inside a target whose parent directory resolves to the canonical store directory. | Absolute symlink; ownership is decided by comparing the symlink's *parent* against the store dir (never `EvalSymlinks` on the final segment, so `linked` skills stay managed). | `internal/fsx/symlink.go:121` (`ClassifyTargetEntry`), `:157` (`classifySymlinkTarget`) |
| **profile** | A named group of skills stored globally. | `config.json` → `"profiles": {"<name>": ["<skill>", …]}`. Not settable via `ars config set/add/rm/unset` (`schema.ErrProfilesConfigKey`). | `internal/schema/config.go:72`, `internal/project/profile.go` |
| **profile snapshot** | A project's frozen copy of a profile's members at attach time, so a teammate without the profile definition keeps the same skills active. | `ars.json` → `"profileSnapshots": {"<name>": ["<skill>", …]}`. Local `config.json` definition wins when both exist; the difference is reported as profile drift. | `internal/schema/manifest.go:55`, `internal/project/resolve.go:37` (`ResolveActive`) |
| **lock entry** | Per-skill install metadata. | `lock.json` → `"skills": {"<skill>": {kind, source, subpath, ref, pinned, commit, sourcePath, path, originalName, contentHash, installedAt, updatedAt}}`. | `internal/schema/lock.go:81` (`LockEntry`) |
| **manifest** | The committed per-project configuration file. | `<project-root>/ars.json` → `{schemaVersion, ignoreMode?, targets, profiles, enabled, disabled, sources, profileSnapshots}`. Written mode `0644`, `preserveMode=true` (it is committed). | `internal/schema/manifest.go:47` (`Manifest`) |
| **source entry** | Where an active skill came from, so `sync --fetch` can reinstall it. | `ars.json` → `"sources": {"<skill>": {source, subpath?, ref?}}`. On read a GitHub shorthand string (`owner/repo[/path][@ref]`) is also accepted; on save the split object form is always written. Transport allowlist: `https://`, `ssh://`, `git@host:path`, or GitHub shorthand — `http://`, `file://`, `ext::`, local paths and skills.sh URLs are rejected. | `internal/schema/manifest.go:38` (`SourceEntry`), `internal/gitx/source.go:111` (`ValidateManifestSource`) |
| **backup** | An undo point for a store entry. | `<home>/backups/skills/<skill>-<YYYYMMDDTHHMMSSZ>[-N]/` containing `lock-entry.json` (metadata) and `content/` (the tree; **absent** for `linked` skills). Retention default 5 per skill. | `internal/library/backup.go:91` (`AllocateBackupDir`), `internal/schema/lock.go:139` (`BackupEntry`) |
| **migration backup** | A pre-schema-upgrade copy of a JSON document. | `<home>/backups/migrations/<stem>-v<old>-<ts>.json`; for a project manifest an 8-hex SHA-256 prefix of the canonical project root is prepended (`<8hex>-ars-v<old>-<ts>.json`). Never touched by backup prune. | `internal/schema/rawjson.go:95` (`BackupBeforeMigration`) |
| **staging dir** | A transient, per-operation scratch directory. | `<home>/.staging/stage-<random>/` with a sibling `stage-<random>.lock`. Removed on success; leftovers are reported by `doctor` as `orphaned-staging`. | `internal/library/staging.go:35` (`NewStageDir`) |

### 2.2 Skill kinds (`lock.json` `kind`)

| Kind | Meaning | Store entry | Backed up on `remove`? |
| --- | --- | --- | --- |
| `git` | Installed from a Git remote. | directory | only when locally edited (`remove-edited`) |
| `local` | Imported/copied from a local directory; `sourcePath` recorded. | directory | yes (`remove`) |
| `linked` | Store entry is a **symlink** to an external working directory (`ars link`). | symlink | no — only the symlink is unlinked |
| `authored` | Scaffolded in place by `ars new`. | directory | yes (`remove`) |

Enum source of truth: `internal/schema/lock.go:26` (`SkillKind`,
`IsValidSkillKind`). A `linked` skill's *external* target is never modified or
deleted by `ars`.

### 2.3 On-disk layout under the library home

```
<home>/                              0700
├── config.json                      0600  global config (+ "profiles")
├── lock.json                        0600  per-skill install metadata
├── projects.json                    0600  advisory project registry
├── .lock                            0600  advisory library lock (flock / LockFileEx)
├── .lock.meta                       0600  current lock holder: pid= host= cmd= started=
├── store/                           0700
│   └── <skill>/                     skill directory, or symlink for `linked` skills
├── .staging/                        0700
│   ├── stage-<random>/              transient staging dir
│   └── stage-<random>.lock          0600 sibling advisory lock for that staging dir
└── backups/                         0700
    ├── skills/
    │   └── <skill>-<ts>[-N]/        0700
    │       ├── lock-entry.json      0600 backup metadata
    │       └── content/             backed-up skill tree (omitted for `linked`)
    └── migrations/
        └── <stem>-v<old>-<ts>.json  0600 pre-migration backups
```

Canonical name constants (single source of truth): `internal/schema/paths.go:16-28`
— `StoreDirName`, `StagingDirName`, `BackupsDirName`, `SkillsDirName`,
`LockFilename`, `ConfigFilename`, `ProjectsFilename`, `ManifestFilename`,
`LibraryLockName`, `LockEntryFilename`, `BackupContentDir`. Path helpers:
`StoreDir`, `SkillStorePath`, `LockFilePath`, `ConfigFilePath`,
`ProjectsFilePath`, `LibraryLockPath`, `StagingRootDir`, `SkillBackupsDir`
(`internal/schema/paths.go:31-70`), mirrored in `internal/library/paths.go:28-64`.

Project side:

| Path | Contents |
| --- | --- |
| `<project>/ars.json` | The manifest (see §2.1). |
| `<project>/<target>/<skill>` | Absolute symlink → `<canonical home>/store/<skill>`. |
| `<repo>/.git/info/exclude` **or** `<project>/.gitignore` | ars-owned delimited block; which file is governed by `ignoreMode`. |

## 3. Package Map and Dependency DAG

17 packages under `internal/` plus `cmd/ars`. Every package is listed below
with its responsibility, its exported surface, its **allowed** internal
dependencies (production imports only), and its layer.

### 3.1 Layer definitions

| Layer | Packages | May import |
| --- | --- | --- |
| **L0 — pure primitives** (no I/O beyond the stated primitive) | `naming`, `fsx`, `skill` | nothing internal |
| **L1 — leaf adapters** | `sourceurl`, `schema`, `gitx`, `storelock` | L0 + L1 peers |
| **L2 — domain packages** | `budget`, `lint`, `skillssh`, `project`, `library`, `doctor`, `inspect`, `completion` | L0/L1 |
| **L3 — cross-domain orchestration** | `syncer` | L0–L2 |
| **L4 — presentation** | `cli` | L0–L3 |
| **L5 — entry point** | `cmd/ars` | `cli` only |

### 3.2 Package table

| Package | Responsibility | Key exported surface | Allowed internal deps | Layer |
| --- | --- | --- | --- | --- |
| `cmd/ars` | Process entry point: installs signal cancellation, calls `cli.Run`, exits with its code. `cmd/ars/main.go:15`. | — | `cli` | L5 |
| `internal/cli` | Flag parsing (interspersed, `--` terminator, no bundling), command dispatch, human + `--json` output, exit-code mapping, interactive picker, stdin `-` sentinel, signal handling. | `Run` (`root.go:89`), `ParseFlags`/`GlobalFlagDefs`/`ResolveGlobalOptions` (`flags.go`), `UsageError`/`RuntimeError`/`AbortError`/`FindingsError` (`errors.go`), `MutatingEnvelope`/`ErrorEnvelope`/`WriteJSON` (`json.go`), `RunPicker` (`picker.go`), `ReadSkillNamesFromStdin` (`stdin.go`), `WithSignalContext` (`signal_unix.go:32`, `signal_windows.go:31`), `Version` (`root.go:27`). | `budget`, `completion`, `doctor`, `fsx`, `gitx`, `inspect`, `library`, `lint`, `naming`, `project`, `schema`, `skillssh`, `syncer` | L4 |
| `internal/syncer` | Cross-domain orchestration above `library`, `project`, `doctor`: project reconciliation (`sync`), adoption (`init --adopt`), project-aware library mutations (`add`, `link`, `edit`, `restore`, `update`, `remove`, `import --move`), and `doctor --fix` execution under `storelock`. | `Sync` (`sync.go:135`), `InitWithAdopt` (`adopt.go:71`), `ApplyDoctorFixes` (`doctor_fix.go:24`), `Add`/`Link`/`Edit`/`Restore`/`Update`/`Remove`/`Import` (`library_impact.go`, `remove.go:23`, `import.go:21`). | `doctor`, `fsx`, `gitx`, `library`, `naming`, `project`, `schema`, `skill`, `storelock` | L3 |
| `internal/library` | **Project-blind** central-library operations: `add`, `update`, `remove`, `import`, `new`, `link`, `edit`, `path`, staging and orphaned-staging cleanup, atomic store swaps, backups, restore, script execute-bit repair. Knows nothing about projects or targets. | `Add` (`add.go:141`), `Update` (`update.go`), `Remove` (`remove.go`), `Import`/`PrepareImport`/`CommitImportLocked` (`import.go`), `New`/`Link` (`author.go`), `Edit`/`ResolveEditor`/`SplitEditorCommand` (`editor.go`), `Restore` (`restore.go:67`), `SwapStoreEntry` (`swap.go:65`), `CaptureStoreSnapshot`/`VerifyStoreSnapshot`/`RemoveOrphanedStaging` (`staging.go`), `DiscoverSkills` (`discover.go`), `FixScriptPermissions` (`fix_scripts.go`), `ListBackups`/`PruneBackups`/`SelectBackup` (`backup.go`), plus the typed errors in `errors.go`. | `fsx`, `gitx`, `naming`, `schema`, `skill`, `storelock` | L2 |
| `internal/project` | Project root discovery, project registry, locked config/manifest/profile/target/activation mutations, active-set resolution, atomic managed-symlink operations, Git-ignore hygiene. | `FindProjectRoot`/`CanonicalRoot` (`root.go`), `Init` (`init.go`), `Enable`/`Disable`/`PreflightEnable`/`PreflightDisable` (`activate.go:200`/`:270`), `RunActivateMutationLocked`/`RunProfileMutationLocked`/`RunTargetsMutationLocked`/`MutateConfig`/`MutateProjectIgnoreMode` (`config_ops.go`), `RefreshGitHygiene`/`IsGitHygieneStale` (`hygiene.go:67`/`:134`), `LinkSkillsToTargets`/`UnlinkSkillsFromTargets`/`CreateTargetSymlink`/`RepairManagedSymlink`/`UnlinkManagedSymlink` (`symlinks.go`), `ResolveActive`/`ResolveIgnoreMode`/`SyncManifestSources` (`resolve.go`), `RegisterProject`/`AllProjects`/`ReferencingProjects`/`PruneStaleProjects` (`registry.go`), `ListTargets`/`AddTargets`/`RemoveTargets` (`targets.go`), `CreateProfile`/`AddProfileSkills`/`RemoveProfileSkills`/`DeleteProfile`/`ListProfiles`/`ShowProfile` (`profile.go`), `ErrNotInProject`/`ErrManifestExists`/`ErrCorruptIgnoreBlock`. | `fsx`, `gitx`, `naming`, `schema`, `storelock` | L2 |
| `internal/doctor` | **Read-only** local health diagnostics: symlink preflight, 15 check IDs, `--ignore` validation, and declarative `FixAction` plans (executed by `syncer`, never here). | `Run` (`doctor.go:146`), `Options`, `Result`/`CheckFinding`/`Severity`, `ValidateIgnoreFilters` (`doctor.go:129`), `FixAction`/`FixKind`/`Result.MarkFixed` (`fix.go`), `UnknownCheckError`. | `fsx`, `naming`, `project`, `schema` | L2 |
| `internal/inspect` | **Read-only** library and project inspection views (`list`, `show`, `status`, `projects`), drift summary, next-action selection. | `List` (`list.go`), `Show` (`show.go`), `Status` (`status.go`), `Projects` (`projects.go`), `DiscoverLibrarySkills`/`DiscoverAllLibrarySkills`, `LibrarySummary`, `ReadSkillFile`. | `budget`, `fsx`, `lint`, `naming`, `project`, `schema`, `skill` | L2 |
| `internal/completion` | Canonical command/alias/global-flag metadata, static shell completion scripts (`bash`, `zsh`, `fish`, `powershell`), read-only dynamic `__complete` queries. | `CanonicalCommands`, `CanonicalGlobalFlags`, `AllShells`, `Script`, `CompleteTopic`, `UnsupportedShellError`. | `naming`, `project`, `schema` | L2 |
| `internal/skillssh` | Read-only zero-telemetry `skills.sh` directory HTTP client with HTTPS/size caps, plus installed-skill matching for `ars find`. | `NewClient`, `Client.Search`, `ValidateBaseURL`, `ParseTimeout`, `ConfigError`, `SearchError`. | `gitx`, `naming`, `schema` | L2 |
| `internal/lint` | Read-only skill validation (10 rules), Markdown link containment via `goldmark`, pairwise description overlap detection (TF-IDF cosine). | `Run` (`lint.go:170`), `Options`, `Result`/`Finding`/`Severity`, `ValidateRuleFilters` (`lint.go:140`), `MarkFixed`, `UnknownRuleError`, `ErrRuleFilterConflict`. | `fsx`, `naming`, `schema`, `skill` | L2 |
| `internal/budget` | Read-only metadata token usage calculation, budget deltas, number formatting, heaviest-skill ranking. | `Calculate` (`budget.go`), `Options`, `Result`/`SkillUsage`, `ResolveMaxMetadataTokens`, `HeaviestSkills`, `CalculateDelta`/`FormatDelta` (`delta.go`), `FormatCommaInt`, `DefaultBarWidth`. | `fsx`, `schema`, `skill` | L2 |
| `internal/storelock` | Shared advisory library lock acquisition (`<homeDir>/.lock`). | `Acquire(ctx, homeDir, cmd) (*fsx.Lock, error)`. | `fsx`, `schema` | L1 |
| `internal/schema` | Raw-map JSON persistence preserving unknown keys, deterministic formatting, `schemaVersion` guards, non-colliding migration backups, config key mutation helpers, editor precedence, centralized on-disk layout names/canonical path helpers. | `CurrentSchemaVersion` (`rawjson.go:33`), `ErrCorruptJSON`/`ErrUnsupportedSchemaVersion`/`UnsupportedVersionError`, `BackupBeforeMigration` (`rawjson.go:95`), `Config`/`LoadConfig`/`SaveConfig` (`config.go`), `AllConfigKeys`/`SetConfigKey`/`AddConfigKey`/`RemoveConfigKey`/`UnsetConfigKey`/`ResolveConfigValue`/`ResolveEditor`/`EnvOverrides`/`ParseArrayInput` (`config_ops.go`), `Manifest`/`LoadManifest`/`SaveManifest` (`manifest.go`), `LockFile`/`LockEntry`/`BackupEntry`/`LoadLockFile`/`SaveLockFile` (`lock.go`), `ProjectsFile` (`projects.go`), path constants/helpers (`paths.go`). | `fsx`, `naming`, `sourceurl` | L1 |
| `internal/gitx` | Hardened `git` subprocess execution (sanitized env, disabled hooks/ext transport/submodules, bounded output buffers, timeouts) and remote source parsing. | `ParseSource` (`source.go:69`), `ValidateManifestSource` (`source.go:111`), `CanonicalRepoURL`, `ValidateRef`, `Fetch`/`DefaultBranch`/`RepoRoot`/`ExcludeInfo`/`TrackedPaths` (`runner.go`), `SourceError`, `ErrInvalidTimeout`/`ErrGitUnavailable`/`ErrGitFailed` (`errors.go`). | `fsx`, `naming`, `sourceurl` | L1 |
| `internal/sourceurl` | Pure leaf URL/shorthand/SCP/host/path/ref validation shared by `schema` and `gitx` (zero disk/exec I/O). | `ValidateRemoteURL`, `ValidateSCPURL`, `ValidateRef`, `SplitShorthandRef`, `ValidateSubpath`, `ValidateGitHubSegment`, `HasExplicitScheme`, `ErrInvalid`. | `naming` | L1 |
| `internal/skill` | `SKILL.md` YAML frontmatter parsing (`go.yaml.in/yaml/v3`), lint-clean scaffolding, deterministic token estimation (`ceil(bytes / 4)`). | `ParseSkillMD`/`ParsedSkill`/`FrontmatterError`/`ErrInvalidFrontmatter` (`frontmatter.go`), `RenderScaffold` (`scaffold.go`), `EstimateTokens`/`EstimateMetadataTokens`/`EstimateBodyTokens`/`EstimateReferencesTokens` (`tokens.go`). | — (external: `yaml/v3`) | L0 |
| `internal/fsx` | OS-level filesystem safety primitives: atomic file replacement, canonical path helpers, `os.Root`-contained tree validation/copy/read, `SKILL.md` presence checks, SHA-256 directory hashing, unified directory diffs, advisory file locks, symlink classification. | `WriteFileAtomic` (`atomic.go:48`), `ValidateSkillTree`/`CopyDirContained`/`ReadFileContained`/`OpenOrCreateContained` (`contain.go`), `HashSkillDir`/`IsNoiseEntry` (`hash.go`), `DiffDirs` (`diff.go`), `AcquireLock`/`TryLock`/`TryLockExisting`/`LockTimeoutError`/`LockMeta` (`lock.go:244`), `ClassifyTargetEntry`/`UnlinkOnly`/`CheckSymlinkCapability` (`symlink.go`), `CanonicalPath`/`CanonicalParentPath`. | — (stdlib only) | L0 |
| `internal/naming` | Pure identifier validation/normalization, target path canonicalization, backup timestamp layout/parsing/sorting, **rule/check ID registries**, Levenshtein suggestions. | `ValidateSkillName`/`ValidateProfileName`/`NormalizeSkillName`/`NormalizeTargetPath`/`ValidateSkillsShSegment` (`naming.go`), `AllLintRuleIDs`/`IsValidLintRuleID`/`AllDoctorCheckIDs`/`IsValidDoctorCheckID` (`ids.go`), `ParseBackupTimestamp`/`CompareBackupDirs`/`IsSkillsShHost`, `Suggest` (`suggest.go`). | — (stdlib only) | L0 |

### 3.3 The DAG, explicitly

Arrows point from importer to imported. Every edge below is a **real
production import** (verified by scanning non-test files).

```
cmd/ars
  └── cli
        ├── budget ─────────► skill, fsx
        │      └─────────────► schema
        │                          ├───────► fsx
        │                          ├───────► naming
        │                          └───────► sourceurl ──► naming
        ├── completion ──────► project, naming, schema
        ├── doctor ──────────► project, fsx, naming, schema
        ├── inspect ─────────► project, budget, lint, skill, fsx, naming, schema
        ├── lint ────────────► skill, fsx, naming, schema
        ├── skillssh ────────► gitx, naming, schema
        ├── library ─────────► storelock, skill, gitx, naming, schema, fsx
        ├── project ─────────► storelock, gitx, naming, schema, fsx
        ├── syncer ──────────► library, project, doctor, storelock, skill, gitx, naming, schema, fsx
        └── gitx, fsx, naming, schema   (leaf use)
```

Rules that follow from the graph:

- **Forbidden:** `library → project`, `library → syncer`, `library → doctor`
  (production). `library` is project-blind; project-aware behaviour belongs in
  `syncer`.
- **Forbidden:** `project → library`, `project → syncer`, `project → doctor`.
- **Forbidden:** `doctor → syncer` and `doctor → storelock`. `doctor` only
  *plans* fixes; `syncer` executes them.
- **Forbidden:** `inspect → library`, `inspect → syncer`, `lint → library`.
  Read-only packages never depend on mutating packages.
- **Forbidden:** `schema → gitx`, `gitx → schema`. They meet only at
  `sourceurl`.
- **Forbidden:** any edge from L0/L1 upward (no `fsx → schema`, no
  `naming → skill`, …).
- **Forbidden:** `cli →` anything that does not exist in the table above; `cli`
  is the only package allowed to know about every other package.
- **Forbidden:** `syncer → cli` and `cli` ↔ `syncer` cycles — `syncer` never
  formats output.

Cycle avoidance in tests: a test file that must import a *higher* layer
(typically `syncer`) uses the **external test package** name to break the
cycle — `internal/library/author_test.go`, `internal/library/import_test.go`
and `internal/doctor/doctor_test.go` declare `package library_test` /
`package doctor_test`. External test packages are also used by `cli`, `fsx`,
`gitx`, `inspect`, `naming` and `syncer` tests; the remaining packages use
internal test files (same package name).

## 4. Layering Rules

### 4.1 What may call what

| Caller | May call | Must not |
| --- | --- | --- |
| `cmd/ars` | `cli.Run`, `cli.WithSignalContext` | anything else |
| `cli` | any L0–L3 package's exported API | touch `os.Stdin/Stdout/Stderr` directly (streams are injected); read env vars outside `cli.ResolveGlobalOptions`, `cli.GlobalOptions.ColorEnabled`, `schema.EnvOverrides`, and the `skillssh` base-URL/timeout lookups in `internal/cli/cmd_find.go:79-80` |
| `syncer` | `library`, `project`, `doctor`, `storelock`, `gitx`, `schema`, `fsx`, `naming`, `skill` | call `cli`; duplicate `library`'s store logic; mutate project state from `library` |
| `library` | `fsx`, `gitx`, `naming`, `schema`, `skill`, `storelock` | import `project` or `syncer`; know what a target is |
| `project` | `fsx`, `gitx`, `naming`, `schema`, `storelock` | import `library` or `syncer`; mutate store contents |
| `doctor` | `fsx`, `naming`, `project`, `schema` | write to disk, take the library lock, or import `storelock`/`syncer` |
| `inspect` | L0/L1 + `project` | write to disk, take the library lock, import `library` |
| `lint`, `budget` | L0/L1 only | write to disk, take the library lock, import `library` or `project` |
| `schema` | `fsx`, `naming`, `sourceurl` | import `gitx`, `library`, or `project` |
| `fsx`, `naming` | stdlib only | import any other internal package |
| `skill` | stdlib + external `go.yaml.in/yaml/v3` | import any other internal package |

### 4.2 Where cross-domain orchestration belongs

**`internal/syncer` is the only package allowed to combine a library mutation
with a project-state mutation.** Concrete examples:

| Concern | Lives in | Not in |
| --- | --- | --- |
| Installing a skill *and* enabling it in the enclosing project | `syncer.Add` (`internal/syncer/library_impact.go:21`) | `library` |
| Removing a skill that projects still reference (reference guard + detach hints) | `syncer.Remove` (`internal/syncer/remove.go:23`) | `library` |
| Importing *and* moving a directory inside a project target (replacing it with a managed symlink) | `syncer.Import` (`internal/syncer/import.go:21`) | `library` |
| Reconciling targets, hygiene and `projects.json` | `syncer.Sync` (`internal/syncer/sync.go:135`) | `project` |
| Applying the fixes `doctor` planned | `syncer.ApplyDoctorFixes` (`internal/syncer/doctor_fix.go:24`) | `doctor` |
| Adopting pre-existing unmanaged skills into the store | `syncer.InitWithAdopt` (`internal/syncer/adopt.go:71`) | `project`, `library` |

The CLI layer sometimes needs the same bridge; `internal/cli/enable_helpers.go`
exists precisely so `internal/library` does not have to import
`internal/project`: the CLI calls `library.Add`/`New`/`Link` and then
`project.Enable` itself.

### 4.3 Anti-patterns this codebase deliberately avoids

| Anti-pattern | How `ars` avoids it |
| --- | --- |
| Circular imports | The DAG in §3.3 has no cycles; cross-layer needs are resolved by `syncer` (L3) or by the CLI (L4). Test-only cycles are broken by switching to an external test package. |
| Shared mutable state | No package-level mutable variables. Configurable behaviour is passed as an explicit `Options` struct with function fields (`Now func() time.Time`, `FetchFunc`, `BeforeLockHook`, `CheckSymlink`, `SelectCandidates`, `ReviewRemote`, `ConflictResolverFunc`). The registries that exist are immutable and exposed via copy-returning accessors: `naming.allLintRuleIDs`, `naming.allDoctorCheckIDs`, `schema.allConfigKeys`, `schema.trackedEnvVars` (all returned via `slices.Clone`/copies). Other unexported package vars (`cli.configSubcommands`, `cli.targetsSubcommands`, `cli.profileSubcommands`, `lint.markdownParser`, `project.gitignoreSegmentEscaper`) are immutable too. `cli.Version` is the one mutable package var, overwritten at link time via `-ldflags`. |
| One implementation hidden behind a single-implementation interface | Domain packages expose concrete structs and plain functions (`project.LinkSkillsToTargets`, `library.SwapStoreEntry`). The only interface-shaped seams are function-typed options fields used for test injection. |
| Project-blind vs project-aware confusion | `library` never imports `project`. Anything needing both goes through `syncer`. `internal/library` operations take a `HomeDir`; `internal/project` operations take a `ProjectRoot` **and** a `HomeDir`. |
| Writing JSON by hand and losing unknown keys | All persistence flows through `internal/schema`'s raw-map path (`map[string]jsontext.Value`) so unknown top-level and nested keys survive round-trips. |
| Executing untrusted content | Skill trees are copied, hashed, diffed, linted and symlinked — never executed. Editors run via `exec.CommandContext` with a shell-free tokenized argv; Git runs with hooks, ext transport and submodules disabled. |
| A global mutable singleton "current project" | The project root is resolved explicitly per invocation (`project.FindProjectRoot`) and threaded through `Options`. |
| Speculative knobs | Every config key, lint rule, doctor check ID and environment variable is registered in exactly one place (§11.4). |

## 5. Key Extension Recipes

### 5.1 Add a CLI command

1. Create `internal/cli/cmd_<name>.go` with a `// File cmd_<name>.go …` header
   comment (see `internal/cli/cmd_add.go:1`).
2. Declare the command name and flag-name constants:
   ```go
   const cmdFooName = "foo"
   const flagBar    = "bar"
   ```
   Flag-name constants are shared across command files (e.g. `flagAll` lives in
   `cmd_lint.go:23`, `flagName`/`flagEnable` in `cmd_author.go:30-31`,
   `flagForce` in `cmd_init.go:28`).
3. Write `fooCommandSpec() commandSpec` returning the spec:
   `name`, `aliases`, `summary`, `usage`, `flags []FlagDef`, `run func(ctx, *runEnv, *ParsedFlags) error`.
   `usage` is the verbatim usage line shown by `ars help foo`.
4. Register it in `defaultRegistry()` — `internal/cli/root.go:142`. The map key
   is the canonical name; aliases live in `spec.aliases` and are matched by
   `lookupCommand` (`root.go:646`). Hidden commands set `hidden: true`.
5. Implement `runFoo`. Rules:
   - Resolve the home directory with `resolveHomeDir(env.global)`
     (`internal/cli/cmd_config.go`).
   - Resolve the working directory with `resolveWorkDir(env.global)` and the
     project root with `findProjectRootForCLI(env.global)` /
     `optionalProjectRoot(env.global, …)` (`internal/cli/project_helpers.go:23`,
     `:63`; `optionalProjectRoot` lives in `internal/cli/cmd_author.go:735`).
   - Never read `os.Stdin/Stdout/Stderr`; use `env.stdin`, `env.stdout`,
     `env.stderr`.
   - Return `*UsageError` for invalid invocation, `*RuntimeError` for I/O
     failures, `*FindingsError` for "completed but with findings",
     `*AbortError` for a user abort. `handleCommandError` (`root.go:466`) maps
     them to exit codes.
   - Human output goes to `env.stdout`; diagnostics and `warning:` lines go to
     `env.stderr`. Under `--json` write the payload to stdout via
     `cli.WriteJSON(env.stdout, payload, env.stdoutIsTTY)`.
6. If the command mutates, support `--dry-run`: skip writes, skip the library
   lock, and prefix human lines with `[dry-run] ` (constant `dryRunPrefix`,
   `internal/cli/project_helpers.go:19`).
7. Update `internal/completion/scripts.go` — it is **hand-maintained** and has
   three places to touch: the `canonicalCommands` list (command name + aliases),
   the per-shell `cmd_flags` case tables (bash `:284`, zsh `:464`, fish, and
   PowerShell `:849`), and the value-flag lists (`:225`, `:412`, `:576`, `:786`).
   `internal/completion/completion_test.go` does **not** cross-check the list
   against the CLI registry, so a missing entry is silent.
8. Add tests: `internal/cli/cmd_<name>_test.go` using `runTestCLI`/
   `runCLIForTest` (§9).

### 5.2 Add a config key

`config.json` keys are global; `ars.json` keys are project-scoped. Global keys:

1. `internal/schema/config_ops.go`:
   - Add a `Key…` constant in the "Supported config keys" block (`:31-40`).
   - Add a `Default…` constant in the "Built-in default values" block (`:20-28`).
   - Append the dotted CLI key to `allConfigKeys` (`:96-105`) — keep it sorted by
     JSON key string, because `ResolveAllConfigValues` output order follows it.
   - Add a `case` to `resolveKnownConfigValue` (`:192`) returning the effective
     value plus its `ConfigValueSource`.
   - Add validation in `ValidateConfigValue` (`:390`) / `ValidateArrayValues` (`:400`).
   - If the key is an array, add it to `IsArrayConfigKey` (`:130`).
2. `internal/schema/config.go`:
   - Add the field to the `Config` struct (`:65-76`) — use a **pointer** for
     scalar overrides so "unset" is distinguishable from "explicitly set to the
     default".
   - Add a decode case in `decodeConfigField` (`:119`) and an encode case in
     the corresponding encode function; unknown keys must still land in
     `cfg.extra`.
   - If the key lives inside a nested object (e.g. `lint`, `tokenBudget`), add
     the field to `LintConfig`/`TokenBudgetConfig` and update that type's
     `IsEmpty()` so the parent object is not pruned while unknown keys remain.
3. If the key is environment-overridable, extend `schema.ResolveEditor`-style
   resolution and add the variable to `trackedEnvVars` (`:109-116`) so
   `ars config list` reports it.
4. `internal/cli/cmd_config.go` — nothing structural is required; the key
   namespace is driven by `schema.AllConfigKeys()`. Update the hint text that
   enumerates array keys if the new key is an array.

Project-scoped keys (`ars.json`):

1. `internal/schema/manifest.go`: add the field to `Manifest` (`:47-58`), a
   decode case in `decodeManifestField` (`:123`), and an encode case in the
   manifest encoder (`encodeManifestMap`, `:551`). Unknown keys must land in `m.extra`.
2. `internal/cli/cmd_config_project.go` — the project-scoped surface
   (`list|get|set|unset|path`, currently only `ignoreMode`) lives here.
3. `internal/project/resolve.go` — if the key participates in active-set
   resolution or ignore-mode resolution, extend `ResolveActive` /
   `ResolveIgnoreMode`.

### 5.3 Add a lint rule

1. `internal/naming/ids.go` — append the rule ID to `allLintRuleIDs` (`:9-21`).
   This is the single source of truth; `AllLintRuleIDs`/`IsValidLintRuleID`
   are derived from it.
2. `internal/lint/lint.go` — add a matching constant in the "Rule ID constants"
   block (`:19-30`).
3. `internal/lint/rules.go` (or `links.go`/`overlap.go`) — implement the check
   and return `lint.Finding` values. Findings are sorted deterministically by
   `(skill, file, line, rule, message)` (`lint.go:344-355`).
4. `internal/lint/lint.go` — wire the rule into `lintSingleSkill` /
   `collectSkillFindings` and into `resolveThresholds` so `--rule`/`--ignore`
   and `config.json` `lint.ignoreRules` can suppress it. When `--rule` is
   supplied the config ignore list is *not* applied (`lint.go:281-295`).
5. If the rule has a threshold, add a `lint.*` config key (§5.2) and read it in
   `resolveThresholds`.
6. `internal/cli/cmd_lint.go` — nothing structural; unknown IDs are already
   rejected with Levenshtein suggestions via `lint.ValidateRuleFilters`.

### 5.4 Add a doctor check

1. `internal/naming/ids.go` — append the check ID to `allDoctorCheckIDs`
   (`:24-41`).
2. `internal/doctor/doctor.go` — add a matching constant in the "Stable doctor
   check IDs" block (`:22-38`).
3. Implement the check in `internal/doctor/checks_library.go` (library scope)
   or `internal/doctor/checks_project.go` (project scope). Library checks run
   first, then project checks (`doctor.go:159-170`).
4. If the check is auto-fixable, add a `FixKind` constant in
   `internal/doctor/fix.go` (`:11-18`) and append a `FixAction` to
   `res.Fixes` with a `FindingIndex` into `res.Checks` **after** sorting.
5. Implement the executor in `internal/syncer/doctor_fix.go:112`
   (`applySingleDoctorFix`) — the executor must live in `syncer`, not
   `doctor`, so that the lock is taken in exactly one place.
6. Findings are sorted by `(severity rank, check ID, message)`
   (`doctor.go:311-330`), so `FindingIndex` must be computed **after** sorting.
7. `internal/cli/cmd_doctor.go` — no structural change; unknown IDs are already
   rejected via `doctor.ValidateIgnoreFilters`.

### 5.5 Add a new schema file or bump the schema version

**New JSON document type:**

1. `internal/schema/paths.go` — add the filename constant and a path helper.
2. `internal/schema/<name>.go` — mirror `lock.go` / `projects.go`:
   - A typed struct with an unexported `extra map[string]jsontext.Value` for
     unknown keys.
   - `Load…` built on `loadOptionalJSONDocument` (`rawjson.go:205`) for
     optional library files, or on `decodeJSONObject` + `checkSchemaVersion`
     for mandatory files (a missing `ars.json` is an error wrapping
     `os.ErrNotExist`).
   - `Save…` built on `saveLibraryJSONDocument` (`rawjson.go:231`) for library
     files (mode `0600`, `preserveMode=false`), or on `SaveManifest`-style
     logic for committed project files (mode `0644`, `preserveMode=true`).
3. Register the file in `internal/project/registry.go` / `internal/doctor`
   only if the new document participates in project state.

**Bump `schemaVersion`:**

1. `internal/schema/rawjson.go:33` — increment `CurrentSchemaVersion`.
2. Reading a document with a **newer** version already fails closed
   (`checkSchemaVersion` → `*UnsupportedVersionError`, `rawjson.go:450`);
   reading an **older** version is allowed and is rewritten on save.
3. `saveLibraryJSONDocument` (`rawjson.go:231`) already writes a pre-migration
   backup when the on-disk version is lower
   (`migrationSourceVersion`, `internal/schema/rawjson.go:533`), via
   `BackupBeforeMigration` (`rawjson.go:95`).
4. If the new version changes the *shape*, add a migration step in the
   decoder that upgrades the old shape in memory; never rewrite a file in
   place without a backup.
5. Migration backups for project manifests are prefixed with an 8-hex
   SHA-256 prefix of the canonical project root so two projects never collide.

### 5.6 Add an environment variable

1. Read it where it belongs, with a **bounded, positive** value:
   - `ARS_GIT_TIMEOUT` → `internal/gitx/runner.go` `GitTimeout()`; parsed with
     `time.ParseDuration`, default 60s, `ErrInvalidTimeout` on a non-positive
     value.
   - `ARS_HTTP_TIMEOUT` → `internal/skillssh/client.go` `ParseTimeout`;
     default 15s.
   - `ARS_SKILLS_SH_URL` → `internal/skillssh/client.go` `ValidateBaseURL`;
     default `https://skills.sh`, HTTPS-only except loopback.
   - `ARS_EDITOR` → `internal/schema/config_ops.go` `ResolveEditor` — highest
     precedence for the `editor` key.
   - `ARS_HOME` → `internal/cli/flags.go:116` (`cmp.Or(parsed.Strings["home"], os.Getenv("ARS_HOME"))`).
2. To make it visible in `ars config list`, add it to `trackedEnvVars`
   (`internal/schema/config_ops.go:109-116`). `schema.EnvOverrides` reports
   only **non-empty** values for that fixed list.
3. If the variable is a Git repository override, add it to the strip list in
   `internal/gitx/runner.go` (`sanitizedGitEnv`) so it cannot redirect the
   subprocess.
4. `NO_COLOR` / `TERM` are read in `cli.GlobalOptions.ColorEnabled`
   (`internal/cli/flags.go:134`); note that no command currently emits ANSI
   escapes, so `ColorEnabled` currently has no callers.

## 6. Core Execution Flows

### 6.1 CLI dispatch

```
cmd/ars/main.go:15  main()
  └─ cli.WithSignalContext(context.Background())     internal/cli/signal_unix.go:32
  └─ cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
       internal/cli/root.go:89
       ├─ signalExitCode(ctx)                       (pre-dispatch signal check)
       ├─ runWithOptions → build runEnv{stdin,stdout,stderr,stdinIsTTY,stdoutIsTTY,registry}
       │    └─ defaultRegistry()                     internal/cli/root.go:142
       ├─ dispatch(ctx, env, args)                  internal/cli/root.go:188
       │    ├─ extractCommandName(args)             internal/cli/root.go:369
       │    │    (first non-flag token; skips the value of a value-taking global flag)
       │    ├─ lookupCommand(registry, name)        internal/cli/root.go:646
       │    ├─ defs := append(GlobalFlagDefs(), spec.flags...)
       │    ├─ ParseFlags(rest, defs)               internal/cli/flags.go:160
       │    ├─ ResolveGlobalOptions(parsed)         internal/cli/flags.go:94
       │    ├─ global.Help → dispatchCommandHelp    internal/cli/root.go:277
       │    ├─ global.Version → writeVersionOutput   (command not run)
       │    └─ spec.run(ctx, env, parsed)           (per-command handler)
       ├─ signalExitCode(ctx)                       (post-dispatch signal check)
       └─ handleCommandError(ctx, env, err, jsonMode)   internal/cli/root.go:466
```

Exit-code mapping (`internal/cli/errors.go:9-21`, applied in `root.go:466`):

| Error | Exit | Envelope? |
| --- | --- | --- |
| `nil` | 0 `ExitOK` | — |
| `ErrEmptyStdinSelection` | 0 | no |
| `*AbortError` | 3 `ExitFindings` | no |
| `*FindingsError` | 3 | no |
| `*reportedExitError` | its own code | already written |
| `*UsageError` | 2 `ExitUsage` | yes (`--json`) |
| `*RuntimeError` | 1 `ExitRuntime` | yes (`--json`) |
| any other error | 1 | yes (`--json`) |
| SIGINT / SIGTERM cause on ctx | 130 / 143 | no (checked first) |

### 6.2 Remote install (`ars add`)

```
internal/cli/cmd_add.go:84   runAdd
  └─ syncer.Add(ctx, library.AddOptions{...})        internal/syncer/library_impact.go:21
       └─ library.Add(ctx, opts)                     internal/library/add.go:141
            ├─ preflightAdd                          internal/library/add.go:188
            │    ├─ gitx.ParseSource(raw, flagRef, flagSubpath, cwd)   internal/gitx/source.go:69
            │    │    └─ sourceurl.ValidateRemoteURL / ValidateSCPURL / SplitShorthandRef
            │    └─ schema.LoadLockFile(LockFilePath(home))
            ├─ prepareAddSource → prepareGitAddSource  internal/library/add.go:300
            │    └─ gitx.Fetch(ctx, repoURL, ref, destDir)  internal/gitx/runner.go
            │         (clone --depth 1 --single-branch; hardened env; bounded output)
            ├─ library.DiscoverSkills(root, info, lf)  internal/library/discover.go
            ├─ chooseAddCandidates / buildAddPlans     internal/library/add.go:436 / :476
            ├─ runRemoteReviewIfNeeded                internal/library/add.go:681
            │    (TTY prompt; non-TTY → RemoteReviewRequiredError → exit 2)
            ├─ buildAddDryRun                         internal/library/add.go:721
            └─ executeAdd                             internal/library/add.go:742
                 ├─ stageAllAddPlans → stageSkillCopy  internal/library/add.go:803 / :827
                 │    └─ fsx.CopyDirContained + fsx.HashSkillDir  (into <home>/.staging/stage-*)
                 ├─ storelock.Acquire(ctx, home, "add")   internal/storelock/storelock.go:19
                 │    └─ fsx.AcquireLock(ctx, schema.LibraryLockPath(home), cmd, fsx.DefaultLockTimeout)
                 ├─ schema.LoadLockFile (reload under lock)
                 ├─ library.VerifyStoreSnapshot(...) per plan  internal/library/staging.go:192
                 │    (drift → LockDriftError → exit 3)
                 └─ commitAddPlan per plan            internal/library/add.go:859
                      ├─ library.SwapStoreEntry        internal/library/swap.go:65
                      │    ├─ vacateExistingStore      (move aside / backup / unlink symlink)
                      │    ├─ installNewStore          (rename staged dir into place)
                      │    └─ rollbackVacated          (on any failure)
                      └─ schema.SaveLockFile
```

`--enable` is applied by the **CLI** afterwards, not inside `library`:
`internal/cli/enable_helpers.go:27` (`applyAddEnableForCLI`) calls
`project.Enable`. This is the concrete instance of the
project-blind/project-aware separation.

### 6.3 Project reconciliation (`ars sync`)

```
internal/cli/cmd_sync.go          runSync
  └─ syncer.Sync(ctx, syncer.SyncOptions{...})      internal/syncer/sync.go:135
       ├─ loadSyncDefaults                          internal/syncer/sync.go:204
       │    └─ schema.LoadConfig + schema.LoadLockFile
       ├─ loadSyncTargets                            internal/syncer/sync.go:246
       │    (project root(s); for --all-projects: reads projects.json via schema.LoadProjectsFile,
       │     skipping registered projects whose manifest cannot be loaded)
       ├─ preflightSyncFetches                       internal/syncer/sync.go:317
       │    ├─ collectDesiredFetches                 internal/syncer/sync.go:364
       │    │    └─ validateAndParseManifestSource   internal/syncer/sync.go:464
       │    │         └─ gitx.ValidateManifestSource (transport allowlist, ref, no "..")
       │    └─ (one combined remote review for the whole batch)
       ├─ fetchAndStageSkills → gitx.Fetch + fsx.CopyDirContained
       └─ commitSync                                 internal/syncer/sync.go:854
            └─ reconcileAllSyncProjects / reconcileSyncProject   internal/syncer/sync.go:913 / :1048
                 ├─ project.ResolveActive(manifest, cfg)          internal/project/resolve.go:37
                 │    (active = (∪ profiles) ∪ enabled \ disabled; local profile wins over snapshot)
                 ├─ project.LinkSkillsToTargets(...)              internal/project/symlinks.go:110
                 ├─ classifyMissingSyncSkills                    internal/syncer/sync.go:1251
                 ├─ handleSyncStaleSymlinks (only with --prune)   internal/syncer/sync.go:1319
                 ├─ project.RefreshGitHygiene(...)                internal/project/hygiene.go:67
                 └─ project.RegisterProject(home, root, now)      internal/project/registry.go
```

Idempotence: a second `ars sync` on a converged project produces no actions
and no writes.

### 6.4 Enable / disable and profiles

```
internal/cli/cmd_activate.go      runEnable / runDisable
  ├─ project.ValidateActivateArgs(skills, profiles)   internal/project/activate.go:129
  ├─ project.PreflightEnable / PreflightDisable       internal/project/activate.go:147 / :173
  └─ project.RunActivateMutationLocked(...)            internal/project/config_ops.go:231
       └─ withLibraryLock(ctx, home, cmdName, dryRun)  internal/project/config_ops.go:24
            └─ project.Enable / project.Disable        internal/project/activate.go:200 / :270
                 ├─ loadActivateState                   internal/project/activate.go:395
                 │    (manifest + config + lock file)
                 ├─ partitionEnableProfiles / partitionDisableProfiles
                 ├─ applyEnableMutations / applyDisableMutations   (manifest in memory)
                 ├─ ResolveActive (before/after)
                 ├─ project.SyncManifestSources(manifest, active, lockFile)
                 │    (rewrites ars.json "sources" for the new active set)
                 ├─ project.UpdateProfileSnapshots(manifest, cfg)   (attach/detach snapshots)
                 ├─ preflightActivateMutation           (manifest writable, symlink probe, containment)
                 ├─ project.LinkSkillsToTargets (enable)
                 │    or project.UnlinkSkillsFromTargets (disable, managed symlinks only)
                 │       internal/project/symlinks.go:744
                 └─ finalizeActivateMutation            (SaveManifest + hygiene + registry)
```

Profile semantics worth knowing before changing this area:

- Attaching a profile (`enable -p <p>`) records a **snapshot** of its members
  in `ars.json.profileSnapshots`.
- If the profile exists locally, the local definition **wins**; the difference
  is reported as drift (`project.ProfileDrift`).
- If the profile exists **only** as a snapshot, the snapshot is used — this is
  what lets a teammate without the profile keep the same skills active.
- `disable <skill>` for a profile-supplied skill adds a **persisting mute**
  (`ars.json.disabled`) rather than editing the profile.
- `enable <skill>` removes the skill from `disabled` (un-mutes).

### 6.5 Restore

```
internal/cli/cmd_backups.go       runRestore
  └─ syncer.Restore(ctx, library.RestoreOptions{...})   internal/syncer/library_impact.go:105
       └─ library.Restore(ctx, opts)                     internal/library/restore.go:67
            ├─ library.SelectBackup(home, skill, selector)   (latest | full ts | unambiguous prefix)
            ├─ buildRestoreDiff (--diff: read-only, no lock, no writes)
            ├─ buildRestoreDryRun
            └─ executeRestore                            internal/library/restore.go:322
                 ├─ stageRestoreContent (staged OUTSIDE the lock)  internal/library/restore.go:376
                 ├─ storelock.Acquire
                 ├─ verifySelectedBackupUnderLock / verifyBackupMetaUnderLock / verifyBackupContentUnderLock
                 │    (concurrent prune/replacement → drift → exit 3)
                 ├─ pre-restore backup of the current store copy (reason "pre-restore")
                 ├─ library.SwapStoreEntry
                 └─ schema.SaveLockFile
```

`--diff` never takes the lock and never writes.

### 6.6 `doctor --fix`

```
internal/cli/cmd_doctor.go:35     runDoctor
  ├─ doctor.ValidateIgnoreFilters(ignore)        internal/doctor/doctor.go:129
  ├─ doctor.Run(ctx, doctor.Options{...})         internal/doctor/doctor.go:146
  │    ├─ preflightSymlinkCapability              (probe symlink in project root / home)
  │    ├─ runLibraryChecks                        internal/doctor/checks_library.go
  │    ├─ runProjectChecks                        internal/doctor/checks_project.go
  │    └─ buildResult(dryRun, findings)           (deterministic sort; FixActions planned)
  ├─ if --fix: syncer.ApplyDoctorFixes(ctx, home, projectRoot, &res)
  │                                          internal/syncer/doctor_fix.go:24
  │    ├─ dryRun → previewDoctorFixLogs (write nothing)
  │    ├─ storelock.Acquire(ctx, home, "doctor --fix")
  │    └─ applyDoctorFixesLocked                internal/syncer/doctor_fix.go:60
  │         ├─ applySingleDoctorFix per action  internal/syncer/doctor_fix.go:112
  │         │     FixUnlinkManaged          → project.UnlinkManagedSymlink
  │         │     FixCreateTargetSymlink    → project.CreateTargetSymlink
  │         │     FixRepairManagedSymlink   → project.RepairManagedSymlink
  │         │     FixRefreshGitHygiene      → project.RefreshGitHygiene
  │         │     FixRemoveOrphanedStaging  → library.RemoveOrphanedStaging
  │         └─ applyStaleProjectDoctorFixes    internal/syncer/doctor_fix.go:178
  │               FixRemoveStaleProject     → project.PruneStaleProjects
  │               (batched after the per-action fixes, not by applySingleDoctorFix)
  └─ if res.HasBlockingFindings(strict) → &FindingsError{}   (exit 3)
```

`internal/doctor` itself never writes; the only filesystem side effect of a
plain `ars doctor` is the temporary symlink probe
(`internal/fsx/symlink.go:76`).

## 7. Data Persistence and Locking

### 7.1 The raw-map write path

All five JSON documents (`config.json`, `lock.json`, `projects.json`,
`ars.json`, `lock-entry.json`) are decoded into
`map[string]jsontext.Value` via `encoding/json/v2` +
`encoding/json/jsontext`:

1. `loadOptionalJSONDocument(path, label)` (`internal/schema/rawjson.go:205`)
   — returns `(nil, CurrentSchemaVersion, false, nil)` for a missing optional
   file without creating anything.
2. `decodeJSONObject` (`:266`) — requires a non-empty top-level JSON object;
   clones each raw value so retained unknown keys do not pin the whole file
   buffer.
3. `checkSchemaVersion` (`:450`) — the top-level integer `schemaVersion` is
   **required**. Missing / `null` / non-integer / negative → `ErrCorruptJSON`;
   greater than `CurrentSchemaVersion` → `*UnsupportedVersionError`.
4. Typed overlay: known keys are decoded into structs; unknown top-level and
   unknown nested keys are stored in the struct's unexported `extra` map.
5. `encodeJSONObject` (`:297`) — recursively canonicalizes nested raw values
   and marshals with `json.Deterministic(true)` +
   `jsontext.WithIndent("  ")`, then appends `'\n'`.
6. `guardWriteVersion` (`:484`) — before any write: refuses a negative or
   unsupported in-memory version, `Lstat`s the target and **refuses a symlink
   or non-regular file**, re-reads and re-validates the on-disk version
   (fail-closed).
7. `migrationSourceVersion` (`internal/schema/rawjson.go:533`) + `BackupBeforeMigration` (`:95`) — when
   the on-disk version is lower, a timestamped, non-colliding backup is written
   first. Migration backups are published with `os.Link` (atomic, fails with
   `ErrExist`) so concurrent migrations cannot clobber each other.
8. `fsx.WriteFileAtomic` (below) performs the write.

**Rule:** never hand-edit a JSON document with `encoding/json` marshalling of a
typed struct alone — that is exactly how unknown keys get dropped. Always go
through the raw-map path.

### 7.2 Atomic write path

`fsx.WriteFileAtomic(path, data, perm, preserveMode)`
(`internal/fsx/atomic.go:48`):

1. Reject an empty path, a trailing separator, or an existing directory.
2. `existingFilePerm` — `Lstat` the target; when `preserveMode` is true and the
   target is a **regular** file, remember its permission bits. Symlink mode
   bits are never preserved and the link is replaced by rename.
3. `resolveAtomicPerm` — `perm == 0` means `0644` when `preserveMode` is true,
   `0600` otherwise.
4. `openAtomicTemp` — same-directory temp file:
   - existing-mode updates and restricted modes use `os.CreateTemp` (0600
     first, then `Chmod`), so there is no over-permissive window;
   - shared modes (0644) use `O_CREATE|O_EXCL|O_WRONLY` with a random suffix
     so the process umask applies naturally and there is no symlink race.
5. Write → `f.Sync()` (fsync of the **temp file**; the parent directory is
   *not* fsynced) → `os.Rename(tmpPath, path)`.
6. On failure the temp file is chmod'ed and removed.

### 7.3 Permission model

| Path | Mode | `preserveMode` | Source |
| --- | --- | --- | --- |
| `<home>` and private subdirs | `0700` | — | `internal/schema/rawjson.go:46`, `internal/library/paths.go` |
| `config.json`, `lock.json`, `projects.json`, `lock-entry.json`, migration backups | `0600` | `false` | `internal/schema/rawjson.go:50` |
| `ars.json` | `0644` (umask) | `true` | `internal/schema/rawjson.go:54` |
| `.gitignore`, `.git/info/exclude` | `0644` (umask) | `true` | `internal/project/hygiene.go:311-330` |
| `.lock`, `.lock.meta` | `0600` | — | `internal/fsx/lock.go:32-33` |
| `backups/skills/<skill>-<ts>/` | `0700` | — | `internal/library/backup.go` |
| `.staging/`, `stage-*` | `0700` | — | `internal/library/paths.go`, `internal/library/staging.go:35` |
| project target dirs | `0750` | — | `internal/project/symlinks.go` |

### 7.4 Advisory lock

- Path: `<home>/.lock` (`schema.LibraryLockPath`, `internal/schema/paths.go:56`).
- Acquisition: `storelock.Acquire(ctx, homeDir, cmd)` →
  `fsx.AcquireLock(ctx, path, cmd, fsx.DefaultLockTimeout)`
  (`internal/fsx/lock.go:244`). `flock` on Unix
  (`internal/fsx/lock_unix.go`), `LockFileEx` on Windows
  (`internal/fsx/lock_windows.go`).
- Timeout: **fixed 5 s** (`fsx.DefaultLockTimeout`, `internal/fsx/lock.go:24`).
  There is no `ARS_LOCK_TIMEOUT` knob.
- Holder metadata: `.lock.meta` is written atomically on successful
  acquisition and removed **before** the OS lock is released. Format is a
  single line `pid=<pid> host=<host> cmd=<cmd> started=<RFC3339>`; all four
  fields are required for parsing, unknown `key=val` pairs are ignored, and
  control characters/whitespace/`=` are sanitized to `_`.
- Timeout produces `*fsx.LockTimeoutError` carrying the holder metadata and
  local PID liveness.

**Lock discipline (this is the invariant most easily broken):**

| Rule | Where |
| --- | --- |
| Stage content **before** taking the lock; swap **under** the lock. | `library.Add` → `stageAllAddPlans` then `storelock.Acquire` (`internal/library/add.go:742-757`). |
| Never hold the library lock while running an interactive editor. | `library.Edit` re-acquires the lock afterwards and reports `ConcurrentEditError` if the skill changed meanwhile. |
| Re-verify a pre-lock snapshot under the lock; report drift instead of overwriting. | `library.VerifyStoreSnapshot` (`internal/library/staging.go:192`) → `LockDriftError` (exit 3). |
| `--dry-run` skips the lock entirely. | `project.withLibraryLock` (`internal/project/config_ops.go:24`), `library` dry-run paths. |
| All mutating commands share the same lock file. | `storelock.Acquire` is the only entry point. |

### 7.5 Git hygiene blocks

`project.RefreshGitHygiene` (`internal/project/hygiene.go:67`) manages a
delimited, ars-owned block and never touches surrounding user lines:

```
# >>> ars managed (root: <relRoot>) >>>
/<relRoot?>/<target>/<skill>
...
# <<< ars managed (root: <relRoot>) <<<
```

- `ignoreMode=exclude` (default) → `<repo>/.git/info/exclude`; skipped when the
  project is not inside a Git repo.
- `ignoreMode=gitignore` → `<project-root>/.gitignore`; written even outside a
  Git repo.
- `ignoreMode=none` → neither file is written; ars only removes its own block.
- An **unclosed** block is refused (`project.ErrCorruptIgnoreBlock`) so user
  rules are never swallowed.
- Symlinked ignore files are refused (`fsx.ErrPathEscape`).
- Original line endings (`\n` vs `\r\n`) are preserved byte-for-byte.

## 8. Error Model

### 8.1 Three error kinds

| Kind | Definition | Examples |
| --- | --- | --- |
| **Sentinel** | A package-level `errors.New` value used with `errors.Is`. | `schema.ErrCorruptJSON`, `schema.ErrUnsupportedSchemaVersion`, `schema.ErrUnknownConfigKey`, `schema.ErrProfilesConfigKey`, `schema.ErrNonArrayConfigKey`, `schema.ErrInvalidConfigVal`, `schema.ErrLastDefaultTarget`, `schema.ErrInvalidSource`, `project.ErrNotInProject`, `project.ErrManifestExists`, `project.ErrCorruptIgnoreBlock`, `library.ErrLockDrift`, `skill.ErrInvalidFrontmatter`, `gitx.ErrInvalidSource`, `gitx.ErrInvalidTimeout`, `gitx.ErrGitUnavailable`, `gitx.ErrGitFailed`, `fsx.ErrPathEscape`, `fsx.ErrSymlinkCycle`, `fsx.ErrInvalidPath`, `fsx.ErrNotRegularFile`, `fsx.ErrLockTimeout`, `fsx.ErrLockBusy`, `fsx.ErrSymlinkUnsupported`, `fsx.ErrNotSymlink`, `sourceurl.ErrInvalid`, `lint.ErrRuleFilterConflict` |
| **Typed** | A struct with an `Error()` method and usually an `Unwrap()`, carrying structured fields. | `cli.UsageError`, `cli.RuntimeError`, `cli.AbortError`, `cli.FindingsError`, `cli.reportedExitError`, `gitx.SourceError`, `skill.FrontmatterError`, `fsx.LockTimeoutError`, `schema.UnsupportedVersionError`, `schema.UnknownLintRuleError`, `library.AddCollisionError`, `library.LockDriftError`, `library.RemoteReviewRequiredError`, `library.SkillNotFoundError`, `library.NoSkillsFoundError`, `library.DuplicateStoreNameError`, `project.AllUnknownActivateError`, `project.UnknownProfileError`, `project.InvalidTargetError`, `doctor.UnknownCheckError`, `lint.UnknownRuleError`, `inspect.UnknownSkillError`, `skillssh.ConfigError`, `skillssh.SearchError` |
| **CLI-boundary** | `*cli.UsageError` (exit 2), `*cli.RuntimeError` (exit 1), `*cli.AbortError` (exit 3, no envelope), `*cli.FindingsError` (exit 3, no envelope). | Defined in `internal/cli/errors.go`. |

Naming conventions enforced by the `errname` linter: sentinels are `ErrXxx`,
error types are `XxxError`.

### 8.2 Where the mapping lives

Two layers:

1. **Domain → CLI** — per-command mapping functions in `internal/cli`:
   `mapProjectError` (`internal/cli/project_helpers.go:89`),
   `mapDoctorError` (`internal/cli/cmd_doctor.go:112`),
   `handleAddError` (`internal/cli/cmd_add.go:561`), and siblings.
   Domain errors are classified with `errors.AsType[*T]` (Go 1.26+ `errors`
   generic API, used throughout the repo).
2. **CLI → exit code** — a single function, `handleCommandError`
   (`internal/cli/root.go:466`). It checks, in order:
   `signalExitCode` → `ErrEmptyStdinSelection` → `*AbortError` →
   `*FindingsError` → `*reportedExitError` → `*UsageError` → `*RuntimeError` →
   default (any other error → exit 1).

Exit codes are constants in `internal/cli/errors.go:9-21`:
`ExitOK=0`, `ExitRuntime=1`, `ExitUsage=2`, `ExitFindings=3`, `ExitSIGINT=130`,
`ExitSIGTERM=143`.

### 8.3 How to add a new error kind correctly

1. **Decide the layer.** If the error means "the user invoked this wrongly"
   (bad flag, bad arity, unknown key, refusing a non-interactive operation) it
   is a `*cli.UsageError` → exit 2. If it means "the environment failed"
   (I/O, git, network, corrupt file) it is a `*cli.RuntimeError` → exit 1. If
   it means "the operation completed but there are findings" it is
   `*cli.FindingsError` → exit 3 with no envelope.
2. **Define the error in the owning domain package**, not in `cli`. Use a
   typed struct when the caller needs structured fields (a suggestion list, a
   skill name, a path); use a sentinel when callers only need `errors.Is`.
3. **Implement `Error() string`** with a stable, user-facing message, and
   `Unwrap()` when the error wraps a sentinel or a cause. Exported error types
   need doc comments ending in a period (`godot`).
4. **Map it in the CLI layer** in the relevant `map…Error` function, converting
   it to `*cli.UsageError` or `*cli.RuntimeError`. Do not add a new exit code —
   the exit-code set is fixed.
5. **Do not** return a raw domain error from a command handler and expect a
   specific exit code: the default branch of `handleCommandError` maps any
   unmapped error to exit 1. If a domain error must produce exit 2 or 3, add
   an explicit mapping.
6. **Verify** the mapping through the CLI entry point (exit code + stderr
   text), not by calling the domain function directly.

## 9. Testability Conventions

### 9.1 Stream injection

`cli.Run(ctx, args, stdin, stdout, stderr)` injects all three streams;
`internal/cli` never touches `os.Stdin/Stdout/Stderr`. TTY detection is
overridable via `runOptions.stdinIsTTY` / `stdoutIsTTY`; when the override is
nil, `resolveTTY` (`internal/cli/root.go:123`) falls back to
`os.ModeCharDevice` detection on an `*os.File`.

| Test helper | File | Behaviour |
| --- | --- | --- |
| `runTestCLI(t, args, stdinText)` | `internal/cli/cmd_lint_test.go:60` | `runWithOptions` with `stdinIsTTY=false`, `stdoutIsTTY=false`. |
| `runTestCLITTY(t, args, stdinText)` | `internal/cli/cmd_backups_test.go:67` | `stdinIsTTY=true`, `stdoutIsTTY=false`. |
| `runCLIForTest(t, args, stdinText, isTTY)` | `internal/cli/cmd_add_test.go:110` | Caller-controlled TTY flag. |
| `runCLIWithTTY(t, args, stdin, isTTY)` | `internal/cli/cmd_activate_test.go:80` | Caller-controlled TTY flag. |
| `runCLIInspect(t, args, stdin, stdinTTY, stdoutTTY)` | `internal/cli/cmd_inspect_test.go:47` | Independent stdin/stdout TTY control. |
| `runCLITestCases(t, tests)` | `internal/cli/root_test.go:37` | Table-driven dispatcher. |

### 9.2 Subprocess E2E harness

`internal/cli/e2e_helpers_test.go` builds the real binary once in `TestMain`
and runs it with a fully sanitized environment:

| Helper | Purpose |
| --- | --- |
| `newE2EEnv(tb)` | Isolated `HOME` + `ARS_HOME` + workspace under `tb.TempDir()`. |
| `sanitizedProcessEnv(defaults, extra)` | Strips `ARS_*`, `HOME`, `XDG_CONFIG_HOME`, `NO_COLOR`, `VISUAL`, `EDITOR`, and every `GIT_*` repository-override variable (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`, `GIT_CONFIG*`, …). |
| `e2eEnv.baseEnv(extra)` / `runBin` / `mustBin` | Run the built binary with an isolated env and assert the exit code. |
| `runE2EGit(t, dir, args...)` | Runs `git` with sanitized env and an isolated author identity. |
| `e2eEnv.createBareRepoWithFiles` | Builds a **local bare repo + working checkout** under `t.TempDir()`. |
| `e2eEnv.gitRedirectEnv` | Writes a temporary `gitconfig` mapping a remote URL to a local bare repo via `insteadOf` — this is how remote installs are tested **offline**. |
| `e2eEnv.createProjectGitRepo` | Creates a throwaway Git project. |
| `snapshotDirTree(root)` | Captures mode/size/mtime/symlink-target for every entry — used to assert that `--dry-run` mutates **nothing**. |
| `assertSymlinkTarget` / `assertPathNotExist` / `assertNoANSI` | Symlink and output assertions. |

`internal/cli/e2e_helpers_test.go:TestMain` also unsets the host `ARS_EDITOR`
so an ambient editor cannot change config resolution in parallel tests.

### 9.3 Package-level test helpers

| Location | Helpers |
| --- | --- |
| `internal/project/testhelpers_test.go` | `mustMkdirAll`, `mustWriteFile`, `mustReadFile`, `mustSymlink`, `mustReadlink`, `createTestStoreSkill`, `runGitForTest`, `initGitRepoForTest`. |
| `internal/fsx/helpers_test.go` | Shared fsx fixture helpers. |
| `internal/cli/cmd_*_test.go` | Per-command fixture writers (e.g. `writeCLISkill`, `writeAddTestSkill`). |

### 9.4 Isolation and parallelism rules

The normative rules are in `AGENTS.DEVELOPMENT.md` §5. What is
repo-specific and easy to get wrong:

- Always use `t.TempDir()` for filesystem fixtures and `t.Setenv("ARS_HOME", …)`
  when the code path reads the environment. **Never** touch the developer's
  real `~/.ars/`.
- `t.Setenv` cannot be combined with `t.Parallel()`. The `paralleltest`
  linter enforces `t.Parallel()` on unit tests and subtests; tests that need
  `t.Setenv` (or an ambient env var) must carry an explicit
  `//nolint:paralleltest // <reason>` comment.
- Git tests must use local bare/working repositories inside `t.TempDir()`.
  Never hit the network in unit or integration tests.
- Env-dependent tests must isolate the variable they depend on. A known gap:
  `internal/cli/cmd_config_test.go` (`TestConfigCLIHardenedBehaviors`) isolates
  `ARS_HOME` but not `EDITOR`, so an ambient `EDITOR` makes it fail outside the
  Nix sandbox. Prefer `t.Setenv("EDITOR", "")` in any test that asserts on
  editor resolution.
- Tests that need a higher-layer import use the external test package name
  (`package library_test`, `package doctor_test`) to avoid an import cycle.

## 10. Invariants That Must Not Be Broken

Treat this list as a checklist; any change that violates one needs an
explicit, reviewed decision.

### 10.1 Safety invariants

- [ ] **Managed-symlink ownership.** Project operations only create, repair,
      or unlink symlinks whose parent resolves to the canonical store
      directory. Everything else is reported, never touched.
      (`internal/fsx/symlink.go:121`)
- [ ] **No deletion through symlinks.** Removing a linked skill unlinks only
      the store symlink (`fsx.UnlinkOnly`); the external target directory is
      never modified or deleted. `library.Remove` operates on the store entry
      and the `lock.json` entry only.
- [ ] **Idempotence of reconciliation.** Re-running `ars sync`, `ars enable`,
      `ars disable`, or `ars targets add` against a converged state produces
      no additional mutations.
- [ ] **Dry-run previews.** Every mutating command honours `--dry-run`/`-n`:
      no writes, no library lock, no confirmation prompts, human lines
      prefixed `[dry-run] `, JSON envelope carries `"dryRun": true`. Remote
      fetches happen in an OS temp dir so `<home>` is untouched.
- [ ] **Inert skill content.** `ars` never executes skill files. Editors are
      launched with `exec.CommandContext` over a shell-free tokenized argv
      (`library.SplitEditorCommand`); Git runs with
      `-c protocol.ext.allow=never -c core.hooksPath=/dev/null
      -c submodule.recurse=false`, `GIT_TERMINAL_PROMPT=0`, a sanitized
      environment, `WaitDelay`, bounded output buffers, and a per-invocation
      timeout. TLS verification is never disabled.
- [ ] **Path containment.** Tree reads, copies, and file validation use
      `os.Root` plus `Lstat`/re-stat. `fsx.ValidateSkillTree` rejects escaping
      symlinks, absolute/volume-rooted targets, >40-hop chains, and cycles.
      Project target paths are validated component-by-component so a symlinked
      component cannot escape the project root. Ignore files are read without
      following symlinks.
- [ ] **Reference guards.** A skill still referenced by a registered project
      or a profile cannot be removed without `--force`; a profile still
      attached by a registered project cannot be deleted without `--force`.
      The reference set is re-checked **under the lock** to close the TOCTOU
      window.
- [ ] **Confirmation gates.** Remote installs, executable (`0755`) file
      changes, destructive restores, `backups prune --all`, Git-tracked
      moves/adoptions, and overwriting an existing `ars.json` require an
      explicit confirmation or `--yes`/`--force`. `ars init` over an existing
      manifest requires `--force` — `--yes` is **not** sufficient.
- [ ] **Fail-closed schema reads.** A JSON document with a
      `schemaVersion` newer than `CurrentSchemaVersion` is never overwritten.
      A non-regular file or symlink at a JSON path is refused.
- [ ] **Unknown-key preservation.** Every JSON round-trip preserves unknown
      top-level and nested keys. Never replace the raw-map path with plain
      struct marshalling.
- [ ] **Backup before destruction.** Content is backed up before it is
      replaced or deleted, except where the content is re-fetchable (unedited
      git skills) or is only a symlink (linked skills).
- [ ] **Drift, not overwrite.** A pre-lock snapshot is re-verified under the
      lock; a mismatch produces a drift finding (exit 3), never a silent
      overwrite.

### 10.2 Non-negotiable implementation invariants

- [ ] Every JSON write goes through `fsx.WriteFileAtomic` — no direct
      `os.WriteFile` on a persisted document.
- [ ] Every library mutation takes the lock via `storelock.Acquire`, and
      `--dry-run` skips it.
- [ ] Content is staged before the lock is taken; the swap happens under the
      lock.
- [ ] No package imports a higher layer than its own (§3.3).
- [ ] `internal/doctor`, `internal/inspect`, `internal/lint`, and
      `internal/budget` never write to disk and never take the library lock.
- [ ] Every command handler returns `*UsageError` / `*RuntimeError` /
      `*FindingsError` / `*AbortError` — never a raw domain error that would
      silently become exit 1.
- [ ] Every registered ID (lint rule, doctor check, config key, environment
      variable, skill kind, backup reason, ignore mode) lives in exactly one
      registry and is validated against it.

## 11. Naming and Vocabulary Conventions

### 11.1 Packages and files

- Package names are single lowercase words: `naming`, `fsx`, `schema`,
  `library`, `project`, `syncer`, `doctor`, `lint`, `budget`, `inspect`,
  `completion`, `skillssh`, `sourceurl`, `storelock`, `gitx`, `skill`, `cli`.
- Every `internal/` package has exactly one file carrying the
  `// Package <name> …` doc comment:
  `internal/naming/naming.go`, `internal/fsx/atomic.go`,
  `internal/schema/rawjson.go`, `internal/skill/frontmatter.go`,
  `internal/sourceurl/sourceurl.go`, `internal/storelock/storelock.go`,
  `internal/gitx/errors.go`, `internal/library/paths.go`,
  `internal/project/root.go`, `internal/doctor/doctor.go`,
  `internal/lint/lint.go`, `internal/budget/budget.go`,
  `internal/inspect/helpers.go`, `internal/completion/dynamic.go`,
  `internal/skillssh/client.go`, `internal/cli/root.go`,
  `internal/syncer/adopt.go`. `cmd/ars` carries a `// Command ars …` package
  comment in `cmd/ars/main.go` instead.
- Most **other** files start with a header comment: either the one-line
  `// File <name>.go <imperative summary>.` form — e.g.
  `// File cmd_add.go implements the "ars add" command for installing skills from…`
  — or a short prose block describing the file's responsibility (e.g.
  `internal/fsx/contain.go`, `internal/schema/config.go`). A few files have no
  header at all (e.g. `internal/project/config_ops.go`,
  `internal/gitx/runner.go`, `internal/completion/scripts.go`).
  (`godot` requires the period.)
- File naming is `snake_case`; the CLI package uses the `cmd_<command>.go`
  prefix for command handlers (`cmd_add.go`, `cmd_activate.go`,
  `cmd_backups.go`, `cmd_author.go`, `cmd_config.go`,
  `cmd_config_project.go`, `cmd_doctor.go`, `cmd_find.go`,
  `cmd_import.go`, `cmd_init.go`, `cmd_inspect.go`, `cmd_lint.go`,
  `cmd_profile.go`, `cmd_remove.go`, `cmd_sync.go`, `cmd_targets.go`,
  `cmd_update.go`, `cmd_budget.go`, `cmd_completion.go`).
- Go file names are `snake_case`; exported identifiers are Go-idiomatic
  `CamelCase` (no underscores in Go identifiers).

### 11.2 Identifiers and errors

- Sentinel errors: `ErrXxx` (`errname` linter). Examples: `ErrCorruptJSON`,
  `ErrNotInProject`, `ErrPathEscape`, `ErrLockDrift`.
- Error types: `XxxError` with an `Error() string` method and, where the cause
  matters, an `Unwrap() error`. Examples: `UnsupportedVersionError`,
  `LockTimeoutError`, `AddCollisionError`, `UnknownProfileError`.
- Options structs are `XxxOptions`; results are `XxxResult`; findings are
  `XxxFinding`; actions are `XxxAction`.
- Boolean fields and predicates read naturally: `DryRun`, `Pinned`,
  `HasBlockingFindings`, `HasFindings`, `IsValidXxx`.
- CLI-only unexported constants are prefixed by role: `cmd<Name>Name` for
  command names (`cmdAddName`), `flag<Name>` for flag names (`flagSkill`),
  `test*` for test constants.
- Package-level registries are unexported slices/maps plus an exported
  accessor that returns a defensive copy (`slices.Clone`).

### 11.3 Comment style

- Doc comments on exported symbols: start with the symbol name, explain the
  contract, units, side effects, and failure modes; end with a period.
  Omit tags that merely restate the name or type.
- Inline comments explain **why** (ordering invariants, library quirks,
  tradeoffs) and clarify opaque logic (regexes, bitwise math, concurrency
  boundaries). They never narrate obvious syntax.
- File headers describe the file's responsibility in one line.
- The generic comment rules (doc comments vs inline comments, no changelogs, no
  commented-out code) live in `AGENTS.md` §3; `godot` additionally enforces a
  trailing period on exported-symbol comments.

### 11.4 The ID registries (single source of truth each)

| Registry | Location | Contents |
| --- | --- | --- |
| Lint rule IDs (10) | `internal/naming/ids.go:9-21` (mirrored as constants in `internal/lint/lint.go:19-30`) | `missing-from-store`, `missing-skill-md`, `invalid-frontmatter`, `missing-field`, `name-mismatch`, `description-length`, `broken-link`, `script-not-executable`, `overlapping-trigger`, `body-too-long` |
| Doctor check IDs (15) | `internal/naming/ids.go:24-41` (mirrored as constants in `internal/doctor/doctor.go:22-38`) | `dangling-managed-symlink`, `broken-linked-skill`, `missing-store-skill`, `missing-target-symlink`, `mispointed-managed-symlink`, `stale-managed-symlink`, `unmanaged-symlink`, `git-hygiene-stale`, `lock-store-mismatch`, `corrupt-registered-manifest`, `orphaned-staging`, `profile-snapshot-drift`, `locally-edited-git-skill`, `unmanaged-target-dir`, `stale-project-entry` |
| Global config keys (8) | `internal/schema/config_ops.go:96-105` | `defaultTargets`, `editor`, `ignoreMode`, `lint.ignoreRules`, `lint.maxBodyLines`, `lint.maxDescriptionChars`, `lint.overlapThreshold`, `tokenBudget.maxMetadataTokens` |
| Tracked env vars (6) | `internal/schema/config_ops.go:109-116` | `ARS_HOME`, `ARS_GIT_TIMEOUT`, `ARS_EDITOR`, `ARS_SKILLS_SH_URL`, `ARS_HTTP_TIMEOUT`, `NO_COLOR` |
| Skill kinds (4) | `internal/schema/lock.go:26-42` | `git`, `local`, `authored`, `linked` |
| Backup reasons (8) | `internal/schema/lock.go:47-77` | `update`, `update-force`, `add-force`, `link-replace`, `import-replace`, `remove`, `remove-edited`, `pre-restore` |
| Ignore modes (3) | `internal/schema/config_ops.go:43-47` | `exclude`, `gitignore`, `none` |
| On-disk layout names | `internal/schema/paths.go:16-28` | `store`, `.staging`, `backups`, `skills`, `lock.json`, `config.json`, `projects.json`, `ars.json`, `.lock`, `lock-entry.json`, `content` |
| Shells (4) | `internal/completion` (`AllShells`) | `bash`, `zsh`, `fish`, `powershell` |

### 11.5 Vocabulary used in code, output, and manifests

| Term | Meaning | Do not confuse with |
| --- | --- | --- |
| **skill** | An installable directory with `SKILL.md`. | "package" (a Go package). |
| **store** | `<home>/store` — the content store. | "library home" (`<home>`), which also holds `config.json`, `lock.json`, `projects.json`. |
| **target** | A project-relative directory receiving symlinks. | "target path" of a symlink. |
| **managed / unmanaged** | Whether a target entry is an ars-owned symlink pointing into the store. | "managed" in the Go `go.mod` sense. |
| **active set** | `(∪ attached-profile skills) ∪ enabled \ disabled`. | "enabled" alone. |
| **profile** | A global named skill group in `config.json`. | "profile snapshot" (the per-project copy in `ars.json`). |
| **mute** | An entry in `ars.json.disabled` that overrides a profile-supplied skill. | "disable" (the command). |
| **drift** | A mismatch between a local profile and its manifest snapshot, or between a pre-lock snapshot and the locked state. | "conflict". |
| **finding** | A lint or doctor result. | "error" (an exit-code category). |
| **action** | A planned or applied mutation recorded in a `MutatingEnvelope`. | "finding". |

## 12. Common Footguns

| # | Footgun | Why it looks fine | What breaks | Guard |
| --- | --- | --- | --- | --- |
| 1 | Adding project state to `internal/library` | `library.Add` already receives a `HomeDir`; passing the project root "is just one more field". | Breaks the project-blind/project-aware split; creates a `library → project` import edge and a cycle with `syncer`. | Project-aware behaviour belongs in `internal/syncer` (see §4.2). The CLI may bridge the two (`internal/cli/enable_helpers.go`). |
| 2 | Mutating `ars.json` from `internal/library` | The manifest helpers live in `schema`, which `library` already imports. | The library layer can now mutate project state behind `syncer`'s back, bypassing the reference guards and the drift checks. | `ars.json` is mutated only by `internal/project` (under the lock) and `internal/syncer`. |
| 3 | Taking the lock in `internal/doctor` | Doctor wants to fix a stale symlink, so it needs the lock. | `doctor → storelock` edge; and fixes would run outside `syncer`'s single lock scope. | `doctor` produces `FixAction` plans only; `syncer.ApplyDoctorFixes` executes them under one lock. |
| 4 | Writing JSON with a plain typed struct | The struct already has all the fields. | Unknown top-level and nested keys are silently dropped on the next save, destroying forward-compatible data written by a newer `ars`. | Always use the `map[string]jsontext.Value` path in `internal/schema`; keep the `extra` maps and the `IsEmpty()` guards. |
| 5 | Replacing `fsx.WriteFileAtomic` with `os.WriteFile` | The file is small and local. | A crash mid-write leaves a truncated `config.json`/`lock.json`; permissions and `preserveMode` semantics are lost. | All persisted writes go through `fsx.WriteFileAtomic`. |
| 6 | Holding the library lock while the editor runs | The editor "might change the skill", so the lock seems safer. | The lock is held for minutes; every other `ars` invocation times out after 5 s. `library.Edit` deliberately does not hold it and instead re-verifies afterwards (`ConcurrentEditError`). | Stage under the lock, act outside it, re-verify under it. |
| 7 | Writing to the store before taking the lock | It is "just the store directory". | Two concurrent `ars add` runs race on the same skill; the swap can interleave and leave a half-installed skill. | Stage into `<home>/.staging/stage-*` first (`stageAllAddPlans`), then take the lock and swap (`library.SwapStoreEntry`). |
| 8 | Skipping `library.VerifyStoreSnapshot` under the lock | The snapshot was verified moments earlier. | Another process changed the skill in between → silent overwrite of the newer content. | Re-verify under the lock; report `LockDriftError` (exit 3) instead. |
| 9 | Deleting a "managed" symlink by resolving it | `os.RemoveAll(link)` looks like the right cleanup. | If the link points outside the store (unmanaged), this **deletes the user's directory**. | Classify with `fsx.ClassifyTargetEntry` first; unlink with `fsx.UnlinkOnly` (never traverse); never `RemoveAll` a symlink. |
| 10 | Using `os.Stat` instead of `os.Lstat` when inspecting target entries | `Stat` is the more common call. | `Stat` follows the symlink, so a link to a missing store entry looks "missing" rather than "dangling", and a link to a directory looks like a directory → wrong classification and wrong fix. | `fsx.ClassifyTargetEntry` uses `Lstat` + a single `Readlink` hop and never `EvalSymlinks` the final segment (so `linked` skills stay managed). |
| 11 | Adding a doctor check that fixes things itself | The check already knows what is wrong. | `doctor` becomes a writer; the fix runs without the library lock, and the `FixAction`/`syncer` contract is bypassed. | Emit a `FixAction`; implement the executor in `internal/syncer/doctor_fix.go:112`. |
| 12 | Returning a raw domain error from a command handler | The message is already good. | `handleCommandError`'s default branch maps it to exit **1**, so a usage problem silently becomes a runtime failure. | Map explicitly in the CLI layer (`mapProjectError`, `mapDoctorError`, `handleAddError`, …). |
| 13 | Changing `CurrentSchemaVersion` without a migration | The constant is one line. | Documents written by the older binary are rewritten in the new shape with no backup, and older binaries silently misread the new shape. | Bump the constant **and** add a shape migration in the decoder; the pre-migration backup is written automatically when the on-disk version is lower. |
| 14 | Writing a `config.json` key without registering it in `allConfigKeys` | The key works; only `ars config list` does not show it. | The key is invisible to `config list`/`get`, has no default, and cannot be set or unset through the CLI. | Register in `allConfigKeys` + `resolveKnownConfigValue` + `Config` struct together (§5.2). |
| 15 | Assuming the store name equals the frontmatter `name` | They often match. | The store name is derived from the **directory** name (`naming.NormalizeSkillName`); frontmatter `name` is only a selector for `--skill`. Renaming logic based on the frontmatter name breaks installs. | `naming.NormalizeSkillName` on the directory name; record the difference as `originalName` in `lock.json`. |
| 16 | Assuming the frontmatter `description` is required for discovery | The parser looks like it would fail. | Discovery is best-effort: malformed frontmatter yields empty metadata and never aborts discovery; only `lint` reports it. | Keep discovery tolerant; report errors from `lint`. |
| 17 | Treating `ars.json` sources as free-form strings | The manifest accepts shorthand strings on read. | On save the split object form is always written; manifests may only hold `https://`, `ssh://`, `git@host:path`, or GitHub shorthand — `http://`, `file://`, `ext::`, local paths and skills.sh URLs are rejected by `gitx.ValidateManifestSource`. | Validate through `gitx.ValidateManifestSource` before writing. |
| 18 | Letting a target path contain `..` or a `.git` segment | The path looks harmless. | Symlinks can be written outside the project or into repository metadata. | `naming.NormalizeTargetPath` rejects empty/`.`/`..` segments, `.git` (case-insensitive), leading `-`, absolute paths, and disallowed characters; `project.ResolveContainedTargetDir` additionally verifies each path component is not a symlink. |
| 19 | Writing the Git-ignore block without the delimited markers | The file "just needs the entries". | The next run cannot find the block, duplicates entries, or deletes the user's own rules. An unclosed block makes `ars` refuse to modify the file entirely. | Use `project.RefreshGitHygiene`; the block is `# >>> ars managed (root: …) >>>` … `# <<< ars managed (root: …) <<<`. |
| 20 | Assuming `--json` and human output can share stdout | Both are "output". | The JSON document is corrupted by interleaved human lines. | Under `--json`, payload → stdout (one JSON document + newline); human diagnostics → stderr. |
| 21 | Trusting `env.global.DryRun` to be enough for "no side effects" | The flag is checked in the CLI. | A domain function that writes regardless of `DryRun` still mutates. `library`/`project`/`syncer` all branch on `opts.DryRun` internally; keep that. | `DryRun` is an `Options` field honoured by the domain layer, not just a CLI display switch. |
| 22 | Adding a global mutable variable for configuration | It is convenient. | Shared mutable state across concurrent invocations and tests; `reassign` linter flags package-level reassignment. | Pass configuration through `Options`; registries are unexported and exposed via copy-returning accessors. |
| 23 | Formatting a command name with a capital letter or a different alias | `ars ls` works. | The command name is also the registry key, the completion-script entry, and the help text. | Canonical name in `defaultRegistry()`; aliases only in `spec.aliases`. Update `internal/completion/scripts.go` in the same change. |
| 24 | Forgetting that `ars init` over an existing `ars.json` needs `--force` (not `--yes`) | `--yes` skips prompts elsewhere. | `ars init` still refuses and exits 3. | `project.PreflightInitManifest(manifestPath, force)` (`internal/project/init.go`). |

## 13. Where to Look First

Task-oriented map. "Read" = open and read in full before editing.

| Task | Package | File / symbol |
| --- | --- | --- |
| Add or change a top-level command | `cli` | `internal/cli/root.go:142` (`defaultRegistry`), `internal/cli/cmd_<name>.go` |
| Change global flag parsing or semantics | `cli` | `internal/cli/flags.go` (`ParseFlags`, `GlobalFlagDefs`, `ResolveGlobalOptions`) |
| Change exit-code mapping | `cli` | `internal/cli/errors.go:9`, `internal/cli/root.go:466` (`handleCommandError`) |
| Change JSON output shapes | `cli` | `internal/cli/json.go` (`MutatingEnvelope`, `ErrorEnvelope`, `WriteJSON`) |
| Change the interactive picker | `cli` | `internal/cli/picker.go` (`RunPicker`) |
| Change the `-` stdin sentinel behaviour | `cli` | `internal/cli/stdin.go` (`ReadSkillNamesFromStdin`) |
| Change signal handling | `cli` | `internal/cli/signal_unix.go`, `internal/cli/signal_windows.go` |
| Install a skill from Git / a local path | `library` | `internal/library/add.go:141`; source parsing in `internal/gitx/source.go:69`, `internal/sourceurl/sourceurl.go` |
| Change the store swap / rollback behaviour | `library` | `internal/library/swap.go:65` (`SwapStoreEntry`) |
| Change staging, drift detection, orphaned-staging cleanup | `library` | `internal/library/staging.go:130`/`:192`/`:242` |
| Change backups, retention, backup selectors | `library` | `internal/library/backup.go` (`AllocateBackupDir`, `ListBackups`, `SelectBackup`, `PruneBackups`) |
| Change restore / `--diff` | `library` | `internal/library/restore.go:67`, `:425` (`commitRestoreLocked`) |
| Change update (fetch, local-edit guard, exec gate) | `library` | `internal/library/update.go`; `UpdateOutcome` constants |
| Change import / `--move` semantics | `library` | `internal/library/import.go`; project-aware move in `internal/syncer/import.go` |
| Change `ars new` / `ars link` / `ars edit` | `library` | `internal/library/author.go`, `internal/library/editor.go` |
| Change skill discovery (multi-skill sources) | `library` | `internal/library/discover.go` (`DiscoverSkills`) |
| Change symlink projection / repair / prune | `project` | `internal/project/symlinks.go:110` (`LinkSkillsToTargets`), `:947`, `:975`, `:994` |
| Change enable/disable semantics and profile handling | `project` | `internal/project/activate.go:200`/`:270`, `internal/project/resolve.go:37` |
| Change the active-set formula | `project` | `internal/project/resolve.go:37` (`ResolveActive`) — `active = (∪ profiles) ∪ enabled \ disabled` |
| Change `ars init` | `project` | `internal/project/init.go`; adoption in `internal/syncer/adopt.go:71` |
| Change profile CRUD | `project` | `internal/project/profile.go` |
| Change targets add/rm | `project` | `internal/project/targets.go` |
| Change Git-ignore hygiene | `project` | `internal/project/hygiene.go:67` (`RefreshGitHygiene`), `:134` (`IsGitHygieneStale`) |
| Change the project registry (`projects.json`) | `project` | `internal/project/registry.go` |
| Change project root discovery | `project` | `internal/project/root.go` (`FindProjectRoot`) |
| Change where the library lock is taken | `project` / `library` | `internal/project/config_ops.go:24` (`withLibraryLock`), `internal/storelock/storelock.go:19` |
| Change `ars sync` (fetch, prune, snapshots, all-projects) | `syncer` | `internal/syncer/sync.go:135`, `:1048` (`reconcileSyncProject`) |
| Change `doctor --fix` execution | `syncer` | `internal/syncer/doctor_fix.go:24`, `:112` |
| Change affected-project reporting for library mutations | `syncer` | `internal/syncer/library_impact.go` |
| Add/change a lint rule | `lint` | `internal/naming/ids.go:9`, `internal/lint/lint.go:19`, `internal/lint/rules.go` |
| Add/change a doctor check | `doctor` | `internal/naming/ids.go:24`, `internal/doctor/doctor.go:22`, `internal/doctor/checks_library.go`, `internal/doctor/checks_project.go` |
| Change lint thresholds / config keys | `schema` | `internal/schema/config_ops.go:20-116`, `internal/schema/config.go:65` |
| Change the JSON persistence / raw-map path | `schema` | `internal/schema/rawjson.go` |
| Change `config.json` structure | `schema` | `internal/schema/config.go` |
| Change `ars.json` structure | `schema` | `internal/schema/manifest.go` |
| Change `lock.json` / backup metadata | `schema` | `internal/schema/lock.go` |
| Change `projects.json` | `schema` | `internal/schema/projects.go` |
| Change on-disk layout names | `schema` | `internal/schema/paths.go:16-28` (mirrored in `internal/library/paths.go`) |
| Change atomic writes / permissions | `fsx` | `internal/fsx/atomic.go:48` |
| Change path containment / tree validation | `fsx` | `internal/fsx/contain.go` (`ValidateSkillTree`, `CopyDirContained`, `ReadFileContained`) |
| Change symlink classification | `fsx` | `internal/fsx/symlink.go:121` (`ClassifyTargetEntry`) |
| Change the advisory lock / holder metadata | `fsx` | `internal/fsx/lock.go:244` (`AcquireLock`), `lock_unix.go`, `lock_windows.go` |
| Change hashing / directory diffing | `fsx` | `internal/fsx/hash.go`, `internal/fsx/diff.go` |
| Change identifier / target-path rules | `naming` | `internal/naming/naming.go` |
| Change the lint/doctor ID registries | `naming` | `internal/naming/ids.go` |
| Change fuzzy suggestions | `naming` | `internal/naming/suggest.go` (`Suggest`) |
| Change frontmatter parsing | `skill` | `internal/skill/frontmatter.go` (`ParseSkillMD`) |
| Change the scaffold template | `skill` | `internal/skill/scaffold.go` (`RenderScaffold`) |
| Change token estimation | `skill` | `internal/skill/tokens.go` |
| Change Git hardening / timeouts | `gitx` | `internal/gitx/runner.go` (env sanitisation, `-c` flags, output caps, `ARS_GIT_TIMEOUT`) |
| Change source URL validation | `sourceurl` | `internal/sourceurl/sourceurl.go` |
| Change the skills.sh client | `skillssh` | `internal/skillssh/client.go` |
| Change shell completion | `completion` | `internal/completion/scripts.go` (static scripts), `internal/completion/dynamic.go` (`__complete`) |
| Change `ars list` / `show` / `status` / `projects` | `inspect` | `internal/inspect/list.go`, `show.go`, `status.go`, `projects.go` |
| Change token budgeting | `budget` | `internal/budget/budget.go`, `internal/budget/delta.go` |
| Change the `ars status` next-action ordering | `inspect` | `internal/inspect/status.go:497` |

### 13.1 Reference material in this repository

| File | Contents |
| --- | --- |
| `AGENTS.md` | Universal engineering rules. |
| `AGENTS.DEVELOPMENT.md` | Nix-only build/lint/test workflow, dependency rules, test isolation rules. |
| `ARCHITECTURE.md` | Narrative architecture overview, safety invariants, key execution flows (note the two discrepancies listed in §1). |
| `AGENTS.PROJECT.md` | This document. |
| `.agents/skills/` | Vendored agent skills (`golang-*`, `nix-*`, `use-modern-go`, `code-design-principles`, …). |
| `.golangci.yml` | Linter set and settings — read it before adding code that a linter might reject (`godot`, `errname`, `wsl_v5`, `funlen`, `gocyclo`, `paralleltest`, `thelper`, `usetesting`, `nolintlint`). |
| `flake.nix` | Package, devShell, check, and formatter outputs. |
