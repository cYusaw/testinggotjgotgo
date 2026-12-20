package library

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const testSharedSkillName = "shared-skill"

func TestRemove_ReferenceGuardAndStaleProjects(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if _, err := New(t.Context(), NewOptions{HomeDir: homeDir, Name: testSharedSkillName}); err != nil {
		t.Fatalf("New: %v", err)
	}

	projRoot := initTestProjectWithSkill(t, homeDir, testSharedSkillName)
	registerStaleProject(t, homeDir)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{"core": {testSharedSkillName}}

	if err := schema.SaveConfig(ConfigFilePath(homeDir), cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	assertBlockedRemoveWithStale(t, homeDir, testSharedSkillName, projRoot)
	assertForcedRemoveAndRestore(t, homeDir, testSharedSkillName, projRoot)
}

func registerStaleProject(t *testing.T, homeDir string) {
	t.Helper()

	staleDir := filepath.Join(t.TempDir(), "stale-proj")
	if err := os.MkdirAll(staleDir, 0o750); err != nil {
		t.Fatalf("mkdir stale: %v", err)
	}

	if err := project.RegisterProject(homeDir, staleDir, time.Now().UTC()); err != nil {
		t.Fatalf("RegisterProject(stale): %v", err)
	}

	if err := os.RemoveAll(staleDir); err != nil {
		t.Fatalf("remove staleDir: %v", err)
	}
}

func assertBlockedRemoveWithStale(t *testing.T, homeDir, skillName, projRoot string) {
	t.Helper()

	res, err := Remove(t.Context(), RemoveOptions{HomeDir: homeDir, Skills: []string{skillName}, ProjectRefs: testProjectRefs()})
	if err != nil {
		t.Fatalf("Remove(referenced): %v", err)
	}

	if !res.HasFindings() || len(res.Blocked) != 1 || len(res.Removed) != 0 {
		t.Fatalf("expected 1 blocked skill, got %+v", res)
	}

	if len(res.StaleProjects) != 1 {
		t.Fatalf("expected 1 stale project, got %v", res.StaleProjects)
	}

	joinedHints := strings.Join(res.Blocked[0].Hints, "\n")
	if !strings.Contains(joinedHints, "ars -C "+projRoot+" disable "+skillName) ||
		!strings.Contains(joinedHints, "ars profile rm core "+skillName) {
		t.Fatalf("missing detach hints in %q", joinedHints)
	}
}

func assertForcedRemoveAndRestore(t *testing.T, homeDir, skillName, projRoot string) {
	t.Helper()

	forceRes, err := Remove(t.Context(), RemoveOptions{HomeDir: homeDir, Skills: []string{skillName}, Force: true, ProjectRefs: testProjectRefs()})
	if err != nil {
		t.Fatalf("Remove(--force): %v", err)
	}

	if forceRes.HasFindings() || len(forceRes.Removed) != 1 {
		t.Fatalf("expected clean forced removal, got %+v", forceRes)
	}

	rm := forceRes.Removed[0]
	if rm.BackupReason != schema.ReasonRemove || rm.BackupTimestamp == "" {
		t.Fatalf("expected remove backup for authored skill, got %+v", rm)
	}

	if !slices.Contains(rm.AffectedProjects, projRoot) || !slices.Contains(rm.AffectedProfiles, "core") {
		t.Fatalf("expected affected project and profile, got %+v", rm)
	}

	if _, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skillName}); err != nil {
		t.Fatalf("Restore after remove: %v", err)
	}
}

//nolint:paralleltest // uses t.Setenv for GIT_CONFIG_GLOBAL offline repo redirect
func TestRemove_EditedGitCreatesRemoveEditedBackup(t *testing.T) {
	homeDir := t.TempDir()
	bareDir := createBareGitSkillRepo(t, "git-skill", "original body", false)
	repoURL := "https://github.com/acme/git-skill.git"
	configureOfflineGitRedirects(t, map[string]string{repoURL: bareDir})

	if _, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: repoURL, Yes: true}); err != nil {
		t.Fatalf("Add(git): %v", err)
	}

	skillMD := filepath.Join(SkillStorePath(homeDir, "git-skill"), "SKILL.md")
	if err := os.WriteFile(skillMD, []byte("---\nname: git-skill\ndescription: Locally edited.\n---\nEdited!\n"), 0o600); err != nil {
		t.Fatalf("edit SKILL.md: %v", err)
	}

	res, err := Remove(t.Context(), RemoveOptions{HomeDir: homeDir, Skills: []string{"git-skill"}})
	if err != nil {
		t.Fatalf("Remove(edited git): %v", err)
	}

	if len(res.Removed) != 1 || res.Removed[0].BackupReason != schema.ReasonRemoveEdited || res.Removed[0].BackupTimestamp == "" {
		t.Fatalf("expected remove-edited backup, got %+v", res.Removed)
	}

	backups, _, err := ListBackups(homeDir, "git-skill")
	if err != nil || len(backups) != 1 || backups[0].Reason != schema.ReasonRemoveEdited {
		t.Fatalf("expected 1 remove-edited backup on disk, got %+v (err=%v)", backups, err)
	}
}

