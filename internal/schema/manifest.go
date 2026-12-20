// Schema types, source-URL hardening, and atomic JSON persistence for project
// manifests (<repo>/ars.json).
//
// On load, sources accept either GitHub shorthand strings
// ("owner/repo[/subpath][@ref]") or split objects ({ source, subpath?, ref? });
// on save, sources are always written as normalized split objects while
// preserving unknown top-level and per-source keys. Transport validation
// enforces an explicit allowlist (https://, ssh://, git@host:path, or GitHub
// shorthand) and rejects option injection, credentials, traversal, and git
// rev-spec metacharacters.

package schema

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/sourceurl"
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

	extra map[string]jsontext.Value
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

// CheckManifestWritable verifies that path (if present) is a regular,
// parseable JSON object whose schemaVersion does not exceed CurrentSchemaVersion.
func CheckManifestWritable(path string) error {
	_, _, err := guardWriteVersion(path, CurrentSchemaVersion)

	return err
}

// LoadManifest reads and parses <repo>/ars.json. Unlike library files, a
// missing manifest returns an error wrapping os.ErrNotExist. Symlinks and
// non-regular files are rejected to match SaveManifest's write guard.
func LoadManifest(path string) (*Manifest, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w: refusing to read non-regular file", path, ErrCorruptJSON)
	}

	data, err := os.ReadFile(path) //nolint:gosec // path is a verified regular ars.json path
	if err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}

	obj, err := decodeJSONObject(path, data)
	if err != nil {
		return nil, err
	}

	_, err = checkSchemaVersion(path, obj)
	if err != nil {
		return nil, err
	}

	m := NewManifest()
	for key, raw := range obj {
		if err := decodeManifestField(path, key, raw, m); err != nil {
			return nil, err
		}
	}

	return m, nil
}

// decodeManifestField dispatches one top-level ars.json key to its validator
// and decoder, storing unrecognized keys in m.extra.
func decodeManifestField(path, key string, raw jsontext.Value, m *Manifest) error {
	switch key {
	case schemaVersionKey:
		return nil
	case KeyIgnoreMode:
		return decodeManifestIgnoreMode(path, raw, &m.IgnoreMode)
	case "targets":
		return decodeManifestTargets(path, raw, &m.Targets)
	case profilesFieldKey:
		return decodeValidatedIdentifierSlice(path, key, raw, naming.ValidateProfileName, &m.Profiles)
	case "enabled":
		return decodeValidatedIdentifierSlice(path, key, raw, naming.ValidateSkillName, &m.Enabled)
	case "disabled":
		return decodeValidatedIdentifierSlice(path, key, raw, naming.ValidateSkillName, &m.Disabled)
	case "sources":
		sources, err := decodeManifestSources(path, raw)
		if err != nil {
			return err
		}

		m.Sources = sources
	case "profileSnapshots":
		snapshots, err := decodeProfileSkillMap(path, "profileSnapshots", raw)
		if err != nil {
			return err
		}

		m.ProfileSnapshots = snapshots
	default:
		m.extra[key] = raw
	}

	return nil
}

// decodeManifestIgnoreMode decodes and validates the optional ignoreMode field.
func decodeManifestIgnoreMode(path string, raw jsontext.Value, dst **string) error {
	var mode string
	if err := unmarshalRawValue(path, KeyIgnoreMode, raw, &mode); err != nil {
		return err
	}

	if !IsValidIgnoreMode(mode) {
		return fmt.Errorf(
			"%s: %w: %s %q must be one of exclude, gitignore, none",
			path,
			ErrCorruptJSON,
			KeyIgnoreMode,
			mode,
		)
	}

	*dst = &mode

	return nil
}

// decodeManifestTargets decodes and normalizes the targets string array.
func decodeManifestTargets(path string, raw jsontext.Value, dst *[]string) error {
	items, err := unmarshalStringSlice(path, "targets", raw)
	if err != nil {
		return err
	}

	normalized, err := validateTargetPaths(items)
	if err != nil {
		return fmt.Errorf("%s: %w: targets: %w", path, ErrCorruptJSON, err)
	}

	*dst = normalized

	return nil
}

