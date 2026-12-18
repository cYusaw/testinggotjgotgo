package project

import (
	"ars/internal/fsx"
	"ars/internal/schema"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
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

	if _, statErr := os.Stat(dryRes.ManifestPath); !os.IsNotExist(statErr) {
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

	if _, statErr := os.Stat(filepath.Join(projDir, ManifestFilename)); !os.IsNotExist(statErr) {
		t.Fatalf("ars.json must not be left behind when target containment preflight fails")
	}
}
