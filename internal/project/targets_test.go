package project

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
)

func TestTargets_ListAddRemove(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initGitRepoForTest(t, projDir)

	createTestStoreSkill(t, homeDir, testSkillAlpha)

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	if _, err := Init(t.Context(), InitOptions{HomeDir: homeDir, WorkDir: projDir, Now: now}); err != nil {
		t.Fatalf("Init: %v", err)
	}

	mPath := filepath.Join(projDir, ManifestFilename)

	m, err := schema.LoadManifest(mPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	m.Enabled = []string{testSkillAlpha}
	mustSaveManifest(t, projDir, homeDir, m)

	addRes, err := AddTargets(t.Context(), TargetsOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Targets:     []string{"./.claude/skills/"},
		Now:         now,
	})
	if err != nil {
		t.Fatalf("AddTargets: %v", err)
	}

	if !slices.Equal(addRes.Added, []string{testTargetClaude}) {
		t.Fatalf("Added = %v, want [%s]", addRes.Added, testTargetClaude)
	}

	mustReadlink(t, filepath.Join(projDir, ".claude", "skills", testSkillAlpha))

	assertListTargetsAfterAdd(t, projDir, homeDir, mPath)

	addRes2, err := AddTargets(t.Context(), TargetsOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Targets:     []string{testTargetClaude},
		Now:         now,
	})
	if err != nil {
		t.Fatalf("second AddTargets: %v", err)
	}

	if len(addRes2.Added) != 0 || len(addRes2.Actions) != 0 {
		t.Fatalf("expected idempotent no-op, got %+v", addRes2)
	}

	assertRemoveTargetsCases(t, homeDir, projDir, now)
}

func assertRemoveTargetsCases(t *testing.T, homeDir, projDir string, now time.Time) {
	t.Helper()

	_, err := RemoveTargets(t.Context(), TargetsOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Targets:     []string{".claude/skils"},
		Now:         now,
	})
	if unkErr, ok := errors.AsType[*UnknownTargetsError](err); !ok {
		t.Fatalf("RemoveTargets unknown error = %v, want *UnknownTargetsError", err)
	} else if !slices.Contains(unkErr.Suggestions, testTargetClaude) {
		t.Fatalf("suggestions = %v, want %s", unkErr.Suggestions, testTargetClaude)
	}

	rmRes, err := RemoveTargets(t.Context(), TargetsOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Targets:     []string{testTargetClaude, ".nonexistent/skills"},
		Now:         now,
	})
	if err != nil {
		t.Fatalf("RemoveTargets partial: %v", err)
	}

	if !slices.Equal(rmRes.Removed, []string{testTargetClaude}) ||
		!slices.Equal(rmRes.UnknownTargets, []string{".nonexistent/skills"}) {
		t.Fatalf("partial result = (removed=%v, unknown=%v)", rmRes.Removed, rmRes.UnknownTargets)
	}

	rmLast, err := RemoveTargets(t.Context(), TargetsOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Targets:     []string{testTargetAgents},
		Now:         now,
	})
	if err != nil {
		t.Fatalf("RemoveTargets last: %v", err)
	}

	if !rmLast.EmptyTargetsWarning {
		t.Fatalf("expected EmptyTargetsWarning=true when removing last target")
	}
}

