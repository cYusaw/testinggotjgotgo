// Tests for sparse config.json persistence, unknown-key preservation, parent
// object retention, validation, and schemaVersion migration backups.

package schema

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigMissingReturnsEmptyWithoutCreatingFile(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join(t.TempDir(), "config.json")

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig missing: %v", err)
	}

	if cfg.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", cfg.SchemaVersion, CurrentSchemaVersion)
	}

	if cfg.DefaultTargets != nil || cfg.IgnoreMode != nil || cfg.Editor != nil ||
		cfg.TokenBudget != nil || cfg.Lint != nil || cfg.Profiles != nil {
		t.Fatalf("expected all override fields to be nil on missing config, got %+v", cfg)
	}

	if _, err := os.Stat(cfgPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected config.json not to be created, stat err = %v", err)
	}
}

func TestConfigSparseWriteAndUnknownKeyPreservation(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	initial := `{
  "schemaVersion": 1,
  "futureTopLevel": {
    "nested": true
  },
  "tokenBudget": {
    "futureBudgetKey": 42
  },
  "lint": {
    "futureLintKey": "keep-me",
    "maxBodyLines": 400
  }
}
`

	mustWriteFile(t, cfgPath, initial, 0o600)

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}

	cfg.Profiles = map[string][]string{
		"go-dev": {"zeta", "alpha", "alpha"},
		"empty":  {},
	}

	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	text := mustReadFile(t, cfgPath)
	if !strings.HasSuffix(text, "\n") {
		t.Fatal("saved config missing trailing newline")
	}

	assertContainsNone(
		t,
		text,
		"defaultTargets",
		"ignoreMode",
		"editor",
		"maxMetadataTokens",
		"maxDescriptionChars",
		"overlapThreshold",
		"ignoreRules",
		"null",
	)
	assertContainsAll(
		t,
		text,
		`"futureTopLevel"`,
		`"futureBudgetKey": 42`,
		`"futureLintKey": "keep-me"`,
		`"maxBodyLines": 400`,
		`"empty": []`,
	)
	assertFileMode(t, cfgPath, 0o600)

	// Unsetting maxBodyLines must keep lint because futureLintKey is still present.
	changed, err := UnsetConfigKey(cfg, KeyMaxBodyLines)
	if err != nil || !changed {
		t.Fatalf("UnsetConfigKey(maxBodyLines) = (%v, %v), want (true, nil)", changed, err)
	}

	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig after unset: %v", err)
	}

	text2 := mustReadFile(t, cfgPath)
	assertContainsNone(t, text2, "maxBodyLines")
	assertContainsAll(t, text2, `"futureLintKey": "keep-me"`)
}

func TestConfigRejectsNewerSchemaVersionOnReadAndWrite(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	mustWriteFile(t, cfgPath, `{"schemaVersion": 2}`+"\n", 0o600)

	if _, err := LoadConfig(cfgPath); !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatalf("LoadConfig v2 err = %v, want ErrUnsupportedSchemaVersion", err)
	}

	if err := SaveConfig(cfgPath, NewConfig()); !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatalf("SaveConfig over v2 err = %v, want ErrUnsupportedSchemaVersion", err)
	}
}

func TestConfigMigratesOlderVersionWithBackup(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	cfgPath := filepath.Join(homeDir, "config.json")
	mustWriteFile(t, cfgPath, `{"schemaVersion": 0, "ignoreMode": "gitignore"}`+"\n", 0o600)

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig v0: %v", err)
	}

	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig v0->v1: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(homeDir, "backups", "migrations"))
	if err != nil {
		t.Fatalf("read migrations dir: %v", err)
	}

	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "config-v0-") {
		t.Fatalf("unexpected migration backup entries: %v", entries)
	}

	reloaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("reload migrated config: %v", err)
	}

	if reloaded.SchemaVersion != CurrentSchemaVersion || reloaded.IgnoreMode == nil || *reloaded.IgnoreMode != IgnoreModeGitignore {
		t.Fatalf("unexpected reloaded config: %+v", reloaded)
	}
}

