package project

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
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

	canonStore, err := schema.CanonicalStoreDir(homeDir)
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

	if _, statErr := os.Stat(filepath.Join(projRoot, ".agents", "skills")); !errors.Is(statErr, fs.ErrNotExist) {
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

func TestSymlinks_DiscoverUnmanagedStaleAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	createTestStoreSkill(t, homeDir, testSkillAlpha)
	createTestStoreSkill(t, homeDir, testSkillBeta)

	// DryRun link should plan actions without creating target dir or symlink.
	dryRes, err := LinkSkillsToTargets(
		projDir,
		homeDir,
		[]string{testTargetAgents},
		[]string{testSkillAlpha},
		true,
	)
	if err != nil || len(dryRes.Actions) != 1 {
		t.Fatalf("LinkSkillsToTargets(dryRun) = (%+v, %v), want 1 planned action", dryRes, err)
	}

	if _, statErr := os.Lstat(filepath.Join(projDir, ".agents")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("dryRun created .agents: %v", statErr)
	}

	// Live link alpha + beta.
	if _, err := LinkSkillsToTargets(
		projDir,
		homeDir,
		[]string{testTargetAgents},
		[]string{testSkillAlpha, testSkillBeta},
		false,
	); err != nil {
		t.Fatalf("LinkSkillsToTargets(live): %v", err)
	}

	assertUnmanagedStaleAndBlocker(t, projDir, homeDir)
}

func assertUnmanagedStaleAndBlocker(t *testing.T, projDir, homeDir string) {
	t.Helper()

	// Add an unmanaged local skill directory containing SKILL.md.
	unmanagedDir := filepath.Join(projDir, ".agents", "skills", "custom-local")
	mustMkdirAll(t, unmanagedDir)
	mustWriteFile(t, filepath.Join(unmanagedDir, "SKILL.md"), "---\nname: custom-local\n---\n")

	count, targets, err := DiscoverUnmanagedSkills(projDir, homeDir, []string{testTargetAgents})
	if err != nil || count != 1 || !slices.Equal(targets, []string{testTargetAgents}) {
		t.Fatalf("DiscoverUnmanagedSkills = (%d, %v, %v), want (1, [%s], nil)", count, targets, err, testTargetAgents)
	}

	managed, unmanaged, err := InspectTarget(projDir, homeDir, testTargetAgents)
	if err != nil || managed != 2 || unmanaged != 1 {
		t.Fatalf("InspectTarget = (%d, %d, %v), want (2, 1, nil)", managed, unmanaged, err)
	}

	// With only alpha active, beta is a stale managed symlink.
	stale, err := HasStaleManagedSymlinks(projDir, homeDir, []string{testTargetAgents}, []string{testSkillAlpha})
	if err != nil || !stale {
		t.Fatalf("HasStaleManagedSymlinks = (%v, %v), want (true, nil)", stale, err)
	}

	// RemoveTarget dryRun should not unlink managed symlinks.
	rmDry, err := RemoveTarget(projDir, homeDir, testTargetAgents, true)
	if err != nil || len(rmDry) != 2 {
		t.Fatalf("RemoveTarget(dryRun) = (%d actions, %v), want 2", len(rmDry), err)
	}

	mustReadlink(t, filepath.Join(projDir, ".agents", "skills", testSkillAlpha))

	// Non-directory path component should fail resolveContainedTargetDir.
	mustWriteFile(t, filepath.Join(projDir, "blocker"), "file")

	if _, err := LinkSkillsToTargets(
		projDir,
		homeDir,
		[]string{"blocker/skills"},
		[]string{testSkillAlpha},
		false,
	); err == nil {
		t.Fatalf("expected error when target parent is a regular file")
	}
}

