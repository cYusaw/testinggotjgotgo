package skill

import (
	"bytes"
	"errors"
	"testing"
)

const testSkillName = "my-skill"

type validParseCase struct {
	name          string
	input         string
	wantName      string
	wantDesc      string
	wantHasName   bool
	wantHasDesc   bool
	wantNameLine  int
	wantDescLine  int
	wantBodyStart int
	wantBody      string
}

func runValidParseCases(t *testing.T, tests []validParseCase) {
	t.Helper()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseSkillMD([]byte(tt.input))
			if err != nil {
				t.Fatalf("ParseSkillMD() unexpected error: %v", err)
			}

			assertParsedSkill(t, got, tt)
		})
	}
}

func assertParsedSkill(t *testing.T, got ParsedSkill, tt validParseCase) {
	t.Helper()

	if got.Name != tt.wantName || got.HasName != tt.wantHasName {
		t.Errorf("Name = (%q, %v), want (%q, %v)", got.Name, got.HasName, tt.wantName, tt.wantHasName)
	}

	if got.Description != tt.wantDesc || got.HasDescription != tt.wantHasDesc {
		t.Errorf("Description = (%q, %v), want (%q, %v)", got.Description, got.HasDescription, tt.wantDesc, tt.wantHasDesc)
	}

	if got.NameLine != tt.wantNameLine {
		t.Errorf("NameLine = %d, want %d", got.NameLine, tt.wantNameLine)
	}

	if got.DescriptionLine != tt.wantDescLine {
		t.Errorf("DescriptionLine = %d, want %d", got.DescriptionLine, tt.wantDescLine)
	}

	if got.BodyStartLine != tt.wantBodyStart {
		t.Errorf("BodyStartLine = %d, want %d", got.BodyStartLine, tt.wantBodyStart)
	}

	if !bytes.Equal(got.Body, []byte(tt.wantBody)) {
		t.Errorf("Body = %q, want %q", got.Body, tt.wantBody)
	}
}

func TestParseSkillMDScalars(t *testing.T) {
	t.Parallel()

	runValidParseCases(t, []validParseCase{
		{
			name: "plain scalars and body",
			input: "---\n" +
				"name: " + testSkillName + "\n" +
				"description: Helps with Go code reviews\n" +
				"---\n" +
				"# My Skill\n\nBody text.\n",
			wantName:      testSkillName,
			wantDesc:      "Helps with Go code reviews",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  2,
			wantDescLine:  3,
			wantBodyStart: 5,
			wantBody:      "# My Skill\n\nBody text.\n",
		},
		{
			name: "single and double quoted scalars with escapes and comments",
			input: "---\n" +
				"# top comment\n" +
				"name: 'quoted-skill' # inline comment\n" +
				"description: \"Line 1\\nLine 2 with \\\"quotes\\\" and \\u0041\" # comment\n" +
				"---\nBody\n",
			wantName:      "quoted-skill",
			wantDesc:      "Line 1\nLine 2 with \"quotes\" and A",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  3,
			wantDescLine:  4,
			wantBodyStart: 6,
			wantBody:      "Body\n",
		},
		{
			name: "single quoted escaped apostrophe",
			input: "---\n" +
				"name: " + testSkillName + "\n" +
				"description: 'It''s a great skill'\n" +
				"---\n",
			wantName:      testSkillName,
			wantDesc:      "It's a great skill",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  2,
			wantDescLine:  3,
			wantBodyStart: 5,
		},
		{
			name: "inline comment stripped from plain scalar",
			input: "---\n" +
				"name: plain-skill # trailing comment\n" +
				"description: URLs like http://example.com#frag stay intact # comment\n" +
				"---\n",
			wantName:      "plain-skill",
			wantDesc:      "URLs like http://example.com#frag stay intact",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  2,
			wantDescLine:  3,
			wantBodyStart: 5,
		},
		{
			name: "crlf and utf8 bom handled",
			input: "\xEF\xBB\xBF---\r\n" +
				"name: crlf-skill\r\n" +
				"description: Works with CRLF\r\n" +
				"---\r\nBody line\r\n",
			wantName:      "crlf-skill",
			wantDesc:      "Works with CRLF",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  2,
			wantDescLine:  3,
			wantBodyStart: 5,
			wantBody:      "Body line\r\n",
		},
	})
}

