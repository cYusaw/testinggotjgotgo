# AGENTS.DEVELOPMENT.md

Local build, tooling, formatting, linting, testing, and verification workflows for `ars`.

## 1. Toolchain & Environment (Nix-Only)

- **All tooling comes from `flake.nix`.** Run every Go, linter, security, and Nix command inside `nix develop` (or via `nix develop --command ...`), `nix build`, `nix run`, or `nix flake check`. Never rely on globally installed `go`, `golangci-lint`, `gopls`, or `nixfmt`, and never run `go install` to add global tools.
- **Pinned devShell tools (`devShells.default`):**
  - `go` — Go compiler and toolchain (`go.mod` tracks the pinned Nix Go version)
  - `gopls` — Go language server
  - `golangci-lint` — v2 linter & formatter configured by `.golangci.yml`
  - `govulncheck` — Go vulnerability scanner
  - `gotools` — `goimports` and Go analysis utilities
  - `gotests` — table-driven test generator
  - `gofumpt` — strict Go formatter
  - `delve` — Go debugger (`dlv`)
  - `git` — required by `ars` for remote skill sources and Git-backed tests
  - `nixfmt` — Nix formatter (`nix fmt`)
- **Flake visibility:** Nix flakes only see files tracked by Git. Stage new files (`git add <path>`) before running `nix build` or `nix flake check` if testing newly created files.

## 2. Repository Layout & Skills

- `specs/` — v1 functional specification (`specs/README.md` is the index; `01`–`08` cover overview/invariants, library management, project/sync, lint/budget/doctor, CLI reference, data model, NFRs/acceptance criteria, and open questions).
- `cmd/ars/` — minimal CLI entry point (`main.go` delegates to `internal/cli.Run`).
- `internal/` — private domain and CLI packages (`budget`, `cli`, `completion`, `doctor`, `fsx`, `gitx`, `inspect`, `library`, `lint`, `naming`, `project`, `schema`, `skill`, `skillssh`, `syncer`).
- `.golangci.yml` — `golangci-lint` v2 configuration (`version: "2"`).
- `.agents/skills/` — upstream Go and Nix agent skills:
  - Go: `golang-cli`, `golang-project-layout`, `golang-code-style`, `golang-error-handling`, `golang-testing`, `golang-lint`, `golang-safety`, `golang-security`, `use-modern-go`
  - Nix: `nix-workflow`, `nix-language`
- **Modern Go guidelines (`use-modern-go`):** Before editing Go files, consult `.agents/skills/use-modern-go` for version-specific Go idioms:
  ```sh
  nix develop --command sh ".agents/skills/use-modern-go/scripts/run-tool.sh" list --file-path <file.go>
  ```
- **No planning/doc references in code:** Never reference `spec/`, `specs/`, `docs/`, or `tasks/` anywhere in codebase source files, tests, or comments.

## 3. Build, Format, Lint & Verification Commands

Run these non-interactive checks after your final edit:

```sh
# Format Go and Nix files
nix develop --command golangci-lint fmt
nix fmt flake.nix

# Verify linter config and run all linters
nix develop --command golangci-lint config verify
nix develop --command golangci-lint run ./...

# Static analysis, race-enabled tests, and vulnerability scan
nix develop --command go vet ./...
nix develop --command go test -race -v ./...
nix develop --command govulncheck ./...

# Verify Nix formatting, full Nix package build + checkPhase tests, and flake checks
nix develop --command nixfmt --check flake.nix
nix build --no-link
nix flake check
nix run . -- --version
```

- Prefer `nix build --no-link` so a `./result` symlink is not left in the working tree.
- `packages.default` (`buildGoModule`) overrides `checkPhase` to run `go test -v ./...` across all packages (not only `subPackages`), so both `nix build --no-link` and `nix flake check` execute `internal/...` tests.

## 4. Dependency & Lockfile Rules

- `go.mod` pins two external dependencies (`github.com/yuin/goldmark` and `go.yaml.in/yaml/v3`), with `vendorHash` maintained in `flake.nix`.
- Do not add Go dependencies or update `flake.lock` without explicit user approval (`AGENTS.md` §1).
- When a Go dependency is approved, update `go.mod`/`go.sum` via `nix develop --command go mod tidy` and update `vendorHash` in `flake.nix` accordingly. Never hand-edit `go.sum` or `flake.lock`.

## 5. Testing & Worktree Hygiene

- **Isolation:** Always isolate filesystem and symlink tests using `t.TempDir()` and `t.Setenv("ARS_HOME", ...)` — never read or mutate the developer's real `~/.ars/`.
- **Parallelism:** Mark unit tests and subtests with `t.Parallel()` (enforced by `paralleltest` in `.golangci.yml`), except where `t.Setenv` is used (which cannot be combined with `t.Parallel()`).
- **Offline determinism:** Test Git operations against local bare/working repositories created inside `t.TempDir()` — never hit the network in unit or integration tests.
- **Contract verification:** Test safety invariants (`INV-1`–`INV-6` in `specs/01-overview-and-invariants.md`) and exit codes (`0`, `1`, `2`, `3`, `130`, `143` in `specs/05-cli-reference.md`) through public APIs and CLI entry points.
- **Spotless worktree:** Ensure no `./result` symlinks, compiled binaries, or coverage files remain, and inspect `git status` and `git diff` after final edits.
