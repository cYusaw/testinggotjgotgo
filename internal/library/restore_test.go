package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

func TestRestore_OverExistingStoreCreatesPreRestoreBackup(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC)

	// Current store holds v2.
	storePath := SkillStorePath(homeDir, skill)
	writeTestSkillDir(t, storePath, skill, "version-two")

	h2, err := fsx.HashSkillDir(storePath)
	if err != nil {
		t.Fatalf("HashSkillDir: %v", err)
	}

	lf := schema.NewLockFile()

	lf.Skills[skill] = schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: h2,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t2.Format(time.RFC3339),
	}

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	// Backup holds v1.
	bakEntry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: "sha256:v1hash",
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}
	_, bakTS := seedBackup(t, homeDir, skill, t1, schema.ReasonUpdate, bakEntry, "version-one")

	res, err := Restore(t.Context(), RestoreOptions{
		HomeDir:        homeDir,
		Skill:          skill,
		BackupSelector: bakTS,
		Now:            func() time.Time { return t2.Add(time.Minute) },
	})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}

	if res.PreRestoreBackup == "" {
		t.Fatalf("expected pre-restore backup to be created")
	}

	// Store now contains version-one.
	restoredData, err := fsx.ReadFileContained(storePath, "SKILL.md")
	if err != nil {
		t.Fatalf("read restored SKILL.md: %v", err)
	}

	if !strings.Contains(string(restoredData), "version-one") {
		t.Fatalf("expected restored content 'version-one', got %q", string(restoredData))
	}

	// lock.json updated to backup entry.
	updatedLF, err := schema.LoadLockFile(LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	if updatedLF.Skills[skill].ContentHash != "sha256:v1hash" {
		t.Fatalf("lock.json not restored: got %+v", updatedLF.Skills[skill])
	}

	// pre-restore backup holds version-two and reason "pre-restore".
	preRec, err := SelectBackup(homeDir, skill, res.PreRestoreBackup)
	if err != nil {
		t.Fatalf("SelectBackup pre-restore: %v", err)
	}

	if preRec.Reason != schema.ReasonPreRestore {
		t.Fatalf("expected reason %q, got %q", schema.ReasonPreRestore, preRec.Reason)
	}

	preData, err := os.ReadFile(filepath.Join(preRec.DirPath, backupContent, "SKILL.md"))
	if err != nil {
		t.Fatalf("read pre-restore content: %v", err)
	}

	if !strings.Contains(string(preData), "version-two") {
		t.Fatalf("expected pre-restore backup to preserve 'version-two', got %q", string(preData))
	}
}

func TestRestore_WhenStoreMissing(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := "removed-skill"
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	bakEntry := schema.LockEntry{
		Kind:        schema.KindLocal,
		ContentHash: testLibHashABC,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}
	seedBackup(t, homeDir, skill, t1, schema.ReasonRemove, bakEntry, "recovered-body")

	res, err := Restore(t.Context(), RestoreOptions{
		HomeDir: homeDir,
		Skill:   skill,
	})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}

	if res.PreRestoreBackup != "" {
		t.Fatalf("expected no pre-restore backup when store was missing, got %q", res.PreRestoreBackup)
	}

	data, err := os.ReadFile(filepath.Join(SkillStorePath(homeDir, skill), "SKILL.md"))
	if err != nil {
		t.Fatalf("read restored SKILL.md: %v", err)
	}

	if !strings.Contains(string(data), "recovered-body") {
		t.Fatalf("unexpected restored content: %q", string(data))
	}
}