func TestParseSkillMDBlocksAndMetadata(t *testing.T) {
	t.Parallel()

	runValidParseCases(t, []validParseCase{
		{
			name: "literal block scalar clip",
			input: "---\n" +
				"name: " + testSkillName + "\n" +
				"description: |\n" +
				"  First line\n" +
				"  Second line\n" +
				"---\nBody\n",
			wantName:      testSkillName,
			wantDesc:      "First line\nSecond line\n",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  2,
			wantDescLine:  3,
			wantBodyStart: 7,
			wantBody:      "Body\n",
		},
		{
			name: "literal block scalar strip",
			input: "---\n" +
				"name: " + testSkillName + "\n" +
				"description: |-\n" +
				"  First line\n" +
				"  Second line\n" +
				"---\n",
			wantName:      testSkillName,
			wantDesc:      "First line\nSecond line",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  2,
			wantDescLine:  3,
			wantBodyStart: 7,
		},
		{
			name: "folded block scalar strip with paragraph break",
			input: "---\n" +
				"name: " + testSkillName + "\n" +
				"description: >-\n" +
				"  First line\n" +
				"  continues here.\n" +
				"\n" +
				"  Second paragraph.\n" +
				"---\n",
			wantName:      testSkillName,
			wantDesc:      "First line continues here.\nSecond paragraph.",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  2,
			wantDescLine:  3,
			wantBodyStart: 9,
		},
		{
			name: "nested blocks and sequences ignored cleanly",
			input: "---\n" +
				"name: nested-skill\n" +
				"metadata:\n" +
				"  author: alice\n" +
				"  tags:\n" +
				"    - go\n" +
				"    - lint\n" +
				"description: Handles nested YAML metadata\n" +
				"---\nHello\n",
			wantName:      "nested-skill",
			wantDesc:      "Handles nested YAML metadata",
			wantHasName:   true,
			wantHasDesc:   true,
			wantNameLine:  2,
			wantDescLine:  8,
			wantBodyStart: 10,
			wantBody:      "Hello\n",
		},
		{
			name: "missing description field is valid yaml",
			input: "---\n" +
				"name: only-name\n" +
				"---\nBody\n",
			wantName:      "only-name",
			wantHasName:   true,
			wantHasDesc:   false,
			wantNameLine:  2,
			wantDescLine:  0,
			wantBodyStart: 4,
			wantBody:      "Body\n",
		},
	})
}

func TestParseSkillMDErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		input       string
		wantErrLine int
	}{
		{
			name:        "missing opening fence",
			input:       "name: bad\ndescription: no fence\n",
			wantErrLine: 1,
		},
		{
			name:        "missing closing fence",
			input:       "---\nname: bad\ndescription: unclosed\n",
			wantErrLine: 1,
		},
		{
			name:        "unterminated double quote",
			input:       "---\nname: bad\ndescription: \"unterminated\n---\n",
			wantErrLine: 3,
		},
		{
			name:        "unterminated single quote",
			input:       "---\nname: bad\ndescription: 'unterminated\n---\n",
			wantErrLine: 3,
		},
		{
			name:        "tab indentation rejected",
			input:       "---\nname: bad\nmetadata:\n\tauthor: alice\n---\n",
			wantErrLine: 4,
		},
		{
			name:        "missing colon at top level",
			input:       "---\njust-a-string\n---\n",
			wantErrLine: 2,
		},
		{
			name:        "duplicate key rejected",
			input:       "---\nname: one\nname: two\n---\n",
			wantErrLine: 3,
		},
		{
			name:        "unclosed flow sequence rejected",
			input:       "---\nname: bad\ntags: [a, b\n---\n",
			wantErrLine: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseSkillMD([]byte(tt.input))
			if err == nil {
				t.Fatalf("ParseSkillMD() succeeded unexpectedly: %+v", got)
			}

			if !errors.Is(err, ErrInvalidFrontmatter) {
				t.Errorf("error = %v, want ErrInvalidFrontmatter", err)
			}

			fmErr, ok := errors.AsType[*FrontmatterError](err)
			if !ok {
				t.Fatalf("error type = %T, want *FrontmatterError", err)
			}

			if fmErr.Line != tt.wantErrLine {
				t.Errorf("FrontmatterError.Line = %d, want %d", fmErr.Line, tt.wantErrLine)
			}
		})
	}
}

