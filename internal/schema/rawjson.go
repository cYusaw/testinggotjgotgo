// Package schema implements raw-map JSON persistence, typed overlays,
// schemaVersion guards, migration backups, and configuration operations for
// ars library files (~/.ars/config.json, lock.json, projects.json, backup
// lock-entry.json) and project manifests (<repo>/ars.json).
//
// Every document type preserves unknown top-level and nested JSON keys on
// round-trip, serializes deterministically with 2-space indentation and sorted
// keys, refuses to read or overwrite documents with a newer schemaVersion, and
// atomically creates non-colliding migration backups before upgrading an older
// schemaVersion on disk.
package schema

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
)

// CurrentSchemaVersion is the maximum JSON schemaVersion supported by this binary.
const CurrentSchemaVersion = 1

const (
	// schemaVersionKey is the required top-level integer version field in every
	// persisted ars JSON document.
	schemaVersionKey = "schemaVersion"

	// profilesFieldKey is the JSON key shared by config.json and ars.json for
	// profile definitions/references.
	profilesFieldKey = "profiles"

	// libraryDirMode restricts private library directories (~/.ars and its
	// subdirectories) to the owning user.
	libraryDirMode = 0o700

	// libraryFileMode restricts private library JSON files (config.json,
	// lock.json, projects.json, and migration backups) to owner read/write.
	libraryFileMode = 0o600

	// manifestFileMode is the default creation mode (subject to umask) for
	// committed project manifests (<repo>/ars.json).
	manifestFileMode = 0o644

	// naming.BackupTimeLayout formats UTC timestamps in migration backup filenames.
)

// ErrUnsupportedSchemaVersion indicates a JSON document has a schemaVersion
// newer than CurrentSchemaVersion.
var ErrUnsupportedSchemaVersion = errors.New("unsupported schema version")

// ErrCorruptJSON indicates a JSON document could not be parsed or violated
// required structural invariants.
var ErrCorruptJSON = errors.New("corrupt JSON document")

// UnsupportedVersionError is returned when a JSON file declares a schemaVersion
// greater than CurrentSchemaVersion.
type UnsupportedVersionError struct {
	Path         string
	Found        int
	MaxSupported int
}

// Error implements the error interface.
func (e *UnsupportedVersionError) Error() string {
	return fmt.Sprintf(
		"%s has schemaVersion %d, but this version of ars supports up to %d; upgrade ars and check 'ars --version'",
		e.Path,
		e.Found,
		e.MaxSupported,
	)
}

// Unwrap returns ErrUnsupportedSchemaVersion for errors.Is matching.
func (*UnsupportedVersionError) Unwrap() error {
	return ErrUnsupportedSchemaVersion
}

// BackupBeforeMigration copies filePath into <homeDir>/backups/migrations/
// using a non-colliding filename before an older schemaVersion is rewritten.
// When projectRoot is non-empty, an 8-character lowercase hex SHA-256 prefix
// of the canonical project root is prepended so multi-project migrations never
// collide. Same-second collisions atomically claim -2, -3, ... before ".json".
func BackupBeforeMigration(
	homeDir string,
	filePath string,
	oldVersion int,
	projectRoot string,
	now time.Time,
) (string, error) {
	if homeDir == "" {
		return "", errors.New("migration backup requires a non-empty home directory")
	}

	raw, err := os.ReadFile(filePath) //nolint:gosec // filePath is a validated library or project JSON path
	if err != nil {
		return "", fmt.Errorf("read %s for migration backup: %w", filePath, err)
	}

	stem := strings.TrimSuffix(filepath.Base(filePath), ".json")
	ts := now.UTC().Format(naming.BackupTimeLayout)
	base := fmt.Sprintf("%s-v%d-%s", stem, oldVersion, ts)

	if projectRoot != "" {
		canon := fsx.CanonicalPath(projectRoot)
		sum := sha256.Sum256([]byte(canon))
		prefix := hex.EncodeToString(sum[:4])
		base = fmt.Sprintf("%s-%s", prefix, base)
	}

	backupDir := filepath.Join(homeDir, "backups", "migrations")
	if err := os.MkdirAll(backupDir, libraryDirMode); err != nil {
		return "", fmt.Errorf("create migration backup directory %s: %w", backupDir, err)
	}

	return writeExclusiveBackup(backupDir, base, raw)
}

