// Unit tests for identifier validation, normalization, target path safety,
// backup timestamp sorting, canonical ID registries, and fuzzy suggestions.

package naming_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/naming"
)

func TestValidateSkillAndProfileNames(t *testing.T) {
	t.Parallel()

	maxLenName := strings.Repeat("a", naming.MaxIdentifierLength)
	tooLongName := strings.Repeat("a", naming.MaxIdentifierLength+1)

	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "simple", input: "code-review", wantErr: false},
		{name: "single char", input: "a", wantErr: false},
		{name: "digits", input: "v2-lint-01", wantErr: false},
		{name: "exact max length", input: maxLenName, wantErr: false},
		{name: "empty", input: "", wantErr: true},
		{name: "too long", input: tooLongName, wantErr: true},
		{name: "uppercase", input: "Code-Review", wantErr: true},
		{name: "underscore", input: "code_review", wantErr: true},
		{name: "leading hyphen", input: "-review", wantErr: true},
		{name: "trailing hyphen", input: "review-", wantErr: true},
		{name: "double hyphen", input: "code--review", wantErr: true},
		{name: "path separator", input: "foo/bar", wantErr: true},
		{name: "parent traversal", input: "..", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			errSkill := naming.ValidateSkillName(tc.input)
			if (errSkill != nil) != tc.wantErr {
				t.Errorf("ValidateSkillName(%q) err = %v, wantErr %v", tc.input, errSkill, tc.wantErr)
			}

			errProfile := naming.ValidateProfileName(tc.input)
			if (errProfile != nil) != tc.wantErr {
				t.Errorf("ValidateProfileName(%q) err = %v, wantErr %v", tc.input, errProfile, tc.wantErr)
			}
		})
	}
}

