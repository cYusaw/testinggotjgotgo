package cli

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testCmdBackups = "backups"
	testCmdRestore = "restore"
	testHashV1     = "sha256:v1"
	testFlagDiff   = "--diff"
	testFlagKeep   = "--keep"
)

func seedCLIBackup(
	t *testing.T,
	homeDir, skill string,
	now time.Time,
	reason schema.BackupReason,
	entry schema.LockEntry,
	body string,
) string {
	t.Helper()

	dirPath, ts, err := library.AllocateBackupDir(homeDir, skill, now)
	if err != nil {
		t.Fatalf("AllocateBackupDir: %v", err)
	}

	if err := schema.SaveBackupEntry(filepath.Join(dirPath, "lock-entry.json"), homeDir, &schema.BackupEntry{
		SchemaVersion: schema.CurrentSchemaVersion,
		Skill:         skill,
		Reason:        reason,
		BackedUpAt:    now.UTC().Format(time.RFC3339),
		Entry:         entry,
	}); err != nil {
		t.Fatalf("SaveBackupEntry: %v", err)
	}

	if entry.Kind != schema.KindLinked {
		contentDir := filepath.Join(dirPath, "content")
		if err := os.MkdirAll(contentDir, 0o750); err != nil {
			t.Fatalf("mkdir content: %v", err)
		}

		md := "---\nname: " + skill + "\ndescription: Backup skill " + skill + "\n---\n\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(contentDir, "SKILL.md"), []byte(md), 0o600); err != nil {
			t.Fatalf("write SKILL.md: %v", err)
		}
	}

	return ts
}

func runTestCLITTY(t *testing.T, args []string, stdinText string) (int, string, string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), args, runOptions{
		stdin:       strings.NewReader(stdinText),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(false),
		getenv:      emptyEnv,
	})

	return code, stdout.String(), stderr.String()
}

func TestCLI_RestoreDiff_HumanAndJSON(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	writeCLISkill(t, library.StoreDir(homeDir), skill, "---\nname: alpha\ndescription: Desc\n---\n\ncurrent\n")
	seedCLIBackup(t, homeDir, skill, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "from-backup")

	// Human --diff works in non-TTY without --force and makes zero writes.
	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, skill, testFlagDiff}, "")
	if code != ExitOK {
		t.Fatalf("restore --diff exit=%d stderr=%s", code, stderr)
	}

	if !strings.Contains(stdout, "-current") || !strings.Contains(stdout, "+from-backup") {
		t.Fatalf("unexpected diff output:\n%s", stdout)
	}

	// JSON --diff emits MutatingEnvelope with dryRun: true and populated diff.
	code, stdout, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, skill, testFlagDiff, testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("restore --diff --json exit=%d stderr=%s", code, stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal json: %v\nraw: %s", err, stdout)
	}

	if !env.DryRun || env.Command != testCmdRestore || len(env.Actions) != 1 {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	if !strings.Contains(env.Actions[0].Diff, "+from-backup") {
		t.Fatalf("expected diff in action item, got %+v", env.Actions[0])
	}
}

