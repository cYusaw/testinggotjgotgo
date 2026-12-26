package cli

import (
	"bytes"
	json "encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testCmdImport      = "import"
	testCmdSync        = "sync"
	testFlagAllProj    = "--all-projects"
	testFlagSkillShort = "-s"
)

func writeCLITestSkill(t *testing.T, dir, name, body string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}

	content := "---\nname: " + name + "\ndescription: CLI test skill " + name + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
}

func TestCLIImportMoveGitTrackedAndConflicts(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	runCLIGit(t, projDir, testCmdInit)

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{testCmdInit, testFlagHome, homeDir, "-C", projDir}, runOptions{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(false),
		stdoutIsTTY: new(false),
		getenv:      emptyEnv,
	})
	if code != ExitOK {
		t.Fatalf("init failed: code=%d stderr=%s", code, stderr.String())
	}

	skillDir := filepath.Join(projDir, schema.DefaultTarget, "alpha")
	writeCLITestSkill(t, skillDir, "alpha", "Tracked body")
	runCLIGit(t, projDir, "add", filepath.Join(schema.DefaultTarget, "alpha"))
	runCLIGit(t, projDir, "commit", "-m", "track alpha")

	// Non-TTY --move without --yes or --force must exit 2.
	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(
		t.Context(),
		[]string{testCmdImport, filepath.Join(projDir, schema.DefaultTarget), "--move", testFlagHome, homeDir, "-C", projDir},
		runOptions{
			stdin:       strings.NewReader(""),
			stdout:      &stdout,
			stderr:      &stderr,
			stdinIsTTY:  new(false),
			stdoutIsTTY: new(false),
			getenv:      emptyEnv,
		},
	)
	if code != ExitUsage {
		t.Fatalf("expected exit 2 for non-TTY tracked --move, got %d (stderr=%s)", code, stderr.String())
	}

	// With --yes and --json: exits 0 and emits valid MutatingEnvelope.
	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(
		t.Context(),
		[]string{testCmdImport, filepath.Join(projDir, schema.DefaultTarget), "--move", "--yes", testJSONArg, testFlagHome, homeDir, "-C", projDir},
		runOptions{
			stdin:       strings.NewReader(""),
			stdout:      &stdout,
			stderr:      &stderr,
			stdinIsTTY:  new(false),
			stdoutIsTTY: new(false),
			getenv:      emptyEnv,
		},
	)
	if code != ExitOK {
		t.Fatalf("expected exit 0 for --move --yes, got %d (stderr=%s)", code, stderr.String())
	}

	var env MutatingEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, stdout.String())
	}

	if env.Command != testCmdImport || len(env.Actions) == 0 {
		t.Fatalf("unexpected import envelope: %+v", env)
	}

	// Conflicting import with default non-TTY skip exits 3.
	conflictDir := filepath.Join(t.TempDir(), "alpha")
	writeCLITestSkill(t, conflictDir, "alpha", "Different body")

	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(
		t.Context(),
		[]string{testCmdImport, conflictDir, testFlagHome, homeDir},
		runOptions{
			stdin:       strings.NewReader(""),
			stdout:      &stdout,
			stderr:      &stderr,
			stdinIsTTY:  new(false),
			stdoutIsTTY: new(false),
			getenv:      emptyEnv,
		},
	)
	if code != ExitFindings {
		t.Fatalf("expected exit 3 on skipped conflict, got %d (stderr=%s)", code, stderr.String())
	}
}