func TestSymlinks_RepairNonCanonicalAndPreserveNonEmptyTarget(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	createTestStoreSkill(t, homeDir, testSkillAlpha)

	// Clean HasStaleManagedSymlinks on missing target dir returns false.
	if stale, err := HasStaleManagedSymlinks(projDir, homeDir, []string{testTargetAgents}, []string{testSkillAlpha}); err != nil || stale {
		t.Fatalf("HasStaleManagedSymlinks(missing dir) = (%v, %v), want (false, nil)", stale, err)
	}

	// Create a relative symlink pointing to the canonical store skill (managed, non-canonical rawDest).
	targetDir := filepath.Join(projDir, ".agents", "skills")
	mustMkdirAll(t, targetDir)

	storeSkill := filepath.Join(homeDir, "store", testSkillAlpha)

	relDest, err := filepath.Rel(targetDir, storeSkill)
	if err != nil {
		t.Fatalf("filepath.Rel: %v", err)
	}

	linkPath := filepath.Join(targetDir, testSkillAlpha)
	mustSymlink(t, relDest, linkPath)

	// LinkSkillsToTargets should repair relative symlink to canonical absolute destination.
	res, err := LinkSkillsToTargets(projDir, homeDir, []string{testTargetAgents}, []string{testSkillAlpha}, false)
	if err != nil || len(res.Actions) != 1 || res.Actions[0].Kind != "repair-link" {
		t.Fatalf("LinkSkillsToTargets(repair relative) = (%+v, %v), want 1 repair action", res, err)
	}

	// With alpha active, HasStaleManagedSymlinks is false.
	if stale, err := HasStaleManagedSymlinks(projDir, homeDir, []string{testTargetAgents}, []string{testSkillAlpha}); err != nil || stale {
		t.Fatalf("HasStaleManagedSymlinks(clean) = (%v, %v), want (false, nil)", stale, err)
	}

	// Add an unmanaged file in targetDir, then RemoveTarget should unlink alpha but keep targetDir.
	mustWriteFile(t, filepath.Join(targetDir, "keep.txt"), "keep")

	if _, err := RemoveTarget(projDir, homeDir, testTargetAgents, false); err != nil {
		t.Fatalf("RemoveTarget: %v", err)
	}

	if _, err := os.Stat(filepath.Join(targetDir, "keep.txt")); err != nil {
		t.Fatalf("expected unmanaged keep.txt and targetDir to be preserved: %v", err)
	}
}

func TestUnlinkSkillsFromTargets_DanglingUnmanagedAndMissingDir(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	canonStore, err := schema.CanonicalStoreDir(homeDir)
	if err != nil {
		t.Fatalf("CanonicalStoreDir: %v", err)
	}

	targetDir := filepath.Join(projRoot, filepath.FromSlash(testTargetAgents))
	mustMkdirAll(t, targetDir)

	// Managed dangling symlink pointing to a non-existent skill inside canonical store.
	danglingLink := filepath.Join(targetDir, testSkillAlpha)
	mustSymlink(t, filepath.Join(canonStore, testSkillAlpha), danglingLink)

	// Unmanaged symlink pointing outside the canonical store.
	externalDir := t.TempDir()
	unmanagedLink := filepath.Join(targetDir, testSkillBeta)
	mustSymlink(t, externalDir, unmanagedLink)

	actions, err := UnlinkSkillsFromTargets(UnlinkOptions{
		ProjectRoot: projRoot,
		HomeDir:     homeDir,
		Targets:     []string{testTargetAgents, testTargetClaude},
		Skills:      []string{testSkillAlpha, testSkillBeta},
		DryRun:      false,
	})
	if err != nil {
		t.Fatalf("UnlinkSkillsFromTargets: %v", err)
	}

	if len(actions) != 1 || actions[0].Skill != testSkillAlpha {
		t.Fatalf("expected 1 unlink action for %s, got %+v", testSkillAlpha, actions)
	}

	if _, statErr := os.Lstat(danglingLink); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("expected managed dangling symlink removed, err=%v", statErr)
	}

	if got := mustReadlink(t, unmanagedLink); got != externalDir {
		t.Fatalf("expected unmanaged symlink preserved (%q), got %q", externalDir, got)
	}
}

