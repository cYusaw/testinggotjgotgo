// File resolve.go implements active-skill set resolution, profile snapshot
// fallback and drift calculation, manifest source synchronization, and
// effective ignoreMode resolution.

package project

import (
	"fmt"
	"maps"
	"slices"

	"github.com/not-lucky/ars/internal/schema"
)

// ProfileDrift describes the difference between a local profile definition in
// config.json and the snapshot recorded in ars.json profileSnapshots.
type ProfileDrift struct {
	Profile string
	Added   []string
	Removed []string
}

// Resolution holds the effective active skill set, any profiles missing from
// both local config and snapshots, and any profile drift diffs.
type Resolution struct {
	Active          []string
	MissingProfiles []string
	Drifts          []ProfileDrift
}

// ResolveActive computes active = (union(profiles) U enabled) \ disabled.
//
// Each attached profile is resolved from cfg.Profiles first, falling back to
// m.ProfileSnapshots when absent locally. When both exist and differ, the local
// profile wins and a ProfileDrift entry records skills added to or removed from
// the snapshot.
func ResolveActive(m *schema.Manifest, cfg *schema.Config) Resolution {
	res := Resolution{
		Active:          []string{},
		MissingProfiles: []string{},
		Drifts:          []ProfileDrift{},
	}

	if m == nil {
		return res
	}

	activeSet := make(map[string]struct{})

	for _, profileName := range m.Profiles {
		skills, found, drift := resolveProfileForProject(profileName, m, cfg)
		if !found {
			res.MissingProfiles = append(res.MissingProfiles, profileName)

			continue
		}

		if drift != nil {
			res.Drifts = append(res.Drifts, *drift)
		}

		for _, s := range skills {
			activeSet[s] = struct{}{}
		}
	}

	for _, s := range m.Enabled {
		activeSet[s] = struct{}{}
	}

	for _, s := range m.Disabled {
		delete(activeSet, s)
	}

	if len(activeSet) > 0 {
		res.Active = slices.Sorted(maps.Keys(activeSet))
	}

	slices.Sort(res.MissingProfiles)

	return res
}

// SkillProfileProvenance maps each skill name to the sorted list of attached
// profile names supplying it using the same local-config-before-snapshot
// precedence as ResolveActive.
func SkillProfileProvenance(m *schema.Manifest, cfg *schema.Config) map[string][]string {
	out := make(map[string][]string)
	if m == nil {
		return out
	}

	for _, p := range m.Profiles {
		members, found, _ := resolveProfileForProject(p, m, cfg)
		if !found {
			continue
		}

		for _, s := range members {
			if !slices.Contains(out[s], p) {
				out[s] = append(out[s], p)
			}
		}
	}

	for s := range out {
		slices.Sort(out[s])
	}

	return out
}

// resolveProfileForProject resolves a single profile's skills from local
// config.json or manifest profileSnapshots and computes drift when both exist.
func resolveProfileForProject(
	profileName string,
	m *schema.Manifest,
	cfg *schema.Config,
) ([]string, bool, *ProfileDrift) {
	var (
		localSkills []string
		hasLocal    bool
	)

	if cfg != nil && cfg.Profiles != nil {
		localSkills, hasLocal = cfg.Profiles[profileName]
	}

	snapSkills, hasSnap := m.ProfileSnapshots[profileName]

	if hasLocal {
		var drift *ProfileDrift
		if hasSnap {
			drift = computeProfileDrift(profileName, localSkills, snapSkills)
		}

		return localSkills, true, drift
	}

	if hasSnap {
		return snapSkills, true, nil
	}

	return nil, false, nil
}

// computeProfileDrift returns a ProfileDrift when localSkills and snapSkills
// differ as sets, or nil when they contain the same skills.
func computeProfileDrift(profileName string, localSkills, snapSkills []string) *ProfileDrift {
	localSet := toStringSet(localSkills)
	snapSet := toStringSet(snapSkills)

	var added, removed []string

	for s := range localSet {
		if _, ok := snapSet[s]; !ok {
			added = append(added, s)
		}
	}

	for s := range snapSet {
		if _, ok := localSet[s]; !ok {
			removed = append(removed, s)
		}
	}

	if len(added) == 0 && len(removed) == 0 {
		return nil
	}

	slices.Sort(added)
	slices.Sort(removed)

	return &ProfileDrift{
		Profile: profileName,
		Added:   added,
		Removed: removed,
	}
}

