package library_test

import (
	"ars/internal/library"
	"ars/internal/lint"
	"ars/internal/project"
	"ars/internal/schema"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
		HomeDir:    homeDir,
		SourcePath: extDir,
		Force:      true,
		Now:        func() time.Time { return now.Add(2 * time.Minute) },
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

	lock, err := library.AcquireLibraryLock(t.Context(), homeDir, "test-enable")
	if err != nil {
		t.Fatalf("AcquireLibraryLock() error = %v", err)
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