func TestCLI_Restore_TTYPickerAndConfirm(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	writeCLISkill(t, library.StoreDir(homeDir), skill, "---\nname: alpha\ndescription: Desc\n---\n\ncurrent\n")
	seedCLIBackup(t, homeDir, skill, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "restored-via-picker")

	// Non-TTY without skill arg exits 2.
	code, _, _ := runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore}, "")
	if code != ExitUsage {
		t.Fatalf("expected exit %d for missing skill in non-TTY, got %d", ExitUsage, code)
	}

	// TTY picker abort ('q') exits 3 and prints Aborted.
	code, _, stderr := runTestCLITTY(t, []string{testFlagHome, homeDir, testCmdRestore}, "q\n")
	if code != ExitFindings || !strings.Contains(stderr, "Aborted.") {
		t.Fatalf("expected exit %d + Aborted., got code=%d stderr=%q", ExitFindings, code, stderr)
	}

	// TTY picker selects skill '1', then declines overwrite ('n') -> exit 3.
	code, _, stderr = runTestCLITTY(t, []string{testFlagHome, homeDir, testCmdRestore}, "1\nn\n")
	if code != ExitFindings || !strings.Contains(stderr, "Aborted.") {
		t.Fatalf("expected exit %d + Aborted. on decline, got code=%d stderr=%q", ExitFindings, code, stderr)
	}

	// TTY picker selects skill '1', then confirms overwrite ('y') -> exit 0.
	code, stdout, stderr := runTestCLITTY(t, []string{testFlagHome, homeDir, testCmdRestore}, "1\ny\n")
	if code != ExitOK {
		t.Fatalf("expected exit 0 on picker+confirm, got code=%d stderr=%q", code, stderr)
	}

	if !strings.Contains(stdout, "Restored alpha") {
		t.Fatalf("unexpected stdout: %q", stdout)
	}

	data, err := os.ReadFile(filepath.Join(library.SkillStorePath(homeDir, skill), "SKILL.md"))
	if err != nil || !strings.Contains(string(data), "restored-via-picker") {
		t.Fatalf("store not restored: err=%v data=%q", err, string(data))
	}
}

func TestCLI_Restore_NonTTYOverwriteGuardAndDryRun(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	writeCLISkill(t, library.StoreDir(homeDir), skill, "---\nname: alpha\ndescription: Desc\n---\n\ncurrent\n")
	seedCLIBackup(t, homeDir, skill, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "v1-body")

	// Non-TTY without --force exits 2 with re-run hint.
	code, _, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, skill}, "")
	if code != ExitUsage || !strings.Contains(stderr, testFlagForce) {
		t.Fatalf("expected exit %d with --force hint, got code=%d stderr=%q", ExitUsage, code, stderr)
	}

	// --dry-run succeeds without --force and leaves store untouched.
	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, skill, testFlagDryRun}, "")
	if code != ExitOK {
		t.Fatalf("restore --dry-run exit=%d stderr=%q", code, stderr)
	}

	if !strings.Contains(stdout, "[dry-run]") {
		t.Fatalf("expected [dry-run] output, got %q", stdout)
	}

	assertStoreSkillState(t, homeDir, skill, "current", 1)

	// --force succeeds in non-TTY, overwrites store, and creates pre-restore backup.
	code, _, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, skill, testFlagForce}, "")
	if code != ExitOK {
		t.Fatalf("restore --force exit=%d stderr=%q", code, stderr)
	}

	assertStoreSkillState(t, homeDir, skill, "v1-body", 2)
}

func assertStoreSkillState(t *testing.T, homeDir, skill, wantBody string, wantBackups int) {
	t.Helper()

	data, err := fsx.ReadFileContained(library.SkillStorePath(homeDir, skill), "SKILL.md")
	if err != nil || !strings.Contains(string(data), wantBody) {
		t.Fatalf("store SKILL.md mismatch: want %q, err=%v data=%q", wantBody, err, string(data))
	}

	recs, _, err := library.ListBackups(homeDir, skill)
	if err != nil || len(recs) != wantBackups {
		t.Fatalf("backup count mismatch: want %d, got %d (err=%v)", wantBackups, len(recs), err)
	}
}

func TestCLI_BackupsList_DefaultAliasAndJSON(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	seedCLIBackup(t, homeDir, "alpha", t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      "https://github.com/acme/skills.git",
		Ref:         "main",
		Commit:      "abcdef1234",
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "body")

	// Bare "ars backups" defaults to list.
	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups}, "")
	if code != ExitOK {
		t.Fatalf("bare backups exit=%d stderr=%q", code, stderr)
	}

	if !strings.Contains(stdout, "alpha") || !strings.Contains(stdout, "20261217T100000Z") {
		t.Fatalf("unexpected backups list output: %q", stdout)
	}

	// Alias "backup list --json" matches schema.
	code, stdout, stderr = runTestCLI(t, []string{testFlagHome, homeDir, "backup", backupsSubList, testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("backup list --json exit=%d stderr=%q", code, stderr)
	}

	var out BackupsListOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("unmarshal BackupsListOutput: %v\nraw: %s", err, stdout)
	}

	if len(out.Backups) != 1 || out.Backups[0].Skill != "alpha" || out.Backups[0].Ref != "main" || out.TotalSizeBytes <= 0 {
		t.Fatalf("unexpected BackupsListOutput: %+v", out)
	}
}

