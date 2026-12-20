package budget

import "testing"

func TestFormatDeltaFormatting(t *testing.T) {
	t.Parallel()

	got := FormatDelta(Delta{
		BeforeTokens: 1840,
		AfterTokens:  2190,
		MaxTokens:    4000,
		Delta:        350,
		Percent:      55,
	})
	want := "Metadata budget: 1,840 → 2,190 / 4,000 tokens (+350, 55%)"

	if got != want {
		t.Fatalf("FormatDelta = %q, want %q", got, want)
	}
}
