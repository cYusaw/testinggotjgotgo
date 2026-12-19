package cli

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/doctor"
	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testCmdDoctor = "doctor"
	testIgnoreArg = "--ignore"
)

type doctorJSONOutput struct {
	DryRun       bool                  `json:"dryRun"`
	Checks       []doctor.CheckFinding `json:"checks"`
	ErrorCount   int                   `json:"errorCount"`
	WarningCount int                   `json:"warningCount"`
	InfoCount    int                   `json:"infoCount"`
}

func setupDoctorFixture(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	projDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(homeDir, "store"), 0o750); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	return homeDir, projDir
}

func decodeDoctorJSON(t *testing.T, raw string) doctorJSONOutput {
	t.Helper()

	var out doctorJSONOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal doctor json: %v (raw=%q)", err, raw)
	}

	return out
}

func TestDoctorCLI_AC14_FixDanglingManagedKeepUnmanagedAndHintFetch(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupDoctorFixture(t)
	targetDir := filepath.Join(projDir, ".agents", "skills")

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	ignoreMode := "none"
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{".agents/skills"}
	m.Enabled = []string{"remote-skill"}
	m.Sources["remote-skill"] = schema.SourceEntry{Source: "org/repo", Subpath: "remote-skill"}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	danglingManaged := filepath.Join(targetDir, "removed-skill")
	if err := os.Symlink(filepath.Join(homeDir, "store", "removed-skill"), danglingManaged); err != nil {
		t.Fatalf("symlink managed: %v", err)
	}

	danglingUnmanaged := filepath.Join(targetDir, "ext-broken")
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing-target"), danglingUnmanaged); err != nil {
		t.Fatalf("symlink unmanaged: %v", err)
	}

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testFixArg, testFlagHome, homeDir, "-C", projDir},
		"",
	)
	if code != ExitFindings {
		t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, ExitFindings, stdout, stderr)
	}

	if _, err := os.Lstat(danglingManaged); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dangling managed symlink should have been removed, err=%v", err)
	}

	if _, err := os.Lstat(danglingUnmanaged); err != nil {
		t.Errorf("dangling unmanaged symlink must stay untouched: %v", err)
	}

	if !strings.Contains(stdout, "ars sync --fetch") {
		t.Errorf("expected ars sync --fetch hint in stdout, got %q", stdout)
	}

	if !strings.Contains(stdout, "[fixed]") {
		t.Errorf("expected [fixed] marker in stdout, got %q", stdout)
	}
}

func setupUnmanagedSymlinkFixture(t *testing.T) (string, string) {
	t.Helper()

	homeDir, projDir := setupDoctorFixture(t)
	targetDir := filepath.Join(projDir, ".agents", "skills")

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatalf("mkdir target: %v", err)
	}

	ignoreMode := "none"
	m := schema.NewManifest()
	m.IgnoreMode = &ignoreMode
	m.Targets = []string{".agents/skills"}

	if err := schema.SaveManifest(filepath.Join(projDir, project.ManifestFilename), homeDir, m); err != nil {
		t.Fatalf("save manifest: %v", err)
	}

	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(targetDir, "ext-link")); err != nil {
		t.Fatalf("symlink unmanaged: %v", err)
	}

	return homeDir, projDir
}

func TestDoctorCLI_AC36_StrictIgnoreAndUnknownCheckID(t *testing.T) {
	t.Parallel()

	homeDir, projDir := setupUnmanagedSymlinkFixture(t)

	t.Run("strict without ignore exits 3", func(t *testing.T) {
		t.Parallel()

		code, stdout, _ := runTestCLI(
			t,
			[]string{testCmdDoctor, testStrictArg, testJSONArg, testFlagHome, homeDir, "-C", projDir},
			"",
		)
		if code != ExitFindings {
			t.Fatalf("exit code = %d, want %d (stdout=%q)", code, ExitFindings, stdout)
		}

		out := decodeDoctorJSON(t, stdout)
		if out.WarningCount != 1 || len(out.Checks) != 1 || out.Checks[0].Check != doctor.CheckUnmanagedSymlink {
			t.Fatalf("unexpected json output: %+v", out)
		}
	})

	t.Run("strict with --ignore unmanaged-symlink exits 0", func(t *testing.T) {
		t.Parallel()

		code, stdout, stderr := runTestCLI(
			t,
			[]string{testCmdDoctor, testStrictArg, testIgnoreArg, "unmanaged-symlink", testJSONArg, testFlagHome, homeDir, "-C", projDir},
			"",
		)
		if code != ExitOK {
			t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, ExitOK, stdout, stderr)
		}

		out := decodeDoctorJSON(t, stdout)
		if out.WarningCount != 0 || len(out.Checks) != 0 {
			t.Fatalf("expected empty checks, got %+v", out)
		}
	})

	t.Run("unknown --ignore id exits 2 with fuzzy suggestions", func(t *testing.T) {
		t.Parallel()

		code, stdout, stderr := runTestCLI(
			t,
			[]string{testCmdDoctor, testIgnoreArg, "unmanaged-symlnk", testJSONArg, testFlagHome, homeDir, "-C", projDir},
			"",
		)
		if code != ExitUsage {
			t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, ExitUsage, stdout, stderr)
		}

		var env ErrorEnvelope
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("unmarshal error envelope: %v", err)
		}

		if env.Error.Code != ExitUsage || !slices.Contains(env.Error.Suggestions, doctor.CheckUnmanagedSymlink) {
			t.Fatalf("unexpected error envelope: %+v", env)
		}
	})
}

