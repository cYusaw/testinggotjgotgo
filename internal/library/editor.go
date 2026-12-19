// File editor.go implements shell-free editor resolution, command tokenization,
// os.Root-contained target file validation/creation, unlocked edit sessions,
// concurrent-modification detection, and post-edit hash/lint/project reporting.

package library

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const errReasonPathEscape = "path escapes skill directory"

// EditOptions configures an interactive or dry-run skill edit session.
type EditOptions struct {
	HomeDir string
	Skill   string
	RelPath string
	Create  bool
	DryRun  bool

	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// LookupEnv overrides environment variable lookup (defaults to os.Getenv).
	LookupEnv func(string) string

	// Now overrides the current clock for updatedAt timestamps.
	Now func() time.Time

	// EmitWarning, when non-nil, receives pre-editor informational notices
	// (such as the git-managed heads-up) immediately before launching the editor.
	EmitWarning func(msg string)

	// BeforeRelockHook, when non-nil, runs after the editor exits 0 and before
	// re-acquiring the library lock. Tests use it to simulate concurrent
	// skill removal or replacement deterministically.
	BeforeRelockHook func() error
}

// EditResult summarizes a completed or dry-run edit operation.
type EditResult struct {
	Skill            string
	TargetPath       string
	EditorRaw        string
	EditorArgs       []string
	Kind             schema.SkillKind
	DryRun           bool
	Changed          bool
	HashUpdated      bool
	LintErrors       int
	LintWarnings     int
	MetadataTokens   int
	AffectedProjects []string
	Warnings         []string
}

// ResolveEditor resolves the configured editor command according to precedence:
// ARS_EDITOR > config.json editor > VISUAL > EDITOR.
func ResolveEditor(cfg *schema.Config, lookupEnv func(string) string) (string, error) {
	if lookupEnv == nil {
		lookupEnv = os.Getenv
	}

	cfgEditor := ""
	if cfg != nil && cfg.Editor != nil {
		cfgEditor = strings.TrimSpace(*cfg.Editor)
	}

	raw := cmp.Or(
		strings.TrimSpace(lookupEnv("ARS_EDITOR")),
		cfgEditor,
		strings.TrimSpace(lookupEnv("VISUAL")),
		strings.TrimSpace(lookupEnv("EDITOR")),
	)
	if raw == "" {
		return "", &NoEditorError{}
	}

	return raw, nil
}

// editorTokenizer holds shell-free quote and whitespace splitting state for
// SplitEditorCommand.
type editorTokenizer struct {
	args     []string
	cur      strings.Builder
	hasToken bool
	inSingle bool
	inDouble bool
	escaped  bool
}

// step consumes a single rune from the command string.
func (t *editorTokenizer) step(r, next rune, hasNext bool) {
	switch {
	case t.escaped:
		t.cur.WriteRune(r)

		t.hasToken = true
		t.escaped = false
	case t.inSingle:
		t.stepSingle(r)
	case t.inDouble:
		t.stepDouble(r, next, hasNext)
	default:
		t.stepUnquoted(r)
	}
}

// stepSingle processes a rune inside single quotes.
func (t *editorTokenizer) stepSingle(r rune) {
	if r == '\'' {
		t.inSingle = false
	} else {
		t.cur.WriteRune(r)
	}

	t.hasToken = true
}

// stepDouble processes a rune inside double quotes.
func (t *editorTokenizer) stepDouble(r, next rune, hasNext bool) {
	switch {
	case r == '"':
		t.inDouble = false
		t.hasToken = true
	case r == '\\' && hasNext && (next == '"' || next == '\\'):
		t.escaped = true
	default:
		t.cur.WriteRune(r)

		t.hasToken = true
	}
}

// stepUnquoted processes a rune outside quotes.
func (t *editorTokenizer) stepUnquoted(r rune) {
	switch {
	case unicode.IsSpace(r):
		if t.hasToken {
			t.args = append(t.args, t.cur.String())
			t.cur.Reset()

			t.hasToken = false
		}
	case r == '\'':
		t.inSingle = true
		t.hasToken = true
	case r == '"':
		t.inDouble = true
		t.hasToken = true
	case r == '\\':
		t.escaped = true
	default:
		t.cur.WriteRune(r)

		t.hasToken = true
	}
}

