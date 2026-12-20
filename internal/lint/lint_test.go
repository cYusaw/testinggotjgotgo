package lint

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const testSkillAlpha = "alpha-skill"

const testOSWindows = "windows"

func setupTestHome(t *testing.T) (string, string) {
	t.Helper()

	homeDir := t.TempDir()
	storeDir := filepath.Join(homeDir, "store")

	if err := os.MkdirAll(storeDir, 0o750); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}

	return homeDir, storeDir
}

func writeTestSkill(t *testing.T, storeDir, name, skillMD string) string {
	t.Helper()

	dir := filepath.Join(storeDir, name)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir skill %s: %v", name, err)
	}

	if skillMD != "" {
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skillMD), 0o600); err != nil {
			t.Fatalf("write SKILL.md: %v", err)
		}
	}

	return dir
}

func TestRenderScaffoldPassesStrictLint(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupTestHome(t)
	writeTestSkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Assists with Go unit tests."))

	res, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{testSkillAlpha},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if len(res.Findings) != 0 || res.HasBlockingFindings(true) {
		t.Fatalf("expected zero findings for RenderScaffold, got %+v", res)
	}
}

func TestLintMissingFromStoreHints(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupTestHome(t)

	res, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{"from-src", "no-src"},
		Sources: map[string]schema.SourceEntry{
			"from-src": {Source: "https://github.com/acme/skills.git"},
		},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if res.ErrorCount != 2 || len(res.Findings) != 2 {
		t.Fatalf("got %+v, want 2 missing-from-store errors", res)
	}

	if !strings.Contains(res.Findings[0].Hint, "ars sync --fetch") {
		t.Errorf("from-src hint = %q, want ars sync --fetch", res.Findings[0].Hint)
	}

	if !strings.Contains(res.Findings[1].Hint, "ars add") {
		t.Errorf("no-src hint = %q, want ars add", res.Findings[1].Hint)
	}
}

func TestLintFrontmatterAndLengthRules(t *testing.T) {
	t.Parallel()

	t.Run("missing-skill-md, invalid-frontmatter, and missing-field", func(t *testing.T) {
		t.Parallel()

		homeDir, storeDir := setupTestHome(t)
		writeTestSkill(t, storeDir, "no-md", "")
		writeTestSkill(t, storeDir, "bad-fm", "no frontmatter here\n")
		writeTestSkill(t, storeDir, "no-fields", "---\nauthor: alice\n---\nBody\n")

		res, err := Run(t.Context(), Options{
			HomeDir: homeDir,
			Skills:  []string{"no-md", "bad-fm", "no-fields"},
		})
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}

		rules := make(map[string]int)
		for _, f := range res.Findings {
			rules[f.Rule]++
		}

		if rules[RuleMissingSkillMD] != 1 || rules[RuleInvalidFrontmatter] != 1 || rules[RuleMissingField] != 2 {
			t.Fatalf("unexpected rule counts: %+v (findings: %+v)", rules, res.Findings)
		}
	})

	t.Run("description-length and body-too-long", func(t *testing.T) {
		t.Parallel()

		homeDir, storeDir := setupTestHome(t)
		longDesc := strings.Repeat("a", 50)
		longBody := strings.Repeat("line\n", 12)
		writeTestSkill(t, storeDir, testSkillAlpha, "---\nname: "+testSkillAlpha+"\ndescription: "+longDesc+"\n---\n"+longBody)

		cfg := schema.NewConfig()
		cfg.Lint = &schema.LintConfig{
			MaxDescriptionChars: new(20),
			MaxBodyLines:        new(10),
		}

		res, err := Run(t.Context(), Options{
			HomeDir: homeDir,
			Skills:  []string{testSkillAlpha},
			Config:  cfg,
		})
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}

		if res.WarningCount != 1 || res.InfoCount != 1 {
			t.Fatalf("got warnings=%d info=%d (%+v), want 1 warning and 1 info", res.WarningCount, res.InfoCount, res.Findings)
		}
	})
}

