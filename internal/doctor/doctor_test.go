package doctor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/gitx"

	"github.com/not-lucky/ars/internal/doctor"
	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/syncer"
)

const testDefaultTarget = ".agents/skills"

func runDoctorWithFix(t *testing.T, opts doctor.Options) (doctor.Result, error) {
	t.Helper()

	res, err := doctor.Run(testCtx(t), opts)
	if err != nil {
		return doctor.Result{}, err
	}

	if err := syncer.ApplyDoctorFixes(testCtx(t), opts.HomeDir, opts.ProjectRoot, &res); err != nil {
		return doctor.Result{}, err
	}

	return res, nil
}

func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()

	mustMkdirAll(t, filepath.Dir(path))

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()

	mustMkdirAll(t, filepath.Dir(link))

	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func createStoreSkill(t *testing.T, homeDir, name, body string) string {
	t.Helper()

	dir := filepath.Join(homeDir, "store", name)
	mustWriteFile(t, filepath.Join(dir, "SKILL.md"), "---\nname: "+name+"\ndescription: test\n---\n"+body+"\n")

	return dir
}

func findChecks(checks []doctor.CheckFinding, checkID string) []doctor.CheckFinding {
	out := make([]doctor.CheckFinding, 0)

	for _, c := range checks {
		if c.Check == checkID {
			out = append(out, c)
		}
	}

	return out
}

func initCleanProject(t *testing.T, homeDir, projDir string, m *schema.Manifest) {
	t.Helper()

	mustMkdirAll(t, projDir)

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}
}

func setupAllFifteenFixture(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	targetDir := filepath.Join(projDir, ".agents", "skills")
	mustMkdirAll(t, targetDir)

	goodDir := createStoreSkill(t, homeDir, "good-skill", "body")
	createStoreSkill(t, homeDir, "missing-link-skill", "body")
	createStoreSkill(t, homeDir, "mispointed-skill", "body")
	staleDir := createStoreSkill(t, homeDir, "stale-skill", "body")
	gitDir := createStoreSkill(t, homeDir, "git-skill", "original")

	gitOrigHash, err := fsx.HashSkillDir(gitDir)
	if err != nil {
		t.Fatalf("hash git skill: %v", err)
	}

	mustWriteFile(t, filepath.Join(gitDir, "SKILL.md"), "---\nname: git-skill\ndescription: test\n---\nedited\n")

	brokenExt := filepath.Join(t.TempDir(), "deleted-ext")
	mustSymlink(t, brokenExt, filepath.Join(homeDir, "store", "broken-link"))
	createStoreSkill(t, homeDir, "untracked-store-skill", "body")

	saveAllFifteenLibraryFiles(t, homeDir, projDir, gitOrigHash, brokenExt)
	populateAllFifteenTargets(t, homeDir, targetDir, goodDir, gitDir, staleDir)
	mustMkdirAll(t, filepath.Join(homeDir, ".staging", "stage-orphan"))

	return homeDir, projDir
}

func saveAllFifteenLibraryFiles(t *testing.T, homeDir, projDir, gitOrigHash, brokenExt string) {
	t.Helper()

	lf := schema.NewLockFile()
	lf.Skills["good-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["missing-link-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["mispointed-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["stale-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["git-skill"] = schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      "https://example.com/repo.git",
		Ref:         "main",
		Commit:      strings.Repeat("a", 40),
		ContentHash: gitOrigHash,
	}
	lf.Skills["broken-link"] = schema.LockEntry{Kind: schema.KindLinked, Path: brokenExt}
	lf.Skills["ghost-lock-skill"] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		"attached-prof":   {"good-skill", "git-skill", "attached-missing-skill"},
		"unattached-prof": {"unattached-missing-skill"},
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	ignoreMode := "gitignore"
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{testDefaultTarget}
	m.Profiles = []string{"attached-prof"}
	m.Enabled = []string{"missing-link-skill", "mispointed-skill", "missing-from-store"}
	m.Sources["missing-from-store"] = schema.SourceEntry{Source: "org/repo", Subpath: "missing-from-store"}
	m.ProfileSnapshots["attached-prof"] = []string{"good-skill", "removed-from-prof"}
	initCleanProject(t, homeDir, projDir, m)

	corruptProj := t.TempDir()
	mustWriteFile(t, filepath.Join(corruptProj, project.ManifestFilename), "{invalid json")

	staleProj := filepath.Join(t.TempDir(), "deleted-project")

	pf := schema.NewProjectsFile()
	pf.Projects[projDir] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}
	pf.Projects[corruptProj] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}
	pf.Projects[staleProj] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}
}

