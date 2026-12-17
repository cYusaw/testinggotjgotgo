// Package skill provides zero-dependency SKILL.md YAML frontmatter parsing,
// deterministic token estimation, and lint-clean skill scaffolding.
package skill

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ErrInvalidFrontmatter is returned when SKILL.md frontmatter is missing or
// cannot be parsed under the supported YAML subset.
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
//
// Supported YAML features include opening and closing --- fences, plain,
// single-quoted, and double-quoted scalars, literal (|) and folded (>) block
// scalars, # comments, and indented nested mappings or sequences.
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

	fmLines := lines[1:closeIdx]

	parsed, err := parseFrontmatterLines(fmLines)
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

// parseFrontmatterLines parses top-level YAML mapping entries inside the
// frontmatter fences.
func parseFrontmatterLines(lines []sourceLine) (ParsedSkill, error) {
	var parsed ParsedSkill

	seenKeys := make(map[string]bool)

	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line.text)

		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			i++

			continue
		}

		if err := checkNoTabIndent(line); err != nil {
			return ParsedSkill{}, err
		}

		if leadingSpaces(line.text) > 0 {
			return ParsedSkill{}, &FrontmatterError{
				Line:    line.lineNum,
				Message: "unexpected indentation at top level",
			}
		}

		key, rawVal, err := splitMappingEntry(line)
		if err != nil {
			return ParsedSkill{}, err
		}

		if seenKeys[key] {
			return ParsedSkill{}, &FrontmatterError{
				Line:    line.lineNum,
				Message: fmt.Sprintf("duplicate frontmatter key %q", key),
			}
		}

		seenKeys[key] = true

		val, hasScalar, nextIdx, err := parseEntryValue(lines, i, rawVal)
		if err != nil {
			return ParsedSkill{}, err
		}

		recordKnownField(&parsed, key, val, hasScalar, line.lineNum)

		i = nextIdx
	}

	return parsed, nil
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

// checkNoTabIndent rejects lines whose leading indentation contains a tab
// character, which YAML forbids for indentation.
func checkNoTabIndent(line sourceLine) error {
	for _, r := range line.text {
		if r == ' ' {
			continue
		}

		if r == '\t' {
			return &FrontmatterError{
				Line:    line.lineNum,
				Message: "tabs are not allowed for YAML indentation",
			}
		}

		break
	}

	return nil
}

// leadingSpaces counts the number of leading ASCII space characters in s.
func leadingSpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}

	return n
}

// splitMappingEntry splits a top-level "key: value" line into its key and
// remaining raw value text.
func splitMappingEntry(line sourceLine) (string, string, error) {
	colonIdx := findMappingColon(line.text)
	if colonIdx <= 0 {
		return "", "", &FrontmatterError{
			Line:    line.lineNum,
			Message: "expected key: value mapping entry",
		}
	}

	key := strings.TrimSpace(line.text[:colonIdx])
	if key == "" {
		return "", "", &FrontmatterError{
			Line:    line.lineNum,
			Message: "empty mapping key",
		}
	}

	rest := line.text[colonIdx+1:]

	return key, strings.TrimLeft(rest, " \t"), nil
}

// findMappingColon locates the mapping separator colon in s outside single- or
// double-quoted strings. A valid YAML mapping colon must be followed by
// end-of-line, space, or tab.
func findMappingColon(s string) int {
	quote := byte(0)

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			i, quote = advanceQuotedChar(s, i, quote)

			continue
		}

		if i == 0 && (ch == '"' || ch == '\'') {
			quote = ch

			continue
		}

		if ch == ':' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t') {
			return i
		}
	}

	return -1
}

// advanceQuotedChar advances past one character inside a single- or
// double-quoted YAML span, handling backslash and doubled-apostrophe escapes.
func advanceQuotedChar(s string, i int, quote byte) (int, byte) {
	ch := s[i]
	if quote == '"' && ch == '\\' && i+1 < len(s) {
		return i + 1, quote
	}

	if ch != quote {
		return i, quote
	}

	if quote == '\'' && i+1 < len(s) && s[i+1] == '\'' {
		return i + 1, quote
	}

	return i, 0
}

