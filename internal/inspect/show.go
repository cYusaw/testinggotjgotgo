// File show.go implements read-only single-skill inspection ("ars show") and
// contained file reading ("ars show --readme" / "--file").

package inspect

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/lint"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skill"
)

// ShowOptions configures a single-skill inspection.
type ShowOptions struct {
	HomeDir     string
	ProjectRoot string
	Skill       string
}

// CurrentProjectState describes how a skill is configured in the current
// initialized project.
type CurrentProjectState struct {
	State      string `json:"state"`
	Provenance string `json:"provenance"`
}

// TokenBreakdown reports metadata, body, and references token estimates.
type TokenBreakdown struct {
	Metadata   int `json:"metadata"`
	Body       int `json:"body"`
	References int `json:"references"`
}

// ShowLintSummary carries single-skill lint counts and findings.
type ShowLintSummary struct {
	ErrorCount   int            `json:"errorCount"`
	WarningCount int            `json:"warningCount"`
	InfoCount    int            `json:"infoCount"`
	Findings     []lint.Finding `json:"findings"`
}

// ShowResult holds the complete metadata, provenance, files, token counts,
// single-skill lint summary, and project references for one skill.
type ShowResult struct {
	Name           string               `json:"name"`
	Description    string               `json:"description"`
	Kind           string               `json:"kind"`
	Version        string               `json:"version"`
	CurrentProject *CurrentProjectState `json:"currentProject,omitzero"`
	Source         string               `json:"source,omitempty"`
	Subpath        string               `json:"subpath,omitempty"`
	Ref            string               `json:"ref,omitempty"`
	Pinned         bool                 `json:"pinned,omitzero"`
	Commit         string               `json:"commit,omitempty"`
	SourcePath     string               `json:"sourcePath,omitempty"`
	Path           string               `json:"path,omitempty"`
	OriginalName   string               `json:"originalName,omitempty"`
	ContentHash    string               `json:"contentHash,omitempty"`
	InstalledAt    string               `json:"installedAt"`
	UpdatedAt      string               `json:"updatedAt,omitempty"`
	LocallyEdited  bool                 `json:"locallyEdited"`
	Profiles       []string             `json:"profiles"`
	Tokens         TokenBreakdown       `json:"tokens"`
	Files          []FileEntry          `json:"files"`
	Lint           ShowLintSummary      `json:"lint"`
	Projects       []string             `json:"projects"`
}

// Show inspects a single library skill and returns its full metadata, file
// tree, token breakdown, single-skill lint summary (excluding
// overlapping-trigger), and referencing projects.
func Show(ctx context.Context, opts ShowOptions) (ShowResult, error) {
	if err := ctx.Err(); err != nil {
		return ShowResult{}, err
	}

	cfg, lockFile, err := loadLibraryConfigAndLock(opts.HomeDir)
	if err != nil {
		return ShowResult{}, err
	}

	storeDir := storeDirPath(opts.HomeDir)

	knownSkills, err := DiscoverLibrarySkills(storeDir, lockFile)
	if err != nil {
		return ShowResult{}, err
	}

	if !slices.Contains(knownSkills, opts.Skill) {
		return ShowResult{}, &UnknownSkillError{
			Skill:       opts.Skill,
			Suggestions: naming.Suggest(opts.Skill, knownSkills, 3),
		}
	}

	entry, hasEntry := lockFile.Skills[opts.Skill]

	kind := string(schema.KindLocal)
	if hasEntry {
		kind = string(entry.Kind)
	}

	storePath := filepath.Join(storeDir, opts.Skill)

	edited, err := checkRowLocallyEdited(storePath, entry, hasEntry)
	if err != nil {
		return ShowResult{}, err
	}

	desc, tokens, files, err := readShowContent(opts.Skill, storePath, entry)
	if err != nil {
		return ShowResult{}, err
	}

	lintRes, err := lint.Run(ctx, lint.Options{
		HomeDir:         opts.HomeDir,
		Skills:          []string{opts.Skill},
		LintConfig:      lintConfig(cfg),
		LockFile:        lockFile,
		SingleSkillMode: true,
	})
	if err != nil {
		return ShowResult{}, fmt.Errorf("lint skill %q: %w", opts.Skill, err)
	}

	findings := lintRes.Findings
	if findings == nil {
		findings = []lint.Finding{}
	}

	projects, err := project.ReferencingProjects(opts.HomeDir, opts.Skill, cfg)
	if err != nil {
		return ShowResult{}, fmt.Errorf("lookup referencing projects: %w", err)
	}

	if projects == nil {
		projects = []string{}
	}

	curProj, err := currentProjectStateForSkill(opts.ProjectRoot, opts.Skill, cfg)
	if err != nil {
		return ShowResult{}, err
	}

	res := ShowResult{
		Name:           opts.Skill,
		Description:    desc,
		Kind:           kind,
		Version:        formatVersion(entry, hasEntry, edited),
		CurrentProject: curProj,
		InstalledAt:    entry.InstalledAt,
		UpdatedAt:      entry.UpdatedAt,
		LocallyEdited:  edited,
		Profiles:       skillProfiles(opts.Skill, cfg),
		Tokens:         tokens,
		Files:          files,
		Lint: ShowLintSummary{
			ErrorCount:   lintRes.ErrorCount,
			WarningCount: lintRes.WarningCount,
			InfoCount:    lintRes.InfoCount,
			Findings:     findings,
		},
		Projects: projects,
	}

	populateKindProvenance(&res, entry, hasEntry)

	return res, nil
}

