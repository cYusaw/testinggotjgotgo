// Schema types and atomic JSON persistence for ~/.ars/lock.json and skill
// backup metadata files (backups/skills/<skill>-<ts>/lock-entry.json).
//
// Both LockFile and BackupEntry preserve unknown top-level and per-entry keys,
// validate SkillKind and BackupReason enums on load and save, and enforce
// fail-closed schemaVersion checks with automatic pre-migration backups.

package schema

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
)

// SkillKind identifies how a skill in lock.json is managed.
type SkillKind string

// Valid SkillKind values.
const (
	KindGit      SkillKind = "git"
	KindLocal    SkillKind = "local"
	KindAuthored SkillKind = "authored"
	KindLinked   SkillKind = "linked"
)

// IsValidSkillKind reports whether kind is one of git, local, authored, or linked.
func IsValidSkillKind(kind SkillKind) bool {
	switch kind {
	case KindGit, KindLocal, KindAuthored, KindLinked:
		return true
	default:
		return false
	}
}

// BackupReason identifies why a skill backup was created.
type BackupReason string

// Valid BackupReason values.
const (
	ReasonUpdate        BackupReason = "update"
	ReasonUpdateForce   BackupReason = "update-force"
	ReasonAddForce      BackupReason = "add-force"
	ReasonLinkReplace   BackupReason = "link-replace"
	ReasonImportReplace BackupReason = "import-replace"
	ReasonRemove        BackupReason = "remove"
	ReasonRemoveEdited  BackupReason = "remove-edited"
	ReasonPreRestore    BackupReason = "pre-restore"
)

// IsValidBackupReason reports whether reason is one of the 8 supported backup
// reason values.
func IsValidBackupReason(reason BackupReason) bool {
	switch reason {
	case ReasonUpdate,
		ReasonUpdateForce,
		ReasonAddForce,
		ReasonLinkReplace,
		ReasonImportReplace,
		ReasonRemove,
		ReasonRemoveEdited,
		ReasonPreRestore:
		return true
	default:
		return false
	}
}

// LockEntry describes a single skill entry in ~/.ars/lock.json or inside a
// backup lock-entry.json, preserving unknown nested fields.
type LockEntry struct {
	Kind         SkillKind
	Source       string
	Subpath      string
	Ref          string
	Pinned       bool
	Commit       string
	SourcePath   string
	Path         string
	OriginalName string
	ContentHash  string
	InstalledAt  string
	UpdatedAt    string

	extra map[string]jsontext.Value
}

// Equal reports whether e and other have identical exported fields and
// preserved unknown JSON fields.
func (e LockEntry) Equal(other LockEntry) bool {
	fieldsMatch := e.Kind == other.Kind &&
		e.Source == other.Source &&
		e.Subpath == other.Subpath &&
		e.Ref == other.Ref &&
		e.Pinned == other.Pinned &&
		e.Commit == other.Commit &&
		e.SourcePath == other.SourcePath &&
		e.Path == other.Path &&
		e.OriginalName == other.OriginalName &&
		e.ContentHash == other.ContentHash &&
		e.InstalledAt == other.InstalledAt &&
		e.UpdatedAt == other.UpdatedAt

	return fieldsMatch && maps.EqualFunc(e.extra, other.extra, jsonValuesEqual)
}

// jsonValuesEqual compares two raw JSON values after canonicalizing whitespace
// and object key ordering, falling back to raw byte equality if invalid JSON.
func jsonValuesEqual(a, b jsontext.Value) bool {
	ca := a.Clone()
	cb := b.Clone()

	if ca.Canonicalize() == nil && cb.Canonicalize() == nil {
		return bytes.Equal(ca, cb)
	}

	return bytes.Equal(a, b)
}

// LockFile represents ~/.ars/lock.json.
type LockFile struct {
	SchemaVersion int
	Skills        map[string]LockEntry

	extra map[string]jsontext.Value
}

// BackupEntry represents backups/skills/<skill>-<ts>/lock-entry.json.
type BackupEntry struct {
	SchemaVersion int
	Skill         string
	Reason        BackupReason
	BackedUpAt    string
	Entry         LockEntry

	extra map[string]jsontext.Value
}

// NewLockFile returns an empty v1 LockFile.
func NewLockFile() *LockFile {
	return &LockFile{
		SchemaVersion: CurrentSchemaVersion,
		Skills:        map[string]LockEntry{},
		extra:         map[string]jsontext.Value{},
	}
}

