// File rules.go implements per-skill lint rules and safe local autofixes
// (chmod +x on authored/local scripts with lockfile hash refresh).

package lint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

const skillMDFile = "SKILL.md"

// skillLintInput carries resolved context for linting a single skill.
type skillLintInput struct {
	skillName  string
	storeDir   string
	lockFile   *schema.LockFile
	sources    map[string]schema.SourceEntry
	thresholds resolvedThresholds
}

// skillLintOutcome collects findings, parsed description metadata for overlap
// analysis, and any fixable script targets discovered for one skill.
type skillLintOutcome struct {
	findings        []Finding
	hasDescription  bool
	description     string
	descriptionLine int
	fixTargets      []scriptFixTarget
}

// scriptFixTarget identifies a non-executable shebang script eligible for
// --fix chmod +x.
type scriptFixTarget struct {
	skillName string
	relPath   string
	kind      schema.SkillKind
}

// fixKey uniquely identifies a fixed script finding for marking Fixed: true.
type fixKey struct {
	skill string
	file  string
}

// lintSingleSkill runs all applicable single-skill rules for in.skillName.
func lintSingleSkill(in skillLintInput) (skillLintOutcome, error) {
	if !isSafeStoreEntryName(in.skillName) {
		return skillLintOutcome{}, fmt.Errorf("invalid skill name %q: %w", in.skillName, fsx.ErrPathEscape)
	}

	skillDir := filepath.Join(in.storeDir, in.skillName)

	info, err := os.Stat(skillDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return missingFromStoreOutcome(in), nil
		}

		return skillLintOutcome{}, fmt.Errorf("stat skill %q: %w", in.skillName, err)
	}

	if !info.IsDir() {
		return missingFromStoreOutcome(in), nil
	}

	var out skillLintOutcome

	skillData, exists, err := readSkillMD(skillDir)
	if err != nil {
		return skillLintOutcome{}, fmt.Errorf("read %s for %q: %w", skillMDFile, in.skillName, err)
	}

	if !exists {
		if in.thresholds.activeRules[RuleMissingSkillMD] {
			out.findings = append(out.findings, Finding{
				Skill:    in.skillName,
				Rule:     RuleMissingSkillMD,
				Severity: SeverityError,
				File:     skillMDFile,
				Line:     0,
				Message:  skillMDFile + " is missing from skill directory",
				Hint:     fmt.Sprintf("Create %s with valid YAML frontmatter (name and description).", skillMDFile),
			})
		}
	} else {
		if err := lintSkillMDContent(in, skillDir, skillData, &out); err != nil {
			return skillLintOutcome{}, err
		}
	}

	if in.thresholds.activeRules[RuleScriptNotExecutable] && runtime.GOOS != "windows" {
		scriptFindings, targets, err := checkScriptsExecutable(in.skillName, skillDir, in.lockFile)
		if err != nil {
			return skillLintOutcome{}, err
		}

		out.findings = append(out.findings, scriptFindings...)
		out.fixTargets = append(out.fixTargets, targets...)
	}

	return out, nil
}

// missingFromStoreOutcome produces the missing-from-store finding when active.
func missingFromStoreOutcome(in skillLintInput) skillLintOutcome {
	if !in.thresholds.activeRules[RuleMissingFromStore] {
		return skillLintOutcome{}
	}

	hint := fmt.Sprintf("Run 'ars add <source>' to install %q into the library.", in.skillName)
	if _, hasSource := in.sources[in.skillName]; hasSource {
		hint = "Run 'ars sync --fetch' to install missing project skills from sources."
	}

	return skillLintOutcome{
		findings: []Finding{
			{
				Skill:    in.skillName,
				Rule:     RuleMissingFromStore,
				Severity: SeverityError,
				File:     "",
				Line:     0,
				Message:  fmt.Sprintf("skill %q is missing from the library store", in.skillName),
				Hint:     hint,
			},
		},
	}
}

