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
			wantErrLine: 3,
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
