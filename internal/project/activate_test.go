package project

import (
	"ars/internal/schema"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const testPinnedRef = "v2.0.0"

func assertSkillLinkedInTargets(t *testing.T, projDir, skill, wantDest string, targets []string) {
	t.Helper()

	for _, target := range targets {
		link := filepath.Join(projDir, target, skill)
		if got := mustReadlink(t, link); got != wantDest {
			t.Fatalf("symlink %s = %q, want %q", link, got, wantDest)
		}
	}
}

func assertSkillUnlinkedInTargets(t *testing.T, projDir, skill string, targets []string) {
	t.Helper()

	for _, target := range targets {
		link := filepath.Join(projDir, target, skill)
		if _, statErr := os.Lstat(link); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected %s to be unlinked, stat err=%v", link, statErr)
		}
	}
}

func mustLoadManifestForTest(t *testing.T, projDir string) *schema.Manifest {
	t.Helper()

	m, err := schema.LoadManifest(filepath.Join(projDir, ManifestFilename))
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	return m
}

func mustEnable(t *testing.T, opts ActivateOptions) ActivateResult {
	t.Helper()

	res, err := Enable(t.Context(), opts)
	if err != nil {
		t.Fatalf("Enable(%+v) failed: %v", opts, err)
	}

	return res
}

func mustDisable(t *testing.T, opts ActivateOptions) ActivateResult {
	t.Helper()

	res, err := Disable(t.Context(), opts)
	if err != nil {
		t.Fatalf("Disable(%+v) failed: %v", opts, err)
	}

	return res
}

func setupActivateProject(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	initGitRepoForTest(t, projDir)

	createTestStoreSkill(t, homeDir, testSkillAlpha)
	createTestStoreSkill(t, homeDir, testSkillBeta)
	createTestStoreSkill(t, homeDir, testSkillPRReview)

	lf := schema.NewLockFile()
	lf.Skills[testSkillAlpha] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: testRepoURL,
		Ref:    testPinnedRef,
		Pinned: true,
	}
	lf.Skills[testSkillBeta] = schema.LockEntry{
		Kind: schema.KindLocal,
	}
	lf.Skills[testSkillPRReview] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: testRepoURL,
	}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	_, err := Init(t.Context(), InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{testTargetAgents, testTargetClaude},
		Now:     time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}

	return homeDir, projDir
}

func TestEnableTwoTargetsAndDisableRestore(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	enRes := mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
		Now:         time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC),
	})

	if len(enRes.Conflicts) != 0 || len(enRes.MissingStore) != 0 || len(enRes.UnknownItems) != 0 {
		t.Fatalf("unexpected issues: %+v", enRes)
	}

	// Both targets must have managed symlinks to canonical store/alpha.
	canonStore, err := CanonicalStoreDir(homeDir)
	if err != nil {
		t.Fatalf("CanonicalStoreDir: %v", err)
	}

	wantDest := filepath.Join(canonStore, testSkillAlpha)
	targets := []string{testTargetAgents, testTargetClaude}
	assertSkillLinkedInTargets(t, projDir, testSkillAlpha, wantDest, targets)

	// Manifest must record enabled skill and pinned git source.
	m := mustLoadManifestForTest(t, projDir)

	if !slices.Equal(m.Enabled, []string{testSkillAlpha}) {
		t.Fatalf("m.Enabled = %v, want [%s]", m.Enabled, testSkillAlpha)
	}

	src, ok := m.Sources[testSkillAlpha]
	if !ok || src.Source != testRepoURL || src.Ref != testPinnedRef {
		t.Fatalf("m.Sources[alpha] = %+v (ok=%v), want source=%q ref=v2.0.0", src, ok, testRepoURL)
	}

	// Disable removes managed symlinks from all targets while preserving store.
	disRes := mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
		Now:         time.Date(2026, 12, 18, 14, 0, 0, 0, time.UTC),
	})

	if disRes.BudgetDelta.Delta >= 0 {
		t.Fatalf("expected negative budget delta on disable, got %+v", disRes.BudgetDelta)
	}

	assertSkillUnlinkedInTargets(t, projDir, testSkillAlpha, targets)

	// Store copy remains intact.
	if _, statErr := os.Stat(filepath.Join(homeDir, StoreDirName, testSkillAlpha, "SKILL.md")); statErr != nil {
		t.Fatalf("expected store copy intact: %v", statErr)
	}

	// Re-enabling restores symlinks offline.
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	assertSkillLinkedInTargets(t, projDir, testSkillAlpha, wantDest, targets)
}

