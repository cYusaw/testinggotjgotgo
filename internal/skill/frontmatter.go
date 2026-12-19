// Package skill provides SKILL.md YAML frontmatter parsing, deterministic
// token estimation, and lint-clean skill scaffolding.
package skill

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ErrInvalidFrontmatter is returned when SKILL.md frontmatter is missing or
// cannot be parsed as a valid YAML mapping.
var ErrInvalidFrontmatter = errors.New("invalid frontmatter")

// FrontmatterError reports a frontmatter syntax error along with its 1-indexed
// line number in SKILL.md.
type FrontmatterError struct {
	Line    int
	Message string
}

// Error implements the error interface.
func (e *FrontmatterError) Error() string {
	return fmt.Sprintf("line %d: %s", e.Line, e.Message)
}

// Unwrap returns ErrInvalidFrontmatter for errors.Is checks.
func (*FrontmatterError) Unwrap() error {
	return ErrInvalidFrontmatter
}

// ParsedSkill holds the extracted frontmatter metadata, line offsets, and body
// bytes of a SKILL.md document.
type ParsedSkill struct {
	Name                 string
	Description          string
	HasName              bool
	HasDescription       bool
	NameLine             int
	DescriptionLine      int
	FrontmatterStartLine int
	FrontmatterEndLine   int
	BodyStartLine        int
	Body                 []byte
}

// sourceLine stores a single line's content (without CR/LF), its 1-indexed line
// number, and the byte offset in the original buffer immediately after its
// line ending.
type sourceLine struct {
	text    string
	lineNum int
	endOff  int
}

// ParseSkillMD parses YAML frontmatter and body bytes from a SKILL.md file.
func ParseSkillMD(data []byte) (ParsedSkill, error) {
	bodyBase := data
	if bytes.HasPrefix(bodyBase, []byte{0xEF, 0xBB, 0xBF}) {
		bodyBase = bodyBase[3:]
	}

	lines := splitLinesWithOffsets(bodyBase)
	if len(lines) == 0 || !isFenceLine(lines[0].text) {
		return ParsedSkill{}, &FrontmatterError{
			Line:    1,
			Message: "missing opening --- frontmatter fence",
		}
	}

	closeIdx := -1

	for i := 1; i < len(lines); i++ {
		if isFenceLine(lines[i].text) {
			closeIdx = i

			break
		}
	}

	if closeIdx < 0 {
		return ParsedSkill{}, &FrontmatterError{
			Line:    1,
			Message: "missing closing --- frontmatter fence",
		}
	}

	var fmBytes []byte
	if closeIdx > 1 {
		fmBytes = bodyBase[lines[0].endOff:lines[closeIdx-1].endOff]
	}

	parsed, err := parseFrontmatterYAML(fmBytes, max(closeIdx, 2))
	if err != nil {
		return ParsedSkill{}, err
	}

	parsed.FrontmatterStartLine = 1
	parsed.FrontmatterEndLine = lines[closeIdx].lineNum
	parsed.BodyStartLine = lines[closeIdx].lineNum + 1
	parsed.Body = bytes.Clone(bodyBase[lines[closeIdx].endOff:])

	return parsed, nil
}

// splitLinesWithOffsets splits data into lines while tracking each line's
// 1-indexed line number and the byte offset immediately after its newline.
func splitLinesWithOffsets(data []byte) []sourceLine {
	if len(data) == 0 {
		return nil
	}

	var lines []sourceLine

	start := 0
	lineNum := 1

	for start < len(data) {
		nl := bytes.IndexByte(data[start:], '\n')
		if nl < 0 {
			raw := bytes.TrimSuffix(data[start:], []byte{'\r'})
			lines = append(lines, sourceLine{
				text:    string(raw),
				lineNum: lineNum,
				endOff:  len(data),
			})

			break
		}

		end := start + nl
		raw := bytes.TrimSuffix(data[start:end], []byte{'\r'})
		lines = append(lines, sourceLine{
			text:    string(raw),
			lineNum: lineNum,
			endOff:  end + 1,
		})

		start = end + 1
		lineNum++
	}

	return lines
}

// isFenceLine reports whether text is a YAML document separator fence ("---")
// with optional trailing horizontal whitespace.
func isFenceLine(text string) bool {
	return strings.TrimRight(text, " \t") == "---"
}

