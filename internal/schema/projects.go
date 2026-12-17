// Schema types and atomic JSON persistence for ~/.ars/projects.json, which
// tracks registered project roots and their last-synced timestamps while
// preserving unknown top-level and per-project keys.

package schema

import (
	"encoding/json/jsontext"
)

// ProjectEntry describes a registered project in ~/.ars/projects.json,
// preserving unknown nested fields.
type ProjectEntry struct {
	LastSynced string

	extra map[string]jsontext.Value
}

// ProjectsFile represents ~/.ars/projects.json.
type ProjectsFile struct {
	SchemaVersion int
	Projects      map[string]ProjectEntry

	extra        map[string]jsontext.Value
	hasMigration bool
	migratedFrom int
}

// NewProjectsFile returns an empty v1 ProjectsFile.
func NewProjectsFile() *ProjectsFile {
	return &ProjectsFile{
		SchemaVersion: CurrentSchemaVersion,
		Projects:      map[string]ProjectEntry{},
		extra:         map[string]jsontext.Value{},
	}
}

// LoadProjectsFile reads ~/.ars/projects.json. A missing file returns an empty
// v1 ProjectsFile without creating any file on disk.
func LoadProjectsFile(path string) (*ProjectsFile, error) {
	obj, version, exists, err := loadOptionalJSONDocument(path, "projects file")
	if err != nil {
		return nil, err
	}

	pf := NewProjectsFile()
	if !exists {
		return pf, nil
	}

	if version < CurrentSchemaVersion {
		pf.hasMigration = true
		pf.migratedFrom = version
	}

	for key, raw := range obj {
		if key == schemaVersionKey {
			continue
		}

		if key == "projects" {
			projects, err := decodeProjectsMap(path, raw)
			if err != nil {
				return nil, err
			}

			pf.Projects = projects

			continue
		}

		pf.extra[key] = raw
	}

	return pf, nil
}

// SaveProjectsFile writes pf atomically to path with mode 0600, preserving
// unknown top-level and per-project keys and emitting {} for an empty map.
func SaveProjectsFile(path string, pf *ProjectsFile) error {
	if pf == nil {
		pf = NewProjectsFile()
	}

	obj := cloneExtraMap(pf.extra)
	if err := setRawField(obj, schemaVersionKey, CurrentSchemaVersion); err != nil {
		return err
	}

	projectsMap, err := encodeEntryMap(pf.Projects, "project entry", encodeProjectEntry)
	if err != nil {
		return err
	}

	if err := setRawField(obj, "projects", projectsMap); err != nil {
		return err
	}

	return saveLibraryJSONDocument(
		path,
		"projects file",
		pf.SchemaVersion,
		&pf.hasMigration,
		&pf.migratedFrom,
		obj,
	)
}

// decodeProjectsMap decodes the top-level "projects" object keyed by project
// root path, preserving unknown keys inside each entry.
func decodeProjectsMap(path string, raw jsontext.Value) (map[string]ProjectEntry, error) {
	obj, err := decodeJSONObject(path+" (projects)", raw)
	if err != nil {
		return nil, err
	}

	projects := make(map[string]ProjectEntry, len(obj))
	for projPath, entryRaw := range obj {
		entryObj, err := decodeJSONObject(path+" (projects."+projPath+")", entryRaw)
		if err != nil {
			return nil, err
		}

		entry := ProjectEntry{extra: map[string]jsontext.Value{}}

		for key, val := range entryObj {
			if key == "lastSynced" {
				if err := unmarshalRawValue(path, "projects."+projPath+".lastSynced", val, &entry.LastSynced); err != nil {
					return nil, err
				}

				continue
			}

			entry.extra[key] = val
		}

		projects[projPath] = entry
	}

	return projects, nil
}

// encodeProjectEntry serializes a ProjectEntry, omitting an empty lastSynced
// field while retaining any preserved unknown keys.
func encodeProjectEntry(entry ProjectEntry) (map[string]jsontext.Value, error) {
	obj := cloneExtraMap(entry.extra)

	if entry.LastSynced != "" {
		if err := setRawField(obj, "lastSynced", entry.LastSynced); err != nil {
			return nil, err
		}
	}

	return obj, nil
}
