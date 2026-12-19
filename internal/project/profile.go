// File profile.go implements named profile listing, inspection, creation,
// membership editing, and reference-guarded deletion in ~/.ars/config.json.

package project

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/not-lucky/ars/internal/budget"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

// ProfileSummary describes a named profile and its sorted member skills.
type ProfileSummary struct {
	Name   string   `json:"name"`
	Skills []string `json:"skills"`
}

// ProfileSkillInfo describes a single member skill in "ars profile show".
type ProfileSkillInfo struct {
	Name           string `json:"name"`
	Installed      bool   `json:"installed"`
	MetadataTokens int    `json:"metadataTokens"`
}

// ProfileShowResult holds detailed inspection data for a single profile.
type ProfileShowResult struct {
	Name                string             `json:"name"`
	Skills              []ProfileSkillInfo `json:"skills"`
	TotalMetadataTokens int                `json:"totalMetadataTokens"`
	Projects            []string           `json:"projects"`
}

// CreateProfileOptions configures CreateProfile.
type CreateProfileOptions struct {
	HomeDir     string
	Name        string
	Skills      []string
	FromProject bool
	ProjectRoot string
	DryRun      bool
}

// ProfileSkillsOptions configures AddProfileSkills and RemoveProfileSkills.
type ProfileSkillsOptions struct {
	HomeDir string
	Name    string
	Skills  []string
	DryRun  bool
}

// DeleteProfileOptions configures DeleteProfile.
type DeleteProfileOptions struct {
	HomeDir string
	Name    string
	Force   bool
	DryRun  bool
}

// ProfileMutationResult reports the outcome of profile create/add/rm/delete.
type ProfileMutationResult struct {
	Profile          string
	Added            []string
	Removed          []string
	AlreadyPresent   []string
	NotMember        []string
	UninstalledNotes []string
	AffectedProjects []string
	StaleProjects    []string
	Actions          []SymlinkAction
}

// ProfileExistsError is returned by CreateProfile when the profile already
// exists in config.json.
type ProfileExistsError struct {
	Profile string
}

// Error implements the error interface.
func (e *ProfileExistsError) Error() string {
	return fmt.Sprintf("profile %q already exists", e.Profile)
}

// ProfileInUseError is returned by DeleteProfile when one or more existing
// registered projects still attach the profile and --force is not set.
type ProfileInUseError struct {
	Profile       string
	Projects      []string
	StaleProjects []string
}

// Error implements the error interface.
func (e *ProfileInUseError) Error() string {
	return fmt.Sprintf("profile %q is referenced by %d registered project(s)", e.Profile, len(e.Projects))
}

