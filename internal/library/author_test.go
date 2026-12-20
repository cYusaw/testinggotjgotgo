package library_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

const (
	testSkillMySkill = "my-skill"
	testSkillAlpha   = "alpha"
)

func TestNewScaffoldPassesStrictLint(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	now := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC)

	res, err := library.New(t.Context(), library.NewOptions{
		HomeDir:     homeDir,
		Name:        "pr-review",
		Description: "Review pull requests for correctness and style.",
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	if res.Skill != "pr-review" || res.ContentHash == "" {
		t.Fatalf("unexpected NewResult: %+v", res)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	entry, ok := lf.Skills["pr-review"]
	if !ok {
		t.Fatalf("expected pr-review in lock.json")
	}

	if entry.Kind != schema.KindAuthored || entry.ContentHash != res.ContentHash {
		t.Fatalf("unexpected lock entry: %+v", entry)
	}

	if entry.InstalledAt != now.Format(time.RFC3339) || entry.UpdatedAt != now.Format(time.RFC3339) {
		t.Fatalf("unexpected timestamps: %+v", entry)
	}

	lintRes, err := lint.Run(t.Context(), lint.Options{
		HomeDir:         homeDir,
		Skills:          []string{"pr-review"},
		LockFile:        lf,
		SingleSkillMode: true,
	})
	if err != nil {
		t.Fatalf("lint.Run() error = %v", err)
	}

	if lintRes.HasBlockingFindings(true) {
		t.Fatalf("expected scaffold to pass strict lint, got findings: %+v", lintRes.Findings)
	}
}

func TestNewRefusesExistingAndHandlesEnableOutsideProject(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	res, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    testSkillMySkill,
		Enable:  true,
	})
	if err != nil {
		t.Fatalf("New(--enable outside project) error = %v", err)
	}

	if res.OutsideProjectHint != "Run 'ars init && ars enable my-skill'" {
		t.Fatalf("OutsideProjectHint = %q, want Run 'ars init && ars enable my-skill'", res.OutsideProjectHint)
	}

	_, err = library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    testSkillMySkill,
	})

	existsErr, ok := errors.AsType[*library.SkillExistsError](err)
	if !ok {
		t.Fatalf("expected *SkillExistsError, got %v", err)
	}

	if existsErr.Skill != testSkillMySkill || existsErr.AllowForce {
		t.Fatalf("unexpected SkillExistsError: %+v", existsErr)
	}
}

func TestNewDryRunLeavesDiskUntouched(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	res, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "dry-skill",
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("New(DryRun) error = %v", err)
	}

	if !res.DryRun {
		t.Fatalf("expected DryRun=true")
	}

	if _, statErr := os.Lstat(library.SkillStorePath(homeDir, "dry-skill")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected store path not to exist after dry-run, got err=%v", statErr)
	}
}

func TestLinkValidationAndSelfLinkRejection(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	noSkillMD := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "stored-skill",
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	insideStore := library.SkillStorePath(homeDir, "stored-skill")

	cases := []struct {
		name string
		path string
	}{
		{name: "missing path", path: missingDir},
		{name: "missing SKILL.md", path: noSkillMD},
		{name: "inside store", path: insideStore},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := library.Link(t.Context(), library.LinkOptions{
				HomeDir:    homeDir,
				SourcePath: tc.path,
			})
			if _, ok := errors.AsType[*library.LinkTargetError](err); !ok {
				t.Fatalf("expected *LinkTargetError for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestLinkNormalizationIdempotenceForceBackupAndRestoreRoundTrip(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)

	seedAuthoredSkillInProject(t, homeDir, testSkillMySkill, now)

	extDir := filepath.Join(t.TempDir(), "My_Skill")
	writeExternalSkill(t, extDir, testSkillMySkill, "Linked replacement skill.")

	// Linking without --force must refuse with SkillExistsError(AllowForce=true).
	_, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: extDir,
		Now:        func() time.Time { return now.Add(time.Minute) },
	})

	existsErr, ok := errors.AsType[*library.SkillExistsError](err)
	if !ok || !existsErr.AllowForce {
		t.Fatalf("expected *SkillExistsError(AllowForce=true), got %v", err)
	}

	// Linking with --force creates a link-replace backup, swaps to symlink, and reports affected project.
	linkRes, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:     homeDir,
		SourcePath:  extDir,
		Force:       true,
		Now:         func() time.Time { return now.Add(2 * time.Minute) },
		ProjectRefs: library.ProjectRefs{PreflightRegistry: project.PreflightRegistry, ReferencingProjects: project.ReferencingProjects, ReferencingProjectsWithStale: project.ReferencingProjectsWithStale},
	})
	if err != nil {
		t.Fatalf("Link(--force) error = %v", err)
	}

	assertLinkReplaceState(t, homeDir, linkRes)
	assertIdempotentLinkAndRestore(t, homeDir, extDir, linkRes.BackupTimestamp, now)
}

