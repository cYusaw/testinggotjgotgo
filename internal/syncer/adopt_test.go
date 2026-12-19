package syncer_test

import (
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
	"github.com/not-lucky/ars/internal/syncer"
)

const (
	testCodexTarget = ".codex/skills"
	testProfileCore = "core"
)

func writeSkill(t *testing.T, dir, name, body string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}

	content := "---\nname: " + name + "\ndescription: Test skill " + name + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func runGitCmd(t *testing.T, dir string, args ...string) {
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

func TestInitWithAdoptRefusesExistingManifestEvenWithYes(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	runGitCmd(t, projDir, "init")
	writeSkill(t, filepath.Join(projDir, schema.DefaultTarget, "alpha"), "alpha", "Skill alpha")
	runGitCmd(t, projDir, "add", schema.DefaultTarget)
	runGitCmd(t, projDir, "commit", "-m", "add skill")

	// First create an existing ars.json.
	manifestPath := filepath.Join(projDir, project.ManifestFilename)
	if err := schema.SaveManifest(manifestPath, homeDir, schema.NewManifest()); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	confirmCalled := false

	_, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		DirFlag: projDir,
		Adopt:   true,
		Yes:     true,
		ConfirmGitTracked: func([]string) error {
			confirmCalled = true

			return nil
		},
	})
	if !errors.Is(err, project.ErrManifestExists) {
		t.Fatalf("expected ErrManifestExists, got %v", err)
	}

	if confirmCalled {
		t.Fatal("existing manifest check must run before adoption discovery or prompts")
	}
}

func TestInitWithAdoptYesOnUninitializedGitRepo(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	runGitCmd(t, projDir, "init")
	writeSkill(t, filepath.Join(projDir, schema.DefaultTarget, "alpha"), "alpha", "Committed alpha")
	runGitCmd(t, projDir, "add", schema.DefaultTarget)
	runGitCmd(t, projDir, "commit", "-m", "add committed skill")

	// Without --yes or --force in non-TTY: must fail with GitTrackedConfirmError and leave zero mutations.
	_, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		DirFlag: projDir,
		Adopt:   true,
	})
	if _, ok := errors.AsType[*library.GitTrackedConfirmError](err); !ok {
		t.Fatalf("expected GitTrackedConfirmError, got %v", err)
	}

	if _, statErr := os.Lstat(filepath.Join(projDir, project.ManifestFilename)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("expected zero ars.json written when Git-tracked confirmation fails")
	}

	// With --yes: adopts skill, omits sourcePath, writes ars.json, and links across all targets.
	res, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		DirFlag: projDir,
		Targets: []string{schema.DefaultTarget, testCodexTarget},
		Adopt:   true,
		Yes:     true,
		Now:     func() time.Time { return time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("InitWithAdopt --yes failed: %v", err)
	}

	if !res.Adopted || len(res.ImportResults) != 1 {
		t.Fatalf("unexpected adopt result: %+v", res)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}

	if lf.Skills["alpha"].SourcePath != "" {
		t.Fatalf("expected empty sourcePath on adopt, got %q", lf.Skills["alpha"].SourcePath)
	}

	for _, target := range []string{schema.DefaultTarget, testCodexTarget} {
		linkPath := filepath.Join(projDir, target, "alpha")

		kind, _, classErr := fsx.ClassifyTargetEntry(linkPath, library.StoreDir(homeDir))
		if classErr != nil || kind != fsx.EntryManaged {
			t.Fatalf("expected managed symlink at %s, got kind=%v err=%v", linkPath, kind, classErr)
		}
	}
}

