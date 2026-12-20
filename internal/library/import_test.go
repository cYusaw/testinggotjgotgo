package library_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

const testSecondaryTarget = ".codex/skills"

func writeTestSkillDir(t *testing.T, dir, name, body string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}

	content := "---\nname: " + name + "\ndescription: Test skill " + name + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test helper runs fixed git binary
	cmd.Dir = dir

	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func initTestProject(t *testing.T, homeDir, projDir string, targets []string) {
	t.Helper()

	lock, err := storelock.Acquire(t.Context(), homeDir, "test-init")
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}

	defer func() { _ = lock.Unlock() }()

	_, err = project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		DirFlag: projDir,
		Targets: targets,
		Now:     time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("project.Init: %v", err)
	}
}

func TestImportCopyModeAndEnable(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	srcRoot := t.TempDir()
	skillDir := filepath.Join(srcRoot, "code-review")
	writeTestSkillDir(t, skillDir, "code-review", "Review code carefully.")

	res, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir: homeDir,
		Path:    skillDir,
		Enable:  true,
		Cwd:     srcRoot,
	})
	if err != nil {
		t.Fatalf("Import failed: %v", err)
	}

	if len(res.Skills) != 1 || res.Skills[0].Status != library.ImportStatusImported {
		t.Fatalf("unexpected skills result: %+v", res.Skills)
	}

	if res.OutsideProjectHint != "" {
		t.Fatalf("library.Import must not set OutsideProjectHint directly, got %q", res.OutsideProjectHint)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}

	entry, ok := lf.Skills["code-review"]
	if !ok {
		t.Fatal("expected code-review in lock.json")
	}

	if entry.Kind != schema.KindLocal || entry.SourcePath == "" || entry.ContentHash == "" {
		t.Fatalf("unexpected lock entry: %+v", entry)
	}
}

func TestImportLiveHashDeduplication(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initTestProject(t, homeDir, projDir, []string{schema.DefaultTarget})

	srcA := filepath.Join(t.TempDir(), "alpha")
	writeTestSkillDir(t, srcA, "alpha", "Original body")

	if _, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir: homeDir,
		Path:    srcA,
	}); err != nil {
		t.Fatalf("initial import failed: %v", err)
	}

	// Simulate an IDE edit directly inside the store copy so lock.json hash is stale.
	editedContent := "---\nname: alpha\ndescription: Test skill alpha\n---\n\nEdited in IDE\n"
	writeRawSkillMD(t, library.SkillStorePath(homeDir, "alpha"), editedContent)

	t.Run("outside move deduplicates to existing store name", func(t *testing.T) {
		t.Parallel()

		srcB := filepath.Join(t.TempDir(), "beta")
		writeRawSkillMD(t, srcB, editedContent)

		res, err := library.Import(t.Context(), library.ImportOptions{
			HomeDir:     homeDir,
			Path:        srcB,
			Enable:      true,
			ProjectRoot: projDir,
		})
		if err != nil {
			t.Fatalf("dedup import failed: %v", err)
		}

		if len(res.Skills) != 1 || res.Skills[0].Status != library.ImportStatusDeduplicated || res.Skills[0].Skill != "alpha" {
			t.Fatalf("expected deduplication to alpha, got %+v", res.Skills)
		}

		if res.Enabled {
			t.Fatal("library.Import must not enable directly")
		}
	})

	t.Run("under move keeps distinct name instead of silently renaming", func(t *testing.T) {
		t.Parallel()

		gammaDir := filepath.Join(projDir, schema.DefaultTarget, "gamma")
		writeRawSkillMD(t, gammaDir, editedContent)

		moveRes, err := library.Import(t.Context(), library.ImportOptions{
			HomeDir:     homeDir,
			Path:        gammaDir,
			Move:        true,
			ProjectOps:  testImportProjectOps(),
			ProjectRoot: projDir,
			Yes:         true,
		})
		if err != nil {
			t.Fatalf("move import failed: %v", err)
		}

		if len(moveRes.Skills) != 1 || moveRes.Skills[0].Status != library.ImportStatusImported || moveRes.Skills[0].Skill != "gamma" {
			t.Fatalf("expected move import to keep name gamma, got %+v", moveRes.Skills)
		}

		kind, _, err := fsx.ClassifyTargetEntry(gammaDir, library.StoreDir(homeDir))
		if err != nil || kind != fsx.EntryManaged {
			t.Fatalf("expected managed symlink at %s, got kind=%v err=%v", gammaDir, kind, err)
		}
	})
}