func TestCLI_BackupsPrune_AllGuardAndMigrationsIsolation(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	// Seed migration backup that must never be touched.
	migDir := filepath.Join(homeDir, testCmdBackups, "migrations")
	if err := os.MkdirAll(migDir, 0o700); err != nil {
		t.Fatalf("mkdir migrations: %v", err)
	}

	migFile := filepath.Join(migDir, "config-v0-20261217T100000Z.json")
	if err := os.WriteFile(migFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write migration: %v", err)
	}

	seedCLIBackup(t, homeDir, "alpha", t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "body")

	// --keep + --all conflict exits 2.
	code, _, _ := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testFlagKeep, "2", testAllArg}, "")
	if code != ExitUsage {
		t.Fatalf("expected exit %d for --keep + --all, got %d", ExitUsage, code)
	}

	// --all in non-TTY without --yes/--force exits 2 and deletes nothing.
	code, _, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testAllArg}, "")
	if code != ExitUsage || !strings.Contains(stderr, "--yes") {
		t.Fatalf("expected exit %d with --yes hint, got code=%d stderr=%q", ExitUsage, code, stderr)
	}

	// --all --dry-run succeeds without --yes/--force and deletes nothing.
	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testAllArg, testFlagDryRun}, "")
	if code != ExitOK || !strings.Contains(stdout, "[dry-run]") {
		t.Fatalf("expected dry-run exit 0, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	if _, err := os.Stat(migFile); err != nil {
		t.Fatalf("migration backup touched during guard checks: %v", err)
	}
}

func TestCLI_BackupsPrune_AllYesPreservesMigrations(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	migDir := filepath.Join(homeDir, "backups", "migrations")
	if err := os.MkdirAll(migDir, 0o700); err != nil {
		t.Fatalf("mkdir migrations: %v", err)
	}

	migFile := filepath.Join(migDir, "config-v0-20261217T100000Z.json")
	if err := os.WriteFile(migFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write migration: %v", err)
	}

	seedCLIBackup(t, homeDir, testSkillAlpha, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "body")

	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testAllArg, "--yes", testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("prune --all --yes --json exit=%d stderr=%q", code, stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal prune json: %v\nraw: %s", err, stdout)
	}

	if env.Command != "backups prune" || env.DryRun || len(env.Actions) != 1 {
		t.Fatalf("unexpected prune envelope: %+v", env)
	}

	if _, err := os.Stat(migFile); err != nil {
		t.Fatalf("migration backup deleted by prune --all: %v", err)
	}

	remaining, _, err := library.ListBackups(homeDir, "")
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected 0 remaining skill backups on disk, got %d (err=%v)", len(remaining), err)
	}
}

func TestCLI_BackupsPrune_KeepZeroGuardAndAllForce(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	migDir := filepath.Join(homeDir, "backups", "migrations")
	if err := os.MkdirAll(migDir, 0o700); err != nil {
		t.Fatalf("mkdir migrations: %v", err)
	}

	migFile := filepath.Join(migDir, "lock-v0-20261217T100000Z.json")
	if err := os.WriteFile(migFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write migration: %v", err)
	}

	seedCLIBackup(t, homeDir, testSkillAlpha, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "body")

	// --keep 0 in non-TTY without --yes/--force exits 2 and deletes nothing.
	code, _, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testFlagKeep, "0"}, "")
	if code != ExitUsage || !strings.Contains(stderr, "--keep 0 --yes") {
		t.Fatalf("expected exit %d with --keep 0 --yes hint, got code=%d stderr=%q", ExitUsage, code, stderr)
	}

	// --all --force succeeds in non-TTY and preserves backups/migrations/.
	code, _, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testAllArg, testFlagForce}, "")
	if code != ExitOK {
		t.Fatalf("prune --all --force exit=%d stderr=%q", code, stderr)
	}

	if _, err := os.Stat(migFile); err != nil {
		t.Fatalf("migration backup deleted by prune --all --force: %v", err)
	}
}

