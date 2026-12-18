package project

import (
	"ars/internal/schema"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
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

	if !slices.Equal(rmRes.Removed, []string{testTargetClaude}) || !slices.Equal(rmRes.UnknownTargets, []string{".nonexistent/skills"}) {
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
