// File overlap.go implements deterministic pairwise description overlap
// detection using TF-IDF cosine similarity with smoothed IDF.

package lint

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
)

const overlapEpsilon = 1e-12

// overlapDoc holds a skill's description and frontmatter line for pairwise
// TF-IDF overlap analysis.
type overlapDoc struct {
	skill           string
	description     string
	descriptionLine int
}

// docTerm stores an integer term ID and its weight (raw count during
// tokenization, then L2-normalized TF-IDF weight after indexing).
type docTerm struct {
	termID int
	weight float64
}

// posting represents a single document occurrence in an inverted posting list.
type posting struct {
	docIndex int
	weight   float64
}

// overlapIndex stores pre-normalized shared-term representations and sorted
// posting lists for sparse cosine similarity accumulation.
type overlapIndex struct {
	docTerms [][]docTerm
	postings [][]posting
	nonZero  []bool
}

// findOverlappingTriggers computes pairwise TF-IDF cosine similarity using
// smoothed IDF ln((N+1)/(df+1)) + 1 across docs and returns an
// overlapping-trigger warning for each pair meeting or exceeding threshold.
func findOverlappingTriggers(docs []overlapDoc, threshold float64) []Finding {
	n := len(docs)
	if n < 2 {
		return nil
	}

	idx := buildOverlapIndex(docs)
	cursors := make([]int, len(idx.postings))
	dots := make([]float64, n)
	touched := make([]int, 0, n)

	var findings []Finding

	for i, docA := range docs {
		if !idx.nonZero[i] {
			continue
		}

		touched = accumulateDocDots(i, idx.docTerms[i], idx.postings, cursors, dots, touched)
		findings = appendDocOverlapFindings(findings, docs, idx.nonZero, i, docA, dots, touched, threshold)

		for _, j := range touched {
			dots[j] = 0
		}

		touched = touched[:0]
	}

	return findings
}

func tokenizeOverlapDocs(docs []overlapDoc) ([][]docTerm, []int) {
	docTerms := make([][]docTerm, len(docs))
	termIDs := make(map[string]int)
	docFreq := make([]int, 0)
	termCounts := make(map[int]float64)

	for i, doc := range docs {
		fields := strings.FieldsFunc(strings.ToLower(doc.description), isNonTokenRune)
		if len(fields) == 0 {
			continue
		}

		clear(termCounts)

		for _, tok := range fields {
			id, ok := termIDs[tok]
			if !ok {
				id = len(docFreq)
				termIDs[tok] = id
				docFreq = append(docFreq, 0)
			}

			termCounts[id]++
		}

		terms := make([]docTerm, 0, len(termCounts))
		for id, count := range termCounts {
			docFreq[id]++
			terms = append(terms, docTerm{termID: id, weight: count})
		}

		docTerms[i] = terms
	}

	return docTerms, docFreq
}

func isNonTokenRune(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func buildOverlapIndex(docs []overlapDoc) overlapIndex {
	n := len(docs)
	docTerms, docFreq := tokenizeOverlapDocs(docs)

	idf := make([]float64, len(docFreq))
	totalPostings := 0

	for id, df := range docFreq {
		idf[id] = math.Log(float64(n+1)/float64(df+1)) + 1.0
		if df >= 2 {
			totalPostings += df
		}
	}

	postings := allocatePostingLists(docFreq, totalPostings)
	nonZero := make([]bool, n)

	for i, terms := range docTerms {
		if len(terms) == 0 {
			continue
		}

		var sumSq float64

		for k := range terms {
			w := terms[k].weight * idf[terms[k].termID]
			terms[k].weight = w
			sumSq += w * w
		}

		norm := math.Sqrt(sumSq)
		if norm == 0 {
			continue
		}

		nonZero[i] = true
		shared := terms[:0]

		for _, dt := range terms {
			if docFreq[dt.termID] < 2 {
				continue
			}

			nw := dt.weight / norm
			shared = append(shared, docTerm{termID: dt.termID, weight: nw})
			postings[dt.termID] = append(postings[dt.termID], posting{
				docIndex: i,
				weight:   nw,
			})
		}

		docTerms[i] = shared
	}

	return overlapIndex{
		docTerms: docTerms,
		postings: postings,
		nonZero:  nonZero,
	}
}

func allocatePostingLists(docFreq []int, totalPostings int) [][]posting {
	postings := make([][]posting, len(docFreq))
	if totalPostings == 0 {
		return postings
	}

	buf := make([]posting, totalPostings)
	offset := 0

	for id, df := range docFreq {
		if df < 2 {
			continue
		}

		postings[id] = buf[offset : offset : offset+df]
		offset += df
	}

	return postings
}

func accumulateDocDots(
	docIdx int,
	terms []docTerm,
	postings [][]posting,
	cursors []int,
	dots []float64,
	touched []int,
) []int {
	for _, dt := range terms {
		list := postings[dt.termID]
		c := cursors[dt.termID]

		for c < len(list) && list[c].docIndex <= docIdx {
			c++
		}

		cursors[dt.termID] = c

		for _, p := range list[c:] {
			if dots[p.docIndex] == 0 {
				touched = append(touched, p.docIndex)
			}

			dots[p.docIndex] += dt.weight * p.weight
		}
	}

	return touched
}

func appendDocOverlapFindings(
	findings []Finding,
	docs []overlapDoc,
	nonZero []bool,
	docIdx int,
	docA overlapDoc,
	dots []float64,
	touched []int,
	threshold float64,
) []Finding {
	if threshold <= overlapEpsilon {
		for j := docIdx + 1; j < len(docs); j++ {
			if !nonZero[j] {
				continue
			}

			findings = append(findings, newOverlapFinding(docA, docs[j], dots[j], threshold))
		}

		return findings
	}

	slices.Sort(touched)

	for _, j := range touched {
		sim := dots[j]
		if sim+overlapEpsilon >= threshold {
			findings = append(findings, newOverlapFinding(docA, docs[j], sim, threshold))
		}
	}

	return findings
}

func newOverlapFinding(docA, docB overlapDoc, sim, threshold float64) Finding {
	return Finding{
		Skill:    docA.skill,
		Rule:     RuleOverlappingTrigger,
		Severity: SeverityWarning,
		File:     skillMDFile,
		Line:     docA.descriptionLine,
		Message:  fmt.Sprintf("description overlaps with %q (similarity %.2f >= %.2f)", docB.skill, sim, threshold),
		Hint:     fmt.Sprintf("Differentiate the descriptions of %q and %q so agents trigger the right skill.", docA.skill, docB.skill),
	}
}