func FuzzParseSkillMD(f *testing.F) {
	f.Add([]byte("---\nname: test\ndescription: hello\n---\nbody\n"))
	f.Add([]byte("---\nname: 'a'\ndescription: |\n  line1\n  line2\n---\n"))
	f.Add([]byte("no frontmatter"))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = ParseSkillMD(data)
	})
}

func TestParseSkillMDNestedBlockScalarAndFlowHash(t *testing.T) {
	t.Parallel()

	input := []byte("---\n" +
		"name: " + testSkillName + "\n" +
		"description: Don't break this # inline comment\n" +
		"tags: [\"item #1\", 'item #2'] # trailing comment\n" +
		"metadata:\n" +
		"  notes: |\n" +
		"    line one\n" +
		"    line two\n" +
		"---\nBody content\n")

	got, err := ParseSkillMD(input)
	if err != nil {
		t.Fatalf("ParseSkillMD() unexpected error: %v", err)
	}

	if got.Description != "Don't break this" {
		t.Errorf("Description = %q, want %q", got.Description, "Don't break this")
	}

	// Mutating input must not affect parsed.Body.
	input[len(input)-2] = 'X'

	if string(got.Body) != "Body content\n" {
		t.Errorf("Body aliased caller slice: got %q", got.Body)
	}
}

func TestParseSkillMDNestedSequencesAndBlockScalars(t *testing.T) {
	t.Parallel()

	input := "---\n" +
		"name: " + testSkillName + "\n" +
		"description: Valid\n" +
		"tags:\n" +
		"- go\n" +
		"- lint\n" +
		"items:\n" +
		"  - key: |\n" +
		"      line 1\n" +
		"      line 2\n" +
		"    key2: val2\n" +
		"matrix:\n" +
		"  - - |\n" +
		"      hello\n" +
		"      world\n" +
		"---\nBody\n"

	got, err := ParseSkillMD([]byte(input))
	if err != nil {
		t.Fatalf("ParseSkillMD() error = %v", err)
	}

	if got.Name != testSkillName || got.Description != "Valid" {
		t.Errorf("got (%q, %q), want (%q, %q)", got.Name, got.Description, testSkillName, "Valid")
	}
}

func TestParseSkillMDFoldedBlockScalarEdgeCases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "normal blank indented",
			input: "---\nname: a\ndescription: >-\n  normal\n\n    indented\n---\n",
			want:  "normal\n\n  indented",
		},
		{
			name:  "indented blank normal",
			input: "---\nname: a\ndescription: >-2\n    indented\n\n  normal\n---\n",
			want:  "  indented\n\nnormal",
		},
		{
			name:  "leading blank line",
			input: "---\nname: a\ndescription: >-\n\n  first\n---\n",
			want:  "\nfirst",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseSkillMD([]byte(tc.input))
			if err != nil {
				t.Fatalf("ParseSkillMD() error = %v", err)
			}

			if got.Description != tc.want {
				t.Errorf("Description = %q, want %q", got.Description, tc.want)
			}
		})
	}
}

