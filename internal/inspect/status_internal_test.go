package inspect

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

func TestStatusScansEachTargetOnce(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projRoot := t.TempDir()
	storeDir := filepath.Join(homeDir, project.StoreDirName)

	for _, name := range []string{"alpha", "beta", "gamma", "stale-one"} {
		dir := filepath.Join(storeDir, name)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}

		content := "---\nname: " + name + "\ndescription: Test skill\n---\n\nBody\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
			t.Fatalf("write SKILL.md for %s: %v", name, err)
		}
	}

	if err := schema.SaveConfig(filepath.Join(homeDir, schema.ConfigFilename), schema.NewConfig()); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	if err := schema.SaveLockFile(filepath.Join(homeDir, schema.LockFilename), schema.NewLockFile()); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	targets := []string{".agents/skills", ".claude/skills", ".cursor/skills"}
	ignoreNone := schema.IgnoreModeNone
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreNone
	m.Targets = targets
	m.Enabled = []string{"alpha", "beta", "missing-from-store"}

	manifestPath := filepath.Join(projRoot, project.ManifestFilename)
	if err := schema.SaveManifest(manifestPath, homeDir, m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}

	// Link alpha and beta into .agents/skills and .claude/skills, leaving .cursor/skills missing.
	if _, err := project.LinkSkillsToTargets(projRoot, homeDir, targets[:2], []string{"alpha", "beta", "stale-one"}, false); err != nil {
		t.Fatalf("LinkSkillsToTargets: %v", err)
	}

	// Mispoint beta in .claude/skills to gamma.
	canonStore, err := schema.CanonicalStoreDir(homeDir)
	if err != nil {
		t.Fatalf("CanonicalStoreDir: %v", err)
	}

	betaClaude := filepath.Join(projRoot, ".claude", "skills", "beta")
	if err := os.Remove(betaClaude); err != nil {
		t.Fatalf("remove betaClaude: %v", err)
	}

	if err := os.Symlink(filepath.Join(canonStore, "gamma"), betaClaude); err != nil {
		t.Fatalf("symlink mispointed beta: %v", err)
	}

	// Add an unmanaged conflict for missing-from-store in .agents/skills.
	if err := os.MkdirAll(filepath.Join(projRoot, ".agents", "skills", "missing-from-store"), 0o750); err != nil {
		t.Fatalf("mkdir conflict: %v", err)
	}

	ctx := gitx.WithEnvLookup(t.Context(), func(string) string { return "" })

	cfg, lockFile, err := loadLibraryConfigAndLock(homeDir)
	if err != nil {
		t.Fatalf("loadLibraryConfigAndLock: %v", err)
	}

	scanCalls := 0
	targetCounts := make(map[string]int, len(targets))

	got, err := buildStatusResultWithScanner(
		ctx,
		homeDir,
		projRoot,
		manifestPath,
		m,
		cfg,
		lockFile,
		func(root, home string, targetList []string) ([]project.TargetSnapshot, error) {
			scanCalls++

			snaps, scanErr := project.ScanTargets(root, home, targetList)
			if scanErr != nil {
				return nil, scanErr
			}

			for _, s := range snaps {
				targetCounts[s.Target]++
			}

			return snaps, nil
		},
	)
	if err != nil {
		t.Fatalf("buildStatusResultWithScanner: %v", err)
	}

	if scanCalls != 1 {
		t.Fatalf("ScanTargets called %d times, want 1", scanCalls)
	}

	for _, target := range targets {
		if targetCounts[target] != 1 {
			t.Fatalf("target %s scanned %d times, want 1", target, targetCounts[target])
		}
	}

	want, err := Status(ctx, StatusOptions{HomeDir: homeDir, ProjectRoot: projRoot})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildStatusResultWithScanner mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}
