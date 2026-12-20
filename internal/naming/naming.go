// Package naming provides identifier validation, normalization, target path
// canonicalization, backup timestamp parsing/sorting, canonical lint-rule and
// doctor-check ID registries, and Levenshtein-based fuzzy suggestions.
//
// All validators are pure, side-effect-free functions intended to enforce
// consistent naming and path-safety invariants across CLI, schema, and
// filesystem layers.
package naming

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxIdentifierLength is the maximum byte length of a skill or profile name.
	MaxIdentifierLength = 64

	// BackupTimeLayout is the compact UTC ISO-8601 timestamp format used in
	// backup file and directory names (YYYYMMDDTHHMMSSZ).
	BackupTimeLayout = "20060102T150405Z"
)

var (
	// identifierRE matches lowercase ASCII kebab-case identifiers with no
	// leading, trailing, or consecutive hyphens.
	identifierRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

	// targetPathRE restricts normalized relative target paths to safe portable
	// path characters (no whitespace, control chars, or shell metacharacters).
	targetPathRE = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

	// skillsShSegmentRE restricts single path segments from skills.sh URLs or
	// API responses to safe filename characters.
	skillsShSegmentRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

	// backupTimestampRE matches a bare backup timestamp with an optional numeric
	// collision suffix (e.g. 20260412T153000Z or 20260412T153000Z-2).
	backupTimestampRE = regexp.MustCompile(`^(\d{8}T\d{6}Z)(?:-(\d+))?$`)

	// backupDirSuffixRE extracts a trailing -<timestamp>[-<suffix>] from a
	// prefixed backup directory name (e.g. my-skill-20260412T153000Z-2).
	backupDirSuffixRE = regexp.MustCompile(`-(\d{8}T\d{6}Z(?:-\d+)?)$`)

	// BackupDirNameRE matches a canonical "<skill>-<timestamp>" backup directory name.
	BackupDirNameRE = regexp.MustCompile(`^([a-z0-9]+(?:-[a-z0-9]+)*)-(\d{8}T\d{6}Z(?:-\d+)?)$`)

	// BackupSelectorRE matches a backup timestamp selector with an optional numeric suffix.
	BackupSelectorRE = regexp.MustCompile(`^[0-9TZ]+(?:-[0-9]+)?$`)
)

// ValidateSkillName checks that name is a valid lowercase kebab-case skill
// identifier no longer than MaxIdentifierLength bytes.
func ValidateSkillName(name string) error {
	return validateIdentifier("skill", name)
}

// ValidateProfileName checks that name is a valid lowercase kebab-case profile
// identifier no longer than MaxIdentifierLength bytes.
func ValidateProfileName(name string) error {
	return validateIdentifier("profile", name)
}

// validateIdentifier enforces shared length and character-set rules for skill
// and profile identifiers, tagging errors with kind ("skill" or "profile").
func validateIdentifier(kind, name string) error {
	if name == "" {
		return fmt.Errorf("%s name must not be empty", kind)
	}

	if len(name) > MaxIdentifierLength {
		return fmt.Errorf("%s name %q exceeds maximum length of %d characters", kind, name, MaxIdentifierLength)
	}

	if !identifierRE.MatchString(name) {
		return fmt.Errorf("%s name %q must match ^[a-z0-9]+(-[a-z0-9]+)*$", kind, name)
	}

	return nil
}

// NormalizeSkillName converts raw into a valid kebab-case skill identifier.
// Uppercase ASCII letters are lowercased, and runs of non-alphanumeric bytes
// (including non-ASCII UTF-8 bytes) collapse into single hyphens. Leading and
// trailing hyphens are stripped. Returns an error with a --name hint if the
// result is empty or exceeds MaxIdentifierLength.
func NormalizeSkillName(raw string) (string, error) {
	var b strings.Builder

	// Seed prevHyphen=true so leading non-alphanumeric bytes are dropped
	// without needing a separate TrimLeft pass.
	prevHyphen := true

	// Iterate over raw bytes intentionally: only ASCII [A-Za-z0-9] are valid in
	// skill identifiers, so multibyte UTF-8 bytes collapse into hyphens.
	for i := range len(raw) {
		c := raw[i]

		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))

			prevHyphen = false
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			b.WriteByte(c)

			prevHyphen = false
		default:
			if !prevHyphen {
				b.WriteByte('-')

				prevHyphen = true
			}
		}
	}

	normalized := strings.TrimRight(b.String(), "-")
	if normalized == "" {
		return "", fmt.Errorf("cannot normalize %q into a valid skill name", raw)
	}

	if len(normalized) > MaxIdentifierLength {
		return "", fmt.Errorf(
			"normalized skill name %q exceeds %d characters",
			normalized,
			MaxIdentifierLength,
		)
	}

	if err := ValidateSkillName(normalized); err != nil {
		return "", err
	}

	return normalized, nil
}

