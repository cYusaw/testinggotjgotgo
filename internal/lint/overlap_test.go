package lint

import "testing"

func TestFindOverlappingTriggersTwoSkills(t *testing.T) {
	t.Parallel()

	docs := []overlapDoc{
		{
			skill:           "alpha",
			description:     "Reviews Go pull requests for concurrency bugs and race conditions.",
			descriptionLine: 3,
		},
		{
			skill:           "beta",
			description:     "Reviews Go pull requests for concurrency bugs and data races.",
			descriptionLine: 3,
		},
	}

	findings := findOverlappingTriggers(docs, 0.6)
	if len(findings) != 1 {
		t.Fatalf("got %d findings (%+v), want 1 overlapping-trigger finding for 2-skill set", len(findings), findings)
	}

	if findings[0].Skill != "alpha" || findings[0].Rule != RuleOverlappingTrigger || findings[0].Severity != SeverityWarning {
		t.Errorf("unexpected finding: %+v", findings[0])
	}
}

func TestFindOverlappingTriggersDistinct(t *testing.T) {
	t.Parallel()

	docs := []overlapDoc{
		{
			skill:           "alpha",
			description:     "Formats SQL database migrations and checks PostgreSQL indexes.",
			descriptionLine: 3,
		},
		{
			skill:           "beta",
			description:     "Builds React accessibility tests with ARIA roles and keyboard focus.",
			descriptionLine: 3,
		},
	}

	findings := findOverlappingTriggers(docs, 0.6)
	if len(findings) != 0 {
		t.Fatalf("got %d findings (%+v), want 0 for distinct descriptions", len(findings), findings)
	}
}

func TestFindOverlappingTriggersEdgeCases(t *testing.T) {
	t.Parallel()

	if findings := findOverlappingTriggers(nil, 0.5); len(findings) != 0 {
		t.Fatalf("findOverlappingTriggers(nil) = %+v, want empty", findings)
	}

	single := []overlapDoc{{skill: "only", description: "go testing utilities", descriptionLine: 3}}
	if findings := findOverlappingTriggers(single, 0.5); len(findings) != 0 {
		t.Fatalf("findOverlappingTriggers(single) = %+v, want empty", findings)
	}

	zeroNorm := []overlapDoc{
		{skill: "a", description: "!!!", descriptionLine: 3},
		{skill: "b", description: "???", descriptionLine: 3},
	}
	if findings := findOverlappingTriggers(zeroNorm, 0.0); len(findings) != 0 {
		t.Fatalf("findOverlappingTriggers(zero-norm) = %+v, want empty", findings)
	}
}