func TestParseSkillMDYAML12EscapesAndNullLiterals(t *testing.T) {
	t.Parallel()

	got, err := ParseSkillMD([]byte("---\nname: a\ndescription: \"\\b\\f\\v\\a\\e\\ \\U0001F600\"\n---\n"))
	if err != nil {
		t.Fatalf("ParseSkillMD() error = %v", err)
	}

	if got.Description != "\b\f\v\a\x1b 😀" {
		t.Errorf("Description = %q", got.Description)
	}

	if _, err := ParseSkillMD([]byte("---\nname: a\ndescription: \"\\u+041\"\n---\n")); err == nil {
		t.Error("expected error for signed \\u+041 escape")
	}

	nullParsed, err := ParseSkillMD([]byte("---\nname: null\ndescription: ~\n---\n"))
	if err != nil {
		t.Fatalf("ParseSkillMD(null) error = %v", err)
	}

	if nullParsed.HasName || nullParsed.HasDescription {
		t.Errorf("unquoted null/~ must be absent: %+v", nullParsed)
	}

	quotedNull, err := ParseSkillMD([]byte("---\nname: \"null\"\ndescription: \"~\"\n---\n"))
	if err != nil {
		t.Fatalf("ParseSkillMD(quoted null) error = %v", err)
	}

	if !quotedNull.HasName || quotedNull.Name != "null" || !quotedNull.HasDescription || quotedNull.Description != "~" {
		t.Errorf("quoted null/~ must be preserved as strings: %+v", quotedNull)
	}
}

func TestParseSkillMDQuotedSequenceScalarsWithColons(t *testing.T) {
	t.Parallel()

	input := "---\n" +
		"name: " + testSkillName + "\n" +
		"description: Valid\n" +
		"tags:\n" +
		"  - \"a: 'b'\"\n" +
		"  - \"note: | keep\"\n" +
		"  - 'a: \"b\"'\n" +
		"  - \"quoted:key\": val\n" +
		"---\nBody\n"

	got, err := ParseSkillMD([]byte(input))
	if err != nil {
		t.Fatalf("ParseSkillMD() error = %v", err)
	}

	if got.Name != testSkillName || got.Description != "Valid" {
		t.Errorf("got (%q, %q)", got.Name, got.Description)
	}

	// Unterminated quoted sequence item containing ": [" must still be rejected.
	bad := "---\nname: " + testSkillName + "\ndescription: Valid\ntags:\n  - \"note: [unclosed\n---\n"
	if _, err := ParseSkillMD([]byte(bad)); err == nil {
		t.Error("expected error for unterminated quoted sequence item")
	}
}

func TestParseSkillMDUnquotedKeyApostropheAndFlowMapSequence(t *testing.T) {
	t.Parallel()

	input := "---\n" +
		"name: " + testSkillName + "\n" +
		"description: Valid description.\n" +
		"author's-note: hello\n" +
		"items:\n" +
		"  - author's-note: |\n" +
		"      plain text line\n" +
		"  - {key: \"val\"}\n" +
		"---\nBody\n"

	got, err := ParseSkillMD([]byte(input))
	if err != nil {
		t.Fatalf("ParseSkillMD() error = %v", err)
	}

	if got.Name != testSkillName || got.Description != "Valid description." {
		t.Errorf("got (%q, %q)", got.Name, got.Description)
	}
}

func TestParseSkillMDQuotedKeysAndDuplicates(t *testing.T) {
	t.Parallel()

	got, err := ParseSkillMD([]byte("---\n\"name\": " + testSkillName + "\n'description': Quoted keys work\n---\nBody\n"))
	if err != nil {
		t.Fatalf("ParseSkillMD(quoted keys) error = %v", err)
	}

	if !got.HasName || got.Name != testSkillName || !got.HasDescription || got.Description != "Quoted keys work" {
		t.Errorf("unexpected parsed fields: %+v", got)
	}

	if _, err := ParseSkillMD([]byte("---\nname: a\n\"name\": b\n---\n")); err == nil {
		t.Error("expected duplicate key error for name + \"name\"")
	}

	if _, err := ParseSkillMD([]byte("---\n\"name\" junk: a\n---\n")); err == nil {
		t.Error("expected error for trailing junk after quoted key")
	}
}

