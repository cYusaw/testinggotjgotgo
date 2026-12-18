package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractRelativeLinks(t *testing.T) {
	t.Parallel()

	body := "" +
		"See [ref](references/guide.md#section-1) and [local](./extra.md).\n" +
		"Ignore [web](https://example.com) and [http](http://example.com) and [mail](mailto:a@b.com) and [anchor](#top).\n" +
		"Inline `[fake](missing-inline.md)` and ``[fake2](missing-inline2.md)`` ignored.\n" +
		"```markdown\n" +
		"[fenced](missing-fenced.md)\n" +
		"```\n" +
		"~~~\n" +
		"[tilde-fenced](missing-tilde.md)\n" +
		"~~~\n" +
		"After fence [escape](../outside.md) and [titled](scripts/run.sh \"Run\").\n"

	got := extractRelativeLinks(body, 5)
	want := []markdownLink{
		{target: "references/guide.md", line: 5},
		{target: "./extra.md", line: 5},
		{target: "../outside.md", line: 14},
		{target: "scripts/run.sh", line: 14},
	}

	if len(got) != len(want) {
		t.Fatalf("got %d links (%+v), want %d (%+v)", len(got), got, len(want), want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("link[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCheckBrokenLinks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "references", "guide.md"), []byte("# Guide\n"), 0o600); err != nil {
		t.Fatalf("write guide.md: %v", err)
	}

	body := []byte(
		"Valid: [guide](references/guide.md#intro)\n" +
			"Missing: [nope](references/missing.md)\n" +
			"Escape: [bad](../outside.md)\n",
	)

	findings, err := checkBrokenLinks("demo", dir, body, 5)
	if err != nil {
		t.Fatalf("checkBrokenLinks() error = %v", err)
	}

	if len(findings) != 2 {
		t.Fatalf("got %d findings (%+v), want 2", len(findings), findings)
	}

	if findings[0].Line != 6 || findings[0].Rule != RuleBrokenLink {
		t.Errorf("finding[0] = %+v, want broken-link at line 6", findings[0])
	}

	if findings[1].Line != 7 || findings[1].Rule != RuleBrokenLink {
		t.Errorf("finding[1] = %+v, want broken-link at line 7", findings[1])
	}
}

func TestCheckBrokenLinksPercentAndBackslashEscapes(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "references", "my guide.md"), []byte("# Space\n"), 0o600); err != nil {
		t.Fatalf("write my guide.md: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "references", "foo(1).md"), []byte("# Parens\n"), 0o600); err != nil {
		t.Fatalf("write foo(1).md: %v", err)
	}

	body := []byte(
		"Encoded: [space](references/my%20guide.md)\n" +
			"Escaped: [parens](references/foo\\(1\\).md)\n" +
			"Encoded escape: [bad](%2e%2e%2foutside.md)\n",
	)

	findings, err := checkBrokenLinks("demo", dir, body, 5)
	if err != nil {
		t.Fatalf("checkBrokenLinks() error = %v", err)
	}

	if len(findings) != 1 {
		t.Fatalf("got %d findings (%+v), want 1 (only encoded escape)", len(findings), findings)
	}

	if findings[0].Line != 7 || findings[0].Rule != RuleBrokenLink {
		t.Errorf("finding[0] = %+v, want broken-link at line 7", findings[0])
	}
}

func TestExtractRelativeLinksAdvancedCommonMark(t *testing.T) {
	t.Parallel()

	body := "" +
		"Query: [guide](references/guide.md?plain=1#sec) and [self](?q=1).\n" +
		"Schemes: [tel](tel:+15551234567) [ftp](ftp://example.com/a) [cdn](//example.com/lib.js).\n" +
		"Ref: [guide][g].\n" +
		"\n" +
		"[g]: references/missing-ref.md\n" +
		"Escaped tick: \\` and [after-tick](references/after-tick.md) and `code`\n" +
		"Multiline code: `start\n" +
		"[inside-multiline](references/ignored.md)` end\n" +
		"Double backslash: \\\\[real](references/real.md)\n" +
		"Paren in title: [a](references/title-paren.md \"smile (\") and [b](references/exists.md \"1) see [fake](missing.md)\")\n"

	got := extractRelativeLinks(body, 5)
	want := []markdownLink{
		{target: "references/guide.md", line: 5},
		{target: "references/missing-ref.md", line: 7},
		{target: "references/after-tick.md", line: 10},
		{target: "references/real.md", line: 13},
		{target: "references/title-paren.md", line: 14},
		{target: "references/exists.md", line: 14},
	}

	if len(got) != len(want) {
		t.Fatalf("got %d links (%+v), want %d (%+v)", len(got), got, len(want), want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("link[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestExtractRelativeLinksParagraphBreakAndProseBrackets(t *testing.T) {
	t.Parallel()

	body := "" +
		"A literal ` backtick.\n" +
		"\n" +
		"See [broken](references/missing.md) and `code`.\n" +
		"[Note]: See [guide](references/prose-link.md) for details.\n" +
		"\n" +
		"[g]: references/real-ref.md \"Guide Title\"\n"

	got := extractRelativeLinks(body, 1)
	want := []markdownLink{
		{target: "references/missing.md", line: 3},
		{target: "references/prose-link.md", line: 4},
		{target: "references/real-ref.md", line: 6},
	}

	if len(got) != len(want) {
		t.Fatalf("got %d links (%+v), want %d (%+v)", len(got), got, len(want), want)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("link[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCheckBrokenLinksPercentEncodedTraversalBeforeClean(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\ndescription: test\n---\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	body := []byte(
		"Escape1: [a](%2e%2e/..)\n" +
			"Escape2: [b](%2e%2e/../SKILL.md)\n",
	)

	findings, err := checkBrokenLinks("demo", dir, body, 5)
	if err != nil {
		t.Fatalf("checkBrokenLinks() error = %v", err)
	}

	if len(findings) != 2 {
		t.Fatalf("expected 2 escape findings, got %+v", findings)
	}
}

func TestCheckBrokenLinksSegmentDotDotAndPercentSymlinkEscape(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	outside := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\ndescription: test\n---\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o700); err != nil {
		t.Fatalf("mkdir references: %v", err)
	}

	outsideFile := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	if err := os.Symlink(outsideFile, filepath.Join(dir, "references", "my guide.md")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	body := []byte(
		"[a](nonexistent/..)\n" +
			"[b](nonexistent/../SKILL.md)\n" +
			"[c](SKILL.md/../SKILL.md)\n" +
			"[d](nonexistent/%2e%2e/SKILL.md)\n" +
			"[e](references/my%20guide.md)\n" +
			"[ok](references/../SKILL.md)\n" +
			"<!-- [commented](missing.md) -->\n" +
			"[[inner](nested-missing.md)](unclosed\n",
	)

	findings, err := checkBrokenLinks("demo", dir, body, 5)
	if err != nil {
		t.Fatalf("checkBrokenLinks() error = %v", err)
	}

	if len(findings) != 6 {
		t.Fatalf("expected 6 broken-link findings, got %d: %+v", len(findings), findings)
	}

	// Finding 4 (index 4) is the escaping percent-decoded symlink and must report
	// inaccessible inside the skill directory rather than does not exist.
	if !strings.Contains(findings[4].Message, "is not accessible inside the skill directory") {
		t.Errorf("percent-decoded escaping symlink message = %q, want inaccessible message", findings[4].Message)
	}

	// Finding 5 (index 5) is the nested link inside an unclosed outer paren.
	if !strings.Contains(findings[5].Message, "nested-missing.md") {
		t.Errorf("nested link finding message = %q, want nested-missing.md", findings[5].Message)
	}
}

func TestCheckBrokenLinksTrailingSlashSymlinkDotDotAndHTMLComments(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: demo\ndescription: test\n---\n"), 0o600); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700); err != nil {
		t.Fatalf("mkdir a/b: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "a", "only-in-a.md"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write only-in-a.md: %v", err)
	}

	if err := os.Symlink(filepath.Join("a", "b"), filepath.Join(dir, "link")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	body := []byte(
		"<!-->\n" +
			"[after-short-comment](missing1.md)\n" +
			"<!--->\n" +
			"[after-short-comment-2](missing2.md)\n" +
			"Text <!-- ` --> [between-backtick-comments](missing3.md) <!-- ` -->\n" +
			"`<!--` [after-code-comment](missing4.md)\n" +
			"[trailing-slash-file](SKILL.md/)\n" +
			"[trailing-dot-file](SKILL.md/.)\n" +
			"[symlink-dotdot-missing](link/../SKILL.md)\n" +
			"[symlink-dotdot-valid](link/../only-in-a.md)\n",
	)

	findings, err := checkBrokenLinks("demo", dir, body, 5)
	if err != nil {
		t.Fatalf("checkBrokenLinks() error = %v", err)
	}

	if len(findings) != 7 {
		t.Fatalf("expected 7 broken-link findings, got %d: %+v", len(findings), findings)
	}
}

func TestExtractRelativeLinksHTMLCommentEdgeCases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
		want []markdownLink
	}{
		{
			name: "backslash-escaped comment open",
			body: "Start comments with \\<!-- and see [a](missing1.md).\n",
			want: []markdownLink{{target: "missing1.md", line: 1}},
		},
		{
			name: "unclosed mid-line comment stays literal",
			body: "Use <!-- to open a comment, then see [b](missing2.md).\n",
			want: []markdownLink{{target: "missing2.md", line: 1}},
		},
		{
			name: "fence marker inside block html comment does not swallow closing delimiter",
			body: "<!--\n```\n-->\n[c](missing3.md)\n",
			want: []markdownLink{{target: "missing3.md", line: 4}},
		},
		{
			name: "fence marker on closing line of block html comment does not open fence",
			body: "<!--\n``` -->\n[d](missing4.md)\n",
			want: []markdownLink{{target: "missing4.md", line: 3}},
		},
		{
			name: "mid-line html comment does not match closing delimiter in later paragraph",
			body: "Use <!-- to start.\n\nSee [e](missing5.md).\n\nUse --> to close.\n",
			want: []markdownLink{{target: "missing5.md", line: 3}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := extractRelativeLinks(tc.body, 1)
			if len(got) != len(tc.want) {
				t.Fatalf("extractRelativeLinks() = %+v, want %+v", got, tc.want)
			}

			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("link[%d] = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}