func TestRestore_OverLinkedSkillPreservesExternalDir(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := "dev-skill"
	externalDir := filepath.Join(t.TempDir(), "external-dev")
	writeTestSkillDir(t, externalDir, skill, "external-working-copy")

	if err := os.MkdirAll(StoreDir(homeDir), 0o700); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	storePath := SkillStorePath(homeDir, skill)
	if err := os.Symlink(externalDir, storePath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	t1 := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	lf := schema.NewLockFile()
	lf.Skills[skill] = schema.LockEntry{
		Kind:        schema.KindLinked,
		Path:        externalDir,
		InstalledAt: t1.Format(time.RFC3339),
	}

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	seedBackup(t, homeDir, skill, t1, schema.ReasonLinkReplace, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: "sha256:authored",
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "authored-backup")

	res, err := Restore(t.Context(), RestoreOptions{
		HomeDir: homeDir,
		Skill:   skill,
		Now:     func() time.Time { return t1.Add(time.Hour) },
	})
	if err != nil {
		t.Fatalf("Restore over linked: %v", err)
	}

	// External directory must remain intact.
	extData, err := fsx.ReadFileContained(externalDir, "SKILL.md")
	if err != nil || !strings.Contains(string(extData), "external-working-copy") {
		t.Fatalf("external directory damaged: err=%v data=%q", err, string(extData))
	}

	// Pre-restore backup of the linked skill must omit content/.
	preRec, err := SelectBackup(homeDir, skill, res.PreRestoreBackup)
	if err != nil {
		t.Fatalf("SelectBackup pre-restore: %v", err)
	}

	if preRec.Kind != schema.KindLinked {
		t.Fatalf("expected linked pre-restore backup, got %q", preRec.Kind)
	}

	if _, err := os.Stat(filepath.Join(preRec.DirPath, backupContent)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected linked pre-restore backup to omit content/, got err=%v", err)
	}
}

func TestRestore_LinkedBackupMissingTargetWarnsDoctor(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := "ghost-link"
	missingTarget := filepath.Join(t.TempDir(), "deleted-external")
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	seedBackup(t, homeDir, skill, t1, schema.ReasonRemove, schema.LockEntry{
		Kind:        schema.KindLinked,
		Path:        missingTarget,
		InstalledAt: t1.Format(time.RFC3339),
	}, "")

	res, err := Restore(t.Context(), RestoreOptions{
		HomeDir: homeDir,
		Skill:   skill,
	})
	if err != nil {
		t.Fatalf("Restore linked backup with missing target: %v", err)
	}

	target, err := os.Readlink(SkillStorePath(homeDir, skill))
	if err != nil {
		t.Fatalf("expected symlink recreated: %v", err)
	}

	if target != missingTarget {
		t.Fatalf("symlink target = %q, want %q", target, missingTarget)
	}

	hasDoctorWarn := slices.ContainsFunc(res.Warnings, func(w string) bool {
		return strings.Contains(w, "ars doctor")
	})
	if !hasDoctorWarn {
		t.Fatalf("expected warning pointing to 'ars doctor', got %v", res.Warnings)
	}
}

func TestRestore_ConcurrentLockDriftAborts(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	storePath := SkillStorePath(homeDir, skill)
	writeTestSkillDir(t, storePath, skill, "v2")

	lf := schema.NewLockFile()
	lf.Skills[skill] = schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: "sha256:v2",
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	seedBackup(t, homeDir, skill, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "v1")

	// Simulate another process updating lock.json right before Restore acquires .lock.
	_, err := Restore(t.Context(), RestoreOptions{
		HomeDir: homeDir,
		Skill:   skill,
		BeforeLockHook: func() error {
			concurrentLF, loadErr := schema.LoadLockFile(LockFilePath(homeDir))
			if loadErr != nil {
				return loadErr
			}

			entry := concurrentLF.Skills[skill]
			entry.ContentHash = "sha256:v3-concurrent"
			concurrentLF.Skills[skill] = entry

			return schema.SaveLockFile(LockFilePath(homeDir), concurrentLF)
		},
	})
	if !errors.Is(err, ErrLockDrift) {
		t.Fatalf("expected ErrLockDrift, got %v", err)
	}

	// Store must still hold v2 (uncorrupted).
	data, readErr := fsx.ReadFileContained(storePath, "SKILL.md")
	if readErr != nil || !strings.Contains(string(data), "v2") {
		t.Fatalf("store corrupted after drift abort: err=%v data=%q", readErr, string(data))
	}
}

func TestRestore_AffectedProjectsAndLintWarning(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := "broken-skill"
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	// Register a project referencing broken-skill.
	projRoot := t.TempDir()
	manifest := schema.NewManifest()
	manifest.Enabled = []string{skill}

	if err := schema.SaveManifest(filepath.Join(projRoot, project.ManifestFilename), homeDir, manifest); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	if err := project.RegisterProject(homeDir, projRoot, t1); err != nil {
		t.Fatalf("RegisterProject: %v", err)
	}

	// Seed a backup whose SKILL.md has invalid frontmatter (triggers lint error).
	dirPath, _, err := AllocateBackupDir(homeDir, skill, t1)
	if err != nil {
		t.Fatalf("AllocateBackupDir: %v", err)
	}

	if err := schema.SaveBackupEntry(filepath.Join(dirPath, lockEntryName), homeDir, &schema.BackupEntry{
		SchemaVersion: schema.CurrentSchemaVersion,
		Skill:         skill,
		Reason:        schema.ReasonRemove,
		BackedUpAt:    t1.Format(time.RFC3339),
		Entry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: "sha256:bad",
			InstalledAt: t1.Format(time.RFC3339),
			UpdatedAt:   t1.Format(time.RFC3339),
		},
	}); err != nil {
		t.Fatalf("SaveBackupEntry: %v", err)
	}

	contentDir := filepath.Join(dirPath, backupContent)
	if err := os.MkdirAll(contentDir, 0o750); err != nil {
		t.Fatalf("mkdir content: %v", err)
	}

	if err := os.WriteFile(filepath.Join(contentDir, "SKILL.md"), []byte("no frontmatter at all\n"), 0o600); err != nil {
		t.Fatalf("write bad SKILL.md: %v", err)
	}

	res, err := Restore(t.Context(), RestoreOptions{
		HomeDir:     homeDir,
		Skill:       skill,
		ProjectRefs: testProjectRefs(),
	})
	if err != nil {
		t.Fatalf("Restore should succeed with non-blocking lint warning, got: %v", err)
	}

	if len(res.AffectedProjects) != 1 {
		t.Fatalf("expected 1 affected project, got %v", res.AffectedProjects)
	}

	if len(res.AffectedProjects) != 1 {
		t.Fatalf("expected 1 affected project, got %v", res.AffectedProjects)
	}
}