// writeExclusiveBackup writes raw to a same-directory temp file, fsyncs it,
// and publishes it via os.Link to the first unoccupied candidate path so
// concurrent migrations in the same second cannot clobber each other.
func writeExclusiveBackup(backupDir, base string, raw []byte) (string, error) {
	tmpFile, err := os.CreateTemp(backupDir, "."+base+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("create temp migration backup in %s: %w", backupDir, err)
	}

	tmpPath := tmpFile.Name()
	cleanup := true

	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := writeAndSyncTemp(tmpFile, raw); err != nil {
		return "", fmt.Errorf("write temp migration backup %s: %w", tmpPath, err)
	}

	// Publish with os.Link rather than os.Rename because Link fails atomically
	// with os.ErrExist if another process already claimed the candidate name.
	for suffix := 1; suffix < 10000; suffix++ {
		name := base + ".json"
		if suffix > 1 {
			name = fmt.Sprintf("%s-%d.json", base, suffix)
		}

		candidate := filepath.Join(backupDir, name)
		if err := os.Link(tmpPath, candidate); err == nil {
			cleanup = false
			_ = os.Remove(tmpPath)

			return candidate, nil
		} else if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("publish migration backup %s: %w", candidate, err)
		}
	}

	return "", fmt.Errorf("exhausted migration backup suffixes for %s", base)
}

// writeAndSyncTemp enforces owner-only permissions, writes data, fsyncs, and
// closes f so the file is durable before being linked into place.
func writeAndSyncTemp(f *os.File, data []byte) error {
	if err := f.Chmod(libraryFileMode); err != nil {
		_ = f.Close()

		return fmt.Errorf("chmod temp file: %w", err)
	}

	if _, err := f.Write(data); err != nil {
		_ = f.Close()

		return fmt.Errorf("write temp file: %w", err)
	}

	if err := f.Sync(); err != nil {
		_ = f.Close()

		return fmt.Errorf("sync temp file: %w", err)
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	return nil
}

// loadOptionalJSONDocument reads a library JSON file that may not exist yet.
// When the file is absent, it returns (nil, CurrentSchemaVersion, false, nil)
// without creating any directories or files.
func loadOptionalJSONDocument(path, label string) (map[string]jsontext.Value, int, bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is a resolved library JSON path
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, CurrentSchemaVersion, false, nil
		}

		return nil, 0, false, fmt.Errorf("read %s %s: %w", label, path, err)
	}

	obj, err := decodeJSONObject(path, data)
	if err != nil {
		return nil, 0, false, err
	}

	version, err := checkSchemaVersion(path, obj)
	if err != nil {
		return nil, 0, false, err
	}

	return obj, version, true, nil
}

// saveLibraryJSONDocument validates version guards, encodes obj canonically,
// creates a migration backup when upgrading an older schemaVersion, atomically
// writes path with mode 0600.
func saveLibraryJSONDocument(
	path string,
	label string,
	schemaVersion int,
	obj map[string]any,
) error {
	onDiskVersion, exists, err := guardWriteVersion(path, schemaVersion)
	if err != nil {
		return err
	}

	data, err := encodeJSONObject(obj)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), libraryDirMode); err != nil {
		return fmt.Errorf("create directory for %s %s: %w", label, path, err)
	}

	if oldVer, needBackup := migrationSourceVersion(onDiskVersion, exists); needBackup {
		if _, err := BackupBeforeMigration(filepath.Dir(path), path, oldVer, "", time.Now()); err != nil {
			return err
		}
	}

	if err := fsx.WriteFileAtomic(path, data, libraryFileMode, false); err != nil {
		return fmt.Errorf("write %s %s: %w", label, path, err)
	}

	return nil
}

// decodeJSONObject parses data as a non-empty top-level JSON object. Callers
// that retain unknown jsontext.Value entries in extra must clone those values
// so they do not pin the full file buffer.
func decodeJSONObject(path string, data []byte) (map[string]jsontext.Value, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%s: %w: empty file", path, ErrCorruptJSON)
	}

	if trimmed[0] != '{' {
		return nil, fmt.Errorf("%s: %w: expected top-level JSON object", path, ErrCorruptJSON)
	}

	var raw map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
	}

	if raw == nil {
		return nil, fmt.Errorf("%s: %w: expected top-level JSON object", path, ErrCorruptJSON)
	}

	return raw, nil
}