// decodeValidatedIdentifierSlice decodes a JSON string array, validates every
// element with validate, and stores a sorted, deduplicated slice in dst.
func decodeValidatedIdentifierSlice(
	path string,
	key string,
	raw jsontext.Value,
	validate func(string) error,
	dst *[]string,
) error {
	items, err := unmarshalStringSlice(path, key, raw)
	if err != nil {
		return err
	}

	for _, item := range items {
		if err := validate(item); err != nil {
			return fmt.Errorf("%s: %w: %s: %w", path, ErrCorruptJSON, key, err)
		}
	}

	*dst = normalizeSortedUnique(items)

	return nil
}

// decodeManifestSources decodes the "sources" object, validating each skill
// key and accepting both shorthand strings and split source objects.
func decodeManifestSources(path string, raw jsontext.Value) (map[string]SourceEntry, error) {
	obj, err := decodeJSONObject(path+" (sources)", raw)
	if err != nil {
		return nil, err
	}

	sources := make(map[string]SourceEntry, len(obj))
	for skill, val := range obj {
		if err := naming.ValidateSkillName(skill); err != nil {
			return nil, fmt.Errorf("%s: %w: sources.%s: %w", path, ErrCorruptJSON, skill, err)
		}

		entry, err := decodeSourceEntry(path, skill, val)
		if err != nil {
			return nil, err
		}

		sources[skill] = entry
	}

	return sources, nil
}

// decodeSourceEntry parses a single sources.<skill> value as either a GitHub
// shorthand string or a split source object.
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

// decodeSourceObject decodes a split source object, preserves unknown sibling
// keys, and normalizes/validates the resulting SourceEntry.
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

// wrapSourceURLError wraps a sourceurl validation error with ErrInvalidSource
// so manifest callers can match schema.ErrInvalidSource via errors.Is.
func wrapSourceURLError(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%w: %w", ErrInvalidSource, err)
}

// splitShorthandRef separates an optional "@ref" suffix from a GitHub
// shorthand string, validating the ref and rejecting explicit URL schemes.
func splitShorthandRef(raw string) (string, string, error) {
	if raw == "" || strings.HasPrefix(raw, "-") {
		return "", "", fmt.Errorf("%w: invalid source %q", ErrInvalidSource, raw)
	}

	body, ref, _, err := sourceurl.SplitShorthandRef(raw)
	if err != nil {
		return "", "", wrapSourceURLError(err)
	}

	if sourceurl.HasExplicitScheme(body) {
		return "", "", fmt.Errorf(
			"%w: shorthand string must use owner/repo[/subpath][@ref], got %q",
			ErrInvalidSource,
			raw,
		)
	}

	return strings.TrimRight(body, "/"), ref, nil
}

