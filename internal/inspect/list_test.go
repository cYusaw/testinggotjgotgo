package inspect_test

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/inspect"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testTargetDir   = ".agents/skills"
	testProfileCore = "core"
	testProfileWeb  = "web"
	testRepoURL     = "https://github.com/org/repo.git"
	testTS1         = "2026-01-01T00:00:00Z"
	testTS2         = "2026-01-02T00:00:00Z"
	testTS3         = "2026-01-03T00:00:00Z"
	testTS4         = "2026-01-04T00:00:00Z"
	testSkillAlpha  = "alpha"
	testAlphaGit    = "alpha-git"
	testBetaLocal   = "beta-local"
	testGammaMuted  = "gamma-muted"
	testDeltaUnused = "delta-unused"
	testRemoteSkill = "remote-skill"
	testStateOn     = "enabled"
)

func writeTestSkill(t *testing.T, homeDir, name, description, body string) string {
	t.Helper()

	dir := filepath.Join(homeDir, project.StoreDirName, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}

	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	return dir
}

func saveTestLock(t *testing.T, homeDir string, lf *schema.LockFile) {
	t.Helper()

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}
}

func saveTestConfig(t *testing.T, homeDir string, cfg *schema.Config) {
	t.Helper()

	if err := schema.SaveConfig(filepath.Join(homeDir, "config.json"), cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
}

func saveTestManifest(t *testing.T, homeDir, projectRoot string, m *schema.Manifest) {
	t.Helper()

	if err := schema.SaveManifest(filepath.Join(projectRoot, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}
}

func saveTestProjects(t *testing.T, homeDir string, pf *schema.ProjectsFile) {
	t.Helper()

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}
}

func setupListFixture(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projRoot := t.TempDir()
	deletedProj := filepath.Join(t.TempDir(), "gone-project")

	gitDir := writeTestSkill(t, homeDir, testAlphaGit, "Go linting helper", "body")
	writeTestSkill(t, homeDir, testBetaLocal, "React component guide", "body")
	writeTestSkill(t, homeDir, testGammaMuted, "Database migration checklist", "body")
	writeTestSkill(t, homeDir, testDeltaUnused, "Standalone unused tool", "body")

	gitHash, err := fsx.HashSkillDir(gitDir)
	if err != nil {
		t.Fatalf("HashSkillDir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(gitDir, "SKILL.md"), []byte("---\nname: alpha-git\ndescription: Go linting helper\n---\n\nedited\n"), 0o600); err != nil {
		t.Fatalf("edit git skill: %v", err)
	}

	if err := os.WriteFile(filepath.Join(homeDir, project.StoreDirName, testBetaLocal, ".DS_Store"), []byte("noise"), 0o600); err != nil {
		t.Fatalf("write .DS_Store: %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills[testAlphaGit] = schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      testRepoURL,
		Ref:         "v1.2.0",
		Pinned:      true,
		Commit:      "9f2c1ab0123456789abcdef0123456789abcdef0",
		ContentHash: gitHash,
		InstalledAt: testTS1,
		UpdatedAt:   "2026-02-01T00:00:00Z",
	}
	lf.Skills[testBetaLocal] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS2}
	lf.Skills[testGammaMuted] = schema.LockEntry{Kind: schema.KindAuthored, InstalledAt: testTS3, UpdatedAt: "2026-03-01T00:00:00Z"}
	lf.Skills[testDeltaUnused] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS4}
	saveTestLock(t, homeDir, lf)

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {testAlphaGit, testGammaMuted},
		testProfileWeb:  {testBetaLocal},
	}
	saveTestConfig(t, homeDir, cfg)

	m := schema.NewManifest()
	m.Targets = []string{testTargetDir}
	m.Profiles = []string{testProfileCore}
	m.Enabled = []string{testBetaLocal}
	m.Disabled = []string{testGammaMuted}
	saveTestManifest(t, homeDir, projRoot, m)

	pf := schema.NewProjectsFile()
	pf.Projects[projRoot] = schema.ProjectEntry{LastSynced: "2026-03-01T00:00:00Z"}
	pf.Projects[deletedProj] = schema.ProjectEntry{LastSynced: "2026-03-01T00:00:00Z"}
	saveTestProjects(t, homeDir, pf)

	return homeDir, projRoot
}

