// Package skill provides SKILL.md YAML frontmatter parsing, deterministic
// token estimation, and lint-clean skill scaffolding.
package skill

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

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

// SkillMetadata holds the extracted frontmatter metadata, line offsets, and
// body byte length of a SKILL.md document without cloning the Markdown body.
type SkillMetadata struct {
	Name                 string
	Description          string
	HasName              bool
	HasDescription       bool
	NameLine             int
	DescriptionLine      int
	FrontmatterStartLine int
	FrontmatterEndLine   int
	BodyStartLine        int
	BodyBytes            int
}

// ParseSkillMD parses YAML frontmatter and body bytes from a SKILL.md file.
func ParseSkillMD(data []byte) (ParsedSkill, error) {
	parsed, _, err := parseSkillMD(data, true)
	if err != nil {
		return ParsedSkill{}, err
	}

	return parsed, nil
}

// ParseSkillMDMeta parses YAML frontmatter and body byte length from a SKILL.md
// file without cloning the Markdown body bytes.
func ParseSkillMDMeta(data []byte) (SkillMetadata, error) {
	parsed, bodyLen, err := parseSkillMD(data, false)
	if err != nil {
		return SkillMetadata{}, err
	}

	return SkillMetadata{
		Name:                 parsed.Name,
		Description:          parsed.Description,
		HasName:              parsed.HasName,
		HasDescription:       parsed.HasDescription,
		NameLine:             parsed.NameLine,
		DescriptionLine:      parsed.DescriptionLine,
		FrontmatterStartLine: parsed.FrontmatterStartLine,
		FrontmatterEndLine:   parsed.FrontmatterEndLine,
		BodyStartLine:        parsed.BodyStartLine,
		BodyBytes:            bodyLen,
	}, nil
}

// parseSkillMD extracts frontmatter bounded by opening and closing --- fences,
// parses it via the fast path when eligible (falling back to yaml.v3 otherwise),
// and optionally clones the body slice.
func parseSkillMD(data []byte, cloneBody bool) (ParsedSkill, int, error) {
	bodyBase := data
	if bytes.HasPrefix(bodyBase, []byte{0xEF, 0xBB, 0xBF}) {
		bodyBase = bodyBase[3:]
	}

	fmBytes, closeLine, bodyStartOff, err := extractFrontmatter(bodyBase)
	if err != nil {
		return ParsedSkill{}, 0, err
	}

	parsed, ok, err := parseFrontmatterFast(fmBytes)
	if err != nil {
		return ParsedSkill{}, 0, err
	}

	if !ok {
		parsed, err = parseFrontmatterYAML(fmBytes, max(closeLine-1, 2))
		if err != nil {
			return ParsedSkill{}, 0, err
		}
	}

	parsed.FrontmatterStartLine = 1
	parsed.FrontmatterEndLine = closeLine
	parsed.BodyStartLine = closeLine + 1

	bodySlice := bodyBase[bodyStartOff:]
	if cloneBody {
		parsed.Body = bytes.Clone(bodySlice)
	}

	return parsed, len(bodySlice), nil
}

// extractFrontmatter scans bodyBase line by line until the closing --- fence,
// returning the frontmatter slice, 1-indexed closing fence line number, and
// byte offset where the Markdown body begins. Bytes after the closing fence are
// never scanned.
func extractFrontmatter(bodyBase []byte) ([]byte, int, int, error) {
	if len(bodyBase) == 0 {
		return nil, 0, 0, &FrontmatterError{
			Line:    1,
			Message: "missing opening --- frontmatter fence",
		}
	}

	line1, pos, hasNext := nextLineBytes(bodyBase, 0)
	if !isFenceLineBytes(line1) {
		return nil, 0, 0, &FrontmatterError{
			Line:    1,
			Message: "missing opening --- frontmatter fence",
		}
	}

	if !hasNext {
		return nil, 0, 0, &FrontmatterError{
			Line:    1,
			Message: "missing closing --- frontmatter fence",
		}
	}

	fmStartOff := pos
	lineNum := 2

	for pos < len(bodyBase) {
		lineStart := pos
		line, nextPos, _ := nextLineBytes(bodyBase, pos)

		if isFenceLineBytes(line) {
			return bodyBase[fmStartOff:lineStart], lineNum, nextPos, nil
		}

		pos = nextPos
		lineNum++
	}

	return nil, 0, 0, &FrontmatterError{
		Line:    1,
		Message: "missing closing --- frontmatter fence",
	}
}