// populateKindProvenance fills only the provenance fields that belong to the
// skill's kind so absent kind-specific fields remain omitted in JSON.
func populateKindProvenance(res *ShowResult, entry schema.LockEntry, hasEntry bool) {
	if !hasEntry {
		return
	}

	res.OriginalName = entry.OriginalName

	switch entry.Kind {
	case schema.KindGit:
		res.Source = entry.Source
		res.Subpath = entry.Subpath
		res.Ref = entry.Ref
		res.Pinned = entry.Pinned
		res.Commit = entry.Commit
		res.ContentHash = entry.ContentHash
	case schema.KindLocal:
		res.SourcePath = entry.SourcePath
		res.ContentHash = entry.ContentHash
	case schema.KindAuthored:
		res.ContentHash = entry.ContentHash
	case schema.KindLinked:
		res.Path = entry.Path
	}
}

// currentProjectStateForSkill returns the current project's state/provenance
// for skillName, or nil when outside an initialized project.
func currentProjectStateForSkill(
	projectRoot, skillName string,
	cfg *schema.Config,
) (*CurrentProjectState, error) {
	if projectRoot == "" {
		return nil, nil
	}

	projCtx, err := loadListProjectContext(projectRoot, cfg)
	if err != nil {
		return nil, err
	}

	st, prov := projectSkillState(skillName, projCtx.manifest, projCtx.activeSet, projCtx.provMap)

	return &CurrentProjectState{
		State:      st,
		Provenance: prov,
	}, nil
}

// ReadSkillFile reads a single regular file inside a skill directory using
// os.Root containment. Dangling linked skills return *DanglingLinkedSkillError
// (runtime error), missing store directories return *MissingStoreDirError
// (runtime error), and invalid, missing, directory, or escaping paths return
// *InvalidSkillFileError (usage error).
func ReadSkillFile(homeDir, skillName, relPath string) ([]byte, error) {
	_, lockFile, err := loadLibraryConfigAndLock(homeDir)
	if err != nil {
		return nil, err
	}

	storeDir := storeDirPath(homeDir)

	knownSkills, err := DiscoverLibrarySkills(storeDir, lockFile)
	if err != nil {
		return nil, err
	}

	if !slices.Contains(knownSkills, skillName) {
		return nil, &UnknownSkillError{
			Skill:       skillName,
			Suggestions: naming.Suggest(skillName, knownSkills, 3),
		}
	}

	storePath := filepath.Join(storeDir, skillName)

	if entry, ok := lockFile.Skills[skillName]; ok {
		dangling, target, checkErr := isDanglingLinked(storePath, entry)
		if checkErr != nil {
			return nil, checkErr
		}

		if dangling {
			return nil, &DanglingLinkedSkillError{
				Skill:  skillName,
				Target: target,
			}
		}
	}

	if _, statErr := os.Lstat(storePath); statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return nil, &MissingStoreDirError{
				Skill:     skillName,
				StorePath: storePath,
			}
		}

		return nil, fmt.Errorf("lstat store directory %s: %w", storePath, statErr)
	}

	if relPath == "" {
		return nil, &InvalidSkillFileError{
			Skill:   skillName,
			RelPath: relPath,
			Reason:  "file path must not be empty",
			Err:     fsx.ErrInvalidPath,
		}
	}

	data, err := fsx.ReadFileContained(storePath, relPath)
	if err != nil {
		return nil, mapSkillFileReadError(skillName, relPath, err)
	}

	return data, nil
}

// mapSkillFileReadError classifies containment/missing/non-regular errors as
// InvalidSkillFileError while preserving unexpected I/O failures.
func mapSkillFileReadError(skillName, relPath string, err error) error {
	switch {
	case errors.Is(err, fsx.ErrInvalidPath),
		errors.Is(err, fsx.ErrPathEscape),
		errors.Is(err, fsx.ErrSymlinkCycle):
		return &InvalidSkillFileError{
			Skill:   skillName,
			RelPath: relPath,
			Reason:  "path must be a relative path contained within the skill directory",
			Err:     err,
		}
	case errors.Is(err, fsx.ErrNotRegularFile):
		return &InvalidSkillFileError{
			Skill:   skillName,
			RelPath: relPath,
			Reason:  "path is a directory or non-regular file",
			Err:     err,
		}
	case errors.Is(err, fs.ErrNotExist):
		return &InvalidSkillFileError{
			Skill:   skillName,
			RelPath: relPath,
			Reason:  "file not found in skill directory",
			Err:     err,
		}
	default:
		return fmt.Errorf("read %q from skill %q: %w", relPath, skillName, err)
	}
}

// readShowContent loads description, token counts, and file listings for a
// skill, tolerating missing or dangling-linked targets while surfacing I/O errors.
func readShowContent(skillName, storePath string, entry schema.LockEntry) (string, TokenBreakdown, []FileEntry, error) {
	dangling, _, err := isDanglingLinked(storePath, entry)
	if err != nil {
		return "", TokenBreakdown{}, nil, err
	}

	desc, metaTokens, bodyTokens, err := readSkillMeta(storePath, dangling)
	if err != nil {
		return "", TokenBreakdown{}, nil, err
	}

	refTokens, err := skill.EstimateReferencesTokens(storePath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !dangling {
			return "", TokenBreakdown{}, nil, fmt.Errorf("estimate references tokens for %q: %w", skillName, err)
		}

		refTokens = 0
	}

	files, err := listSkillFiles(storePath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !dangling {
			return "", TokenBreakdown{}, nil, fmt.Errorf("list files for %q: %w", skillName, err)
		}

		files = []FileEntry{}
	}

	tokens := TokenBreakdown{
		Metadata:   metaTokens,
		Body:       bodyTokens,
		References: refTokens,
	}

	return desc, tokens, files, nil
}

// lintConfig returns cfg.Lint when cfg is non-nil.
func lintConfig(cfg *schema.Config) *schema.LintConfig {
	if cfg == nil {
		return nil
	}

	return cfg.Lint
}
