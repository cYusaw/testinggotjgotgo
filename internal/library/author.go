// File author.go implements skill authoring ("new"), external working-directory
// linking ("link"), and canonical path lookup ("path") in the library store.

package library

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const (
	skillMDFilename  = "SKILL.md"
	skillFilePerm    = 0o644
	actionKindCreate = "create"
	actionKindUpdate = "update"
	actionKindLink   = "link"
	actionKindBackup = "backup"
	actionKindNoop   = "noop"
)

// NewOptions configures scaffolding a new authored skill in the library store.
type NewOptions struct {
	HomeDir     string
	Name        string
	Description string
	ProjectRoot string
	Enable      bool
	DryRun      bool
	Now         func() time.Time
}

// NewResult summarizes a completed or dry-run skill creation.
type NewResult struct {
	Skill              string
	StorePath          string
	SkillMDPath        string
	ContentHash        string
	DryRun             bool
	Enabled            bool
	EnableResult       *project.ActivateResult
	OutsideProjectHint string
	Actions            []Action
	Warnings           []string
}

// LinkOptions configures linking an external local skill directory into the
// library store.
type LinkOptions struct {
	HomeDir      string
	SourcePath   string
	NameOverride string
	ProjectRoot  string
	Enable       bool
	Force        bool
	DryRun       bool
	Now          func() time.Time
}

// LinkResult summarizes a completed, idempotent, or dry-run link operation.
type LinkResult struct {
	Skill              string
	StorePath          string
	TargetPath         string
	OriginalName       string
	Idempotent         bool
	Replaced           bool
	DryRun             bool
	Enabled            bool
	BackupTimestamp    string
	AffectedProjects   []string
	EnableResult       *project.ActivateResult
	OutsideProjectHint string
	Actions            []Action
	Warnings           []string
}

// StoreSkillNames returns the sorted set of skill names known in lock.json
// and/or present as entries under <homeDir>/store.
func StoreSkillNames(homeDir string) ([]string, error) {
	if homeDir == "" {
		return nil, errors.New("library home directory must not be empty")
	}

	lf, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		return nil, fmt.Errorf("load lock.json: %w", err)
	}

	seen := make(map[string]struct{}, len(lf.Skills))
	for name := range lf.Skills {
		seen[name] = struct{}{}
	}

	if err := verifySubdirNoSymlinks(homeDir, storeDirName); err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(StoreDir(homeDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read store directory: %w", err)
	}

	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}

		seen[name] = struct{}{}
	}

	return slices.Sorted(maps.Keys(seen)), nil
}

// New scaffolds a new authored skill under <homeDir>/store/<name>/SKILL.md and
// records it in lock.json. When Enable is true and ProjectRoot is non-empty,
// the skill is also enabled in the project while holding the library lock;
// outside a project, OutsideProjectHint is populated and New succeeds.
func New(ctx context.Context, opts NewOptions) (NewResult, error) {
	if err := ctx.Err(); err != nil {
		return NewResult{}, err
	}

	if opts.HomeDir == "" {
		return NewResult{}, errors.New("library home directory must not be empty")
	}

	if err := naming.ValidateSkillName(opts.Name); err != nil {
		return NewResult{}, &InvalidSkillNameError{Name: opts.Name, Err: err}
	}

	if _, err := preflightRestore(opts.HomeDir); err != nil {
		return NewResult{}, err
	}

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return NewResult{}, fmt.Errorf("load lock.json: %w", err)
	}

	preSnap, err := CaptureStoreSnapshot(opts.HomeDir, opts.Name, lf, false)
	if err != nil {
		return NewResult{}, err
	}

	if preSnap.OnDisk || preSnap.InLock {
		return NewResult{}, &SkillExistsError{
			Skill:        opts.Name,
			ExistingKind: preSnap.LockEntry.Kind,
		}
	}

	if opts.DryRun {
		return buildNewDryRun(ctx, opts)
	}

	return executeNew(ctx, opts, preSnap)
}