func TestEnableDisableProfileMuteCleanUnmuteAndDetach(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {testSkillAlpha, testSkillPRReview},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Attach core profile and also explicitly enable beta.
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
		Skills:      []string{testSkillBeta},
	})

	// Mute pr-review (supplied by core).
	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillPRReview},
	})

	m := mustLoadManifestForTest(t, projDir)

	if !slices.Equal(m.Disabled, []string{testSkillPRReview}) {
		t.Fatalf("m.Disabled = %v, want [pr-review]", m.Disabled)
	}

	// Clean unmute: enable pr-review removes it from disabled WITHOUT adding to enabled.
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillPRReview},
	})

	m = mustLoadManifestForTest(t, projDir)

	if len(m.Disabled) != 0 {
		t.Fatalf("expected m.Disabled empty after unmute, got %v", m.Disabled)
	}

	if slices.Contains(m.Enabled, testSkillPRReview) {
		t.Fatalf("clean unmute must not add profile skill to m.Enabled: %v", m.Enabled)
	}

	// Re-mute alpha, then detach core: alpha should be pruned from disabled,
	// pr-review and alpha deactivated, and explicit beta stays active.
	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	m = mustLoadManifestForTest(t, projDir)

	if len(m.Profiles) != 0 || len(m.ProfileSnapshots) != 0 || len(m.Disabled) != 0 {
		t.Fatalf("expected profiles/snapshots/disabled empty, got profiles=%v snaps=%v disabled=%v",
			m.Profiles, m.ProfileSnapshots, m.Disabled)
	}

	if !slices.Equal(m.Enabled, []string{testSkillBeta}) {
		t.Fatalf("expected explicit beta preserved in m.Enabled, got %v", m.Enabled)
	}
}

func TestEnableProfilePreservesExistingDisabledMutes(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {testSkillAlpha, testSkillPRReview},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Pre-populate disabled with pr-review in manifest.
	mPath := filepath.Join(projDir, ManifestFilename)

	m, err := schema.LoadManifest(mPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	m.Disabled = []string{testSkillPRReview}
	if err := schema.SaveManifest(mPath, homeDir, m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	res, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})
	if err != nil {
		t.Fatalf("Enable -p core: %v", err)
	}

	if !slices.Equal(res.MutedFromAttached, []string{testSkillPRReview}) {
		t.Fatalf("MutedFromAttached = %v, want [pr-review]", res.MutedFromAttached)
	}

	// pr-review must stay unlinked because disabled persists.
	if _, statErr := os.Lstat(filepath.Join(projDir, testTargetAgents, testSkillPRReview)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected muted pr-review not linked, stat err=%v", statErr)
	}
}

func TestEnableConflictLeavesUnmanagedUntouched(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	// Place unmanaged directory at .agents/skills/alpha.
	unmanagedDir := filepath.Join(projDir, testTargetAgents, testSkillAlpha)
	mustMkdirAll(t, unmanagedDir)
	mustWriteFile(t, filepath.Join(unmanagedDir, "custom.txt"), "keep me")

	res, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})
	if err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	if len(res.Conflicts) != 1 {
		t.Fatalf("expected 1 conflict, got %+v", res.Conflicts)
	}

	if !strings.Contains(res.Conflicts[0].Hint, "ars import .agents/skills/alpha --move --on-conflict replace") {
		t.Fatalf("unexpected conflict hint: %q", res.Conflicts[0].Hint)
	}

	// Unmanaged file must be untouched.
	if got := mustReadFile(t, filepath.Join(unmanagedDir, "custom.txt")); got != "keep me" {
		t.Fatalf("unmanaged file modified: %q", got)
	}

	// Second target (.claude/skills) must still be linked.
	if _, err := os.Readlink(filepath.Join(projDir, testTargetClaude, testSkillAlpha)); err != nil {
		t.Fatalf("expected second target still linked: %v", err)
	}
}

