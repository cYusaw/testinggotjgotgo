package project

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/schema"
)

func TestRegistryLifecycleAndResilience(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	base := t.TempDir()

	projA := filepath.Join(base, "proj-a")
	projB := filepath.Join(base, "proj-b")
	projCorrupt := filepath.Join(base, "proj-corrupt")
	projDeleted := filepath.Join(base, "proj-deleted")

	for _, dir := range []string{projA, projB, projCorrupt, projDeleted} {
		mustMkdirAll(t, dir)
	}

	mA := schema.NewManifest()
	mA.Profiles = []string{testProfileCore}
	mA.Enabled = []string{"extra"}
	mustSaveManifest(t, projA, homeDir, mA)

	mB := schema.NewManifest()
	mB.Enabled = []string{"solo"}
	mustSaveManifest(t, projB, homeDir, mB)

	mustWriteFile(t, filepath.Join(projCorrupt, ManifestFilename), "{bad json")

	aliasA := filepath.Join(base, "alias-a")
	mustSymlink(t, projA, aliasA)

	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	for _, p := range []string{projA, aliasA, projB, projCorrupt, projDeleted} {
		if err := RegisterProject(homeDir, p, now); err != nil {
			t.Fatalf("RegisterProject(%s): %v", p, err)
		}
	}

	canonDeleted := mustCanonicalRoot(t, projDeleted)

	if err := os.RemoveAll(projDeleted); err != nil {
		t.Fatalf("remove projDeleted: %v", err)
	}

	canonA := mustCanonicalRoot(t, projA)
	canonB := mustCanonicalRoot(t, projB)

	assertRegistryQueries(t, homeDir, canonA, canonB, canonDeleted)
}

func mustSaveManifest(t *testing.T, projDir, homeDir string, m *schema.Manifest) {
	t.Helper()

	if err := schema.SaveManifest(filepath.Join(projDir, ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest in %s: %v", projDir, err)
	}
}

func mustCanonicalRoot(t *testing.T, dir string) string {
	t.Helper()

	canon, err := CanonicalRoot(dir)
	if err != nil {
		t.Fatalf("CanonicalRoot(%s): %v", dir, err)
	}

	return canon
}

func assertRegistryQueries(t *testing.T, homeDir, canonA, canonB, canonDeleted string) {
	t.Helper()

	all, err := AllProjects(homeDir)
	if err != nil {
		t.Fatalf("AllProjects: %v", err)
	}

	gotRoots := make([]string, 0, len(all))
	for _, p := range all {
		gotRoots = append(gotRoots, p.Root)
	}

	wantRoots := []string{canonA, canonB}
	slices.Sort(wantRoots)

	if !slices.Equal(gotRoots, wantRoots) {
		t.Fatalf("AllProjects roots = %v, want %v", gotRoots, wantRoots)
	}

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{}
	cfg.Profiles[testProfileCore] = []string{"shared-skill"}

	refs, stale, err := ReferencingProjectsWithStale(homeDir, "shared-skill", cfg)
	if err != nil {
		t.Fatalf("ReferencingProjectsWithStale: %v", err)
	}

	if !slices.Equal(refs, []string{canonA}) {
		t.Fatalf("ReferencingProjectsWithStale refs = %v, want [%s]", refs, canonA)
	}

	if !slices.Equal(stale, []string{canonDeleted}) {
		t.Fatalf("ReferencingProjectsWithStale stale = %v, want [%s]", stale, canonDeleted)
	}

	usingCore, err := ProjectsUsingProfile(homeDir, testProfileCore)
	if err != nil {
		t.Fatalf("ProjectsUsingProfile: %v", err)
	}

	if !slices.Equal(usingCore, []string{canonA}) {
		t.Fatalf("ProjectsUsingProfile = %v, want [%s]", usingCore, canonA)
	}
}

func TestRegisterProject_PreservesUnknownNestedFields(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	canon := mustCanonicalRoot(t, projDir)

	seed := `{"schemaVersion":1,"projects":{"` + canon + `":{"lastSynced":"2026-01-01T00:00:00Z","futureField":"keep-me"}}}` + "\n"
	projectsPath := filepath.Join(homeDir, ProjectsFilename)
	mustWriteFile(t, projectsPath, seed)

	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	if err := RegisterProject(homeDir, projDir, now); err != nil {
		t.Fatalf("RegisterProject: %v", err)
	}

	got := mustReadFile(t, projectsPath)
	if !strings.Contains(got, `"futureField": "keep-me"`) {
		t.Fatalf("unknown nested field was lost:\n%s", got)
	}
}

func TestPreflightRegistry_RejectsSymlink(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	extFile := filepath.Join(t.TempDir(), "projects.json")
	mustWriteFile(t, extFile, `{"schemaVersion":1,"projects":{}}`)
	mustSymlink(t, extFile, filepath.Join(homeDir, ProjectsFilename))

	if err := PreflightRegistry(homeDir); !errors.Is(err, schema.ErrCorruptJSON) {
		t.Fatalf("PreflightRegistry(symlink) err = %v, want ErrCorruptJSON", err)
	}
}