func populateAllFifteenTargets(t *testing.T, homeDir, targetDir, goodDir, gitDir, staleDir string) {
	t.Helper()

	mustSymlink(t, goodDir, filepath.Join(targetDir, "good-skill"))
	mustSymlink(t, gitDir, filepath.Join(targetDir, "git-skill"))
	mustSymlink(t, filepath.Join(homeDir, "store", "deleted-skill"), filepath.Join(targetDir, "deleted-skill"))
	mustSymlink(t, goodDir, filepath.Join(targetDir, "mispointed-skill"))
	mustSymlink(t, staleDir, filepath.Join(targetDir, "stale-skill"))
	mustSymlink(t, filepath.Join(t.TempDir(), "outside"), filepath.Join(targetDir, "ext-link"))
	mustMkdirAll(t, filepath.Join(targetDir, "hand-made-skill"))
}

func TestRun_AllFifteenChecksDetected(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupAllFifteenFixture(t)

	res, err := doctor.Run(testCtx(t), doctor.Options{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
	})
	if err != nil {
		t.Fatalf("doctor.Run: %v", err)
	}

	assertAllCheckIDsPresent(t, res.Checks)
	assertCheckSeveritiesAndCounts(t, res)
	assertMissingStoreSeverities(t, res.Checks)
	assertProfileDriftMessage(t, res.Checks)

	if !res.HasBlockingFindings(false) {
		t.Errorf("expected blocking errors")
	}
}

func assertCheckSeveritiesAndCounts(t *testing.T, res doctor.Result) {
	t.Helper()

	wantSev := map[string]doctor.Severity{
		doctor.CheckDanglingManagedSymlink:    doctor.SeverityError,
		doctor.CheckBrokenLinkedSkill:         doctor.SeverityError,
		doctor.CheckMissingTargetSymlink:      doctor.SeverityWarning,
		doctor.CheckMispointedManagedSymlink:  doctor.SeverityWarning,
		doctor.CheckStaleManagedSymlink:       doctor.SeverityWarning,
		doctor.CheckUnmanagedSymlink:          doctor.SeverityWarning,
		doctor.CheckGitHygieneStale:           doctor.SeverityWarning,
		doctor.CheckLockStoreMismatch:         doctor.SeverityWarning,
		doctor.CheckCorruptRegisteredManifest: doctor.SeverityWarning,
		doctor.CheckOrphanedStaging:           doctor.SeverityInfo,
		doctor.CheckProfileSnapshotDrift:      doctor.SeverityInfo,
		doctor.CheckLocallyEditedGitSkill:     doctor.SeverityInfo,
		doctor.CheckUnmanagedTargetDir:        doctor.SeverityInfo,
		doctor.CheckStaleProjectEntry:         doctor.SeverityInfo,
	}

	var errs, warns, infos int

	for _, c := range res.Checks {
		if want, ok := wantSev[c.Check]; ok && c.Severity != want {
			t.Errorf("check %q severity = %q, want %q", c.Check, c.Severity, want)
		}

		switch c.Severity {
		case doctor.SeverityError:
			errs++
		case doctor.SeverityWarning:
			warns++
		case doctor.SeverityInfo:
			infos++
		}
	}

	if res.ErrorCount != errs || res.WarningCount != warns || res.InfoCount != infos {
		t.Errorf(
			"counts = (%d,%d,%d), want (%d,%d,%d)",
			res.ErrorCount, res.WarningCount, res.InfoCount, errs, warns, infos,
		)
	}
}

