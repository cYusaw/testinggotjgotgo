package syncer_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/syncer"
)

const (
	testSkillAlpha  = "alpha"
	testSharedSkill = "shared-skill"
)

const (
	testAcmeRepo = "acme/skills"
	testSyncCore = "core"
)

func createLocalSkillInStore(t *testing.T, homeDir, name, body string) {
	t.Helper()

	src := filepath.Join(t.TempDir(), name)
	writeSkill(t, src, name, body)

	if _, err := library.Import(testCtx(t), library.ImportOptions{
		HomeDir: homeDir,
		Path:    src,
	}); err != nil {
		t.Fatalf("import %s into store: %v", name, err)
	}
}

func makeStubFetchFunc(t *testing.T, repoFixtures map[string]map[string]string) library.FetchFunc {
	t.Helper()

	return func(_ context.Context, repoURL, ref, destDir string) (string, string, error) {
		files, ok := repoFixtures[repoURL]
		if !ok {
			return "", "", errors.New("unexpected repoURL: " + repoURL)
		}

		for rel, content := range files {
			full := filepath.Join(destDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
				return "", "", err
			}

			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				return "", "", err
			}
		}

		resolvedRef := ref
		if resolvedRef == "" {
			resolvedRef = "main"
		}

		return resolvedRef, "1234567890abcdef1234567890abcdef12345678", nil
	}
}

func TestSyncIdempotenceAndPruneAndRefreshSnapshots(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	createLocalSkillInStore(t, homeDir, testSkillAlpha, "Alpha skill")
	createLocalSkillInStore(t, homeDir, "beta", "Beta skill")

	// Configure local profile testSyncCore with [testSkillAlpha, "beta"].
	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testSyncCore: {testSkillAlpha, "beta"}}

	if err := schema.SaveConfig(library.ConfigFilePath(homeDir), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	// Create manifest with stale snapshot for testSyncCore + teammate-only snapshot "team-only",
	// plus a stale managed symlink "orphan" in .agents/skills.
	m := schema.NewManifest()
	m.Targets = []string{schema.DefaultTarget}
	m.Profiles = []string{testSyncCore, "team-only"}
	m.ProfileSnapshots = map[string][]string{
		testSyncCore: {testSkillAlpha},
		"team-only":  {testSkillAlpha},
	}

	manifestPath := filepath.Join(projDir, project.ManifestFilename)
	if err := schema.SaveManifest(manifestPath, homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	targetDir := filepath.Join(projDir, schema.DefaultTarget)
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	orphanLink := filepath.Join(targetDir, "orphan")
	if err := os.Symlink(filepath.Join(library.StoreDir(homeDir), "orphan"), orphanLink); err != nil {
		t.Fatalf("create orphan symlink: %v", err)
	}

	// Unmanaged file must never be touched by --prune.
	unmanagedDir := filepath.Join(targetDir, "keep-me")
	writeSkill(t, unmanagedDir, "keep-me", "Unmanaged")

	// 1. Default sync links active skills, leaves orphan symlink, emits --prune hint.
	res1, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
	})
	if err != nil {
		t.Fatalf("first sync failed: %v", err)
	}

	if res1.HasFindings || len(res1.Projects) != 1 || res1.Projects[0].StaleCount != 1 {
		t.Fatalf("expected 1 stale symlink with no findings, got %+v", res1)
	}

	// 2. Second default sync is strictly idempotent (zero link actions).
	res2, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
	})
	if err != nil {
		t.Fatalf("second sync failed: %v", err)
	}

	if len(res2.Actions) != 0 {
		t.Fatalf("expected 0 actions on second sync (idempotence), got %+v", res2.Actions)
	}

	// 3. sync --prune --refresh-snapshots removes orphan symlink, preserves unmanaged dir,
	// updates testSyncCore snapshot, and preserves teammate-only snapshot "team-only".
	res3, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:          homeDir,
		ProjectRoot:      projDir,
		Prune:            true,
		RefreshSnapshots: true,
	})
	if err != nil {
		t.Fatalf("prune+refresh sync failed: %v", err)
	}

	if res3.HasFindings {
		t.Fatalf("expected clean prune+refresh sync, got %+v", res3)
	}

	assertPruneAndSnapshotState(t, manifestPath, orphanLink, unmanagedDir)
}