func TestCLIInitAdoptAndTTYOffer(t *testing.T) {
	t.Parallel()

	t.Run("TTY declining offer leaves unmanaged skill untouched and exits 0", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		skillDir := filepath.Join(projDir, schema.DefaultTarget, "keep-local")
		writeCLITestSkill(t, skillDir, "keep-local", "Keep me local")

		var stdout, stderr bytes.Buffer

		code := runWithOptions(
			t.Context(),
			[]string{testCmdInit, testFlagHome, homeDir, "--dir", projDir},
			runOptions{
				stdin:       strings.NewReader("\n"),
				stdout:      &stdout,
				stderr:      &stderr,
				stdinIsTTY:  new(true),
				stdoutIsTTY: new(false),
				getenv:      emptyEnv,
			},
		)
		if code != ExitOK {
			t.Fatalf("expected exit 0 on declined TTY offer, got %d (stderr=%s)", code, stderr.String())
		}

		if !strings.Contains(stderr.String(), "adopt into ~/.ars now? [y/N]") {
			t.Fatalf("expected TTY adopt prompt on stderr, got %q", stderr.String())
		}

		kind, _, err := fsx.ClassifyTargetEntry(skillDir, library.StoreDir(homeDir))
		if err != nil || kind != fsx.EntryUnmanagedDir {
			t.Fatalf("expected unmanaged dir untouched, got kind=%v err=%v", kind, err)
		}
	})

	t.Run("init --adopt --yes refuses existing ars.json with exit 3", func(t *testing.T) {
		t.Parallel()

		homeDir := t.TempDir()
		projDir := t.TempDir()
		writeCLITestSkill(t, filepath.Join(projDir, schema.DefaultTarget, "alpha"), "alpha", "Body")

		if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, schema.NewManifest()); err != nil {
			t.Fatalf("save manifest: %v", err)
		}

		var stdout, stderr bytes.Buffer

		code := runWithOptions(
			t.Context(),
			[]string{testCmdInit, "--adopt", "--yes", testFlagHome, homeDir, "--dir", projDir},
			runOptions{
				stdin:       strings.NewReader(""),
				stdout:      &stdout,
				stderr:      &stderr,
				stdinIsTTY:  new(false),
				stdoutIsTTY: new(false),
				getenv:      emptyEnv,
			},
		)
		if code != ExitFindings {
			t.Fatalf("expected exit 3 when ars.json exists even with --adopt --yes, got %d (stderr=%s)", code, stderr.String())
		}
	})

	t.Run("on-conflict without adopt exits 2", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer

		code := runWithOptions(
			t.Context(),
			[]string{testCmdInit, "--on-conflict", "replace", testFlagHome, t.TempDir(), "--dir", t.TempDir()},
			runOptions{
				stdin:       strings.NewReader(""),
				stdout:      &stdout,
				stderr:      &stderr,
				stdinIsTTY:  new(false),
				stdoutIsTTY: new(false),
				getenv:      emptyEnv,
			},
		)
		if code != ExitUsage {
			t.Fatalf("expected exit 2 for --on-conflict without --adopt, got %d", code)
		}
	})
}

func TestCLISyncAllProjectsJSONEmptyAndFlagConflicts(t *testing.T) {
	t.Parallel()

	t.Run("all-projects with -C exits 2", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer

		code := runWithOptions(
			t.Context(),
			[]string{testCmdSync, testFlagAllProj, "-C", t.TempDir(), testFlagHome, t.TempDir()},
			runOptions{
				stdin:       strings.NewReader(""),
				stdout:      &stdout,
				stderr:      &stderr,
				stdinIsTTY:  new(false),
				stdoutIsTTY: new(false),
				getenv:      emptyEnv,
			},
		)
		if code != ExitUsage {
			t.Fatalf("expected exit 2 for --all-projects + -C, got %d", code)
		}
	})

	t.Run("empty projects.json prints message and exits 0", func(t *testing.T) {
		t.Parallel()

		var stdout, stderr bytes.Buffer

		code := runWithOptions(
			t.Context(),
			[]string{testCmdSync, testFlagAllProj, testFlagHome, t.TempDir()},
			runOptions{
				stdin:       strings.NewReader(""),
				stdout:      &stdout,
				stderr:      &stderr,
				stdinIsTTY:  new(false),
				stdoutIsTTY: new(false),
				getenv:      emptyEnv,
			},
		)
		if code != ExitOK {
			t.Fatalf("expected exit 0 on empty registry, got %d (stderr=%s)", code, stderr.String())
		}

		if !strings.Contains(stdout.String(), "No registered projects. Run 'ars init' in a project.") {
			t.Fatalf("unexpected stdout: %q", stdout.String())
		}
	})
}