// LoadLockFile reads ~/.ars/lock.json in a single streaming pass. A missing
// file returns an empty v1 LockFile without creating any file on disk.
func LoadLockFile(path string) (*LockFile, error) {
	f, err := os.Open(path) //nolint:gosec // path is a resolved library JSON path
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return NewLockFile(), nil
		}

		return nil, fmt.Errorf("read lock file %s: %w", path, err)
	}

	defer func() { _ = f.Close() }()

	return streamLockFile(path, f)
}

// streamLockFile decodes a lock.json document from r in a single pass,
// validating schemaVersion, skill names, and entry types while preserving
// unknown top-level and per-entry keys lazily.
func streamLockFile(path string, r io.Reader) (*LockFile, error) {
	dec := jsontext.NewDecoder(r)

	tok, err := dec.ReadToken()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: %w: empty file", path, ErrCorruptJSON)
		}

		return nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
	}

	if tok.Kind() != '{' {
		return nil, fmt.Errorf("%s: %w: expected top-level JSON object", path, ErrCorruptJSON)
	}

	lf := &LockFile{
		SchemaVersion: CurrentSchemaVersion,
		Skills:        map[string]LockEntry{},
	}

	seenVersion, versionErr, err := scanLockFileFields(path, dec, lf)
	if err != nil {
		return nil, err
	}

	if err := consumeObjectEndAndEOF(path, dec); err != nil {
		return nil, err
	}

	if !seenVersion {
		return nil, fmt.Errorf("%s: %w: missing %q", path, ErrCorruptJSON, schemaVersionKey)
	}

	if versionErr != nil {
		return nil, versionErr
	}

	return lf, nil
}

// scanLockFileFields streams top-level members of lock.json into lf.
func scanLockFileFields(path string, dec *jsontext.Decoder, lf *LockFile) (bool, error, error) {
	var (
		seenVersion bool
		versionErr  error
	)

	for dec.PeekKind() != '}' {
		keyTok, err := dec.ReadToken()
		if err != nil {
			return false, nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
		}

		switch key := keyTok.String(); key {
		case schemaVersionKey:
			rawVal, err := dec.ReadValue()
			if err != nil {
				return false, nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
			}

			seenVersion = true
			_, versionErr = parseSchemaVersionValue(path, rawVal)
		case "skills":
			if versionErr != nil {
				if err := dec.SkipValue(); err != nil {
					return false, nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
				}

				continue
			}

			skills, err := streamLockSkills(path, dec)
			if err != nil {
				return false, nil, err
			}

			lf.Skills = skills
		default:
			rawVal, err := dec.ReadValue()
			if err != nil {
				return false, nil, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
			}

			if lf.extra == nil {
				lf.extra = map[string]jsontext.Value{}
			}

			lf.extra[key] = bytes.Clone(rawVal)
		}
	}

	return seenVersion, versionErr, nil
}

// SaveLockFile writes lf atomically to path with mode 0600, preserving unknown
// top-level and per-skill keys and emitting {} for an empty skills map.
func SaveLockFile(path string, lf *LockFile) error {
	if lf == nil {
		lf = NewLockFile()
	}

	obj, err := copyCanonicalExtra(lf.extra)
	if err != nil {
		return err
	}

	obj[schemaVersionKey] = CurrentSchemaVersion

	for name := range lf.Skills {
		if err := naming.ValidateSkillName(name); err != nil {
			return fmt.Errorf("save lock file %s: %w: invalid skill name %q: %w", path, ErrCorruptJSON, name, err)
		}
	}

	skillsMap, err := encodeEntryMap(lf.Skills, "lock entry", encodeLockEntry)
	if err != nil {
		return err
	}

	obj["skills"] = skillsMap

	return saveLibraryJSONDocument(
		path,
		"lock file",
		lf.SchemaVersion,
		obj,
	)
}

