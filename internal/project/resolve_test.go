package project

import (
	"slices"
	"testing"

	"github.com/not-lucky/ars/internal/schema"
)

func TestResolveActiveAndDrift(t *testing.T) {
	t.Parallel()

	t.Run("active formula with local profile, snapshot fallback, and disabled override", func(t *testing.T) {
		t.Parallel()

		cfg := schema.NewConfig()
		cfg.Profiles = map[string][]string{}
		cfg.Profiles[testProfileCore] = []string{testSkillPRReview, "git-workflow", "new-skill"}

		m := schema.NewManifest()
		m.Profiles = []string{testProfileCore, "remote-only", "ghost"}
		m.ProfileSnapshots[testProfileCore] = []string{testSkillPRReview, "old-skill"}
		m.ProfileSnapshots["remote-only"] = []string{"doc-gen"}
		m.Enabled = []string{"sql-tuning"}
		m.Disabled = []string{"git-workflow", "sql-tuning"}

		res := ResolveActive(m, cfg)

		wantActive := []string{"doc-gen", "new-skill", testSkillPRReview}
		if !slices.Equal(res.Active, wantActive) {
			t.Fatalf("Active = %v, want %v", res.Active, wantActive)
		}

		if !slices.Equal(res.MissingProfiles, []string{"ghost"}) {
			t.Fatalf("MissingProfiles = %v, want [ghost]", res.MissingProfiles)
		}

		if len(res.Drifts) != 1 || res.Drifts[0].Profile != testProfileCore {
			t.Fatalf("Drifts = %+v, want 1 drift for %s", res.Drifts, testProfileCore)
		}

		if !slices.Equal(res.Drifts[0].Added, []string{"git-workflow", "new-skill"}) {
			t.Fatalf("drift.Added = %v, want [git-workflow new-skill]", res.Drifts[0].Added)
		}

		if !slices.Equal(res.Drifts[0].Removed, []string{"old-skill"}) {
			t.Fatalf("drift.Removed = %v, want [old-skill]", res.Drifts[0].Removed)
		}
	})

	t.Run("no drift when local matches snapshot regardless of order", func(t *testing.T) {
		t.Parallel()

		cfg := schema.NewConfig()
		cfg.Profiles = map[string][]string{}
		cfg.Profiles[testProfileCore] = []string{"b", "a"}

		m := schema.NewManifest()
		m.Profiles = []string{testProfileCore}
		m.ProfileSnapshots[testProfileCore] = []string{"a", "b"}

		res := ResolveActive(m, cfg)
		if len(res.Drifts) != 0 {
			t.Fatalf("Drifts = %+v, want empty", res.Drifts)
		}
	})
}

func TestSyncManifestSources(t *testing.T) {
	t.Parallel()

	m := schema.NewManifest()
	m.Sources["stale-skill"] = schema.SourceEntry{Source: "https://github.com/acme/old.git"}
	m.Sources["uninstalled-remote"] = schema.SourceEntry{
		Source:  testRepoURL,
		Subpath: "uninstalled-remote",
	}
	m.Sources["local-skill"] = schema.SourceEntry{Source: "https://github.com/acme/stale.git"}

	lockFile := schema.NewLockFile()
	lockFile.Skills["pinned-git"] = schema.LockEntry{
		Kind:    schema.KindGit,
		Source:  testRepoURL,
		Subpath: "pinned-git",
		Ref:     "v1.2.3",
		Pinned:  true,
	}
	lockFile.Skills["unpinned-git"] = schema.LockEntry{
		Kind:    schema.KindGit,
		Source:  testRepoURL,
		Subpath: "unpinned-git",
		Ref:     "main",
		Pinned:  false,
	}
	lockFile.Skills["local-skill"] = schema.LockEntry{Kind: schema.KindLocal}

	active := []string{"local-skill", "pinned-git", "uninstalled-remote", "unpinned-git"}
	if err := SyncManifestSources(m, active, lockFile); err != nil {
		t.Fatalf("SyncManifestSources: %v", err)
	}

	if _, ok := m.Sources["stale-skill"]; ok {
		t.Fatalf("stale-skill should have been pruned from sources")
	}

	if _, ok := m.Sources["local-skill"]; ok {
		t.Fatalf("local-skill should not be recorded in sources")
	}

	if got := m.Sources["pinned-git"]; got.Ref != "v1.2.3" || got.Subpath != "pinned-git" {
		t.Fatalf("pinned-git source = %+v, want ref=v1.2.3 subpath=pinned-git", got)
	}

	if got := m.Sources["unpinned-git"]; got.Ref != "" {
		t.Fatalf("unpinned-git ref = %q, want empty", got.Ref)
	}

	if got, ok := m.Sources["uninstalled-remote"]; !ok || got.Subpath != "uninstalled-remote" {
		t.Fatalf("uninstalled-remote source should be preserved, got %+v (ok=%v)", got, ok)
	}
}

func TestResolveIgnoreMode(t *testing.T) {
	t.Parallel()

	cfg := schema.NewConfig()
	m := schema.NewManifest()

	mode, src := ResolveIgnoreMode(m, cfg)
	if mode != schema.IgnoreModeExclude || src != schema.SourceDefault {
		t.Fatalf("default = (%q, %q), want (exclude, default)", mode, src)
	}

	cfg.IgnoreMode = new(schema.IgnoreModeNone)

	mode, src = ResolveIgnoreMode(m, cfg)
	if mode != schema.IgnoreModeNone || src != schema.SourceConfig {
		t.Fatalf("config = (%q, %q), want (none, config)", mode, src)
	}

	m.IgnoreMode = new(schema.IgnoreModeGitignore)

	mode, src = ResolveIgnoreMode(m, cfg)
	if mode != schema.IgnoreModeGitignore || src != schema.SourceProject {
		t.Fatalf("project = (%q, %q), want (gitignore, project)", mode, src)
	}
}

func TestUpdateProfileSnapshots_UpdatesAndPrunes(t *testing.T) {
	t.Parallel()

	cfg := schema.NewConfig()
	cfg.Profiles = map[string][]string{
		"base":   {"beta", "alpha", "alpha"},
		"unused": {"gamma"},
	}

	m := schema.NewManifest()
	m.Profiles = []string{"base"}
	m.ProfileSnapshots["stale-profile"] = []string{"old"}

	UpdateProfileSnapshots(m, cfg)

	if !slices.Equal(m.ProfileSnapshots["base"], []string{"alpha", "beta"}) {
		t.Fatalf("ProfileSnapshots[base] = %v, want [alpha beta]", m.ProfileSnapshots["base"])
	}

	if _, exists := m.ProfileSnapshots["stale-profile"]; exists {
		t.Fatalf("expected unattached stale-profile snapshot to be pruned")
	}
}