// readSkillMD reads SKILL.md inside skillDir using root containment. Returns
// (nil, false, nil) when SKILL.md is absent, not a regular file, or escapes the
// skill directory via symlink.
func readSkillMD(skillDir string) ([]byte, bool, error) {
	data, err := fsx.ReadFileContained(skillDir, skillMDFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, fsx.ErrNotRegularFile) || errors.Is(err, fsx.ErrPathEscape) {
			return nil, false, nil
		}

		return nil, false, err
	}

	return data, true, nil
}

// lintSkillMDContent parses SKILL.md and runs frontmatter, field, name,
// description-length, broken-link, and body-too-long rules.
func lintSkillMDContent(in skillLintInput, skillDir string, data []byte, out *skillLintOutcome) error {
	parsed, err := skill.ParseSkillMD(data)
	if err != nil {
		if in.thresholds.activeRules[RuleInvalidFrontmatter] {
			line := 1
			if fmErr, ok := errors.AsType[*skill.FrontmatterError](err); ok && fmErr.Line > 0 {
				line = fmErr.Line
			}

			out.findings = append(out.findings, Finding{
				Skill:    in.skillName,
				Rule:     RuleInvalidFrontmatter,
				Severity: SeverityError,
				File:     skillMDFile,
				Line:     line,
				Message:  fmt.Sprintf("invalid YAML frontmatter: %v", err),
				Hint:     "Add valid YAML frontmatter enclosed by --- fences with name and description fields.",
			})
		}

		return nil
	}

	checkFrontmatterFields(in, parsed, out)

	if in.thresholds.activeRules[RuleBrokenLink] {
		linkFindings, linkErr := checkBrokenLinks(in.skillName, skillDir, parsed.Body, parsed.BodyStartLine)
		if linkErr != nil {
			return linkErr
		}

		out.findings = append(out.findings, linkFindings...)
	}

	if in.thresholds.activeRules[RuleBodyTooLong] {
		bodyLines := countLines(parsed.Body)
		if bodyLines > in.thresholds.maxBodyLines {
			out.findings = append(out.findings, Finding{
				Skill:    in.skillName,
				Rule:     RuleBodyTooLong,
				Severity: SeverityInfo,
				File:     skillMDFile,
				Line:     parsed.BodyStartLine,
				Message:  fmt.Sprintf("body has %d lines (exceeds limit of %d)", bodyLines, in.thresholds.maxBodyLines),
				Hint:     "Move detailed reference material into references/ files to keep SKILL.md concise.",
			})
		}
	}

	return nil
}

// checkFrontmatterFields evaluates missing-field, name-mismatch, and
// description-length rules against parsed frontmatter.
func checkFrontmatterFields(in skillLintInput, parsed skill.ParsedSkill, out *skillLintOutcome) {
	if in.thresholds.activeRules[RuleMissingField] {
		if !parsed.HasName {
			line := max(parsed.NameLine, parsed.FrontmatterStartLine)
			out.findings = append(out.findings, Finding{
				Skill:    in.skillName,
				Rule:     RuleMissingField,
				Severity: SeverityError,
				File:     skillMDFile,
				Line:     line,
				Message:  "required frontmatter field \"name\" is missing",
				Hint:     fmt.Sprintf("Add 'name: %s' to the YAML frontmatter in %s.", in.skillName, skillMDFile),
			})
		}

		if !parsed.HasDescription {
			line := max(parsed.DescriptionLine, parsed.FrontmatterStartLine)
			out.findings = append(out.findings, Finding{
				Skill:    in.skillName,
				Rule:     RuleMissingField,
				Severity: SeverityError,
				File:     skillMDFile,
				Line:     line,
				Message:  "required frontmatter field \"description\" is missing",
				Hint:     fmt.Sprintf("Add a concise 'description:' field to the YAML frontmatter in %s.", skillMDFile),
			})
		}
	}

	if parsed.HasName && in.thresholds.activeRules[RuleNameMismatch] {
		if f, ok := checkNameMismatch(in.skillName, parsed, in.lockFile); ok {
			out.findings = append(out.findings, f)
		}
	}

	if parsed.HasDescription {
		out.hasDescription = true
		out.description = parsed.Description
		out.descriptionLine = parsed.DescriptionLine

		if in.thresholds.activeRules[RuleDescriptionLength] {
			charCount := utf8.RuneCountInString(parsed.Description)
			if charCount > in.thresholds.maxDescriptionChars {
				out.findings = append(out.findings, Finding{
					Skill:    in.skillName,
					Rule:     RuleDescriptionLength,
					Severity: SeverityWarning,
					File:     skillMDFile,
					Line:     parsed.DescriptionLine,
					Message:  fmt.Sprintf("description is %d characters (exceeds limit of %d)", charCount, in.thresholds.maxDescriptionChars),
					Hint:     fmt.Sprintf("Shorten the description to %d characters or fewer.", in.thresholds.maxDescriptionChars),
				})
			}
		}
	}
}

