package project

import (
	"errors"
	"fmt"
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

func TestRegisterProjects_BatchUpdates(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projectsPath := filepath.Join(homeDir, ProjectsFilename)
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)

	// Empty slice must be a no-op and avoid writing projects.json.
	if err := RegisterProjects(homeDir, nil, now); err != nil {
		t.Fatalf("RegisterProjects(nil): %v", err)
	}

	if _, err := os.Stat(projectsPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected projects.json to remain absent for empty batch, got err=%v", err)
	}

	projA := t.TempDir()
	projB := t.TempDir()
	projExisting := t.TempDir()
	canonA := mustCanonicalRoot(t, projA)
	canonB := mustCanonicalRoot(t, projB)
	canonExisting := mustCanonicalRoot(t, projExisting)

	seed := `{"schemaVersion":1,"projects":{"` + canonExisting + `":{"lastSynced":"2026-01-01T00:00:00Z"},"` + canonA + `":{"lastSynced":"2026-01-01T00:00:00Z","futureField":"keep"}}}` + "\n"
	mustWriteFile(t, projectsPath, seed)

	if err := RegisterProjects(homeDir, []string{projA, projB}, now); err != nil {
		t.Fatalf("RegisterProjects: %v", err)
	}

	pf, err := schema.LoadProjectsFile(projectsPath)
	if err != nil {
		t.Fatalf("LoadProjectsFile: %v", err)
	}

	wantTS := now.Format(time.RFC3339)
	if pf.Projects[canonA].LastSynced != wantTS {
		t.Fatalf("projA lastSynced = %q, want %q", pf.Projects[canonA].LastSynced, wantTS)
	}

	if pf.Projects[canonB].LastSynced != wantTS {
		t.Fatalf("projB lastSynced = %q, want %q", pf.Projects[canonB].LastSynced, wantTS)
	}

	if pf.Projects[canonExisting].LastSynced != "2026-01-01T00:00:00Z" {
		t.Fatalf("existing project lastSynced unexpectedly changed: %q", pf.Projects[canonExisting].LastSynced)
	}

	raw := mustReadFile(t, projectsPath)
	if !strings.Contains(raw, `"futureField": "keep"`) {
		t.Fatalf("unknown nested field was lost:\n%s", raw)
	}
}