func seedAuthoredSkillInProject(t *testing.T, homeDir, skillName string, now time.Time) {
	t.Helper()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir:     homeDir,
		Name:        skillName,
		Description: "Original authored skill.",
		Now:         func() time.Time { return now },
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	projDir := t.TempDir()
	if _, err := project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{".claude/skills"},
		Now:     now,
	}); err != nil {
		t.Fatalf("project.Init() error = %v", err)
	}

	lock, err := storelock.Acquire(t.Context(), homeDir, "test-enable")
	if err != nil {
		t.Fatalf("storelock.Acquire() error = %v", err)
	}

	defer func() {
		_ = lock.Unlock()
	}()

	if _, err := project.Enable(t.Context(), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{skillName},
		Now:         now,
	}); err != nil {
		t.Fatalf("project.Enable() error = %v", err)
	}
}

func assertLinkReplaceState(t *testing.T, homeDir string, linkRes library.LinkResult) {
	t.Helper()

	if !linkRes.Replaced || linkRes.BackupTimestamp == "" || linkRes.OriginalName != "My_Skill" {
		t.Fatalf("unexpected LinkResult: %+v", linkRes)
	}

	if len(linkRes.AffectedProjects) != 1 {
		t.Fatalf("expected 1 affected project, got %v", linkRes.AffectedProjects)
	}

	recs, _, err := library.ListBackups(homeDir, testSkillMySkill)
	if err != nil || len(recs) != 1 || recs[0].Reason != schema.ReasonLinkReplace {
		t.Fatalf("expected 1 link-replace backup, got recs=%+v err=%v", recs, err)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	entry := lf.Skills[testSkillMySkill]
	if entry.Kind != schema.KindLinked || entry.OriginalName != "My_Skill" || entry.ContentHash != "" || entry.UpdatedAt != "" {
		t.Fatalf("unexpected linked lock entry: %+v", entry)
	}
}

func assertIdempotentLinkAndRestore(t *testing.T, homeDir, extDir, backupTS string, now time.Time) {
	t.Helper()

	idemRes, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: extDir,
		Now:        func() time.Time { return now.Add(3 * time.Minute) },
	})
	if err != nil {
		t.Fatalf("idempotent Link() error = %v", err)
	}

	if !idemRes.Idempotent || idemRes.Replaced {
		t.Fatalf("expected idempotent no-op, got %+v", idemRes)
	}

	restoreRes, err := library.Restore(t.Context(), library.RestoreOptions{
		HomeDir:        homeDir,
		Skill:          testSkillMySkill,
		BackupSelector: backupTS,
		Now:            func() time.Time { return now.Add(4 * time.Minute) },
	})
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}

	if restoreRes.BackupKind != schema.KindAuthored {
		t.Fatalf("expected restored kind authored, got %q", restoreRes.BackupKind)
	}

	if _, statErr := os.Stat(filepath.Join(extDir, "SKILL.md")); statErr != nil {
		t.Fatalf("external linked directory was unexpectedly modified: %v", statErr)
	}
}