// SplitEditorCommand splits an editor command string into executable and
// arguments without invoking a shell. It supports single quotes, double quotes
// (with \" and \\ escapes), and outside-quote backslash escapes.
func SplitEditorCommand(raw string) ([]string, error) {
	var tok editorTokenizer

	runes := []rune(raw)
	for i, r := range runes {
		var next rune

		hasNext := i+1 < len(runes)
		if hasNext {
			next = runes[i+1]
		}

		tok.step(r, next, hasNext)
	}

	if tok.escaped {
		return nil, &EditorCommandError{Command: raw, Reason: "trailing backslash escape"}
	}

	if tok.inSingle || tok.inDouble {
		return nil, &EditorCommandError{Command: raw, Reason: "unclosed quote"}
	}

	if tok.hasToken {
		tok.args = append(tok.args, tok.cur.String())
	}

	if len(tok.args) == 0 || tok.args[0] == "" {
		return nil, &EditorCommandError{Command: raw, Reason: "empty editor command"}
	}

	return tok.args, nil
}

// Edit opens a skill's SKILL.md (or an os.Root-contained relative path) in the
// user's configured editor without holding the library lock during the edit
// session. After the editor exits 0, it re-acquires the library lock, checks
// for concurrent removal/replacement, updates lock.json according to skill
// kind, and returns lint, metadata token, and affected-project summaries.
func Edit(ctx context.Context, opts EditOptions) (EditResult, error) {
	if err := ctx.Err(); err != nil {
		return EditResult{}, err
	}

	if opts.HomeDir == "" {
		return EditResult{}, errors.New("library home directory must not be empty")
	}

	if err := naming.ValidateSkillName(opts.Skill); err != nil {
		return EditResult{}, &InvalidSkillNameError{Name: opts.Skill, Err: err}
	}

	if opts.Create && opts.RelPath == "" {
		return EditResult{}, &EditPathError{
			Skill:  opts.Skill,
			Reason: "--create requires a relative file path argument",
			Hint:   fmt.Sprintf("usage: ars edit %s <relpath> --create", opts.Skill),
		}
	}

	cfg, err := preflightRestore(opts.HomeDir)
	if err != nil {
		return EditResult{}, err
	}

	editorRaw, editorTokens, err := resolveAndSplitEditor(cfg, opts.LookupEnv)
	if err != nil {
		return EditResult{}, err
	}

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return EditResult{}, fmt.Errorf("load lock.json: %w", err)
	}

	knownNames, err := StoreSkillNames(opts.HomeDir)
	if err != nil {
		return EditResult{}, err
	}

	skillRootDir, err := resolveSkillPath(opts.HomeDir, opts.Skill, knownNames)
	if err != nil {
		return EditResult{}, err
	}

	entry := lf.Skills[opts.Skill]
	targetRel := cmp.Or(opts.RelPath, skillMDFilename)

	if opts.DryRun {
		return buildEditDryRun(opts, skillRootDir, targetRel, editorRaw, editorTokens, entry.Kind)
	}

	return executeEdit(ctx, opts, cfg, lf, skillRootDir, targetRel, editorRaw, editorTokens)
}

// resolveAndSplitEditor resolves the configured editor and tokenizes it
// without invoking a shell.
func resolveAndSplitEditor(cfg *schema.Config, lookupEnv func(string) string) (string, []string, error) {
	editorRaw, err := ResolveEditor(cfg, lookupEnv)
	if err != nil {
		return "", nil, err
	}

	tokens, err := SplitEditorCommand(editorRaw)
	if err != nil {
		return "", nil, err
	}

	return editorRaw, tokens, nil
}

// buildEditDryRun validates target path containment and returns the planned
// editor invocation without creating files or launching the editor.
func buildEditDryRun(
	opts EditOptions,
	skillRootDir, targetRel, editorRaw string,
	editorTokens []string,
	kind schema.SkillKind,
) (EditResult, error) {
	targetPath, err := previewEditTargetPath(skillRootDir, opts.Skill, targetRel, opts.Create)
	if err != nil {
		return EditResult{}, err
	}

	cmdArgs := append(slices.Clone(editorTokens), targetPath)

	return EditResult{
		Skill:            opts.Skill,
		TargetPath:       targetPath,
		EditorRaw:        editorRaw,
		EditorArgs:       cmdArgs,
		Kind:             kind,
		DryRun:           true,
		AffectedProjects: []string{},
		Warnings:         []string{},
	}, nil
}

