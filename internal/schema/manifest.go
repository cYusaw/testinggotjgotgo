package schema

import (
	"ars/internal/fsx"
	"ars/internal/naming"
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// ErrInvalidSource indicates an ars.json sources entry is malformed or uses a
// disallowed transport scheme.
var ErrInvalidSource = errors.New("invalid manifest source")

// SourceEntry represents a normalized skill source in <repo>/ars.json.
// On read it accepts both GitHub shorthand strings ("owner/repo[/subpath][@ref]")
// and split objects ({ source, subpath?, ref? }); on write it always emits the
// normalized split object while preserving unknown nested keys.
type SourceEntry struct {
	Source  string
	Subpath string
	Ref     string

	extra map[string]jsontext.Value
}

// Manifest represents a project's committed <repo>/ars.json file.
type Manifest struct {
	SchemaVersion    int
	IgnoreMode       *string
	Targets          []string
	Profiles         []string
	Enabled          []string
	Disabled         []string
	Sources          map[string]SourceEntry
	ProfileSnapshots map[string][]string

	extra        map[string]jsontext.Value
	hasMigration bool
	migratedFrom int
}

// NewManifest returns an empty v1 Manifest with non-nil deterministic
// collections.
func NewManifest() *Manifest {
	return &Manifest{
		SchemaVersion:    CurrentSchemaVersion,
		Targets:          []string{},
		Profiles:         []string{},
		Enabled:          []string{},
		Disabled:         []string{},
		Sources:          map[string]SourceEntry{},
		ProfileSnapshots: map[string][]string{},
		extra:            map[string]jsontext.Value{},
	}
}

// LoadManifest reads and parses <repo>/ars.json. Unlike library files, a
// missing manifest returns an error wrapping os.ErrNotExist.
func LoadManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is a resolved ars.json path
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}

	obj, err := decodeJSONObject(path, data)
	if err != nil {
		return nil, err
	}

	version, err := checkSchemaVersion(path, obj)
	if err != nil {
		return nil, err
	}

	m := NewManifest()
	if version < CurrentSchemaVersion {
		m.hasMigration = true
		m.migratedFrom = version
	}

	for key, raw := range obj {
		if err := decodeManifestField(path, key, raw, m); err != nil {
			return nil, err
		}
	}

	return m, nil
}

func decodeManifestField(path, key string, raw jsontext.Value, m *Manifest) error {
	switch key {
	case schemaVersionKey:
		return nil
	case "ignoreMode":
		var mode string
		if err := unmarshalRawValue(path, key, raw, &mode); err != nil {
			return err
		}

		m.IgnoreMode = &mode
	case "targets":
		return decodeManifestTargets(path, raw, &m.Targets)
	case profilesFieldKey:
		return decodeManifestStringSlice(path, key, raw, &m.Profiles)
	case "enabled":
		return decodeManifestStringSlice(path, key, raw, &m.Enabled)
	case "disabled":
		return decodeManifestStringSlice(path, key, raw, &m.Disabled)
	case "sources":
		sources, err := decodeManifestSources(path, raw)
		if err != nil {
			return err
		}

		m.Sources = sources
	case "profileSnapshots":
		snapshots, err := decodeProfileSnapshots(path, raw)
		if err != nil {
			return err
		}

		m.ProfileSnapshots = snapshots
	default:
		m.extra[key] = raw
	}

	return nil
}

func decodeManifestTargets(path string, raw jsontext.Value, dst *[]string) error {
	var items []string
	if err := unmarshalRawValue(path, "targets", raw, &items); err != nil {
		return err
	}

	normalized, err := validateTargetPaths(items)
	if err != nil {
		return fmt.Errorf("%s: %w: targets: %w", path, ErrCorruptJSON, err)
	}

	*dst = normalized

	return nil
}

func decodeManifestStringSlice(path, key string, raw jsontext.Value, dst *[]string) error {
	var items []string
	if err := unmarshalRawValue(path, key, raw, &items); err != nil {
		return err
	}

	*dst = normalizeSortedUnique(items)

	return nil
}

func decodeProfileSnapshots(path string, raw jsontext.Value) (map[string][]string, error) {
	var rawMap map[string][]string
	if err := unmarshalRawValue(path, "profileSnapshots", raw, &rawMap); err != nil {
		return nil, err
	}

	out := make(map[string][]string, len(rawMap))
	for name, skills := range rawMap {
		out[name] = normalizeSortedUnique(skills)
	}

	return out, nil
}

func decodeManifestSources(path string, raw jsontext.Value) (map[string]SourceEntry, error) {
	obj, err := decodeJSONObject(path+" (sources)", raw)
	if err != nil {
		return nil, err
	}

	sources := make(map[string]SourceEntry, len(obj))
	for skill, val := range obj {
		entry, err := decodeSourceEntry(path, skill, val)
		if err != nil {
			return nil, err
		}

		sources[skill] = entry
	}

	return sources, nil
}