func TestLoadReferenceIndex_MultiSkillParityAndIsolation(t *testing.T) {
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
	mA.Profiles = []string{testProfileCore, "snap-only"}
	mA.ProfileSnapshots = map[string][]string{"snap-only": {"snap-skill"}}
	mA.Enabled = []string{"shared-enabled", "only-a"}
	mA.Disabled = []string{"disabled-in-a"}
	mustSaveManifest(t, projA, homeDir, mA)

	mB := schema.NewManifest()
	mB.Profiles = []string{testProfileCore}
	mB.Enabled = []string{"shared-enabled"}
	mustSaveManifest(t, projB, homeDir, mB)

	mustWriteFile(t, filepath.Join(projCorrupt, ManifestFilename), "{corrupt")

	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for _, p := range []string{projA, projB, projCorrupt, projDeleted} {
		if err := RegisterProject(homeDir, p, now); err != nil {
			t.Fatalf("RegisterProject(%s): %v", p, err)
		}
	}

	canonA := mustCanonicalRoot(t, projA)
	canonB := mustCanonicalRoot(t, projB)
	canonDeleted := mustCanonicalRoot(t, projDeleted)

	if err := os.RemoveAll(projDeleted); err != nil {
		t.Fatalf("remove projDeleted: %v", err)
	}

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		testProfileCore: {"profile-skill", "disabled-in-a"},
	}

	idx, err := LoadReferenceIndex(homeDir, cfg)
	if err != nil {
		t.Fatalf("LoadReferenceIndex: %v", err)
	}

	// Verify exact parity with single-skill helpers across all skills.
	skills := []string{"profile-skill", "disabled-in-a", "snap-skill", "shared-enabled", "only-a", "unreferenced"}
	for _, skill := range skills {
		gotRefs := idx.ReferencingProjects(skill)
		wantRefs, wantStale, refErr := ReferencingProjectsWithStale(homeDir, skill, cfg)
		if refErr != nil {
			t.Fatalf("ReferencingProjectsWithStale(%s): %v", skill, refErr)
		}

		if gotRefs == nil {
			t.Fatalf("ReferencingProjects(%s) returned nil, want non-nil slice", skill)
		}

		if !slices.Equal(gotRefs, wantRefs) {
			t.Fatalf("ReferencingProjects(%s) = %v, want %v", skill, gotRefs, wantRefs)
		}

		if !slices.Equal(idx.StaleProjects(), wantStale) {
			t.Fatalf("StaleProjects() = %v, want %v", idx.StaleProjects(), wantStale)
		}
	}

	wantBoth := []string{canonA, canonB}
	slices.Sort(wantBoth)

	if !slices.Equal(idx.ReferencingProjects("shared-enabled"), wantBoth) {
		t.Fatalf("shared-enabled = %v, want %v", idx.ReferencingProjects("shared-enabled"), wantBoth)
	}

	if !slices.Equal(idx.ReferencingProjects("disabled-in-a"), []string{canonB}) {
		t.Fatalf("disabled-in-a = %v, want [%s]", idx.ReferencingProjects("disabled-in-a"), canonB)
	}

	if !slices.Equal(idx.StaleProjects(), []string{canonDeleted}) {
		t.Fatalf("StaleProjects() = %v, want [%s]", idx.StaleProjects(), canonDeleted)
	}

	// Returned slices must be defensive copies.
	mutRefs := idx.ReferencingProjects("shared-enabled")
	mutRefs[0] = "mutated"

	if !slices.Equal(idx.ReferencingProjects("shared-enabled"), wantBoth) {
		t.Fatalf("mutating returned ReferencingProjects slice affected index")
	}

	mutStale := idx.StaleProjects()
	mutStale[0] = "mutated"

	if !slices.Equal(idx.StaleProjects(), []string{canonDeleted}) {
		t.Fatalf("mutating returned StaleProjects slice affected index")
	}

	// Nil receiver returns non-nil empty slices.
	var nilIdx *ReferenceIndex
	if refs := nilIdx.ReferencingProjects("any"); refs == nil || len(refs) != 0 {
		t.Fatalf("nil ReferenceIndex.ReferencingProjects = %#v, want []string{}", refs)
	}

	if stale := nilIdx.StaleProjects(); stale == nil || len(stale) != 0 {
		t.Fatalf("nil ReferenceIndex.StaleProjects = %#v, want []string{}", stale)
	}

	// Corrupt projects.json returns the same error as ReferencingProjectsWithStale.
	mustWriteFile(t, filepath.Join(homeDir, ProjectsFilename), "{corrupt")

	if _, loadErr := LoadReferenceIndex(homeDir, cfg); !errors.Is(loadErr, schema.ErrCorruptJSON) {
		t.Fatalf("LoadReferenceIndex(corrupt) err = %v, want ErrCorruptJSON", loadErr)
	}
}

func BenchmarkReferenceIndexVsRepeatedScan(b *testing.B) {
	const projectCount = 20

	skillCounts := []int{1, 10, 50}

	homeDir := b.TempDir()
	base := b.TempDir()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	allSkills := make([]string, 50)
	for i := range allSkills {
		allSkills[i] = fmt.Sprintf("bench-skill-%02d", i)
	}

	for p := range projectCount {
		projDir := filepath.Join(base, fmt.Sprintf("proj-%02d", p))
		if err := os.MkdirAll(projDir, 0o750); err != nil {
			b.Fatalf("mkdir %s: %v", projDir, err)
		}

		m := schema.NewManifest()
		m.Enabled = []string{allSkills[p%len(allSkills)], allSkills[(p+1)%len(allSkills)]}

		if err := schema.SaveManifest(filepath.Join(projDir, ManifestFilename), homeDir, m); err != nil {
			b.Fatalf("SaveManifest: %v", err)
		}

		if err := RegisterProject(homeDir, projDir, now); err != nil {
			b.Fatalf("RegisterProject: %v", err)
		}
	}

	cfg := schema.NewConfig()

	for _, n := range skillCounts {
		skills := allSkills[:n]

		b.Run(fmt.Sprintf("RepeatedScan/N=%d_P=%d", n, projectCount), func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				for _, s := range skills {
					if _, _, err := ReferencingProjectsWithStale(homeDir, s, cfg); err != nil {
						b.Fatalf("ReferencingProjectsWithStale: %v", err)
					}
				}
			}
		})

		b.Run(fmt.Sprintf("ReferenceIndex/N=%d_P=%d", n, projectCount), func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				idx, err := LoadReferenceIndex(homeDir, cfg)
				if err != nil {
					b.Fatalf("LoadReferenceIndex: %v", err)
				}

				for _, s := range skills {
					_ = idx.ReferencingProjects(s)
				}

				_ = idx.StaleProjects()
			}
		})
	}
}