// encodeJSONObject marshals obj deterministically in a single pass with
// 2-space indentation and a trailing newline. Unknown jsontext.Value entries
// copied via copyCanonicalExtra are already canonicalized.
func encodeJSONObject(obj map[string]any) ([]byte, error) {
	data, err := json.Marshal(obj, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return nil, fmt.Errorf("encode JSON object: %w", err)
	}

	data = append(data, '\n')

	return data, nil
}

// canonicalizeRawValue recursively sorts object keys inside raw JSON values
// (objects and arrays) while cloning primitive values unchanged.
func canonicalizeRawValue(raw jsontext.Value) (jsontext.Value, error) {
	kind := raw.Kind()
	if kind == '{' {
		return canonicalizeRawObject(raw)
	}

	if kind == '[' {
		return canonicalizeRawArray(raw)
	}

	return bytes.Clone(raw), nil
}

// canonicalizeRawObject decodes a raw JSON object, canonicalizes its nested
// values, and re-encodes it with deterministic key ordering.
func canonicalizeRawObject(raw jsontext.Value) (jsontext.Value, error) {
	var m map[string]jsontext.Value
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode nested object: %w", err)
	}

	for k, v := range m {
		norm, err := canonicalizeRawValue(v)
		if err != nil {
			return nil, err
		}

		m[k] = norm
	}

	data, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("encode nested object: %w", err)
	}

	return jsontext.Value(data), nil
}

// canonicalizeRawArray decodes a raw JSON array, canonicalizes any nested
// objects or arrays inside it, and re-encodes it deterministically.
func canonicalizeRawArray(raw jsontext.Value) (jsontext.Value, error) {
	var arr []jsontext.Value
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, fmt.Errorf("decode nested array: %w", err)
	}

	for i, elem := range arr {
		norm, err := canonicalizeRawValue(elem)
		if err != nil {
			return nil, err
		}

		arr[i] = norm
	}

	data, err := json.Marshal(arr, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("encode nested array: %w", err)
	}

	return jsontext.Value(data), nil
}

// isJSONNull reports whether raw holds the JSON literal null.
func isJSONNull(raw jsontext.Value) bool {
	return raw.Kind() == 'n'
}

// unmarshalRawValue decodes raw into dst, rejecting explicit JSON null values
// as ErrCorruptJSON so null cannot silently reset typed fields.
func unmarshalRawValue(path, field string, raw jsontext.Value, dst any) error {
	if isJSONNull(raw) {
		return fmt.Errorf("%s: %w: field %q must not be null", path, ErrCorruptJSON, field)
	}

	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: %w: field %q: %w", path, ErrCorruptJSON, field, err)
	}

	return nil
}

// unmarshalStringSlice strictly decodes raw as a JSON array of non-null
// strings, rejecting null arrays, non-arrays, and null or non-string elements.
func unmarshalStringSlice(path, field string, raw jsontext.Value) ([]string, error) {
	if isJSONNull(raw) {
		return nil, fmt.Errorf("%s: %w: field %q must not be null", path, ErrCorruptJSON, field)
	}

	if raw.Kind() != '[' {
		return nil, fmt.Errorf("%s: %w: field %q must be an array", path, ErrCorruptJSON, field)
	}

	var elems []jsontext.Value
	if err := json.Unmarshal(raw, &elems); err != nil {
		return nil, fmt.Errorf("%s: %w: field %q: %w", path, ErrCorruptJSON, field, err)
	}

	out := make([]string, 0, len(elems))
	for i, elem := range elems {
		if isJSONNull(elem) || elem.Kind() != '"' {
			return nil, fmt.Errorf("%s: %w: field %q[%d] must be a string", path, ErrCorruptJSON, field, i)
		}

		var s string
		if err := json.Unmarshal(elem, &s); err != nil {
			return nil, fmt.Errorf("%s: %w: field %q[%d]: %w", path, ErrCorruptJSON, field, i, err)
		}

		out = append(out, s)
	}

	return out, nil
}