func decodeSourceEntry(path, skill string, raw jsontext.Value) (SourceEntry, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return SourceEntry{}, fmt.Errorf("%s: %w: empty source for %q", path, ErrInvalidSource, skill)
	}

	if trimmed[0] == '"' {
		var shorthand string
		if err := unmarshalRawValue(path, "sources."+skill, trimmed, &shorthand); err != nil {
			return SourceEntry{}, err
		}

		entry, err := ParseSourceShorthand(shorthand)
		if err != nil {
			return SourceEntry{}, fmt.Errorf("%s: sources.%s: %w", path, skill, err)
		}

		return entry, nil
	}

	if trimmed[0] == '{' {
		return decodeSourceObject(path, skill, trimmed)
	}

	return SourceEntry{}, fmt.Errorf(
		"%s: %w: sources.%s must be a string or object",
		path,
		ErrCorruptJSON,
		skill,
	)
}

func decodeSourceObject(path, skill string, raw jsontext.Value) (SourceEntry, error) {
	obj, err := decodeJSONObject(path+" (sources."+skill+")", raw)
	if err != nil {
		return SourceEntry{}, err
	}

	entry := SourceEntry{extra: map[string]jsontext.Value{}}

	for key, val := range obj {
		switch key {
		case "source":
			if err := unmarshalRawValue(path, "sources."+skill+".source", val, &entry.Source); err != nil {
				return SourceEntry{}, err
			}
		case "subpath":
			if err := unmarshalRawValue(path, "sources."+skill+".subpath", val, &entry.Subpath); err != nil {
				return SourceEntry{}, err
			}
		case "ref":
			if err := unmarshalRawValue(path, "sources."+skill+".ref", val, &entry.Ref); err != nil {
				return SourceEntry{}, err
			}
		default:
			entry.extra[key] = val
		}
	}

	normalized, err := NormalizeSourceEntry(entry)
	if err != nil {
		return SourceEntry{}, fmt.Errorf("%s: sources.%s: %w", path, skill, err)
	}

	return normalized, nil
}

func splitShorthandRef(raw string) (string, string, error) {
	if raw == "" || strings.HasPrefix(raw, "-") {
		return "", "", fmt.Errorf("%w: invalid source %q", ErrInvalidSource, raw)
	}

	body, ref, hasAt := strings.CutLast(raw, "@")
	if hasAt && ref == "" {
		return "", "", fmt.Errorf("%w: empty ref after '@' in %q", ErrInvalidSource, raw)
	}

	if err := validateSourceRef(ref); err != nil {
		return "", "", err
	}

	if hasExplicitScheme(body) {
		return "", "", fmt.Errorf(
			"%w: shorthand string must use owner/repo[/subpath][@ref], got %q",
			ErrInvalidSource,
			raw,
		)
	}

	return strings.TrimSuffix(body, "/"), ref, nil
}

// ParseSourceShorthand parses a GitHub shorthand string of the form
// "owner/repo[/subpath][@ref]" into a normalized SourceEntry.
func ParseSourceShorthand(raw string) (SourceEntry, error) {
	body, ref, err := splitShorthandRef(raw)
	if err != nil {
		return SourceEntry{}, err
	}

	owner, rest, ok := strings.Cut(body, "/")
	if !ok || owner == "" || rest == "" {
		return SourceEntry{}, fmt.Errorf("%w: expected owner/repo[/subpath][@ref], got %q", ErrInvalidSource, raw)
	}

	if strings.Contains(owner, ".") {
		return SourceEntry{}, fmt.Errorf("%w: scheme-less host %q requires explicit https:// or ssh:// scheme", ErrInvalidSource, owner)
	}

	repo, subpath, hasSubpath := strings.Cut(rest, "/")

	if err := validateGitHubSegment("owner", owner); err != nil {
		return SourceEntry{}, err
	}

	repo = strings.TrimSuffix(repo, ".git")
	if err := validateGitHubSegment("repo", repo); err != nil {
		return SourceEntry{}, err
	}

	normSubpath := ""

	if hasSubpath {
		normSubpath, err = validateSourceSubpath(subpath)
		if err != nil {
			return SourceEntry{}, err
		}
	}

	return SourceEntry{
		Source:  fmt.Sprintf("https://github.com/%s/%s.git", owner, repo),
		Subpath: normSubpath,
		Ref:     ref,
		extra:   map[string]jsontext.Value{},
	}, nil
}