func assertAllCheckIDsPresent(t *testing.T, checks []doctor.CheckFinding) {
	t.Helper()

	seen := make(map[string]bool, len(checks))
	for _, c := range checks {
		seen[c.Check] = true
	}

	for _, id := range naming.AllDoctorCheckIDs() {
		if !seen[id] {
			t.Errorf("expected check ID %q to be reported, got checks: %+v", id, checks)
		}
	}
}

func assertMissingStoreSeverities(t *testing.T, checks []doctor.CheckFinding) {
	t.Helper()

	missingFindings := findChecks(checks, doctor.CheckMissingStoreSkill)
	if len(missingFindings) != 3 {
		t.Fatalf("expected 3 missing-store-skill findings (enabled, attached profile, unattached profile), got %+v", missingFindings)
	}

	var errorCount, infoCount int

	for _, f := range missingFindings {
		if f.Severity == doctor.SeverityError {
			errorCount++

			if strings.Contains(f.Message, "missing-from-store") && !strings.Contains(f.Hint, "ars sync --fetch") {
				t.Errorf("expected ars sync --fetch hint, got %q", f.Hint)
			}
		}

		if f.Severity == doctor.SeverityInfo {
			infoCount++
		}
	}

	if errorCount != 2 || infoCount != 1 {
		t.Errorf("expected 2 error and 1 info missing-store-skill findings, got %+v", missingFindings)
	}
}

func assertProfileDriftMessage(t *testing.T, checks []doctor.CheckFinding) {
	t.Helper()

	drifts := findChecks(checks, doctor.CheckProfileSnapshotDrift)
	if len(drifts) != 1 {
		t.Fatalf("expected 1 profile-snapshot-drift finding, got %+v", drifts)
	}

	if !strings.Contains(drifts[0].Message, "+git-skill") || !strings.Contains(drifts[0].Message, "-removed-from-prof") {
		t.Errorf("expected inline +added/-removed diff in message, got %q", drifts[0].Message)
	}

	if !strings.Contains(drifts[0].Hint, "ars sync --refresh-snapshots") {
		t.Errorf("expected refresh-snapshots hint, got %q", drifts[0].Hint)
	}
}

type fixFixturePaths struct {
	homeDir           string
	projDir           string
	targetDir         string
	goodDir           string
	danglingManaged   string
	danglingUnmanaged string
	mispointed        string
	staleLink         string
	staleProj         string
	orphanStaging     string
}

func setupFixFixture(t *testing.T) fixFixturePaths {
	t.Helper()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	targetDir := filepath.Join(projDir, ".agents", "skills")
	mustMkdirAll(t, targetDir)

	goodDir := createStoreSkill(t, homeDir, "good-skill", "body")
	otherDir := createStoreSkill(t, homeDir, "other-skill", "body")
	staleDir := createStoreSkill(t, homeDir, "stale-skill", "body")

	lf := schema.NewLockFile()
	lf.Skills["good-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["other-skill"] = schema.LockEntry{Kind: schema.KindAuthored}
	lf.Skills["stale-skill"] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	ignoreMode := "gitignore"
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{testDefaultTarget}
	m.Enabled = []string{"good-skill", "other-skill"}
	initCleanProject(t, homeDir, projDir, m)

	f := fixFixturePaths{
		homeDir:           homeDir,
		projDir:           projDir,
		targetDir:         targetDir,
		goodDir:           goodDir,
		danglingManaged:   filepath.Join(targetDir, "gone-skill"),
		danglingUnmanaged: filepath.Join(targetDir, "ext-dangling"),
		mispointed:        filepath.Join(targetDir, "good-skill"),
		staleLink:         filepath.Join(targetDir, "stale-skill"),
		staleProj:         filepath.Join(t.TempDir(), "missing-proj"),
		orphanStaging:     filepath.Join(homeDir, ".staging", "stage-123"),
	}

	mustSymlink(t, filepath.Join(homeDir, "store", "gone-skill"), f.danglingManaged)
	mustSymlink(t, filepath.Join(t.TempDir(), "does-not-exist"), f.danglingUnmanaged)
	mustSymlink(t, otherDir, f.mispointed)
	mustSymlink(t, staleDir, f.staleLink)
	mustMkdirAll(t, f.orphanStaging)

	pf := schema.NewProjectsFile()
	pf.Projects[f.staleProj] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}

	return f
}