// checkSchemaVersion extracts and validates the required integer schemaVersion
// field. Missing, null, non-integer, or negative values return ErrCorruptJSON;
// versions greater than CurrentSchemaVersion return *UnsupportedVersionError.
func checkSchemaVersion(path string, obj map[string]jsontext.Value) (int, error) {
	raw, ok := obj[schemaVersionKey]
	if !ok {
		return 0, fmt.Errorf("%s: %w: missing %q", path, ErrCorruptJSON, schemaVersionKey)
	}

	return parseSchemaVersionValue(path, raw)
}

// parseSchemaVersionValue validates a raw JSON value for schemaVersion.
func parseSchemaVersionValue(path string, raw jsontext.Value) (int, error) {
	if isJSONNull(raw) {
		return 0, fmt.Errorf("%s: %w: %q must not be null", path, ErrCorruptJSON, schemaVersionKey)
	}

	var version int
	if err := json.Unmarshal(raw, &version); err != nil {
		return 0, fmt.Errorf("%s: %w: invalid %q: %w", path, ErrCorruptJSON, schemaVersionKey, err)
	}

	if version < 0 {
		return 0, fmt.Errorf("%s: %w: negative %q %d", path, ErrCorruptJSON, schemaVersionKey, version)
	}

	if version > CurrentSchemaVersion {
		return 0, &UnsupportedVersionError{
			Path:         path,
			Found:        version,
			MaxSupported: CurrentSchemaVersion,
		}
	}

	return version, nil
}

// guardWriteVersion enforces fail-closed schema checks before any write. It
// validates both the in-memory version and any existing file on disk (refusing
// to overwrite symlinks, non-regular files, corrupt JSON, or newer schema
// versions), returning the on-disk version and whether the file existed.
func guardWriteVersion(path string, version int) (int, bool, error) {
	if version < 0 {
		return 0, false, fmt.Errorf("%s: %w: negative %q %d", path, ErrCorruptJSON, schemaVersionKey, version)
	}

	if version > CurrentSchemaVersion {
		return 0, false, &UnsupportedVersionError{
			Path:         path,
			Found:        version,
			MaxSupported: CurrentSchemaVersion,
		}
	}

	// Use Lstat rather than Stat so a symlink at the target path is rejected
	// instead of silently followed or overwritten.
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, false, nil
		}

		return 0, false, fmt.Errorf("stat %s before write: %w", path, err)
	}

	if !info.Mode().IsRegular() {
		return 0, false, fmt.Errorf("%s: %w: refusing to overwrite non-regular file", path, ErrCorruptJSON)
	}

	f, err := os.Open(path) //nolint:gosec // path is a validated regular library or project JSON path
	if err != nil {
		return 0, false, fmt.Errorf("read %s before write: %w", path, err)
	}

	defer func() { _ = f.Close() }()

	onDiskVersion, err := streamSchemaVersion(path, f)
	if err != nil {
		return 0, false, err
	}

	return onDiskVersion, true, nil
}

// streamSchemaVersion streams a top-level JSON object from r, validating its
// syntax (including duplicate keys and trailing data) and extracting
// schemaVersion without allocating copies of unrelated top-level values.
func streamSchemaVersion(path string, r io.Reader) (int, error) {
	dec := jsontext.NewDecoder(r)

	tok, err := dec.ReadToken()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return 0, fmt.Errorf("%s: %w: empty file", path, ErrCorruptJSON)
		}

		return 0, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
	}

	if tok.Kind() != '{' {
		return 0, fmt.Errorf("%s: %w: expected top-level JSON object", path, ErrCorruptJSON)
	}

	version, seenVersion, versionErr, err := scanTopLevelSchemaVersion(path, dec)
	if err != nil {
		return 0, err
	}

	if err := consumeObjectEndAndEOF(path, dec); err != nil {
		return 0, err
	}

	if !seenVersion {
		return 0, fmt.Errorf("%s: %w: missing %q", path, ErrCorruptJSON, schemaVersionKey)
	}

	if versionErr != nil {
		return 0, versionErr
	}

	return version, nil
}

// scanTopLevelSchemaVersion scans top-level object fields, parsing
// schemaVersion and skipping all other values without allocating copies.
func scanTopLevelSchemaVersion(path string, dec *jsontext.Decoder) (int, bool, error, error) {
	var (
		version     int
		seenVersion bool
		versionErr  error
	)

	for dec.PeekKind() != '}' {
		keyTok, err := dec.ReadToken()
		if err != nil {
			return 0, false, nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
		}

		if keyTok.String() == schemaVersionKey {
			rawVal, err := dec.ReadValue()
			if err != nil {
				return 0, false, nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
			}

			seenVersion = true
			version, versionErr = parseSchemaVersionValue(path, rawVal)

			continue
		}

		if err := dec.SkipValue(); err != nil {
			return 0, false, nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
		}
	}

	return version, seenVersion, versionErr, nil
}