func TestCLI_Restore_AmbiguousPrefixListsCandidates(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 15, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 17, 10, 16, 0, 0, time.UTC)

	entry := schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}

	seedCLIBackup(t, homeDir, testSkillAlpha, t1, schema.ReasonUpdate, entry, "v1")
	seedCLIBackup(t, homeDir, testSkillAlpha, t2, schema.ReasonUpdate, entry, "v2")

	// Ambiguous --backup prefix exits 2 and lists matching candidates.
	code, _, stderr := runTestCLI(
		t,
		[]string{testFlagHome, homeDir, testCmdRestore, testSkillAlpha, "--backup", "20261217T101"},
		"",
	)
	if code != ExitUsage || !strings.Contains(stderr, "20261217T101500Z") || !strings.Contains(stderr, "20261217T101600Z") {
		t.Fatalf("expected exit %d listing candidates, got code=%d stderr=%q", ExitUsage, code, stderr)
	}
}

func TestCLI_BackupsList_CorruptMetadataExitsRuntime(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	badDir := filepath.Join(library.SkillBackupsDir(homeDir), testSkillAlpha+"-20261217T100000Z")
	if err := os.MkdirAll(badDir, 0o700); err != nil {
		t.Fatalf("mkdir bad backup: %v", err)
	}

	if err := os.WriteFile(filepath.Join(badDir, "lock-entry.json"), []byte(`{"schemaVersion":99}`+"\n"), 0o600); err != nil {
		t.Fatalf("write bad lock-entry.json: %v", err)
	}

	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubList, testJSONArg}, "")
	if code != ExitRuntime {
		t.Fatalf("expected exit %d for unsupported schemaVersion, got %d (stderr=%q)", ExitRuntime, code, stderr)
	}

	var errEnv ErrorEnvelope
	if err := json.Unmarshal([]byte(stdout), &errEnv); err != nil {
		t.Fatalf("unmarshal error envelope: %v\nraw: %s", err, stdout)
	}

	if errEnv.Error.Code != ExitRuntime || !strings.Contains(errEnv.Error.Message, "schemaVersion") {
		t.Fatalf("unexpected error envelope: %+v", errEnv)
	}
}

func TestCLI_Restore_EmptyBackupFlagAndVerboseJSON(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	seedCLIBackup(t, homeDir, testSkillAlpha, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "v1")

	// Explicitly empty --backup "" must exit 2 instead of silently picking latest.
	code, _, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, testSkillAlpha, "--backup", ""}, "")
	if code != ExitUsage || !strings.Contains(stderr, "--backup cannot be empty") {
		t.Fatalf("expected exit %d for empty --backup, got code=%d stderr=%q", ExitUsage, code, stderr)
	}

	// --verbose emits verbose stderr logs and --json includes affected projects count.
	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, testSkillAlpha, testFlagForce, testVerboseFlag, testJSONArg}, "")
	if code != ExitOK {
		t.Fatalf("restore --verbose --json exit=%d stderr=%q", code, stderr)
	}

	if !strings.Contains(stderr, "verbose: restored") {
		t.Fatalf("expected verbose stderr log, got %q", stderr)
	}

	var env MutatingEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("unmarshal restore json: %v", err)
	}

	if len(env.Actions) != 1 || !strings.Contains(env.Actions[0].Detail, "affected projects: 0") {
		t.Fatalf("expected affected projects count in JSON action detail, got %+v", env.Actions)
	}
}