// buildNewDryRun previews scaffolding and optional project enablement without
// mutating disk.
func buildNewDryRun(ctx context.Context, opts NewOptions) (NewResult, error) {
	storePath := SkillStorePath(opts.HomeDir, opts.Name)
	skillMDPath := filepath.Join(storePath, skillMDFilename)

	res := NewResult{
		Skill:       opts.Name,
		StorePath:   storePath,
		SkillMDPath: skillMDPath,
		DryRun:      true,
		Actions: []Action{
			{
				Kind:   actionKindCreate,
				Target: skillMDPath,
				Detail: fmt.Sprintf("scaffold authored skill %q", opts.Name),
			},
			{
				Kind:   actionKindUpdate,
				Target: LockFilePath(opts.HomeDir),
				Detail: fmt.Sprintf("record authored skill %q in lock.json", opts.Name),
			},
		},
		Warnings: []string{},
	}

	outcome, err := applyOptionalEnable(ctx, optionalEnableRequest{
		HomeDir:     opts.HomeDir,
		ProjectRoot: opts.ProjectRoot,
		SkillName:   opts.Name,
		Kind:        schema.KindAuthored,
		Enable:      opts.Enable,
		DryRun:      true,
		Now:         resolveNow(opts.Now),
	})
	if err != nil {
		return NewResult{}, err
	}

	res.Enabled = outcome.Enabled
	res.EnableResult = outcome.Result
	res.OutsideProjectHint = outcome.OutsideHint

	return res, nil
}

// executeNew stages the scaffolded SKILL.md, commits it via SwapStoreEntry
// under the library lock, and optionally enables it in opts.ProjectRoot.
func executeNew(ctx context.Context, opts NewOptions, preSnap StoreSnapshot) (NewResult, error) {
	stage, err := NewStageDir(opts.HomeDir)
	if err != nil {
		return NewResult{}, err
	}

	defer func() {
		_ = stage.Cleanup()
	}()

	scaffold := skill.RenderScaffold(opts.Name, opts.Description)

	stagedSkillMD := filepath.Join(stage.Path, skillMDFilename)
	if err := fsx.WriteFileAtomic(stagedSkillMD, []byte(scaffold), skillFilePerm, false); err != nil {
		return NewResult{}, fmt.Errorf("write staged SKILL.md: %w", err)
	}

	contentHash, err := fsx.HashSkillDir(stage.Path)
	if err != nil {
		return NewResult{}, fmt.Errorf("hash staged skill %q: %w", opts.Name, err)
	}

	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "new")
	if err != nil {
		return NewResult{}, err
	}

	defer func() {
		_ = lock.Unlock()
	}()

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return NewResult{}, fmt.Errorf("reload lock.json: %w", err)
	}

	if err := VerifyStoreSnapshot(opts.HomeDir, lf, preSnap); err != nil {
		return NewResult{}, err
	}

	now := resolveNow(opts.Now)
	ts := now.UTC().Format(time.RFC3339)

	swapReq := SwapRequest{
		HomeDir:    opts.HomeDir,
		Skill:      opts.Name,
		StagedDir:  stage.Path,
		TargetKind: schema.KindAuthored,
		NewEntry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: contentHash,
			InstalledAt: ts,
			UpdatedAt:   ts,
		},
		Now: now,
	}
	if _, err := SwapStoreEntry(swapReq, lf); err != nil {
		return NewResult{}, err
	}

	storePath := SkillStorePath(opts.HomeDir, opts.Name)
	skillMDPath := filepath.Join(storePath, skillMDFilename)

	res := NewResult{
		Skill:       opts.Name,
		StorePath:   storePath,
		SkillMDPath: skillMDPath,
		ContentHash: contentHash,
		Actions: []Action{
			{
				Kind:   actionKindCreate,
				Target: skillMDPath,
				Detail: fmt.Sprintf("scaffolded authored skill %q", opts.Name),
			},
			{
				Kind:   actionKindUpdate,
				Target: LockFilePath(opts.HomeDir),
				Detail: fmt.Sprintf("recorded authored skill %q in lock.json", opts.Name),
			},
		},
		Warnings: []string{},
	}

	outcome, err := applyOptionalEnable(ctx, optionalEnableRequest{
		HomeDir:     opts.HomeDir,
		ProjectRoot: opts.ProjectRoot,
		SkillName:   opts.Name,
		Kind:        schema.KindAuthored,
		Enable:      opts.Enable,
		DryRun:      false,
		Now:         now,
	})
	if err != nil {
		return NewResult{}, fmt.Errorf("skill %q was created in store, but enabling it failed (run 'ars enable %s'): %w", opts.Name, opts.Name, err)
	}

	res.Enabled = outcome.Enabled
	res.EnableResult = outcome.Result
	res.OutsideProjectHint = outcome.OutsideHint

	return res, nil
}