func TestRun_FixSafeAndIdempotentAndDryRun(t *testing.T) {
	t.Parallel()

	f := setupFixFixture(t)

	assertDryRunLeavesDiskUntouched(t, f)

	fixRes, err := runDoctorWithFix(t, doctor.Options{
		HomeDir:     f.homeDir,
		ProjectRoot: f.projDir,
	})
	if err != nil {
		t.Fatalf("doctor --fix: %v", err)
	}

	if fixRes.ErrorCount != 0 {
		t.Errorf("expected 0 unfixed errors after --fix, got %d (%+v)", fixRes.ErrorCount, fixRes.Checks)
	}

	assertFixAppliedCleanly(t, f)

	secondRes, err := runDoctorWithFix(t, doctor.Options{
		HomeDir:     f.homeDir,
		ProjectRoot: f.projDir,
	})
	if err != nil {
		t.Fatalf("second doctor --fix: %v", err)
	}

	if len(secondRes.Checks) != 1 || secondRes.Checks[0].Check != doctor.CheckUnmanagedSymlink {
		t.Errorf("expected only unmanaged-symlink remaining on second run, got %+v", secondRes.Checks)
	}
}

func assertDryRunLeavesDiskUntouched(t *testing.T, f fixFixturePaths) {
	t.Helper()

	dryRes, err := runDoctorWithFix(t, doctor.Options{
		HomeDir:     f.homeDir,
		ProjectRoot: f.projDir,
		DryRun:      true,
	})
	if err != nil {
		t.Fatalf("dry-run doctor: %v", err)
	}

	if !dryRes.DryRun || !dryRes.HasBlockingFindings(false) {
		t.Errorf("expected DryRun=true and blocking unfixed errors, got %+v", dryRes)
	}

	for _, c := range dryRes.Checks {
		if c.Fixed {
			t.Errorf("expected Fixed=false under --dry-run for %+v", c)
		}
	}

	assertDryRunDiskState(t, f)
}

func assertDryRunDiskState(t *testing.T, f fixFixturePaths) {
	t.Helper()

	if _, err := os.Lstat(f.danglingManaged); err != nil {
		t.Fatalf("dry-run must not remove %s: %v", f.danglingManaged, err)
	}

	if _, err := os.Lstat(f.staleLink); err != nil {
		t.Fatalf("dry-run must not remove %s: %v", f.staleLink, err)
	}

	gotMispointed, err := os.Readlink(f.mispointed)
	if err != nil {
		t.Fatalf("readlink mispointed after dry-run: %v", err)
	}

	canonGood, _ := project.CanonicalRoot(f.goodDir)
	if gotMispointed == canonGood {
		t.Errorf("dry-run must not retarget mispointed symlink to %q", canonGood)
	}

	if _, err := os.Lstat(filepath.Join(f.targetDir, "other-skill")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run must not create missing target symlink, err=%v", err)
	}

	if _, err := os.Stat(f.orphanStaging); err != nil {
		t.Fatalf("dry-run must not remove orphan staging %s: %v", f.orphanStaging, err)
	}

	if _, err := os.Stat(filepath.Join(f.projDir, ".gitignore")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run must not write .gitignore, err=%v", err)
	}

	pf, err := schema.LoadProjectsFile(filepath.Join(f.homeDir, project.ProjectsFilename))
	if err != nil {
		t.Fatalf("load projects.json after dry-run: %v", err)
	}

	if _, exists := pf.Projects[f.staleProj]; !exists {
		t.Errorf("dry-run must not prune stale project entry")
	}
}

