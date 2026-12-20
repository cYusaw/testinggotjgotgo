// File fix.go defines read-only remediation actions planned by doctor checks so
// callers can preview or apply safe local fixes through domain packages without
// coupling internal/doctor to storelock or filesystem mutations.

package doctor

// FixKind identifies a safe, local remediation action planned by doctor.
type FixKind int

// Supported doctor remediation action kinds.
const (
	FixUnlinkManaged FixKind = iota + 1
	FixCreateTargetSymlink
	FixRepairManagedSymlink
	FixRefreshGitHygiene
	FixRemoveOrphanedStaging
	FixRemoveStaleProject
)

// FixAction describes a single safe local mutation paired with a finding in
// Result.Checks. FindingIndex points into Result.Checks after deterministic
// sorting.
type FixAction struct {
	FindingIndex  int
	Kind          FixKind
	Path          string
	Dest          string
	Target        string
	Targets       []string
	StagingLock   string
	ProjectKey    string
	EffectiveMode string
	ActiveSkills  []string
	Description   string
}

// MarkFixed marks the finding at findingIndex as fixed and decrements the
// corresponding unfixed severity counter. It is idempotent and bounds-safe.
func (r *Result) MarkFixed(findingIndex int) {
	if findingIndex < 0 || findingIndex >= len(r.Checks) {
		return
	}

	if r.Checks[findingIndex].Fixed {
		return
	}

	r.Checks[findingIndex].Fixed = true

	switch r.Checks[findingIndex].Severity {
	case SeverityError:
		if r.ErrorCount > 0 {
			r.ErrorCount--
		}
	case SeverityWarning:
		if r.WarningCount > 0 {
			r.WarningCount--
		}
	case SeverityInfo:
		if r.InfoCount > 0 {
			r.InfoCount--
		}
	}
}