// Link registers an external local skill directory as a linked symlink under
// <homeDir>/store/<name>. Re-linking the exact same canonical path is an
// idempotent no-op (still applying --enable when requested). Replacing a
// different existing store entry requires Force=true, which creates a
// link-replace backup and swaps the store entry atomically with rollback.
func Link(ctx context.Context, opts LinkOptions) (LinkResult, error) {
	if err := ctx.Err(); err != nil {
		return LinkResult{}, err
	}

	if opts.HomeDir == "" {
		return LinkResult{}, errors.New("library home directory must not be empty")
	}

	canonicalTarget, err := validateLinkSource(opts.HomeDir, opts.SourcePath)
	if err != nil {
		return LinkResult{}, err
	}

	storeName, originalName, err := resolveLinkName(canonicalTarget, opts.NameOverride)
	if err != nil {
		return LinkResult{}, err
	}

	cfg, err := preflightRestore(opts.HomeDir)
	if err != nil {
		return LinkResult{}, err
	}

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return LinkResult{}, fmt.Errorf("load lock.json: %w", err)
	}

	preSnap, err := CaptureStoreSnapshot(opts.HomeDir, storeName, lf, false)
	if err != nil {
		return LinkResult{}, err
	}

	if isSameLinkedTarget(opts.HomeDir, preSnap, canonicalTarget) {
		return handleIdempotentLink(ctx, opts, storeName, originalName, canonicalTarget, preSnap)
	}

	replacing := preSnap.OnDisk || preSnap.InLock
	if replacing && !opts.Force {
		return LinkResult{}, &SkillExistsError{
			Skill:        storeName,
			ExistingKind: preSnap.LockEntry.Kind,
			AllowForce:   true,
		}
	}

	if opts.DryRun {
		return buildLinkDryRun(ctx, opts, storeName, originalName, canonicalTarget, replacing, cfg)
	}

	return executeLink(ctx, opts, storeName, originalName, canonicalTarget, preSnap, cfg)
}

// validateLinkSource verifies that sourcePath exists, is a directory containing
// a regular SKILL.md, and does not resolve inside <homeDir>/store.
func validateLinkSource(homeDir, sourcePath string) (string, error) {
	if strings.TrimSpace(sourcePath) == "" {
		return "", &LinkTargetError{
			Path:   sourcePath,
			Reason: "path cannot be empty",
			Hint:   "pass a local skill directory containing SKILL.md",
		}
	}

	info, err := os.Stat(sourcePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &LinkTargetError{
				Path:   sourcePath,
				Reason: "directory does not exist",
			}
		}

		return "", fmt.Errorf("stat link target %q: %w", sourcePath, err)
	}

	if !info.IsDir() {
		return "", &LinkTargetError{
			Path:   sourcePath,
			Reason: "path is not a directory",
			Hint:   "pass a skill directory containing SKILL.md",
		}
	}

	skillMDPath := filepath.Join(sourcePath, skillMDFilename)

	mdInfo, err := os.Stat(skillMDPath)
	if err != nil || !mdInfo.Mode().IsRegular() {
		return "", &LinkTargetError{
			Path:   sourcePath,
			Reason: "directory does not contain SKILL.md",
			Hint:   "add a SKILL.md file or run 'ars new <name>' to scaffold one",
		}
	}

	canonicalTarget, err := project.CanonicalRoot(sourcePath)
	if err != nil {
		return "", fmt.Errorf("canonicalize link target %q: %w", sourcePath, err)
	}

	canonicalStore, err := project.CanonicalStoreDir(homeDir)
	if err != nil {
		return "", fmt.Errorf("canonicalize store dir: %w", err)
	}

	if isPathWithin(canonicalTarget, canonicalStore) {
		return "", &LinkTargetError{
			Path:   sourcePath,
			Reason: "cannot link a directory inside the ars store",
			Hint:   "link an external working directory outside ~/.ars/store/",
		}
	}

	return canonicalTarget, nil
}