func TestPathAtomicValidationAndLinkedResolution(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	homePaths, err := library.Path(homeDir, nil)
	if err != nil || len(homePaths) != 1 {
		t.Fatalf("Path(nil) = %v, %v", homePaths, err)
	}

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    testSkillAlpha,
	}); err != nil {
		t.Fatalf("New(alpha) error = %v", err)
	}

	extDir := filepath.Join(t.TempDir(), "beta")
	writeExternalSkill(t, extDir, "beta", "External beta skill.")

	if _, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: extDir,
	}); err != nil {
		t.Fatalf("Link(beta) error = %v", err)
	}

	canonicalExt, err := project.CanonicalRoot(extDir)
	if err != nil {
		t.Fatalf("CanonicalRoot() error = %v", err)
	}

	paths, err := library.Path(homeDir, []string{testSkillAlpha, "beta"})
	if err != nil || len(paths) != 2 || paths[1] != canonicalExt {
		t.Fatalf("Path(alpha, beta) = %v, %v (want beta=%s)", paths, err, canonicalExt)
	}

	assertPathAtomicErrors(t, homeDir, extDir)
}

func assertPathAtomicErrors(t *testing.T, homeDir, extDir string) {
	t.Helper()

	paths, err := library.Path(homeDir, []string{testSkillAlpha, "alph"})
	if paths != nil {
		t.Fatalf("expected nil paths on error, got %v", paths)
	}

	notFound, ok := errors.AsType[*library.SkillNotFoundError](err)
	if !ok || !slices.Contains(notFound.Suggestions, testSkillAlpha) {
		t.Fatalf("expected *SkillNotFoundError suggesting alpha, got %v", err)
	}

	if err := os.RemoveAll(extDir); err != nil {
		t.Fatalf("RemoveAll(extDir) error = %v", err)
	}

	paths, err = library.Path(homeDir, []string{testSkillAlpha, "beta"})
	if paths != nil {
		t.Fatalf("expected nil paths on dangling link, got %v", paths)
	}

	if _, ok := errors.AsType[*library.DanglingLinkError](err); !ok {
		t.Fatalf("expected *DanglingLinkError, got %v", err)
	}
}

func writeExternalSkill(t *testing.T, dir, name, desc string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("MkdirAll(%s) error = %v", dir, err)
	}

	content := strings.Join([]string{
		"---",
		"name: " + name,
		"description: " + desc,
		"---",
		"",
		"# " + name,
		"",
		"Instructions.",
		"",
	}, "\n")

	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(SKILL.md) error = %v", err)
	}
}

func TestLinkForceOverExistingLinkedRespectsINV2(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	now := time.Date(2026, 3, 16, 10, 0, 0, 0, time.UTC)

	dirA := filepath.Join(t.TempDir(), "linked-skill")
	writeExternalSkill(t, dirA, "linked-skill", "Original external dir A.")

	dirB := filepath.Join(t.TempDir(), "linked-skill")
	writeExternalSkill(t, dirB, "linked-skill", "Replacement external dir B.")

	if _, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: dirA,
		Now:        func() time.Time { return now },
	}); err != nil {
		t.Fatalf("initial Link(dirA) error = %v", err)
	}

	res, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: dirB,
		Force:      true,
		Now:        func() time.Time { return now.Add(time.Minute) },
	})
	if err != nil {
		t.Fatalf("Link(--force dirB) error = %v", err)
	}

	if !res.Replaced || res.BackupTimestamp == "" {
		t.Fatalf("expected replacement with backup, got %+v", res)
	}

	assertLinkedBackupAndTarget(t, homeDir, dirA, dirB)
}