func TestListEmptyStore(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	res, err := inspect.List(inspect.ListOptions{HomeDir: homeDir})
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	if !res.StoreEmpty || len(res.Skills) != 0 {
		t.Fatalf("StoreEmpty=%v len=%d, want true/0", res.StoreEmpty, len(res.Skills))
	}
}

func TestListStateAndProvenance(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupListFixture(t)

	// Outside project: state must serialize as JSON null.
	outside, err := inspect.List(inspect.ListOptions{HomeDir: homeDir})
	if err != nil {
		t.Fatalf("List outside: %v", err)
	}

	rawJSON, err := json.Marshal(outside)
	if err != nil {
		t.Fatalf("marshal outside: %v", err)
	}

	var decoded struct {
		Skills []map[string]any `json:"skills"`
	}
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal outside: %v", err)
	}

	if decoded.Skills[0]["state"] != nil {
		t.Fatalf("outside state = %#v, want nil", decoded.Skills[0]["state"])
	}

	inside, err := inspect.List(inspect.ListOptions{HomeDir: homeDir, ProjectRoot: projRoot})
	if err != nil {
		t.Fatalf("List inside: %v", err)
	}

	byName := make(map[string]inspect.ListSkill, len(inside.Skills))
	for _, s := range inside.Skills {
		byName[s.Name] = s
	}

	assertListSkillState(t, byName[testAlphaGit], testStateOn, "profile:core")
	assertListSkillState(t, byName[testBetaLocal], testStateOn, testStateOn)
	assertListSkillState(t, byName[testGammaMuted], "muted", "muted")
	assertListSkillState(t, byName[testDeltaUnused], "-", "")

	if byName[testAlphaGit].Version != "v1.2.0 (9f2c1ab)*" || !byName[testAlphaGit].LocallyEdited {
		t.Fatalf("alpha-git version/edited = %q/%v", byName[testAlphaGit].Version, byName[testAlphaGit].LocallyEdited)
	}
}

func assertListSkillState(t *testing.T, s inspect.ListSkill, wantState, wantProv string) {
	t.Helper()

	if s.State == nil || *s.State != wantState || s.Provenance != wantProv {
		t.Fatalf("%s state/prov = %v/%q, want %q/%q", s.Name, s.State, s.Provenance, wantState, wantProv)
	}
}

func TestListFilters(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupListFixture(t)

	tests := []struct {
		name string
		opts inspect.ListOptions
		want []string
	}{
		{
			name: "enabled",
			opts: inspect.ListOptions{HomeDir: homeDir, ProjectRoot: projRoot, Enabled: true},
			want: []string{testAlphaGit, testBetaLocal},
		},
		{
			name: "disabled",
			opts: inspect.ListOptions{HomeDir: homeDir, ProjectRoot: projRoot, Disabled: true},
			want: []string{testDeltaUnused, testGammaMuted},
		},
		{
			name: "muted",
			opts: inspect.ListOptions{HomeDir: homeDir, ProjectRoot: projRoot, Muted: true},
			want: []string{testGammaMuted},
		},
		{
			name: "edited",
			opts: inspect.ListOptions{HomeDir: homeDir, Edited: true},
			want: []string{testAlphaGit},
		},
		{
			name: "unused",
			opts: inspect.ListOptions{HomeDir: homeDir, Unused: true},
			want: []string{testDeltaUnused},
		},
		{
			name: "kind-local",
			opts: inspect.ListOptions{HomeDir: homeDir, Kind: "local"},
			want: []string{testBetaLocal, testDeltaUnused},
		},
		{
			name: "profile-union",
			opts: inspect.ListOptions{HomeDir: homeDir, Profiles: []string{testProfileCore, testProfileWeb}},
			want: []string{testAlphaGit, testBetaLocal, testGammaMuted},
		},
		{
			name: "query-description-case-insensitive",
			opts: inspect.ListOptions{HomeDir: homeDir, Query: "REACT"},
			want: []string{testBetaLocal},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := inspect.List(tt.opts)
			if err != nil {
				t.Fatalf("List(%s): %v", tt.name, err)
			}

			names := make([]string, 0, len(got.Skills))
			for _, s := range got.Skills {
				names = append(names, s.Name)
			}

			if !slices.Equal(names, tt.want) {
				t.Fatalf("got %v, want %v", names, tt.want)
			}
		})
	}
}