// resolveLinkName computes the normalized store name and optional originalName
// for a linked directory.
func resolveLinkName(canonicalTarget, nameOverride string) (string, string, error) {
	dirBase := filepath.Base(canonicalTarget)

	var storeName string

	if nameOverride != "" {
		if err := naming.ValidateSkillName(nameOverride); err != nil {
			return "", "", &InvalidSkillNameError{Name: nameOverride, Err: err}
		}

		storeName = nameOverride
	} else {
		normalized, err := naming.NormalizeSkillName(dirBase)
		if err != nil {
			return "", "", &InvalidSkillNameError{Name: dirBase, Err: err}
		}

		storeName = normalized
	}

	originalName := ""
	if storeName != dirBase {
		originalName = dirBase
	}

	return storeName, originalName, nil
}

// isSameLinkedTarget reports whether snap is already a linked symlink pointing
// to canonicalTarget.
func isSameLinkedTarget(homeDir string, snap StoreSnapshot, canonicalTarget string) bool {
	if !snap.OnDisk || !snap.IsSymlink || !snap.InLock || snap.LockEntry.Kind != schema.KindLinked {
		return false
	}

	target := snap.LinkTarget
	if !filepath.IsAbs(target) {
		target = filepath.Join(StoreDir(homeDir), target)
	}

	resolved, err := project.CanonicalRoot(target)
	if err != nil {
		return target == canonicalTarget
	}

	return resolved == canonicalTarget
}

// handleIdempotentLink handles re-linking a skill that already points to the
// exact same canonical directory, still applying --enable when requested.
func handleIdempotentLink(
	ctx context.Context,
	opts LinkOptions,
	storeName, originalName, canonicalTarget string,
	preSnap StoreSnapshot,
) (LinkResult, error) {
	res := LinkResult{
		Skill:            storeName,
		StorePath:        SkillStorePath(opts.HomeDir, storeName),
		TargetPath:       canonicalTarget,
		OriginalName:     originalName,
		Idempotent:       true,
		DryRun:           opts.DryRun,
		AffectedProjects: []string{},
		Actions: []Action{
			{
				Kind:   actionKindNoop,
				Target: SkillStorePath(opts.HomeDir, storeName),
				Detail: fmt.Sprintf("skill %q is already linked to %s", storeName, canonicalTarget),
			},
		},
		Warnings: []string{},
	}

	if !opts.Enable {
		return res, nil
	}

	if opts.ProjectRoot == "" {
		res.OutsideProjectHint = outsideProjectEnableHint(storeName)

		return res, nil
	}

	now := resolveNow(opts.Now)
	if opts.DryRun {
		enableRes, err := previewEnableSkill(ctx, opts.HomeDir, opts.ProjectRoot, storeName, schema.KindLinked, now)
		if err != nil {
			return LinkResult{}, err
		}

		res.Enabled = true
		res.EnableResult = &enableRes

		return res, nil
	}

	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "link")
	if err != nil {
		return LinkResult{}, err
	}

	defer func() {
		_ = lock.Unlock()
	}()

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return LinkResult{}, fmt.Errorf("reload lock.json: %w", err)
	}

	if err := VerifyStoreSnapshot(opts.HomeDir, lf, preSnap); err != nil {
		return LinkResult{}, err
	}

	outcome, err := applyOptionalEnable(ctx, optionalEnableRequest{
		HomeDir:     opts.HomeDir,
		ProjectRoot: opts.ProjectRoot,
		SkillName:   storeName,
		Kind:        schema.KindLinked,
		Enable:      true,
		DryRun:      false,
		Now:         now,
	})
	if err != nil {
		return LinkResult{}, err
	}

	res.Enabled = outcome.Enabled
	res.EnableResult = outcome.Result
	res.OutsideProjectHint = outcome.OutsideHint

	return res, nil
}

