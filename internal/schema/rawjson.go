// Package schema implements raw-map JSON persistence, typed overlays,
// schemaVersion guards, migration backups, and configuration operations.
package schema

import (
	"ars/internal/fsx"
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
	schemaVersionKey   = "schemaVersion"
	profilesFieldKey   = "profiles"
	libraryDirMode     = 0o700
	libraryFileMode    = 0o600
	manifestFileMode   = 0o644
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
// collide. Same-second collisions append -2, -3, ... before ".json".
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

	backupPath, err := nextNonCollidingBackupPath(backupDir, base)
	if err != nil {
		return "", err
	}

	if err := fsx.WriteFileAtomic(backupPath, raw, libraryFileMode, false); err != nil {
		return "", fmt.Errorf("write migration backup %s: %w", backupPath, err)
	}

	return backupPath, nil
}

func nextNonCollidingBackupPath(backupDir, base string) (string, error) {
	candidate := filepath.Join(backupDir, base+".json")
	if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
		return candidate, nil
	} else if err != nil {
		return "", fmt.Errorf("stat migration backup %s: %w", candidate, err)
	}

	for suffix := 2; suffix < 10000; suffix++ {
		candidate = filepath.Join(backupDir, fmt.Sprintf("%s-%d.json", base, suffix))
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			return candidate, nil
		} else if err != nil {
			return "", fmt.Errorf("stat migration backup %s: %w", candidate, err)
		}
	}

	return "", fmt.Errorf("exhausted migration backup suffixes for %s", base)
}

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

func saveLibraryJSONDocument(
	path string,
	label string,
	schemaVersion int,
	hasMigration *bool,
	migratedFrom *int,
	obj map[string]jsontext.Value,
) error {
	if err := guardWriteVersion(path, schemaVersion); err != nil {
		return err
	}

	if *hasMigration && *migratedFrom < CurrentSchemaVersion {
		if _, err := BackupBeforeMigration(filepath.Dir(path), path, *migratedFrom, "", time.Now()); err != nil {
			return err
		}

		*hasMigration = false
		*migratedFrom = 0
	}

	data, err := encodeJSONObject(obj)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), libraryDirMode); err != nil {
		return fmt.Errorf("create directory for %s %s: %w", label, path, err)
	}

	if err := fsx.WriteFileAtomic(path, data, libraryFileMode, false); err != nil {
		return fmt.Errorf("write %s %s: %w", label, path, err)
	}

	return nil
}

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

	out := make(map[string]jsontext.Value, len(raw))
	for k, v := range raw {
		out[k] = bytes.Clone(v)
	}

	return out, nil
}

func encodeJSONObject(obj map[string]jsontext.Value) ([]byte, error) {
	if obj == nil {
		obj = map[string]jsontext.Value{}
	}

	data, err := json.Marshal(obj, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return nil, fmt.Errorf("encode JSON object: %w", err)
	}

	data = append(data, '\n')

	return data, nil
}

func marshalRawValue(v any) (jsontext.Value, error) {
	data, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return nil, fmt.Errorf("marshal JSON field: %w", err)
	}

	return jsontext.Value(data), nil
}

func isJSONNull(raw jsontext.Value) bool {
	return raw.Kind() == 'n'
}

func unmarshalRawValue(path, field string, raw jsontext.Value, dst any) error {
	if isJSONNull(raw) {
		return fmt.Errorf("%s: %w: field %q must not be null", path, ErrCorruptJSON, field)
	}

	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%s: %w: field %q: %w", path, ErrCorruptJSON, field, err)
	}

	return nil
}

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

func guardWriteVersion(path string, version int) error {
	if version > CurrentSchemaVersion {
		return &UnsupportedVersionError{
			Path:         path,
			Found:        version,
			MaxSupported: CurrentSchemaVersion,
		}
	}

	existing, err := os.ReadFile(path) //nolint:gosec // path is a validated library or project JSON path
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return fmt.Errorf("read %s before write: %w", path, err)
	}

	if obj, decodeErr := decodeJSONObject(path, existing); decodeErr == nil {
		if _, verErr := checkSchemaVersion(path, obj); errors.Is(verErr, ErrUnsupportedSchemaVersion) {
			return verErr
		}
	}

	return nil
}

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

func setRawField(obj map[string]jsontext.Value, key string, v any) error {
	raw, err := marshalRawValue(v)
	if err != nil {
		return fmt.Errorf("encode field %q: %w", key, err)
	}

	obj[key] = raw

	return nil
}

func normalizeSortedUnique(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}

	cp := slices.Clone(items)
	slices.Sort(cp)

	return slices.Compact(cp)
}

func sortedMapKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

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