// LoadBackupEntry reads and validates a backup lock-entry.json file. Unlike
// LoadLockFile, a missing file returns an error wrapping os.ErrNotExist.
func LoadBackupEntry(path string) (*BackupEntry, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open backup entry dir %s: %w", dir, err)
	}

	defer func() { _ = root.Close() }()

	info, err := root.Lstat(base)
	if err != nil {
		return nil, fmt.Errorf("stat backup entry %s: %w", path, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: backup entry %s", fsx.ErrNotRegularFile, path)
	}

	f, err := root.Open(base)
	if err != nil {
		return nil, fmt.Errorf("open backup entry %s: %w", path, err)
	}

	defer func() { _ = f.Close() }()

	openedInfo, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat opened backup entry %s: %w", path, err)
	}

	if !openedInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: backup entry %s", fsx.ErrNotRegularFile, path)
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read backup entry %s: %w", path, err)
	}

	obj, err := decodeJSONObject(path, data)
	if err != nil {
		return nil, err
	}

	_, err = checkSchemaVersion(path, obj)
	if err != nil {
		return nil, err
	}

	be := &BackupEntry{
		SchemaVersion: CurrentSchemaVersion,
		extra:         map[string]jsontext.Value{},
	}

	for key, raw := range obj {
		if err := decodeBackupEntryField(path, key, raw, be); err != nil {
			return nil, err
		}
	}

	if err := validateBackupEntry(path, be); err != nil {
		return nil, err
	}

	return be, nil
}

// validateBackupEntry verifies all required BackupEntry fields and enum values.
func validateBackupEntry(path string, be *BackupEntry) error {
	if be.Skill == "" {
		return fmt.Errorf("%s: %w: missing required field \"skill\"", path, ErrCorruptJSON)
	}

	if err := naming.ValidateSkillName(be.Skill); err != nil {
		return fmt.Errorf("%s: %w: invalid skill name %q: %w", path, ErrCorruptJSON, be.Skill, err)
	}

	if !IsValidBackupReason(be.Reason) {
		return fmt.Errorf("%s: %w: invalid backup reason %q", path, ErrCorruptJSON, be.Reason)
	}

	if be.BackedUpAt == "" {
		return fmt.Errorf("%s: %w: missing required field \"backedUpAt\"", path, ErrCorruptJSON)
	}

	if !IsValidSkillKind(be.Entry.Kind) {
		return fmt.Errorf("%s: %w: invalid backup entry kind %q", path, ErrCorruptJSON, be.Entry.Kind)
	}

	return nil
}

// decodeBackupEntryField decodes a single top-level key of lock-entry.json or
// stores unrecognized keys in be.extra.
func decodeBackupEntryField(path, key string, raw jsontext.Value, be *BackupEntry) error {
	switch key {
	case schemaVersionKey:
		return nil
	case "skill":
		return unmarshalRawValue(path, key, raw, &be.Skill)
	case "reason":
		return unmarshalRawValue(path, key, raw, &be.Reason)
	case "backedUpAt":
		return unmarshalRawValue(path, key, raw, &be.BackedUpAt)
	case "entry":
		entry, err := decodeLockEntry(path+" (entry)", raw)
		if err != nil {
			return err
		}

		be.Entry = entry
	default:
		be.extra[key] = bytes.Clone(raw)
	}

	return nil
}

// SaveBackupEntry validates and writes be atomically to path with mode 0600,
// creating a pre-migration backup under homeDir when upgrading an older
// schemaVersion.
func SaveBackupEntry(path, homeDir string, be *BackupEntry) error {
	if be == nil {
		return errors.New("backup entry is nil")
	}

	onDiskVersion, exists, err := guardWriteVersion(path, be.SchemaVersion)
	if err != nil {
		return err
	}

	if err := validateBackupEntry(path, be); err != nil {
		return err
	}

	data, err := encodeBackupEntryBytes(be)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), libraryDirMode); err != nil {
		return fmt.Errorf("create directory for backup entry %s: %w", path, err)
	}

	if oldVer, needBackup := migrationSourceVersion(onDiskVersion, exists); needBackup {
		backupRoot := homeDir
		if backupRoot == "" {
			backupRoot = filepath.Dir(path)
		}

		if _, err := BackupBeforeMigration(
			backupRoot,
			path,
			oldVer,
			"",
			time.Now(),
		); err != nil {
			return err
		}
	}

	if err := fsx.WriteFileAtomic(path, data, libraryFileMode, false); err != nil {
		return fmt.Errorf("write backup entry %s: %w", path, err)
	}

	return nil
}