// buildLinkDryRun previews linking (including link-replace backup and optional
// project enablement) without mutating disk.
func buildLinkDryRun(
	ctx context.Context,
	opts LinkOptions,
	storeName, originalName, canonicalTarget string,
	replacing bool,
	cfg *schema.Config,
) (LinkResult, error) {
	storePath := SkillStorePath(opts.HomeDir, storeName)
	affected := []string{}

	if replacing {
		var err error

		affected, err = affectedProjectsStrict(opts.HomeDir, storeName, cfg)
		if err != nil {
			return LinkResult{}, err
		}
	}

	res := LinkResult{
		Skill:            storeName,
		StorePath:        storePath,
		TargetPath:       canonicalTarget,
		OriginalName:     originalName,
		Replaced:         replacing,
		DryRun:           true,
		AffectedProjects: affected,
		Actions:          buildLinkActions(opts.HomeDir, storeName, storePath, canonicalTarget, replacing, "", true),
		Warnings:         []string{},
	}

	outcome, err := applyOptionalEnable(ctx, optionalEnableRequest{
		HomeDir:     opts.HomeDir,
		ProjectRoot: opts.ProjectRoot,
		SkillName:   storeName,
		Kind:        schema.KindLinked,
		Enable:      opts.Enable,
		DryRun:      true,
		Now:         resolveNow(opts.Now),
	})
	if err != nil {
		return LinkResult{}, err
	}

	res.Enabled = outcome.Enabled
	res.EnableResult = outcome.Result
	res.OutsideProjectHint = outcome.OutsideHint

	return res, nil
}

// executeLink acquires the library lock, verifies the snapshot, executes the
// two-step store swap (with link-replace backup if replacing), and optionally
// enables the skill in opts.ProjectRoot.
func executeLink(
	ctx context.Context,
	opts LinkOptions,
	storeName, originalName, canonicalTarget string,
	preSnap StoreSnapshot,
	cfg *schema.Config,
) (LinkResult, error) {
	lock, err := AcquireLibraryLock(ctx, opts.HomeDir, "link")
	if err != nil {
		return LinkResult{}, err
	}

	defer func() {
		_ = lock.Unlock()
	}()

	lf, err := schema.LoadLockFile(LockFilePath(opts.HomeDir))
	if err != nil {
		return LinkResult{}, fmt.Errorf("reload lock.json: %w", err)
	}

	if err := VerifyStoreSnapshot(opts.HomeDir, lf, preSnap); err != nil {
		return LinkResult{}, err
	}

	replacing := preSnap.OnDisk || preSnap.InLock
	now := resolveNow(opts.Now)

	affected := []string{}
	if replacing {
		affected, err = affectedProjectsStrict(opts.HomeDir, storeName, cfg)
		if err != nil {
			return LinkResult{}, err
		}
	}

	swapRes, err := swapLinkedEntry(opts.HomeDir, storeName, originalName, canonicalTarget, preSnap, replacing, now, lf)
	if err != nil {
		return LinkResult{}, err
	}

	storePath := SkillStorePath(opts.HomeDir, storeName)
	res := LinkResult{
		Skill:            storeName,
		StorePath:        storePath,
		TargetPath:       canonicalTarget,
		OriginalName:     originalName,
		Replaced:         replacing,
		BackupTimestamp:  swapRes.BackupTimestamp,
		AffectedProjects: affected,
		Actions:          buildLinkActions(opts.HomeDir, storeName, storePath, canonicalTarget, replacing, swapRes.BackupTimestamp, false),
		Warnings:         append([]string{}, swapRes.Warnings...),
	}

	outcome, err := applyOptionalEnable(ctx, optionalEnableRequest{
		HomeDir:     opts.HomeDir,
		ProjectRoot: opts.ProjectRoot,
		SkillName:   storeName,
		Kind:        schema.KindLinked,
		Enable:      opts.Enable,
		DryRun:      false,
		Now:         now,
	})
	if err != nil {
		backupNote := ""
		if swapRes.BackupTimestamp != "" {
			backupNote = fmt.Sprintf(" (backup %s saved)", swapRes.BackupTimestamp)
		}

		return LinkResult{}, fmt.Errorf(
			"skill %q was linked in store%s, but enabling it failed (run 'ars enable %s'): %w",
			storeName,
			backupNote,
			storeName,
			err,
		)
	}

	res.Enabled = outcome.Enabled
	res.EnableResult = outcome.Result
	res.OutsideProjectHint = outcome.OutsideHint

	return res, nil
}