func TestInitOfferAdoptAndYesNeverImpliesAdopt(t *testing.T) {
	t.Parallel()

	t.Run("yes without adopt leaves unmanaged skills untouched", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		skillDir := filepath.Join(projDir, schema.DefaultTarget, "local-one")
		writeSkill(t, skillDir, "local-one", "Local skill")

		offerCalled := false

		res, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
			HomeDir: homeDir,
			WorkDir: projDir,
			DirFlag: projDir,
			Yes:     true,
			OfferAdopt: func(int, []string) (bool, error) {
				offerCalled = true

				return true, nil
			},
		})
		if err != nil {
			t.Fatalf("InitWithAdopt failed: %v", err)
		}

		if offerCalled || res.Adopted {
			t.Fatalf("expected --yes alone to never prompt or adopt, got offerCalled=%v adopted=%v", offerCalled, res.Adopted)
		}

		if res.Init.UnmanagedCount != 1 {
			t.Fatalf("expected UnmanagedCount=1, got %d", res.Init.UnmanagedCount)
		}
	})

	t.Run("declining TTY offer leaves unmanaged skills untouched", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		skillDir := filepath.Join(projDir, schema.DefaultTarget, "local-two")
		writeSkill(t, skillDir, "local-two", "Local skill")

		res, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
			HomeDir: homeDir,
			WorkDir: projDir,
			DirFlag: projDir,
			OfferAdopt: func(count int, targets []string) (bool, error) {
				if count != 1 || len(targets) != 1 {
					t.Errorf("unexpected offer args: count=%d targets=%v", count, targets)
				}

				return false, nil
			},
		})
		if err != nil {
			t.Fatalf("InitWithAdopt failed: %v", err)
		}

		if res.Adopted || !res.DeclinedOffer {
			t.Fatalf("expected DeclinedOffer=true, Adopted=false, got %+v", res)
		}

		kind, _, err := fsx.ClassifyTargetEntry(skillDir, library.StoreDir(homeDir))
		if err != nil || kind != fsx.EntryUnmanagedDir {
			t.Fatalf("expected unmanaged dir left untouched, got kind=%v err=%v", kind, err)
		}
	})

	t.Run("on-conflict without adopt is rejected", func(t *testing.T) {
		t.Parallel()

		_, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
			HomeDir:    t.TempDir(),
			WorkDir:    t.TempDir(),
			OnConflict: library.ConflictReplace,
		})
		if _, ok := errors.AsType[*syncer.OnConflictWithoutAdoptError](err); !ok {
			t.Fatalf("expected OnConflictWithoutAdoptError, got %v", err)
		}
	})
}

func TestInitWithAdoptMultiTargetRenameDeduplicatesIdenticalCopies(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	// Pre-populate store with alpha v1 so adoption triggers --on-conflict rename.
	existing := filepath.Join(t.TempDir(), "alpha")
	writeSkill(t, existing, "alpha", "Store v1")

	if _, err := library.Import(t.Context(), library.ImportOptions{
		HomeDir: homeDir,
		Path:    existing,
	}); err != nil {
		t.Fatalf("seed store: %v", err)
	}

	// Place identical v2 copies of alpha in two configured targets.
	writeSkill(t, filepath.Join(projDir, schema.DefaultTarget, "alpha"), "alpha", "Project v2")
	writeSkill(t, filepath.Join(projDir, testCodexTarget, "alpha"), "alpha", "Project v2")

	res, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
		HomeDir:    homeDir,
		WorkDir:    projDir,
		DirFlag:    projDir,
		Targets:    []string{schema.DefaultTarget, testCodexTarget},
		Adopt:      true,
		OnConflict: library.ConflictRename,
		Yes:        true,
	})
	if err != nil {
		t.Fatalf("InitWithAdopt failed: %v", err)
	}

	if !res.Adopted {
		t.Fatal("expected Adopted=true")
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("load lockfile: %v", err)
	}

	if _, ok := lf.Skills["alpha-2"]; !ok {
		t.Fatalf("expected alpha-2 in store, got %v", lf.Skills)
	}

	if _, dup := lf.Skills["alpha-3"]; dup {
		t.Fatal("expected identical copies across targets to deduplicate to alpha-2 without creating alpha-3")
	}
}

