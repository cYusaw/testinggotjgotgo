package schema

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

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
	if root.Source != "https://github.com/acme/repo.git" || root.Subpath != "" || root.Ref != "" {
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
