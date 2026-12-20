// Tests for ars.json manifest persistence, dual-format source parsing,
// URL/SCP/ref security hardening, and project-prefixed migration backups.

package schema

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testRepoURL = "https://github.com/acme/repo.git"

func TestManifestDualFormatSourcesAndPreservation(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	manifestPath := filepath.Join(projDir, "ars.json")

	raw := `{
  "schemaVersion": 1,
  "futureTop": "keep",
  "targets": [".cursor/skills", ".agents/skills", ".agents/skills"],
  "profiles": ["z", "a"],
  "enabled": ["b", "a"],
  "disabled": [],
  "sources": {
    "shorthand-sub": "acme/skills/pr-review@v1.2.0",
    "shorthand-root": "acme/repo",
    "object-form": {
      "source": "https://github.com/acme/other.git",
      "subpath": "sub/dir",
      "ref": "main",
      "futureSourceField": "preserved"
    }
  },
  "profileSnapshots": {
    "a": ["s2", "s1", "s1"],
    "empty": []
  }
}
`

	mustWriteFile(t, manifestPath, raw, 0o640)

	m, err := LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	if !slices.Equal(m.Targets, []string{DefaultTarget, testTargetCursor}) {
		t.Fatalf("Targets = %v", m.Targets)
	}

	sub := m.Sources["shorthand-sub"]
	if sub.Source != "https://github.com/acme/skills.git" || sub.Subpath != "pr-review" || sub.Ref != "v1.2.0" {
		t.Fatalf("unexpected shorthand-sub: %+v", sub)
	}

	root := m.Sources["shorthand-root"]
	if root.Source != testRepoURL || root.Subpath != "" || root.Ref != "" {
		t.Fatalf("unexpected shorthand-root: %+v", root)
	}

	if err := SaveManifest(manifestPath, homeDir, m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	text := mustReadFile(t, manifestPath)
	assertContainsNone(t, text, "null")
	assertContainsAll(
		t,
		text,
		`"futureTop": "keep"`,
		`"futureSourceField": "preserved"`,
		`"source": "https://github.com/acme/skills.git"`,
		`"subpath": "pr-review"`,
		`"ref": "v1.2.0"`,
		`"disabled": []`,
		`"empty": []`,
	)
	assertFileMode(t, manifestPath, 0o640)
}

func TestManifestSourcesRejectsDisallowedTransports(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		entry SourceEntry
	}{
		{name: "http", entry: SourceEntry{Source: "http://example.com/a/b.git"}},
		{name: "file", entry: SourceEntry{Source: "file:///tmp/repo"}},
		{name: "ext", entry: SourceEntry{Source: "ext::sh -c id"}},
		{name: "local abs", entry: SourceEntry{Source: "/tmp/repo"}},
		{name: "local rel", entry: SourceEntry{Source: "./repo"}},
		{name: "leading dash source", entry: SourceEntry{Source: "-uhttps://github.com/a/b.git"}},
		{name: "leading dash ref", entry: SourceEntry{Source: "https://github.com/a/b.git", Ref: "--upload-pack=x"}},
		{name: "traversal subpath", entry: SourceEntry{Source: "https://github.com/a/b.git", Subpath: "../escape"}},
		{name: "bad ssh host", entry: SourceEntry{Source: "git@-badhost:a/b.git"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := NormalizeSourceEntry(tc.entry); !errors.Is(err, ErrInvalidSource) {
				t.Fatalf("NormalizeSourceEntry(%+v) err = %v, want ErrInvalidSource", tc.entry, err)
			}
		})
	}
}

func TestManifestSecurityAndEdgeCases(t *testing.T) {
	t.Parallel()

	badSources := []struct {
		name  string
		entry SourceEntry
	}{
		{name: "ssh leading dash user", entry: SourceEntry{Source: "ssh://-oProxyCommand=id@github.com/acme/repo.git"}},
		{name: "scp path in host", entry: SourceEntry{Source: "git@../../tmp/evil:repo"}},
		{name: "scp traversal repoPath", entry: SourceEntry{Source: "git@github.com:../escape"}},
		{name: "schemeless host", entry: SourceEntry{Source: "github.com/acme/skills"}},
		{name: "conflicting subpath", entry: SourceEntry{Source: "acme/skills/sub-a", Subpath: "sub-b"}},
		{name: "conflicting ref", entry: SourceEntry{Source: "acme/skills@v1", Ref: "v2"}},
	}

	for _, tc := range badSources {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := NormalizeSourceEntry(tc.entry); !errors.Is(err, ErrInvalidSource) {
				t.Fatalf("NormalizeSourceEntry(%+v) err = %v, want ErrInvalidSource", tc.entry, err)
			}
		})
	}

	// Trailing slash on shorthand repo normalizes cleanly.
	parsed, err := ParseSourceShorthand("acme/skills/")
	if err != nil || parsed.Source != "https://github.com/acme/skills.git" || parsed.Subpath != "" {
		t.Fatalf("ParseSourceShorthand(acme/skills/) = (%+v, %v)", parsed, err)
	}

	// LoadManifest rejects traversal in targets.
	badManifest := filepath.Join(t.TempDir(), "ars.json")
	mustWriteFile(t, badManifest, `{"schemaVersion": 1, "targets": ["../../.ssh"]}`+"\n", 0o600)

	if _, err := LoadManifest(badManifest); !errors.Is(err, ErrCorruptJSON) {
		t.Fatalf("LoadManifest traversal target err = %v, want ErrCorruptJSON", err)
	}
}