func TestParseSkillMDBlockScalarTabsAndMultilineValues(t *testing.T) {
	t.Parallel()

	input := "---\n" +
		"name: " + testSkillName + "\n" +
		"description: first line\n" +
		"  second line\n" +
		"notes: |\n" +
		"  line 1\n" +
		"  \ttab-indented content\n" +
		"tags: [\n" +
		"  go,\n" +
		"  lint\n" +
		"]\n" +
		"---\nBody\n"

	got, err := ParseSkillMD([]byte(input))
	if err != nil {
		t.Fatalf("ParseSkillMD() error = %v", err)
	}

	if got.Description != "first line second line" {
		t.Errorf("Description = %q, want %q", got.Description, "first line second line")
	}

	// Flow collections assigned to name/description must not be treated as scalars.
	flowMeta, err := ParseSkillMD([]byte("---\nname: [demo]\ndescription: {a: 1}\n---\n"))
	if err != nil {
		t.Fatalf("ParseSkillMD(flow meta) error = %v", err)
	}

	if flowMeta.HasName || flowMeta.HasDescription {
		t.Errorf("flow collections must not set HasName/HasDescription: %+v", flowMeta)
	}

	// Unbalanced nested flow collection and unterminated quote inside flow must fail.
	for _, bad := range []string{
		"---\nname: a\ntags: [a, [b]\n---\n",
		"---\nname: a\ntags: [\"unclosed]\n---\n",
	} {
		if _, err := ParseSkillMD([]byte(bad)); err == nil {
			t.Errorf("expected error for malformed flow collection: %q", bad)
		}
	}
}

func TestParseSkillMDCommentedColonContinuationBracketAndFlowApostrophe(t *testing.T) {
	t.Parallel()

	// Commented colon after quoted key must fail (not parse as mapping entry).
	if _, err := ParseSkillMD([]byte("---\n\"name\" # \"x\": hacked\n---\n")); err == nil {
		t.Error("expected error for colon inside comment after quoted key")
	}

	// Continuation line starting with '[' or '{' and unquoted apostrophe in flow sequence.
	input := "---\n" +
		"name: " + testSkillName + "\n" +
		"description: See\n" +
		"  [guide](references/guide.md)\n" +
		"tags: [don't, \"ok\"]\n" +
		"---\nBody\n"

	got, err := ParseSkillMD([]byte(input))
	if err != nil {
		t.Fatalf("ParseSkillMD() error = %v", err)
	}

	if got.Description != "See [guide](references/guide.md)" {
		t.Errorf("Description = %q, want %q", got.Description, "See [guide](references/guide.md)")
	}
}

func TestParseSkillMDExplicitIndentSeqBlockAndNullWithComment(t *testing.T) {
	t.Parallel()

	// Explicit-indent block scalar inside a sequence mapping must terminate at sibling key.
	bad := "---\n" +
		"name: " + testSkillName + "\n" +
		"description: Test.\n" +
		"items:\n" +
		"  - key: |2\n" +
		"      line 1\n" +
		"    bad: \"unterminated\n" +
		"---\n"
	if _, err := ParseSkillMD([]byte(bad)); err == nil {
		t.Error("expected error for unterminated sibling key after explicit-indent sequence block scalar")
	}

	// Unquoted null followed by an indented comment must still be absent (HasName == false).
	nullWithComment := "---\nname: null\n  # comment\ndescription: valid\n---\n"

	got, err := ParseSkillMD([]byte(nullWithComment))
	if err != nil {
		t.Fatalf("ParseSkillMD(null+comment) error = %v", err)
	}

	if got.HasName || !got.HasDescription || got.Description != "valid" {
		t.Errorf("unexpected parsed result for null+comment: %+v", got)
	}
}