func TestCLISyncAllProjectsPruneJSON(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	projA := t.TempDir()
	deletedProj := filepath.Join(t.TempDir(), "missing-proj")

	m := schema.NewManifest()
	m.Targets = []string{schema.DefaultTarget}

	if err := schema.SaveManifest(filepath.Join(projA, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	targetDir := filepath.Join(projA, schema.DefaultTarget)
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	stale := filepath.Join(targetDir, "stale")
	if err := os.Symlink(filepath.Join(library.StoreDir(homeDir), "stale"), stale); err != nil {
		t.Fatalf("create stale symlink: %v", err)
	}

	pf := schema.NewProjectsFile()
	nowStr := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC).Format(time.RFC3339)
	pf.Projects[projA] = schema.ProjectEntry{LastSynced: nowStr}
	pf.Projects[deletedProj] = schema.ProjectEntry{LastSynced: nowStr}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}

	var stdout, stderr bytes.Buffer

	code := runWithOptions(
		t.Context(),
		[]string{testCmdSync, testFlagAllProj, "--prune", testJSONArg, testFlagHome, homeDir},
		runOptions{
			stdin:       strings.NewReader(""),
			stdout:      &stdout,
			stderr:      &stderr,
			stdinIsTTY:  new(false),
			stdoutIsTTY: new(false),
			getenv:      emptyEnv,
		},
	)
	if code != ExitOK {
		t.Fatalf("expected exit 0, got %d (stderr=%s stdout=%s)", code, stderr.String(), stdout.String())
	}

	var env MutatingEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout.String())
	}

	if env.Command != testCmdSync || len(env.Projects) != 2 {
		t.Fatalf("expected 2 projects in JSON envelope, got %+v", env)
	}

	if len(env.Actions) == 0 || env.Actions[0].Project == "" {
		t.Fatalf("expected per-action project attribution, got %+v", env.Actions)
	}
}

func TestCLIImportUsageExitCodes(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	emptyDir := t.TempDir()
	multiDir := t.TempDir()
	writeCLITestSkill(t, filepath.Join(multiDir, "one"), "one", "Skill one")
	writeCLITestSkill(t, filepath.Join(multiDir, "two"), "two", "Skill two")

	cases := []struct {
		name string
		args []string
	}{
		{name: "empty dir", args: []string{testCmdImport, emptyDir, testFlagHome, homeDir}},
		{name: "name override with multiple skills", args: []string{testCmdImport, multiDir, "--name", "alt", testFlagHome, homeDir}},
		{name: "empty skill selector", args: []string{testCmdImport, multiDir, testFlagSkillShort, "", testFlagHome, homeDir}},
		{name: "unknown skill selector", args: []string{testCmdImport, multiDir, testFlagSkillShort, "missing", testFlagHome, homeDir}},
		{name: "skill and all mutually exclusive", args: []string{testCmdImport, multiDir, testFlagSkillShort, "one", "--all", testFlagHome, homeDir}},
		{name: "move outside project", args: []string{testCmdImport, multiDir, "--move", testFlagHome, homeDir, "-C", emptyDir}},
		{name: "missing path", args: []string{testCmdImport, filepath.Join(emptyDir, "nope"), testFlagHome, homeDir}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			code := runWithOptions(t.Context(), tc.args, runOptions{
				stdin:       strings.NewReader(""),
				stdout:      &stdout,
				stderr:      &stderr,
				stdinIsTTY:  new(false),
				stdoutIsTTY: new(false),
				getenv:      emptyEnv,
			})
			if code != ExitUsage {
				t.Fatalf("expected exit 2 for %s, got %d (stderr=%s)", tc.name, code, stderr.String())
			}
		})
	}
}

func TestCLISyncEmptyRegistryJSONIncludesProjectsKey(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(
		t.Context(),
		[]string{testCmdSync, testFlagAllProj, testJSONArg, testFlagHome, t.TempDir()},
		runOptions{
			stdin:       strings.NewReader(""),
			stdout:      &stdout,
			stderr:      &stderr,
			stdinIsTTY:  new(false),
			stdoutIsTTY: new(false),
			getenv:      emptyEnv,
		},
	)
	if code != ExitOK {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
	}

	if !strings.Contains(stdout.String(), `"projects":[]`) {
		t.Fatalf("expected projects:[] key in JSON output, got %s", stdout.String())
	}
}

func TestCLIImportOutsideProjectJSONIncludesHintWarning(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	workDir := t.TempDir()
	skillDir := filepath.Join(t.TempDir(), "out-skill")
	writeCLITestSkill(t, skillDir, "out-skill", "Outside project")

	var stdout, stderr bytes.Buffer

	code := runWithOptions(
		t.Context(),
		[]string{testCmdImport, skillDir, "--enable", testJSONArg, testFlagHome, homeDir, "-C", workDir},
		runOptions{
			stdin:       strings.NewReader(""),
			stdout:      &stdout,
			stderr:      &stderr,
			stdinIsTTY:  new(false),
			stdoutIsTTY: new(false),
			getenv:      emptyEnv,
		},
	)
	if code != ExitOK {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
	}

	if !strings.Contains(stdout.String(), "ars init && ars enable out-skill") {
		t.Fatalf("expected outside-project hint in JSON warnings, got %s", stdout.String())
	}
}