// executeEdit captures the pre-edit snapshot (before --create), opens/creates
// the contained target file, runs the editor unlocked, and performs post-edit
// lock verification, hash updating, and lint/token/project reporting.
func executeEdit(
	ctx context.Context,
	opts EditOptions,
	cfg *schema.Config,
	lf *schema.LockFile,
	skillRootDir, targetRel, editorRaw string,
	editorTokens []string,
) (EditResult, error) {
	entry := lf.Skills[opts.Skill]
	isLinked := entry.Kind == schema.KindLinked

	// Capture pre-edit contentHash BEFORE --create creates any new file.
	preSnap, err := CaptureStoreSnapshot(opts.HomeDir, opts.Skill, lf, !isLinked)
	if err != nil {
		return EditResult{}, err
	}

	targetPath, err := resolveOrCreateEditTarget(skillRootDir, opts.Skill, targetRel, opts.Create)
	if err != nil {
		return EditResult{}, err
	}

	if entry.Kind == schema.KindGit {
		msg := fmt.Sprintf(
			"Note: '%s' is git-managed; local edits will block future updates until --force. Use 'ars link' for versioned development.",
			opts.Skill,
		)
		if opts.EmitWarning != nil {
			opts.EmitWarning(msg)
		} else if opts.Stderr != nil {
			_, _ = fmt.Fprintln(opts.Stderr, msg)
		}
	}

	// Pass the canonical absolute target path as a separate argument without
	// a "--" sentinel so GUI wrappers such as "open -W -t" work seamlessly.
	cmdArgs := append(slices.Clone(editorTokens[1:]), targetPath)

	//nolint:gosec // Editor command is explicitly configured by the user and tokenized without a shell.
	cmd := exec.CommandContext(ctx, editorTokens[0], cmdArgs...)
	cmd.Stdin = opts.Stdin
	cmd.Stdout = opts.Stdout
	cmd.Stderr = opts.Stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return EditResult{}, ctx.Err()
		}

		return EditResult{}, &EditorExitError{Command: editorRaw, Err: err}
	}

	if opts.BeforeRelockHook != nil {
		if err := opts.BeforeRelockHook(); err != nil {
			return EditResult{}, err
		}
	}

	return finalizeEdit(ctx, opts, cfg, preSnap, targetPath, editorRaw, append(slices.Clone(editorTokens), targetPath))
}

// finalizeEdit re-acquires the library lock after the editor exits 0, checks
// for concurrent removal or replacement, updates lock.json when applicable,
// and gathers post-edit lint, metadata token, and affected-project metrics.
func finalizeEdit(
	ctx context.Context,
	opts EditOptions,
	cfg *schema.Config,
	preSnap StoreSnapshot,
	targetPath, editorRaw string,
	editorArgs []string,
) (EditResult, error) {
	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "edit")
	if err != nil {
		return EditResult{}, err
	}

	defer func() {
		_ = lock.Unlock()
	}()

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return EditResult{}, fmt.Errorf("reload lock.json: %w", err)
	}

	curSnap, err := CaptureStoreSnapshot(opts.HomeDir, opts.Skill, lf, false)
	if err != nil {
		return EditResult{}, err
	}

	if err := checkConcurrentEditRace(preSnap, curSnap); err != nil {
		return EditResult{}, err
	}

	entry := curSnap.LockEntry
	res := EditResult{
		Skill:            opts.Skill,
		TargetPath:       targetPath,
		EditorRaw:        editorRaw,
		EditorArgs:       editorArgs,
		Kind:             entry.Kind,
		AffectedProjects: []string{},
		Warnings:         []string{},
	}

	if err := applyPostEditHashPolicy(opts, lf, preSnap, &res); err != nil {
		return EditResult{}, err
	}

	if res.Changed || entry.Kind == schema.KindLinked {
		if err := populatePostEditMetrics(ctx, opts.HomeDir, opts.Skill, cfg, lf, &res); err != nil {
			return EditResult{}, err
		}
	}

	return res, nil
}

// checkConcurrentEditRace verifies that the skill was not removed or replaced
// by another process while the editor was open.
func checkConcurrentEditRace(pre, cur StoreSnapshot) error {
	if !cur.OnDisk || (pre.InLock && !cur.InLock) {
		return &ConcurrentEditError{
			Skill:  pre.Skill,
			Detail: "skill was removed from the store while editor was open",
		}
	}

	if !pre.InLock && cur.InLock {
		return &ConcurrentEditError{
			Skill:  pre.Skill,
			Detail: "skill lock entry was created while editor was open",
		}
	}

	if cur.IsDir != pre.IsDir || cur.IsSymlink != pre.IsSymlink {
		return &ConcurrentEditError{
			Skill:  pre.Skill,
			Detail: "store entry type changed while editor was open",
		}
	}

	if pre.IsSymlink && cur.LinkTarget != pre.LinkTarget {
		return &ConcurrentEditError{
			Skill:  pre.Skill,
			Detail: "linked skill target changed while editor was open",
		}
	}

	if pre.InLock && lockEntryIdentityChanged(pre.LockEntry, cur.LockEntry) {
		return &ConcurrentEditError{
			Skill:  pre.Skill,
			Detail: "skill lock entry was replaced while editor was open",
		}
	}

	return nil
}