func TestScanTargets_SinglePassMissingAndContainment(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	createTestStoreSkill(t, homeDir, testSkillAlpha)

	if _, err := LinkSkillsToTargets(projRoot, homeDir, []string{testTargetAgents}, []string{testSkillAlpha}, false); err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	unmanagedDir := filepath.Join(projRoot, filepath.FromSlash(testTargetAgents), "custom-dir")
	mustMkdirAll(t, unmanagedDir)

	snaps, err := ScanTargets(projRoot, homeDir, []string{testTargetClaude, testTargetAgents, testTargetAgents})
	if err != nil {
		t.Fatalf("ScanTargets: %v", err)
	}

	if len(snaps) != 2 {
		t.Fatalf("ScanTargets len = %d, want 2", len(snaps))
	}

	if snaps[0].Target != testTargetAgents || !snaps[0].Exists || snaps[0].Managed != 1 || snaps[0].Unmanaged != 1 {
		t.Fatalf("snaps[0] = %+v, want %s exists=true managed=1 unmanaged=1", snaps[0], testTargetAgents)
	}

	if got, ok := snaps[0].ByName[testSkillAlpha]; !ok || got.Kind != fsx.EntryManaged || got.RawTarget == "" {
		t.Fatalf("ByName[%s] = (%+v, %v), want EntryManaged with RawTarget", testSkillAlpha, got, ok)
	}

	if snaps[1].Target != testTargetClaude || snaps[1].Exists || snaps[1].Managed != 0 || snaps[1].Unmanaged != 0 {
		t.Fatalf("snaps[1] = %+v, want %s exists=false managed=0 unmanaged=0", snaps[1], testTargetClaude)
	}

	// Verify scanTargetWithClassifier reads the directory exactly once.
	classifier, err := fsx.NewTargetClassifier(filepath.Join(homeDir, StoreDirName))
	if err != nil {
		t.Fatalf("NewTargetClassifier: %v", err)
	}

	readDirCalls := 0
	if _, err := scanTargetWithClassifier(projRoot, testTargetAgents, classifier, func(dir string) ([]os.DirEntry, error) {
		readDirCalls++

		return os.ReadDir(dir)
	}); err != nil {
		t.Fatalf("scanTargetWithClassifier: %v", err)
	}

	if readDirCalls != 1 {
		t.Fatalf("readDirCalls = %d, want 1", readDirCalls)
	}

	// Verify symlink containment check is preserved.
	outside := t.TempDir()
	mustSymlink(t, outside, filepath.Join(projRoot, ".escape"))

	if _, err := ScanTarget(projRoot, homeDir, ".escape/skills"); !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("ScanTarget(symlink traversal) = %v, want ErrPathEscape", err)
	}
}

