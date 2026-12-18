package project

import (
	"ars/internal/fsx"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinkSkillsToTargets_CreateRepairConflictAndLinkedSkill(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	createTestStoreSkill(t, homeDir, testSkillAlpha)
	createTestStoreSkill(t, homeDir, testSkillBeta)

	extDir := filepath.Join(t.TempDir(), "external-gamma")
	mustMkdirAll(t, extDir)
	mustWriteFile(t, filepath.Join(extDir, "SKILL.md"), "---\nname: gamma\ndescription: ext\n---\n")
	mustSymlink(t, extDir, filepath.Join(homeDir, StoreDirName, "gamma"))

	targetADir := filepath.Join(projRoot, filepath.FromSlash(testTargetAgents))
	mustMkdirAll(t, targetADir)

	canonStore, err := CanonicalStoreDir(homeDir)
	if err != nil {
		t.Fatalf("CanonicalStoreDir: %v", err)
	}

	mustSymlink(t, filepath.Join(canonStore, testSkillAlpha), filepath.Join(targetADir, testSkillBeta))

	unmanagedAlpha := filepath.Join(targetADir, testSkillAlpha)
	mustMkdirAll(t, unmanagedAlpha)
	markerFile := filepath.Join(unmanagedAlpha, "keep.txt")
	mustWriteFile(t, markerFile, "do not touch")

	res, err := LinkSkillsToTargets(
		projRoot,
		homeDir,
		[]string{testTargetAgents, testTargetClaude},
		[]string{testSkillAlpha, testSkillBeta, "gamma", "missing-one"},
		false,
	)
	if err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	assertLinkResult(t, res, projRoot, targetADir, canonStore, markerFile)

	res2, err := LinkSkillsToTargets(
		projRoot,
		homeDir,
		[]string{testTargetAgents, testTargetClaude},
		[]string{testSkillAlpha, testSkillBeta, "gamma"},
		false,
	)
	if err != nil {
		t.Fatalf("second LinkSkillsToTargets: %v", err)
	}

	if len(res2.Actions) != 0 || len(res2.Conflicts) != 1 {
		t.Fatalf("second run = (actions=%d, conflicts=%d), want (0, 1)", len(res2.Actions), len(res2.Conflicts))
	}
}

func assertLinkResult(
	t *testing.T,
	res LinkResult,
	projRoot, targetADir, canonStore, markerFile string,
) {
	t.Helper()

	if len(res.MissingStore) != 1 || res.MissingStore[0] != "missing-one" {
		t.Fatalf("MissingStore = %v, want [missing-one]", res.MissingStore)
	}

	if len(res.Conflicts) != 1 || res.Conflicts[0].Target != testTargetAgents || res.Conflicts[0].Skill != testSkillAlpha {
		t.Fatalf("Conflicts = %+v, want 1 conflict on %s/%s", res.Conflicts, testTargetAgents, testSkillAlpha)
	}

	wantHint := "Run 'ars import .agents/skills/alpha --move --on-conflict replace' to adopt it, or rename/remove it manually"
	if res.Conflicts[0].Hint != wantHint {
		t.Fatalf("conflict hint = %q, want %q", res.Conflicts[0].Hint, wantHint)
	}

	if mustReadFile(t, markerFile) != "do not touch" {
		t.Fatalf("unmanaged directory was modified")
	}

	if got := mustReadlink(t, filepath.Join(targetADir, testSkillBeta)); got != filepath.Join(canonStore, testSkillBeta) {
		t.Fatalf("beta dest = %q, want %q", got, filepath.Join(canonStore, testSkillBeta))
	}

	alphaB := filepath.Join(projRoot, filepath.FromSlash(testTargetClaude), testSkillAlpha)
	if got := mustReadlink(t, alphaB); got != filepath.Join(canonStore, testSkillAlpha) {
		t.Fatalf("targetB/alpha dest = %q, want %q", got, filepath.Join(canonStore, testSkillAlpha))
	}

	if got := mustReadlink(t, filepath.Join(targetADir, "gamma")); got != filepath.Join(canonStore, "gamma") {
		t.Fatalf("gamma dest = %q, want %q", got, filepath.Join(canonStore, "gamma"))
	}
}

func TestRemoveTarget_EmptyDeletedNonEmptyPreserved(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	createTestStoreSkill(t, homeDir, testSkillAlpha)

	if _, err := LinkSkillsToTargets(projRoot, homeDir, []string{testTargetAgents}, []string{testSkillAlpha}, false); err != nil {
		t.Fatalf("link target1: %v", err)
	}

	actions, err := RemoveTarget(projRoot, homeDir, testTargetAgents, false)
	if err != nil {
		t.Fatalf("RemoveTarget empty: %v", err)
	}

	if len(actions) != 2 {
		t.Fatalf("actions = %+v, want unlink + remove-target-dir", actions)
	}

	if _, statErr := os.Stat(filepath.Join(projRoot, ".agents", "skills")); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty target dir to be removed, stat err = %v", statErr)
	}

	if _, err := LinkSkillsToTargets(projRoot, homeDir, []string{testTargetClaude}, []string{testSkillAlpha}, false); err != nil {
		t.Fatalf("link target2: %v", err)
	}

	keepPath := filepath.Join(projRoot, ".claude", "skills", "README.md")
	mustWriteFile(t, keepPath, "keep")

	actions2, err := RemoveTarget(projRoot, homeDir, testTargetClaude, false)
	if err != nil {
		t.Fatalf("RemoveTarget non-empty: %v", err)
	}

	if len(actions2) != 1 || !strings.HasPrefix(actions2[0].Detail, "unlinked") {
		t.Fatalf("actions2 = %+v, want only unlink action", actions2)
	}

	if _, statErr := os.Stat(keepPath); statErr != nil {
		t.Fatalf("unmanaged file should be preserved: %v", statErr)
	}
}