// lockEntryIdentityChanged reports whether a lock entry changed concurrently
// between pre-edit and post-edit snapshots.
func lockEntryIdentityChanged(pre, cur schema.LockEntry) bool {
	return !cur.Equal(pre)
}

// applyPostEditHashPolicy computes the post-edit content hash and updates
// lock.json only for authored skills and local skills without sourcePath when
// the hash actually changed.
func applyPostEditHashPolicy(
	opts EditOptions,
	lf *schema.LockFile,
	preSnap StoreSnapshot,
	res *EditResult,
) error {
	entry := lf.Skills[opts.Skill]
	if entry.Kind == schema.KindLinked {
		res.Changed = true

		return nil
	}

	postHash, err := fsx.HashSkillDir(SkillStorePath(opts.HomeDir, opts.Skill))
	if err != nil {
		return fmt.Errorf("hash edited skill %q: %w", opts.Skill, err)
	}

	res.Changed = postHash != preSnap.DiskHash
	if !res.Changed {
		return nil
	}

	shouldUpdateLock := entry.Kind == schema.KindAuthored ||
		(entry.Kind == schema.KindLocal && entry.SourcePath == "")
	if !shouldUpdateLock {
		return nil
	}

	entry.ContentHash = postHash
	entry.UpdatedAt = resolveNow(opts.Now).UTC().Format(time.RFC3339)
	lf.Skills[opts.Skill] = entry

	if err := schema.SaveLockFile(LockFilePath(opts.HomeDir), lf); err != nil {
		return fmt.Errorf("update lock.json: %w", err)
	}

	res.HashUpdated = true

	return nil
}

// populatePostEditMetrics collects single-skill lint counts, SKILL.md metadata
// token estimate, and affected registered project paths.
func populatePostEditMetrics(
	ctx context.Context,
	homeDir, skillName string,
	cfg *schema.Config,
	lf *schema.LockFile,
	res *EditResult,
) error {
	lintRes, err := lint.Run(ctx, lint.Options{
		HomeDir:         homeDir,
		Skills:          []string{skillName},
		Config:          cfg,
		LockFile:        lf,
		SingleSkillMode: true,
	})
	if err != nil {
		return fmt.Errorf("lint edited skill %q: %w", skillName, err)
	}

	res.LintErrors = lintRes.ErrorCount
	res.LintWarnings = lintRes.WarningCount

	skillDir := SkillStorePath(homeDir, skillName)
	if data, readErr := fsx.ReadFileContained(skillDir, skillMDFilename); readErr == nil {
		if parsed, parseErr := skill.ParseSkillMD(data); parseErr == nil {
			res.MetadataTokens = skill.EstimateMetadataTokens(parsed.Name, parsed.Description)
		}
	}

	affected, err := affectedProjectsStrict(homeDir, skillName, cfg)
	if err != nil {
		return err
	}

	res.AffectedProjects = affected

	return nil
}

// resolveOrCreateEditTarget validates targetRel inside skillRootDir via
// os.Root, creating parent dirs and an empty file (never truncating) only when
// create is true.
func resolveOrCreateEditTarget(skillRootDir, skillName, targetRel string, create bool) (string, error) {
	if create {
		p, err := fsx.OpenOrCreateContained(skillRootDir, targetRel)
		if err != nil {
			return "", mapEditPathError(skillName, targetRel, err)
		}

		return p, nil
	}

	return resolveExistingContainedFile(skillRootDir, skillName, targetRel)
}

// previewEditTargetPath validates targetRel containment for --dry-run without
// creating any files or directories on disk.
func previewEditTargetPath(skillRootDir, skillName, targetRel string, create bool) (string, error) {
	if !create {
		return resolveExistingContainedFile(skillRootDir, skillName, targetRel)
	}

	cleanRel, err := validateRelativeEditPath(skillName, targetRel)
	if err != nil {
		return "", err
	}

	root, err := os.OpenRoot(skillRootDir)
	if err != nil {
		return "", fmt.Errorf("open skill root %q: %w", skillRootDir, err)
	}

	defer func() {
		_ = root.Close()
	}()

	if info, statErr := root.Stat(cleanRel); statErr == nil {
		if !info.Mode().IsRegular() {
			return "", &EditPathError{
				Skill:   skillName,
				RelPath: targetRel,
				Reason:  "target is not a regular file",
			}
		}

		return canonicalContainedExistingPath(skillRootDir, skillName, targetRel, cleanRel)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", mapEditPathError(skillName, targetRel, statErr)
	}

	return filepath.Join(skillRootDir, cleanRel), nil
}