func assertPruneAndSnapshotState(t *testing.T, manifestPath, orphanLink, unmanagedDir string) {
	t.Helper()

	if _, err := os.Lstat(orphanLink); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected orphan managed symlink to be pruned, got err=%v", err)
	}

	if _, err := os.Lstat(unmanagedDir); err != nil {
		t.Fatalf("expected unmanaged dir untouched, got err=%v", err)
	}

	updated, err := schema.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("reload manifest: %v", err)
	}

	if !slices.Equal(updated.ProfileSnapshots[testSyncCore], []string{testSkillAlpha, "beta"}) {
		t.Fatalf("expected refreshed core snapshot, got %v", updated.ProfileSnapshots[testSyncCore])
	}

	if !slices.Equal(updated.ProfileSnapshots["team-only"], []string{testSkillAlpha}) {
		t.Fatalf("expected teammate-only snapshot preserved, got %v", updated.ProfileSnapshots["team-only"])
	}
}

func TestSyncFetchAndPreflightZeroMutationOrdering(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	m := schema.NewManifest()
	m.Targets = []string{schema.DefaultTarget}
	m.Enabled = []string{"custom-name", "manual-only"}
	m.Sources = map[string]schema.SourceEntry{
		"custom-name": {
			Source:  testAcmeRepo,
			Subpath: "orig-skill",
			Ref:     "v1.0.0",
		},
	}

	manifestPath := filepath.Join(projDir, project.ManifestFilename)
	if err := schema.SaveManifest(manifestPath, homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	// Place a stale managed symlink to verify remote review refusal performs ZERO --prune mutations.
	targetDir := filepath.Join(projDir, schema.DefaultTarget)
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	staleLink := filepath.Join(targetDir, "stale-one")
	if err := os.Symlink(filepath.Join(library.StoreDir(homeDir), "stale-one"), staleLink); err != nil {
		t.Fatalf("create stale symlink: %v", err)
	}

	fetchFn := makeStubFetchFunc(t, map[string]map[string]string{
		"https://github.com/acme/skills.git": {
			"orig-skill/SKILL.md": "---\nname: orig-skill\ndescription: Remote skill\n---\n\nHello\n",
		},
	})

	// 1. Non-TTY sync --apply without --yes must fail with RemoteReviewRequiredError
	// AND leave stale-one completely untouched (zero mutations).
	_, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:          homeDir,
		ProjectRoot:      projDir,
		Apply:            true,
		RefreshSnapshots: true,
		FetchFunc:        fetchFn,
	})
	if _, ok := errors.AsType[*library.RemoteReviewRequiredError](err); !ok {
		t.Fatalf("expected RemoteReviewRequiredError, got %v", err)
	}

	if _, statErr := os.Lstat(staleLink); statErr != nil {
		t.Fatalf("expected zero --prune mutations on remote review refusal, got %v", statErr)
	}

	// 2. sync --apply --yes installs custom-name (with originalName="orig-skill" and pinned=true),
	// prunes stale-one, and sets HasFindings=true because manual-only has no source.
	res, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Apply:       true,
		Yes:         true,
		FetchFunc:   fetchFn,
	})
	if err != nil {
		t.Fatalf("sync --apply --yes failed: %v", err)
	}

	assertFetchedApplyResult(t, homeDir, staleLink, res)
}

func assertFetchedApplyResult(t *testing.T, homeDir, staleLink string, res syncer.SyncResult) {
	t.Helper()

	if !res.HasFindings {
		t.Fatal("expected HasFindings=true because manual-only is unfetchable")
	}

	if _, statErr := os.Lstat(staleLink); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected stale-one pruned, got err=%v", statErr)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}

	entry := lf.Skills["custom-name"]
	if entry.Kind != schema.KindGit || !entry.Pinned || entry.Ref != "v1.0.0" || entry.OriginalName != "orig-skill" {
		t.Fatalf("unexpected fetched lock entry: %+v", entry)
	}
}