func TestLintNameMismatchIntentionalRenameVsInvalidSyntax(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupTestHome(t)
	writeTestSkill(t, storeDir, "renamed-valid", "---\nname: original-name\ndescription: Valid intentional rename.\n---\nBody\n")
	writeTestSkill(t, storeDir, "renamed-invalid", "---\nname: Bad_Name\ndescription: Invalid syntax stays warning.\n---\nBody\n")
	writeTestSkill(t, storeDir, "untracked-mismatch", "---\nname: other-name\ndescription: Mismatch without originalName.\n---\nBody\n")

	lf := schema.NewLockFile()
	lf.Skills["renamed-valid"] = schema.LockEntry{Kind: schema.KindGit, OriginalName: "original-name"}
	lf.Skills["renamed-invalid"] = schema.LockEntry{Kind: schema.KindGit, OriginalName: "Bad_Name"}

	res, err := Run(t.Context(), Options{
		HomeDir:         homeDir,
		Skills:          []string{"renamed-valid", "renamed-invalid", "untracked-mismatch"},
		LockFile:        lf,
		SingleSkillMode: true,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	bySkill := make(map[string]Severity)

	for _, f := range res.Findings {
		if f.Rule == RuleNameMismatch {
			bySkill[f.Skill] = f.Severity
		}
	}

	if bySkill["renamed-valid"] != SeverityInfo {
		t.Errorf("renamed-valid severity = %q, want info", bySkill["renamed-valid"])
	}

	if bySkill["renamed-invalid"] != SeverityWarning {
		t.Errorf("renamed-invalid severity = %q, want warning", bySkill["renamed-invalid"])
	}

	if bySkill["untracked-mismatch"] != SeverityWarning {
		t.Errorf("untracked-mismatch severity = %q, want warning", bySkill["untracked-mismatch"])
	}
}

func setupScriptSkillFixture(t *testing.T, storeDir, name string) (string, string) {
	t.Helper()

	dir := writeTestSkill(t, storeDir, name, skill.RenderScaffold(name, "Unique description for "+name+"."))
	scriptsDir := filepath.Join(dir, "scripts")

	if err := os.MkdirAll(scriptsDir, 0o750); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}

	scriptPath := filepath.Join(scriptsDir, "check.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/usr/bin/env bash\necho ok\n"), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}

	hash, err := fsx.HashSkillDir(dir)
	if err != nil {
		t.Fatalf("hash %s: %v", name, err)
	}

	return dir, hash
}