func TestRestore_DiffAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	storePath := SkillStorePath(homeDir, skill)
	writeTestSkillDir(t, storePath, skill, "current-line")

	seedBackup(t, homeDir, skill, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "backup-line")

	diffRes, err := Restore(t.Context(), RestoreOptions{
		HomeDir:  homeDir,
		Skill:    skill,
		DiffOnly: true,
	})
	if err != nil {
		t.Fatalf("Restore --diff: %v", err)
	}

	if !diffRes.DiffOnly || !diffRes.DryRun {
		t.Fatalf("expected DiffOnly and DryRun true, got %+v", diffRes)
	}

	if !strings.Contains(diffRes.DiffText, "-current-line") || !strings.Contains(diffRes.DiffText, "+backup-line") {
		t.Fatalf("unexpected diff output:\n%s", diffRes.DiffText)
	}

	dryRes, err := Restore(t.Context(), RestoreOptions{
		HomeDir: homeDir,
		Skill:   skill,
		DryRun:  true,
	})
	if err != nil {
		t.Fatalf("Restore --dry-run: %v", err)
	}

	if !dryRes.DryRun || len(dryRes.Actions) != 2 {
		t.Fatalf("expected 2 planned actions (backup + restore), got %+v", dryRes.Actions)
	}

	// Store must still hold current-line.
	data, err := fsx.ReadFileContained(storePath, "SKILL.md")
	if err != nil || !strings.Contains(string(data), "current-line") {
		t.Fatalf("diff/dry-run mutated store: err=%v data=%q", err, string(data))
	}
}

func TestRestore_PromptWindowDriftAborts(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	seedBackup(t, homeDir, skill, t1, schema.ReasonRemove, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "v1")

	// Store is initially absent, so ConfirmOverwrite sees storeExists=false.
	// Simulate a concurrent install arriving during the prompt window.
	_, err := Restore(t.Context(), RestoreOptions{
		HomeDir: homeDir,
		Skill:   skill,
		ConfirmOverwrite: func(_ string, storeExists bool) error {
			if storeExists {
				t.Fatalf("expected storeExists=false before concurrent install")
			}

			writeTestSkillDir(t, SkillStorePath(homeDir, skill), skill, "concurrently-installed")

			return nil
		},
	})
	if !errors.Is(err, ErrLockDrift) {
		t.Fatalf("expected ErrLockDrift across prompt window, got %v", err)
	}

	data, readErr := fsx.ReadFileContained(SkillStorePath(homeDir, skill), "SKILL.md")
	if readErr != nil || !strings.Contains(string(data), "concurrently-installed") {
		t.Fatalf("concurrently installed store entry was overwritten: err=%v data=%q", readErr, string(data))
	}
}