func TestTargets_PreflightPreventsPartialMutation(t *testing.T) {
	t.Parallel()

	t.Run("AddTargets does not mutate ars.json when gitignore is a symlink", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		initGitRepoForTest(t, projDir)

		now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
		if _, err := Init(t.Context(), InitOptions{HomeDir: homeDir, WorkDir: projDir, Now: now}); err != nil {
			t.Fatalf("Init: %v", err)
		}

		extFile := filepath.Join(t.TempDir(), "secret")
		mustWriteFile(t, extFile, "secret\n")
		mustSymlink(t, extFile, filepath.Join(projDir, gitignoreFilename))

		_, err := AddTargets(t.Context(), TargetsOptions{
			HomeDir:     homeDir,
			ProjectRoot: projDir,
			Targets:     []string{testTargetClaude},
			Now:         now,
		})
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("AddTargets(symlink .gitignore) err = %v, want ErrPathEscape", err)
		}

		m, loadErr := schema.LoadManifest(filepath.Join(projDir, ManifestFilename))
		if loadErr != nil {
			t.Fatalf("LoadManifest: %v", loadErr)
		}

		if slices.Contains(m.Targets, testTargetClaude) {
			t.Fatalf("ars.json should not contain %s after failed preflight: %v", testTargetClaude, m.Targets)
		}
	})

	t.Run("RemoveTargets preflights all targets before unlinking first target", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		initGitRepoForTest(t, projDir)
		createTestStoreSkill(t, homeDir, testSkillAlpha)

		now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
		if _, err := Init(t.Context(), InitOptions{
			HomeDir: homeDir,
			WorkDir: projDir,
			Targets: []string{testTargetAgents, testTargetClaude},
			Now:     now,
		}); err != nil {
			t.Fatalf("Init: %v", err)
		}

		if _, err := LinkSkillsToTargets(
			projDir,
			homeDir,
			[]string{testTargetAgents},
			[]string{testSkillAlpha},
			false,
		); err != nil {
			t.Fatalf("LinkSkillsToTargets: %v", err)
		}

		// Make .claude a symlink escaping project root so second target fails preflight.
		escapeDir := t.TempDir()
		mustSymlink(t, escapeDir, filepath.Join(projDir, ".claude"))

		_, err := RemoveTargets(t.Context(), TargetsOptions{
			HomeDir:     homeDir,
			ProjectRoot: projDir,
			Targets:     []string{testTargetAgents, testTargetClaude},
			Now:         now,
		})
		if !errors.Is(err, fsx.ErrPathEscape) {
			t.Fatalf("RemoveTargets(symlink escape) err = %v, want ErrPathEscape", err)
		}

		// First target's symlink must still be intact.
		mustReadlink(t, filepath.Join(projDir, ".agents", "skills", testSkillAlpha))
	})
}

func assertListTargetsAfterAdd(t *testing.T, projDir, homeDir, mPath string) {
	t.Helper()

	mReloaded, err := schema.LoadManifest(mPath)
	if err != nil {
		t.Fatalf("reload manifest: %v", err)
	}

	listed, err := ListTargets(projDir, homeDir, mReloaded)
	if err != nil {
		t.Fatalf("ListTargets: %v", err)
	}

	if len(listed) != 2 || listed[0].Path != testTargetAgents || listed[1].Path != testTargetClaude {
		t.Fatalf("ListTargets = %+v, want [%s, %s]", listed, testTargetAgents, testTargetClaude)
	}

	if listed[1].Managed != 1 || listed[1].Unmanaged != 0 {
		t.Fatalf("ListTargets claude counts = %+v, want managed=1 unmanaged=0", listed[1])
	}
}

func TestTargets_DryRunPreflightRejectsCorruptRegistry(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if _, err := Init(t.Context(), InitOptions{HomeDir: homeDir, WorkDir: projDir, Now: now}); err != nil {
		t.Fatalf("Init: %v", err)
	}

	mustWriteFile(t, filepath.Join(homeDir, ProjectsFilename), "{corrupt")

	if _, err := AddTargets(t.Context(), TargetsOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Targets:     []string{testTargetClaude},
		DryRun:      true,
		Now:         now,
	}); !errors.Is(err, schema.ErrCorruptJSON) {
		t.Fatalf("AddTargets(--dry-run) err = %v, want ErrCorruptJSON", err)
	}

	if _, err := RemoveTargets(t.Context(), TargetsOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Targets:     []string{testTargetAgents},
		DryRun:      true,
		Now:         now,
	}); !errors.Is(err, schema.ErrCorruptJSON) {
		t.Fatalf("RemoveTargets(--dry-run) err = %v, want ErrCorruptJSON", err)
	}
}