// swapLinkedEntry builds the SwapRequest for Link and executes SwapStoreEntry.
func swapLinkedEntry(
	homeDir, storeName, originalName, canonicalTarget string,
	preSnap StoreSnapshot,
	replacing bool,
	now time.Time,
	lf *schema.LockFile,
) (SwapResult, error) {
	swapReq := SwapRequest{
		HomeDir:    homeDir,
		Skill:      storeName,
		LinkTarget: canonicalTarget,
		TargetKind: schema.KindLinked,
		NewEntry: schema.LockEntry{
			Kind:         schema.KindLinked,
			Path:         canonicalTarget,
			OriginalName: originalName,
			InstalledAt:  now.UTC().Format(time.RFC3339),
		},
		Now: now,
	}

	if replacing {
		swapReq.BackupReason = schema.ReasonLinkReplace

		if preSnap.InLock {
			existing := preSnap.LockEntry
			swapReq.ExistingEntry = &existing
		}
	}

	return SwapStoreEntry(swapReq, lf)
}

// buildLinkActions builds planned or applied action records for Link.
func buildLinkActions(
	homeDir, storeName, storePath, canonicalTarget string,
	replacing bool,
	backupTS string,
	dryRun bool,
) []Action {
	actions := make([]Action, 0, 3)

	if dryRun && replacing {
		actions = append(actions, Action{
			Kind:   actionKindBackup,
			Target: storeName,
			Detail: fmt.Sprintf("back up existing %q (reason: %s)", storeName, schema.ReasonLinkReplace),
		})
	} else if backupTS != "" {
		actions = append(actions, Action{
			Kind:   actionKindBackup,
			Target: storeName,
			Detail: fmt.Sprintf("saved %s backup %s", schema.ReasonLinkReplace, backupTS),
		})
	}

	linkVerb := "linked"
	if dryRun {
		linkVerb = "link"
	}

	lockVerb := "recorded"
	if dryRun {
		lockVerb = "record"
	}

	actions = append(actions,
		Action{
			Kind:   actionKindLink,
			Target: storePath,
			Detail: fmt.Sprintf("%s %s -> %s", linkVerb, storePath, canonicalTarget),
		},
		Action{
			Kind:   actionKindUpdate,
			Target: LockFilePath(homeDir),
			Detail: fmt.Sprintf("%s linked skill %q in lock.json", lockVerb, storeName),
		},
	)

	return actions
}

// Path resolves canonical absolute paths for the library home (when skills is
// empty) or for every requested skill. All requested skills and linked targets
// are validated up front before returning so callers never emit partial output
// on error.
func Path(homeDir string, skills []string) ([]string, error) {
	if homeDir == "" {
		return nil, errors.New("library home directory must not be empty")
	}

	if len(skills) == 0 {
		canonicalHome, err := project.CanonicalRoot(homeDir)
		if err != nil {
			return nil, fmt.Errorf("canonicalize library home %q: %w", homeDir, err)
		}

		return []string{canonicalHome}, nil
	}

	knownNames, err := StoreSkillNames(homeDir)
	if err != nil {
		return nil, err
	}

	resolved := make([]string, 0, len(skills))

	for _, name := range skills {
		if err := naming.ValidateSkillName(name); err != nil {
			return nil, &InvalidSkillNameError{Name: name, Err: err}
		}

		p, err := resolveSkillPath(homeDir, name, knownNames)
		if err != nil {
			return nil, err
		}

		resolved = append(resolved, p)
	}

	return resolved, nil
}