// parseFrontmatterYAML decodes the YAML bytes between the opening and closing
// frontmatter fences into a ParsedSkill, adjusting YAML line numbers by +1 so
// they match 1-indexed SKILL.md lines.
func parseFrontmatterYAML(fmBytes []byte, fallbackLine int) (ParsedSkill, error) {
	if len(bytes.TrimSpace(fmBytes)) == 0 {
		return ParsedSkill{}, nil
	}

	dec := yaml.NewDecoder(bytes.NewReader(fmBytes))

	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return ParsedSkill{}, nil
		}

		return ParsedSkill{}, wrapYAMLError(err, fallbackLine)
	}

	var trailing yaml.Node
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return ParsedSkill{}, wrapYAMLError(err, fallbackLine)
		}

		return ParsedSkill{}, &FrontmatterError{
			Line:    trailing.Line + 1,
			Message: "unexpected multiple YAML documents in frontmatter",
		}
	}

	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return ParsedSkill{}, nil
	}

	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return ParsedSkill{}, nil
	}

	if root.Kind != yaml.MappingNode {
		return ParsedSkill{}, &FrontmatterError{
			Line:    max(root.Line+1, 2),
			Message: "frontmatter must be a YAML mapping",
		}
	}

	return extractFrontmatterMapping(root)
}

// extractFrontmatterMapping walks top-level key/value pairs in root, rejecting
// duplicate keys and extracting name and description scalar values.
func extractFrontmatterMapping(root *yaml.Node) (ParsedSkill, error) {
	var parsed ParsedSkill

	seenKeys := make(map[string]bool, len(root.Content)/2)

	for i := 0; i+1 < len(root.Content); i += 2 {
		keyNode := root.Content[i]
		valNode := root.Content[i+1]

		if keyNode.Kind != yaml.ScalarNode {
			return ParsedSkill{}, &FrontmatterError{
				Line:    keyNode.Line + 1,
				Message: "frontmatter key must be a scalar",
			}
		}

		key := keyNode.Value
		lineNum := keyNode.Line + 1

		if seenKeys[key] {
			return ParsedSkill{}, &FrontmatterError{
				Line:    lineNum,
				Message: fmt.Sprintf("duplicate frontmatter key %q", key),
			}
		}

		seenKeys[key] = true

		val, hasScalar := extractScalarString(valNode)
		recordKnownField(&parsed, key, val, hasScalar, lineNum)
	}

	return parsed, nil
}

// extractScalarString resolves aliases and returns the scalar string value if
// node is a non-null YAML scalar.
func extractScalarString(node *yaml.Node) (string, bool) {
	if node == nil {
		return "", false
	}

	if node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}

	if node.Kind != yaml.ScalarNode || node.Tag == "!!null" {
		return "", false
	}

	return node.Value, true
}

// recordKnownField stores recognized top-level frontmatter fields (name and
// description) onto parsed along with their 1-indexed line numbers.
func recordKnownField(parsed *ParsedSkill, key, val string, hasScalar bool, lineNum int) {
	switch key {
	case "name":
		parsed.NameLine = lineNum
		if hasScalar && strings.TrimSpace(val) != "" {
			parsed.HasName = true
			parsed.Name = val
		}
	case "description":
		parsed.DescriptionLine = lineNum
		if hasScalar && strings.TrimSpace(val) != "" {
			parsed.HasDescription = true
			parsed.Description = val
		}
	}
}

// wrapYAMLError converts a go.yaml.in/yaml/v3 error into a FrontmatterError
// with a 1-indexed SKILL.md line number.
func wrapYAMLError(err error, fallbackLine int) error {
	msg := strings.TrimPrefix(err.Error(), "yaml: ")
	lineNum := fallbackLine

	if after, ok := strings.CutPrefix(msg, "line "); ok {
		if colonIdx := strings.IndexByte(after, ':'); colonIdx > 0 {
			if n, parseErr := strconv.Atoi(after[:colonIdx]); parseErr == nil && n > 0 {
				lineNum = n + 1
				msg = strings.TrimSpace(after[colonIdx+1:])
			}
		}
	}

	return &FrontmatterError{
		Line:    lineNum,
		Message: msg,
	}
}