func TestCLI_Backups_SubcommandTyposVerboseAndNilStdin(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Typo with prune flags routes to unknown subcommand with suggestion.
	code, _, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, "prun", testAllArg}, "")
	if code != ExitUsage || !strings.Contains(stderr, "unknown backups subcommand") || !strings.Contains(stderr, "prune") {
		t.Fatalf("expected unknown subcommand suggestion for 'prun --all', got code=%d stderr=%q", code, stderr)
	}

	// Invalid skill token routes to unknown subcommand with suggestion.
	code, _, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, "PRUNE"}, "")
	if code != ExitUsage || !strings.Contains(stderr, "unknown backups subcommand") {
		t.Fatalf("expected unknown subcommand for 'PRUNE', got code=%d stderr=%q", code, stderr)
	}

	// Verbose no-op prune logs to stderr.
	code, _, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testVerboseFlag}, "")
	if code != ExitOK || !strings.Contains(stderr, "verbose: no backups exceeded retention") {
		t.Fatalf("expected verbose no-op stderr log, got code=%d stderr=%q", code, stderr)
	}

	// Nil stdin in TTY picker must cleanly abort (exit 3) rather than panic.
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedCLIBackup(t, homeDir, testSkillAlpha, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "v1")

	var outBuf, errBuf bytes.Buffer

	code = runWithOptions(t.Context(), []string{testFlagHome, homeDir, testCmdRestore}, runOptions{
		stdin:       nil,
		stdout:      &outBuf,
		stderr:      &errBuf,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(false),
		getenv:      emptyEnv,
	})
	if code != ExitFindings || !strings.Contains(errBuf.String(), "Aborted.") {
		t.Fatalf("expected clean abort on nil stdin, got code=%d stderr=%q", code, errBuf.String())
	}
}