// parseEntryValue parses the value portion of a top-level mapping entry,
// returning the parsed string, whether a scalar value was present, and the
// index of the next line to process.
func parseEntryValue(lines []sourceLine, idx int, rawVal string) (string, bool, int, error) {
	lineNum := lines[idx].lineNum

	if rawVal == "" || strings.HasPrefix(rawVal, "#") {
		nextIdx, err := consumeNestedBlock(lines, idx+1, 0)
		if err != nil {
			return "", false, 0, err
		}

		return "", false, nextIdx, nil
	}

	if rawVal[0] == '|' || rawVal[0] == '>' {
		val, nextIdx, err := parseBlockScalar(lines, idx, rawVal)
		if err != nil {
			return "", false, 0, err
		}

		return val, true, nextIdx, nil
	}

	if rawVal[0] == '"' {
		val, err := parseDoubleQuoted(rawVal, lineNum)
		if err != nil {
			return "", false, 0, err
		}

		return val, true, idx + 1, nil
	}

	if rawVal[0] == '\'' {
		val, err := parseSingleQuoted(rawVal, lineNum)
		if err != nil {
			return "", false, 0, err
		}

		return val, true, idx + 1, nil
	}

	val, err := parsePlainScalar(rawVal, lineNum)
	if err != nil {
		return "", false, 0, err
	}

	if isYAMLNullLiteral(val) {
		return "", false, idx + 1, nil
	}

	return val, true, idx + 1, nil
}

// blockScalarHeader holds parsed options from a | or > block scalar header.
type blockScalarHeader struct {
	folded      bool
	chomp       byte // 0 = clip, '-' = strip, '+' = keep
	explicitInd int
}

// parseBlockScalarHeader parses a YAML block scalar header such as "|", "|-",
// ">+", "|2", or ">- # comment".
func parseBlockScalarHeader(raw string, lineNum int) (blockScalarHeader, error) {
	hdr := blockScalarHeader{folded: raw[0] == '>'}
	rest := raw[1:]

	if commentIdx := findInlineComment(rest, false); commentIdx >= 0 {
		rest = rest[:commentIdx]
	}

	rest = strings.TrimSpace(rest)

	for i := range len(rest) {
		ch := rest[i]
		switch {
		case ch == '-' || ch == '+':
			if hdr.chomp != 0 {
				return blockScalarHeader{}, &FrontmatterError{
					Line:    lineNum,
					Message: "duplicate block scalar chomping indicator",
				}
			}

			hdr.chomp = ch
		case ch >= '1' && ch <= '9':
			if hdr.explicitInd != 0 {
				return blockScalarHeader{}, &FrontmatterError{
					Line:    lineNum,
					Message: "duplicate block scalar indentation indicator",
				}
			}

			hdr.explicitInd = int(ch - '0')
		default:
			return blockScalarHeader{}, &FrontmatterError{
				Line:    lineNum,
				Message: fmt.Sprintf("invalid block scalar header %q", raw),
			}
		}
	}

	return hdr, nil
}

// parseBlockScalar reads a YAML literal (|) or folded (>) block scalar
// starting after lines[idx].
func parseBlockScalar(lines []sourceLine, idx int, rawHeader string) (string, int, error) {
	hdr, err := parseBlockScalarHeader(rawHeader, lines[idx].lineNum)
	if err != nil {
		return "", 0, err
	}

	blockIndent := hdr.explicitInd
	nextIdx := idx + 1

	var rawLines []string

	for nextIdx < len(lines) {
		cur := lines[nextIdx]
		if strings.TrimSpace(cur.text) == "" {
			rawLines = append(rawLines, cur.text)
			nextIdx++

			continue
		}

		if err := checkNoTabIndent(cur); err != nil {
			return "", 0, err
		}

		indent := leadingSpaces(cur.text)
		if indent == 0 {
			break
		}

		if blockIndent == 0 {
			blockIndent = indent
		}

		if indent < blockIndent {
			break
		}

		rawLines = append(rawLines, cur.text)
		nextIdx++
	}

	val := formatBlockScalar(rawLines, blockIndent, hdr)

	return val, nextIdx, nil
}

// formatBlockScalar strips common block indentation, folds lines when folded is
// true, and applies clip/strip/keep chomping rules.
func formatBlockScalar(rawLines []string, blockIndent int, hdr blockScalarHeader) string {
	stripped := make([]string, len(rawLines))
	for i, l := range rawLines {
		if len(l) >= blockIndent {
			stripped[i] = l[blockIndent:]
		} else {
			stripped[i] = ""
		}
	}

	trailingEmpty := 0

	for len(stripped) > 0 && stripped[len(stripped)-1] == "" {
		stripped = stripped[:len(stripped)-1]
		trailingEmpty++
	}

	if len(stripped) == 0 {
		if hdr.chomp == '+' {
			return strings.Repeat("\n", trailingEmpty)
		}

		return ""
	}

	var body string
	if hdr.folded {
		body = foldBlockLines(stripped)
	} else {
		body = strings.Join(stripped, "\n")
	}

	switch hdr.chomp {
	case '-':
		return body
	case '+':
		return body + "\n" + strings.Repeat("\n", trailingEmpty)
	default:
		return body + "\n"
	}
}