// NormalizeSourceEntry validates and normalizes a SourceEntry, accepting
// https://, ssh://, git@host:path, or GitHub owner/repo shorthand in Source.
func NormalizeSourceEntry(entry SourceEntry) (SourceEntry, error) {
	if entry.Source == "" || strings.HasPrefix(entry.Source, "-") {
		return SourceEntry{}, fmt.Errorf("%w: invalid source %q", ErrInvalidSource, entry.Source)
	}

	if err := validateSourceRef(entry.Ref); err != nil {
		return SourceEntry{}, err
	}

	normSubpath := ""

	if entry.Subpath != "" {
		var err error

		normSubpath, err = validateSourceSubpath(entry.Subpath)
		if err != nil {
			return SourceEntry{}, err
		}
	}

	normSource, extraSubpath, extraRef, err := normalizeSourceURL(entry.Source)
	if err != nil {
		return SourceEntry{}, err
	}

	if normSubpath != "" && extraSubpath != "" && normSubpath != extraSubpath {
		return SourceEntry{}, fmt.Errorf(
			"%w: conflicting subpath %q and inline subpath %q",
			ErrInvalidSource,
			normSubpath,
			extraSubpath,
		)
	}

	if entry.Ref != "" && extraRef != "" && entry.Ref != extraRef {
		return SourceEntry{}, fmt.Errorf(
			"%w: conflicting ref %q and inline ref %q",
			ErrInvalidSource,
			entry.Ref,
			extraRef,
		)
	}

	return SourceEntry{
		Source:  normSource,
		Subpath: cmp.Or(normSubpath, extraSubpath),
		Ref:     cmp.Or(entry.Ref, extraRef),
		extra:   cloneExtraMap(entry.extra),
	}, nil
}

func normalizeSourceURL(raw string) (string, string, string, error) {
	lower := strings.ToLower(raw)

	switch {
	case strings.HasPrefix(lower, "http://"),
		strings.HasPrefix(lower, "file://"),
		strings.HasPrefix(lower, "ext::"):
		return "", "", "", fmt.Errorf("%w: disallowed transport in %q", ErrInvalidSource, raw)
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "ssh://"):
		if err := validateParsedURL(raw); err != nil {
			return "", "", "", err
		}

		return raw, "", "", nil
	case strings.HasPrefix(raw, "git@"):
		if err := validateSCPURL(raw); err != nil {
			return "", "", "", err
		}

		return raw, "", "", nil
	case strings.HasPrefix(raw, "/"),
		strings.HasPrefix(raw, "./"),
		strings.HasPrefix(raw, "../"),
		strings.HasPrefix(raw, "~"):
		return "", "", "", fmt.Errorf("%w: local path is not allowed in ars.json: %q", ErrInvalidSource, raw)
	default:
		if hasExplicitScheme(raw) {
			return "", "", "", fmt.Errorf("%w: unsupported transport scheme in %q", ErrInvalidSource, raw)
		}

		parsed, err := ParseSourceShorthand(raw)
		if err != nil {
			return "", "", "", err
		}

		return parsed.Source, parsed.Subpath, parsed.Ref, nil
	}
}

func hasExplicitScheme(raw string) bool {
	return strings.Contains(raw, "://") || strings.Contains(raw, "::")
}

func validateParsedURL(raw string) error {
	if containsControlOrSpace(raw) {
		return fmt.Errorf("%w: URL contains whitespace or control characters: %q", ErrInvalidSource, raw)
	}

	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: parse URL %q: %w", ErrInvalidSource, raw, err)
	}

	if u.User != nil && strings.HasPrefix(u.User.Username(), "-") {
		return fmt.Errorf("%w: username must not start with '-' in %q", ErrInvalidSource, raw)
	}

	host := u.Hostname()
	if host == "" || strings.HasPrefix(host, "-") || containsControlOrSpace(host) {
		return fmt.Errorf("%w: invalid hostname in %q", ErrInvalidSource, raw)
	}

	if u.Path == "" || u.Path == "/" {
		return fmt.Errorf("%w: missing repository path in %q", ErrInvalidSource, raw)
	}

	return nil
}

func validateSCPURL(raw string) error {
	if containsControlOrSpace(raw) {
		return fmt.Errorf("%w: SCP URL contains whitespace or control characters: %q", ErrInvalidSource, raw)
	}

	rest := strings.TrimPrefix(raw, "git@")

	host, repoPath, ok := strings.Cut(rest, ":")
	if !ok || host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, `/\@`) {
		return fmt.Errorf("%w: invalid git@host:path source %q", ErrInvalidSource, raw)
	}

	if repoPath == "" || repoPath == "/" || hasParentTraversal(repoPath) {
		return fmt.Errorf("%w: invalid repository path in %q", ErrInvalidSource, raw)
	}

	return nil
}