func TestCLI_Backups_FlagPresenceEmptyListAndFuzzySuggestion(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubList}, "")
	if code != ExitOK || !strings.Contains(stdout, "No skill backups found.") {
		t.Fatalf("expected empty backups message, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	for _, args := range [][]string{
		{testFlagHome, homeDir, testCmdBackups, backupsSubList, "--all=false"},
		{testFlagHome, homeDir, testCmdBackups, backupsSubList, "--force=false"},
		{testFlagHome, homeDir, testCmdBackups, "prun", "--all=false"},
	} {
		code, _, stderr = runTestCLI(t, args, "")
		if code != ExitUsage {
			t.Fatalf("args %v: expected exit %d, got %d (stderr=%q)", args, ExitUsage, code, stderr)
		}
	}

	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedCLIBackup(t, homeDir, testSkillAlpha, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "body")

	code, stdout, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubList, "alpa"}, "")
	if code != ExitOK || !strings.Contains(stdout, `No backups found for skill "alpa".`) || !strings.Contains(stderr, "Did you mean: alpha?") {
		t.Fatalf("expected empty skill message + fuzzy suggestion, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestCLI_BackupsAndRestore_QuietAndIdenticalDiff(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedCLIBackup(t, homeDir, testSkillAlpha, t1, schema.ReasonUpdate, schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}, "body")

	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubList, testFlagQuiet}, "")
	if code != ExitOK || stdout != "" {
		t.Fatalf("expected empty stdout for list --quiet, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, testSkillAlpha, testFlagForce, testFlagQuiet}, "")
	if code != ExitOK || stdout != "" {
		t.Fatalf("expected empty stdout for restore --quiet, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, testSkillAlpha, testFlagDiff}, "")
	if code != ExitOK || !strings.Contains(stdout, "No differences between current") {
		t.Fatalf("expected no-differences output, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	code, stdout, stderr = runTestCLI(t, []string{testFlagHome, homeDir, testCmdRestore, testSkillAlpha, testFlagDiff, testFlagQuiet}, "")
	if code != ExitOK || stdout != "" {
		t.Fatalf("expected empty stdout for identical --diff --quiet, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestCLI_BackupsPrune_KeepNAndTTYConfirm(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	for i := range 3 {
		ts := base.Add(time.Duration(i) * time.Minute)
		seedCLIBackup(t, homeDir, testSkillAlpha, ts, schema.ReasonUpdate, schema.LockEntry{
			Kind:        schema.KindAuthored,
			ContentHash: testHashV1,
			InstalledAt: ts.Format(time.RFC3339),
			UpdatedAt:   ts.Format(time.RFC3339),
		}, "body")
	}

	code, stdout, stderr := runTestCLI(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testFlagKeep, "2", testFlagQuiet}, "")
	if code != ExitOK || stdout != "" {
		t.Fatalf("expected exit 0 empty stdout for prune --keep 2 --quiet, got code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	recs, _, err := library.ListBackups(homeDir, testSkillAlpha)
	if err != nil || len(recs) != 2 {
		t.Fatalf("expected 2 backups remaining after --keep 2, got %d (err=%v)", len(recs), err)
	}

	code, _, stderr = runTestCLITTY(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testAllArg}, "n\n")
	if code != ExitFindings || !strings.Contains(stderr, "Aborted.") {
		t.Fatalf("expected abort on declined TTY prune --all, got code=%d stderr=%q", code, stderr)
	}

	code, _, stderr = runTestCLITTY(t, []string{testFlagHome, homeDir, testCmdBackups, backupsSubPrune, testFlagKeep, "0"}, "y\n")
	if code != ExitOK {
		t.Fatalf("expected exit 0 on confirmed TTY prune --keep 0, got code=%d stderr=%q", code, stderr)
	}

	recs, _, err = library.ListBackups(homeDir, testSkillAlpha)
	if err != nil || len(recs) != 0 {
		t.Fatalf("expected 0 backups after confirmed TTY prune --keep 0, got %d (err=%v)", len(recs), err)
	}
}

type promptTriggerWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	marker  string
	onMatch func()
	fired   bool
}

func (w *promptTriggerWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	_, _ = w.buf.Write(p)

	shouldFire := !w.fired && strings.Contains(w.buf.String(), w.marker)
	if shouldFire {
		w.fired = true
	}
	w.mu.Unlock()

	if shouldFire && w.onMatch != nil {
		w.onMatch()
	}

	return len(p), nil
}

func (w *promptTriggerWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.buf.String()
}

func TestCLI_Restore_ConcurrentLockDriftExitsFindings(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skill := testSkillAlpha
	t1 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	writeCLISkill(t, library.StoreDir(homeDir), skill, "---\nname: alpha\ndescription: Desc\n---\n\ncurrent\n")

	lf := schema.NewLockFile()
	lf.Skills[skill] = schema.LockEntry{
		Kind:        schema.KindAuthored,
		ContentHash: testHashV1,
		InstalledAt: t1.Format(time.RFC3339),
		UpdatedAt:   t1.Format(time.RFC3339),
	}

	if err := schema.SaveLockFile(library.LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("save initial lockfile: %v", err)
	}

	seedCLIBackup(t, homeDir, skill, t1, schema.ReasonUpdate, lf.Skills[skill], "v1-body")

	pr, pw := io.Pipe()
	defer func() {
		_ = pr.Close()
		_ = pw.Close()
	}()

	var (
		outBuf   bytes.Buffer
		driftErr error
	)

	errWriter := &promptTriggerWriter{
		marker: "[y/N]: ",
		onMatch: func() {
			// Mutate lock.json while restore waits for TTY confirmation, then confirm.
			drifted := schema.NewLockFile()
			drifted.Skills[skill] = schema.LockEntry{
				Kind:        schema.KindAuthored,
				ContentHash: "sha256:drifted",
				InstalledAt: t1.Format(time.RFC3339),
				UpdatedAt:   t1.Add(time.Minute).Format(time.RFC3339),
			}
			driftErr = schema.SaveLockFile(library.LockFilePath(homeDir), drifted)

			go func() {
				_, _ = pw.Write([]byte("y\n"))
				_ = pw.Close()
			}()
		},
	}

	code := runWithOptions(t.Context(), []string{testFlagHome, homeDir, testCmdRestore, skill}, runOptions{
		stdin:       pr,
		stdout:      &outBuf,
		stderr:      errWriter,
		stdinIsTTY:  new(true),
		stdoutIsTTY: new(false),
		getenv:      emptyEnv,
	})
	if driftErr != nil {
		t.Fatalf("save drifted lockfile: %v", driftErr)
	}

	if code != ExitFindings {
		t.Fatalf("expected exit %d on concurrent lock drift, got %d (stderr=%q)", ExitFindings, code, errWriter.String())
	}

	if !strings.Contains(errWriter.String(), "lock.json entry changed") {
		t.Fatalf("expected drift diagnostic on stderr, got %q", errWriter.String())
	}
}