// nextLineBytes returns the line starting at start (with trailing CR/LF
// stripped), the byte offset immediately after its newline (or len(data)), and
// whether more bytes follow that newline.
func nextLineBytes(data []byte, start int) ([]byte, int, bool) {
	nl := bytes.IndexByte(data[start:], '\n')
	if nl < 0 {
		return bytes.TrimSuffix(data[start:], []byte{'\r'}), len(data), false
	}

	end := start + nl
	nextPos := end + 1

	return bytes.TrimSuffix(data[start:end], []byte{'\r'}), nextPos, nextPos < len(data)
}

// isFenceLineBytes reports whether line is a YAML document separator fence
// ("---") with optional trailing horizontal whitespace.
func isFenceLineBytes(line []byte) bool {
	end := len(line)
	for end > 0 && (line[end-1] == ' ' || line[end-1] == '\t') {
		end--
	}

	return end == 3 && line[0] == '-' && line[1] == '-' && line[2] == '-'
}

// parseFrontmatterFast parses simple single-line plain "key: value" frontmatter
// without invoking yaml.v3. It returns (parsed, true, nil) on success,
// (ParsedSkill{}, true, err) on a duplicate key in otherwise fast-path-valid
// frontmatter, and (ParsedSkill{}, false, nil) whenever any complex YAML
// construct or syntax error requires delegation to parseFrontmatterYAML.
func parseFrontmatterFast(fmBytes []byte) (ParsedSkill, bool, error) {
	if len(bytes.TrimSpace(fmBytes)) == 0 {
		return ParsedSkill{}, true, nil
	}

	var (
		parsed   ParsedSkill
		seenBuf  [8]string
		seenKeys map[string]bool
		dupKey   string
		dupLine  int
	)

	seen := seenBuf[:0]
	pos := 0
	lineNum := 2

	for pos < len(fmBytes) {
		line, nextPos, _ := nextLineBytes(fmBytes, pos)
		pos = nextPos

		if len(line) == 0 {
			lineNum++

			continue
		}

		keyBytes, valBytes, ok := parseFastKeyValueLine(line)
		if !ok {
			return ParsedSkill{}, false, nil
		}

		key := internKnownKey(keyBytes)
		if hasSeenFastKey(seen, seenKeys, key) {
			if dupLine == 0 {
				dupKey = key
				dupLine = lineNum
			}
		} else {
			seen, seenKeys = recordFastKey(seen, seenKeys, key)
		}

		if dupLine == 0 {
			recordFastKnownField(&parsed, key, valBytes, lineNum)
		}

		lineNum++
	}

	if dupLine > 0 {
		return ParsedSkill{}, true, &FrontmatterError{
			Line:    dupLine,
			Message: fmt.Sprintf("duplicate frontmatter key %q", dupKey),
		}
	}

	return parsed, true, nil
}

// parseFastKeyValueLine parses a single unindented plain "key: value" line.
// It returns ok=false whenever quotes, escapes, block scalars, flow
// collections, comments, anchors, aliases, tags, null literals, tabs, control
// bytes, or potential multi-line/syntax-error forms are present.
func parseFastKeyValueLine(line []byte) ([]byte, []byte, bool) {
	if len(line) == 0 || !isFastKeyStart(line[0]) {
		return nil, nil, false
	}

	colonIdx := -1

	for i, b := range line {
		if b == ':' {
			colonIdx = i

			break
		}

		if !isFastKeyByte(b) {
			return nil, nil, false
		}
	}

	if colonIdx <= 0 || colonIdx+1 >= len(line) || line[colonIdx+1] != ' ' {
		return nil, nil, false
	}

	valBytes := trimASCIISpaces(line[colonIdx+1:])
	if !isFastPlainScalar(valBytes) {
		return nil, nil, false
	}

	return line[:colonIdx], valBytes, true
}

// isFastKeyStart reports whether b can start a simple plain YAML key on the
// fast path.
func isFastKeyStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