// PreflightProfileExists validates profile name syntax and verifies that name
// exists in <homeDir>/config.json without creating homeDir or acquiring locks.
func PreflightProfileExists(homeDir, name string) error {
	if err := naming.ValidateProfileName(name); err != nil {
		return &InvalidProfileNameError{Profile: name, Err: err}
	}

	cfg, err := schema.LoadConfig(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	return requireExistingProfile(cfg, name)
}

// PreflightCreateProfile validates create arguments, config readability,
// duplicate profile guard, and manifest readability (for --from-project)
// without creating homeDir or acquiring locks.
func PreflightCreateProfile(opts CreateProfileOptions) error {
	if err := naming.ValidateProfileName(opts.Name); err != nil {
		return &InvalidProfileNameError{Profile: opts.Name, Err: err}
	}

	cfg, err := schema.LoadConfig(filepath.Join(opts.HomeDir, "config.json"))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	if cfg.Profiles != nil {
		if _, exists := cfg.Profiles[opts.Name]; exists {
			return &ProfileExistsError{Profile: opts.Name}
		}
	}

	_, err = resolveCreateProfileSkills(opts, cfg)

	return err
}

// ListProfiles returns all configured profiles sorted by name.
func ListProfiles(homeDir string) ([]ProfileSummary, error) {
	cfg, err := schema.LoadConfig(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	names := profileNamesFromConfig(cfg)
	out := make([]ProfileSummary, 0, len(names))

	for _, name := range names {
		out = append(out, ProfileSummary{
			Name:   name,
			Skills: sortedUniqueStrings(cfg.Profiles[name]),
		})
	}

	return out, nil
}

// ShowProfile returns detailed member install status, metadata token costs,
// and referencing registered projects for profile name.
func ShowProfile(homeDir, name string) (ProfileShowResult, error) {
	if err := naming.ValidateProfileName(name); err != nil {
		return ProfileShowResult{}, &InvalidProfileNameError{Profile: name, Err: err}
	}

	cfg, err := schema.LoadConfig(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return ProfileShowResult{}, fmt.Errorf("load config: %w", err)
	}

	if err := requireExistingProfile(cfg, name); err != nil {
		return ProfileShowResult{}, err
	}

	members := sortedUniqueStrings(cfg.Profiles[name])

	budgetRes, err := budget.Calculate(budget.Options{
		HomeDir: homeDir,
		Skills:  members,
		Config:  cfg,
	})
	if err != nil {
		return ProfileShowResult{}, fmt.Errorf("calculate profile budget: %w", err)
	}

	tokensBySkill := make(map[string]int, len(budgetRes.Skills))
	for _, s := range budgetRes.Skills {
		tokensBySkill[s.Name] = s.MetadataTokens
	}

	storeDir := filepath.Join(homeDir, StoreDirName)
	skills := make([]ProfileSkillInfo, 0, len(members))

	for _, member := range members {
		installed, statErr := isSkillInstalled(storeDir, member)
		if statErr != nil {
			return ProfileShowResult{}, statErr
		}

		skills = append(skills, ProfileSkillInfo{
			Name:           member,
			Installed:      installed,
			MetadataTokens: tokensBySkill[member],
		})
	}

	projects, err := ProjectsUsingProfile(homeDir, name)
	if err != nil {
		return ProfileShowResult{}, err
	}

	return ProfileShowResult{
		Name:                name,
		Skills:              skills,
		TotalMetadataTokens: budgetRes.TotalMetadataTokens,
		Projects:            projects,
	}, nil
}

// CreateProfile creates a new named profile in config.json (preserving sparse
// config defaults). Callers must hold the library lock when opts.DryRun is false.
func CreateProfile(opts CreateProfileOptions) (ProfileMutationResult, error) {
	if err := naming.ValidateProfileName(opts.Name); err != nil {
		return ProfileMutationResult{}, &InvalidProfileNameError{Profile: opts.Name, Err: err}
	}

	cfgPath := filepath.Join(opts.HomeDir, "config.json")

	cfg, err := schema.LoadConfig(cfgPath)
	if err != nil {
		return ProfileMutationResult{}, fmt.Errorf("load config: %w", err)
	}

	if cfg.Profiles != nil {
		if _, exists := cfg.Profiles[opts.Name]; exists {
			return ProfileMutationResult{}, &ProfileExistsError{Profile: opts.Name}
		}
	}

	skills, err := resolveCreateProfileSkills(opts, cfg)
	if err != nil {
		return ProfileMutationResult{}, err
	}

	uninstalled, err := findUninstalledSkills(filepath.Join(opts.HomeDir, StoreDirName), skills)
	if err != nil {
		return ProfileMutationResult{}, err
	}

	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string][]string)
	}

	cfg.Profiles[opts.Name] = skills

	if !opts.DryRun {
		if err := schema.SaveConfig(cfgPath, cfg); err != nil {
			return ProfileMutationResult{}, fmt.Errorf("save config: %w", err)
		}
	}

	res := newProfileMutationResult(opts.Name)
	res.Added = skills
	res.UninstalledNotes = uninstalled
	res.Actions = append(res.Actions, SymlinkAction{
		Kind:   "create-profile",
		Target: opts.Name,
		Detail: fmt.Sprintf("created profile %q with %d skill(s)", opts.Name, len(skills)),
	})

	return res, nil
}