// checkNameMismatch checks frontmatter name syntax and directory-name equality,
// downgrading directory-name mismatch to info only on intentional renames with
// valid identifier syntax.
func checkNameMismatch(skillName string, parsed skill.ParsedSkill, lockFile *schema.LockFile) (Finding, bool) {
	if err := naming.ValidateSkillName(parsed.Name); err != nil {
		return Finding{
			Skill:    skillName,
			Rule:     RuleNameMismatch,
			Severity: SeverityWarning,
			File:     skillMDFile,
			Line:     parsed.NameLine,
			Message:  fmt.Sprintf("frontmatter name %q is not a valid skill identifier: %v", parsed.Name, err),
			Hint:     fmt.Sprintf("Use lowercase letters, digits, and hyphens (e.g. 'name: %s').", skillName),
		}, true
	}

	if parsed.Name == skillName {
		return Finding{}, false
	}

	if entry, ok := lockFile.Skills[skillName]; ok && entry.OriginalName != "" && parsed.Name == entry.OriginalName {
		return Finding{
			Skill:    skillName,
			Rule:     RuleNameMismatch,
			Severity: SeverityInfo,
			File:     skillMDFile,
			Line:     parsed.NameLine,
			Message:  fmt.Sprintf("frontmatter name %q differs from directory %q (intentional rename from %q)", parsed.Name, skillName, entry.OriginalName),
			Hint:     "No action required for intentionally renamed skills.",
		}, true
	}

	return Finding{
		Skill:    skillName,
		Rule:     RuleNameMismatch,
		Severity: SeverityWarning,
		File:     skillMDFile,
		Line:     parsed.NameLine,
		Message:  fmt.Sprintf("frontmatter name %q does not match directory name %q", parsed.Name, skillName),
		Hint:     fmt.Sprintf("Update 'name:' in %s to %q.", skillMDFile, skillName),
	}, true
}

// countLines counts the number of lines in body. Empty body returns 0.
func countLines(body []byte) int {
	if len(body) == 0 {
		return 0
	}

	n := bytes.Count(body, []byte{'\n'})
	if body[len(body)-1] != '\n' {
		n++
	}

	return n
}

// checkScriptsExecutable walks scripts/ inside skillDir using os.Root and
// flags regular files starting with "#!" that lack an execute bit.
func checkScriptsExecutable(skillName, skillDir string, lockFile *schema.LockFile) ([]Finding, []scriptFixTarget, error) {
	root, err := os.OpenRoot(skillDir)
	if err != nil {
		return nil, nil, fmt.Errorf("open skill directory %s: %w", skillDir, err)
	}
	defer func() { _ = root.Close() }()

	ok, err := hasContainedScriptsDir(root)
	if err != nil {
		return nil, nil, fmt.Errorf("stat scripts in %s: %w", skillDir, err)
	}

	if !ok {
		return nil, nil, nil
	}

	entry, hasLock := lockFile.Skills[skillName]
	fixable := hasLock && (entry.Kind == schema.KindAuthored || entry.Kind == schema.KindLocal)

	var (
		findings []Finding
		targets  []scriptFixTarget
	)

	walkErr := fs.WalkDir(root.FS(), "scripts", func(relPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			return nil
		}

		needsExec, err := scriptNeedsExecBit(root, relPath)
		if err != nil {
			return err
		}

		if !needsExec {
			return nil
		}

		hint := scriptExecHint(relPath, entry.Kind, hasLock)
		findings = append(findings, Finding{
			Skill:    skillName,
			Rule:     RuleScriptNotExecutable,
			Severity: SeverityWarning,
			File:     relPath,
			Line:     1,
			Message:  fmt.Sprintf("script %q has a shebang but is not executable", relPath),
			Hint:     hint,
		})

		if fixable {
			targets = append(targets, scriptFixTarget{
				skillName: skillName,
				relPath:   relPath,
				kind:      entry.Kind,
			})
		}

		return nil
	})
	if walkErr != nil {
		return nil, nil, fmt.Errorf("walk scripts in %s: %w", skillDir, walkErr)
	}

	return findings, targets, nil
}