func assertLinkedBackupAndTarget(t *testing.T, homeDir, dirA, dirB string) {
	t.Helper()

	if _, err := os.Stat(filepath.Join(dirA, "SKILL.md")); err != nil {
		t.Fatalf("external dir A was unexpectedly modified: %v", err)
	}

	recs, _, err := library.ListBackups(homeDir, "linked-skill")
	if err != nil || len(recs) != 1 || recs[0].Reason != schema.ReasonLinkReplace {
		t.Fatalf("expected 1 link-replace backup, got recs=%+v err=%v", recs, err)
	}

	if _, err := os.Lstat(filepath.Join(recs[0].DirPath, "content")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected linked backup to omit content/, got err=%v", err)
	}

	canonicalB, err := project.CanonicalRoot(dirB)
	if err != nil {
		t.Fatalf("CanonicalRoot(dirB) error = %v", err)
	}

	paths, err := library.Path(homeDir, []string{"linked-skill"})
	if err != nil || len(paths) != 1 || paths[0] != canonicalB {
		t.Fatalf("Path(linked-skill) = %v, %v (want %s)", paths, err, canonicalB)
	}
}

func TestNewAndIdempotentLinkEnableInsideProjectAndConflict(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	now := time.Date(2026, 3, 16, 12, 0, 0, 0, time.UTC)

	if _, err := project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{".claude/skills"},
		Now:     now,
	}); err != nil {
		t.Fatalf("project.Init() error = %v", err)
	}

	// 1. New --enable inside project succeeds cleanly.
	newRes, err := library.New(t.Context(), library.NewOptions{
		HomeDir:     homeDir,
		Name:        "enabled-new",
		ProjectRoot: projDir,
		Enable:      true,
		Now:         func() time.Time { return now },
	})
	if err != nil || !newRes.Enabled || newRes.EnableResult == nil || len(newRes.EnableResult.Conflicts) != 0 {
		t.Fatalf("New(--enable) = %+v, %v", newRes, err)
	}

	// 2. Link then idempotent Link --enable inside project with unmanaged target conflict.
	extDir := filepath.Join(t.TempDir(), "conflict-skill")
	writeExternalSkill(t, extDir, "conflict-skill", "Conflict test skill.")

	if _, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: extDir,
		Now:        func() time.Time { return now },
	}); err != nil {
		t.Fatalf("initial Link() error = %v", err)
	}

	unmanagedDir := filepath.Join(projDir, ".claude", "skills", "conflict-skill")
	if err := os.MkdirAll(unmanagedDir, 0o750); err != nil {
		t.Fatalf("MkdirAll(unmanagedDir) error = %v", err)
	}

	idemRes, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:     homeDir,
		SourcePath:  extDir,
		ProjectRoot: projDir,
		Enable:      true,
		Now:         func() time.Time { return now.Add(time.Minute) },
	})
	if err != nil {
		t.Fatalf("idempotent Link(--enable) error = %v", err)
	}

	if !idemRes.Idempotent || !idemRes.Enabled || idemRes.EnableResult == nil || len(idemRes.EnableResult.Conflicts) != 1 {
		t.Fatalf("expected idempotent link with 1 target conflict, got %+v", idemRes)
	}
}

func TestNewDryRunSurfacesTargetConflictAndPathNoSelfSuggest(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	now := time.Date(2026, 3, 17, 9, 0, 0, 0, time.UTC)

	if _, err := project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{".claude/skills"},
		Now:     now,
	}); err != nil {
		t.Fatalf("project.Init() error = %v", err)
	}

	unmanagedDir := filepath.Join(projDir, ".claude", "skills", "dry-conflict")
	if err := os.MkdirAll(unmanagedDir, 0o750); err != nil {
		t.Fatalf("MkdirAll(unmanagedDir) error = %v", err)
	}

	res, err := library.New(t.Context(), library.NewOptions{
		HomeDir:     homeDir,
		Name:        "dry-conflict",
		ProjectRoot: projDir,
		Enable:      true,
		DryRun:      true,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New(--enable --dry-run) error = %v", err)
	}

	if res.EnableResult == nil || len(res.EnableResult.Conflicts) != 1 {
		t.Fatalf("expected dry-run to surface 1 unmanaged conflict, got %+v", res.EnableResult)
	}
}