func writeRawSkillMD(t *testing.T, dir, content string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func TestImportMoveGitTrackedGuardAndOmitSourcePath(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	runGit(t, projDir, "init")
	initTestProject(t, homeDir, projDir, []string{schema.DefaultTarget, testSecondaryTarget})

	skillDir := filepath.Join(projDir, schema.DefaultTarget, "tracked-skill")
	writeTestSkillDir(t, skillDir, "tracked-skill", "Committed skill body.")
	runGit(t, projDir, "add", filepath.Join(schema.DefaultTarget, "tracked-skill"))
	runGit(t, projDir, "commit", "-m", "add tracked skill")

	targetPath := filepath.Join(projDir, schema.DefaultTarget)

	// Non-TTY without --yes or --force must fail with GitTrackedConfirmError and zero mutations.
	_, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:     homeDir,
		Path:        targetPath,
		Move:        true,
		ProjectOps:  testImportProjectOps(),
		ProjectRoot: projDir,
	})

	gtErr, ok := errors.AsType[*library.GitTrackedConfirmError](err)
	if !ok || len(gtErr.TrackedPaths) == 0 {
		t.Fatalf("expected GitTrackedConfirmError with tracked paths, got %v", err)
	}

	if _, statErr := os.Lstat(library.SkillStorePath(homeDir, "tracked-skill")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("expected zero store mutations when Git-tracked confirmation fails")
	}

	// With --yes: moves into store, omits sourcePath, replaces with managed symlink, links all targets.
	res, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:     homeDir,
		Path:        targetPath,
		Move:        true,
		ProjectOps:  testImportProjectOps(),
		Yes:         true,
		ProjectRoot: projDir,
	})
	if err != nil {
		t.Fatalf("move import with --yes failed: %v", err)
	}

	if len(res.Skills) != 1 || res.Skills[0].Skill != "tracked-skill" {
		t.Fatalf("unexpected move result: %+v", res.Skills)
	}

	assertMovedSkillState(t, homeDir, projDir, "tracked-skill", []string{schema.DefaultTarget, testSecondaryTarget})

	// Re-importing the same target directory skips managed symlinks cleanly as no-op.
	resAgain, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:     homeDir,
		Path:        targetPath,
		Move:        true,
		ProjectOps:  testImportProjectOps(),
		Yes:         true,
		ProjectRoot: projDir,
	})
	if err != nil || len(resAgain.Skills) != 0 {
		t.Fatalf("re-import of managed symlinks should be no-op, got skills=%+v err=%v", resAgain.Skills, err)
	}
}

func assertMovedSkillState(t *testing.T, homeDir, projDir, skill string, targets []string) {
	t.Helper()

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}

	if lf.Skills[skill].SourcePath != "" {
		t.Fatalf("expected empty sourcePath on --move, got %q", lf.Skills[skill].SourcePath)
	}

	for _, target := range targets {
		linkPath := filepath.Join(projDir, target, skill)

		kind, _, classErr := fsx.ClassifyTargetEntry(linkPath, library.StoreDir(homeDir))
		if classErr != nil || kind != fsx.EntryManaged {
			t.Fatalf("expected managed symlink at %s, got kind=%v err=%v", linkPath, kind, classErr)
		}
	}
}

func TestImportConflictModesAndLinkedReplaceSafety(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initTestProject(t, homeDir, projDir, []string{schema.DefaultTarget})

	extDir := filepath.Join(t.TempDir(), "my-skill")
	writeTestSkillDir(t, extDir, "my-skill", "External linked content v1")

	if _, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:     homeDir,
		SourcePath:  extDir,
		ProjectRoot: projDir,
		Enable:      true,
	}); err != nil {
		t.Fatalf("library.Link failed: %v", err)
	}

	if _, err := project.Enable(t.Context(), project.ActivateOptions{HomeDir: homeDir, ProjectRoot: projDir, Skills: []string{"my-skill"}}); err != nil {
		t.Fatalf("project.Enable failed: %v", err)
	}

	conflictDirV2 := filepath.Join(t.TempDir(), "my-skill")
	writeTestSkillDir(t, conflictDirV2, "my-skill", "Different local content v2")

	skipRes, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:    homeDir,
		Path:       conflictDirV2,
		OnConflict: library.ConflictSkip,
	})
	if err != nil || skipRes.SkippedCount != 1 {
		t.Fatalf("expected SkippedCount=1, got %+v err=%v", skipRes, err)
	}

	renameRes, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:    homeDir,
		Path:       conflictDirV2,
		OnConflict: library.ConflictRename,
	})
	if err != nil {
		t.Fatalf("rename import failed: %v", err)
	}

	if len(renameRes.Skills) != 1 || renameRes.Skills[0].Skill != "my-skill-2" || renameRes.Skills[0].OriginalName != "my-skill" {
		t.Fatalf("unexpected rename result: %+v", renameRes.Skills)
	}

	conflictDirV3 := filepath.Join(t.TempDir(), "my-skill")
	writeTestSkillDir(t, conflictDirV3, "my-skill", "Different local content v3")

	replaceRes, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:     homeDir,
		Path:        conflictDirV3,
		OnConflict:  library.ConflictReplace,
		ProjectRefs: library.ProjectRefs{PreflightRegistry: project.PreflightRegistry, ReferencingProjects: project.ReferencingProjects, ReferencingProjectsWithStale: project.ReferencingProjectsWithStale},
	})
	if err != nil {
		t.Fatalf("replace import failed: %v", err)
	}

	assertLinkedReplaceResult(t, homeDir, extDir, replaceRes)
}

