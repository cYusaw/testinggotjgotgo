package project

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/schema"
)

const (
	testPinnedRef     = "v2.0.0"
	testSkillAuthored = "authored-one"
	testSkillLinked   = "linked-one"
)

type targetExpectation struct {
	projDir  string
	skill    string
	wantDest string
	targets  []string
}

func assertSkillLinkedInTargets(t *testing.T, exp targetExpectation) {
	t.Helper()

	for _, target := range exp.targets {
		link := filepath.Join(exp.projDir, target, exp.skill)
		if got := mustReadlink(t, link); got != exp.wantDest {
			t.Fatalf(
				"symlink %s = %q, want %q",
				link,
				got,
				exp.wantDest,
			)
		}
	}
}

func assertSkillUnlinkedInTargets(t *testing.T, projDir, skill string, targets []string) {
	t.Helper()

	for _, target := range targets {
		link := filepath.Join(projDir, target, skill)
		if _, statErr := os.Lstat(link); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("expected %s to be unlinked, stat err=%v", link, statErr)
		}
	}
}

func assertExcludeEntries(t *testing.T, projDir string, entries []string, wantPresent bool) {
	t.Helper()

	excludePath := filepath.Join(
		projDir,
		".git",
		"info",
		"exclude",
	)
	content := mustReadFile(t, excludePath)

	for _, entry := range entries {
		has := strings.Contains(content, entry)
		if has != wantPresent {
			t.Fatalf(
				".git/info/exclude entry %q present=%v, want %v:\n%s",
				entry,
				has,
				wantPresent,
				content,
			)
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

	res, err := Enable(testCtx(t), opts)
	if err != nil {
		t.Fatalf("Enable(%+v) failed: %v", opts, err)
	}

	return res
}

func mustDisable(t *testing.T, opts ActivateOptions) ActivateResult {
	t.Helper()

	res, err := Disable(testCtx(t), opts)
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

	_, err := Init(testCtx(t), InitOptions{
		HomeDir: homeDir,
		WorkDir: projDir,
		Targets: []string{testTargetAgents, testTargetClaude},
		Now:     time.Unix(1797595200, 0).UTC(),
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
		Now:         time.Unix(1797598800, 0).UTC(),
	})

	hasIssues := len(enRes.Conflicts) != 0 || len(enRes.MissingStore) != 0 || len(enRes.UnknownItems) != 0
	if hasIssues {
		t.Fatalf("unexpected issues: %+v", enRes)
	}

	canonStore, err := schema.CanonicalStoreDir(homeDir)
	if err != nil {
		t.Fatalf("CanonicalStoreDir: %v", err)
	}

	wantDest := filepath.Join(canonStore, testSkillAlpha)
	targets := []string{testTargetAgents, testTargetClaude}
	excludeEntries := []string{".agents/skills/alpha", ".claude/skills/alpha"}

	assertSkillLinkedInTargets(t, targetExpectation{
		projDir:  projDir,
		skill:    testSkillAlpha,
		wantDest: wantDest,
		targets:  targets,
	})
	assertExcludeEntries(
		t,
		projDir,
		excludeEntries,
		true,
	)

	m := mustLoadManifestForTest(t, projDir)
	if !slices.Equal(m.Enabled, []string{testSkillAlpha}) {
		t.Fatalf("m.Enabled = %v, want [%s]", m.Enabled, testSkillAlpha)
	}

	src, ok := m.Sources[testSkillAlpha]
	sourceMismatch := !ok || src.Source != testRepoURL || src.Ref != testPinnedRef

	if sourceMismatch {
		t.Fatalf(
			"m.Sources[alpha] = %+v (ok=%v), want source=%q ref=%q",
			src,
			ok,
			testRepoURL,
			testPinnedRef,
		)
	}

	// Disable removes managed symlinks and .git/info/exclude entries while preserving store.
	disRes := mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
		Now:         time.Unix(1797602400, 0).UTC(),
	})
	if len(disRes.AfterActive) >= len(disRes.BeforeActive) {
		t.Fatalf("expected fewer active skills on disable, got before=%v after=%v", disRes.BeforeActive, disRes.AfterActive)
	}

	assertSkillUnlinkedInTargets(
		t,
		projDir,
		testSkillAlpha,
		targets,
	)
	assertExcludeEntries(
		t,
		projDir,
		excludeEntries,
		false,
	)

	storeSkillMD := filepath.Join(
		homeDir,
		StoreDirName,
		testSkillAlpha,
		"SKILL.md",
	)
	if _, statErr := os.Stat(storeSkillMD); statErr != nil {
		t.Fatalf("expected store copy intact: %v", statErr)
	}

	// Re-enabling restores symlinks offline.
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	assertSkillLinkedInTargets(t, targetExpectation{
		projDir:  projDir,
		skill:    testSkillAlpha,
		wantDest: wantDest,
		targets:  targets,
	})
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

	if len(m.Profiles) != 0 || len(m.ProfileSnapshots) != 0 {
		t.Fatalf("expected profiles/snapshots empty, got profiles=%v snaps=%v", m.Profiles, m.ProfileSnapshots)
	}

	if len(m.Disabled) != 0 {
		t.Fatalf("expected disabled empty after detaching profile, got %v", m.Disabled)
	}

	if !slices.Equal(m.Enabled, []string{testSkillBeta}) {
		t.Fatalf("expected explicit beta preserved in m.Enabled, got %v", m.Enabled)
	}
}