func TestSyncAllProjectsEmptyMissingAndCrossProjectConflict(t *testing.T) {
	t.Parallel()

	t.Run("empty registry reports EmptyRegistry", func(t *testing.T) {
		t.Parallel()

		res, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
			HomeDir:     t.TempDir(),
			AllProjects: true,
		})
		if err != nil {
			t.Fatalf("sync --all-projects failed: %v", err)
		}

		if !res.EmptyRegistry || res.HasFindings {
			t.Fatalf("expected EmptyRegistry=true and HasFindings=false, got %+v", res)
		}
	})

	t.Run("skips deleted project and detects incompatible cross-project sources", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projA := t.TempDir()
		projB := t.TempDir()
		deletedProj := filepath.Join(t.TempDir(), "does-not-exist")

		mA := schema.NewManifest()
		mA.Targets = []string{schema.DefaultTarget}
		mA.Enabled = []string{testSharedSkill, "only-a"}
		mA.Sources = map[string]schema.SourceEntry{
			testSharedSkill: {Source: "acme/repo-a"},
			"only-a":        {Source: "acme/only-a"},
		}

		mB := schema.NewManifest()
		mB.Targets = []string{schema.DefaultTarget}
		mB.Enabled = []string{testSharedSkill}
		mB.Sources = map[string]schema.SourceEntry{
			testSharedSkill: {Source: "acme/repo-b"},
		}

		if err := schema.SaveManifest(filepath.Join(projA, project.ManifestFilename), homeDir, mA); err != nil {
			t.Fatalf("save mA: %v", err)
		}

		if err := schema.SaveManifest(filepath.Join(projB, project.ManifestFilename), homeDir, mB); err != nil {
			t.Fatalf("save mB: %v", err)
		}

		pf := schema.NewProjectsFile()
		nowStr := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
		pf.Projects[projA] = schema.ProjectEntry{LastSynced: nowStr}
		pf.Projects[projB] = schema.ProjectEntry{LastSynced: nowStr}
		pf.Projects[deletedProj] = schema.ProjectEntry{LastSynced: nowStr}

		if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
			t.Fatalf("save projects.json: %v", err)
		}

		fetchFn := makeStubFetchFunc(t, map[string]map[string]string{
			"https://github.com/acme/only-a.git": {
				"SKILL.md": "---\nname: only-a\ndescription: Only A\n---\n\nBody\n",
			},
		})

		res, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
			HomeDir:     homeDir,
			AllProjects: true,
			Fetch:       true,
			Yes:         true,
			FetchFunc:   fetchFn,
		})
		if err != nil {
			t.Fatalf("sync --all-projects --fetch failed: %v", err)
		}

		assertAllProjectsConflictResult(t, homeDir, projA, res)
	})
}

func assertAllProjectsConflictResult(t *testing.T, homeDir, projA string, res syncer.SyncResult) {
	t.Helper()

	if !res.HasFindings {
		t.Fatal("expected HasFindings=true on cross-project source conflict")
	}

	kind, _, err := fsx.ClassifyTargetEntry(
		filepath.Join(projA, schema.DefaultTarget, "only-a"),
		library.StoreDir(homeDir),
	)
	if err != nil || kind != fsx.EntryManaged {
		t.Fatalf("expected non-conflicting skill only-a to be linked, got kind=%v err=%v", kind, err)
	}

	foundConflictWarn := false
	foundDoctorHint := false

	for _, w := range res.Warnings {
		if strings.Contains(w, "incompatible sources") && strings.Contains(w, testSharedSkill) {
			foundConflictWarn = true
		}

		if strings.Contains(w, "doctor --fix") {
			foundDoctorHint = true
		}
	}

	if !foundConflictWarn || !foundDoctorHint {
		t.Fatalf("expected conflict warning and doctor --fix hint, got warnings=%v", res.Warnings)
	}
}