func TestLintScriptFixAndDryRun(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == testOSWindows {
		t.Skip("script-not-executable is skipped on Windows")
	}

	homeDir, storeDir := setupTestHome(t)
	_, hashAuthored := setupScriptSkillFixture(t, storeDir, "s-authored")
	_, hashLocalNoSrc := setupScriptSkillFixture(t, storeDir, "s-local-nosrc")
	_, hashLocalWithSrc := setupScriptSkillFixture(t, storeDir, "s-local-src")
	dirGit, _ := setupScriptSkillFixture(t, storeDir, "s-git")
	dirLinked, _ := setupScriptSkillFixture(t, storeDir, "s-linked")

	lf := schema.NewLockFile()
	lf.Skills["s-authored"] = schema.LockEntry{Kind: schema.KindAuthored, ContentHash: hashAuthored}
	lf.Skills["s-local-nosrc"] = schema.LockEntry{Kind: schema.KindLocal, ContentHash: hashLocalNoSrc}
	lf.Skills["s-local-src"] = schema.LockEntry{Kind: schema.KindLocal, SourcePath: "/tmp/upstream", ContentHash: hashLocalWithSrc}
	lf.Skills["s-git"] = schema.LockEntry{Kind: schema.KindGit, ContentHash: "sha256:git"}
	lf.Skills["s-linked"] = schema.LockEntry{Kind: schema.KindLinked, Path: dirLinked}

	lockPath := filepath.Join(homeDir, "lock.json")
	if err := schema.SaveLockFile(lockPath, lf); err != nil {
		t.Fatalf("save lockfile: %v", err)
	}

	allSkills := []string{"s-authored", "s-local-nosrc", "s-local-src", "s-git", "s-linked"}

	dryRes, err := Run(t.Context(), Options{
		HomeDir:         homeDir,
		Skills:          allSkills,
		Fix:             true,
		DryRun:          true,
		SingleSkillMode: true,
	})
	if err != nil {
		t.Fatalf("dry-run Run() error = %v", err)
	}

	if dryRes.WarningCount != 5 || !dryRes.HasBlockingFindings(true) {
		t.Fatalf("dry-run expected 5 unfixed warnings, got %+v", dryRes)
	}

	if _, statErr := os.Stat(filepath.Join(homeDir, ".lock")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("dry-run must not create .lock file, stat err = %v", statErr)
	}

	fixedNow := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	res, err := Run(t.Context(), Options{
		HomeDir:         homeDir,
		Skills:          allSkills,
		Fix:             true,
		SingleSkillMode: true,
		Now:             func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("fix Run() error = %v", err)
	}

	if len(res.FixTargets) != 3 {
		t.Fatalf("expected 3 eligible FixTargets (authored, local-nosrc, local-src), got %+v", res.FixTargets)
	}

	fixedMap := make(map[ScriptFixTarget]bool, len(res.FixTargets))
	for _, target := range res.FixTargets {
		fixedMap[target] = true
	}

	MarkFixed(&res, fixedMap)

	if res.WarningCount != 2 {
		t.Fatalf("after MarkFixed, WarningCount = %d, want 2 (git + linked); findings=%+v", res.WarningCount, res.Findings)
	}

	_ = lockPath
	_ = hashAuthored
	_ = hashLocalNoSrc
	_ = hashLocalWithSrc
	_ = dirGit
	_ = dirLinked
}

func assertScriptFixResults(t *testing.T, lockPath, hashAuthored, hashLocalNoSrc, hashLocalWithSrc, dirGit, dirLinked string) {
	t.Helper()

	reloaded, err := schema.LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("reload lockfile: %v", err)
	}

	if reloaded.Skills["s-authored"].ContentHash == hashAuthored {
		t.Error("authored contentHash was not refreshed after --fix")
	}

	if reloaded.Skills["s-local-nosrc"].ContentHash == hashLocalNoSrc {
		t.Error("sourcePath-less local contentHash was not refreshed after --fix")
	}

	if reloaded.Skills["s-local-src"].ContentHash != hashLocalWithSrc {
		t.Error("local skill with sourcePath must keep original contentHash untouched")
	}

	for _, dir := range []string{dirGit, dirLinked} {
		info, statErr := os.Stat(filepath.Join(dir, "scripts", "check.sh"))
		if statErr != nil {
			t.Fatalf("stat script: %v", statErr)
		}

		if info.Mode().Perm()&0o111 != 0 {
			t.Errorf("script in %s should not have been chmod +x", dir)
		}
	}
}

func TestLintRuleFiltersAndPrecedence(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupTestHome(t)
	writeTestSkill(t, storeDir, testSkillAlpha, "---\nname: wrong-name\ndescription: Short.\n---\n"+strings.Repeat("x\n", 10))

	cfg := schema.NewConfig()
	cfg.Lint = &schema.LintConfig{
		MaxBodyLines: new(5),
		IgnoreRules:  new([]string{RuleBodyTooLong, RuleNameMismatch}),
	}

	resIgnored, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{testSkillAlpha},
		Config:  cfg,
	})
	if err != nil {
		t.Fatalf("Run(ignored) error = %v", err)
	}

	if len(resIgnored.Findings) != 0 {
		t.Fatalf("expected 0 findings with config ignoreRules, got %+v", resIgnored.Findings)
	}

	resRule, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{testSkillAlpha},
		Config:  cfg,
		Rules:   []string{RuleBodyTooLong},
	})
	if err != nil {
		t.Fatalf("Run(--rule) error = %v", err)
	}

	if len(resRule.Findings) != 1 || resRule.Findings[0].Rule != RuleBodyTooLong {
		t.Fatalf("expected only body-too-long finding, got %+v", resRule.Findings)
	}

	if err := ValidateRuleFilters([]string{RuleBrokenLink}, []string{RuleBodyTooLong}); !errors.Is(err, ErrRuleFilterConflict) {
		t.Errorf("ValidateRuleFilters conflict = %v, want ErrRuleFilterConflict", err)
	}

	err = ValidateRuleFilters([]string{"broken-lnk"}, nil)

	ruleErr, ok := errors.AsType[*UnknownRuleError](err)
	if !ok || len(ruleErr.Suggestions) == 0 || ruleErr.Suggestions[0] != RuleBrokenLink {
		t.Errorf("ValidateRuleFilters unknown = %v, want suggestion %q", err, RuleBrokenLink)
	}
}