func TestLoadConfigValidatesHandEditedFields(t *testing.T) {
	t.Parallel()

	invalidCases := []struct {
		name string
		raw  string
	}{
		{name: "empty defaultTargets", raw: `{"schemaVersion": 1, "defaultTargets": []}`},
		{name: "null in defaultTargets", raw: `{"schemaVersion": 1, "defaultTargets": [".agents/skills", null]}`},
		{name: "traversal defaultTargets", raw: `{"schemaVersion": 1, "defaultTargets": ["../evil"]}`},
		{name: "bad ignoreMode", raw: `{"schemaVersion": 1, "ignoreMode": "bogus"}`},
		{name: "non-positive maxMetadataTokens", raw: `{"schemaVersion": 1, "tokenBudget": {"maxMetadataTokens": 0}}`},
		{name: "non-positive maxDescriptionChars", raw: `{"schemaVersion": 1, "lint": {"maxDescriptionChars": -5}}`},
		{name: "non-positive maxBodyLines", raw: `{"schemaVersion": 1, "lint": {"maxBodyLines": 0}}`},
		{name: "out of range overlapThreshold", raw: `{"schemaVersion": 1, "lint": {"overlapThreshold": 1.5}}`},
		{name: "unknown lint rule", raw: `{"schemaVersion": 1, "lint": {"ignoreRules": ["not-a-rule"]}}`},
		{name: "null in ignoreRules", raw: `{"schemaVersion": 1, "lint": {"ignoreRules": [null]}}`},
		{name: "bad profile name", raw: `{"schemaVersion": 1, "profiles": {"Bad_Name": ["alpha"]}}`},
		{name: "null profile value", raw: `{"schemaVersion": 1, "profiles": {"go-dev": null}}`},
		{name: "bad skill in profile", raw: `{"schemaVersion": 1, "profiles": {"go-dev": ["Bad_Skill"]}}`},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfgPath := filepath.Join(t.TempDir(), "config.json")
			mustWriteFile(t, cfgPath, tc.raw+"\n", 0o600)

			if _, err := LoadConfig(cfgPath); !errors.Is(err, ErrCorruptJSON) {
				t.Fatalf("LoadConfig(%s) err = %v, want ErrCorruptJSON", tc.name, err)
			}
		})
	}
}

func TestLoadConfigNormalizesAndRoundTripsAllFields(t *testing.T) {
	t.Parallel()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	raw := `{
  "schemaVersion": 1,
  "defaultTargets": ["./.cursor/skills/", ".agents/skills"],
  "ignoreMode": "gitignore",
  "editor": "nvim",
  "tokenBudget": {"maxMetadataTokens": 3000},
  "lint": {
    "maxDescriptionChars": 800,
    "maxBodyLines": 350,
    "overlapThreshold": 0.75,
    "ignoreRules": ["body-too-long", "description-length"]
  },
  "profiles": {"go-dev": ["zeta", "alpha"]}
}` + "\n"
	mustWriteFile(t, cfgPath, raw, 0o600)

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig full: %v", err)
	}

	if cfg.DefaultTargets == nil || len(*cfg.DefaultTargets) != 2 || (*cfg.DefaultTargets)[1] != testTargetCursor {
		t.Fatalf("normalized DefaultTargets = %v", cfg.DefaultTargets)
	}

	if cfg.Lint == nil || *cfg.Lint.MaxDescriptionChars != 800 || *cfg.Lint.OverlapThreshold != 0.75 {
		t.Fatalf("unexpected Lint config: %+v", cfg.Lint)
	}

	if len(cfg.Profiles["go-dev"]) != 2 || cfg.Profiles["go-dev"][0] != "alpha" {
		t.Fatalf("unexpected Profiles: %+v", cfg.Profiles)
	}

	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig full: %v", err)
	}
}

func TestSaveConfigRejectsInvalidTypedFields(t *testing.T) {
	t.Parallel()

	badConfigs := []struct {
		name string
		cfg  *Config
	}{
		{
			name: "empty defaultTargets",
			cfg:  &Config{SchemaVersion: CurrentSchemaVersion, DefaultTargets: &[]string{}},
		},
		{
			name: "escaping defaultTargets",
			cfg:  &Config{SchemaVersion: CurrentSchemaVersion, DefaultTargets: &[]string{"../bad-target"}},
		},
		{
			name: "invalid ignoreMode",
			cfg:  &Config{SchemaVersion: CurrentSchemaVersion, IgnoreMode: new("bogus")},
		},
		{
			name: "non-positive maxMetadataTokens",
			cfg:  &Config{SchemaVersion: CurrentSchemaVersion, TokenBudget: &TokenBudgetConfig{MaxMetadataTokens: new(0)}},
		},
		{
			name: "invalid overlapThreshold",
			cfg:  &Config{SchemaVersion: CurrentSchemaVersion, Lint: &LintConfig{OverlapThreshold: new(2.0)}},
		},
		{
			name: "unknown ignoreRules entry",
			cfg:  &Config{SchemaVersion: CurrentSchemaVersion, Lint: &LintConfig{IgnoreRules: &[]string{"not-a-rule"}}},
		},
		{
			name: "invalid profile name",
			cfg:  &Config{SchemaVersion: CurrentSchemaVersion, Profiles: map[string][]string{"Bad_Name": {"valid"}}},
		},
		{
			name: "invalid skill name in profile",
			cfg:  &Config{SchemaVersion: CurrentSchemaVersion, Profiles: map[string][]string{"core": {"../evil"}}},
		},
	}

	for _, tc := range badConfigs {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.json")
			if err := SaveConfig(path, tc.cfg); !errors.Is(err, ErrInvalidConfigVal) {
				t.Errorf("SaveConfig(%s) err = %v, want ErrInvalidConfigVal", tc.name, err)
			}
		})
	}
}
