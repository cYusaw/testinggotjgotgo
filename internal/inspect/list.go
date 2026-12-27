// File list.go implements read-only library listing, filtering, and sorting
// for "ars list" (aliases "ls" and "search").

package inspect

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	// SortByName sorts skills alphabetically by name (ascending).
	SortByName = "name"
	// SortByTokens sorts skills by metadata token count (descending).
	SortByTokens = "tokens"
	// SortByUpdated sorts skills by updatedAt/installedAt timestamp (descending).
	SortByUpdated = "updated"
)

// ListOptions configures a read-only library listing.
type ListOptions struct {
	HomeDir     string
	ProjectRoot string
	Query       string
	Profiles    []string
	Kind        string
	SortBy      string
	Enabled     bool
	Disabled    bool
	Muted       bool
	Edited      bool
	Unused      bool
	Reverse     bool
}

// ListSkill describes a single skill row in a list result.
type ListSkill struct {
	Name           string   `json:"name"`
	State          *string  `json:"state"`
	Provenance     string   `json:"provenance"`
	Kind           string   `json:"kind"`
	Version        string   `json:"version"`
	LocallyEdited  bool     `json:"locallyEdited"`
	Profiles       []string `json:"profiles"`
	MetadataTokens int      `json:"metadataTokens"`
}

// ListResult holds the filtered, sorted skills and whether the local library
// store is completely empty.
type ListResult struct {
	Skills     []ListSkill `json:"skills"`
	StoreEmpty bool        `json:"-"`
}

// listRow carries internal sort keys alongside the public ListSkill payload.
type listRow struct {
	item     ListSkill
	sortTime time.Time
}

// List inspects the local library, applies all requested filters and sorting,
// and returns the matching skill entries without mutating disk state.
func List(ctx context.Context, opts ListOptions) (ListResult, error) {
	if err := ctx.Err(); err != nil {
		return ListResult{}, err
	}

	sortBy, err := validateListOptions(opts)
	if err != nil {
		return ListResult{}, err
	}

	cfg, lockFile, err := loadLibraryConfigAndLock(opts.HomeDir)
	if err != nil {
		return ListResult{}, err
	}

	profileUnion, err := resolveProfileFilterUnion(cfg, opts.Profiles)
	if err != nil {
		return ListResult{}, err
	}

	storeDir := storeDirPath(opts.HomeDir)

	allSkills, err := DiscoverLibrarySkills(storeDir, lockFile)
	if err != nil {
		return ListResult{}, err
	}

	projCtx, err := loadListProjectContext(opts.ProjectRoot, cfg)
	if err != nil {
		return ListResult{}, err
	}

	if len(allSkills) == 0 {
		return ListResult{Skills: []ListSkill{}, StoreEmpty: true}, nil
	}

	var referencedSet map[string]struct{}
	if opts.Unused {
		referencedSet, err = collectReferencedSkills(opts.HomeDir, cfg)
		if err != nil {
			return ListResult{}, err
		}
	}

	rows, err := collectListRows(ctx, allSkills, storeDir, lockFile, cfg, projCtx, opts, profileUnion, referencedSet)
	if err != nil {
		return ListResult{}, err
	}

	sortListRows(rows, sortBy, opts.Reverse)

	skills := make([]ListSkill, 0, len(rows))
	for _, r := range rows {
		skills = append(skills, r.item)
	}

	return ListResult{Skills: skills, StoreEmpty: false}, nil
}

// collectListRows builds all matching listRow values for the discovered skills.
func collectListRows(
	ctx context.Context,
	allSkills []string,
	storeDir string,
	lockFile *schema.LockFile,
	cfg *schema.Config,
	projCtx listProjectContext,
	opts ListOptions,
	profileUnion map[string]struct{},
	referencedSet map[string]struct{},
) ([]listRow, error) {
	storeReader, err := fsx.OpenStoreReader(storeDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("open store directory: %w", err)
	}

	defer func() {
		if storeReader != nil {
			_ = storeReader.Close()
		}
	}()

	queryLower := strings.ToLower(strings.TrimSpace(opts.Query))
	rows := make([]listRow, 0, len(allSkills))

	for _, name := range allSkills {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		row, ok, err := buildListRow(storeReader, name, storeDir, lockFile, cfg, projCtx, opts, queryLower, profileUnion, referencedSet)
		if err != nil {
			return nil, err
		}

		if !ok {
			continue
		}

		rows = append(rows, row)
	}

	return rows, nil
}