func assertFixAppliedCleanly(t *testing.T, f fixFixturePaths) {
	t.Helper()

	if _, err := os.Lstat(f.danglingUnmanaged); err != nil {
		t.Fatalf("unmanaged symlink must not be deleted: %v", err)
	}

	if _, err := os.Lstat(f.danglingManaged); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected dangling managed symlink removed, err=%v", err)
	}

	if _, err := os.Lstat(f.staleLink); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected stale managed symlink removed, err=%v", err)
	}

	gotGoodTarget, err := os.Readlink(f.mispointed)
	if err != nil {
		t.Fatalf("readlink repaired symlink: %v", err)
	}

	canonGood, _ := project.CanonicalRoot(f.goodDir)
	if gotGoodTarget != canonGood {
		t.Errorf("repaired symlink target = %q, want %q", gotGoodTarget, canonGood)
	}

	if _, err := os.Lstat(filepath.Join(f.targetDir, "other-skill")); err != nil {
		t.Errorf("expected missing-target-symlink created: %v", err)
	}

	if _, err := os.Stat(f.orphanStaging); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected orphaned staging removed, err=%v", err)
	}

	reloadedPF, err := schema.LoadProjectsFile(filepath.Join(f.homeDir, project.ProjectsFilename))
	if err != nil {
		t.Fatalf("reload projects.json: %v", err)
	}

	if _, exists := reloadedPF.Projects[f.staleProj]; exists {
		t.Errorf("expected stale project pruned from projects.json")
	}

	gitignoreBytes, err := os.ReadFile(filepath.Join(f.projDir, ".gitignore"))
	if err != nil {
		t.Fatalf("read rewritten .gitignore: %v", err)
	}

	if !strings.Contains(string(gitignoreBytes), ".agents/skills/good-skill") {
		t.Errorf("expected rewritten .gitignore to include active skill, got %q", string(gitignoreBytes))
	}
}

func TestRun_ActiveStagingLockSkippedAndUnlockedCleaned(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	stagingRoot := filepath.Join(homeDir, ".staging")
	activeDir := filepath.Join(stagingRoot, "stage-active")
	orphanDir := filepath.Join(stagingRoot, "stage-orphan")

	mustMkdirAll(t, activeDir)
	mustMkdirAll(t, orphanDir)

	activeLock, acquired, err := fsx.TryLock(activeDir + ".lock")
	if err != nil || !acquired {
		t.Fatalf("acquire active staging lock: acquired=%v err=%v", acquired, err)
	}

	defer func() {
		_ = activeLock.Unlock()
	}()

	res, err := runDoctorWithFix(t, doctor.Options{
		HomeDir: homeDir,
	})
	if err != nil {
		t.Fatalf("doctor.Run: %v", err)
	}

	if len(res.Checks) != 1 || res.Checks[0].Check != doctor.CheckOrphanedStaging || !res.Checks[0].Fixed {
		t.Fatalf("expected 1 fixed orphaned-staging finding, got %+v", res.Checks)
	}

	if _, err := os.Stat(activeDir); err != nil {
		t.Errorf("active staging dir must not be deleted: %v", err)
	}

	if _, err := os.Stat(orphanDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("orphan staging dir should be deleted, err=%v", err)
	}
}

func TestRun_IgnoreExcludesFromFindingsCountsExitAndFix(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	staleProj := filepath.Join(t.TempDir(), "gone")

	pf := schema.NewProjectsFile()
	pf.Projects[staleProj] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}

	res, err := runDoctorWithFix(t, doctor.Options{
		HomeDir: homeDir,
		Ignore:  []string{doctor.CheckStaleProjectEntry},
	})
	if err != nil {
		t.Fatalf("doctor.Run: %v", err)
	}

	if len(res.Checks) != 0 || res.InfoCount != 0 {
		t.Fatalf("expected ignored check excluded, got %+v", res)
	}

	reloaded, err := schema.LoadProjectsFile(filepath.Join(homeDir, project.ProjectsFilename))
	if err != nil {
		t.Fatalf("reload projects.json: %v", err)
	}

	if _, ok := reloaded.Projects[staleProj]; !ok {
		t.Errorf("ignored stale-project-entry must NOT be removed from projects.json")
	}
}