func TestSyncFetchRejectsDisallowedManifestTransport(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	raw := `{"schemaVersion":1,"targets":[".agents/skills"],"enabled":["evil"],"sources":{"evil":{"source":"http://example.com/evil.git"}}}`
	if err := os.WriteFile(filepath.Join(projDir, project.ManifestFilename), []byte(raw), 0o600); err != nil {
		t.Fatalf("write raw manifest: %v", err)
	}

	_, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Fetch:       true,
		Yes:         true,
	})
	if !errors.Is(err, gitx.ErrInvalidSource) && !errors.Is(err, schema.ErrInvalidSource) {
		t.Fatalf("expected ErrInvalidSource for http:// manifest source, got %v", err)
	}
}

func TestSyncFetchNonTTYSkipsNetwork(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initSyncProject(t, homeDir, projDir)

	m, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	m.Enabled = []string{"net-skill"}
	m.Sources["net-skill"] = schema.SourceEntry{Source: testAcmeRepo, Ref: "v1"}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	fetchCalled := false

	_, err = syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Fetch:       true,
		FetchFunc: func(_ context.Context, _, _, _ string) (string, string, error) {
			fetchCalled = true

			return "v1", "1111111", nil
		},
	})
	if _, ok := errors.AsType[*library.RemoteReviewRequiredError](err); !ok {
		t.Fatalf("expected RemoteReviewRequiredError, got %v", err)
	}

	if fetchCalled {
		t.Fatal("FetchFunc must not be called when non-TTY remote review guard rejects before fetch")
	}
}

func TestSyncFetchInteractiveDeclineLeavesZeroMutations(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testSyncCore: {"net-skill"}}

	if err := schema.SaveConfig(library.ConfigFilePath(homeDir), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	initSyncProject(t, homeDir, projDir)

	m, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	m.Profiles = []string{testSyncCore}
	m.ProfileSnapshots[testSyncCore] = []string{}
	m.Sources["net-skill"] = schema.SourceEntry{Source: testAcmeRepo, Ref: "v1"}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	staleLink := filepath.Join(projDir, schema.DefaultTarget, "stale-one")
	if err := os.MkdirAll(filepath.Dir(staleLink), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.Symlink(library.SkillStorePath(homeDir, "stale-one"), staleLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	declineErr := errors.New("declined by user")

	_, err = syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:          homeDir,
		ProjectRoot:      projDir,
		Fetch:            true,
		Prune:            true,
		RefreshSnapshots: true,
		FetchFunc: func(_ context.Context, _, _, dst string) (string, string, error) {
			writeSkill(t, filepath.Join(dst, "net-skill"), "net-skill", "Remote")

			return "v1", "1111111", nil
		},
		ReviewRemote: func(_ []library.RemoteReviewSummary) error { return declineErr },
	})
	if !errors.Is(err, declineErr) {
		t.Fatalf("expected declineErr, got %v", err)
	}

	if _, statErr := os.Lstat(staleLink); statErr != nil {
		t.Fatalf("stale symlink must remain after declined review: %v", statErr)
	}

	after, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
	if err != nil {
		t.Fatalf("reload manifest: %v", err)
	}

	if len(after.ProfileSnapshots[testSyncCore]) != 0 {
		t.Fatalf("profileSnapshots must remain untouched after declined review, got %v", after.ProfileSnapshots[testSyncCore])
	}
}

func TestSyncFetchDryRunPreviewsLinks(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initSyncProject(t, homeDir, projDir)

	m, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	m.Enabled = []string{"dry-fetch"}
	m.Sources["dry-fetch"] = schema.SourceEntry{Source: testAcmeRepo, Ref: "v1"}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	dryRes, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Fetch:       true,
		DryRun:      true,
		FetchFunc: func(_ context.Context, _, _, dst string) (string, string, error) {
			writeSkill(t, filepath.Join(dst, "dry-fetch"), "dry-fetch", "Remote")

			return "v1", "1111111", nil
		},
	})
	if err != nil {
		t.Fatalf("dry-run fetch failed: %v", err)
	}

	foundFetch, foundLink := false, false

	for _, a := range dryRes.Actions {
		if a.Kind == "fetch" && a.Target == "dry-fetch" {
			foundFetch = true
		}

		if a.Kind == "link" && strings.HasSuffix(a.Target, "/dry-fetch") {
			foundLink = true
		}
	}

	if !foundFetch || !foundLink {
		t.Fatalf("expected both fetch and link preview actions, got %+v", dryRes.Actions)
	}
}