// validateListOptions checks mutually exclusive flags, project-only filters,
// kind values, and sort modes.
func validateListOptions(opts ListOptions) (string, error) {
	stateFlags := 0
	if opts.Enabled {
		stateFlags++
	}

	if opts.Disabled {
		stateFlags++
	}

	if opts.Muted {
		stateFlags++
	}

	if stateFlags > 1 {
		return "", &InvalidFilterError{
			Message: "--enabled, --disabled, and --muted are mutually exclusive",
			Hint:    "Pass at most one of --enabled, --disabled, or --muted.",
		}
	}

	if stateFlags > 0 && opts.ProjectRoot == "" {
		return "", &InvalidFilterError{
			Message: "--enabled, --disabled, and --muted require an initialized project",
			Hint:    "Run 'ars init' first or omit the project state filter.",
		}
	}

	if opts.Kind != "" && !schema.IsValidSkillKind(schema.SkillKind(opts.Kind)) {
		return "", &InvalidFilterError{
			Message: fmt.Sprintf("invalid --kind %q (must be git, local, linked, or authored)", opts.Kind),
			Hint:    "Use --kind git, --kind local, --kind linked, or --kind authored.",
		}
	}

	sortBy := cmp.Or(opts.SortBy, SortByName)
	switch sortBy {
	case SortByName, SortByTokens, SortByUpdated:
		return sortBy, nil
	default:
		return "", &InvalidFilterError{
			Message: fmt.Sprintf("invalid --sort %q (must be name, tokens, or updated)", sortBy),
			Hint:    "Use --sort name, --sort tokens, or --sort updated.",
		}
	}
}

// resolveProfileFilterUnion validates requested profile names against cfg and
// returns the union of skills across those profiles (or nil when unfiltered).
func resolveProfileFilterUnion(cfg *schema.Config, profiles []string) (map[string]struct{}, error) {
	if len(profiles) == 0 {
		return nil, nil
	}

	var known []string
	if cfg != nil && len(cfg.Profiles) > 0 {
		known = slices.Sorted(maps.Keys(cfg.Profiles))
	}

	union := make(map[string]struct{})

	for _, name := range profiles {
		var (
			members []string
			ok      bool
		)

		if cfg != nil && cfg.Profiles != nil {
			members, ok = cfg.Profiles[name]
		}

		if !ok {
			return nil, &project.UnknownProfileError{
				Profile:     name,
				Suggestions: naming.Suggest(name, known, 3),
			}
		}

		for _, m := range members {
			union[m] = struct{}{}
		}
	}

	return union, nil
}

// listProjectContext holds optional current-project manifest and resolution
// state for list rows.
type listProjectContext struct {
	inProject bool
	manifest  *schema.Manifest
	activeSet map[string]struct{}
	provMap   map[string][]string
}

// loadListProjectContext loads the current project manifest when projectRoot is
// non-empty.
func loadListProjectContext(projectRoot string, cfg *schema.Config) (listProjectContext, error) {
	if projectRoot == "" {
		return listProjectContext{}, nil
	}

	manifest, err := schema.LoadManifest(filepath.Join(projectRoot, project.ManifestFilename))
	if err != nil {
		return listProjectContext{}, fmt.Errorf("load project manifest: %w", err)
	}

	res := project.ResolveActive(manifest, cfg)
	activeSet := make(map[string]struct{}, len(res.Active))

	for _, s := range res.Active {
		activeSet[s] = struct{}{}
	}

	return listProjectContext{
		inProject: true,
		manifest:  manifest,
		activeSet: activeSet,
		provMap:   project.SkillProfileProvenance(manifest, cfg),
	}, nil
}

// collectReferencedSkills returns the set of skill names referenced by any
// profile in cfg or any existing valid registered project.
func collectReferencedSkills(homeDir string, cfg *schema.Config) (map[string]struct{}, error) {
	refs := make(map[string]struct{})

	if cfg != nil {
		for _, members := range cfg.Profiles {
			for _, s := range members {
				refs[s] = struct{}{}
			}
		}
	}

	projects, err := project.AllProjects(homeDir)
	if err != nil {
		return nil, fmt.Errorf("read registered projects: %w", err)
	}

	for _, p := range projects {
		res := project.ResolveActive(p.Manifest, cfg)
		for _, s := range res.Active {
			refs[s] = struct{}{}
		}

		for _, s := range p.Manifest.Enabled {
			refs[s] = struct{}{}
		}

		for _, s := range p.Manifest.Disabled {
			refs[s] = struct{}{}
		}
	}

	return refs, nil
}