// AddProfileSkills idempotently adds valid skill names to an existing profile
// in config.json. Callers must hold the library lock when opts.DryRun is false.
func AddProfileSkills(opts ProfileSkillsOptions) (ProfileMutationResult, error) {
	if err := naming.ValidateProfileName(opts.Name); err != nil {
		return ProfileMutationResult{}, &InvalidProfileNameError{Profile: opts.Name, Err: err}
	}

	for _, s := range opts.Skills {
		if err := naming.ValidateSkillName(s); err != nil {
			return ProfileMutationResult{}, &InvalidSkillNameError{Skill: s, Err: err}
		}
	}

	cfgPath := filepath.Join(opts.HomeDir, "config.json")

	cfg, err := schema.LoadConfig(cfgPath)
	if err != nil {
		return ProfileMutationResult{}, fmt.Errorf("load config: %w", err)
	}

	if err := requireExistingProfile(cfg, opts.Name); err != nil {
		return ProfileMutationResult{}, err
	}

	res := newProfileMutationResult(opts.Name)
	existingSet := toStringSet(cfg.Profiles[opts.Name])

	for _, s := range sortedUniqueStrings(opts.Skills) {
		if _, ok := existingSet[s]; ok {
			res.AlreadyPresent = append(res.AlreadyPresent, s)

			continue
		}

		existingSet[s] = struct{}{}
		res.Added = append(res.Added, s)
		res.Actions = append(res.Actions, SymlinkAction{
			Kind:   "profile-add",
			Target: opts.Name + "/" + s,
			Skill:  s,
			Detail: fmt.Sprintf("added %q to profile %q", s, opts.Name),
		})
	}

	uninstalled, err := findUninstalledSkills(filepath.Join(opts.HomeDir, StoreDirName), res.Added)
	if err != nil {
		return ProfileMutationResult{}, err
	}

	res.UninstalledNotes = uninstalled

	if len(res.Added) == 0 {
		return res, nil
	}

	cfg.Profiles[opts.Name] = slices.Sorted(maps.Keys(existingSet))

	if !opts.DryRun {
		if err := schema.SaveConfig(cfgPath, cfg); err != nil {
			return ProfileMutationResult{}, fmt.Errorf("save config: %w", err)
		}
	}

	affected, err := ProjectsUsingProfile(opts.HomeDir, opts.Name)
	if err != nil {
		return ProfileMutationResult{}, err
	}

	res.AffectedProjects = affected

	return res, nil
}

// RemoveProfileSkills idempotently removes skill names from an existing profile
// in config.json. Removing non-members is a clean no-op recorded in NotMember.
// Callers must hold the library lock when opts.DryRun is false.
func RemoveProfileSkills(opts ProfileSkillsOptions) (ProfileMutationResult, error) {
	if err := naming.ValidateProfileName(opts.Name); err != nil {
		return ProfileMutationResult{}, &InvalidProfileNameError{Profile: opts.Name, Err: err}
	}

	for _, s := range opts.Skills {
		if err := naming.ValidateSkillName(s); err != nil {
			return ProfileMutationResult{}, &InvalidSkillNameError{Skill: s, Err: err}
		}
	}

	cfgPath := filepath.Join(opts.HomeDir, "config.json")

	cfg, err := schema.LoadConfig(cfgPath)
	if err != nil {
		return ProfileMutationResult{}, fmt.Errorf("load config: %w", err)
	}

	if err := requireExistingProfile(cfg, opts.Name); err != nil {
		return ProfileMutationResult{}, err
	}

	res := newProfileMutationResult(opts.Name)
	existingSet := toStringSet(cfg.Profiles[opts.Name])

	for _, s := range sortedUniqueStrings(opts.Skills) {
		if _, ok := existingSet[s]; !ok {
			res.NotMember = append(res.NotMember, s)

			continue
		}

		delete(existingSet, s)
		res.Removed = append(res.Removed, s)
		res.Actions = append(res.Actions, SymlinkAction{
			Kind:   "profile-rm",
			Target: opts.Name + "/" + s,
			Skill:  s,
			Detail: fmt.Sprintf("removed %q from profile %q", s, opts.Name),
		})
	}

	if len(res.Removed) == 0 {
		return res, nil
	}

	updated := slices.Sorted(maps.Keys(existingSet))
	if updated == nil {
		updated = []string{}
	}

	cfg.Profiles[opts.Name] = updated

	if !opts.DryRun {
		if err := schema.SaveConfig(cfgPath, cfg); err != nil {
			return ProfileMutationResult{}, fmt.Errorf("save config: %w", err)
		}
	}

	affected, err := ProjectsUsingProfile(opts.HomeDir, opts.Name)
	if err != nil {
		return ProfileMutationResult{}, err
	}

	res.AffectedProjects = affected

	return res, nil
}