// isFastKeyByte reports whether b can appear in a simple plain YAML key on the
// fast path.
func isFastKeyByte(b byte) bool {
	return isFastKeyStart(b) || (b >= '0' && b <= '9') || b == '-'
}

// trimASCIISpaces strips leading and trailing ASCII space (' ') bytes.
func trimASCIISpaces(b []byte) []byte {
	start := 0
	for start < len(b) && b[start] == ' ' {
		start++
	}

	end := len(b)
	for end > start && b[end-1] == ' ' {
		end--
	}

	return b[start:end]
}

// isFastPlainScalar reports whether val is a non-empty, single-line plain YAML
// 1.2 scalar guaranteed to have identical semantics without invoking yaml.v3.
func isFastPlainScalar(val []byte) bool {
	if len(val) == 0 || isYAMLNullLiteral(val) || isFastScalarDisallowedFirst(val[0]) {
		return false
	}

	hasNonASCII := false

	for i, b := range val {
		if b < 0x20 || b == 0x7F || isFastScalarDisallowedByte(b) {
			return false
		}

		if b == ':' && (i+1 == len(val) || val[i+1] == ' ') {
			return false
		}

		if b >= utf8.RuneSelf {
			hasNonASCII = true
		}
	}

	return !hasNonASCII || utf8.Valid(val)
}

// isFastScalarDisallowedFirst reports whether b is a YAML indicator character
// that cannot start a plain scalar on the fast path.
func isFastScalarDisallowedFirst(b byte) bool {
	switch b {
	case '-', '?', ':', ',', '%', '@', '`', '~':
		return true
	default:
		return isFastScalarDisallowedByte(b)
	}
}

// isFastScalarDisallowedByte reports whether b triggers fallback to yaml.v3
// anywhere inside a fast-path plain scalar.
func isFastScalarDisallowedByte(b byte) bool {
	switch b {
	case '"', '\'', '\\', '#', '[', ']', '{', '}', '&', '*', '!', '|', '>':
		return true
	default:
		return false
	}
}

// isYAMLNullLiteral reports whether val is a YAML 1.2 Core Schema null literal.
func isYAMLNullLiteral(val []byte) bool {
	if len(val) == 1 && val[0] == '~' {
		return true
	}

	return len(val) == 4 && (bytes.Equal(val, []byte("null")) ||
		bytes.Equal(val, []byte("Null")) ||
		bytes.Equal(val, []byte("NULL")))
}

// internKnownKey returns the constant string for known frontmatter keys to
// avoid allocating a string per key on the fast path.
func internKnownKey(keyBytes []byte) string {
	switch {
	case bytes.Equal(keyBytes, []byte("name")):
		return "name"
	case bytes.Equal(keyBytes, []byte("description")):
		return "description"
	default:
		return string(keyBytes)
	}
}

// hasSeenFastKey reports whether key has already been seen in the current
// frontmatter mapping.
func hasSeenFastKey(seen []string, seenMap map[string]bool, key string) bool {
	if seenMap != nil {
		return seenMap[key]
	}

	return slices.Contains(seen, key)
}

// recordFastKey records key in the stack slice, spilling to a map only when
// frontmatter has more than cap(seen) top-level keys.
func recordFastKey(seen []string, seenMap map[string]bool, key string) ([]string, map[string]bool) {
	if seenMap != nil {
		seenMap[key] = true

		return seen, seenMap
	}

	if len(seen) < cap(seen) {
		return append(seen, key), nil
	}

	seenMap = make(map[string]bool, len(seen)+4)
	for _, existing := range seen {
		seenMap[existing] = true
	}

	seenMap[key] = true

	return seen, seenMap
}

// recordFastKnownField populates name or description on parsed without
// allocating strings for unrecognized keys.
func recordFastKnownField(parsed *ParsedSkill, key string, valBytes []byte, lineNum int) {
	switch key {
	case "name":
		parsed.NameLine = lineNum
		parsed.HasName = true
		parsed.Name = string(valBytes)
	case "description":
		parsed.DescriptionLine = lineNum
		parsed.HasDescription = true
		parsed.Description = string(valBytes)
	}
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