func TestEnableDisablePartialFailuresAndAllUnknown(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	// All unknown -> AllUnknownActivateError with fuzzy suggestions, no manifest mutation.
	_, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{"alpa"},
	})
	if err == nil {
		t.Fatal("expected error for all-unknown skills")
	}

	unkErr, ok := errors.AsType[*AllUnknownActivateError](err)
	if !ok {
		t.Fatalf("expected *AllUnknownActivateError, got %T: %v", err, err)
	}

	if len(unkErr.Items) != 1 || !slices.Contains(unkErr.Items[0].Suggestions, testSkillAlpha) {
		t.Fatalf("expected suggestion 'alpha', got %+v", unkErr.Items)
	}

	// Partial failure: valid + unknown -> valid succeeds, unknown reported.
	res, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha, "does-not-exist"},
	})
	if err != nil {
		t.Fatalf("partial Enable returned unexpected error: %v", err)
	}

	if !slices.Equal(res.EnabledSkills, []string{testSkillAlpha}) {
		t.Fatalf("EnabledSkills = %v, want [alpha]", res.EnabledSkills)
	}

	if len(res.UnknownItems) != 1 || res.UnknownItems[0].Name != "does-not-exist" {
		t.Fatalf("UnknownItems = %+v", res.UnknownItems)
	}

	// Disable with all-unknown also returns AllUnknownActivateError.
	_, err = Disable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{"nope"},
	})
	if _, isUnk := errors.AsType[*AllUnknownActivateError](err); !isUnk {
		t.Fatalf("expected *AllUnknownActivateError on disable, got %v", err)
	}
}

func TestEnableBudgetDeltaAndPortabilityNotes(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	// Set a very low token budget threshold to trigger exceeded warning.
	cfg := schema.NewConfig()
	cfg.TokenBudget = &schema.TokenBudgetConfig{
		MaxMetadataTokens: new(1),
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	res, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha, testSkillBeta},
	})
	if err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	if !res.BudgetDelta.Exceeded {
		t.Fatalf("expected BudgetDelta.Exceeded = true, got %+v", res.BudgetDelta)
	}

	formatted := FormatBudgetDelta(res.BudgetDelta)
	if !strings.Contains(formatted, "Metadata budget:") || !strings.Contains(formatted, "exceeds limit") {
		t.Fatalf("unexpected FormatBudgetDelta: %q", formatted)
	}

	// beta is local (non-portable), alpha is git (portable).
	if len(res.PortabilityNotes) != 1 || res.PortabilityNotes[0].Skill != testSkillBeta || res.PortabilityNotes[0].Kind != schema.KindLocal {
		t.Fatalf("PortabilityNotes = %+v, want [{beta local}]", res.PortabilityNotes)
	}
}

func TestEnableDisableIdempotentAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	// Dry-run enable computes delta and planned actions with zero disk writes.
	dryRes, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
		DryRun:      true,
	})
	if err != nil {
		t.Fatalf("dry-run Enable failed: %v", err)
	}

	if dryRes.BudgetDelta.Delta <= 0 || len(dryRes.Actions) == 0 {
		t.Fatalf("expected positive delta and planned actions on dry-run, got %+v", dryRes)
	}

	if _, statErr := os.Lstat(filepath.Join(projDir, testTargetAgents, testSkillAlpha)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("dry-run must not create symlink, stat err=%v", statErr)
	}

	// Real enable twice -> second call is idempotent with zero symlink actions.
	if _, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	}); err != nil {
		t.Fatalf("first Enable failed: %v", err)
	}

	secondRes, err := Enable(t.Context(), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})
	if err != nil {
		t.Fatalf("second Enable failed: %v", err)
	}

	if len(secondRes.Actions) != 0 || secondRes.BudgetDelta.Delta != 0 {
		t.Fatalf("expected idempotent no-op on second Enable, got actions=%+v delta=%+v",
			secondRes.Actions, secondRes.BudgetDelta)
	}
}

func TestFormatBudgetDeltaFormatting(t *testing.T) {
	t.Parallel()

	got := FormatBudgetDelta(BudgetDelta{
		BeforeTokens: 1840,
		AfterTokens:  2190,
		MaxTokens:    4000,
		Delta:        350,
		Percent:      55,
	})
	want := "Metadata budget: 1,840 → 2,190 / 4,000 tokens (+350, 55%)"

	if got != want {
		t.Fatalf("FormatBudgetDelta = %q, want %q", got, want)
	}
}