// encodeBackupEntryBytes encodes be into deterministic JSON bytes while
// preserving unknown top-level and nested LockEntry keys.
func encodeBackupEntryBytes(be *BackupEntry) ([]byte, error) {
	obj, err := copyCanonicalExtra(be.extra)
	if err != nil {
		return nil, err
	}

	obj[schemaVersionKey] = CurrentSchemaVersion
	obj["skill"] = be.Skill
	obj["reason"] = be.Reason
	obj["backedUpAt"] = be.BackedUpAt

	entryObj, err := encodeLockEntry(be.Entry)
	if err != nil {
		return nil, fmt.Errorf("encode backup entry: %w", err)
	}

	obj["entry"] = entryObj

	return encodeJSONObject(obj)
}

// streamLockSkills streams the top-level "skills" object in lock.json.
func streamLockSkills(path string, dec *jsontext.Decoder) (map[string]LockEntry, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, fmt.Errorf("%s (skills): %w: %w", path, ErrCorruptJSON, err)
	}

	if tok.Kind() != '{' {
		return nil, fmt.Errorf("%s (skills): %w: expected top-level JSON object", path, ErrCorruptJSON)
	}

	skills := map[string]LockEntry{}

	for dec.PeekKind() != '}' {
		nameTok, err := dec.ReadToken()
		if err != nil {
			return nil, fmt.Errorf("%s (skills): %w: %w", path, ErrCorruptJSON, err)
		}

		name := nameTok.String()
		if err := naming.ValidateSkillName(name); err != nil {
			return nil, fmt.Errorf("%s: %w: invalid skill name %q: %w", path, ErrCorruptJSON, name, err)
		}

		entry, err := streamLockEntry(path, name, dec)
		if err != nil {
			return nil, err
		}

		skills[name] = entry
	}

	if _, err := dec.ReadToken(); err != nil {
		return nil, fmt.Errorf("%s (skills): %w: %w", path, ErrCorruptJSON, err)
	}

	return skills, nil
}

// decodeLockEntry decodes a single raw skill entry object and validates its Kind.
func decodeLockEntry(path string, raw jsontext.Value) (LockEntry, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))

	entry, err := streamLockEntry(path, "", dec)
	if err != nil {
		return LockEntry{}, err
	}

	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		if err == nil {
			return LockEntry{}, fmt.Errorf("%s: %w: unexpected trailing data", path, ErrCorruptJSON)
		}

		return LockEntry{}, fmt.Errorf("%s: %w: %w", path, ErrCorruptJSON, err)
	}

	return entry, nil
}

// lockEntryErrorPath formats the error context for a LockEntry only on error
// so the hot decode path avoids per-skill string concatenation.
func lockEntryErrorPath(path, skillName string) string {
	if skillName == "" {
		return path
	}

	return path + " (skills." + skillName + ")"
}

// streamLockEntry decodes a single skill entry object directly from dec tokens,
// allocating entry.extra lazily only when an unknown key is present.
func streamLockEntry(path, skillName string, dec *jsontext.Decoder) (LockEntry, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return LockEntry{}, fmt.Errorf("%s: %w: %w", lockEntryErrorPath(path, skillName), ErrCorruptJSON, err)
	}

	if tok.Kind() != '{' {
		return LockEntry{}, fmt.Errorf("%s: %w: expected top-level JSON object", lockEntryErrorPath(path, skillName), ErrCorruptJSON)
	}

	var entry LockEntry

	for dec.PeekKind() != '}' {
		keyTok, err := dec.ReadToken()
		if err != nil {
			return LockEntry{}, fmt.Errorf("%s: %w: %w", lockEntryErrorPath(path, skillName), ErrCorruptJSON, err)
		}

		if err := streamLockEntryField(path, skillName, keyTok.String(), dec, &entry); err != nil {
			return LockEntry{}, err
		}
	}

	if _, err := dec.ReadToken(); err != nil {
		return LockEntry{}, fmt.Errorf("%s: %w: %w", lockEntryErrorPath(path, skillName), ErrCorruptJSON, err)
	}

	if !IsValidSkillKind(entry.Kind) {
		return LockEntry{}, fmt.Errorf("%s: %w: invalid skill kind %q", lockEntryErrorPath(path, skillName), ErrCorruptJSON, entry.Kind)
	}

	return entry, nil
}

