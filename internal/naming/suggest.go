package naming

import (
	"cmp"
	"slices"
	"strings"
)

type scoredCandidate struct {
	value    string
	distance int
}

// Suggest returns up to maxResults deterministic fuzzy matches for input from
// candidates, ranked by case-insensitive Levenshtein distance and broken by
// lexicographical order.
func Suggest(input string, candidates []string, maxResults int) []string {
	if input == "" || len(candidates) == 0 || maxResults <= 0 {
		return nil
	}

	needle := strings.ToLower(input)
	threshold := max(2, len([]rune(needle))/2)

	seen := make(map[string]struct{}, len(candidates))

	var matches []scoredCandidate

	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}

		if _, dup := seen[candidate]; dup {
			continue
		}

		seen[candidate] = struct{}{}

		dist := levenshtein(needle, strings.ToLower(candidate))
		if dist <= threshold {
			matches = append(matches, scoredCandidate{
				value:    candidate,
				distance: dist,
			})
		}
	}

	slices.SortFunc(matches, func(a, b scoredCandidate) int {
		if c := cmp.Compare(a.distance, b.distance); c != 0 {
			return c
		}

		return cmp.Compare(a.value, b.value)
	})

	limit := min(maxResults, len(matches))
	if limit == 0 {
		return nil
	}

	out := make([]string, limit)
	for i := range limit {
		out[i] = matches[i].value
	}

	return out
}

func levenshtein(a, b string) int {
	ar := []rune(a)
	br := []rune(b)

	if len(ar) == 0 {
		return len(br)
	}

	if len(br) == 0 {
		return len(ar)
	}

	prev := make([]int, len(br)+1)
	curr := make([]int, len(br)+1)

	for j := range len(br) + 1 {
		prev[j] = j
	}

	for i := range ar {
		curr[0] = i + 1

		for j := range br {
			cost := 1
			if ar[i] == br[j] {
				cost = 0
			}

			curr[j+1] = min(
				prev[j+1]+1,
				curr[j]+1,
				prev[j]+cost,
			)
		}

		prev, curr = curr, prev
	}

	return prev[len(br)]
}