// resolveExistingContainedFile verifies that targetRel exists as a regular
// file strictly inside skillRootDir via os.Root and returns its canonical path.
func resolveExistingContainedFile(skillRootDir, skillName, targetRel string) (string, error) {
	cleanRel, err := validateRelativeEditPath(skillName, targetRel)
	if err != nil {
		return "", err
	}

	root, err := os.OpenRoot(skillRootDir)
	if err != nil {
		return "", fmt.Errorf("open skill root %q: %w", skillRootDir, err)
	}

	defer func() {
		_ = root.Close()
	}()

	info, err := root.Stat(cleanRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &EditPathError{
				Skill:   skillName,
				RelPath: targetRel,
				Reason:  "file does not exist",
				Hint:    fmt.Sprintf("pass --create to create it: ars edit %s %s --create", skillName, targetRel),
				Err:     err,
			}
		}

		return "", mapEditPathError(skillName, targetRel, err)
	}

	if !info.Mode().IsRegular() {
		return "", &EditPathError{
			Skill:   skillName,
			RelPath: targetRel,
			Reason:  "target is not a regular file",
		}
	}

	return canonicalContainedExistingPath(skillRootDir, skillName, targetRel, cleanRel)
}

// canonicalContainedExistingPath resolves symlinks for an existing in-root
// target and re-verifies containment within skillRootDir.
func canonicalContainedExistingPath(skillRootDir, skillName, targetRel, cleanRel string) (string, error) {
	absTarget := filepath.Join(skillRootDir, cleanRel)

	evalPath, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return "", mapEditPathError(skillName, targetRel, err)
	}

	cleanEval := filepath.Clean(evalPath)
	if !isPathWithin(cleanEval, filepath.Clean(skillRootDir)) {
		return "", &EditPathError{
			Skill:   skillName,
			RelPath: targetRel,
			Reason:  errReasonPathEscape,
			Err:     fsx.ErrPathEscape,
		}
	}

	return cleanEval, nil
}

// validateRelativeEditPath rejects empty, absolute, escaping, or trailing-slash
// relative paths before os.Root access.
func validateRelativeEditPath(skillName, relPath string) (string, error) {
	slash := filepath.ToSlash(relPath)
	if relPath == "" ||
		strings.HasSuffix(slash, "/") ||
		strings.HasSuffix(slash, "/.") ||
		strings.HasSuffix(slash, "/..") {
		return "", &EditPathError{
			Skill:   skillName,
			RelPath: relPath,
			Reason:  "invalid relative file path",
		}
	}

	if filepath.IsAbs(relPath) || !filepath.IsLocal(relPath) {
		return "", &EditPathError{
			Skill:   skillName,
			RelPath: relPath,
			Reason:  errReasonPathEscape,
			Err:     fsx.ErrPathEscape,
		}
	}

	clean := filepath.Clean(relPath)
	if clean == "." || !filepath.IsLocal(clean) {
		return "", &EditPathError{
			Skill:   skillName,
			RelPath: relPath,
			Reason:  errReasonPathEscape,
			Err:     fsx.ErrPathEscape,
		}
	}

	return clean, nil
}

// mapEditPathError converts fsx containment errors into user-facing
// *EditPathError values.
func mapEditPathError(skillName, relPath string, err error) error {
	switch {
	case errors.Is(err, fsx.ErrPathEscape):
		return &EditPathError{Skill: skillName, RelPath: relPath, Reason: errReasonPathEscape, Err: err}
	case errors.Is(err, fsx.ErrNotRegularFile):
		return &EditPathError{Skill: skillName, RelPath: relPath, Reason: "target is not a regular file", Err: err}
	case errors.Is(err, fsx.ErrInvalidPath):
		return &EditPathError{Skill: skillName, RelPath: relPath, Reason: "invalid relative file path", Err: err}
	case errors.Is(err, fsx.ErrSymlinkCycle):
		return &EditPathError{Skill: skillName, RelPath: relPath, Reason: "symlink cycle detected", Err: err}
	default:
		return &EditPathError{Skill: skillName, RelPath: relPath, Reason: err.Error(), Err: err}
	}
}