// foldBlockLines applies YAML 1.2 folded block scalar (>) joining rules:
// single newlines between normal (non-empty, non-indented) lines become spaces,
// while leading blank lines, blank runs, and transitions adjacent to
// more-indented lines preserve line breaks.
func foldBlockLines(lines []string) string {
	var b strings.Builder

	hasPrevNonEmpty := false
	prevMoreIndented := false
	blankRun := 0

	for _, cur := range lines {
		if cur == "" {
			blankRun++

			continue
		}

		curMoreIndented := cur[0] == ' ' || cur[0] == '\t'

		switch {
		case !hasPrevNonEmpty:
			for range blankRun {
				b.WriteByte('\n')
			}
		case blankRun > 0:
			newlines := blankRun
			if prevMoreIndented || curMoreIndented {
				newlines++
			}

			for range newlines {
				b.WriteByte('\n')
			}
		case prevMoreIndented || curMoreIndented:
			b.WriteByte('\n')
		default:
			b.WriteByte(' ')
		}

		b.WriteString(cur)

		hasPrevNonEmpty = true
		prevMoreIndented = curMoreIndented
		blankRun = 0
	}

	return b.String()
}

// parseDoubleQuoted parses a YAML double-quoted scalar and verifies that any
// trailing content is whitespace or an inline comment.
func parseDoubleQuoted(raw string, lineNum int) (string, error) {
	var b strings.Builder

	i := 1
	closed := false

	for i < len(raw) {
		ch := raw[i]
		if ch == '"' {
			closed = true
			i++

			break
		}

		if ch != '\\' {
			b.WriteByte(ch)

			i++

			continue
		}

		esc, advance, err := decodeDoubleQuotedEscape(raw, i, lineNum)
		if err != nil {
			return "", err
		}

		b.WriteString(esc)

		i += advance
	}

	if !closed {
		return "", &FrontmatterError{
			Line:    lineNum,
			Message: "unterminated double-quoted string",
		}
	}

	if err := validateQuotedTrailing(raw[i:], lineNum); err != nil {
		return "", err
	}

	return b.String(), nil
}

// decodeDoubleQuotedEscape decodes a single backslash escape sequence starting
// at raw[idx].
func decodeDoubleQuotedEscape(raw string, idx, lineNum int) (string, int, error) {
	if idx+1 >= len(raw) {
		return "", 0, &FrontmatterError{
			Line:    lineNum,
			Message: "unterminated escape sequence in double-quoted string",
		}
	}

	if s, ok := simpleYAMLEscape(raw[idx+1]); ok {
		return s, 2, nil
	}

	switch raw[idx+1] {
	case 'x':
		return decodeUnicodeEscape(raw, idx+2, 2, lineNum)
	case 'u':
		return decodeUnicodeEscape(raw, idx+2, 4, lineNum)
	case 'U':
		return decodeUnicodeEscape(raw, idx+2, 8, lineNum)
	default:
		return "", 0, &FrontmatterError{
			Line:    lineNum,
			Message: fmt.Sprintf("unsupported escape sequence \\%c", raw[idx+1]),
		}
	}
}