func TestDisablePreservesUnrelatedDisabledWhenNoProfileDetached(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	mPath := filepath.Join(projDir, ManifestFilename)
	m := mustLoadManifestForTest(t, projDir)
	m.Disabled = []string{testSkillPRReview}

	if err := schema.SaveManifest(mPath, homeDir, m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	m = mustLoadManifestForTest(t, projDir)
	if !slices.Equal(m.Disabled, []string{testSkillPRReview}) {
		t.Fatalf("expected unrelated m.Disabled preserved, got %v", m.Disabled)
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

	mPath := filepath.Join(projDir, ManifestFilename)

	m, err := schema.LoadManifest(mPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	m.Disabled = []string{testSkillPRReview}
	if err := schema.SaveManifest(mPath, homeDir, m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	res, err := Enable(testCtx(t), ActivateOptions{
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

	prLink := filepath.Join(projDir, testTargetAgents, testSkillPRReview)
	if _, statErr := os.Lstat(prLink); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("expected muted pr-review not linked, stat err=%v", statErr)
	}
}

func TestEnableAndDisableLeaveUnmanagedUntouched(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	unmanagedDir := filepath.Join(projDir, testTargetAgents, testSkillAlpha)
	mustMkdirAll(t, unmanagedDir)
	mustWriteFile(t, filepath.Join(unmanagedDir, "custom.txt"), "keep me")

	res, err := Enable(testCtx(t), ActivateOptions{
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

	if got := mustReadFile(t, filepath.Join(unmanagedDir, "custom.txt")); got != "keep me" {
		t.Fatalf("unmanaged file modified on enable: %q", got)
	}

	if _, err := os.Readlink(filepath.Join(projDir, testTargetClaude, testSkillAlpha)); err != nil {
		t.Fatalf("expected second target still linked: %v", err)
	}

	// Disable must unlink managed .claude/skills/alpha while leaving unmanaged .agents/skills/alpha intact.
	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	if got := mustReadFile(t, filepath.Join(unmanagedDir, "custom.txt")); got != "keep me" {
		t.Fatalf("unmanaged file modified on disable: %q", got)
	}

	claudeLink := filepath.Join(projDir, testTargetClaude, testSkillAlpha)
	if _, statErr := os.Lstat(claudeLink); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("expected managed symlink removed on disable, stat err=%v", statErr)
	}
}

func TestEnableDisablePartialFailuresAndAllUnknown(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	// Multiple all-unknown -> AllUnknownActivateError lists all names and provides fuzzy suggestions.
	_, err := Enable(testCtx(t), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{"alpa", "bta"},
	})
	if err == nil {
		t.Fatal("expected error for all-unknown skills")
	}

	unkErr, ok := errors.AsType[*AllUnknownActivateError](err)
	if !ok {
		t.Fatalf("expected *AllUnknownActivateError, got %T: %v", err, err)
	}

	if len(unkErr.Items) != 2 {
		t.Fatalf("expected 2 unknown items, got %+v", unkErr.Items)
	}

	if !slices.Contains(unkErr.Items[0].Suggestions, testSkillAlpha) {
		t.Fatalf("expected suggestion 'alpha' for first item, got %+v", unkErr.Items[0])
	}

	errMsg := unkErr.Error()
	if !strings.Contains(errMsg, "alpa") || !strings.Contains(errMsg, "bta") {
		t.Fatalf("expected Error() to list all unknown names, got %q", errMsg)
	}

	// Partial failure: valid + unknown -> valid succeeds, unknown reported.
	res, err := Enable(testCtx(t), ActivateOptions{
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
	_, err = Disable(testCtx(t), ActivateOptions{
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

	createTestStoreSkill(t, homeDir, testSkillAuthored)
	createTestStoreSkill(t, homeDir, testSkillLinked)

	lfPath := filepath.Join(homeDir, "lock.json")

	lf, err := schema.LoadLockFile(lfPath)
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	lf.Skills[testSkillAuthored] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills[testSkillLinked] = schema.LockEntry{Kind: schema.KindLinked}

	if err := schema.SaveLockFile(lfPath, lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	cfg := schema.NewConfig()
	cfg.TokenBudget = &schema.TokenBudgetConfig{
		MaxMetadataTokens: new(1),
	}
	cfg.Profiles = map[string][]string{
		testProfileCore: {testSkillAuthored, testSkillLinked},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	res, err := Enable(testCtx(t), ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha, testSkillBeta},
		Profiles:    []string{testProfileCore},
	})
	if err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	if len(res.AfterActive) <= len(res.BeforeActive) {
		t.Fatalf("expected active skills to grow on enable, got before=%v after=%v", res.BeforeActive, res.AfterActive)
	}

	wantNotes := []PortabilityNote{
		{Skill: testSkillAuthored, Kind: schema.KindAuthored},
		{Skill: testSkillBeta, Kind: schema.KindLocal},
		{Skill: testSkillLinked, Kind: schema.KindLinked},
	}
	if !slices.Equal(res.PortabilityNotes, wantNotes) {
		t.Fatalf("PortabilityNotes = %+v, want %+v", res.PortabilityNotes, wantNotes)
	}
}

func TestEnableIdempotentAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	manifestPath := filepath.Join(projDir, ManifestFilename)
	registryPath := filepath.Join(homeDir, ProjectsFilename)
	manifestBefore := mustReadFile(t, manifestPath)
	registryBefore := mustReadFile(t, registryPath)

	dryRes := mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
		DryRun:      true,
	})
	if len(dryRes.AfterActive) <= len(dryRes.BeforeActive) || len(dryRes.Actions) == 0 {
		t.Fatalf("expected added active skill and planned actions on dry-run, got %+v", dryRes)
	}

	alphaLink := filepath.Join(projDir, testTargetAgents, testSkillAlpha)
	if _, statErr := os.Lstat(alphaLink); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("dry-run must not create symlink, stat err=%v", statErr)
	}

	if mustReadFile(t, manifestPath) != manifestBefore || mustReadFile(t, registryPath) != registryBefore {
		t.Fatal("dry-run enable modified ars.json or projects.json")
	}

	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	secondRes := mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})
	if len(secondRes.Actions) != 0 || len(secondRes.AfterActive) != len(secondRes.BeforeActive) {
		t.Fatalf("expected idempotent no-op on second Enable, got actions=%+v before=%v after=%v",
			secondRes.Actions, secondRes.BeforeActive, secondRes.AfterActive)
	}
}

func TestDisableIdempotentAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	manifestPath := filepath.Join(projDir, ManifestFilename)
	registryPath := filepath.Join(homeDir, ProjectsFilename)
	excludePath := filepath.Join(
		projDir,
		".git",
		"info",
		"exclude",
	)
	manifestEnabled := mustReadFile(t, manifestPath)
	registryEnabled := mustReadFile(t, registryPath)
	excludeEnabled := mustReadFile(t, excludePath)

	dryDisRes := mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
		DryRun:      true,
	})
	if len(dryDisRes.AfterActive) >= len(dryDisRes.BeforeActive) || len(dryDisRes.Actions) == 0 {
		t.Fatalf("expected removed active skill and planned actions on dry-run disable, got %+v", dryDisRes)
	}

	if mustReadFile(t, manifestPath) != manifestEnabled || mustReadFile(t, registryPath) != registryEnabled {
		t.Fatal("dry-run disable modified ars.json or projects.json")
	}

	if mustReadFile(t, excludePath) != excludeEnabled {
		t.Fatal("dry-run disable modified .git/info/exclude")
	}

	alphaLink := filepath.Join(projDir, testTargetAgents, testSkillAlpha)
	if _, err := os.Readlink(alphaLink); err != nil {
		t.Fatalf("dry-run disable removed symlink: %v", err)
	}

	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	secondDisRes := mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})
	if len(secondDisRes.Actions) != 0 || len(secondDisRes.AfterActive) != len(secondDisRes.BeforeActive) {
		t.Fatalf("expected idempotent no-op on second Disable, got actions=%+v before=%v after=%v",
			secondDisRes.Actions, secondDisRes.BeforeActive, secondDisRes.AfterActive)
	}
}