func assertLinkedReplaceResult(t *testing.T, homeDir, extDir string, replaceRes library.ImportResult) {
	t.Helper()

	if len(replaceRes.Skills) != 1 || replaceRes.Skills[0].Status != library.ImportStatusReplaced {
		t.Fatalf("unexpected replace result: %+v", replaceRes.Skills)
	}

	if replaceRes.Skills[0].BackupTimestamp == "" || len(replaceRes.Skills[0].AffectedProjects) != 1 {
		t.Fatalf("expected backup timestamp and 1 affected project, got %+v", replaceRes.Skills[0])
	}

	extData, err := os.ReadFile(filepath.Join(extDir, "SKILL.md")) //nolint:gosec // test temp dir path
	if err != nil || len(extData) == 0 {
		t.Fatalf("external linked directory must remain intact: %v", err)
	}

	backups, _, err := library.ListBackups(homeDir, "my-skill")
	if err != nil || len(backups) == 0 || backups[0].Reason != schema.ReasonImportReplace {
		t.Fatalf("expected import-replace backup, got %+v err=%v", backups, err)
	}
}

func TestImportMoveOutsideTargetRejected(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initTestProject(t, homeDir, projDir, []string{schema.DefaultTarget})

	outsideSkill := filepath.Join(projDir, "other-dir", "foo")
	writeTestSkillDir(t, outsideSkill, "foo", "Outside target")

	_, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:     homeDir,
		Path:        outsideSkill,
		Move:        true,
		ProjectOps:  testImportProjectOps(),
		ProjectRoot: projDir,
	})
	if _, ok := errors.AsType[*library.ImportMoveOutsideTargetError](err); !ok {
		t.Fatalf("expected ImportMoveOutsideTargetError, got %v", err)
	}
}

func TestImportDryRunZeroMutations(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	src := filepath.Join(t.TempDir(), "dry-skill")
	writeTestSkillDir(t, src, "dry-skill", "Dry run body")

	res, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir: homeDir,
		Path:    src,
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("dry-run import failed: %v", err)
	}

	if !res.DryRun || len(res.Actions) == 0 {
		t.Fatalf("expected dry-run actions, got %+v", res)
	}

	if _, err := os.Lstat(library.SkillStorePath(homeDir, "dry-skill")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("dry-run must not write to store")
	}
}

