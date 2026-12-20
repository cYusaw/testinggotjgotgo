package syncer_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/syncer"
)

const testGuardedSkill = "guarded-skill"

func seedGuardedRemoveFixture(t *testing.T, now time.Time) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projRoot := t.TempDir()
	staleDir := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir:     homeDir,
		Name:        testGuardedSkill,
		Description: "Guarded skill.",
		Now:         func() time.Time { return now },
	}); err != nil {
		t.Fatalf("library.New: %v", err)
	}

	for _, dir := range []string{projRoot, staleDir} {
		if _, err := project.Init(t.Context(), project.InitOptions{
			HomeDir: homeDir,
			WorkDir: dir,
			Targets: []string{".agents/skills"},
			Now:     now,
		}); err != nil {
			t.Fatalf("project.Init(%s): %v", dir, err)
		}
	}

	if err := os.RemoveAll(staleDir); err != nil {
		t.Fatalf("remove staleDir: %v", err)
	}

	if _, err := project.Enable(t.Context(), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projRoot,
		Skills:      []string{testGuardedSkill},
		Now:         now,
	}); err != nil {
		t.Fatalf("project.Enable: %v", err)
	}

	return homeDir, projRoot
}

func TestRemove_BlocksReferencedProjectAndDetectsLockedDrift(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	homeDir, _ := seedGuardedRemoveFixture(t, now)

	blockedRes, err := syncer.Remove(t.Context(), library.RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{testGuardedSkill},
	})
	if err != nil {
		t.Fatalf("syncer.Remove(blocked): %v", err)
	}

	if !blockedRes.HasFindings() || len(blockedRes.Blocked) != 1 || len(blockedRes.Removed) != 0 {
		t.Fatalf("expected 1 blocked skill, got %+v", blockedRes)
	}

	if len(blockedRes.StaleProjects) != 1 {
		t.Fatalf("expected 1 stale project, got %v", blockedRes.StaleProjects)
	}

	joinedHints := strings.Join(blockedRes.Blocked[0].Hints, "\n")
	if !strings.Contains(joinedHints, "disable "+testGuardedSkill) {
		t.Fatalf("expected disable detach hint, got %q", joinedHints)
	}

	forceRes, err := syncer.Remove(t.Context(), library.RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{testGuardedSkill},
		Force:   true,
	})
	if err != nil {
		t.Fatalf("syncer.Remove(--force): %v", err)
	}

	if forceRes.HasFindings() || len(forceRes.Removed) != 1 {
		t.Fatalf("expected forced removal success, got %+v", forceRes)
	}

	if len(forceRes.Removed[0].AffectedProjects) != 1 || forceRes.Removed[0].BackupReason != schema.ReasonRemove {
		t.Fatalf("unexpected forced removal item: %+v", forceRes.Removed[0])
	}
}

func TestRemove_LockedRecheckDetectsConcurrentEnable(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()
	now := time.Date(2026, 12, 20, 12, 5, 0, 0, time.UTC)

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir:     homeDir,
		Name:        "race-skill",
		Description: "Race skill.",
		Now:         func() time.Time { return now },
	}); err != nil {
		t.Fatalf("library.New: %v", err)
	}

	if _, err := project.Init(t.Context(), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projRoot,
		Targets: []string{".agents/skills"},
		Now:     now,
	}); err != nil {
		t.Fatalf("project.Init: %v", err)
	}

	_, err := syncer.Remove(t.Context(), library.RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{"race-skill"},
		BeforeLockHook: func() error {
			_, enableErr := project.Enable(t.Context(), project.ActivateOptions{
				HomeDir:     homeDir,
				ProjectRoot: projRoot,
				Skills:      []string{"race-skill"},
				Now:         now,
			})

			return enableErr
		},
	})

	var driftErr *library.LockDriftError
	if !errors.As(err, &driftErr) {
		t.Fatalf("expected *library.LockDriftError on concurrent enable, got %v", err)
	}

	if !slices.Contains([]string{driftErr.Skill}, "race-skill") {
		t.Fatalf("unexpected drift skill %q", driftErr.Skill)
	}

	if _, statErr := os.Stat(filepath.Join(homeDir, "store", "race-skill")); statErr != nil {
		t.Fatalf("skill should remain in store after drift abort: %v", statErr)
	}
}