// NormalizeTargetPath normalizes a project target directory path to POSIX
// separators and validates it against traversal, absolute paths (Unix and
// Windows drive-letter), .git segments (case-insensitive), leading hyphens,
// empty segments, and disallowed characters.
func NormalizeTargetPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("target path must not be empty")
	}

	p := strings.ReplaceAll(raw, `\`, "/")
	if isAbsoluteTarget(p) {
		return "", fmt.Errorf("target path %q must be relative", raw)
	}

	// Strip repeated leading "./" prefixes (e.g. "././.agents/skills") while
	// still letting validateTargetSegments reject inner "." segments.
	for {
		trimmed, ok := strings.CutPrefix(p, "./")
		if !ok {
			break
		}

		p = trimmed
	}

	p = strings.TrimRight(p, "/")
	if p == "" || p == "." {
		return "", fmt.Errorf("target path %q must not be empty", raw)
	}

	if strings.HasPrefix(p, "-") {
		return "", fmt.Errorf("target path %q must not start with '-'", raw)
	}

	if !targetPathRE.MatchString(p) {
		return "", fmt.Errorf("target path %q contains invalid characters (allowed: [A-Za-z0-9._/-])", raw)
	}

	if err := validateTargetSegments(raw, p); err != nil {
		return "", err
	}

	return p, nil
}

// isAbsoluteTarget reports whether a slash-normalized path is rooted on Unix
// ("/...") or Windows ("C:/..." or "C:...").
func isAbsoluteTarget(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}

	// Reject Windows drive-letter paths such as C:/foo or C:foo.
	if len(p) >= 2 && p[1] == ':' && isASCIILetter(p[0]) {
		return true
	}

	return false
}

// isASCIILetter reports whether b is an ASCII letter ('a'-'z' or 'A'-'Z').
func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// validateTargetSegments rejects empty segments (from "//"), relative traversal
// segments ("." or ".."), and case-insensitive ".git" segments anywhere in the
// path so target syncing can never touch repository metadata.
func validateTargetSegments(raw, normalized string) error {
	for seg := range strings.SplitSeq(normalized, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("target path %q contains disallowed segment %q", raw, seg)
		}

		if strings.EqualFold(seg, ".git") {
			return fmt.Errorf("target path %q must not target .git", raw)
		}
	}

	return nil
}

// ValidateSkillsShSegment validates an owner, repo, or skill segment from a
// skills.sh URL or API response against empty values, path traversal ("." or
// ".."), CLI option injection (leading "-"), and disallowed characters.
func ValidateSkillsShSegment(seg string) error {
	if seg == "" {
		return errors.New("skills.sh segment must not be empty")
	}

	if seg == "." || strings.Contains(seg, "..") {
		return fmt.Errorf("skills.sh segment %q must not be '.' or contain '..'", seg)
	}

	if strings.HasPrefix(seg, "-") {
		return fmt.Errorf("skills.sh segment %q must not start with '-'", seg)
	}

	if !skillsShSegmentRE.MatchString(seg) {
		return fmt.Errorf("skills.sh segment %q contains invalid characters", seg)
	}

	return nil
}

// ParseBackupTimestamp parses a backup timestamp of the form
// YYYYMMDDTHHMMSSZ or YYYYMMDDTHHMMSSZ-N, returning the UTC timestamp and
// numeric collision suffix (0 when absent).
func ParseBackupTimestamp(ts string) (time.Time, int, error) {
	matches := backupTimestampRE.FindStringSubmatch(ts)
	if matches == nil {
		return time.Time{}, 0, fmt.Errorf("invalid backup timestamp %q", ts)
	}

	parsed, err := time.Parse(BackupTimeLayout, matches[1])
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("invalid backup timestamp %q: %w", ts, err)
	}

	if matches[2] == "" {
		return parsed, 0, nil
	}

	suffix, err := strconv.Atoi(matches[2])
	if err != nil || suffix < 0 {
		return time.Time{}, 0, fmt.Errorf("invalid backup timestamp suffix in %q", ts)
	}

	return parsed, suffix, nil
}

// CompareBackupDirs compares two backup directory names (or bare timestamps)
// newest-first by (backedUpAt, numericSuffix) descending so "-10" sorts newer
// than "-2". Entries with valid timestamps always sort ahead of unparseable
// names, and ties fall back to lexicographical order for determinism.
func CompareBackupDirs(a, b string) int {
	ta, sa, oka := extractBackupTimestamp(a)
	tb, sb, okb := extractBackupTimestamp(b)

	// Valid timestamped backups always precede unparseable or stray directory
	// entries so callers picking the newest backup never select a non-backup.
	switch {
	case oka && !okb:
		return -1
	case !oka && okb:
		return 1
	case !oka && !okb:
		return cmp.Compare(a, b)
	}

	if !ta.Equal(tb) {
		if ta.After(tb) {
			return -1
		}

		return 1
	}

	if sa != sb {
		return cmp.Compare(sb, sa)
	}

	return cmp.Compare(a, b)
}

// extractBackupTimestamp parses either a bare timestamp or the trailing
// "-<timestamp>[-<suffix>]" portion of a prefixed backup directory name.
func extractBackupTimestamp(name string) (time.Time, int, bool) {
	// Try bare timestamp first before falling back to suffix extraction.
	if t, s, err := ParseBackupTimestamp(name); err == nil {
		return t, s, true
	}

	matches := backupDirSuffixRE.FindStringSubmatch(name)
	if matches == nil {
		return time.Time{}, 0, false
	}

	t, s, err := ParseBackupTimestamp(matches[1])
	if err != nil {
		return time.Time{}, 0, false
	}

	return t, s, true
}

// IsSkillsShHost reports whether host is skills.sh or www.skills.sh
// (case-insensitively, ignoring a trailing DNS root dot).
func IsSkillsShHost(host string) bool {
	trimmed := strings.TrimSuffix(strings.ToLower(host), ".")

	return trimmed == "skills.sh" || trimmed == "www.skills.sh"
}