func TestRun_UnknownIgnoreAndSymlinkPreflight(t *testing.T) {
	t.Parallel()

	t.Run("unknown ignore id returns suggestions", func(t *testing.T) {
		t.Parallel()

		_, err := doctor.Run(testCtx(t), doctor.Options{
			HomeDir: t.TempDir(),
			Ignore:  []string{"unmanaged-symlnk"},
		})

		checkErr, ok := errors.AsType[*doctor.UnknownCheckError](err)
		if !ok {
			t.Fatalf("expected *UnknownCheckError, got %v", err)
		}

		if !slices.Contains(checkErr.Suggestions, doctor.CheckUnmanagedSymlink) {
			t.Errorf("expected suggestion %q, got %v", doctor.CheckUnmanagedSymlink, checkErr.Suggestions)
		}
	})

	t.Run("symlink preflight failure stops immediately", func(t *testing.T) {
		t.Parallel()

		_, err := doctor.Run(testCtx(t), doctor.Options{
			HomeDir: t.TempDir(),
			CheckSymlink: func(_ string) error {
				return fsx.ErrSymlinkUnsupported
			},
		})
		if !errors.Is(err, fsx.ErrSymlinkUnsupported) {
			t.Fatalf("expected ErrSymlinkUnsupported, got %v", err)
		}
	})
}

func TestRun_OutsideProjectRunsLibraryChecksOnly(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	mustMkdirAll(t, filepath.Join(homeDir, ".staging", "stage-outside"))

	res, err := doctor.Run(testCtx(t), doctor.Options{
		HomeDir: homeDir,
	})
	if err != nil {
		t.Fatalf("doctor.Run outside project: %v", err)
	}

	if len(res.Checks) != 1 || res.Checks[0].Check != doctor.CheckOrphanedStaging {
		t.Fatalf("expected orphaned-staging check outside project, got %+v", res.Checks)
	}

	if res.HasBlockingFindings(true) {
		t.Errorf("info finding must not block even under --strict")
	}
}