// SyncManifestSources updates m.Sources for all active skills using lockFile.
// Remote (git) skills in lockFile have their normalized source, subpath, and
// user-pinned ref recorded; local, linked, and authored skills are omitted;
// active skills absent from lockFile preserve any existing m.Sources entry; and
// entries outside active are pruned.
func SyncManifestSources(m *schema.Manifest, active []string, lockFile *schema.LockFile) error {
	if m == nil {
		return nil
	}

	if m.Sources == nil {
		m.Sources = make(map[string]schema.SourceEntry)
	}

	activeSet := toStringSet(active)

	maps.DeleteFunc(m.Sources, func(skill string, _ schema.SourceEntry) bool {
		_, ok := activeSet[skill]

		return !ok
	})

	if lockFile == nil || lockFile.Skills == nil {
		return nil
	}

	for _, skill := range active {
		lockEntry, ok := lockFile.Skills[skill]
		if !ok {
			continue
		}

		if lockEntry.Kind != schema.KindGit {
			delete(m.Sources, skill)

			continue
		}

		spec := m.Sources[skill]
		spec.Source = lockEntry.Source
		spec.Subpath = lockEntry.Subpath
		spec.Ref = ""

		if lockEntry.Pinned {
			spec.Ref = lockEntry.Ref
		}

		normalized, err := schema.NormalizeSourceEntry(spec)
		if err != nil {
			return fmt.Errorf("normalize source for %q: %w", skill, err)
		}

		m.Sources[skill] = normalized
	}

	return nil
}

// UpdateProfileSnapshots refreshes m.ProfileSnapshots from cfg.Profiles for
// each profile attached in m.Profiles and prunes snapshots for unattached
// profiles.
func UpdateProfileSnapshots(m *schema.Manifest, cfg *schema.Config) {
	if m == nil {
		return
	}

	if m.ProfileSnapshots == nil {
		m.ProfileSnapshots = make(map[string][]string)
	}

	attached := toStringSet(m.Profiles)
	maps.DeleteFunc(m.ProfileSnapshots, func(p string, _ []string) bool {
		_, ok := attached[p]

		return !ok
	})

	if cfg == nil || cfg.Profiles == nil {
		return
	}

	for _, p := range m.Profiles {
		skills, ok := cfg.Profiles[p]
		if !ok {
			continue
		}

		m.ProfileSnapshots[p] = sortedUniqueStrings(skills)
	}
}

// ResolveIgnoreMode returns the effective ignoreMode and its provenance
// following the precedence: ars.json ignoreMode -> config.json ignoreMode ->
// built-in default ("exclude").
func ResolveIgnoreMode(m *schema.Manifest, cfg *schema.Config) (string, schema.ConfigValueSource) {
	hasProjectMode := m != nil && m.IgnoreMode != nil && *m.IgnoreMode != ""
	if hasProjectMode {
		return *m.IgnoreMode, schema.SourceProject
	}

	hasConfigMode := cfg != nil && cfg.IgnoreMode != nil && *cfg.IgnoreMode != ""
	if hasConfigMode {
		return *cfg.IgnoreMode, schema.SourceConfig
	}

	return schema.DefaultIgnoreMode, schema.SourceDefault
}

// toStringSet converts items into a membership set.
func toStringSet(items []string) map[string]struct{} {
	set := make(map[string]struct{}, len(items))
	for _, item := range items {
		set[item] = struct{}{}
	}

	return set
}

// sortedUniqueStrings returns a sorted, deduplicated copy of items (never nil).
func sortedUniqueStrings(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}

	out := slices.Clone(items)
	slices.Sort(out)

	return slices.Compact(out)
}
