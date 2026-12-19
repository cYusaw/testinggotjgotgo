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

// LoadLockFile reads ~/.ars/lock.json. A missing file returns an empty v1
// LockFile without creating any file on disk.
func LoadLockFile(path string) (*LockFile, error) {
	obj, _, exists, err := loadOptionalJSONDocument(path, "lock file")
	if err != nil {
		return nil, err
	}

	lf := NewLockFile()
	if !exists {
		return lf, nil
	}

	for key, raw := range obj {
		switch key {
		case schemaVersionKey:
			continue
		case "skills":
			skills, err := decodeLockSkills(path, raw)
			if err != nil {
				return nil, err
			}

			lf.Skills = skills
		default:
			lf.extra[key] = raw
		}
	}

	return lf, nil
}

// SaveLockFile writes lf atomically to path with mode 0600, preserving unknown
// top-level and per-skill keys and emitting {} for an empty skills map.
func SaveLockFile(path string, lf *LockFile) error {
	if lf == nil {
		lf = NewLockFile()
	}

	obj := cloneExtraMap(lf.extra)
	if err := setRawField(obj, schemaVersionKey, CurrentSchemaVersion); err != nil {
		return err
	}

	for name := range lf.Skills {
		if err := naming.ValidateSkillName(name); err != nil {
			return fmt.Errorf("save lock file %s: %w: invalid skill name %q: %w", path, ErrCorruptJSON, name, err)
		}
	}

	skillsMap, err := encodeEntryMap(lf.Skills, "lock entry", encodeLockEntry)
	if err != nil {
		return err
	}

	if err := setRawField(obj, "skills", skillsMap); err != nil {
		return err
	}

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
		be.extra[key] = raw
	}

	return nil
}

// SaveBackupEntry validates and writes be atomically to path with mode 0600,
// creating a pre-migration backup when upgrading an older schemaVersion.
func SaveBackupEntry(path string, be *BackupEntry) error {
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
		if _, err := BackupBeforeMigration(
			backupEntryHomeDir(path),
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
	obj := cloneExtraMap(be.extra)
	if err := setRawField(obj, schemaVersionKey, CurrentSchemaVersion); err != nil {
		return nil, err
	}

	if err := setRawField(obj, "skill", be.Skill); err != nil {
		return nil, err
	}

	if err := setRawField(obj, "reason", be.Reason); err != nil {
		return nil, err
	}

	if err := setRawField(obj, "backedUpAt", be.BackedUpAt); err != nil {
		return nil, err
	}

	entryObj, err := encodeLockEntry(be.Entry)
	if err != nil {
		return nil, fmt.Errorf("encode backup entry: %w", err)
	}

	if err := setRawField(obj, "entry", entryObj); err != nil {
		return nil, err
	}

	return encodeJSONObject(obj)
}

// backupEntryHomeDir derives the ars home directory from a lock-entry.json
// path so migration backups land in <homeDir>/backups/migrations/. Falls back
// to filepath.Dir(path) for standalone or test paths outside the standard tree.
func backupEntryHomeDir(path string) string {
	// Standard layout: <homeDir>/backups/skills/<skill>-<ts>/lock-entry.json.
	backupsDir := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	if filepath.Base(backupsDir) == "backups" {
		return filepath.Dir(backupsDir)
	}

	return filepath.Dir(path)
}

// decodeLockSkills decodes the top-level "skills" map in lock.json.
func decodeLockSkills(path string, raw jsontext.Value) (map[string]LockEntry, error) {
	obj, err := decodeJSONObject(path+" (skills)", raw)
	if err != nil {
		return nil, err
	}

	skills := make(map[string]LockEntry, len(obj))
	for name, entryRaw := range obj {
		if err := naming.ValidateSkillName(name); err != nil {
			return nil, fmt.Errorf("%s: %w: invalid skill name %q: %w", path, ErrCorruptJSON, name, err)
		}

		entry, err := decodeLockEntry(path+" (skills."+name+")", entryRaw)
		if err != nil {
			return nil, err
		}

		skills[name] = entry
	}

	return skills, nil
}

// decodeLockEntry decodes a single skill entry object and validates its Kind.
func decodeLockEntry(path string, raw jsontext.Value) (LockEntry, error) {
	obj, err := decodeJSONObject(path, raw)
	if err != nil {
		return LockEntry{}, err
	}

	entry := LockEntry{extra: map[string]jsontext.Value{}}

	for key, val := range obj {
		if err := decodeLockEntryField(path, key, val, &entry); err != nil {
			return LockEntry{}, err
		}
	}

	if !IsValidSkillKind(entry.Kind) {
		return LockEntry{}, fmt.Errorf("%s: %w: invalid skill kind %q", path, ErrCorruptJSON, entry.Kind)
	}

	return entry, nil
}

// decodeLockEntryField decodes one key of a LockEntry or preserves it in extra.
func decodeLockEntryField(path, key string, val jsontext.Value, entry *LockEntry) error {
	switch key {
	case "kind":
		return unmarshalRawValue(path, key, val, &entry.Kind)
	case "source":
		return unmarshalRawValue(path, key, val, &entry.Source)
	case "subpath":
		return unmarshalRawValue(path, key, val, &entry.Subpath)
	case "ref":
		return unmarshalRawValue(path, key, val, &entry.Ref)
	case "pinned":
		return unmarshalRawValue(path, key, val, &entry.Pinned)
	case "commit":
		return unmarshalRawValue(path, key, val, &entry.Commit)
	case "sourcePath":
		return unmarshalRawValue(path, key, val, &entry.SourcePath)
	case "path":
		return unmarshalRawValue(path, key, val, &entry.Path)
	case "originalName":
		return unmarshalRawValue(path, key, val, &entry.OriginalName)
	case "contentHash":
		return unmarshalRawValue(path, key, val, &entry.ContentHash)
	case "installedAt":
		return unmarshalRawValue(path, key, val, &entry.InstalledAt)
	case "updatedAt":
		return unmarshalRawValue(path, key, val, &entry.UpdatedAt)
	default:
		entry.extra[key] = val

		return nil
	}
}

// encodeLockEntry validates entry.Kind and serializes non-empty fields alongside
// preserved unknown keys.
func encodeLockEntry(entry LockEntry) (map[string]jsontext.Value, error) {
	if !IsValidSkillKind(entry.Kind) {
		return nil, fmt.Errorf("%w: invalid skill kind %q", ErrCorruptJSON, entry.Kind)
	}

	obj := cloneExtraMap(entry.extra)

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
			if err := setRawField(obj, f.key, f.val); err != nil {
				return nil, err
			}
		}
	}

	// Omit pinned when false so non-git and unpinned entries stay minimal.
	if entry.Pinned {
		if err := setRawField(obj, "pinned", true); err != nil {
			return nil, err
		}
	}

	return obj, nil
}