func TestNormalizeSkillName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		want     string
		wantErr  bool
		wantHint string
	}{
		{name: "already valid", input: "code-review", want: "code-review"},
		{name: "uppercase and underscores", input: "PR_Review", want: "pr-review"},
		{name: "dots and spaces", input: "  My.Cool  Skill! ", want: "my-cool-skill"},
		{name: "empty after strip", input: "___...", wantErr: true, wantHint: "--name <valid-name>"},
		{name: "empty input", input: "", wantErr: true, wantHint: "--name <valid-name>"},
		{
			name:     "exceeds max length",
			input:    strings.Repeat("A", naming.MaxIdentifierLength+1),
			wantErr:  true,
			wantHint: "--name <valid-name>",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := naming.NormalizeSkillName(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("NormalizeSkillName(%q) err = %v, wantErr %v", tc.input, err, tc.wantErr)
			}

			if tc.wantErr {
				if tc.wantHint != "" && !strings.Contains(err.Error(), tc.wantHint) {
					t.Errorf("error %q missing hint %q", err.Error(), tc.wantHint)
				}

				return
			}

			if got != tc.want {
				t.Errorf("NormalizeSkillName(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestNormalizeTargetPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "standard", input: ".agents/skills", want: ".agents/skills"},
		{name: "leading dot slash and trailing slash", input: "././.claude/skills/", want: ".claude/skills"},
		{name: "windows separators", input: `.cursor\skills\`, want: ".cursor/skills"},
		{name: "empty", input: "", wantErr: true},
		{name: "dot only", input: ".", wantErr: true},
		{name: "dot slash only", input: "./", wantErr: true},
		{name: "absolute unix", input: "/etc/skills", wantErr: true},
		{name: "absolute windows drive", input: `C:\skills`, wantErr: true},
		{name: "parent traversal", input: "../outside", wantErr: true},
		{name: "nested traversal", input: ".agents/../outside", wantErr: true},
		{name: "dot git exact", input: ".git", wantErr: true},
		{name: "dot git child", input: ".git/hooks", wantErr: true},
		{name: "dot git uppercase", input: ".GIT/hooks", wantErr: true},
		{name: "dot git nested", input: "sub/.git/hooks", wantErr: true},
		{name: "dot git nested mixed case", input: "sub/.Git/config", wantErr: true},
		{name: "leading hyphen", input: "-bad/path", wantErr: true},
		{name: "whitespace", input: ".agents/my skills", wantErr: true},
		{name: "control char", input: ".agents/skills\n", wantErr: true},
		{name: "double slash", input: ".agents//skills", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := naming.NormalizeTargetPath(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("NormalizeTargetPath(%q) err = %v, wantErr %v", tc.input, err, tc.wantErr)
			}

			if !tc.wantErr && got != tc.want {
				t.Errorf("NormalizeTargetPath(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestValidateSkillsShSegment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		seg     string
		wantErr bool
	}{
		{name: "valid owner", seg: "vercel-labs", wantErr: false},
		{name: "valid with dot and underscore", seg: "my_repo.v1", wantErr: false},
		{name: "empty", seg: "", wantErr: true},
		{name: "single dot", seg: ".", wantErr: true},
		{name: "double dot", seg: "..", wantErr: true},
		{name: "embedded double dot", seg: "foo..bar", wantErr: true},
		{name: "leading hyphen", seg: "-evil", wantErr: true},
		{name: "slash", seg: "a/b", wantErr: true},
		{name: "control char", seg: "foo\x1bbar", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := naming.ValidateSkillsShSegment(tc.seg)
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateSkillsShSegment(%q) err = %v, wantErr %v", tc.seg, err, tc.wantErr)
			}
		})
	}
}

func TestBackupTimestampAndSorting(t *testing.T) {
	t.Parallel()

	ts, suffix, err := naming.ParseBackupTimestamp("20260412T153000Z")
	if err != nil {
		t.Fatalf("ParseBackupTimestamp unexpected error: %v", err)
	}

	wantTime := time.Date(2026, 4, 12, 15, 30, 0, 0, time.UTC)
	if !ts.Equal(wantTime) || suffix != 0 {
		t.Errorf("got (%v, %d), want (%v, 0)", ts, suffix, wantTime)
	}

	ts2, suffix2, err := naming.ParseBackupTimestamp("20260412T153000Z-10")
	if err != nil {
		t.Fatalf("ParseBackupTimestamp suffixed unexpected error: %v", err)
	}

	if !ts2.Equal(wantTime) || suffix2 != 10 {
		t.Errorf("got (%v, %d), want (%v, 10)", ts2, suffix2, wantTime)
	}

	invalid := []string{"", "20260230T000000Z", "20260412T153000Z-", "20260412T153000Z-abc", "../20260412T153000Z"}
	for _, bad := range invalid {
		if _, _, err := naming.ParseBackupTimestamp(bad); err == nil {
			t.Errorf("ParseBackupTimestamp(%q) succeeded, want error", bad)
		}
	}

	dirs := []string{
		"foo-20260412T153000Z",
		"foo-20260412T153000Z-2",
		"foo-20260412T153000Z-10",
		"foo-20260411T100000Z",
		"foo-20260413T000000Z",
	}
	slices.SortFunc(dirs, naming.CompareBackupDirs)

	want := []string{
		"foo-20260413T000000Z",
		"foo-20260412T153000Z-10",
		"foo-20260412T153000Z-2",
		"foo-20260412T153000Z",
		"foo-20260411T100000Z",
	}
	if !slices.Equal(dirs, want) {
		t.Errorf("sorted dirs = %v, want %v", dirs, want)
	}
}

func TestCanonicalIDs(t *testing.T) {
	t.Parallel()

	const mutatedValue = "mutated"

	rules := naming.AllLintRuleIDs()
	if len(rules) != 10 {
		t.Fatalf("len(AllLintRuleIDs()) = %d, want 10", len(rules))
	}

	for _, id := range rules {
		if !naming.IsValidLintRuleID(id) {
			t.Errorf("IsValidLintRuleID(%q) = false, want true", id)
		}
	}

	if naming.IsValidLintRuleID("not-a-rule") {
		t.Error("IsValidLintRuleID(\"not-a-rule\") = true, want false")
	}

	// Verify callers cannot mutate package state.
	rules[0] = mutatedValue

	if naming.AllLintRuleIDs()[0] == mutatedValue {
		t.Error("AllLintRuleIDs returned mutable backing slice")
	}

	checks := naming.AllDoctorCheckIDs()
	if len(checks) != 15 {
		t.Fatalf("len(AllDoctorCheckIDs()) = %d, want 15", len(checks))
	}

	for _, id := range checks {
		if !naming.IsValidDoctorCheckID(id) {
			t.Errorf("IsValidDoctorCheckID(%q) = false, want true", id)
		}
	}

	if naming.IsValidDoctorCheckID("not-a-check") {
		t.Error("IsValidDoctorCheckID(\"not-a-check\") = true, want false")
	}

	checks[0] = mutatedValue

	if naming.AllDoctorCheckIDs()[0] == mutatedValue {
		t.Error("AllDoctorCheckIDs returned mutable backing slice")
	}
}

func TestSuggest(t *testing.T) {
	t.Parallel()

	candidates := []string{"version", "help", "version", "verify"}

	got := naming.Suggest("versin", candidates, 3)
	if len(got) == 0 || got[0] != "version" {
		t.Fatalf("Suggest(\"versin\") = %v, want first match \"version\"", got)
	}

	if gotNone := naming.Suggest("zzzzzzzzzz", candidates, 3); len(gotNone) != 0 {
		t.Errorf("Suggest distant input = %v, want empty", gotNone)
	}

	if gotEmpty := naming.Suggest("", candidates, 3); gotEmpty != nil {
		t.Errorf("Suggest empty input = %v, want nil", gotEmpty)
	}
}

func TestIsSkillsShHost(t *testing.T) {
	t.Parallel()

	cases := []struct {
		host string
		want bool
	}{
		{host: "skills.sh", want: true},
		{host: "www.skills.sh", want: true},
		{host: "SKILLS.SH", want: true},
		{host: "WWW.SKILLS.SH", want: true},
		{host: "skills.sh.", want: true},
		{host: "www.skills.sh.", want: true},
		{host: "skills.sh..", want: false},
		{host: "github.com", want: false},
		{host: "not-skills.sh", want: false},
	}

	for _, tc := range cases {
		if got := naming.IsSkillsShHost(tc.host); got != tc.want {
			t.Errorf("IsSkillsShHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}