func TestDisableMultiProfileDetachPreservesSharedMute(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {testSkillAlpha, testSkillPRReview},
		"aux-prof":      {testSkillAlpha, testSkillBeta},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore, "aux-prof"},
	})

	// Mute alpha (shared by core and extra) and pr-review (unique to core).
	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha, testSkillPRReview},
	})

	// Detach core: pr-review is pruned from disabled, while alpha stays muted for extra.
	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	m := mustLoadManifestForTest(t, projDir)
	if !slices.Equal(m.Disabled, []string{testSkillAlpha}) {
		t.Fatalf("m.Disabled = %v, want [%s]", m.Disabled, testSkillAlpha)
	}

	if !slices.Equal(m.Profiles, []string{"aux-prof"}) {
		t.Fatalf("m.Profiles = %v, want [aux-prof]", m.Profiles)
	}
}

func TestDisableSkillInBothEnabledAndProfile(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {testSkillAlpha, testSkillPRReview},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Explicitly enable alpha, then also attach core (which supplies alpha).
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	// Disabling alpha must remove it from m.Enabled, add it to m.Disabled, and unlink it.
	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	m := mustLoadManifestForTest(t, projDir)
	if slices.Contains(m.Enabled, testSkillAlpha) {
		t.Fatalf("expected %s removed from m.Enabled, got %v", testSkillAlpha, m.Enabled)
	}

	if !slices.Equal(m.Disabled, []string{testSkillAlpha}) {
		t.Fatalf("expected %s added to m.Disabled, got %v", testSkillAlpha, m.Disabled)
	}

	assertSkillUnlinkedInTargets(
		t,
		projDir,
		testSkillAlpha,
		[]string{testTargetAgents, testTargetClaude},
	)
}

