package project

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/not-lucky/ars/internal/schema"
)

func TestMutateConfig_AppliesAndDryRuns(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Dry-run should not persist changes to disk.
	_, changedDry, err := MutateConfig(t.Context(), homeDir, "config-set", true, func(cfg *schema.Config) (bool, error) {
		cfg.Editor = new("nano")

		return true, nil
	})
	if err != nil {
		t.Fatalf("MutateConfig(dryRun) failed: %v", err)
	}

	if !changedDry {
		t.Fatalf("dryRun changed = false, want true")
	}

	cfgPath := filepath.Join(homeDir, schema.ConfigFilename)
	if _, statErr := os.Stat(cfgPath); !os.IsNotExist(statErr) {
		t.Fatalf("dryRun should not create config.json, stat err = %v", statErr)
	}

	// Real mutation should persist config.json under lock.
	gotPath, changed, err := MutateConfig(t.Context(), homeDir, "config-set", false, func(cfg *schema.Config) (bool, error) {
		cfg.Editor = new("nano")

		return true, nil
	})
	if err != nil {
		t.Fatalf("MutateConfig(real) failed: %v", err)
	}

	if gotPath != cfgPath || !changed {
		t.Fatalf("MutateConfig = (%q, %v), want (%q, true)", gotPath, changed, cfgPath)
	}

	cfg, err := schema.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if cfg.Editor == nil || *cfg.Editor != "nano" {
		t.Errorf("persisted Editor = %v, want %q", cfg.Editor, "nano")
	}
}

func TestMutateProjectIgnoreMode_PersistsMode(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(projDir, ".git"), 0o750); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}

	manifestPath := filepath.Join(projDir, ManifestFilename)
	manifest := &schema.Manifest{
		SchemaVersion: schema.CurrentSchemaVersion,
		Targets:       []string{".claude/skills"},
	}

	if err := schema.SaveManifest(manifestPath, homeDir, manifest); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	res, err := MutateProjectIgnoreMode(t.Context(), projDir, homeDir, "config-set", false, func(m *schema.Manifest) bool {
		m.IgnoreMode = new(schema.IgnoreModeGitignore)

		return true
	})
	if err != nil {
		t.Fatalf("MutateProjectIgnoreMode failed: %v", err)
	}

	if !res.Changed {
		t.Fatalf("Changed = false, want true")
	}

	reloaded, err := schema.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}

	if reloaded.IgnoreMode == nil || *reloaded.IgnoreMode != schema.IgnoreModeGitignore {
		t.Errorf("persisted IgnoreMode = %v, want %q", reloaded.IgnoreMode, schema.IgnoreModeGitignore)
	}
}