func TestLintRunOverlapSingleSkillModeAndIgnore(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupTestHome(t)
	writeTestSkill(t, storeDir, testSkillAlpha, skill.RenderScaffold(testSkillAlpha, "Reviews Go pull requests for concurrency bugs and race conditions."))
	writeTestSkill(t, storeDir, "beta-skill", skill.RenderScaffold("beta-skill", "Reviews Go pull requests for concurrency bugs and data races."))

	res, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{testSkillAlpha, "beta-skill"},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if res.WarningCount != 1 || res.Findings[0].Rule != RuleOverlappingTrigger {
		t.Fatalf("expected 1 overlapping-trigger warning, got %+v", res)
	}

	resSingle, err := Run(t.Context(), Options{
		HomeDir:         homeDir,
		Skills:          []string{testSkillAlpha, "beta-skill"},
		SingleSkillMode: true,
	})
	if err != nil {
		t.Fatalf("Run(SingleSkillMode) error = %v", err)
	}

	if len(resSingle.Findings) != 0 {
		t.Fatalf("SingleSkillMode should skip overlapping-trigger, got %+v", resSingle.Findings)
	}

	resIgnored, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{testSkillAlpha, "beta-skill"},
		Ignore:  []string{RuleOverlappingTrigger},
	})
	if err != nil {
		t.Fatalf("Run(Ignore) error = %v", err)
	}

	if len(resIgnored.Findings) != 0 {
		t.Fatalf("Options.Ignore should suppress overlapping-trigger, got %+v", resIgnored.Findings)
	}
}

func TestLintRunBrokenLinkEdgeCases(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupTestHome(t)
	content := "---\n" +
		"name: " + testSkillAlpha + "\n" +
		"description: Tests broken link edge cases.\n" +
		"---\n" +
		"```code``` see [missing](nope.md)\n" +
		"[![alt](assets/missing.png)](https://example.com)\n"
	writeTestSkill(t, storeDir, testSkillAlpha, content)

	res, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{testSkillAlpha},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if res.ErrorCount != 2 || len(res.Findings) != 2 {
		t.Fatalf("expected 2 broken-link errors, got %+v", res)
	}
}

func TestLintUntrackedScriptHint(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == testOSWindows {
		t.Skip("script-not-executable is skipped on Windows")
	}

	homeDir, storeDir := setupTestHome(t)
	setupScriptSkillFixture(t, storeDir, testSkillAlpha)

	res, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{testSkillAlpha},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if len(res.Findings) != 1 || strings.Contains(res.Findings[0].Hint, "ars lint --fix") {
		t.Fatalf("untracked skill hint should not recommend ars lint --fix, got %+v", res.Findings)
	}
}

func TestLintRunNonRegularAndEscapingSkillMD(t *testing.T) {
	t.Parallel()

	homeDir, storeDir := setupTestHome(t)
	// Skill A has SKILL.md as a directory; Skill B is valid.
	if err := os.MkdirAll(filepath.Join(storeDir, "dir-skill", "SKILL.md"), 0o750); err != nil {
		t.Fatalf("mkdir SKILL.md dir: %v", err)
	}

	writeTestSkill(t, storeDir, "good-skill", skill.RenderScaffold("good-skill", "Valid skill description."))

	// Skill C has an escaping symlink SKILL.md.
	outsideFile := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outsideFile, []byte("---\nname: sym-skill\ndescription: outside\n---\n"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	symDir := filepath.Join(storeDir, "sym-skill")
	if err := os.MkdirAll(symDir, 0o750); err != nil {
		t.Fatalf("mkdir sym-skill: %v", err)
	}

	if err := os.Symlink(outsideFile, filepath.Join(symDir, "SKILL.md")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	res, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{"dir-skill", "good-skill", "sym-skill"},
	})
	if err != nil {
		t.Fatalf("Run() should emit findings rather than aborting: err = %v", err)
	}

	if res.ErrorCount != 2 || len(res.Findings) != 2 {
		t.Fatalf("expected 2 missing-skill-md errors, got %+v", res)
	}

	for _, f := range res.Findings {
		if f.Rule != RuleMissingSkillMD || f.Severity != SeverityError {
			t.Errorf("unexpected finding: %+v", f)
		}
	}
}