func TestSaveManifestNewFileDefaultModeAndMigration(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()
	manifestPath := filepath.Join(projDir, "ars.json")

	if err := SaveManifest(manifestPath, homeDir, NewManifest()); err != nil {
		t.Fatalf("SaveManifest new file: %v", err)
	}

	info, err := os.Stat(manifestPath)
	if err != nil {
		t.Fatalf("stat new ars.json: %v", err)
	}

	// New file should be readable by owner (0644 masked by process umask; never 0600-only unless umask 0077).
	if info.Mode().Perm()&0o600 != 0o600 {
		t.Fatalf("new ars.json mode = %o, expected owner rw bits", info.Mode().Perm())
	}

	// v0 -> v1 migration backup with project-root hash prefix.
	mustWriteFile(t, manifestPath, `{"schemaVersion": 0, "targets": [".agents/skills"]}`+"\n", 0o644)

	m, err := LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("LoadManifest v0: %v", err)
	}

	if err := SaveManifest(manifestPath, homeDir, m); err != nil {
		t.Fatalf("SaveManifest v0->v1: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(homeDir, "backups", "migrations"))
	if err != nil || len(entries) != 1 || !strings.Contains(entries[0].Name(), "-ars-v0-") {
		t.Fatalf("unexpected manifest migration backups: %v (err=%v)", entries, err)
	}
}

func TestManifestHardenedURLAndIdentifierValidation(t *testing.T) {
	t.Parallel()

	badSources := []struct {
		name  string
		entry SourceEntry
	}{
		{name: "https embedded creds", entry: SourceEntry{Source: "https://" + "u:p@github.com/acme/repo.git"}},
		{name: "ssh embedded password", entry: SourceEntry{Source: "ssh://" + "git:p@github.com/acme/repo.git"}},
		{name: "https empty port", entry: SourceEntry{Source: "https://github.com:/acme/repo.git"}},
		{name: "https invalid port", entry: SourceEntry{Source: "https://github.com:99999/acme/repo.git"}},
		{name: "https query", entry: SourceEntry{Source: "https://github.com/acme/repo.git?foo=bar"}},
		{name: "https fragment", entry: SourceEntry{Source: "https://github.com/acme/repo.git#frag"}},
		{name: "https trailing question", entry: SourceEntry{Source: "https://github.com/acme/repo.git?"}},
		{name: "https trailing hash", entry: SourceEntry{Source: "https://github.com/acme/repo.git#"}},
		{name: "https encoded CRLF", entry: SourceEntry{Source: "https://github.com/acme/repo%0d%0a.git"}},
		{name: "https traversal", entry: SourceEntry{Source: "https://github.com/acme/../secret.git"}},
		{name: "https slash only", entry: SourceEntry{Source: "https://github.com///"}},
		{name: "scp bracketed ipv6", entry: SourceEntry{Source: "git@[::1]:acme/repo.git"}},
		{name: "scp leading dash path", entry: SourceEntry{Source: "git@github.com:-repo.git"}},
		{name: "scp ext path", entry: SourceEntry{Source: "git@github.com:ext::evil"}},
		{name: "shorthand dotgit repo", entry: SourceEntry{Source: "acme/.git.git"}},
		{name: "ref double dot", entry: SourceEntry{Source: testRepoURL, Ref: "a..b"}},
		{name: "ref reflog", entry: SourceEntry{Source: testRepoURL, Ref: "HEAD@{1}"}},
		{name: "ref tilde", entry: SourceEntry{Source: testRepoURL, Ref: "main~1"}},
		{name: "encoded slash", entry: SourceEntry{Source: "https://github.com/acme/repo%2fevil.git"}},
		{name: "encoded backslash", entry: SourceEntry{Source: "https://github.com/acme/repo%5cevil.git"}},
		{name: "skills.sh https", entry: SourceEntry{Source: "https://skills.sh/acme/repo"}},
		{name: "skills.sh scp", entry: SourceEntry{Source: "git@skills.sh:acme/repo.git"}},
		{name: "www.skills.sh https", entry: SourceEntry{Source: "https://www.skills.sh/acme/repo"}},
		{name: "skills.sh ssh", entry: SourceEntry{Source: "ssh://git@skills.sh/acme/repo.git"}},
		{name: "www.skills.sh ssh", entry: SourceEntry{Source: "ssh://git@www.skills.sh/acme/repo.git"}},
		{name: "www.skills.sh scp", entry: SourceEntry{Source: "git@www.skills.sh:acme/repo.git"}},
		{name: "skills.sh trailing dot https", entry: SourceEntry{Source: "https://skills.sh./acme/repo"}},
		{name: "www.skills.sh trailing dot https", entry: SourceEntry{Source: "https://www.skills.sh./acme/repo"}},
		{name: "skills.sh trailing dot ssh", entry: SourceEntry{Source: "ssh://git@skills.sh./acme/repo.git"}},
		{name: "skills.sh trailing dot scp", entry: SourceEntry{Source: "git@skills.sh.:acme/repo.git"}},
		{name: "scp double colon", entry: SourceEntry{Source: "git@github.com:foo::bar.git"}},
		{name: "scp query", entry: SourceEntry{Source: "git@github.com:acme/repo.git?x=1"}},
		{name: "uppercase .GIT", entry: SourceEntry{Source: "acme/.GIT.GIT"}},
	}

	for _, tc := range badSources {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := NormalizeSourceEntry(tc.entry); !errors.Is(err, ErrInvalidSource) {
				t.Fatalf("NormalizeSourceEntry(%+v) err = %v, want ErrInvalidSource", tc.entry, err)
			}
		})
	}

	// Shorthand with multiple trailing slashes and ref containing '@'.
	parsed, err := ParseSourceShorthand("acme/skills//")
	if err != nil || parsed.Source != "https://github.com/acme/skills.git" || parsed.Subpath != "" {
		t.Fatalf("ParseSourceShorthand(acme/skills//) = (%+v, %v)", parsed, err)
	}

	withAtRef, err := ParseSourceShorthand("acme/skills/sub@feat/a@b")
	if err != nil || withAtRef.Subpath != "sub" || withAtRef.Ref != "feat/a@b" {
		t.Fatalf("ParseSourceShorthand(ref with @) = (%+v, %v)", withAtRef, err)
	}

	// LoadManifest rejects invalid ignoreMode, invalid identifiers, and null elements.
	badManifests := []struct {
		name string
		raw  string
	}{
		{name: "bad ignoreMode", raw: `{"schemaVersion": 1, "ignoreMode": "bogus"}`},
		{name: "bad profile name", raw: `{"schemaVersion": 1, "profiles": ["Bad_Profile"]}`},
		{name: "bad enabled skill", raw: `{"schemaVersion": 1, "enabled": ["Bad_Skill"]}`},
		{name: "null in targets", raw: `{"schemaVersion": 1, "targets": [null]}`},
		{name: "bad source key", raw: `{"schemaVersion": 1, "sources": {"Bad_Skill": "acme/repo"}}`},
		{name: "null snapshot", raw: `{"schemaVersion": 1, "profileSnapshots": {"go-dev": null}}`},
	}

	for _, tc := range badManifests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mp := filepath.Join(t.TempDir(), "ars.json")
			mustWriteFile(t, mp, tc.raw+"\n", 0o600)

			if _, err := LoadManifest(mp); !errors.Is(err, ErrCorruptJSON) {
				t.Fatalf("LoadManifest(%s) err = %v, want ErrCorruptJSON", tc.name, err)
			}
		})
	}

	// SaveManifest rejects invalid targets and ignoreMode before touching disk.
	m := NewManifest()
	m.Targets = []string{"../escape"}

	if err := SaveManifest(filepath.Join(t.TempDir(), "ars.json"), t.TempDir(), m); err == nil {
		t.Fatal("expected SaveManifest with traversal target to fail")
	}

	m2 := NewManifest()
	m2.IgnoreMode = new("bogus")

	if err := SaveManifest(filepath.Join(t.TempDir(), "ars.json"), t.TempDir(), m2); err == nil {
		t.Fatal("expected SaveManifest with invalid ignoreMode to fail")
	}
}