// simpleYAMLEscapes maps single-character YAML 1.2 double-quoted escapes.
var simpleYAMLEscapes = map[byte]string{
	'"':  `"`,
	'\\': `\`,
	'/':  "/",
	' ':  " ",
	'0':  "\x00",
	'a':  "\a",
	'b':  "\b",
	'e':  "\x1b",
	'f':  "\f",
	'n':  "\n",
	'r':  "\r",
	't':  "\t",
	'\t': "\t",
	'v':  "\v",
	'N':  "\u0085",
	'_':  "\u00a0",
	'L':  "\u2028",
	'P':  "\u2029",
}

// simpleYAMLEscape maps single-character YAML 1.2 double-quoted escapes.
func simpleYAMLEscape(ch byte) (string, bool) {
	s, ok := simpleYAMLEscapes[ch]

	return s, ok
}

// decodeUnicodeEscape decodes a fixed-width hex escape (\xXX, \uXXXX, or
// \UXXXXXXXX), strictly requiring ASCII hex digits.
func decodeUnicodeEscape(raw string, start, digits, lineNum int) (string, int, error) {
	if start+digits > len(raw) {
		return "", 0, &FrontmatterError{
			Line:    lineNum,
			Message: "truncated hex escape sequence",
		}
	}

	hexStr := raw[start : start+digits]
	if !isASCIIHex(hexStr) {
		return "", 0, &FrontmatterError{
			Line:    lineNum,
			Message: "invalid unicode escape sequence",
		}
	}

	code, err := strconv.ParseInt(hexStr, 16, 32)
	if err != nil || code < 0 || code > utf8.MaxRune || !utf8.ValidRune(rune(code)) {
		return "", 0, &FrontmatterError{
			Line:    lineNum,
			Message: "invalid unicode escape sequence",
		}
	}

	return string(rune(code)), 2 + digits, nil
}

// isASCIIHex reports whether every byte in s is an ASCII hexadecimal digit.
func isASCIIHex(s string) bool {
	for i := range len(s) {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'

		if !isDigit && !isLower && !isUpper {
			return false
		}
	}

	return len(s) > 0
}

// isYAMLNullLiteral reports whether an unquoted scalar represents YAML null.
func isYAMLNullLiteral(s string) bool {
	switch s {
	case "~", "null", "Null", "NULL":
		return true
	default:
		return false
	}
}

// parseSingleQuoted parses a YAML single-quoted scalar where ” represents a
// literal single quote.
func parseSingleQuoted(raw string, lineNum int) (string, error) {
	var b strings.Builder

	i := 1
	closed := false

	for i < len(raw) {
		if raw[i] == '\'' {
			if i+1 < len(raw) && raw[i+1] == '\'' {
				b.WriteByte('\'')

				i += 2

				continue
			}

			closed = true
			i++

			break
		}

		b.WriteByte(raw[i])
		i++
	}

	if !closed {
		return "", &FrontmatterError{
			Line:    lineNum,
			Message: "unterminated single-quoted string",
		}
	}

	if err := validateQuotedTrailing(raw[i:], lineNum); err != nil {
		return "", err
	}

	return b.String(), nil
}

// validateQuotedTrailing checks that trailing characters after a closing quote
// are only whitespace or a whitespace-preceded # comment.
func validateQuotedTrailing(rest string, lineNum int) error {
	trimmed := strings.TrimLeft(rest, " \t")
	if trimmed == "" {
		return nil
	}

	if strings.HasPrefix(trimmed, "#") && len(trimmed) < len(rest) {
		return nil
	}

	return &FrontmatterError{
		Line:    lineNum,
		Message: "unexpected trailing characters after quoted scalar",
	}
}

// parsePlainScalar parses an unquoted YAML scalar, stripping any
// whitespace-preceded inline # comment and rejecting unclosed flow delimiters.
func parsePlainScalar(raw string, lineNum int) (string, error) {
	val := raw

	quoteAware := len(val) > 0 && (val[0] == '[' || val[0] == '{')
	if commentIdx := findInlineComment(val, quoteAware); commentIdx >= 0 {
		val = val[:commentIdx]
	}

	val = strings.TrimSpace(val)

	if err := checkBalancedFlow(val, lineNum); err != nil {
		return "", err
	}

	return val, nil
}

// checkBalancedFlow validates that flow collections starting with '[' or '{'
// have matching closing delimiters.
func checkBalancedFlow(val string, lineNum int) error {
	if val == "" {
		return nil
	}

	if val[0] == '[' && !strings.HasSuffix(val, "]") {
		return &FrontmatterError{
			Line:    lineNum,
			Message: "unclosed flow sequence '['",
		}
	}

	if val[0] == '{' && !strings.HasSuffix(val, "}") {
		return &FrontmatterError{
			Line:    lineNum,
			Message: "unclosed flow mapping '{'",
		}
	}

	return nil
}

// findInlineComment returns the index of the first '#' preceded by horizontal
// whitespace, or -1 if none is present. When quoteAware is true (for flow
// collections), single- and double-quoted spans are skipped.
func findInlineComment(s string, quoteAware bool) int {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			if quoteAware {
				i = skipDoubleQuotedSpan(s, i)
			}
		case '\'':
			if quoteAware {
				i = skipSingleQuotedSpan(s, i)
			}
		case '#':
			if i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
				return i
			}
		}
	}

	return -1
}

// skipDoubleQuotedSpan advances past a double-quoted span starting at s[start],
// returning the index of the closing quote (or len(s)-1 if unterminated).
func skipDoubleQuotedSpan(s string, start int) int {
	for i := start + 1; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++

			continue
		}

		if s[i] == '"' {
			return i
		}
	}

	return len(s) - 1
}

// skipSingleQuotedSpan advances past a single-quoted span starting at s[start],
// returning the index of the closing quote (or len(s)-1 if unterminated).
func skipSingleQuotedSpan(s string, start int) int {
	for i := start + 1; i < len(s); i++ {
		if s[i] != '\'' {
			continue
		}

		if i+1 < len(s) && s[i+1] == '\'' {
			i++

			continue
		}

		return i
	}

	return len(s) - 1
}

// consumeNestedBlock skips and lightly validates an indented nested mapping or
// sequence block belonging to a parent key at parentIndent.
func consumeNestedBlock(lines []sourceLine, startIdx, parentIndent int) (int, error) {
	i := startIdx

	for i < len(lines) {
		nextIdx, done, err := advanceNestedLine(lines, i, parentIndent)
		if err != nil {
			return 0, err
		}

		if done {
			break
		}

		i = nextIdx
	}

	return i, nil
}

// advanceNestedLine processes a single line inside a nested YAML block.
func advanceNestedLine(lines []sourceLine, idx, parentIndent int) (int, bool, error) {
	line := lines[idx]
	trimmed := strings.TrimSpace(line.text)

	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return idx + 1, false, nil
	}

	if err := checkNoTabIndent(line); err != nil {
		return 0, false, err
	}

	indent := leadingSpaces(line.text)
	if indent < parentIndent || (indent == parentIndent && !isSequenceLine(trimmed)) {
		return idx, true, nil
	}

	val, err := extractNestedValue(trimmed, line.lineNum)
	if err != nil {
		return 0, false, err
	}

	if len(val) > 0 && (val[0] == '|' || val[0] == '>') {
		nextIdx, blockErr := skipNestedBlockScalar(lines, idx, indent, val)

		return nextIdx, false, blockErr
	}

	if err := validateInlineValue(val, line.lineNum); err != nil {
		return 0, false, err
	}

	return idx + 1, false, nil
}

// isSequenceLine reports whether trimmed begins with a YAML block sequence
// indicator ("-", "- ...", or "-\t...").
func isSequenceLine(trimmed string) bool {
	return trimmed == "-" || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "-\t")
}

// extractNestedValue validates a nested sequence item (including deeply nested
// sequences and sequence-of-mappings) or mapping entry and returns its raw
// inline value.
func extractNestedValue(trimmed string, lineNum int) (string, error) {
	rest := trimmed
	wasSeq := false

	for isSequenceLine(rest) {
		wasSeq = true
		rest = strings.TrimLeft(rest[1:], " \t")
	}

	if wasSeq {
		if rest == "" || rest[0] == '#' || rest[0] == '{' || rest[0] == '[' {
			return rest, nil
		}

		if colonIdx := findMappingColon(rest); colonIdx > 0 {
			return strings.TrimLeft(rest[colonIdx+1:], " \t"), nil
		}

		return rest, nil
	}

	colonIdx := findMappingColon(rest)
	if colonIdx <= 0 {
		return "", &FrontmatterError{
			Line:    lineNum,
			Message: "expected nested mapping entry or sequence item",
		}
	}

	return strings.TrimLeft(rest[colonIdx+1:], " \t"), nil
}

// skipNestedBlockScalar validates a nested block scalar header and skips its
// indented body lines.
func skipNestedBlockScalar(lines []sourceLine, idx, parentIndent int, rawHeader string) (int, error) {
	hdr, err := parseBlockScalarHeader(rawHeader, lines[idx].lineNum)
	if err != nil {
		return 0, err
	}

	blockIndent := 0
	if hdr.explicitInd > 0 {
		blockIndent = parentIndent + hdr.explicitInd
	}

	i := idx + 1
	for i < len(lines) {
		cur := lines[i]
		if strings.TrimSpace(cur.text) == "" {
			i++

			continue
		}

		if err := checkNoTabIndent(cur); err != nil {
			return 0, err
		}

		indent := leadingSpaces(cur.text)
		if indent <= parentIndent {
			break
		}

		if blockIndent == 0 {
			blockIndent = indent
		}

		if indent < blockIndent {
			break
		}

		i++
	}

	return i, nil
}

// validateInlineValue checks quoted or flow values inside a nested block.
func validateInlineValue(val string, lineNum int) error {
	if val == "" || strings.HasPrefix(val, "#") {
		return nil
	}

	if val[0] == '"' {
		_, err := parseDoubleQuoted(val, lineNum)

		return err
	}

	if val[0] == '\'' {
		_, err := parseSingleQuoted(val, lineNum)

		return err
	}

	_, err := parsePlainScalar(val, lineNum)

	return err
}