// streamLockEntryField decodes one key of a LockEntry from dec or preserves it
// in entry.extra.
func streamLockEntryField(path, skillName, key string, dec *jsontext.Decoder, entry *LockEntry) error {
	if dst, ok := lockEntryStringField(entry, key); ok {
		val, err := readJSONStringField(path, skillName, key, dec)
		if err != nil {
			return err
		}

		*dst = val

		return nil
	}

	switch key {
	case "kind":
		val, err := readJSONStringField(path, skillName, key, dec)
		if err != nil {
			return err
		}

		entry.Kind = SkillKind(val)

		return nil
	case "pinned":
		val, err := readJSONBoolField(path, skillName, key, dec)
		if err != nil {
			return err
		}

		entry.Pinned = val

		return nil
	default:
		raw, err := dec.ReadValue()
		if err != nil {
			return fmt.Errorf("%s: %w: field %q: %w", lockEntryErrorPath(path, skillName), ErrCorruptJSON, key, err)
		}

		if entry.extra == nil {
			entry.extra = map[string]jsontext.Value{}
		}

		entry.extra[key] = bytes.Clone(raw)

		return nil
	}
}

// lockEntryStringField returns a pointer to the matching string field on entry.
func lockEntryStringField(entry *LockEntry, key string) (*string, bool) {
	switch key {
	case "source":
		return &entry.Source, true
	case "subpath":
		return &entry.Subpath, true
	case "ref":
		return &entry.Ref, true
	case "commit":
		return &entry.Commit, true
	case "sourcePath":
		return &entry.SourcePath, true
	case "path":
		return &entry.Path, true
	case "originalName":
		return &entry.OriginalName, true
	case "contentHash":
		return &entry.ContentHash, true
	case "installedAt":
		return &entry.InstalledAt, true
	case "updatedAt":
		return &entry.UpdatedAt, true
	default:
		return nil, false
	}
}

// readJSONStringField reads a non-null JSON string token from dec.
func readJSONStringField(path, skillName, field string, dec *jsontext.Decoder) (string, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return "", fmt.Errorf("%s: %w: field %q: %w", lockEntryErrorPath(path, skillName), ErrCorruptJSON, field, err)
	}

	if tok.Kind() == 'n' {
		return "", fmt.Errorf("%s: %w: field %q must not be null", lockEntryErrorPath(path, skillName), ErrCorruptJSON, field)
	}

	if tok.Kind() != '"' {
		return "", fmt.Errorf("%s: %w: field %q must be a string", lockEntryErrorPath(path, skillName), ErrCorruptJSON, field)
	}

	return tok.String(), nil
}

// readJSONBoolField reads a non-null JSON boolean token from dec.
func readJSONBoolField(path, skillName, field string, dec *jsontext.Decoder) (bool, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return false, fmt.Errorf("%s: %w: field %q: %w", lockEntryErrorPath(path, skillName), ErrCorruptJSON, field, err)
	}

	switch tok.Kind() {
	case 't', 'f':
		return tok.Bool(), nil
	case 'n':
		return false, fmt.Errorf("%s: %w: field %q must not be null", lockEntryErrorPath(path, skillName), ErrCorruptJSON, field)
	default:
		return false, fmt.Errorf("%s: %w: field %q must be a boolean", lockEntryErrorPath(path, skillName), ErrCorruptJSON, field)
	}
}

// encodeLockEntry validates entry.Kind and serializes non-empty fields alongside
// preserved unknown keys.
func encodeLockEntry(entry LockEntry) (map[string]any, error) {
	if !IsValidSkillKind(entry.Kind) {
		return nil, fmt.Errorf("%w: invalid skill kind %q", ErrCorruptJSON, entry.Kind)
	}

	obj, err := copyCanonicalExtra(entry.extra)
	if err != nil {
		return nil, err
	}

	strFields := []struct {
		key string
		val string
		req bool
	}{
		{key: "kind", val: string(entry.Kind), req: true},
		{key: "source", val: entry.Source},
		{key: "subpath", val: entry.Subpath},
		{key: "ref", val: entry.Ref},
		{key: "commit", val: entry.Commit},
		{key: "sourcePath", val: entry.SourcePath},
		{key: "path", val: entry.Path},
		{key: "originalName", val: entry.OriginalName},
		{key: "contentHash", val: entry.ContentHash},
		{key: "installedAt", val: entry.InstalledAt},
		{key: "updatedAt", val: entry.UpdatedAt},
	}

	for _, f := range strFields {
		if f.req || f.val != "" {
			obj[f.key] = f.val
		}
	}

	// Omit pinned when false so non-git and unpinned entries stay minimal.
	if entry.Pinned {
		obj["pinned"] = true
	}

	return obj, nil
}