// consumeObjectEndAndEOF reads the closing '}' of a top-level object and
// ensures no trailing tokens follow.
func consumeObjectEndAndEOF(path string, dec *jsontext.Decoder) error {
	if _, err := dec.ReadToken(); err != nil {
		return fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
	}

	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("%s: %w: unexpected trailing data", path, ErrCorruptJSON)
		}

		return fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
	}

	return nil
}

// migrationSourceVersion determines whether a pre-migration backup is required
// before writing by checking whether the target file exists on disk at an
// older schema version.
func migrationSourceVersion(onDiskVersion int, exists bool) (int, bool) {
	if exists && onDiskVersion < CurrentSchemaVersion {
		return onDiskVersion, true
	}

	return 0, false
}

// cloneExtraMap returns a deep copy of src's raw JSON field map (always
// non-nil) so encoding never mutates the caller's preserved unknown fields.
func cloneExtraMap(src map[string]jsontext.Value) map[string]jsontext.Value {
	if len(src) == 0 {
		return map[string]jsontext.Value{}
	}

	out := make(map[string]jsontext.Value, len(src))
	for k, v := range src {
		out[k] = bytes.Clone(v)
	}

	return out
}

// copyCanonicalExtra copies preserved unknown JSON values from src into a
// non-nil map[string]any, recursively canonicalizing only those raw values so
// nested unknown objects keep deterministic key ordering.
func copyCanonicalExtra(src map[string]jsontext.Value) (map[string]any, error) {
	if len(src) == 0 {
		return map[string]any{}, nil
	}

	out := make(map[string]any, len(src))
	for k, v := range src {
		norm, err := canonicalizeRawValue(v)
		if err != nil {
			return nil, fmt.Errorf("canonicalize field %q: %w", k, err)
		}

		out[k] = norm
	}

	return out, nil
}

// normalizeSortedUnique returns a sorted, deduplicated copy of items. Empty
// inputs return a non-nil empty slice so JSON marshaling emits [] instead of null.
func normalizeSortedUnique(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}

	cp := slices.Clone(items)
	slices.Sort(cp)

	return slices.Compact(cp)
}

// sortedMapKeys returns the keys of m in lexicographical order.
func sortedMapKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// encodeEntryMap encodes a string-keyed map of entries in sorted key order,
// returning a non-nil map so empty collections serialize as {}.
func encodeEntryMap[V any](
	entries map[string]V,
	label string,
	encode func(V) (map[string]any, error),
) (map[string]map[string]any, error) {
	out := make(map[string]map[string]any, len(entries))
	for _, key := range sortedMapKeys(entries) {
		entryObj, err := encode(entries[key])
		if err != nil {
			return nil, fmt.Errorf("encode %s %q: %w", label, key, err)
		}

		out[key] = entryObj
	}

	return out, nil
}

// decodeProfileSkillMap decodes a map of profile names to skill name slices
// (used for config.json profiles and ars.json profileSnapshots), validating
// every profile and skill identifier and sorting/deduplicating each skill list.
func decodeProfileSkillMap(path, field string, raw jsontext.Value) (map[string][]string, error) {
	obj, err := decodeJSONObject(path+" ("+field+")", raw)
	if err != nil {
		return nil, err
	}

	out := make(map[string][]string, len(obj))
	for name, val := range obj {
		if err := naming.ValidateProfileName(name); err != nil {
			return nil, fmt.Errorf("%s: %w: %s.%s: %w", path, ErrCorruptJSON, field, name, err)
		}

		skills, err := unmarshalStringSlice(path, field+"."+name, val)
		if err != nil {
			return nil, err
		}

		for _, skill := range skills {
			if err := naming.ValidateSkillName(skill); err != nil {
				return nil, fmt.Errorf("%s: %w: %s.%s: %w", path, ErrCorruptJSON, field, name, err)
			}
		}

		out[name] = normalizeSortedUnique(skills)
	}

	return out, nil
}
