package lint

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode"
)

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

func TestFindOverlappingTriggersDisjointCorpus(t *testing.T) {
	t.Parallel()

	docs := []overlapDoc{
		{skill: "sql", description: "PostgreSQL schema migration planner", descriptionLine: 2},
		{skill: "react", description: "Accessible keyboard dialog component", descriptionLine: 4},
		{skill: "rust", description: "Cargo clippy borrow checker helper", descriptionLine: 6},
		{skill: "k8s", description: "Helm chart deployment verifier", descriptionLine: 8},
	}

	findings := findOverlappingTriggers(docs, 0.01)
	if len(findings) != 0 {
		t.Fatalf("got %d findings (%+v), want 0 for disjoint corpus", len(findings), findings)
	}
}

func TestFindOverlappingTriggersThresholdBoundaries(t *testing.T) {
	t.Parallel()

	docs := []overlapDoc{
		{skill: "alpha", description: "go lint checker alpha", descriptionLine: 3},
		{skill: "beta", description: "go lint checker beta", descriptionLine: 5},
	}

	exactSim := referencePairSimilarity(t, docs, 0, 1)

	tests := []struct {
		name      string
		threshold float64
		wantCount int
	}{
		{
			name:      "exact similarity matches",
			threshold: exactSim,
			wantCount: 1,
		},
		{
			name:      "within epsilon matches",
			threshold: exactSim + 5e-13,
			wantCount: 1,
		},
		{
			name:      "above epsilon excluded",
			threshold: exactSim + 1e-9,
			wantCount: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := findOverlappingTriggers(docs, tc.threshold)
			if len(got) != tc.wantCount {
				t.Fatalf("findOverlappingTriggers(threshold=%.15g) = %d findings, want %d", tc.threshold, len(got), tc.wantCount)
			}

			want := referenceFindOverlappingTriggers(docs, tc.threshold)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("mismatch against reference:\ngot:  %+v\nwant: %+v", got, want)
			}
		})
	}
}

func TestFindOverlappingTriggersEquivalence(t *testing.T) {
	t.Parallel()

	docs := []overlapDoc{
		{skill: "zero-first", description: "   ---   ", descriptionLine: 1},
		{skill: "go-review", description: "Reviews Go pull requests for concurrency bugs and race conditions.", descriptionLine: 2},
		{skill: "sql-lint", description: "Formats SQL database migrations and checks PostgreSQL indexes.", descriptionLine: 3},
		{skill: "go-race", description: "Reviews Go pull requests for concurrency bugs and data races.", descriptionLine: 4},
		{skill: "zero-mid", description: "!!! ???", descriptionLine: 5},
		{skill: "go-tests", description: "Writes Go table-driven unit tests and checks race conditions.", descriptionLine: 6},
		{skill: "unique-only", description: "Completely isolated vocabulary without shared tokens.", descriptionLine: 7},
		{skill: "go-review-dup", description: "Reviews Go pull requests for concurrency bugs and race conditions.", descriptionLine: 8},
	}

	thresholds := []float64{-0.1, 0.0, 1e-12, 1e-9, 0.2, 0.5, 0.8, 1.0}

	for _, threshold := range thresholds {
		t.Run(fmt.Sprintf("threshold_%g", threshold), func(t *testing.T) {
			t.Parallel()

			got := findOverlappingTriggers(docs, threshold)
			want := referenceFindOverlappingTriggers(docs, threshold)

			if !reflect.DeepEqual(got, want) {
				t.Fatalf("threshold=%g mismatch:\ngot:  %+v\nwant: %+v", threshold, got, want)
			}
		})
	}
}

func BenchmarkFindOverlappingTriggersSparse(b *testing.B) {
	const numSkills = 500

	docs := make([]overlapDoc, numSkills)
	for i := range numSkills {
		var desc string
		if i%50 == 0 && i+1 < numSkills {
			desc = fmt.Sprintf("shared cluster%d alpha beta gamma unique%d", i/50, i)
		} else {
			desc = fmt.Sprintf("domain%d tool%d action%d target%d check%d format%d", i, i, i, i, i, i)
		}

		docs[i] = overlapDoc{
			skill:           fmt.Sprintf("skill-%03d", i),
			description:     desc,
			descriptionLine: 3,
		}
	}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		_ = findOverlappingTriggers(docs, 0.6)
	}
}

// referencePairSimilarity computes the exact all-pairs TF-IDF cosine similarity
// for (idxA, idxB) as an independent test oracle.
func referencePairSimilarity(t *testing.T, docs []overlapDoc, idxA, idxB int) float64 {
	t.Helper()

	vecs, norms := referenceTFIDF(docs)

	return referenceCosine(vecs[idxA], norms[idxA], vecs[idxB], norms[idxB])
}

// referenceFindOverlappingTriggers is an independent all-pairs reference
// implementation used to verify exact output parity.
func referenceFindOverlappingTriggers(docs []overlapDoc, threshold float64) []Finding {
	if len(docs) < 2 {
		return nil
	}

	vecs, norms := referenceTFIDF(docs)

	var findings []Finding

	for i, docA := range docs {
		if norms[i] == 0 {
			continue
		}

		for j := i + 1; j < len(docs); j++ {
			if norms[j] == 0 {
				continue
			}

			sim := referenceCosine(vecs[i], norms[i], vecs[j], norms[j])
			if sim+1e-12 >= threshold {
				findings = append(findings, Finding{
					Skill:    docA.skill,
					Rule:     RuleOverlappingTrigger,
					Severity: SeverityWarning,
					File:     skillMDFile,
					Line:     docA.descriptionLine,
					Message:  fmt.Sprintf("description overlaps with %q (similarity %.2f >= %.2f)", docs[j].skill, sim, threshold),
					Hint:     fmt.Sprintf("Differentiate the descriptions of %q and %q so agents trigger the right skill.", docA.skill, docs[j].skill),
				})
			}
		}
	}

	return findings
}

func referenceTFIDF(docs []overlapDoc) ([]map[string]float64, []float64) {
	n := len(docs)
	termFreqs := make([]map[string]float64, n)
	docFreq := make(map[string]int)

	for i, doc := range docs {
		tf := referenceTokenize(doc.description)
		termFreqs[i] = tf

		for term := range tf {
			docFreq[term]++
		}
	}

	idf := make(map[string]float64, len(docFreq))
	for term, df := range docFreq {
		idf[term] = math.Log(float64(n+1)/float64(df+1)) + 1.0
	}

	vecs := make([]map[string]float64, n)
	norms := make([]float64, n)

	for i, tf := range termFreqs {
		vec := make(map[string]float64, len(tf))

		var sumSq float64

		for term, count := range tf {
			w := count * idf[term]
			vec[term] = w
			sumSq += w * w
		}

		vecs[i] = vec
		norms[i] = math.Sqrt(sumSq)
	}

	return vecs, norms
}

func referenceCosine(a map[string]float64, normA float64, b map[string]float64, normB float64) float64 {
	if normA == 0 || normB == 0 {
		return 0
	}

	var dot float64

	for term, w := range a {
		if other, ok := b[term]; ok {
			dot += w * other
		}
	}

	return dot / (normA * normB)
}

func referenceTokenize(text string) map[string]float64 {
	tf := make(map[string]float64)

	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})

	for _, tok := range fields {
		if tok != "" {
			tf[tok]++
		}
	}

	return tf
}