func TestLinkSkillsToTargets_RefusesTargetSymlinkEscape(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()
	outsideDir := t.TempDir()

	createTestStoreSkill(t, homeDir, testSkillAlpha)
	mustSymlink(t, outsideDir, filepath.Join(projRoot, ".agents"))

	_, err := LinkSkillsToTargets(
		projRoot,
		homeDir,
		[]string{testTargetAgents},
		[]string{testSkillAlpha},
		false,
	)
	if !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("LinkSkillsToTargets escape err = %v, want ErrPathEscape", err)
	}

	_, err = RemoveTarget(projRoot, homeDir, testTargetAgents, false)
	if !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("RemoveTarget escape err = %v, want ErrPathEscape", err)
	}
}

func TestLinkSkillsToTargets_DanglingLinkedSkillIdempotent(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	storeDir := filepath.Join(homeDir, StoreDirName)
	mustMkdirAll(t, storeDir)
	mustSymlink(t, filepath.Join(t.TempDir(), "missing-target"), filepath.Join(storeDir, "dangling-linked"))

	res1, err := LinkSkillsToTargets(
		projRoot,
		homeDir,
		[]string{testTargetAgents},
		[]string{"dangling-linked"},
		false,
	)
	if err != nil {
		t.Fatalf("first LinkSkillsToTargets: %v", err)
	}

	if len(res1.Actions) != 1 || res1.Actions[0].Kind != "link" {
		t.Fatalf("first actions = %+v, want 1 link action", res1.Actions)
	}

	res2, err := LinkSkillsToTargets(
		projRoot,
		homeDir,
		[]string{testTargetAgents},
		[]string{"dangling-linked"},
		false,
	)
	if err != nil {
		t.Fatalf("second LinkSkillsToTargets: %v", err)
	}

	if len(res2.Actions) != 0 {
		t.Fatalf("second actions = %+v, want 0 (idempotent for dangling linked skill)", res2.Actions)
	}
}