func TestPathNoSelfSuggestAndNonDirectoryLinkDiagnostic(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Skill in lock.json but missing on disk must NOT self-suggest its own name.
	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "ghost-skill",
	}); err != nil {
		t.Fatalf("New(ghost-skill) error = %v", err)
	}

	if err := os.RemoveAll(library.SkillStorePath(homeDir, "ghost-skill")); err != nil {
		t.Fatalf("RemoveAll() error = %v", err)
	}

	_, err := library.Path(homeDir, []string{"ghost-skill"})

	notFound, ok := errors.AsType[*library.SkillNotFoundError](err)
	if !ok {
		t.Fatalf("expected *SkillNotFoundError, got %v", err)
	}

	if slices.Contains(notFound.Suggestions, "ghost-skill") {
		t.Fatalf("expected no self-suggestion for missing skill, got %v", notFound.Suggestions)
	}

	// Linked symlink pointing to a regular file must report non-directory reason.
	fileTarget := filepath.Join(t.TempDir(), "not-a-dir.txt")
	if err := os.WriteFile(fileTarget, []byte("file"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := os.Symlink(fileTarget, library.SkillStorePath(homeDir, "file-link")); err != nil {
		t.Fatalf("Symlink() error = %v", err)
	}

	_, err = library.Path(homeDir, []string{"file-link"})

	dangling, ok := errors.AsType[*library.DanglingLinkError](err)
	if !ok || !strings.Contains(dangling.Error(), "non-directory target") {
		t.Fatalf("expected non-directory *DanglingLinkError, got %v", err)
	}
}

func TestLinkDryRunFreshAndForceReplace(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	now := time.Date(2026, 4, 21, 9, 0, 0, 0, time.UTC)

	if _, err := project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{"claude-code"},
	}); err != nil {
		t.Fatalf("project.Init() error = %v", err)
	}

	extA := filepath.Join(t.TempDir(), "dry-link")
	writeExternalSkill(t, extA, "dry-link", "Version A.")

	// Fresh dry-run link should not mutate store.
	freshRes, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:     homeDir,
		SourcePath:  extA,
		ProjectRoot: projDir,
		Enable:      true,
		DryRun:      true,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Link(fresh dry-run) error = %v", err)
	}

	if !freshRes.DryRun || freshRes.Replaced || !freshRes.Enabled {
		t.Fatalf("unexpected fresh dry-run result: %+v", freshRes)
	}

	if _, err := os.Lstat(library.SkillStorePath(homeDir, "dry-link")); !os.IsNotExist(err) {
		t.Fatalf("expected fresh dry-run not to create store symlink")
	}

	// Commit authored skill and enable in project, then preview --force --dry-run replacement.
	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir:     homeDir,
		Name:        "dry-link",
		ProjectRoot: projDir,
		Enable:      true,
		Now:         func() time.Time { return now },
	}); err != nil {
		t.Fatalf("New(dry-link) error = %v", err)
	}

	replaceRes, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:     homeDir,
		SourcePath:  extA,
		Force:       true,
		DryRun:      true,
		Now:         func() time.Time { return now },
		ProjectRefs: library.ProjectRefs{PreflightRegistry: project.PreflightRegistry, ReferencingProjects: project.ReferencingProjects, ReferencingProjectsWithStale: project.ReferencingProjectsWithStale},
	})
	if err != nil {
		t.Fatalf("Link(force dry-run) error = %v", err)
	}

	if !replaceRes.DryRun || !replaceRes.Replaced || len(replaceRes.AffectedProjects) != 1 {
		t.Fatalf("expected replaced=true and 1 affected project, got %+v", replaceRes)
	}
}

