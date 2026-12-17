package schema

import (
	"ars/internal/fsx"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// LockFile represents ~/.ars/lock.json.
type LockFile struct {
	SchemaVersion int
	Skills        map[string]LockEntry

	extra        map[string]jsontext.Value
	hasMigration bool
	migratedFrom int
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
	obj, version, exists, err := loadOptionalJSONDocument(path, "lock file")
	if err != nil {
		return nil, err
	}

	lf := NewLockFile()
	if !exists {
		return lf, nil
	}

	if version < CurrentSchemaVersion {
		lf.hasMigration = true
		lf.migratedFrom = version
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
		&lf.hasMigration,
		&lf.migratedFrom,
		obj,
	)
}

// LoadBackupEntry reads a backup lock-entry.json file.
func LoadBackupEntry(path string) (*BackupEntry, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is a resolved lock-entry.json path
	if err != nil {
		return nil, fmt.Errorf("read backup entry %s: %w", path, err)
	}

	obj, err := decodeJSONObject(path, data)
	if err != nil {
		return nil, err
	}

	if _, err := checkSchemaVersion(path, obj); err != nil {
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

	return be, nil
}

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

// SaveBackupEntry writes be atomically to path with mode 0600.
func SaveBackupEntry(path string, be *BackupEntry) error {
	if be == nil {
		return errors.New("backup entry is nil")
	}

	if err := guardWriteVersion(path, be.SchemaVersion); err != nil {
		return err
	}

	obj := cloneExtraMap(be.extra)
	if err := setRawField(obj, schemaVersionKey, CurrentSchemaVersion); err != nil {
		return err
	}

	if err := setRawField(obj, "skill", be.Skill); err != nil {
		return err
	}

	if err := setRawField(obj, "reason", be.Reason); err != nil {
		return err
	}

	if err := setRawField(obj, "backedUpAt", be.BackedUpAt); err != nil {
		return err
	}

	entryObj, err := encodeLockEntry(be.Entry)
	if err != nil {
		return fmt.Errorf("encode backup entry: %w", err)
	}

	if err := setRawField(obj, "entry", entryObj); err != nil {
		return err
	}

	data, err := encodeJSONObject(obj)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), libraryDirMode); err != nil {
		return fmt.Errorf("create directory for backup entry %s: %w", path, err)
	}

	if err := fsx.WriteFileAtomic(path, data, libraryFileMode, false); err != nil {
		return fmt.Errorf("write backup entry %s: %w", path, err)
	}

	return nil
}

func decodeLockSkills(path string, raw jsontext.Value) (map[string]LockEntry, error) {
	obj, err := decodeJSONObject(path+" (skills)", raw)
	if err != nil {
		return nil, err
	}

	skills := make(map[string]LockEntry, len(obj))
	for name, entryRaw := range obj {
		entry, err := decodeLockEntry(path+" (skills."+name+")", entryRaw)
		if err != nil {
			return nil, err
		}

		skills[name] = entry
	}

	return skills, nil
}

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

	return entry, nil
}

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

func encodeLockEntry(entry LockEntry) (map[string]jsontext.Value, error) {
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

	if entry.Pinned {
		if err := setRawField(obj, "pinned", true); err != nil {
			return nil, err
		}
	}

	return obj, nil
}
