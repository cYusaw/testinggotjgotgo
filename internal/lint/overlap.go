// File overlap.go implements deterministic pairwise description overlap
// detection using TF-IDF cosine similarity with smoothed IDF.

package lint

import (
	"fmt"
	"math"
	"strings"
	"unicode"
)

// overlapDoc holds a skill's description and frontmatter line for pairwise
// TF-IDF overlap analysis.
type overlapDoc struct {
	skill           string
	description     string
	descriptionLine int
}

// findOverlappingTriggers computes pairwise TF-IDF cosine similarity using
// smoothed IDF ln((N+1)/(df+1)) + 1 across docs and returns an
// overlapping-trigger warning for each pair meeting or exceeding threshold.
func findOverlappingTriggers(docs []overlapDoc, threshold float64) []Finding {
	n := len(docs)
	if n < 2 {
		return nil
	}

	termFreqs := make([]map[string]float64, n)
	docFreq := make(map[string]int)

	for i, doc := range docs {
		tf := tokenizeTermFreq(doc.description)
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

	var findings []Finding

	for i, docA := range docs {
		if norms[i] == 0 {
			continue
		}

		for j := i + 1; j < len(docs); j++ {
			if norms[j] == 0 {
				continue
			}

			sim := cosineSimilarity(vecs[i], norms[i], vecs[j], norms[j])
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

// tokenizeTermFreq lowercases text, splits on non-alphanumeric punctuation,
// and returns raw per-token term frequencies.
func tokenizeTermFreq(text string) map[string]float64 {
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

// cosineSimilarity computes the dot product of a and b divided by normA*normB.
func cosineSimilarity(a map[string]float64, normA float64, b map[string]float64, normB float64) float64 {
	if normA == 0 || normB == 0 {
		return 0
	}

	// Iterate over the smaller map for efficiency.
	small, large := a, b
	if len(b) < len(a) {
		small, large = b, a
	}

	var dot float64

	for term, w := range small {
		if other, ok := large[term]; ok {
			dot += w * other
		}
	}

	return dot / (normA * normB)
}