// resolveSkillPath resolves a single store skill to its canonical absolute
// directory path, returning *SkillNotFoundError on missing skills and
// *DanglingLinkError on broken linked targets.
func resolveSkillPath(homeDir, name string, knownNames []string) (string, error) {
	storePath := SkillStorePath(homeDir, name)

	info, err := os.Lstat(storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &SkillNotFoundError{
				Skill:       name,
				Suggestions: suggestOtherSkills(name, knownNames),
			}
		}

		return "", fmt.Errorf("stat store entry %q: %w", storePath, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return resolveLinkedSkillPath(name, storePath)
	}

	if !info.IsDir() {
		return "", fmt.Errorf("store entry %q is not a directory; run 'ars doctor' to inspect", storePath)
	}

	canonical, err := project.CanonicalRoot(storePath)
	if err != nil {
		return "", fmt.Errorf("canonicalize store path %q: %w", storePath, err)
	}

	return canonical, nil
}

// resolveLinkedSkillPath dereferences a linked store symlink and validates that
// its target exists and is a directory.
func resolveLinkedSkillPath(name, storePath string) (string, error) {
	linkTarget, err := os.Readlink(storePath)
	if err != nil {
		return "", fmt.Errorf("read symlink %q: %w", storePath, err)
	}

	evalPath, evalErr := filepath.EvalSymlinks(storePath)
	if evalErr != nil {
		if errors.Is(evalErr, os.ErrNotExist) {
			return "", &DanglingLinkError{Skill: name, Target: linkTarget}
		}

		return "", fmt.Errorf("resolve linked skill %q: %w", name, evalErr)
	}

	targetInfo, statErr := os.Stat(evalPath)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return "", &DanglingLinkError{Skill: name, Target: linkTarget}
		}

		return "", fmt.Errorf("stat linked target %q: %w", evalPath, statErr)
	}

	if !targetInfo.IsDir() {
		return "", &DanglingLinkError{Skill: name, Target: linkTarget, Reason: "points to non-directory target"}
	}

	return filepath.Clean(evalPath), nil
}

// optionalEnableRequest holds parameters for enabling or previewing a newly
// created or linked skill inside an optional project root.
type optionalEnableRequest struct {
	HomeDir     string
	ProjectRoot string
	SkillName   string
	Kind        schema.SkillKind
	Enable      bool
	DryRun      bool
	Now         time.Time
}

// optionalEnableOutcome reports the result of applyOptionalEnable.
type optionalEnableOutcome struct {
	Enabled     bool
	Result      *project.ActivateResult
	OutsideHint string
}

// applyOptionalEnable executes or previews project.Enable when req.Enable is
// true, or returns OutsideHint when outside a project.
func applyOptionalEnable(ctx context.Context, req optionalEnableRequest) (optionalEnableOutcome, error) {
	if !req.Enable {
		return optionalEnableOutcome{}, nil
	}

	if req.ProjectRoot == "" {
		return optionalEnableOutcome{
			OutsideHint: outsideProjectEnableHint(req.SkillName),
		}, nil
	}

	var (
		enableRes project.ActivateResult
		err       error
	)

	if req.DryRun {
		enableRes, err = previewEnableSkill(ctx, req.HomeDir, req.ProjectRoot, req.SkillName, req.Kind, req.Now)
	} else {
		enableRes, err = project.Enable(ctx, project.ActivateOptions{
			HomeDir:     req.HomeDir,
			ProjectRoot: req.ProjectRoot,
			Skills:      []string{req.SkillName},
			Now:         req.Now,
		})
	}

	if err != nil {
		return optionalEnableOutcome{}, err
	}

	return optionalEnableOutcome{
		Enabled: true,
		Result:  &enableRes,
	}, nil
}

