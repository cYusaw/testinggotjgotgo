package syncer_test

import (
	"errors"
	"fmt"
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

	if _, err := library.New(testCtx(t), library.NewOptions{
		HomeDir:     homeDir,
		Name:        testGuardedSkill,
		Description: "Guarded skill.",
		Now:         func() time.Time { return now },
	}); err != nil {
		t.Fatalf("library.New: %v", err)
	}

	for _, dir := range []string{projRoot, staleDir} {
		if _, err := project.Init(testCtx(t), project.InitOptions{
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

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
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

	blockedRes, err := syncer.Remove(testCtx(t), library.RemoveOptions{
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

	forceRes, err := syncer.Remove(testCtx(t), library.RemoveOptions{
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

	if _, err := library.New(testCtx(t), library.NewOptions{
		HomeDir:     homeDir,
		Name:        "race-skill",
		Description: "Race skill.",
		Now:         func() time.Time { return now },
	}); err != nil {
		t.Fatalf("library.New: %v", err)
	}

	if _, err := project.Init(testCtx(t), project.InitOptions{
		HomeDir: homeDir,
		WorkDir: projRoot,
		Targets: []string{".agents/skills"},
		Now:     now,
	}); err != nil {
		t.Fatalf("project.Init: %v", err)
	}

	_, err := syncer.Remove(testCtx(t), library.RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{"race-skill"},
		BeforeLockHook: func() error {
			_, enableErr := project.Enable(testCtx(t), project.ActivateOptions{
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

func TestRemoveMultiSkill_BlocksAndForcesWithStaleDedup(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 20, 12, 10, 0, 0, time.UTC)
	homeDir := t.TempDir()
	projA := t.TempDir()
	projB := t.TempDir()
	staleDir := t.TempDir()

	for _, name := range []string{"rm-multi-a", "rm-multi-b", "rm-multi-free"} {
		if _, err := library.New(testCtx(t), library.NewOptions{
			HomeDir:     homeDir,
			Name:        name,
			Description: "Skill " + name,
			Now:         func() time.Time { return now },
		}); err != nil {
			t.Fatalf("library.New(%s): %v", name, err)
		}
	}

	for _, dir := range []string{projA, projB, staleDir} {
		if _, err := project.Init(testCtx(t), project.InitOptions{
			HomeDir: homeDir,
			WorkDir: dir,
			Targets: []string{".agents/skills"},
			Now:     now,
		}); err != nil {
			t.Fatalf("project.Init(%s): %v", dir, err)
		}
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projA,
		Skills:      []string{"rm-multi-a", "rm-multi-b"},
		Now:         now,
	}); err != nil {
		t.Fatalf("project.Enable(projA): %v", err)
	}

	if _, err := project.Enable(testCtx(t), project.ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projB,
		Skills:      []string{"rm-multi-b"},
		Now:         now,
	}); err != nil {
		t.Fatalf("project.Enable(projB): %v", err)
	}

	if err := os.RemoveAll(staleDir); err != nil {
		t.Fatalf("remove staleDir: %v", err)
	}

	res, err := syncer.Remove(testCtx(t), library.RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{"rm-multi-a", "rm-multi-b", "rm-multi-free"},
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("syncer.Remove(mixed): %v", err)
	}

	if len(res.Blocked) != 2 || len(res.Removed) != 1 || res.Removed[0].Skill != "rm-multi-free" {
		t.Fatalf("unexpected mixed remove result: blocked=%+v removed=%+v", res.Blocked, res.Removed)
	}

	if !slices.Equal(res.StaleProjects, []string{staleDir}) {
		t.Fatalf("StaleProjects = %v, want [%s]", res.StaleProjects, staleDir)
	}

	wantB := []string{projA, projB}
	slices.Sort(wantB)

	forceRes, err := syncer.Remove(testCtx(t), library.RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{"rm-multi-a", "rm-multi-b"},
		Force:   true,
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("syncer.Remove(force): %v", err)
	}

	if len(forceRes.Removed) != 2 {
		t.Fatalf("expected 2 forced removals, got %+v", forceRes.Removed)
	}

	bySkill := make(map[string]library.RemovedSkillItem, len(forceRes.Removed))
	for _, r := range forceRes.Removed {
		bySkill[r.Skill] = r
	}

	if !slices.Equal(bySkill["rm-multi-a"].AffectedProjects, []string{projA}) {
		t.Fatalf("rm-multi-a AffectedProjects = %v, want [%s]", bySkill["rm-multi-a"].AffectedProjects, projA)
	}

	if !slices.Equal(bySkill["rm-multi-b"].AffectedProjects, wantB) {
		t.Fatalf("rm-multi-b AffectedProjects = %v, want %v", bySkill["rm-multi-b"].AffectedProjects, wantB)
	}

	if !slices.Equal(forceRes.StaleProjects, []string{staleDir}) {
		t.Fatalf("force StaleProjects = %v, want [%s]", forceRes.StaleProjects, staleDir)
	}
}

func BenchmarkRemoveDryRunMultiSkill(b *testing.B) {
	const projectCount = 20

	now := time.Date(2026, 12, 20, 12, 15, 0, 0, time.UTC)
	homeDir := b.TempDir()

	allSkills := make([]string, 30)
	for i := range allSkills {
		name := fmt.Sprintf("bench-rm-skill-%02d", i)
		allSkills[i] = name

		if _, err := library.New(b.Context(), library.NewOptions{
			HomeDir:     homeDir,
			Name:        name,
			Description: "Bench skill " + name,
			Now:         func() time.Time { return now },
		}); err != nil {
			b.Fatalf("library.New(%s): %v", name, err)
		}
	}

	for p := range projectCount {
		projDir := filepath.Join(b.TempDir(), fmt.Sprintf("proj-%02d", p))
		if err := os.MkdirAll(projDir, 0o750); err != nil {
			b.Fatalf("mkdir %s: %v", projDir, err)
		}

		if _, err := project.Init(b.Context(), project.InitOptions{
			HomeDir: homeDir,
			WorkDir: projDir,
			Targets: []string{".agents/skills"},
			Now:     now,
		}); err != nil {
			b.Fatalf("project.Init: %v", err)
		}

		if _, err := project.Enable(b.Context(), project.ActivateOptions{
			HomeDir:     homeDir,
			ProjectRoot: projDir,
			Skills:      []string{allSkills[p%len(allSkills)]},
			Now:         now,
		}); err != nil {
			b.Fatalf("project.Enable: %v", err)
		}
	}

	for _, n := range []int{1, 10, 30} {
		skills := allSkills[:n]

		b.Run(fmt.Sprintf("N=%d_P=%d", n, projectCount), func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				if _, err := syncer.Remove(b.Context(), library.RemoveOptions{
					HomeDir: homeDir,
					Skills:  skills,
					DryRun:  true,
				}); err != nil {
					b.Fatalf("syncer.Remove: %v", err)
				}
			}
		})
	}
}