func TestSaveManifestRejectsInvalidIdentifiers(t *testing.T) {
	t.Parallel()

	badManifests := []struct {
		name string
		m    *Manifest
	}{
		{
			name: "invalid profile",
			m:    &Manifest{SchemaVersion: CurrentSchemaVersion, Targets: []string{DefaultTarget}, Profiles: []string{"INVALID"}},
		},
		{
			name: "invalid enabled skill",
			m:    &Manifest{SchemaVersion: CurrentSchemaVersion, Targets: []string{DefaultTarget}, Enabled: []string{"../bad-skill"}},
		},
		{
			name: "invalid disabled skill",
			m:    &Manifest{SchemaVersion: CurrentSchemaVersion, Targets: []string{DefaultTarget}, Disabled: []string{"BAD"}},
		},
		{
			name: "invalid sources key",
			m: &Manifest{
				SchemaVersion: CurrentSchemaVersion,
				Targets:       []string{DefaultTarget},
				Sources:       map[string]SourceEntry{"BAD_KEY": {Source: "https://github.com/acme/repo.git"}},
			},
		},
		{
			name: "invalid profileSnapshots skill",
			m: &Manifest{
				SchemaVersion:    CurrentSchemaVersion,
				Targets:          []string{DefaultTarget},
				ProfileSnapshots: map[string][]string{"core": {"../evil"}},
			},
		},
	}

	for _, tc := range badManifests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if err := SaveManifest(filepath.Join(dir, "ars.json"), dir, tc.m); !errors.Is(err, ErrInvalidConfigVal) {
				t.Errorf("SaveManifest(%s) err = %v, want ErrInvalidConfigVal", tc.name, err)
			}
		})
	}
}
