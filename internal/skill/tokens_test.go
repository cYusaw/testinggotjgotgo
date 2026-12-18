package skill

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestEstimateTokens(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		nBytes int
		want   int
	}{
		{name: "negative", nBytes: -1, want: 0},
		{name: "zero", nBytes: 0, want: 0},
		{name: "one byte", nBytes: 1, want: 1},
		{name: "four bytes", nBytes: 4, want: 1},
		{name: "five bytes", nBytes: 5, want: 2},
		{name: "eight bytes", nBytes: 8, want: 2},
		{name: "nine bytes", nBytes: 9, want: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := EstimateTokens(tt.nBytes); got != tt.want {
				t.Errorf("EstimateTokens(%d) = %d, want %d", tt.nBytes, got, tt.want)
			}
		})
	}
}

func TestEstimateMetadataTokens(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		s    string
		desc string
		want int
	}{
		{name: "both empty", s: "", desc: "", want: 0},
		// "ab\ncd" = 5 bytes -> ceil(5/4) = 2
		{name: "ascii rounding up", s: "ab", desc: "cd", want: 2},
		// "abc\ndefg" = 8 bytes -> ceil(8/4) = 2
		{name: "exact multiple", s: "abc", desc: "defg", want: 2},
		// "a\n" (2 bytes) + "é" (2 UTF-8 bytes) = 4 bytes -> 1
		{name: "utf8 multibyte", s: "a", desc: "é", want: 1},
		// "a\n" (2 bytes) + "😀" (4 UTF-8 bytes) = 6 bytes -> ceil(6/4) = 2
		{name: "utf8 four-byte rune", s: "a", desc: "😀", want: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := EstimateMetadataTokens(tt.s, tt.desc); got != tt.want {
				t.Errorf("EstimateMetadataTokens(%q, %q) = %d, want %d", tt.s, tt.desc, got, tt.want)
			}
		})
	}
}

func TestEstimateBodyTokens(t *testing.T) {
	t.Parallel()

	if got := EstimateBodyTokens(nil); got != 0 {
		t.Errorf("EstimateBodyTokens(nil) = %d, want 0", got)
	}

	if got := EstimateBodyTokens([]byte("hello world")); got != 3 {
		t.Errorf("EstimateBodyTokens(11 bytes) = %d, want 3", got)
	}
}

func TestEstimateReferencesTokens(t *testing.T) {
	t.Parallel()

	t.Run("missing references directory returns zero", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()

		got, err := EstimateReferencesTokens(dir)
		if err != nil {
			t.Fatalf("EstimateReferencesTokens() error = %v", err)
		}

		if got != 0 {
			t.Errorf("got %d, want 0", got)
		}
	})

	t.Run("sums nested reference files", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		refSub := filepath.Join(dir, "references", "sub")

		if err := os.MkdirAll(refSub, 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		// 5 bytes + 4 bytes = 9 bytes -> ceil(9/4) = 3 tokens.
		if err := os.WriteFile(filepath.Join(dir, "references", "a.md"), []byte("12345"), 0o600); err != nil {
			t.Fatalf("write a.md: %v", err)
		}

		if err := os.WriteFile(filepath.Join(refSub, "b.md"), []byte("6789"), 0o600); err != nil {
			t.Fatalf("write b.md: %v", err)
		}

		got, err := EstimateReferencesTokens(dir)
		if err != nil {
			t.Fatalf("EstimateReferencesTokens() error = %v", err)
		}

		if got != 3 {
			t.Errorf("got %d, want 3", got)
		}
	})
}

func TestEstimateReferencesTokensSymlinks(t *testing.T) {
	t.Parallel()

	t.Run("skips dangling symlinks in references", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		refDir := filepath.Join(dir, "references")

		if err := os.MkdirAll(refDir, 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		if err := os.Symlink("nonexistent.md", filepath.Join(refDir, "dangling.md")); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}

		got, err := EstimateReferencesTokens(dir)
		if err != nil {
			t.Fatalf("EstimateReferencesTokens() error = %v", err)
		}

		if got != 0 {
			t.Errorf("got %d, want 0", got)
		}
	})

	t.Run("follows valid internal file symlink in references", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		refDir := filepath.Join(dir, "references")

		if err := os.MkdirAll(refDir, 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		if err := os.WriteFile(filepath.Join(dir, "shared.md"), []byte("12345678"), 0o600); err != nil {
			t.Fatalf("write shared.md: %v", err)
		}

		if err := os.Symlink("../shared.md", filepath.Join(refDir, "link.md")); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}

		got, err := EstimateReferencesTokens(dir)
		if err != nil {
			t.Fatalf("EstimateReferencesTokens() error = %v", err)
		}

		if got != 2 {
			t.Errorf("got %d, want 2", got)
		}
	})
}

func TestEstimateReferencesTokensEscapingTopLevelSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()

	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("12345678"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	if err := os.Symlink(outside, filepath.Join(dir, "references")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	got, err := EstimateReferencesTokens(dir)
	if err != nil {
		t.Fatalf("EstimateReferencesTokens(escaping symlink) error = %v", err)
	}

	if got != 0 {
		t.Errorf("got %d, want 0", got)
	}
}

func TestEstimateTokensMaxIntNoOverflow(t *testing.T) {
	t.Parallel()

	got := EstimateTokens(math.MaxInt)
	if got <= 0 {
		t.Errorf("EstimateTokens(math.MaxInt) overflowed: got %d", got)
	}
}