func TestReconcileTargets_SinglePassAndEdgeCases(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()
	storeDir := filepath.Join(homeDir, StoreDirName)

	for _, name := range []string{testSkillAlpha, testSkillBeta, "gamma", "stale-one"} {
		createTestStoreSkill(t, homeDir, name)
	}

	// Create a linked skill in the store whose external directory is gone.
	mustSymlink(t, filepath.Join(t.TempDir(), "deleted-external"), filepath.Join(storeDir, "broken-linked"))

	canonStoreDir := fsx.CanonicalPath(storeDir)
	targetDir := filepath.Join(projRoot, filepath.FromSlash(testTargetAgents))
	mustMkdirAll(t, targetDir)

	// alpha: already canonical (should be no-op).
	mustSymlink(t, filepath.Join(canonStoreDir, testSkillAlpha), filepath.Join(targetDir, testSkillAlpha))

	// beta: relative managed symlink (should be repaired to canonical path).
	relBeta, err := filepath.Rel(targetDir, filepath.Join(storeDir, testSkillBeta))
	if err != nil {
		t.Fatalf("filepath.Rel: %v", err)
	}

	mustSymlink(t, relBeta, filepath.Join(targetDir, testSkillBeta))

	// broken-linked: dangling managed symlink whose store symlink still exists (must be preserved).
	mustSymlink(t, filepath.Join(canonStoreDir, "broken-linked"), filepath.Join(targetDir, "broken-linked"))

	// gone-store: active skill missing from store with dangling managed symlink (must be stale).
	mustSymlink(t, filepath.Join(canonStoreDir, "gone-store"), filepath.Join(targetDir, "gone-store"))

	// stale-one: inactive managed symlink (must be stale).
	mustSymlink(t, filepath.Join(canonStoreDir, "stale-one"), filepath.Join(targetDir, "stale-one"))

	// conflict-skill: unmanaged directory blocking an active skill.
	createTestStoreSkill(t, homeDir, "conflict-skill")
	mustMkdirAll(t, filepath.Join(targetDir, "conflict-skill"))

	activeSkills := []string{testSkillAlpha, testSkillBeta, "gamma", "broken-linked", "gone-store", "conflict-skill"}
	targets := []string{testTargetAgents, testTargetClaude}

	// Dry-run with Prune=true must not mutate the filesystem.
	dryRes, err := ReconcileTargets(ReconcileTargetsOptions{
		ProjectRoot: projRoot,
		HomeDir:     homeDir,
		Targets:     targets,
		Skills:      activeSkills,
		Prune:       true,
		DryRun:      true,
	})
	if err != nil {
		t.Fatalf("ReconcileTargets(dry-run): %v", err)
	}

	if len(dryRes.Link.MissingStore) != 1 || dryRes.Link.MissingStore[0] != "gone-store" {
		t.Fatalf("dry MissingStore = %v, want [gone-store]", dryRes.Link.MissingStore)
	}

	if len(dryRes.Link.Conflicts) != 1 || dryRes.Link.Conflicts[0].Skill != "conflict-skill" {
		t.Fatalf("dry Conflicts = %+v, want 1 conflict for conflict-skill", dryRes.Link.Conflicts)
	}

	if len(dryRes.Stale) != 2 || len(dryRes.PruneActions) != 2 {
		t.Fatalf("dry Stale=%d PruneActions=%d, want 2 each (%+v)", len(dryRes.Stale), len(dryRes.PruneActions), dryRes.Stale)
	}

	if got := mustReadlink(t, filepath.Join(targetDir, testSkillBeta)); got != relBeta {
		t.Fatalf("dry-run mutated beta symlink to %q, want %q", got, relBeta)
	}

	// Live run with Prune=true reconciles links and prunes stale symlinks in one pass.
	liveRes, err := ReconcileTargets(ReconcileTargetsOptions{
		ProjectRoot: projRoot,
		HomeDir:     homeDir,
		Targets:     targets,
		Skills:      activeSkills,
		Prune:       true,
		DryRun:      false,
	})
	if err != nil {
		t.Fatalf("ReconcileTargets(live): %v", err)
	}

	if len(liveRes.PruneActions) != 2 {
		t.Fatalf("live PruneActions = %+v, want 2", liveRes.PruneActions)
	}

	// beta must be repaired to canonical destination.
	if got := mustReadlink(t, filepath.Join(targetDir, testSkillBeta)); got != filepath.Join(canonStoreDir, testSkillBeta) {
		t.Fatalf("beta target = %q, want %q", got, filepath.Join(canonStoreDir, testSkillBeta))
	}

	// broken-linked must be preserved.
	if got := mustReadlink(t, filepath.Join(targetDir, "broken-linked")); got != filepath.Join(canonStoreDir, "broken-linked") {
		t.Fatalf("broken-linked target = %q, want preserved", got)
	}

	// stale-one and gone-store must be pruned.
	for _, pruned := range []string{"stale-one", "gone-store"} {
		if _, statErr := os.Lstat(filepath.Join(targetDir, pruned)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("expected %s to be pruned, statErr=%v", pruned, statErr)
		}
	}

	// gamma must be linked in both targets (including previously missing .claude/skills).
	for _, target := range targets {
		linkPath := filepath.Join(projRoot, filepath.FromSlash(target), "gamma")
		if got := mustReadlink(t, linkPath); got != filepath.Join(canonStoreDir, "gamma") {
			t.Fatalf("%s/gamma target = %q, want %q", target, got, filepath.Join(canonStoreDir, "gamma"))
		}
	}
}
