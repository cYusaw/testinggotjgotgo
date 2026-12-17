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