// buildListRow constructs and filters a single skill row.
func buildListRow(
	storeReader *fsx.StoreReader,
	name, storeDir string,
	lockFile *schema.LockFile,
	cfg *schema.Config,
	projCtx listProjectContext,
	opts ListOptions,
	queryLower string,
	profileUnion map[string]struct{},
	referencedSet map[string]struct{},
) (listRow, bool, error) {
	if !matchesPreFilters(name, opts, profileUnion, referencedSet) {
		return listRow{}, false, nil
	}

	entry, hasEntry := lockFile.Skills[name]

	kind := string(schema.KindLocal)
	if hasEntry {
		kind = string(entry.Kind)
	}

	if opts.Kind != "" && kind != opts.Kind {
		return listRow{}, false, nil
	}

	statePtr, provenance, ok := resolveListRowState(name, projCtx, opts)
	if !ok {
		return listRow{}, false, nil
	}

	storePath := filepath.Join(storeDir, name)

	edited, err := checkRowLocallyEdited(storePath, entry, hasEntry)
	if err != nil {
		return listRow{}, false, err
	}

	if opts.Edited && !edited {
		return listRow{}, false, nil
	}

	dangling, _, err := isDanglingLinked(storePath, entry)
	if err != nil {
		return listRow{}, false, err
	}

	desc, metaTokens, _, err := readSkillMetaWithReader(storeReader, storePath, name, dangling)
	if err != nil {
		return listRow{}, false, err
	}

	if queryLower != "" && !matchesQuery(name, desc, queryLower) {
		return listRow{}, false, nil
	}

	return listRow{
		item: ListSkill{
			Name:           name,
			State:          statePtr,
			Provenance:     provenance,
			Kind:           kind,
			Version:        formatVersion(entry, hasEntry, edited),
			LocallyEdited:  edited,
			Profiles:       skillProfiles(name, cfg),
			MetadataTokens: metaTokens,
		},
		sortTime: parseSkillSortTime(entry),
	}, true, nil
}

// checkRowLocallyEdited returns whether a locked git skill has local edits.
func checkRowLocallyEdited(storePath string, entry schema.LockEntry, hasEntry bool) (bool, error) {
	if !hasEntry {
		return false, nil
	}

	return isLocallyEdited(storePath, entry)
}

// matchesStateFilter applies --enabled, --disabled, or --muted against state.
func matchesStateFilter(state string, opts ListOptions) bool {
	switch {
	case opts.Enabled:
		return state == stateEnabled
	case opts.Disabled:
		return state != stateEnabled
	case opts.Muted:
		return state == stateMuted
	default:
		return true
	}
}

// matchesQuery performs a case-insensitive substring match against skill name
// and description.
func matchesQuery(name, description, queryLower string) bool {
	return strings.Contains(strings.ToLower(name), queryLower) ||
		strings.Contains(strings.ToLower(description), queryLower)
}

// parseSkillSortTime parses updatedAt falling back to installedAt when empty
// or malformed for --sort updated ordering.
func parseSkillSortTime(entry schema.LockEntry) time.Time {
	if entry.UpdatedAt != "" {
		if t, err := time.Parse(time.RFC3339, entry.UpdatedAt); err == nil {
			return t
		}
	}

	if entry.InstalledAt != "" {
		if t, err := time.Parse(time.RFC3339, entry.InstalledAt); err == nil {
			return t
		}
	}

	return time.Time{}
}

// sortListRows orders rows by the requested primary sort key (inverted when
// reverse is true) and always breaks ties by name ascending.
func sortListRows(rows []listRow, sortBy string, reverse bool) {
	slices.SortFunc(rows, func(a, b listRow) int {
		var primary int

		switch sortBy {
		case SortByTokens:
			primary = cmp.Compare(b.item.MetadataTokens, a.item.MetadataTokens)
		case SortByUpdated:
			primary = b.sortTime.Compare(a.sortTime)
		default:
			primary = cmp.Compare(a.item.Name, b.item.Name)
		}

		if reverse {
			primary = -primary
		}

		if primary != 0 {
			return primary
		}

		return cmp.Compare(a.item.Name, b.item.Name)
	})
}

// matchesPreFilters applies profile-union and --unused filters before reading
// skill metadata.
func matchesPreFilters(
	name string,
	opts ListOptions,
	profileUnion, referencedSet map[string]struct{},
) bool {
	if profileUnion != nil {
		if _, ok := profileUnion[name]; !ok {
			return false
		}
	}

	if opts.Unused {
		if _, used := referencedSet[name]; used {
			return false
		}
	}

	return true
}

// resolveListRowState computes project state/provenance and applies state
// filters when inside a project.
func resolveListRowState(name string, projCtx listProjectContext, opts ListOptions) (*string, string, bool) {
	if !projCtx.inProject {
		return nil, "", true
	}

	st, prov := projectSkillState(name, projCtx.manifest, projCtx.activeSet, projCtx.provMap)
	if !matchesStateFilter(st, opts) {
		return nil, "", false
	}

	return new(st), prov, true
}