func TestRestore_RejectsSymlinkedBackupContent(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	outsideDir := filepath.Join(t.TempDir(), "outside-secrets")
	writeTestSkillDir(t, outsideDir, skill, "outside-secret-data")

	dirPath, _, err := AllocateBackupDir(homeDir, skill, t1)
	if err != nil {
		t.Fatalf("AllocateBackupDir: %v", err)
	}

	if err := schema.SaveBackupEntry(filepath.Join(dirPath, lockEntryName), homeDir, &schema.BackupEntry{
		SchemaVersion: schema.CurrentSchemaVersion,
		Skill:         skill,
		Reason:        schema.ReasonUpdate,
		BackedUpAt:    t1.Format(time.RFC3339),
		Entry: schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: testLibHashABC,
			InstalledAt: t1.Format(time.RFC3339),
			UpdatedAt:   t1.Format(time.RFC3339),
		},
	}); err != nil {
		t.Fatalf("SaveBackupEntry: %v", err)
	}

	if err := os.Symlink(outsideDir, filepath.Join(dirPath, backupContent)); err != nil {
		t.Fatalf("symlink content: %v", err)
	}

	if _, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill}); err == nil {
		t.Fatalf("expected error rejecting symlinked backup content/ directory")
	}

	if _, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill, DiffOnly: true}); err == nil {
		t.Fatalf("expected --diff error rejecting symlinked backup content/ directory")
	}
}

func TestRestore_FailsFastOnCorruptConfigAndCanceledContext(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	seedBackup(t, homeDir, skill, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "v1")

	// Canceled context aborts immediately.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := Restore(canceledCtx, RestoreOptions{HomeDir: homeDir, Skill: skill}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Unsupported schemaVersion in config.json fails fast before mutating store.
	if err := os.WriteFile(ConfigFilePath(homeDir), []byte(`{"schemaVersion":99}`+"\n"), 0o600); err != nil {
		t.Fatalf("write bad config.json: %v", err)
	}

	if _, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill}); !errors.Is(err, schema.ErrUnsupportedSchemaVersion) {
		t.Fatalf("expected ErrUnsupportedSchemaVersion, got %v", err)
	}
}

func TestRestore_DetectsBackupContentDriftBeforeLock(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	backupDir, _ := seedBackup(t, homeDir, skill, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
		UpdatedAt:   testLibTimeStr,
	}, "original-backup")

	_, err := Restore(t.Context(), RestoreOptions{
		HomeDir: homeDir,
		Skill:   skill,
		BeforeLockHook: func() error {
			return os.WriteFile(filepath.Join(backupDir, backupContent, "SKILL.md"), []byte("tampered"), 0o600)
		},
	})

	if _, ok := errors.AsType[*LockDriftError](err); !ok {
		t.Fatalf("expected *LockDriftError on backup content drift, got %v", err)
	}
}

func TestVerifyStoreSnapshot_DetectsUnknownExtraFieldDrift(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	lockPath := LockFilePath(homeDir)

	raw1 := `{"schemaVersion":1,"skills":{"alpha":{"kind":"authored","installedAt":"2026-12-17T10:00:00Z","futureKey":"v1"}}}` + "\n"
	if err := os.WriteFile(lockPath, []byte(raw1), 0o600); err != nil {
		t.Fatalf("write lock1: %v", err)
	}

	lf1, err := schema.LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("load lock1: %v", err)
	}

	snap, err := CaptureStoreSnapshot(homeDir, skill, lf1, false)
	if err != nil {
		t.Fatalf("CaptureStoreSnapshot: %v", err)
	}

	raw2 := `{"schemaVersion":1,"skills":{"alpha":{"kind":"authored","installedAt":"2026-12-17T10:00:00Z","futureKey":"v2"}}}` + "\n"
	if err := os.WriteFile(lockPath, []byte(raw2), 0o600); err != nil {
		t.Fatalf("write lock2: %v", err)
	}

	lf2, err := schema.LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("load lock2: %v", err)
	}

	if _, ok := errors.AsType[*LockDriftError](VerifyStoreSnapshot(homeDir, lf2, snap)); !ok {
		t.Fatalf("expected *LockDriftError for unknown extra field drift")
	}
}

func TestRestore_LinkedDiffSummaries(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	extDir := filepath.Join(t.TempDir(), "ext-linked")
	writeTestSkillDir(t, extDir, skill, "linked-body")

	seedBackup(t, homeDir, skill, t1, schema.ReasonLinkReplace, schema.LockEntry{
		Kind:        schema.KindLinked,
		Path:        extDir,
		InstalledAt: testLibTimeStr,
	}, "")

	resAbsent, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill, DiffOnly: true})
	if err != nil || !strings.Contains(resAbsent.DiffText, "(absent)") || !strings.Contains(resAbsent.DiffText, extDir) {
		t.Fatalf("unexpected linked diff (absent): err=%v diff=%q", err, resAbsent.DiffText)
	}

	writeTestSkillDir(t, SkillStorePath(homeDir, skill), skill, "regular")

	resReg, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill, DiffOnly: true})
	if err != nil || !strings.Contains(resReg.DiffText, "directory (store copy)") || !strings.Contains(resReg.DiffText, extDir) {
		t.Fatalf("unexpected linked diff (regular): err=%v diff=%q", err, resReg.DiffText)
	}
}

