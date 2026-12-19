package inspect_test

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/not-lucky/ars/internal/inspect"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

func setupShowFixture(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projRoot := t.TempDir()

	skillDir := writeTestSkill(t, homeDir, "alpha-skill", "Identical trigger description for testing", "Hello body")
	writeTestSkill(t, homeDir, "beta-skill", "Identical trigger description for testing", "Other body")

	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o750); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}

	if err := os.WriteFile(filepath.Join(skillDir, "references", "api.md"), []byte("API reference docs"), 0o600); err != nil {
		t.Fatalf("write reference: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(skillDir, "scripts"), 0o750); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}

	scriptPath := filepath.Join(skillDir, "scripts", "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho hi\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}

	if err := os.Chmod(scriptPath, 0o700); err != nil { //nolint:gosec // test fixture verifies executable bit detection on skill script
		t.Fatalf("chmod script: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills["alpha-skill"] = schema.LockEntry{Kind: schema.KindAuthored, ContentHash: "sha256:abc", InstalledAt: testTS1}
	lf.Skills["beta-skill"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS1}
	saveTestLock(t, homeDir, lf)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{testProfileCore: {"alpha-skill"}}
	saveTestConfig(t, homeDir, cfg)

	m := schema.NewManifest()
	m.Targets = []string{testTargetDir}
	m.Profiles = []string{testProfileCore}
	saveTestManifest(t, homeDir, projRoot, m)

	pf := schema.NewProjectsFile()
	pf.Projects[projRoot] = schema.ProjectEntry{LastSynced: testTS2}
	saveTestProjects(t, homeDir, pf)

	return homeDir, projRoot
}

func TestShowMetadataJSONAndExcludesOverlap(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupShowFixture(t)

	outRes, err := inspect.Show(t.Context(), inspect.ShowOptions{HomeDir: homeDir, Skill: "alpha-skill"})
	if err != nil {
		t.Fatalf("Show outside: %v", err)
	}

	if outRes.CurrentProject != nil {
		t.Fatalf("outside CurrentProject = %+v, want nil", outRes.CurrentProject)
	}

	assertShowJSONOmitsAbsent(t, outRes)

	for _, f := range outRes.Lint.Findings {
		if f.Rule == lint.RuleOverlappingTrigger {
			t.Fatalf("unexpected overlapping-trigger finding in single-skill show")
		}
	}

	if outRes.Tokens.References == 0 {
		t.Fatalf("expected non-zero reference tokens")
	}

	inRes, err := inspect.Show(t.Context(), inspect.ShowOptions{HomeDir: homeDir, ProjectRoot: projRoot, Skill: "alpha-skill"})
	if err != nil {
		t.Fatalf("Show inside: %v", err)
	}

	if inRes.CurrentProject == nil || inRes.CurrentProject.State != testStateOn || inRes.CurrentProject.Provenance != "profile:core" {
		t.Fatalf("CurrentProject = %+v, want enabled/profile:core", inRes.CurrentProject)
	}
}

func assertShowJSONOmitsAbsent(t *testing.T, res inspect.ShowResult) {
	t.Helper()

	rawJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal ShowResult: %v", err)
	}

	var rawMap map[string]any
	if err := json.Unmarshal(rawJSON, &rawMap); err != nil {
		t.Fatalf("unmarshal ShowResult: %v", err)
	}

	for _, absentKey := range []string{"currentProject", "source", "ref", "commit", "pinned", "path", "sourcePath"} {
		if _, exists := rawMap[absentKey]; exists {
			t.Fatalf("unexpected JSON key %q present for authored skill outside project", absentKey)
		}
	}
}

func TestReadSkillFileAndDanglingLinked(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skillDir := writeTestSkill(t, homeDir, "my-skill", "Desc", "Body")

	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o750); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}

	if err := os.WriteFile(filepath.Join(skillDir, "references", "api.md"), []byte("hello api"), 0o600); err != nil {
		t.Fatalf("write api.md: %v", err)
	}

	missingExt := filepath.Join(t.TempDir(), "missing-ext")
	if err := os.Symlink(missingExt, filepath.Join(homeDir, project.StoreDirName, "broken-link")); err != nil {
		t.Fatalf("symlink broken-link: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills["my-skill"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS1}
	lf.Skills["broken-link"] = schema.LockEntry{Kind: schema.KindLinked, Path: missingExt, InstalledAt: testTS1}
	saveTestLock(t, homeDir, lf)

	data, err := inspect.ReadSkillFile(homeDir, "my-skill", "references/api.md")
	if err != nil || string(data) != "hello api" {
		t.Fatalf("ReadSkillFile valid = (%q, %v)", string(data), err)
	}

	for _, bad := range []string{"", "references", "../my-skill/SKILL.md", "does-not-exist.md"} {
		_, err := inspect.ReadSkillFile(homeDir, "my-skill", bad)
		if _, ok := errors.AsType[*inspect.InvalidSkillFileError](err); !ok {
			t.Fatalf("ReadSkillFile(%q) err = %v, want *InvalidSkillFileError", bad, err)
		}
	}

	_, err = inspect.ReadSkillFile(homeDir, "broken-link", "SKILL.md")
	if _, ok := errors.AsType[*inspect.DanglingLinkedSkillError](err); !ok {
		t.Fatalf("ReadSkillFile(broken-link) err = %v, want *DanglingLinkedSkillError", err)
	}

	showRes, err := inspect.Show(t.Context(), inspect.ShowOptions{HomeDir: homeDir, Skill: "broken-link"})
	if err != nil || showRes.Lint.ErrorCount == 0 {
		t.Fatalf("Show(broken-link) = (%d errors, %v), want >=1 error and nil err", showRes.Lint.ErrorCount, err)
	}
}

func TestReadSkillFileMissingSkillMD(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(homeDir, project.StoreDirName, "no-readme"), 0o750); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills["no-readme"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS1}
	saveTestLock(t, homeDir, lf)

	_, err := inspect.ReadSkillFile(homeDir, "no-readme", "SKILL.md")
	if _, ok := errors.AsType[*inspect.InvalidSkillFileError](err); !ok {
		t.Fatalf("ReadSkillFile missing SKILL.md err = %v, want *InvalidSkillFileError", err)
	}
}