func TestParseSkillMDMultilineQuotedAndNestedPlainScalars(t *testing.T) {
	t.Parallel()

	input := "---\n" +
		"name: \"my-\\\n" +
		"  skill\"\n" +
		"description: \"First line\n" +
		"  second line\n" +
		"\n" +
		"  third paragraph\" # trailing comment\n" +
		"single: 'Line one\n" +
		"  line ''two'''\n" +
		"metadata:\n" +
		"  notes: first nested line\n" +
		"    second nested line\n" +
		"  quoted: \"nested\n" +
		"    multiline\"\n" +
		"items:\n" +
		"  - seq first line\n" +
		"    seq second line\n" +
		"  - 'seq single\n" +
		"    quoted'\n" +
		"---\nBody\n"

	got, err := ParseSkillMD([]byte(input))
	if err != nil {
		t.Fatalf("ParseSkillMD() error = %v", err)
	}

	if got.Name != "my-skill" {
		t.Errorf("Name = %q, want %q", got.Name, "my-skill")
	}

	wantDesc := "First line second line\nthird paragraph"
	if got.Description != wantDesc {
		t.Errorf("Description = %q, want %q", got.Description, wantDesc)
	}
}

func TestParseSkillMDCommentTerminatesPlainAndBlockLeadingBlanks(t *testing.T) {
	t.Parallel()

	invalidCases := []struct {
		name  string
		input string
	}{
		{
			name:  "inline comment terminates plain scalar",
			input: "---\nname: my-skill\ndescription: First line # comment\n  bogus: invalid\n---\n",
		},
		{
			name:  "indented comment terminates plain scalar",
			input: "---\nname: my-skill\ndescription: First line\n  # comment\n  second line\n---\n",
		},
		{
			name:  "leading over-indented blank line in top-level block scalar",
			input: "---\nname: my-skill\ndescription: |\n    \n  hello\n---\n",
		},
		{
			name:  "leading tab-only line before explicit block indent",
			input: "---\nname: my-skill\ndescription: |2\n\t\n  hello\n---\n",
		},
		{
			name:  "leading over-indented blank line in nested block scalar",
			input: "---\nname: my-skill\ndescription: Valid\nmeta:\n  notes: |\n      \n    hello\n---\n",
		},
		{
			name:  "leading tab-only line before nested explicit block indent",
			input: "---\nname: my-skill\ndescription: Valid\nmeta:\n  notes: |2\n  \t\n    hello\n---\n",
		},
		{
			name:  "unterminated multiline double-quoted scalar",
			input: "---\nname: my-skill\ndescription: \"first\n  second\n---\n",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := ParseSkillMD([]byte(tc.input)); err == nil {
				t.Errorf("ParseSkillMD(%s) succeeded, want error", tc.name)
			}
		})
	}
}

func TestParseSkillMDDoubleQuotedEscapedNewlineFollowedByBlanks(t *testing.T) {
	t.Parallel()

	oneBlank := "---\nname: demo\ndescription: \"a\\\n\n  b\"\n---\n"

	got1, err := ParseSkillMD([]byte(oneBlank))
	if err != nil {
		t.Fatalf("ParseSkillMD(oneBlank) error = %v", err)
	}

	if got1.Description != "a\nb" {
		t.Errorf("oneBlank Description = %q, want %q", got1.Description, "a\nb")
	}

	twoBlanks := "---\nname: demo\ndescription: \"a\\\n\n\n  b\"\n---\n"

	got2, err := ParseSkillMD([]byte(twoBlanks))
	if err != nil {
		t.Fatalf("ParseSkillMD(twoBlanks) error = %v", err)
	}

	if got2.Description != "a\n\nb" {
		t.Errorf("twoBlanks Description = %q, want %q", got2.Description, "a\n\nb")
	}
}

func TestParseSkillMDMultilineQuotedPostIndentTab(t *testing.T) {
	t.Parallel()

	input := "---\nname: demo\ndescription: \"a\\\n  \tb\"\n---\n"

	got, err := ParseSkillMD([]byte(input))
	if err != nil {
		t.Fatalf("ParseSkillMD(post-indent tab) error = %v", err)
	}

	if got.Description != "ab" {
		t.Errorf("Description = %q, want %q", got.Description, "ab")
	}
}

func TestParseSkillMDRejectsNonScalarKey(t *testing.T) {
	t.Parallel()

	content := []byte("---\n? [a, b]\n: val\nname: demo\ndescription: demo desc\n---\nbody\n")

	_, err := ParseSkillMD(content)
	if !errors.Is(err, ErrInvalidFrontmatter) {
		t.Fatalf("ParseSkillMD(non-scalar key) err = %v, want ErrInvalidFrontmatter", err)
	}
}