func TestRestore_OverDanglingStoreSymlink(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	if err := os.MkdirAll(StoreDir(homeDir), 0o700); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	danglingTarget := filepath.Join(t.TempDir(), "does-not-exist")
	if err := os.Symlink(danglingTarget, SkillStorePath(homeDir, skill)); err != nil {
		t.Fatalf("create dangling symlink: %v", err)
	}

	seedBackup(t, homeDir, skill, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testLibHashABC,
		InstalledAt: testLibTimeStr,
		UpdatedAt:   testLibTimeStr,
	}, "restored-over-dangling")

	res, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill})
	if err != nil || res.PreRestoreBackup == "" {
		t.Fatalf("restore over dangling symlink failed: err=%v res=%+v", err, res)
	}

	preBak, err := SelectBackup(homeDir, skill, res.PreRestoreBackup)
	if err != nil || preBak.Kind != schema.KindLinked || preBak.Entry.Path != danglingTarget {
		t.Fatalf("expected linked pre-restore backup pointing to %q, got %+v (err=%v)", danglingTarget, preBak, err)
	}
}

func TestRestore_LinkedDiffIdenticalAndDriftedDir(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	extDir := filepath.Join(t.TempDir(), "ext-same")
	writeTestSkillDir(t, extDir, skill, "linked-body")

	seedBackup(t, homeDir, skill, t1, schema.ReasonLinkReplace, schema.LockEntry{
		Kind:        schema.KindLinked,
		Path:        extDir,
		InstalledAt: testLibTimeStr,
	}, "")

	if err := os.MkdirAll(StoreDir(homeDir), 0o700); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	if err := os.Symlink(extDir, SkillStorePath(homeDir, skill)); err != nil {
		t.Fatalf("symlink store: %v", err)
	}

	// Identical linked target produces empty diff.
	resSame, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill, DiffOnly: true})
	if err != nil || resSame.DiffText != "" {
		t.Fatalf("expected empty diff for identical linked target, got err=%v diff=%q", err, resSame.DiffText)
	}

	// Drifted regular directory when lock.json says linked must not be mislabeled as symlink.
	if err := os.Remove(SkillStorePath(homeDir, skill)); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}

	writeTestSkillDir(t, SkillStorePath(homeDir, skill), skill, "drifted-dir")

	lf := schema.NewLockFile()
	lf.Skills[skill] = schema.LockEntry{
		Kind:        schema.KindLinked,
		Path:        extDir,
		InstalledAt: testLibTimeStr,
	}

	if err := schema.SaveLockFile(LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	resDrift, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill, DiffOnly: true})
	if err != nil || !strings.Contains(resDrift.DiffText, "directory (store copy; lock.json expects symlink") {
		t.Fatalf("expected drifted dir diff description, got err=%v diff=%q", err, resDrift.DiffText)
	}
}

func TestRestore_MissingLinkedTargetNoDuplicateLintWarningAndLockGuard(t *testing.T) {
	t.Parallel()

	// Empty HomeDir rejected.
	if _, err := Restore(t.Context(), RestoreOptions{Skill: testLibSkillAlpha}); err == nil {
		t.Fatalf("expected error for empty HomeDir")
	}

	// Symlinked .lock rejected by AcquireLibraryLock.
	homeLock := t.TempDir()

	extLock := filepath.Join(t.TempDir(), "ext.lock")
	if err := os.Symlink(extLock, LockPath(homeLock)); err != nil {
		t.Fatalf("symlink .lock: %v", err)
	}

	if _, err := storelock.Acquire(t.Context(), homeLock, "test"); err == nil || !strings.Contains(err.Error(), "must be a regular file") {
		t.Fatalf("expected symlinked .lock rejection, got %v", err)
	}

	// Restoring a linked skill with missing target emits only the missing-target warning (no contradictory missing-from-store lint warning).
	homeDir := t.TempDir()
	skill := testLibSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	missingPath := filepath.Join(t.TempDir(), "gone")

	seedBackup(t, homeDir, skill, t1, schema.ReasonLinkReplace, schema.LockEntry{
		Kind:        schema.KindLinked,
		Path:        missingPath,
		InstalledAt: testLibTimeStr,
	}, "")

	res, err := Restore(t.Context(), RestoreOptions{HomeDir: homeDir, Skill: skill})
	if err != nil {
		t.Fatalf("restore linked missing target: %v", err)
	}

	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "points to missing path") {
		t.Fatalf("expected single missing-target warning without duplicate lint error, got %v", res.Warnings)
	}
}