func TestRemove_LinkedSkillNeverDeletesExternalTarget(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	extDir := filepath.Join(t.TempDir(), "ext-skill")
	writeTestSkill(t, extDir, "ext-skill", "External linked skill.")

	if _, err := Link(t.Context(), LinkOptions{HomeDir: homeDir, SourcePath: extDir}); err != nil {
		t.Fatalf("Link: %v", err)
	}

	res, err := Remove(t.Context(), RemoveOptions{HomeDir: homeDir, Skills: []string{"ext-skill"}})
	if err != nil {
		t.Fatalf("Remove(linked): %v", err)
	}

	if len(res.Removed) != 1 || res.Removed[0].Kind != schema.KindLinked {
		t.Fatalf("unexpected linked remove result: %+v", res)
	}

	if _, err := os.Lstat(SkillStorePath(homeDir, "ext-skill")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("store symlink still exists: %v", err)
	}

	if _, err := os.Stat(filepath.Join(extDir, "SKILL.md")); err != nil {
		t.Fatalf("external target was damaged: %v", err)
	}
}

func TestRemove_UnknownAndPartialFailure(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if _, err := New(t.Context(), NewOptions{HomeDir: homeDir, Name: "real-skill"}); err != nil {
		t.Fatalf("New: %v", err)
	}

	_, err := Remove(t.Context(), RemoveOptions{HomeDir: homeDir, Skills: []string{"real-skil"}})

	unknownErr, ok := errors.AsType[*AllUnknownRemoveError](err)
	if !ok || len(unknownErr.Unknown) != 1 || !slices.Contains(unknownErr.Unknown[0].Suggestions, "real-skill") {
		t.Fatalf("Remove(all unknown) err = %v, want *AllUnknownRemoveError suggesting real-skill", err)
	}

	res, err := Remove(t.Context(), RemoveOptions{
		HomeDir:  homeDir,
		Skills:   []string{"real-skill", "ghost-skill"},
		NoBackup: true,
	})
	if err != nil {
		t.Fatalf("Remove(partial): %v", err)
	}

	if !res.HasFindings() || len(res.Removed) != 1 || len(res.Unknown) != 1 {
		t.Fatalf("expected 1 removed + 1 unknown, got %+v", res)
	}

	if _, statErr := os.Lstat(SkillStorePath(homeDir, "real-skill")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("real-skill should remain removed after partial failure")
	}
}

func TestRemove_DryRunLeavesStoreUntouched(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if _, err := New(t.Context(), NewOptions{HomeDir: homeDir, Name: "keep-me"}); err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := Remove(t.Context(), RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{"keep-me"},
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("Remove(--dry-run): %v", err)
	}

	if !res.DryRun || len(res.Removed) != 1 || res.Removed[0].BackupReason != schema.ReasonRemove {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}

	if _, statErr := os.Stat(SkillStorePath(homeDir, "keep-me")); statErr != nil {
		t.Fatalf("dry-run deleted store dir: %v", statErr)
	}
}