// scriptNeedsExecBit reports whether relPath inside root is a regular file
// starting with "#!" that lacks any POSIX execute permission bit.
func scriptNeedsExecBit(root *os.Root, relPath string) (bool, error) {
	info, err := root.Lstat(relPath)
	if err != nil {
		return false, err
	}

	if !info.Mode().IsRegular() {
		return false, nil
	}

	if info.Mode().Perm()&0o111 != 0 {
		return false, nil
	}

	f, err := root.Open(relPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()

	var hdr [2]byte

	n, readErr := f.Read(hdr[:])
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return false, readErr
	}

	return n == 2 && hdr[0] == '#' && hdr[1] == '!', nil
}

// scriptExecHint returns an actionable hint for script-not-executable based on
// the skill's lock kind.
func scriptExecHint(relPath string, kind schema.SkillKind, hasLock bool) string {
	if !hasLock {
		return fmt.Sprintf("Skill is not recorded in lock.json and is skipped by --fix; run 'chmod +x %s' manually if intended.", relPath)
	}

	if kind == schema.KindGit || kind == schema.KindLinked {
		return fmt.Sprintf("Skipped by --fix for %s skills; run 'chmod +x %s' manually if intended.", kind, relPath)
	}

	return fmt.Sprintf("Run 'ars lint --fix' or 'chmod +x %s'.", relPath)
}

// applyScriptFixes acquires ~/.ars/.lock, sets execute bits on eligible
// authored/local scripts, and refreshes lock.json contentHash for authored and
// sourcePath-less local skills.
func applyScriptFixes(
	ctx context.Context,
	homeDir, storeDir string,
	targets []scriptFixTarget,
	nowFn func() time.Time,
) (fixed map[fixKey]bool, retErr error) {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create home directory %s: %w", homeDir, err)
	}

	lockPath := filepath.Join(homeDir, ".lock")

	lock, err := fsx.AcquireLock(ctx, lockPath, "lint --fix", fsx.DefaultLockTimeout)
	if err != nil {
		return nil, err
	}

	defer func() {
		if unlockErr := lock.Unlock(); unlockErr != nil && retErr == nil {
			retErr = unlockErr
		}
	}()

	lockFilePath := filepath.Join(homeDir, "lock.json")

	lockFile, err := schema.LoadLockFile(lockFilePath)
	if err != nil {
		return nil, fmt.Errorf("reload lockfile: %w", err)
	}

	fixed, rehashSkills, chmodErr := chmodEligibleTargets(storeDir, lockFile, targets)
	if len(rehashSkills) > 0 {
		if refreshErr := refreshLockHashes(lockFilePath, storeDir, lockFile, rehashSkills, nowFn); refreshErr != nil {
			return nil, errors.Join(chmodErr, refreshErr)
		}
	}

	if chmodErr != nil {
		return nil, chmodErr
	}

	return fixed, nil
}

