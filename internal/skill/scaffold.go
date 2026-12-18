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
// through ParseSkillMD and standard YAML 1.2 Core Schema parsers.
func needsYAMLQuoting(s string) bool {
	if s == "" || strings.TrimSpace(s) != s || isYAMLReservedLiteral(s) || isYAMLNumericLiteral(s) {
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

// isYAMLNumericLiteral reports whether s matches a YAML 1.2 Core Schema
// integer, floating-point, infinity, or NaN literal.
func isYAMLNumericLiteral(s string) bool {
	if s == "" {
		return false
	}

	switch strings.ToLower(s) {
	case ".inf", "+.inf", "-.inf", ".nan":
		return true
	}

	if strings.HasPrefix(s, "0x") && len(s) > 2 && isAllHexDigits(s[2:]) {
		return true
	}

	if strings.HasPrefix(s, "0o") && len(s) > 2 && isAllOctalDigits(s[2:]) {
		return true
	}

	return isYAMLDecimalNumber(s)
}

// isYAMLDecimalNumber reports whether s matches a YAML 1.2 decimal integer or
// floating-point literal: [+-]?([0-9]+(\.[0-9]*)?|\.[0-9]+)([eE][+-]?[0-9]+)?.
func isYAMLDecimalNumber(s string) bool {
	i := skipOptionalSign(s, 0)
	if i >= len(s) {
		return false
	}

	i, digitsBefore := skipASCIIDigits(s, i)
	digitsAfter := 0

	if i < len(s) && s[i] == '.' {
		i, digitsAfter = skipASCIIDigits(s, i+1)
	}

	if digitsBefore == 0 && digitsAfter == 0 {
		return false
	}

	if i == len(s) {
		return true
	}

	return isYAMLExponent(s[i:])
}

func skipOptionalSign(s string, i int) int {
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		return i + 1
	}

	return i
}

func skipASCIIDigits(s string, i int) (int, int) {
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}

	return i, i - start
}

func isYAMLExponent(s string) bool {
	if len(s) < 2 || (s[0] != 'e' && s[0] != 'E') {
		return false
	}

	i := skipOptionalSign(s, 1)
	end, digits := skipASCIIDigits(s, i)

	return digits > 0 && end == len(s)
}

func isAllHexDigits(s string) bool {
	for i := range len(s) {
		ch := s[i]
		isDigit := ch >= '0' && ch <= '9'
		isHex := (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')

		if !isDigit && !isHex {
			return false
		}
	}

	return true
}

func isAllOctalDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '7' {
			return false
		}
	}

	return true
}
