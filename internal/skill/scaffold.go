// File scaffold.go renders a concise, lint-clean SKILL.md template for newly
// authored skills.

package skill

import (
	"fmt"
	"strings"
)

// defaultScaffoldDescription is used when RenderScaffold is called with an
// empty or whitespace-only description.
const defaultScaffoldDescription = "Describe when and how to use this skill."

// RenderScaffold returns a concise SKILL.md document with valid YAML
// frontmatter and starter sections that passes strict lint checks out of the
// box.
func RenderScaffold(name, description string) string {
	desc := strings.TrimSpace(description)
	if desc == "" {
		desc = defaultScaffoldDescription
	}

	return fmt.Sprintf(
		"---\nname: %s\ndescription: %s\n---\n\n# %s\n\n## When to Use\n\nDescribe the tasks and triggers where this skill applies.\n\n## Instructions\n\nAdd step-by-step guidance for the agent here.\n",
		formatYAMLScalar(name),
		formatYAMLScalar(desc),
		name,
	)
}

// formatYAMLScalar returns s as a plain YAML scalar when safe, or as a
// double-quoted YAML string when it contains characters that could alter YAML
// parsing.
func formatYAMLScalar(s string) string {
	if !needsYAMLQuoting(s) {
		return s
	}

	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')

	for i := range len(s) {
		ch := s[i]
		switch {
		case ch == '\\':
			b.WriteString(`\\`)
		case ch == '"':
			b.WriteString(`\"`)
		case ch == '\n':
			b.WriteString(`\n`)
		case ch == '\r':
			b.WriteString(`\r`)
		case ch == '\t':
			b.WriteString(`\t`)
		case ch < 0x20 || ch == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, ch)
		default:
			b.WriteByte(ch)
		}
	}

	b.WriteByte('"')

	return b.String()
}

// needsYAMLQuoting reports whether s requires quoting to round-trip safely
// through ParseSkillMD.
func needsYAMLQuoting(s string) bool {
	if s == "" || strings.TrimSpace(s) != s || isYAMLReservedLiteral(s) {
		return true
	}

	switch s[0] {
	case '"', '\'', '|', '>', '[', ']', '{', '}', ',', '?', ':', '#', '-', '&', '*', '!', '%', '@', '`':
		return true
	}

	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f || s[i] == '"' {
			return true
		}
	}

	if strings.Contains(s, ": ") || strings.HasSuffix(s, ":") || strings.Contains(s, " #") {
		return true
	}

	return false
}

// isYAMLReservedLiteral reports whether s is a YAML 1.2 null or boolean
// literal that standard YAML parsers would not decode as a string if unquoted.
func isYAMLReservedLiteral(s string) bool {
	switch s {
	case "~", "null", "Null", "NULL", "true", "True", "TRUE", "false", "False", "FALSE":
		return true
	default:
		return false
	}
}