func TestParseFrontmatterFastPathAndFallback(t *testing.T) {
	t.Parallel()

	fastInputs := []struct {
		name  string
		input string
	}{
		{
			name:  "simple name and description",
			input: "---\nname: alpha\ndescription: Handles alpha workflows cleanly.\n---\n# Body\n",
		},
		{
			name:  "crlf and utf8 description",
			input: "---\r\nname: alpha\r\ndescription: Handles café workflows — fast.\r\n---\r\nBody\r\n",
		},
		{
			name:  "extra keys and blank lines",
			input: "---\nname: alpha\n\nauthor: alice\nversion: 1.2.3\ndescription: Plain description with https://example.com/path\n---\nBody\n",
		},
		{
			name:  "empty frontmatter",
			input: "---\n---\nBody\n",
		},
		{
			name:  "duplicate key on fast path",
			input: "---\nname: one\nname: two\n---\nBody\n",
		},
	}

	for _, tc := range fastInputs {
		t.Run("fast/"+tc.name, func(t *testing.T) {
			t.Parallel()

			fmBytes, closeLine, _, err := extractFrontmatter([]byte(tc.input))
			if err != nil {
				t.Fatalf("extractFrontmatter() error = %v", err)
			}

			gotFast, ok, fastErr := parseFrontmatterFast(fmBytes)
			if !ok {
				t.Fatalf("parseFrontmatterFast() returned ok=false, want fast path")
			}

			gotYAML, yamlErr := parseFrontmatterYAML(fmBytes, max(closeLine-1, 2))
			if (fastErr != nil) != (yamlErr != nil) {
				t.Fatalf("fastErr=%v, yamlErr=%v", fastErr, yamlErr)
			}

			if fastErr != nil {
				if fastErr.Error() != yamlErr.Error() {
					t.Errorf("fastErr=%q, yamlErr=%q", fastErr.Error(), yamlErr.Error())
				}

				return
			}

			if gotFast.Name != gotYAML.Name ||
				gotFast.Description != gotYAML.Description ||
				gotFast.HasName != gotYAML.HasName ||
				gotFast.HasDescription != gotYAML.HasDescription ||
				gotFast.NameLine != gotYAML.NameLine ||
				gotFast.DescriptionLine != gotYAML.DescriptionLine {
				t.Errorf("fast=%+v, yaml=%+v", gotFast, gotYAML)
			}
		})
	}

	fallbackInputs := []struct {
		name  string
		input string
	}{
		{name: "double quoted", input: "---\nname: \"alpha\"\ndescription: ok\n---\n"},
		{name: "single quoted", input: "---\nname: 'alpha'\ndescription: ok\n---\n"},
		{name: "backslash escape", input: "---\nname: alpha\ndescription: a\\nb\n---\n"},
		{name: "literal block scalar", input: "---\nname: alpha\ndescription: |\n  line\n---\n"},
		{name: "folded block scalar", input: "---\nname: alpha\ndescription: >\n  line\n---\n"},
		{name: "flow sequence", input: "---\nname: [alpha]\ndescription: ok\n---\n"},
		{name: "flow mapping", input: "---\nname: alpha\ndescription: {a: 1}\n---\n"},
		{name: "comment line", input: "---\n# comment\nname: alpha\n---\n"},
		{name: "inline comment", input: "---\nname: alpha # comment\n---\n"},
		{name: "anchor and alias", input: "---\nname: &n alpha\ndescription: *n\n---\n"},
		{name: "explicit tag", input: "---\nname: !!str alpha\n---\n"},
		{name: "null literal", input: "---\nname: null\ndescription: ok\n---\n"},
		{name: "tilde null literal", input: "---\nname: ~\ndescription: ok\n---\n"},
		{name: "multiline continuation", input: "---\nname: alpha\ndescription: first\n  second\n---\n"},
		{name: "duplicate followed by syntax error", input: "---\nname: one\nname: two\nbad: \"unterminated\n---\n"},
	}

	for _, tc := range fallbackInputs {
		t.Run("fallback/"+tc.name, func(t *testing.T) {
			t.Parallel()

			fmBytes, _, _, err := extractFrontmatter([]byte(tc.input))
			if err != nil {
				t.Fatalf("extractFrontmatter() error = %v", err)
			}

			_, ok, _ := parseFrontmatterFast(fmBytes)
			if ok {
				t.Fatalf("parseFrontmatterFast() returned ok=true, want fallback to yaml.v3")
			}
		})
	}
}