func TestLinkNameOverrideStoreNamesAndErrorStrings(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	extDir := filepath.Join(t.TempDir(), "Raw Dir Name")
	writeExternalSkill(t, extDir, "custom-name", "Custom override.")

	res, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:      homeDir,
		SourcePath:   extDir,
		NameOverride: "custom-name",
	})
	if err != nil {
		t.Fatalf("Link(NameOverride) error = %v", err)
	}

	if res.Skill != "custom-name" || res.OriginalName != "Raw Dir Name" {
		t.Fatalf("unexpected NameOverride result: %+v", res)
	}

	if _, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:      homeDir,
		SourcePath:   extDir,
		NameOverride: "BAD NAME!",
	}); err == nil {
		t.Fatal("expected error for invalid NameOverride")
	}

	// Dotfile in store must be ignored by StoreSkillNames.
	if err := os.WriteFile(filepath.Join(library.StoreDir(homeDir), ".hidden"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile(.hidden) error = %v", err)
	}

	names, err := library.StoreSkillNames(homeDir)
	if err != nil {
		t.Fatalf("StoreSkillNames() error = %v", err)
	}

	if !slices.Equal(names, []string{"custom-name"}) {
		t.Fatalf("StoreSkillNames() = %v, want [custom-name]", names)
	}

	if _, err := library.Path(homeDir, []string{"BAD NAME!"}); err == nil {
		t.Fatal("expected *InvalidSkillNameError for invalid Path skill name")
	} else if _, ok := errors.AsType[*library.InvalidSkillNameError](err); !ok {
		t.Fatalf("expected *InvalidSkillNameError, got %T: %v", err, err)
	}
}

func TestAuthorErrorStringsAndUnwrap(t *testing.T) {
	t.Parallel()

	baseErr := errors.New("boom")

	if got := (&library.SkillExistsError{Skill: "foo", ExistingKind: schema.KindAuthored}).Error(); !strings.Contains(got, "authored") {
		t.Fatalf("SkillExistsError.Error() = %q", got)
	}

	linkErr := &library.LinkTargetError{Path: "/x", Reason: "bad"}
	if !strings.Contains(linkErr.Error(), "bad") {
		t.Fatalf("LinkTargetError contract failed: %v", linkErr)
	}

	editPathErr := &library.EditPathError{Skill: "foo", RelPath: "../x", Reason: "escapes", Err: baseErr}
	if !strings.Contains(editPathErr.Error(), "escapes") || !errors.Is(editPathErr, baseErr) {
		t.Fatalf("EditPathError contract failed: %v", editPathErr)
	}

	exitErr := &library.EditorExitError{Command: "vi", Err: baseErr}
	if !strings.Contains(exitErr.Error(), "boom") || !errors.Is(exitErr, baseErr) {
		t.Fatalf("EditorExitError contract failed: %v", exitErr)
	}

	concErr := &library.ConcurrentEditError{Skill: "foo", Detail: "changed"}
	if !strings.Contains(concErr.Error(), "changed") {
		t.Fatalf("ConcurrentEditError.Error() = %q", concErr.Error())
	}
}

func TestNew_SucceedsWithCorruptOrNewerProjectsJSON(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		content string
	}{
		{name: "corrupt json", content: "{not-json"},
		{name: "newer schemaVersion", content: `{"schemaVersion":99,"projects":{}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			homeDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(homeDir, schema.ProjectsFilename), []byte(tc.content), 0o600); err != nil {
				t.Fatalf("write projects.json: %v", err)
			}

			res, err := library.New(t.Context(), library.NewOptions{
				HomeDir: homeDir,
				Name:    "resilient-skill",
			})
			if err != nil {
				t.Fatalf("New should not be blocked by %s projects.json: %v", tc.name, err)
			}

			if res.Skill != "resilient-skill" {
				t.Fatalf("Skill = %q, want resilient-skill", res.Skill)
			}

			// Verify Remove remains fail-closed on unreadable projects.json.
			if _, rmErr := library.Remove(t.Context(), library.RemoveOptions{
				HomeDir:     homeDir,
				Skills:      []string{"resilient-skill"},
				Force:       true,
				ProjectRefs: library.ProjectRefs{PreflightRegistry: project.PreflightRegistry, ReferencingProjects: project.ReferencingProjects, ReferencingProjectsWithStale: project.ReferencingProjectsWithStale},
			}); rmErr == nil {
				t.Fatalf("Remove should fail closed with %s projects.json", tc.name)
			}
		})
	}
}