func TestInitWithAdoptValidationAndDryRunBatchConflicts(t *testing.T) {
	t.Parallel()

	t.Run("invalid ignoreMode rejected before store mutation", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		writeSkill(t, filepath.Join(projDir, schema.DefaultTarget, "a-skill"), "a-skill", "Body")

		_, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
			HomeDir:    homeDir,
			WorkDir:    projDir,
			DirFlag:    projDir,
			IgnoreMode: "bogus",
			Adopt:      true,
			Yes:        true,
		})
		if err == nil {
			t.Fatal("expected error for invalid ignoreMode")
		}

		if _, statErr := os.Lstat(library.SkillStorePath(homeDir, "a-skill")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatal("store must remain untouched on invalid ignoreMode")
		}
	})

	t.Run("dry-run detects conflicting copies across targets", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		writeSkill(t, filepath.Join(projDir, schema.DefaultTarget, "conflict-skill"), "conflict-skill", "Version A")
		writeSkill(t, filepath.Join(projDir, testCodexTarget, "conflict-skill"), "conflict-skill", "Version B")

		res, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
			HomeDir: homeDir,
			WorkDir: projDir,
			DirFlag: projDir,
			Targets: []string{schema.DefaultTarget, testCodexTarget},
			Adopt:   true,
			DryRun:  true,
			Yes:     true,
		})
		if err != nil {
			t.Fatalf("dry-run InitWithAdopt failed: %v", err)
		}

		if res.SkippedCount != 1 {
			t.Fatalf("expected 1 skipped intra-batch conflict in dry-run, got %+v", res)
		}
	})

	t.Run("profile-provided adopted skill excluded from manifest.Enabled", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()

		cfg := schema.NewConfig()
		cfg.Profiles = map[string][]string{testProfileCore: {"prof-skill"}}

		if err := schema.SaveConfig(library.ConfigFilePath(homeDir), cfg); err != nil {
			t.Fatalf("save config: %v", err)
		}

		writeSkill(t, filepath.Join(projDir, schema.DefaultTarget, "prof-skill"), "prof-skill", "From target")

		_, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
			HomeDir:  homeDir,
			WorkDir:  projDir,
			DirFlag:  projDir,
			Profiles: []string{testProfileCore},
			Adopt:    true,
			Yes:      true,
		})
		if err != nil {
			t.Fatalf("InitWithAdopt with profile failed: %v", err)
		}

		m, err := schema.LoadManifest(filepath.Join(projDir, project.ManifestFilename))
		if err != nil {
			t.Fatalf("load manifest: %v", err)
		}

		if len(m.Enabled) != 0 {
			t.Fatalf("expected profile-provided skill excluded from m.Enabled, got %v", m.Enabled)
		}
	})
}

func TestInitWithAdoptDryRunThreeTargetRenameAndReplaceDedup(t *testing.T) {
	t.Parallel()

	targets := []string{schema.DefaultTarget, ".claude/skills", testCodexTarget}

	cases := []struct {
		name       string
		mode       library.ConflictMode
		wantStatus library.ImportStatus
		wantSkill  string
	}{
		{
			name:       "rename deduplicates identical alternate copies",
			mode:       library.ConflictRename,
			wantStatus: library.ImportStatusRenamed,
			wantSkill:  "tri-skill-2",
		},
		{
			name:       "replace deduplicates identical alternate copies",
			mode:       library.ConflictReplace,
			wantStatus: library.ImportStatusReplaced,
			wantSkill:  "tri-skill",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			homeDir := t.TempDir()
			projDir := t.TempDir()
			writeSkill(t, filepath.Join(projDir, targets[0], "tri-skill"), "tri-skill", "Version A")
			writeSkill(t, filepath.Join(projDir, targets[1], "tri-skill"), "tri-skill", "Version B")
			writeSkill(t, filepath.Join(projDir, targets[2], "tri-skill"), "tri-skill", "Version B")

			res, err := syncer.InitWithAdopt(t.Context(), syncer.InitAdoptOptions{
				HomeDir:    homeDir,
				WorkDir:    projDir,
				DirFlag:    projDir,
				Targets:    targets,
				Adopt:      true,
				DryRun:     true,
				OnConflict: tc.mode,
				Yes:        true,
			})
			if err != nil {
				t.Fatalf("dry-run %s failed: %v", tc.mode, err)
			}

			if len(res.ImportResults) != 3 {
				t.Fatalf("expected 3 import results, got %+v", res.ImportResults)
			}

			if res.ImportResults[1].Status != tc.wantStatus || res.ImportResults[1].Skill != tc.wantSkill {
				t.Fatalf("expected second copy %s/%s, got %+v", tc.wantStatus, tc.wantSkill, res.ImportResults[1])
			}

			if res.ImportResults[2].Status != library.ImportStatusDeduplicated || res.ImportResults[2].Skill != tc.wantSkill {
				t.Fatalf("expected third copy deduplicated to %s, got %+v", tc.wantSkill, res.ImportResults[2])
			}
		})
	}
}