func TestRun_EdgeCases_MispointedMissingStore_NonDirProjectRoot_DualPreflight(t *testing.T) {
	t.Parallel()

	t.Run("mispointed active skill missing from store gives restore hint", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		targetDir := filepath.Join(projDir, ".agents", "skills")
		mustMkdirAll(t, targetDir)

		otherDir := createStoreSkill(t, homeDir, "other-skill", "body")

		ignoreMode := "none"
		m := schema.NewManifest()
		m.IgnoreMode = &ignoreMode
		m.Targets = []string{testDefaultTarget}
		m.Enabled = []string{"missing-skill"}
		initCleanProject(t, homeDir, projDir, m)

		mustSymlink(t, otherDir, filepath.Join(targetDir, "missing-skill"))

		res, err := runDoctorWithFix(t, doctor.Options{
			HomeDir:     homeDir,
			ProjectRoot: projDir,
		})
		if err != nil {
			t.Fatalf("doctor.Run: %v", err)
		}

		mispointed := findChecks(res.Checks, doctor.CheckMispointedManagedSymlink)
		if len(mispointed) != 1 || mispointed[0].Fixed {
			t.Fatalf("expected 1 unfixed mispointed-managed-symlink, got %+v", mispointed)
		}

		if !strings.Contains(mispointed[0].Hint, "Restore or reinstall") {
			t.Errorf("expected restore/reinstall hint, got %q", mispointed[0].Hint)
		}
	})

	t.Run("non-directory registered project root is stale-project-entry", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		fileAsRoot := filepath.Join(t.TempDir(), "not-a-dir")
		mustWriteFile(t, fileAsRoot, "plain file")

		pf := schema.NewProjectsFile()
		pf.Projects[fileAsRoot] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}

		if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
			t.Fatalf("save projects.json: %v", err)
		}

		res, err := doctor.Run(testCtx(t), doctor.Options{HomeDir: homeDir})
		if err != nil {
			t.Fatalf("doctor.Run: %v", err)
		}

		if len(res.Checks) != 1 || res.Checks[0].Check != doctor.CheckStaleProjectEntry {
			t.Fatalf("expected stale-project-entry for non-dir root, got %+v", res.Checks)
		}
	})

	t.Run("preflight probes both project root and home dir", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()

		ignoreMode := "none"
		m := schema.NewManifest()
		m.IgnoreMode = &ignoreMode
		initCleanProject(t, homeDir, projDir, m)

		var probed []string

		_, err := doctor.Run(testCtx(t), doctor.Options{
			HomeDir:     homeDir,
			ProjectRoot: projDir,
			CheckSymlink: func(dir string) error {
				probed = append(probed, dir)
				if dir == homeDir {
					return fsx.ErrSymlinkUnsupported
				}

				return nil
			},
		})
		if !errors.Is(err, fsx.ErrSymlinkUnsupported) {
			t.Fatalf("expected ErrSymlinkUnsupported from homeDir probe, got %v (probed=%v)", err, probed)
		}

		if len(probed) != 2 {
			t.Errorf("expected both projectRoot and homeDir to be probed, got %v", probed)
		}
	})
}

func TestRun_BrokenLinkedSkillAndGitSymlinkBoundaries(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	storeDir := filepath.Join(homeDir, "store")
	mustMkdirAll(t, storeDir)

	// 1. Untracked broken symlink in store/ should only report lock-store-mismatch, not broken-linked-skill.
	mustSymlink(t, filepath.Join(t.TempDir(), "missing"), filepath.Join(storeDir, "stray-link"))

	// 2. KindLinked pointing to a regular file (not a directory) must report broken-linked-skill.
	fileTarget := filepath.Join(t.TempDir(), "plain-file")
	mustWriteFile(t, fileTarget, "not a dir")
	mustSymlink(t, fileTarget, filepath.Join(storeDir, "file-link"))

	// 3. KindGit replaced with a symlink to a dir should not crash or dereference in locally-edited-git-skill.
	extDir := t.TempDir()
	mustWriteFile(t, filepath.Join(extDir, "SKILL.md"), "---\nname: git-sym\ndescription: test\n---\nbody\n")
	mustSymlink(t, extDir, filepath.Join(storeDir, "git-sym"))

	lf := schema.NewLockFile()
	lf.Skills["file-link"] = schema.LockEntry{Kind: schema.KindLinked, Path: fileTarget}
	lf.Skills["git-sym"] = schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      "https://example.com/repo.git",
		Ref:         "main",
		Commit:      strings.Repeat("b", 40),
		ContentHash: "sha256:" + strings.Repeat("0", 64),
	}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	res, err := doctor.Run(testCtx(t), doctor.Options{HomeDir: homeDir})
	if err != nil {
		t.Fatalf("doctor.Run: %v", err)
	}

	broken := findChecks(res.Checks, doctor.CheckBrokenLinkedSkill)
	if len(broken) != 1 || !strings.Contains(broken[0].Message, "file-link") {
		t.Fatalf("expected exactly 1 broken-linked-skill for file-link, got %+v", broken)
	}

	mismatches := findChecks(res.Checks, doctor.CheckLockStoreMismatch)
	if len(mismatches) != 1 || !strings.Contains(mismatches[0].Message, "stray-link") {
		t.Fatalf("expected 1 lock-store-mismatch for stray-link, got %+v", mismatches)
	}

	if edited := findChecks(res.Checks, doctor.CheckLocallyEditedGitSkill); len(edited) != 0 {
		t.Errorf("expected symlinked KindGit entry to not be dereferenced, got %+v", edited)
	}
}