func TestEnableAlreadyAttachedProfilePreservesSnapshotDrift(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {testSkillAlpha},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig initial: %v", err)
	}

	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	// Update the profile in global config.json so it drifts from the attach-time snapshot.
	cfg.Profiles[testProfileCore] = []string{testSkillAlpha, testSkillPRReview}
	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("SaveConfig updated: %v", err)
	}

	// Re-enabling an already-attached profile must not silently overwrite its snapshot.
	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Profiles:    []string{testProfileCore},
	})

	m := mustLoadManifestForTest(t, projDir)
	if !slices.Equal(m.ProfileSnapshots[testProfileCore], []string{testSkillAlpha}) {
		t.Fatalf("profileSnapshots[%q] = %v, want [%s] (drift must remain visible)", testProfileCore, m.ProfileSnapshots[testProfileCore], testSkillAlpha)
	}

	resolved := ResolveActive(m, cfg)
	if len(resolved.Drifts) != 1 || resolved.Drifts[0].Profile != testProfileCore {
		t.Fatalf("expected drift for %q to remain detectable, got %+v", testProfileCore, resolved.Drifts)
	}
}

func TestEnableDisableSingleHygienePlanAndSymlinkProbe(t *testing.T) { //nolint:paralleltest // overrides package-level counters to verify invocation counts
	homeDir, projDir := setupActivateProject(t)

	var (
		hygienePlanCalls int
		symlinkProbeCall int
	)

	origHygiene := buildHygienePlanFn
	origProbe := checkSymlinkCapabilityFn

	t.Cleanup(func() {
		buildHygienePlanFn = origHygiene
		checkSymlinkCapabilityFn = origProbe
	})

	buildHygienePlanFn = func(
		ctx context.Context,
		projectRoot string,
		targets, activeSkills []string,
		effectiveMode string,
	) (hygienePlan, error) {
		hygienePlanCalls++

		return origHygiene(ctx, projectRoot, targets, activeSkills, effectiveMode)
	}
	checkSymlinkCapabilityFn = func(dir string) error {
		symlinkProbeCall++

		return origProbe(dir)
	}

	mustEnable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	if hygienePlanCalls != 1 {
		t.Fatalf("Enable buildHygienePlan calls = %d, want 1", hygienePlanCalls)
	}

	if symlinkProbeCall != 1 {
		t.Fatalf("Enable CheckSymlinkCapability calls = %d, want 1", symlinkProbeCall)
	}

	hygienePlanCalls = 0
	symlinkProbeCall = 0

	mustDisable(t, ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	})

	if hygienePlanCalls != 1 {
		t.Fatalf("Disable buildHygienePlan calls = %d, want 1", hygienePlanCalls)
	}

	if symlinkProbeCall != 0 {
		t.Fatalf("Disable CheckSymlinkCapability calls = %d, want 0", symlinkProbeCall)
	}
}