func TestParseSkillMDMetaMatchesParseSkillMD(t *testing.T) {
	t.Parallel()

	inputs := []string{
		"---\nname: alpha\ndescription: Simple description\n---\n# Heading\n\nBody text.\n",
		"\xEF\xBB\xBF---\r\nname: crlf\r\ndescription: CRLF desc\r\n---\r\nBody\r\n",
		"---\nname: 'quoted'\ndescription: |\n  block\n---\nTail",
		"---\n---\n",
	}

	for _, in := range inputs {
		full, fullErr := ParseSkillMD([]byte(in))
		meta, metaErr := ParseSkillMDMeta([]byte(in))

		if fullErr != nil || metaErr != nil {
			t.Fatalf("unexpected errors: full=%v meta=%v", fullErr, metaErr)
		}

		if meta.Name != full.Name ||
			meta.Description != full.Description ||
			meta.HasName != full.HasName ||
			meta.HasDescription != full.HasDescription ||
			meta.NameLine != full.NameLine ||
			meta.DescriptionLine != full.DescriptionLine ||
			meta.FrontmatterStartLine != full.FrontmatterStartLine ||
			meta.FrontmatterEndLine != full.FrontmatterEndLine ||
			meta.BodyStartLine != full.BodyStartLine ||
			meta.BodyBytes != len(full.Body) {
			t.Errorf("ParseSkillMDMeta() = %+v, want match for %+v (bodyLen=%d)", meta, full, len(full.Body))
		}
	}
}

func TestParseSkillMDFastPathAllocBudget(t *testing.T) { //nolint:paralleltest // testing.AllocsPerRun requires sequential execution
	largeBody := bytes.Repeat([]byte("Markdown body line with content.\n"), 2000)
	doc := append([]byte("---\nname: fast-skill\ndescription: Deterministic fast-path frontmatter test.\n---\n"), largeBody...)

	allocs := testing.AllocsPerRun(100, func() {
		meta, err := ParseSkillMDMeta(doc)
		if err != nil {
			t.Fatalf("ParseSkillMDMeta() error = %v", err)
		}

		if meta.BodyBytes != len(largeBody) {
			t.Fatalf("BodyBytes = %d, want %d", meta.BodyBytes, len(largeBody))
		}
	})

	// Expect at most 2 allocations (Name and Description strings): zero
	// []sourceLine allocations, zero yaml.Node allocations, and zero body clone.
	if allocs > 2 {
		t.Fatalf("ParseSkillMDMeta(fast path) allocs/op = %.1f, want <= 2", allocs)
	}
}

func BenchmarkParseSkillMDFastPath(b *testing.B) {
	body := bytes.Repeat([]byte("# Section\n\nFollow deterministic instructions for this workflow.\n\n"), 200)
	doc := append([]byte("---\nname: bench-skill\ndescription: Domain workflow handling verification and automation.\n---\n"), body...)

	for b.Loop() {
		if _, err := ParseSkillMD(doc); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseSkillMDMetaFastPath(b *testing.B) {
	body := bytes.Repeat([]byte("# Section\n\nFollow deterministic instructions for this workflow.\n\n"), 200)
	doc := append([]byte("---\nname: bench-skill\ndescription: Domain workflow handling verification and automation.\n---\n"), body...)

	for b.Loop() {
		if _, err := ParseSkillMDMeta(doc); err != nil {
			b.Fatal(err)
		}
	}
}