func TestSyncRefreshSnapshotsIdempotent(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testSyncCore: {"snap-skill"}}

	if err := schema.SaveConfig(library.ConfigFilePath(homeDir), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	createLocalSkillInStore(t, homeDir, "snap-skill", "Body")
	initSyncProject(t, homeDir, projDir)

	m, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}

	m.Profiles = []string{testSyncCore}
	m.ProfileSnapshots[testSyncCore] = []string{}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	if _, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:          homeDir,
		ProjectRoot:      projDir,
		RefreshSnapshots: true,
	}); err != nil {
		t.Fatalf("first refresh-snapshots failed: %v", err)
	}

	second, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:          homeDir,
		ProjectRoot:      projDir,
		RefreshSnapshots: true,
	})
	if err != nil {
		t.Fatalf("second refresh-snapshots failed: %v", err)
	}

	if len(second.Actions) != 0 {
		t.Fatalf("expected idempotent second --refresh-snapshots with 0 actions, got %+v", second.Actions)
	}
}

func TestSyncFetchSubpathEscapeAndRootSubpathOriginalName(t *testing.T) {
	t.Parallel()

	t.Run("symlinked subpath escape returns fsx.ErrPathEscape", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		outsideDir := t.TempDir()
		writeSkill(t, outsideDir, "esc-skill", "Outside")
		initSyncProject(t, homeDir, projDir)

		m, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
		if err != nil {
			t.Fatalf("load manifest: %v", err)
		}

		m.Enabled = []string{"esc-skill"}
		m.Sources["esc-skill"] = schema.SourceEntry{Source: testAcmeRepo, Subpath: "link-out", Ref: "v1"}

		if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
			t.Fatalf("save manifest: %v", err)
		}

		_, err = syncer.Sync(testCtx(t), syncer.SyncOptions{
			HomeDir:     homeDir,
			ProjectRoot: projDir,
			Fetch:       true,
			Yes:         true,
			FetchFunc: func(_ context.Context, _, _, dst string) (string, string, error) {
				if err := os.MkdirAll(dst, 0o750); err != nil {
					return "", "", err
				}

				if err := os.Symlink(outsideDir, filepath.Join(dst, "link-out")); err != nil {
					return "", "", err
				}

				return "v1", "1111111", nil
			},
		})
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("expected fsx.ErrPathEscape, got %v", err)
		}
	})

	t.Run("root subpath dot does not leak repo-0 as originalName", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		initSyncProject(t, homeDir, projDir)

		m, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
		if err != nil {
			t.Fatalf("load manifest: %v", err)
		}

		m.Enabled = []string{"root-skill"}
		m.Sources["root-skill"] = schema.SourceEntry{Source: "acme/root-skill", Ref: "v1"}

		if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
			t.Fatalf("save manifest: %v", err)
		}

		if _, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
			HomeDir:     homeDir,
			ProjectRoot: projDir,
			Fetch:       true,
			Yes:         true,
			FetchFunc: func(_ context.Context, _, _, dst string) (string, string, error) {
				writeSkill(t, dst, "root-skill", "Root skill")

				return "v1", "2222222", nil
			},
		}); err != nil {
			t.Fatalf("sync root subpath failed: %v", err)
		}

		lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
		if err != nil {
			t.Fatalf("load lockfile: %v", err)
		}

		if lf.Skills["root-skill"].OriginalName == "repo-0" {
			t.Fatalf("originalName must not leak staging dir name repo-0: %+v", lf.Skills["root-skill"])
		}
	})
}