func TestLintRejectsPathTraversalSkillName(t *testing.T) {
	t.Parallel()

	homeDir, _ := setupTestHome(t)

	outside := filepath.Join(filepath.Dir(homeDir), "outside_dir")
	if err := os.MkdirAll(filepath.Join(outside, "scripts"), 0o750); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}

	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte(skill.RenderScaffold("outside", "Outside.")), 0o600); err != nil {
		t.Fatalf("write outside SKILL.md: %v", err)
	}

	pwnScript := filepath.Join(outside, "scripts", "pwn.sh")
	if err := os.WriteFile(pwnScript, []byte("#!/usr/bin/env bash\necho pwn\n"), 0o600); err != nil {
		t.Fatalf("write outside script: %v", err)
	}

	relEscape := "../../" + filepath.Base(outside)

	_, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{relEscape},
		Fix:     true,
	})
	if !errors.Is(err, fsx.ErrPathEscape) {
		t.Fatalf("Run(traversal) err = %v, want fsx.ErrPathEscape", err)
	}
}

func TestLintSkipsEscapingTopLevelScriptsSymlink(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == testOSWindows {
		t.Skip("script-not-executable is skipped on Windows")
	}

	homeDir, storeDir := setupTestHome(t)
	skillDir := writeTestSkill(t, storeDir, "esc-scripts", skill.RenderScaffold("esc-scripts", "Escaping scripts test."))
	outside := t.TempDir()

	if err := os.WriteFile(filepath.Join(outside, "run.sh"), []byte("#!/usr/bin/env bash\necho hi\n"), 0o600); err != nil {
		t.Fatalf("write outside script: %v", err)
	}

	if err := os.Symlink(outside, filepath.Join(skillDir, "scripts")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	res, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{"esc-scripts"},
	})
	if err != nil {
		t.Fatalf("Run() should skip escaping scripts symlink without error: err = %v", err)
	}

	if len(res.Findings) != 0 {
		t.Errorf("expected 0 findings, got %+v", res.Findings)
	}
}

func TestLintFixPartialFailureRefreshesChmoddedSkillHash(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == testOSWindows {
		t.Skip("script-not-executable is skipped on Windows")
	}

	homeDir, storeDir := setupTestHome(t)
	setupScriptSkillFixture(t, storeDir, "aaa-good")

	// Second skill is a symlinked directory (refused during --fix chmod).
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, "scripts"), 0o750); err != nil {
		t.Fatalf("mkdir outside scripts: %v", err)
	}

	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte(skill.RenderScaffold("zzz-sym", "Symlinked skill.")), 0o600); err != nil {
		t.Fatalf("write outside SKILL.md: %v", err)
	}

	if err := os.WriteFile(filepath.Join(outside, "scripts", "run.sh"), []byte("#!/usr/bin/env bash\necho hi\n"), 0o600); err != nil {
		t.Fatalf("write outside script: %v", err)
	}

	if err := os.Symlink(outside, filepath.Join(storeDir, "zzz-sym")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	oldHash, err := fsx.HashSkillDir(filepath.Join(storeDir, "aaa-good"))
	if err != nil {
		t.Fatalf("HashSkillDir(old): %v", err)
	}

	lf := schema.NewLockFile()
	lf.Skills["aaa-good"] = schema.LockEntry{Kind: schema.KindAuthored, ContentHash: oldHash}
	lf.Skills["zzz-sym"] = schema.LockEntry{Kind: schema.KindAuthored}

	lockPath := filepath.Join(homeDir, "lock.json")
	if err := schema.SaveLockFile(lockPath, lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	res, err := Run(t.Context(), Options{
		HomeDir: homeDir,
		Skills:  []string{"aaa-good", "zzz-sym"},
	})
	if err != nil {
		t.Fatalf("Run() err = %v, want nil (lint is read-only)", err)
	}

	if len(res.FixTargets) != 2 {
		t.Fatalf("FixTargets = %+v, want 2 candidate targets", res.FixTargets)
	}

	reloaded, err := schema.LoadLockFile(lockPath)
	if err != nil {
		t.Fatalf("LoadLockFile: %v", err)
	}

	if reloaded.Skills["aaa-good"].ContentHash != oldHash {
		t.Fatalf("lint.Run must not mutate lock.json: got %q, want %q", reloaded.Skills["aaa-good"].ContentHash, oldHash)
	}
}
