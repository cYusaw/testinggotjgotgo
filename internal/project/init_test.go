package project

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
)

func TestInit_ProfileLinkingForceAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initGitRepoForTest(t, projDir)

	createTestStoreSkill(t, homeDir, testSkillPRReview)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{}
	cfg.Profiles[testProfileCore] = []string{testSkillPRReview, "missing-skill"}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills[testSkillPRReview] = schema.LockEntry{
		Kind:    schema.KindGit,
		Source:  testRepoURL,
		Subpath: testSkillPRReview,
		Ref:     "v1.0.0",
		Pinned:  true,
	}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	dryRes, err := Init(t.Context(), InitOptions{
		HomeDir:  homeDir,
		WorkDir:  projDir,
		Profiles: []string{testProfileCore},
		DryRun:   true,
		Now:      now,
	})
	if err != nil {
		t.Fatalf("Init dry-run: %v", err)
	}

	if _, statErr := os.Stat(dryRes.ManifestPath); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("dry-run should not write ars.json")
	}

	res, err := Init(t.Context(), InitOptions{
		HomeDir:  homeDir,
		WorkDir:  projDir,
		Profiles: []string{testProfileCore},
		Now:      now,
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}

	if !slices.Equal(res.MissingStore, []string{"missing-skill"}) {
		t.Fatalf("MissingStore = %v, want [missing-skill]", res.MissingStore)
	}

	mustReadlink(t, filepath.Join(projDir, ".agents", "skills", testSkillPRReview))

	loaded, err := schema.LoadManifest(res.ManifestPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	if loaded.Sources[testSkillPRReview].Ref != "v1.0.0" {
		t.Fatalf("manifest sources[pr-review] = %+v, want ref=v1.0.0", loaded.Sources[testSkillPRReview])
	}

	if _, err := Init(t.Context(), InitOptions{HomeDir: homeDir, WorkDir: projDir, Now: now}); !errors.Is(err, ErrManifestExists) {
		t.Fatalf("second Init error = %v, want ErrManifestExists", err)
	}

	forceRes, err := Init(t.Context(), InitOptions{HomeDir: homeDir, WorkDir: projDir, Force: true, Now: now})
	if err != nil {
		t.Fatalf("Init --force: %v", err)
	}

	if !forceRes.StaleSymlinksHint {
		t.Fatalf("expected StaleSymlinksHint=true on init --force with leftover managed symlink")
	}
}

func TestInit_PreflightContainmentDoesNotLeaveManifest(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	outsideDir := t.TempDir()
	mustSymlink(t, outsideDir, filepath.Join(projDir, ".claude"))

	_, err := Init(t.Context(), InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{testTargetClaude},
		Now:     time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	})
	if !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("Init escape err = %v, want ErrPathEscape", err)
	}

	if _, statErr := os.Stat(filepath.Join(projDir, ManifestFilename)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("ars.json must not be left behind when target containment preflight fails")
	}
}

func TestInit_PreflightAndValidationEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("dangling symlink ars.json fails even under dry-run", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		mustSymlink(t, filepath.Join(t.TempDir(), "missing.json"), filepath.Join(projDir, ManifestFilename))

		_, err := Init(t.Context(), InitOptions{
			HomeDir: homeDir,
			DirFlag: projDir,
			DryRun:  true,
		})
		if !errors.Is(err, schema.ErrCorruptJSON) {
			t.Fatalf("Init(dangling symlink, dry-run) err = %v, want ErrCorruptJSON", err)
		}
	})

	t.Run("corrupt projects.json fails preflight before writing ars.json", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		mustWriteFile(t, filepath.Join(homeDir, ProjectsFilename), "{not valid json")

		if _, err := Init(t.Context(), InitOptions{
			HomeDir: homeDir,
			DirFlag: projDir,
			DryRun:  true,
		}); !errors.Is(err, schema.ErrCorruptJSON) {
			t.Fatalf("Init(--dry-run) should fail on corrupt projects.json")
		}

		_, err := Init(t.Context(), InitOptions{
			HomeDir: homeDir,
			DirFlag: projDir,
		})
		if !errors.Is(err, schema.ErrCorruptJSON) {
			t.Fatalf("Init(corrupt projects.json) err = %v, want ErrCorruptJSON", err)
		}

		if _, statErr := os.Lstat(filepath.Join(projDir, ManifestFilename)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("ars.json should not be created when projects.json preflight fails: %v", statErr)
		}
	})
}

func TestInit_DirDefaultTargetsAndProfileErrors(t *testing.T) {
	t.Parallel()

	t.Run("dir flag errors, defaultTargets, invalid ignoreMode, unknown profile", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		cfg := schema.NewConfig()
		cfg.DefaultTargets = new([]string{testTargetClaude})

		cfg.Profiles = map[string][]string{"backend": {}}
		if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
			t.Fatalf("SaveConfig: %v", err)
		}

		// Nonexistent --dir
		if _, err := Init(t.Context(), InitOptions{
			HomeDir: homeDir,
			DirFlag: filepath.Join(t.TempDir(), "missing"),
		}); err == nil {
			t.Fatalf("expected error for missing --dir")
		} else if _, ok := errors.AsType[*InvalidDirError](err); !ok {
			t.Fatalf("missing --dir err = %T, want *InvalidDirError", err)
		}

		// File --dir
		filePath := filepath.Join(t.TempDir(), "file.txt")
		mustWriteFile(t, filePath, "x")

		if _, err := Init(t.Context(), InitOptions{
			HomeDir: homeDir,
			DirFlag: filePath,
		}); err == nil {
			t.Fatalf("expected error for file --dir")
		} else if _, ok := errors.AsType[*InvalidDirError](err); !ok {
			t.Fatalf("file --dir err = %T, want *InvalidDirError", err)
		}

		projDir := t.TempDir()

		// Invalid ignoreMode
		if _, err := Init(t.Context(), InitOptions{
			HomeDir:    homeDir,
			DirFlag:    projDir,
			IgnoreMode: "bogus",
		}); err == nil {
			t.Fatalf("expected error for invalid ignoreMode")
		}

		// Unknown profile with fuzzy suggestion
		if _, err := Init(t.Context(), InitOptions{
			HomeDir:  homeDir,
			DirFlag:  projDir,
			Profiles: []string{"backnd"},
		}); err == nil {
			t.Fatalf("expected error for unknown profile")
		} else if unkErr, ok := errors.AsType[*UnknownProfileError](err); !ok {
			t.Fatalf("unknown profile err = %T, want *UnknownProfileError", err)
		} else if !slices.Contains(unkErr.Suggestions, "backend") {
			t.Fatalf("suggestions = %v, want backend", unkErr.Suggestions)
		}

		// DefaultTargets from config.json
		res, err := Init(t.Context(), InitOptions{
			HomeDir: homeDir,
			DirFlag: projDir,
		})
		if err != nil {
			t.Fatalf("Init(defaultTargets): %v", err)
		}

		if !slices.Equal(res.Manifest.Targets, []string{testTargetClaude}) {
			t.Fatalf("Manifest.Targets = %v, want [%s]", res.Manifest.Targets, testTargetClaude)
		}
	})
}