func TestPreflightSnapshotReuseAndFingerprintInvalidation(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupActivateProject(t)

	cfg := schema.NewConfig()
	cfg.TokenBudget = &schema.TokenBudgetConfig{MaxMetadataTokens: new(1234)}
	cfgPath := filepath.Join(homeDir, schema.ConfigFilename)

	if err := schema.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	enableOpts := ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	}

	snap, err := PreflightEnableWithSnapshot(enableOpts)
	if err != nil {
		t.Fatalf("PreflightEnableWithSnapshot: %v", err)
	}

	enableOpts.PreflightSnapshot = snap

	enableRes, err := Enable(testCtx(t), enableOpts)
	if err != nil {
		t.Fatalf("Enable with snapshot: %v", err)
	}

	if !snap.consumed {
		t.Fatalf("expected unchanged snapshot to be consumed by Enable")
	}

	if enableRes.TokenBudget == nil || enableRes.TokenBudget.MaxMetadataTokens == nil || *enableRes.TokenBudget.MaxMetadataTokens != 1234 {
		t.Fatalf("ActivateResult.TokenBudget = %+v, want MaxMetadataTokens=1234", enableRes.TokenBudget)
	}

	// Capture a disable snapshot, then mutate config.json on disk before Disable
	// runs to prove stale snapshots are invalidated and reloaded under lock.
	disableOpts := ActivateOptions{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
		Skills:      []string{testSkillAlpha},
	}

	disableSnap, err := PreflightDisableWithSnapshot(disableOpts)
	if err != nil {
		t.Fatalf("PreflightDisableWithSnapshot: %v", err)
	}

	cfg.TokenBudget = &schema.TokenBudgetConfig{MaxMetadataTokens: new(5678)}
	if err := schema.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig updated: %v", err)
	}

	disableOpts.PreflightSnapshot = disableSnap

	disableRes, err := Disable(testCtx(t), disableOpts)
	if err != nil {
		t.Fatalf("Disable after config change: %v", err)
	}

	if disableSnap.consumed {
		t.Fatalf("expected stale snapshot to be bypassed after config.json modification")
	}

	if disableRes.TokenBudget == nil || disableRes.TokenBudget.MaxMetadataTokens == nil || *disableRes.TokenBudget.MaxMetadataTokens != 5678 {
		t.Fatalf("ActivateResult.TokenBudget after reload = %+v, want MaxMetadataTokens=5678", disableRes.TokenBudget)
	}
}