func TestListSortAndReverseTieBreaker(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	writeTestSkill(t, homeDir, "a-tie", "same len", "body")
	writeTestSkill(t, homeDir, "b-tie", "same len", "body")
	writeTestSkill(t, homeDir, "c-heavy", "this description is much longer so it costs more metadata tokens", "body")

	lf := schema.NewLockFile()
	lf.Skills["a-tie"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS1}
	lf.Skills["b-tie"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS1}
	lf.Skills["c-heavy"] = schema.LockEntry{Kind: schema.KindLocal, InstalledAt: testTS2, UpdatedAt: "2026-04-01T00:00:00Z"}
	saveTestLock(t, homeDir, lf)

	assertListOrder(t, inspect.ListOptions{HomeDir: homeDir, SortBy: inspect.SortByTokens}, []string{"c-heavy", "a-tie", "b-tie"})
	assertListOrder(t, inspect.ListOptions{HomeDir: homeDir, SortBy: inspect.SortByTokens, Reverse: true}, []string{"a-tie", "b-tie", "c-heavy"})
	assertListOrder(t, inspect.ListOptions{HomeDir: homeDir, SortBy: inspect.SortByUpdated}, []string{"c-heavy", "a-tie", "b-tie"})
}

func assertListOrder(t *testing.T, opts inspect.ListOptions, want []string) {
	t.Helper()

	res, err := inspect.List(opts)
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	got := make([]string, 0, len(res.Skills))
	for _, s := range res.Skills {
		got = append(got, s.Name)
	}

	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestListValidationErrorsAndCorruptEmptyStore(t *testing.T) {
	t.Parallel()

	homeDir, projRoot := setupListFixture(t)

	for _, opts := range []inspect.ListOptions{
		{HomeDir: homeDir, ProjectRoot: projRoot, Enabled: true, Disabled: true},
		{HomeDir: homeDir, ProjectRoot: projRoot, Enabled: true, Muted: true},
		{HomeDir: homeDir, Enabled: true},
		{HomeDir: homeDir, Kind: "invalid"},
		{HomeDir: homeDir, SortBy: "invalid"},
	} {
		_, err := inspect.List(opts)
		if _, ok := errors.AsType[*inspect.InvalidFilterError](err); !ok {
			t.Fatalf("List(%+v) err = %v, want *InvalidFilterError", opts, err)
		}
	}

	_, err := inspect.List(inspect.ListOptions{HomeDir: homeDir, Profiles: []string{"cor"}})

	profErr, ok := errors.AsType[*project.UnknownProfileError](err)
	if !ok || !slices.Contains(profErr.Suggestions, testProfileCore) {
		t.Fatalf("unknown profile err = %v, want suggestion %q", err, testProfileCore)
	}

	// Empty store inside a project with corrupt ars.json must fail rather than returning empty.
	emptyHome := t.TempDir()
	corruptProj := t.TempDir()

	if err := os.WriteFile(filepath.Join(corruptProj, project.ManifestFilename), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt manifest: %v", err)
	}

	if _, err := inspect.List(inspect.ListOptions{HomeDir: emptyHome, ProjectRoot: corruptProj}); err == nil {
		t.Fatalf("expected error on corrupt ars.json with empty store, got nil")
	}
}
