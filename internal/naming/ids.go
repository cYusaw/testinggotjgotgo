// Canonical registries of lint rule identifiers and doctor check identifiers
// shared across configuration validation, linting, and health diagnostics.

package naming

import "slices"

// allLintRuleIDs is the single source of truth for recognized lint rule IDs.
// Order is preserved when presenting rules or validating config ignore lists.
var allLintRuleIDs = []string{
	"missing-from-store",
	"missing-skill-md",
	"invalid-frontmatter",
	"missing-field",
	"name-mismatch",
	"description-length",
	"broken-link",
	"script-not-executable",
	"overlapping-trigger",
	"body-too-long",
}

// allDoctorCheckIDs is the single source of truth for recognized doctor check
// IDs reported by repository and library health inspections.
var allDoctorCheckIDs = []string{
	"dangling-managed-symlink",
	"broken-linked-skill",
	"missing-store-skill",
	"missing-target-symlink",
	"mispointed-managed-symlink",
	"stale-managed-symlink",
	"unmanaged-symlink",
	"git-hygiene-stale",
	"lock-store-mismatch",
	"corrupt-registered-manifest",
	"orphaned-staging",
	"profile-snapshot-drift",
	"locally-edited-git-skill",
	"unmanaged-target-dir",
	"stale-project-entry",
}

// AllLintRuleIDs returns a defensive copy of all canonical lint rule
// identifiers so callers cannot mutate the package registry.
func AllLintRuleIDs() []string {
	return slices.Clone(allLintRuleIDs)
}

// IsValidLintRuleID reports whether id is a recognized lint rule identifier.
func IsValidLintRuleID(id string) bool {
	return slices.Contains(allLintRuleIDs, id)
}

// AllDoctorCheckIDs returns a defensive copy of all canonical doctor check
// identifiers so callers cannot mutate the package registry.
func AllDoctorCheckIDs() []string {
	return slices.Clone(allDoctorCheckIDs)
}

// IsValidDoctorCheckID reports whether id is a recognized doctor check identifier.
func IsValidDoctorCheckID(id string) bool {
	return slices.Contains(allDoctorCheckIDs, id)
}
