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
	"ars/internal/fsx"
	"ars/internal/naming"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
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

	// migrationTimestamp formats UTC timestamps in migration backup filenames.
	migrationTimestamp = "20060102T150405Z"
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
	ts := now.UTC().Format(migrationTimestamp)
	base := fmt.Sprintf("%s-v%d-%s", stem, oldVersion, ts)

	if projectRoot != "" {
		canon := canonicalizePath(projectRoot)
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
// writes path with mode 0600, and clears the in-memory migration flags.
func saveLibraryJSONDocument(
	path string,
	label string,
	schemaVersion int,
	hasMigration *bool,
	migratedFrom *int,
	obj map[string]jsontext.Value,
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

	if oldVer, needBackup := migrationSourceVersion(*hasMigration, *migratedFrom, onDiskVersion, exists); needBackup {
		if _, err := BackupBeforeMigration(filepath.Dir(path), path, oldVer, "", time.Now()); err != nil {
			return err
		}
	}

	if err := fsx.WriteFileAtomic(path, data, libraryFileMode, false); err != nil {
		return fmt.Errorf("write %s %s: %w", label, path, err)
	}

	*hasMigration = false
	*migratedFrom = 0

	return nil
}

// canonicalizePath resolves p to a clean absolute symlink-free path when
// possible, falling back to filepath.Clean if p does not exist on disk.
func canonicalizePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}

	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return filepath.Clean(abs)
	}

	return filepath.Clean(resolved)
}

// decodeJSONObject parses data as a non-empty top-level JSON object and clones
// each raw field value so retained unknown keys do not pin the full file buffer.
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

	// Clone each slice so retained unknown jsontext.Value entries do not alias
	// or retain the entire raw file byte slice.
	out := make(map[string]jsontext.Value, len(raw))
	for k, v := range raw {
		out[k] = bytes.Clone(v)
	}

	return out, nil
}

// encodeJSONObject recursively canonicalizes nested unknown JSON values and
// marshals obj deterministically with 2-space indentation and a trailing newline.
func encodeJSONObject(obj map[string]jsontext.Value) ([]byte, error) {
	// json.Deterministic(true) sorts map keys at the top level, but does not
	// re-sort keys inside opaque jsontext.Value blobs, so normalize recursively.
	canonical := make(map[string]jsontext.Value, len(obj))
	for k, v := range obj {
		norm, err := canonicalizeRawValue(v)
		if err != nil {
			return nil, fmt.Errorf("canonicalize field %q: %w", k, err)
		}

		canonical[k] = norm
	}

	data, err := json.Marshal(canonical, json.Deterministic(true), jsontext.WithIndent("  "))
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

// marshalRawValue marshals v into a deterministic jsontext.Value.
func marshalRawValue(v any) (jsontext.Value, error) {
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("marshal JSON field: %w", err)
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

	existing, err := os.ReadFile(path) //nolint:gosec // path is a validated regular library or project JSON path
	if err != nil {
		return 0, false, fmt.Errorf("read %s before write: %w", path, err)
	}

	obj, err := decodeJSONObject(path, existing)
	if err != nil {
		return 0, false, err
	}

	onDiskVersion, err := checkSchemaVersion(path, obj)
	if err != nil {
		return 0, false, err
	}

	return onDiskVersion, true, nil
}

// migrationSourceVersion determines whether a pre-migration backup is required
// before writing, checking both the on-disk version (covering direct overwrites
// without a prior Load) and the in-memory migration flag recorded during Load.
func migrationSourceVersion(hasMigration bool, migratedFrom, onDiskVersion int, exists bool) (int, bool) {
	if exists && onDiskVersion < CurrentSchemaVersion {
		return onDiskVersion, true
	}

	if hasMigration && migratedFrom < CurrentSchemaVersion {
		return migratedFrom, true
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

// setRawField marshals v deterministically and stores it under key in obj.
func setRawField(obj map[string]jsontext.Value, key string, v any) error {
	raw, err := marshalRawValue(v)
	if err != nil {
		return fmt.Errorf("encode field %q: %w", key, err)
	}

	obj[key] = raw

	return nil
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
	encode func(V) (map[string]jsontext.Value, error),
) (map[string]map[string]jsontext.Value, error) {
	out := make(map[string]map[string]jsontext.Value, len(entries))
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