//nolint:paralleltest // uses t.Setenv for GIT_CONFIG_GLOBAL offline repo redirect
func TestRemove_ConcurrentGitEditTriggersLockDrift(t *testing.T) {
	homeDir := t.TempDir()
	bareDir := createBareGitSkillRepo(t, "drift-git", "clean body", false)
	repoURL := "https://github.com/acme/drift-git.git"
	configureOfflineGitRedirects(t, map[string]string{repoURL: bareDir})

	if _, err := Add(t.Context(), AddOptions{HomeDir: homeDir, RawSource: repoURL, Yes: true}); err != nil {
		t.Fatalf("Add(git): %v", err)
	}

	_, err := Remove(t.Context(), RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{"drift-git"},
		BeforeLockHook: func() error {
			skillMD := filepath.Join(SkillStorePath(homeDir, "drift-git"), "SKILL.md")

			return os.WriteFile(skillMD, []byte("---\nname: drift-git\ndescription: Edited concurrently.\n---\nRace!\n"), 0o600)
		},
	})
	if !errors.Is(err, ErrLockDrift) {
		t.Fatalf("Remove(concurrent git edit) err = %v, want ErrLockDrift", err)
	}

	// Store entry must remain untouched so concurrent local edits are not lost.
	if _, statErr := os.Stat(SkillStorePath(homeDir, "drift-git")); statErr != nil {
		t.Fatalf("drift-git should still exist after LockDriftError: %v", statErr)
	}
}

func TestRemove_LockOnlyOmitsStoreRemovalAction(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	lf := schema.NewLockFile()
	lf.Skills["ghost-lock"] = schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: "sha256:0000",
		InstalledAt: "2026-12-19T00:00:00Z",
		UpdatedAt:   "2026-12-19T00:00:00Z",
	}

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	res, err := Remove(t.Context(), RemoveOptions{HomeDir: homeDir, Skills: []string{"ghost-lock"}})
	if err != nil {
		t.Fatalf("Remove(lock-only): %v", err)
	}

	for _, a := range res.Actions {
		if a.Kind == actionKindRemove || a.Kind == actionKindUnlink {
			t.Fatalf("unexpected store removal action for lock-only entry: %+v", a)
		}
	}
}

func TestRemove_NoBackupAndDanglingLinkedSymlink(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if _, err := New(t.Context(), NewOptions{HomeDir: homeDir, Name: "no-bk"}); err != nil {
		t.Fatalf("New: %v", err)
	}

	nbRes, err := Remove(t.Context(), RemoveOptions{HomeDir: homeDir, Skills: []string{"no-bk"}, NoBackup: true})
	if err != nil {
		t.Fatalf("Remove(--no-backup): %v", err)
	}

	if len(nbRes.Removed) != 1 || nbRes.Removed[0].BackupTimestamp != "" {
		t.Fatalf("expected no backup timestamp with --no-backup, got %+v", nbRes.Removed)
	}

	extDir := filepath.Join(t.TempDir(), "dangling-ext")
	writeTestSkill(t, extDir, "dangling-ext", "Will be deleted.")

	if _, err := Link(t.Context(), LinkOptions{HomeDir: homeDir, SourcePath: extDir}); err != nil {
		t.Fatalf("Link: %v", err)
	}

	if err := os.RemoveAll(extDir); err != nil {
		t.Fatalf("remove extDir: %v", err)
	}

	dlRes, err := Remove(t.Context(), RemoveOptions{HomeDir: homeDir, Skills: []string{"dangling-ext"}})
	if err != nil || len(dlRes.Removed) != 1 {
		t.Fatalf("Remove(dangling symlink) = (%+v, %v), want 1 removed", dlRes, err)
	}
}

func TestRemove_BeforeLockProfileReferenceTriggersLockDrift(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if _, err := New(t.Context(), NewOptions{HomeDir: homeDir, Name: "toctou-skill"}); err != nil {
		t.Fatalf("New: %v", err)
	}

	_, err := Remove(t.Context(), RemoveOptions{
		HomeDir: homeDir,
		Skills:  []string{"toctou-skill"},
		BeforeLockHook: func() error {
			cfg, loadErr := schema.LoadConfig(ConfigFilePath(homeDir))
			if loadErr != nil {
				return loadErr
			}

			if cfg.Profiles == nil {
				cfg.Profiles = make(map[string][]string)
			}

			cfg.Profiles["concurrent"] = []string{"toctou-skill"}

			return schema.SaveConfig(ConfigFilePath(homeDir), cfg)
		},
	})
	if err == nil {
		t.Fatal("expected LockDriftError when profile reference appears before lock, got nil")
	}

	if _, ok := errors.AsType[*LockDriftError](err); !ok {
		t.Fatalf("expected *LockDriftError, got %T: %v", err, err)
	}

	if _, statErr := os.Stat(SkillStorePath(homeDir, "toctou-skill")); statErr != nil {
		t.Fatalf("expected skill to remain in store after drift abort, stat err=%v", statErr)
	}
}