// DeleteProfile deletes a named profile from config.json, refusing with
// *ProfileInUseError if any existing registered project references it unless
// opts.Force is true. Stale registry entries whose directories or manifests no
// longer exist do not block deletion and are reported in StaleProjects.
// Callers must hold the library lock when opts.DryRun is false.
func DeleteProfile(opts DeleteProfileOptions) (ProfileMutationResult, error) {
	if err := naming.ValidateProfileName(opts.Name); err != nil {
		return ProfileMutationResult{}, &InvalidProfileNameError{Profile: opts.Name, Err: err}
	}

	cfgPath := filepath.Join(opts.HomeDir, "config.json")

	cfg, err := schema.LoadConfig(cfgPath)
	if err != nil {
		return ProfileMutationResult{}, fmt.Errorf("load config: %w", err)
	}

	if err := requireExistingProfile(cfg, opts.Name); err != nil {
		return ProfileMutationResult{}, err
	}

	referencing, stale, err := ProjectsUsingProfileWithStale(opts.HomeDir, opts.Name)
	if err != nil {
		return ProfileMutationResult{}, err
	}

	if len(referencing) > 0 && !opts.Force {
		return ProfileMutationResult{}, &ProfileInUseError{
			Profile:       opts.Name,
			Projects:      referencing,
			StaleProjects: stale,
		}
	}

	delete(cfg.Profiles, opts.Name)

	if !opts.DryRun {
		if err := schema.SaveConfig(cfgPath, cfg); err != nil {
			return ProfileMutationResult{}, fmt.Errorf("save config: %w", err)
		}
	}

	res := newProfileMutationResult(opts.Name)
	res.AffectedProjects = referencing
	res.StaleProjects = stale
	res.Actions = append(res.Actions, SymlinkAction{
		Kind:   "delete-profile",
		Target: opts.Name,
		Detail: fmt.Sprintf("deleted profile %q", opts.Name),
	})

	return res, nil
}

// requireExistingProfile returns *UnknownProfileError with fuzzy suggestions
// when name is absent from cfg.Profiles.
func requireExistingProfile(cfg *schema.Config, name string) error {
	if cfg != nil && cfg.Profiles != nil {
		if _, ok := cfg.Profiles[name]; ok {
			return nil
		}
	}

	return &UnknownProfileError{
		Profile:     name,
		Suggestions: naming.Suggest(name, profileNamesFromConfig(cfg), 3),
	}
}

// resolveCreateProfileSkills resolves and validates the initial skill list for
// CreateProfile from either the current project or explicit skill arguments.
func resolveCreateProfileSkills(opts CreateProfileOptions, cfg *schema.Config) ([]string, error) {
	if opts.FromProject {
		m, err := schema.LoadManifest(filepath.Join(opts.ProjectRoot, ManifestFilename))
		if err != nil {
			return nil, fmt.Errorf("load manifest: %w", err)
		}

		return ResolveActive(m, cfg).Active, nil
	}

	for _, s := range opts.Skills {
		if err := naming.ValidateSkillName(s); err != nil {
			return nil, &InvalidSkillNameError{Skill: s, Err: err}
		}
	}

	return sortedUniqueStrings(opts.Skills), nil
}

// newProfileMutationResult initializes a ProfileMutationResult with non-nil slices.
func newProfileMutationResult(profile string) ProfileMutationResult {
	return ProfileMutationResult{
		Profile:          profile,
		Added:            []string{},
		Removed:          []string{},
		AlreadyPresent:   []string{},
		NotMember:        []string{},
		UninstalledNotes: []string{},
		AffectedProjects: []string{},
		StaleProjects:    []string{},
		Actions:          []SymlinkAction{},
	}
}

// IsSkillInstalled reports whether <homeDir>/store/<name> exists without
// dereferencing symlinks.
func IsSkillInstalled(homeDir, name string) (bool, error) {
	if err := naming.ValidateSkillName(name); err != nil {
		return false, fmt.Errorf("invalid skill name %q: %w", name, err)
	}

	return isSkillInstalled(filepath.Join(homeDir, StoreDirName), name)
}

// isSkillInstalled reports whether <storeDir>/<name> exists (using Lstat so
// linked skills are detected without dereferencing).
func isSkillInstalled(storeDir, name string) (bool, error) {
	_, err := os.Lstat(filepath.Join(storeDir, name))
	if err == nil {
		return true, nil
	}

	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	return false, fmt.Errorf("lstat store skill %q: %w", name, err)
}

// findUninstalledSkills returns the sorted subset of skills absent from storeDir.
func findUninstalledSkills(storeDir string, skills []string) ([]string, error) {
	out := make([]string, 0)

	for _, s := range sortedUniqueStrings(skills) {
		installed, err := isSkillInstalled(storeDir, s)
		if err != nil {
			return nil, err
		}

		if !installed {
			out = append(out, s)
		}
	}

	return out, nil
}