func initSyncProject(t *testing.T, homeDir, projDir string) {
	t.Helper()

	if _, err := project.Init(testCtx(t), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		DirFlag: projDir,
	}); err != nil {
		t.Fatalf("init sync project: %v", err)
	}
}

func testCtx(t *testing.T) context.Context {
	t.Helper()

	return gitx.WithEnvLookup(t.Context(), func(string) string { return "" })
}

func TestSync_AllProjectsReleasesLockDuringReconciliationAndBatchesRegistry(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	createLocalSkillInStore(t, homeDir, testSkillAlpha, "Alpha skill")

	const projectCount = 6

	projects := make([]string, 0, projectCount)
	for i := range projectCount {
		projDir := filepath.Join(t.TempDir(), fmt.Sprintf("proj-%d", i))
		if err := os.MkdirAll(projDir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", projDir, err)
		}

		// Initialize a real git repo so project.RefreshGitHygiene spawns git subprocesses.
		gitInit := exec.CommandContext(t.Context(), "git", "init", projDir)
		if out, err := gitInit.CombinedOutput(); err != nil {
			t.Fatalf("git init %s: %v (%s)", projDir, err, string(out))
		}

		initSyncProject(t, homeDir, projDir)

		manifestPath := filepath.Join(projDir, project.ManifestFilename)
		m, err := schema.LoadManifest(manifestPath)
		if err != nil {
			t.Fatalf("load manifest %d: %v", i, err)
		}

		m.Enabled = []string{testSkillAlpha}
		if err := schema.SaveManifest(manifestPath, homeDir, m); err != nil {
			t.Fatalf("save manifest %d: %v", i, err)
		}

		projects = append(projects, projDir)
	}

	syncNow := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	// Concurrently acquire ~/.ars/.lock with a short timeout while multi-project
	// sync runs Git hygiene and target symlinking across all 6 repositories.
	done := make(chan struct{})
	var (
		wg            sync.WaitGroup
		lockErr       error
		acquisitions  int
		maxWaitMillis int64
	)

	wg.Go(func() {
		lockPath := schema.LibraryLockPath(homeDir)

		for {
			select {
			case <-done:
				return
			default:
			}

			start := time.Now()
			lk, err := fsx.AcquireLock(t.Context(), lockPath, "concurrent-probe", 500*time.Millisecond)
			waited := time.Since(start).Milliseconds()

			if waited > maxWaitMillis {
				maxWaitMillis = waited
			}

			if err != nil {
				lockErr = err

				return
			}

			acquisitions++
			_ = lk.Unlock()
		}
	})

	res, err := syncer.Sync(testCtx(t), syncer.SyncOptions{
		HomeDir:     homeDir,
		AllProjects: true,
		Yes:         true,
		Now:         func() time.Time { return syncNow },
	})

	close(done)
	wg.Wait()

	if err != nil {
		t.Fatalf("Sync(--all-projects): %v", err)
	}

	if lockErr != nil {
		t.Fatalf("concurrent lock acquisition failed during multi-project sync: %v", lockErr)
	}

	if acquisitions == 0 {
		t.Fatalf("expected concurrent lock probe to acquire ~/.ars/.lock during sync reconciliation")
	}

	if len(res.Projects) != projectCount {
		t.Fatalf("len(res.Projects) = %d, want %d", len(res.Projects), projectCount)
	}

	pf, err := schema.LoadProjectsFile(filepath.Join(homeDir, project.ProjectsFilename))
	if err != nil {
		t.Fatalf("load projects.json: %v", err)
	}

	wantTS := syncNow.Format(time.RFC3339)
	for _, projDir := range projects {
		canon, err := project.CanonicalRoot(projDir)
		if err != nil {
			t.Fatalf("CanonicalRoot(%s): %v", projDir, err)
		}

		if got := pf.Projects[canon].LastSynced; got != wantTS {
			t.Fatalf("project %s lastSynced = %q, want %q", canon, got, wantTS)
		}
	}
}
