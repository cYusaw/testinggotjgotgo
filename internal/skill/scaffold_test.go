package skill

import (
	"strings"
	"testing"
)

func TestRenderScaffold(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		skill    string
		desc     string
		wantDesc string
	}{
		{
			name:     "default description when empty",
			skill:    testSkillName,
			desc:     "",
			wantDesc: defaultScaffoldDescription,
		},
		{
			name:     "custom plain description",
			skill:    "go-review",
			desc:     "Reviews Go pull requests for concurrency bugs.",
			wantDesc: "Reviews Go pull requests for concurrency bugs.",
		},
		{
			name:     "description with yaml special chars",
			skill:    "special-skill",
			desc:     "Handles: \"quotes\", #hashes, and\nnewlines",
			wantDesc: "Handles: \"quotes\", #hashes, and\nnewlines",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rendered := RenderScaffold(tt.skill, tt.desc)

			parsed, err := ParseSkillMD([]byte(rendered))
			if err != nil {
				t.Fatalf("ParseSkillMD(RenderScaffold) error = %v\ncontent:\n%s", err, rendered)
			}

			if !parsed.HasName || parsed.Name != tt.skill {
				t.Errorf("Name = (%q, %v), want (%q, true)", parsed.Name, parsed.HasName, tt.skill)
			}

			if !parsed.HasDescription || parsed.Description != tt.wantDesc {
				t.Errorf("Description = (%q, %v), want (%q, true)", parsed.Description, parsed.HasDescription, tt.wantDesc)
			}

			if !strings.Contains(string(parsed.Body), "# "+tt.skill) {
				t.Errorf("body missing heading for %q: %s", tt.skill, parsed.Body)
			}
		})
	}
}