// previewEnableSkill runs project.Enable in DryRun mode. When the skill does
// not yet exist in the store (e.g. during "new --enable --dry-run"), it still
// inspects project targets for unmanaged conflicts and planned symlink actions.
func previewEnableSkill(
	ctx context.Context,
	homeDir, projectRoot, skillName string,
	kind schema.SkillKind,
	now time.Time,
) (project.ActivateResult, error) {
	opts := project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Skills:      []string{skillName},
		DryRun:      true,
		Now:         now,
	}

	res, err := project.Enable(ctx, opts)
	if err != nil {
		if _, isAllUnknown := errors.AsType[*project.AllUnknownActivateError](err); isAllUnknown {
			return synthesizeUninstalledEnablePreview(homeDir, projectRoot, skillName, kind)
		}

		return project.ActivateResult{}, err
	}

	return res, nil
}

// synthesizeUninstalledEnablePreview inspects project targets for unmanaged
// conflicts when dry-running enable for a skill that has not been written to
// the store yet.
func synthesizeUninstalledEnablePreview(
	homeDir, projectRoot, skillName string,
	kind schema.SkillKind,
) (project.ActivateResult, error) {
	m, err := schema.LoadManifest(filepath.Join(projectRoot, project.ManifestFilename))
	if err != nil {
		return project.ActivateResult{}, fmt.Errorf("load %s: %w", project.ManifestFilename, err)
	}

	storeDir, err := project.CanonicalStoreDir(homeDir)
	if err != nil {
		return project.ActivateResult{}, err
	}

	preview := project.ActivateResult{
		EnabledSkills: []string{skillName},
		PortabilityNotes: []project.PortabilityNote{
			{Skill: skillName, Kind: kind},
		},
	}

	destPath := filepath.Join(storeDir, skillName)
	for _, target := range m.Targets {
		linkPath := filepath.Join(projectRoot, filepath.FromSlash(target), skillName)

		entryKind, _, classifyErr := fsx.ClassifyTargetEntry(linkPath, storeDir)
		if classifyErr != nil {
			return project.ActivateResult{}, fmt.Errorf("inspect target %s/%s: %w", target, skillName, classifyErr)
		}

		switch entryKind {
		case fsx.EntryUnmanagedDir, fsx.EntryUnmanagedFile, fsx.EntryUnmanagedSymlink:
			preview.Conflicts = append(preview.Conflicts, project.SymlinkConflict{
				Target:    target,
				Skill:     skillName,
				LinkPath:  linkPath,
				EntryKind: entryKind,
				Hint:      "remove or move the unmanaged entry, or run 'ars import' to adopt it",
			})
		case fsx.EntryMissing, fsx.EntryManaged, fsx.EntryManagedWrongDest, fsx.EntryManagedDangling:
			preview.Actions = append(preview.Actions, project.SymlinkAction{
				Kind:     actionKindLink,
				Target:   target,
				Skill:    skillName,
				LinkPath: linkPath,
				DestPath: destPath,
				Detail:   fmt.Sprintf("link %s/%s -> %s", target, skillName, destPath),
			})
		}
	}

	return preview, nil
}

// suggestOtherSkills returns fuzzy suggestions excluding exact self-matches
// (e.g. when a skill is listed in lock.json but missing on disk).
func suggestOtherSkills(name string, knownNames []string) []string {
	candidates := make([]string, 0, len(knownNames))
	for _, k := range knownNames {
		if k != name {
			candidates = append(candidates, k)
		}
	}

	return naming.Suggest(name, candidates, 3)
}

// isPathWithin reports whether target equals base or is a descendant of base.
func isPathWithin(target, base string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}

	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// outsideProjectEnableHint returns the standard hint when --enable is passed
// outside an initialized project.
func outsideProjectEnableHint(skillName string) string {
	return fmt.Sprintf("Run 'ars init && ars enable %s'", skillName)
}

// resolveNow returns the current UTC time from nowFn, or time.Now().UTC() when
// nowFn is nil.
func resolveNow(nowFn func() time.Time) time.Time {
	if nowFn != nil {
		return nowFn().UTC()
	}

	return time.Now().UTC()
}