// chmodEligibleTargets applies chmod +x to eligible authored and local targets
// and returns the set of fixed keys and skills whose lock hashes must refresh.
func chmodEligibleTargets(
	storeDir string,
	lockFile *schema.LockFile,
	targets []scriptFixTarget,
) (map[fixKey]bool, map[string]bool, error) {
	fixed := make(map[fixKey]bool)
	rehashSkills := make(map[string]bool)

	for _, target := range targets {
		entry, ok := lockFile.Skills[target.skillName]
		if !ok || !isFixableKind(entry.Kind) {
			continue
		}

		if !isSafeStoreEntryName(target.skillName) {
			return fixed, rehashSkills, fmt.Errorf("invalid skill name %q: %w", target.skillName, fsx.ErrPathEscape)
		}

		skillDir := filepath.Join(storeDir, target.skillName)
		if linfo, lerr := os.Lstat(skillDir); lerr != nil {
			return fixed, rehashSkills, fmt.Errorf("lstat skill %q: %w", target.skillName, lerr)
		} else if linfo.Mode()&os.ModeSymlink != 0 {
			return fixed, rehashSkills, fmt.Errorf("refusing to chmod symlinked skill %q: %w", target.skillName, fsx.ErrPathEscape)
		}

		if err := chmodScriptContained(skillDir, target.relPath); err != nil {
			return fixed, rehashSkills, fmt.Errorf("chmod %s in %q: %w", target.relPath, target.skillName, err)
		}

		fixed[fixKey{skill: target.skillName, file: target.relPath}] = true

		// Refresh contentHash for authored skills and sourcePath-less local
		// skills, leaving local skills with sourcePath untouched so local-edit
		// detection against the upstream source stays accurate.
		if entry.Kind == schema.KindAuthored || (entry.Kind == schema.KindLocal && entry.SourcePath == "") {
			rehashSkills[target.skillName] = true
		}
	}

	return fixed, rehashSkills, nil
}

// isFixableKind reports whether a skill kind is eligible for --fix chmod +x.
func isFixableKind(kind schema.SkillKind) bool {
	return kind == schema.KindAuthored || kind == schema.KindLocal
}

// chmodScriptContained verifies relPath is a regular file contained in
// skillDir and adds execute bits for classes that already have read permission
// (always setting user execute).
func chmodScriptContained(skillDir, relPath string) error {
	root, err := os.OpenRoot(skillDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(relPath)
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", relPath)
	}

	mode := info.Mode().Perm()
	newMode := mode | ((mode & 0o444) >> 2) | 0o100

	return root.Chmod(relPath, newMode)
}

// refreshLockHashes recomputes contentHash and updatedAt for each skill in
// rehashSkills and atomically writes lock.json.
func refreshLockHashes(
	lockFilePath, storeDir string,
	lockFile *schema.LockFile,
	rehashSkills map[string]bool,
	nowFn func() time.Time,
) error {
	stamp := nowFn().UTC().Format(time.RFC3339)

	for skillName := range rehashSkills {
		hash, err := fsx.HashSkillDir(filepath.Join(storeDir, skillName))
		if err != nil {
			return fmt.Errorf("rehash skill %q: %w", skillName, err)
		}

		entry := lockFile.Skills[skillName]
		entry.ContentHash = hash
		entry.UpdatedAt = stamp
		lockFile.Skills[skillName] = entry
	}

	if err := schema.SaveLockFile(lockFilePath, lockFile); err != nil {
		return fmt.Errorf("save lockfile: %w", err)
	}

	return nil
}

// markFixedFindings sets Fixed = true on script-not-executable findings whose
// (skill, file) key is present in fixedKeys.
func markFixedFindings(findings []Finding, fixedKeys map[fixKey]bool) {
	for i := range findings {
		if findings[i].Rule != RuleScriptNotExecutable {
			continue
		}

		if fixedKeys[fixKey{skill: findings[i].Skill, file: findings[i].File}] {
			findings[i].Fixed = true
		}
	}
}

// isSafeStoreEntryName reports whether name is a single non-traversal path
// segment safe to join under storeDir.
func isSafeStoreEntryName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}

	if strings.ContainsAny(name, "/\\") {
		return false
	}

	return filepath.Base(name) == name
}

// hasContainedScriptsDir reports whether scripts/ exists inside root as a
// contained directory, safely returning (false, nil) for missing, non-dir, or
// dangling/escaping symlinks.
func hasContainedScriptsDir(root *os.Root) (bool, error) {
	linfo, err := root.Lstat("scripts")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, err
	}

	if linfo.Mode()&os.ModeSymlink != 0 {
		info, statErr := root.Stat("scripts")

		return statErr == nil && info.IsDir(), nil
	}

	return linfo.IsDir(), nil
}