func setupStaleProjectAndActiveStaging(t *testing.T) (string, string, string) {
	t.Helper()

	homeDir, _ := setupDoctorFixture(t)
	staleProj := filepath.Join(t.TempDir(), "missing-proj")

	pf := schema.NewProjectsFile()
	pf.Projects[staleProj] = schema.ProjectEntry{LastSynced: time.Now().UTC().Format(time.RFC3339)}

	if err := schema.SaveProjectsFile(filepath.Join(homeDir, project.ProjectsFilename), pf); err != nil {
		t.Fatalf("save projects.json: %v", err)
	}

	activeStaging := filepath.Join(homeDir, ".staging", "stage-live")
	if err := os.MkdirAll(activeStaging, 0o750); err != nil {
		t.Fatalf("mkdir active staging: %v", err)
	}

	lk, acquired, err := fsx.TryLock(activeStaging + ".lock")
	if err != nil || !acquired {
		t.Fatalf("lock active staging: acquired=%v err=%v", acquired, err)
	}

	t.Cleanup(func() {
		_ = lk.Unlock()
	})

	return homeDir, staleProj, t.TempDir()
}

func assertStaleProjectStillPresent(t *testing.T, homeDir, staleProj string) {
	t.Helper()

	reloaded, err := schema.LoadProjectsFile(filepath.Join(homeDir, project.ProjectsFilename))
	if err != nil {
		t.Fatalf("reload projects.json: %v", err)
	}

	if _, exists := reloaded.Projects[staleProj]; !exists {
		t.Errorf("expected stale project %q to remain in projects.json", staleProj)
	}
}

func TestDoctorCLI_FixIgnoreAndDryRunAndStagingLock(t *testing.T) {
	t.Parallel()

	homeDir, staleProj, outsideDir := setupStaleProjectAndActiveStaging(t)

	code, stdout, stderr := runTestCLI(
		t,
		[]string{testCmdDoctor, testFixArg, testIgnoreArg, "stale-project-entry", testFlagHome, homeDir, "-C", outsideDir},
		"",
	)
	if code != ExitOK || !strings.Contains(stdout, "No issues found.") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	assertStaleProjectStillPresent(t, homeDir, staleProj)

	code, stdout, stderr = runTestCLI(
		t,
		[]string{testCmdDoctor, testFixArg, testFlagDryRun, testJSONArg, testFlagHome, homeDir, "-C", outsideDir},
		"",
	)
	if code != ExitOK {
		t.Fatalf("dry-run exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}

	out := decodeDoctorJSON(t, stdout)
	if !out.DryRun || len(out.Checks) != 1 || out.Checks[0].Fixed {
		t.Fatalf("unexpected dry-run json: %+v", out)
	}

	assertStaleProjectStillPresent(t, homeDir, staleProj)
}

func TestDoctorCLI_UnexpectedArgAndSymlinkPreflightError(t *testing.T) {
	t.Parallel()

	t.Run("unexpected positional argument exits 2", func(t *testing.T) {
		t.Parallel()

		code, _, stderr := runTestCLI(t, []string{testCmdDoctor, "unexpected-arg"}, "")
		if code != ExitUsage {
			t.Fatalf("exit code = %d, want %d (stderr=%q)", code, ExitUsage, stderr)
		}
	})

	t.Run("symlink preflight failure exits 1 with Developer Mode hint", func(t *testing.T) {
		t.Parallel()

		if os.Geteuid() == 0 {
			t.Skip("root bypasses read-only directory permissions")
		}

		roDir := t.TempDir()
		if err := os.Chmod(roDir, 0o500); err != nil { //nolint:gosec // read-only dir needed to trigger symlink preflight failure
			t.Fatalf("chmod roDir: %v", err)
		}

		t.Cleanup(func() {
			_ = os.Chmod(roDir, 0o700) //nolint:gosec // restore dir permissions for t.TempDir cleanup
		})

		code, stdout, stderr := runTestCLI(
			t,
			[]string{testCmdDoctor, testJSONArg, testFlagHome, roDir, "-C", t.TempDir()},
			"",
		)
		if code != ExitRuntime {
			t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, ExitRuntime, stdout, stderr)
		}

		var env ErrorEnvelope
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("unmarshal error envelope: %v", err)
		}

		if env.Error.Code != ExitRuntime || !strings.Contains(env.Error.Hint, "Developer Mode") {
			t.Fatalf("expected Developer Mode hint in runtime error envelope, got %+v", env)
		}
	})
}
