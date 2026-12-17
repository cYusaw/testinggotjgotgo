package naming

import "slices"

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

// AllLintRuleIDs returns a copy of all canonical lint rule identifiers.
func AllLintRuleIDs() []string {
	return slices.Clone(allLintRuleIDs)
}

// IsValidLintRuleID reports whether id is a recognized lint rule identifier.
func IsValidLintRuleID(id string) bool {
	return slices.Contains(allLintRuleIDs, id)
}

// AllDoctorCheckIDs returns a copy of all canonical doctor check identifiers.
func AllDoctorCheckIDs() []string {
	return slices.Clone(allDoctorCheckIDs)
}

// IsValidDoctorCheckID reports whether id is a recognized doctor check identifier.
func IsValidDoctorCheckID(id string) bool {
	return slices.Contains(allDoctorCheckIDs, id)
}