func TestImportInvalidPathReturnsTypedError(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	missing := filepath.Join(t.TempDir(), "does-not-exist")

	regFile := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(regFile, []byte("hi"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	brokenLink := filepath.Join(t.TempDir(), "broken")
	if err := os.Symlink(missing, brokenLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "missing", path: missing},
		{name: "regular file", path: regFile},
		{name: "broken symlink", path: brokenLink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := library.Import(t.Context(), library.ImportOptions{
				HomeDir: homeDir,
				Path:    tc.path,
			})
			if _, ok := errors.AsType[*library.ImportPathError](err); !ok {
				t.Fatalf("expected ImportPathError for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestImportDuplicateRenameTargetRejected(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	src1 := filepath.Join(t.TempDir(), "dup-skill")
	writeTestSkillDir(t, src1, "dup-skill", "v1")

	if _, err := library.Import(t.Context(), library.ImportOptions{HomeDir: homeDir, Path: src1}); err != nil {
		t.Fatalf("initial import: %v", err)
	}

	src2 := filepath.Join(t.TempDir(), "dup-skill")
	writeTestSkillDir(t, src2, "dup-skill", "v2")

	_, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir: homeDir,
		Path:    src2,
		ResolveConflict: func(_, _ string, _ schema.SkillKind, _ map[string]struct{}) (library.ConflictMode, string, error) {
			return library.ConflictRename, "dup-skill", nil
		},
	})
	if _, ok := errors.AsType[*library.DuplicateStoreNameError](err); !ok {
		t.Fatalf("expected DuplicateStoreNameError, got %v", err)
	}
}

func TestImportMoveDryRunMultiTargetLinksAndPreservesDedupKind(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	targets := []string{schema.DefaultTarget, ".codex/skills"}
	initTestProject(t, homeDir, projDir, targets)

	skillDir := filepath.Join(projDir, schema.DefaultTarget, "multi-dry")
	writeTestSkillDir(t, skillDir, "multi-dry", "Body")

	res, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:     homeDir,
		Path:        skillDir,
		Move:        true,
		ProjectOps:  testImportProjectOps(),
		DryRun:      true,
		ProjectRoot: projDir,
	})
	if err != nil {
		t.Fatalf("dry-run move failed: %v", err)
	}

	if len(res.SymlinkActions) != 2 {
		t.Fatalf("expected 2 planned symlink actions across both targets, got %+v", res.SymlinkActions)
	}

	for _, a := range res.SymlinkActions {
		if a.Kind != "link" {
			t.Fatalf("expected Kind=link in dry-run move, got %+v", a)
		}
	}
}

func TestImportMovePreflightUnwritableManifestPreservesStoreAndOriginal(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initTestProject(t, homeDir, projDir, []string{schema.DefaultTarget})

	skillDir := filepath.Join(projDir, schema.DefaultTarget, "ro-skill")
	writeTestSkillDir(t, skillDir, "ro-skill", "Original body")

	manifestPath := filepath.Join(projDir, project.ManifestFilename)
	if err := os.WriteFile(manifestPath, []byte(`{"schemaVersion":99,"targets":[".agents/skills"]}`), 0o600); err != nil {
		t.Fatalf("write v99 manifest: %v", err)
	}

	_, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir:     homeDir,
		Path:        skillDir,
		Move:        true,
		ProjectOps:  testImportProjectOps(),
		Yes:         true,
		ProjectRoot: projDir,
	})
	if err == nil {
		t.Fatal("expected error for unsupported manifest schemaVersion")
	}

	if _, statErr := os.Stat(filepath.Join(skillDir, "SKILL.md")); statErr != nil {
		t.Fatalf("original skill must remain intact after preflight failure: %v", statErr)
	}

	if _, statErr := os.Lstat(library.SkillStorePath(homeDir, "ro-skill")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("store must not be mutated when move preflight fails")
	}
}

func testImportProjectOps() library.ImportProjectOps {
	return library.ImportProjectOps{
		FindProjectRoot:           project.FindProjectRoot,
		IsNotInProject:            func(err error) bool { return errors.Is(err, project.ErrNotInProject) },
		ResolveContainedTargetDir: project.ResolveContainedTargetDir,
		ActivateImportedSkills: func(
			ctx context.Context,
			projectRoot, manifestPath, homeDir string,
			manifest *schema.Manifest,
			cfg *schema.Config,
			lf *schema.LockFile,
			skills []string,
			now time.Time,
		) (library.MoveActivationResult, error) {
			projRes, err := project.ActivateImportedSkills(ctx, projectRoot, manifestPath, homeDir, manifest, cfg, lf, skills, now)
			if err != nil {
				return library.MoveActivationResult{}, err
			}

			actions := make([]library.MoveSymlinkAction, len(projRes.SymlinkActions))
			for i, a := range projRes.SymlinkActions {
				actions[i] = library.MoveSymlinkAction{Kind: a.Kind, Target: a.Target, Skill: a.Skill, LinkPath: a.LinkPath, Detail: a.Detail}
			}

			conflicts := make([]library.MoveSymlinkConflict, len(projRes.Conflicts))
			for i, c := range projRes.Conflicts {
				conflicts[i] = library.MoveSymlinkConflict{Target: c.Target, Skill: c.Skill, LinkPath: c.LinkPath, EntryKind: c.EntryKind, Hint: c.Hint}
			}

			return library.MoveActivationResult{
				SymlinkActions:      actions,
				Conflicts:           conflicts,
				WorktreeWarning:     projRes.WorktreeWarning,
				ExcludeSkippedNoGit: projRes.ExcludeSkippedNoGit,
			}, nil
		},
	}
}
