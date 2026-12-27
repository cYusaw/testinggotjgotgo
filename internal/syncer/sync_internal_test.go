package syncer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

func TestReconcileSyncProjectScansEachTargetOnce(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		prune  bool
		dryRun bool
	}{
		{name: "default", prune: false, dryRun: false},
		{name: "prune", prune: true, dryRun: false},
		{name: "dry-run", prune: false, dryRun: true},
		{name: "prune-dry-run", prune: true, dryRun: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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

			cfg := schema.NewConfig()
			lf := schema.NewLockFile()

			if err := schema.SaveConfig(filepath.Join(homeDir, schema.ConfigFilename), cfg); err != nil {
				t.Fatalf("SaveConfig: %v", err)
			}

			if err := schema.SaveLockFile(filepath.Join(homeDir, schema.LockFilename), lf); err != nil {
				t.Fatalf("SaveLockFile: %v", err)
			}

			targets := []string{".agents/skills", ".claude/skills", ".cursor/skills"}
			ignoreNone := schema.IgnoreModeNone
			m := schema.NewManifest()
			m.IgnoreMode = &ignoreNone
			m.Targets = targets
			m.Enabled = []string{"alpha", "beta", "gamma"}

			manifestPath := filepath.Join(projRoot, project.ManifestFilename)
			if err := schema.SaveManifest(manifestPath, homeDir, m); err != nil {
				t.Fatalf("SaveManifest: %v", err)
			}

			// Seed .agents/skills and .claude/skills with alpha, beta, and stale-one;
			// leave .cursor/skills absent to exercise missing target directory creation.
			if _, err := project.LinkSkillsToTargets(
				projRoot,
				homeDir,
				targets[:2],
				[]string{"alpha", "beta", "stale-one"},
				false,
			); err != nil {
				t.Fatalf("LinkSkillsToTargets: %v", err)
			}

			// Replace beta in .agents/skills with a relative managed symlink to verify repair.
			agentsDir := filepath.Join(projRoot, ".agents", "skills")
			betaLink := filepath.Join(agentsDir, "beta")

			if err := os.Remove(betaLink); err != nil {
				t.Fatalf("remove betaLink: %v", err)
			}

			relBeta, err := filepath.Rel(agentsDir, filepath.Join(storeDir, "beta"))
			if err != nil {
				t.Fatalf("filepath.Rel: %v", err)
			}

			if err := os.Symlink(relBeta, betaLink); err != nil {
				t.Fatalf("symlink relative beta: %v", err)
			}

			scanCalls := 0
			targetCounts := make(map[string]int, len(targets))

			ctx := gitx.WithEnvLookup(t.Context(), func(string) string { return "" })

			pr, err := reconcileSyncProjectWithScanner(
				ctx,
				SyncOptions{
					HomeDir:     homeDir,
					ProjectRoot: projRoot,
					Prune:       tc.prune,
					DryRun:      tc.dryRun,
				},
				tc.prune,
				syncProjectTarget{
					root:         projRoot,
					manifestPath: manifestPath,
					manifest:     m,
				},
				cfg,
				lf,
				map[string]bool{},
				false,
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
				t.Fatalf("reconcileSyncProjectWithScanner: %v", err)
			}

			if scanCalls != 1 {
				t.Fatalf("ScanTargets called %d times, want 1", scanCalls)
			}

			for _, target := range targets {
				if targetCounts[target] != 1 {
					t.Fatalf("target %s scanned %d times, want 1", target, targetCounts[target])
				}
			}

			if tc.prune {
				if pr.StaleCount != 0 {
					t.Fatalf("StaleCount = %d under --prune, want 0", pr.StaleCount)
				}

				pruneCount := 0
				for _, a := range pr.Actions {
					if a.Kind == "prune" {
						pruneCount++
					}
				}

				if pruneCount != 2 {
					t.Fatalf("prune actions = %d, want 2 (%+v)", pruneCount, pr.Actions)
				}
			} else if pr.StaleCount != 2 {
				t.Fatalf("StaleCount = %d, want 2", pr.StaleCount)
			}
		})
	}
}