func TestRun_ActiveBrokenLinkedSkillPreservesTargetSymlinkOnFix(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	targetDir := filepath.Join(projDir, ".agents", "skills")
	mustMkdirAll(t, targetDir)

	missingExt := filepath.Join(t.TempDir(), "gone-ext")
	storeLink := filepath.Join(homeDir, "store", "linked-skill")
	mustSymlink(t, missingExt, storeLink)

	lf := schema.NewLockFile()
	lf.Skills["linked-skill"] = schema.LockEntry{Kind: schema.KindLinked, Path: missingExt}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	ignoreMode := "none"
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{testDefaultTarget}
	m.Enabled = []string{"linked-skill"}
	initCleanProject(t, homeDir, projDir, m)

	projLink := filepath.Join(targetDir, "linked-skill")
	mustSymlink(t, storeLink, projLink)

	res, err := runDoctorWithFix(t, doctor.Options{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
	})
	if err != nil {
		t.Fatalf("doctor.Run: %v", err)
	}

	if len(findChecks(res.Checks, doctor.CheckBrokenLinkedSkill)) != 1 {
		t.Fatalf("expected broken-linked-skill error, got %+v", res.Checks)
	}

	if len(findChecks(res.Checks, doctor.CheckDanglingManagedSymlink)) != 0 {
		t.Errorf("active broken linked skill must not also emit dangling-managed-symlink: %+v", res.Checks)
	}

	if _, err := os.Lstat(projLink); err != nil {
		t.Errorf("project target symlink for active broken linked skill must stay intact: %v", err)
	}
}

func TestRun_CorruptIgnoreBlockReportedAsGitHygieneStale(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	createStoreSkill(t, homeDir, "alpha", "body")

	lf := schema.NewLockFile()
	lf.Skills["alpha"] = schema.LockEntry{Kind: schema.KindAuthored}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	ignoreMode := schema.IgnoreModeGitignore
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{testDefaultTarget}
	m.Enabled = []string{"alpha"}
	initCleanProject(t, homeDir, projDir, m)

	mustSymlink(
		t,
		filepath.Join(homeDir, "store", "alpha"),
		filepath.Join(projDir, ".agents", "skills", "alpha"),
	)

	corruptContent := "node_modules/\n# >>> ars managed (root: .) >>>\n.agents/skills/alpha\n"
	gitignorePath := filepath.Join(projDir, ".gitignore")
	mustWriteFile(t, gitignorePath, corruptContent)

	res, err := runDoctorWithFix(t, doctor.Options{
		HomeDir:     homeDir,
		ProjectRoot: projDir,
	})
	if err != nil {
		t.Fatalf("doctor.Run should report corrupt ignore block as finding, got error: %v", err)
	}

	hygieneFindings := findChecks(res.Checks, doctor.CheckGitHygieneStale)
	if len(hygieneFindings) != 1 {
		t.Fatalf("expected 1 git-hygiene-stale finding, got %+v", hygieneFindings)
	}

	if hygieneFindings[0].Severity != doctor.SeverityWarning {
		t.Errorf("severity = %q, want %q", hygieneFindings[0].Severity, doctor.SeverityWarning)
	}

	if hygieneFindings[0].Fixed {
		t.Errorf("corrupt ignore block must not be auto-fixed: %+v", hygieneFindings[0])
	}

	after, err := os.ReadFile(gitignorePath) //nolint:gosec // test temp directory path
	if err != nil {
		t.Fatalf("read .gitignore after fix: %v", err)
	}

	if string(after) != corruptContent {
		t.Errorf(".gitignore was mutated despite corrupt markers: got %q", string(after))
	}
}

func testCtx(t *testing.T) context.Context {
	t.Helper()

	return gitx.WithEnvLookup(t.Context(), func(string) string { return "" })
}