func hasParentTraversal(p string) bool {
	cleaned := strings.ReplaceAll(p, `\`, "/")
	for seg := range strings.SplitSeq(cleaned, "/") {
		if seg == ".." {
			return true
		}
	}

	return false
}

func validateGitHubSegment(label, seg string) error {
	if err := naming.ValidateSkillsShSegment(seg); err != nil {
		return fmt.Errorf("%w: invalid %s %q: %w", ErrInvalidSource, label, seg, err)
	}

	return nil
}

func validateSourceSubpath(subpath string) (string, error) {
	norm, err := naming.NormalizeTargetPath(subpath)
	if err != nil {
		return "", fmt.Errorf("%w: invalid subpath %q: %w", ErrInvalidSource, subpath, err)
	}

	return norm, nil
}

func validateSourceRef(ref string) error {
	if ref == "" {
		return nil
	}

	if strings.HasPrefix(ref, "-") || containsControlOrSpace(ref) {
		return fmt.Errorf("%w: invalid ref %q", ErrInvalidSource, ref)
	}

	return nil
}

func containsControlOrSpace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}

	return false
}

// SaveManifest writes m atomically to path, preserving existing file mode (or
// 0644 masked by umask for new files), keeping collections sorted/deduplicated,
// writing normalized split source objects, and preserving unknown keys.
// When migrating an older schemaVersion, homeDir is used to store the
// pre-migration backup under <homeDir>/backups/migrations/.
func SaveManifest(path, homeDir string, m *Manifest) error {
	if m == nil {
		m = NewManifest()
	}

	if err := guardWriteVersion(path, m.SchemaVersion); err != nil {
		return err
	}

	if m.hasMigration && m.migratedFrom < CurrentSchemaVersion {
		projectRoot := filepath.Dir(path)
		if _, err := BackupBeforeMigration(homeDir, path, m.migratedFrom, projectRoot, time.Now()); err != nil {
			return err
		}

		m.hasMigration = false
		m.migratedFrom = 0
	}

	obj, err := encodeManifestMap(m)
	if err != nil {
		return err
	}

	data, err := encodeJSONObject(obj)
	if err != nil {
		return err
	}

	if err := fsx.WriteFileAtomic(path, data, manifestFileMode, true); err != nil {
		return fmt.Errorf("write manifest %s: %w", path, err)
	}

	return nil
}

func encodeManifestMap(m *Manifest) (map[string]jsontext.Value, error) {
	obj := cloneExtraMap(m.extra)

	if err := setRawField(obj, schemaVersionKey, CurrentSchemaVersion); err != nil {
		return nil, err
	}

	if m.IgnoreMode != nil {
		if err := setRawField(obj, "ignoreMode", *m.IgnoreMode); err != nil {
			return nil, err
		}
	}

	sliceFields := []struct {
		key string
		val []string
	}{
		{key: "targets", val: normalizeSortedUnique(m.Targets)},
		{key: profilesFieldKey, val: normalizeSortedUnique(m.Profiles)},
		{key: "enabled", val: normalizeSortedUnique(m.Enabled)},
		{key: "disabled", val: normalizeSortedUnique(m.Disabled)},
	}

	for _, f := range sliceFields {
		if err := setRawField(obj, f.key, f.val); err != nil {
			return nil, err
		}
	}

	sourcesMap := make(map[string]map[string]jsontext.Value, len(m.Sources))
	for _, skill := range sortedMapKeys(m.Sources) {
		norm, err := NormalizeSourceEntry(m.Sources[skill])
		if err != nil {
			return nil, fmt.Errorf("encode sources.%s: %w", skill, err)
		}

		entryObj, err := encodeSourceEntry(norm)
		if err != nil {
			return nil, fmt.Errorf("encode sources.%s: %w", skill, err)
		}

		sourcesMap[skill] = entryObj
	}

	if err := setRawField(obj, "sources", sourcesMap); err != nil {
		return nil, err
	}

	snapshots := make(map[string][]string, len(m.ProfileSnapshots))
	for name, skills := range m.ProfileSnapshots {
		snapshots[name] = normalizeSortedUnique(skills)
	}

	if err := setRawField(obj, "profileSnapshots", snapshots); err != nil {
		return nil, err
	}

	return obj, nil
}

func encodeSourceEntry(entry SourceEntry) (map[string]jsontext.Value, error) {
	obj := cloneExtraMap(entry.extra)

	if err := setRawField(obj, "source", entry.Source); err != nil {
		return nil, err
	}

	if entry.Subpath != "" {
		if err := setRawField(obj, "subpath", entry.Subpath); err != nil {
			return nil, err
		}
	}

	if entry.Ref != "" {
		if err := setRawField(obj, "ref", entry.Ref); err != nil {
			return nil, err
		}
	}

	return obj, nil
}