// ParseSourceShorthand parses a GitHub shorthand string of the form
// "owner/repo[/subpath][@ref]" into a normalized SourceEntry pointing at
// https://github.com/<owner>/<repo>.git.
func ParseSourceShorthand(raw string) (SourceEntry, error) {
	body, ref, err := splitShorthandRef(raw)
	if err != nil {
		return SourceEntry{}, err
	}

	owner, rest, ok := strings.Cut(body, "/")
	if !ok || owner == "" || rest == "" {
		return SourceEntry{}, fmt.Errorf("%w: expected owner/repo[/subpath][@ref], got %q", ErrInvalidSource, raw)
	}

	// Reject dots in owner so scheme-less hostnames (e.g. gitlab.com/org/repo)
	// are not silently rewritten to github.com.
	if strings.Contains(owner, ".") {
		return SourceEntry{}, fmt.Errorf("%w: scheme-less host %q requires explicit https:// or ssh:// scheme", ErrInvalidSource, owner)
	}

	repo, subpath, hasSubpath := strings.Cut(rest, "/")

	if err := wrapSourceURLError(sourceurl.ValidateGitHubSegment("owner", owner)); err != nil {
		return SourceEntry{}, err
	}

	// Trim a single trailing ".git" before checking for ".git" so inputs like
	// "acme/.git.git" cannot sneak past the repository name check.
	repo = sourceurl.TrimGitSuffixFold(repo)
	if strings.EqualFold(repo, ".git") {
		return SourceEntry{}, fmt.Errorf("%w: invalid repo %q", ErrInvalidSource, repo)
	}

	if err := wrapSourceURLError(sourceurl.ValidateGitHubSegment("repo", repo)); err != nil {
		return SourceEntry{}, err
	}

	normSubpath := ""

	if hasSubpath {
		normSubpath, err = sourceurl.ValidateSubpath(subpath)
		if err != nil {
			return SourceEntry{}, wrapSourceURLError(err)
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
// Returns ErrInvalidSource if explicit Subpath or Ref conflicts with values
// parsed from an inline shorthand Source.
func NormalizeSourceEntry(entry SourceEntry) (SourceEntry, error) {
	if entry.Source == "" || strings.HasPrefix(entry.Source, "-") {
		return SourceEntry{}, fmt.Errorf("%w: invalid source %q", ErrInvalidSource, entry.Source)
	}

	if err := wrapSourceURLError(sourceurl.ValidateRef(entry.Ref)); err != nil {
		return SourceEntry{}, err
	}

	normSubpath := ""

	if entry.Subpath != "" {
		var err error

		normSubpath, err = sourceurl.ValidateSubpath(entry.Subpath)
		if err != nil {
			return SourceEntry{}, wrapSourceURLError(err)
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

// normalizeSourceURL enforces the remote transport allowlist (https://, ssh://,
// git@host:path, or GitHub shorthand) and rejects insecure, local, or git ext::
// transports.
func normalizeSourceURL(raw string) (string, string, string, error) {
	lower := strings.ToLower(raw)

	switch {
	case strings.HasPrefix(lower, "http://"),
		strings.HasPrefix(lower, "file://"),
		strings.HasPrefix(lower, "ext::"):
		return "", "", "", fmt.Errorf("%w: disallowed transport in %q", ErrInvalidSource, raw)
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "ssh://"):
		err := sourceurl.ValidateRemoteURL(raw, sourceurl.URLOptions{
			DisallowSkillsSh: true,
		})
		if err != nil {
			return "", "", "", wrapSourceURLError(err)
		}

		return raw, "", "", nil
	case strings.HasPrefix(raw, "git@"):
		err := sourceurl.ValidateSCPURL(raw, sourceurl.SCPOptions{
			SkillsShMessage: fmt.Sprintf("skills.sh host is not allowed in ars.json: %q", raw),
		})
		if err != nil {
			return "", "", "", wrapSourceURLError(err)
		}

		return raw, "", "", nil
	case strings.HasPrefix(raw, "/"),
		strings.HasPrefix(raw, "./"),
		strings.HasPrefix(raw, "../"),
		strings.HasPrefix(raw, "~"):
		return "", "", "", fmt.Errorf("%w: local path is not allowed in ars.json: %q", ErrInvalidSource, raw)
	default:
		if sourceurl.HasExplicitScheme(raw) {
			return "", "", "", fmt.Errorf("%w: unsupported transport scheme in %q", ErrInvalidSource, raw)
		}

		parsed, err := ParseSourceShorthand(raw)
		if err != nil {
			return "", "", "", err
		}

		return parsed.Source, parsed.Subpath, parsed.Ref, nil
	}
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

	onDiskVersion, exists, err := guardWriteVersion(path, m.SchemaVersion)
	if err != nil {
		return err
	}

	obj, err := encodeManifestMap(m)
	if err != nil {
		return err
	}

	data, err := encodeJSONObject(obj)
	if err != nil {
		return err
	}

	if oldVer, needBackup := migrationSourceVersion(onDiskVersion, exists); needBackup {
		projectRoot := filepath.Dir(path)
		if _, err := BackupBeforeMigration(homeDir, path, oldVer, projectRoot, time.Now()); err != nil {
			return err
		}
	}

	// Unlike private library files (0600), ars.json is committed in project
	// repositories, so preserve existing permissions or create with 0644/umask.
	if err := fsx.WriteFileAtomic(path, data, manifestFileMode, true); err != nil {
		return fmt.Errorf("write manifest %s: %w", path, err)
	}

	return nil
}

// encodeManifestMap builds the raw JSON map for m, validating ignoreMode,
// targets, and sources while preserving unknown top-level and per-source keys.
func encodeManifestMap(m *Manifest) (map[string]jsontext.Value, error) {
	obj := cloneExtraMap(m.extra)

	if err := setRawField(obj, schemaVersionKey, CurrentSchemaVersion); err != nil {
		return nil, err
	}

	if m.IgnoreMode != nil {
		if !IsValidIgnoreMode(*m.IgnoreMode) {
			return nil, fmt.Errorf("%w: invalid ignoreMode %q", ErrInvalidConfigVal, *m.IgnoreMode)
		}

		if err := setRawField(obj, KeyIgnoreMode, *m.IgnoreMode); err != nil {
			return nil, err
		}
	}

	if err := encodeManifestSlices(obj, m); err != nil {
		return nil, err
	}

	sourcesMap, err := encodeManifestSources(m.Sources)
	if err != nil {
		return nil, err
	}

	if err := setRawField(obj, "sources", sourcesMap); err != nil {
		return nil, err
	}

	snapshots, err := validateProfileMap(m.ProfileSnapshots)
	if err != nil {
		return nil, err
	}

	if err := setRawField(obj, "profileSnapshots", snapshots); err != nil {
		return nil, err
	}

	return obj, nil
}

// encodeManifestSlices validates and encodes the targets, profiles, enabled,
// and disabled slices of m into obj.
func encodeManifestSlices(obj map[string]jsontext.Value, m *Manifest) error {
	normTargets, err := validateTargetPaths(m.Targets)
	if err != nil {
		return fmt.Errorf("encode targets: %w", err)
	}

	profiles, err := validateIdentifierSlice(profilesFieldKey, m.Profiles, naming.ValidateProfileName)
	if err != nil {
		return err
	}

	enabled, err := validateIdentifierSlice("enabled", m.Enabled, naming.ValidateSkillName)
	if err != nil {
		return err
	}

	disabled, err := validateIdentifierSlice("disabled", m.Disabled, naming.ValidateSkillName)
	if err != nil {
		return err
	}

	sliceFields := []struct {
		key string
		val []string
	}{
		{key: "targets", val: normTargets},
		{key: profilesFieldKey, val: profiles},
		{key: "enabled", val: enabled},
		{key: "disabled", val: disabled},
	}

	for _, f := range sliceFields {
		if err := setRawField(obj, f.key, f.val); err != nil {
			return err
		}
	}

	return nil
}

// validateIdentifierSlice validates every identifier in items and returns a
// sorted, deduplicated copy.
func validateIdentifierSlice(field string, items []string, validate func(string) error) ([]string, error) {
	for _, item := range items {
		if err := validate(item); err != nil {
			return nil, fmt.Errorf("%w: invalid %s identifier %q: %w", ErrInvalidConfigVal, field, item, err)
		}
	}

	return normalizeSortedUnique(items), nil
}

// encodeManifestSources normalizes and encodes every entry in sources in sorted
// skill-name order.
func encodeManifestSources(sources map[string]SourceEntry) (map[string]map[string]jsontext.Value, error) {
	sourcesMap := make(map[string]map[string]jsontext.Value, len(sources))
	for _, skill := range sortedMapKeys(sources) {
		if err := naming.ValidateSkillName(skill); err != nil {
			return nil, fmt.Errorf("%w: invalid sources key %q: %w", ErrInvalidConfigVal, skill, err)
		}

		norm, err := NormalizeSourceEntry(sources[skill])
		if err != nil {
			return nil, fmt.Errorf("encode sources.%s: %w", skill, err)
		}

		entryObj, err := encodeSourceEntry(norm)
		if err != nil {
			return nil, fmt.Errorf("encode sources.%s: %w", skill, err)
		}

		sourcesMap[skill] = entryObj
	}

	return sourcesMap, nil
}

// encodeSourceEntry serializes a normalized SourceEntry as a split object,
// omitting empty subpath/ref fields while retaining preserved unknown keys.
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
