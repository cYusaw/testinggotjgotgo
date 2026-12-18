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

	key, err := parseMappingKey(strings.TrimSpace(line.text[:colonIdx]), line.lineNum)
	if err != nil {
		return "", "", err
	}

	rest := line.text[colonIdx+1:]

	return key, strings.TrimLeft(rest, " \t"), nil
}

// parseMappingKey unquotes a single- or double-quoted top-level key and rejects
// empty keys or trailing junk after a closing quote.
func parseMappingKey(rawKey string, lineNum int) (string, error) {
	if rawKey == "" {
		return "", &FrontmatterError{
			Line:    lineNum,
			Message: "empty mapping key",
		}
	}

	if rawKey[0] == '"' || rawKey[0] == '\'' {
		if len(rawKey) < 2 || rawKey[len(rawKey)-1] != rawKey[0] {
			return "", &FrontmatterError{
				Line:    lineNum,
				Message: "invalid quoted mapping key",
			}
		}

		if rawKey[0] == '"' {
			return parseDoubleQuoted(rawKey, lineNum)
		}

		return parseSingleQuoted(rawKey, lineNum)
	}

	return rawKey, nil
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

		if isInlineCommentAt(s, i) {
			return -1
		}

		if isMappingColonAt(s, i) {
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

	return parseInlineEntryValue(lines, idx, rawVal, lineNum)
}

// parseInlineEntryValue parses a quoted scalar, flow collection, or plain
// (possibly multiline) scalar starting on lines[idx].
func parseInlineEntryValue(lines []sourceLine, idx int, rawVal string, lineNum int) (string, bool, int, error) {
	switch rawVal[0] {
	case '"':
		val, nextIdx, err := parseMultilineDoubleQuoted(lines, idx, rawVal, 0)

		return val, err == nil, nextIdx, err
	case '\'':
		val, nextIdx, err := parseMultilineSingleQuoted(lines, idx, rawVal, 0)

		return val, err == nil, nextIdx, err
	case '[', '{':
		nextIdx, err := consumeFlowCollection(lines, idx, rawVal)

		return "", false, nextIdx, err
	}

	val, hasComment, err := parsePlainScalar(rawVal, lineNum)
	if err != nil {
		return "", false, 0, err
	}

	nextIdx := idx + 1
	hasCont := false

	if !hasComment {
		var contErr error

		val, nextIdx, hasCont, contErr = consumePlainContinuation(lines, idx, 0, val)
		if contErr != nil {
			return "", false, 0, contErr
		}
	}

	if !hasCont && isYAMLNullLiteral(val) {
		return "", false, nextIdx, nil
	}

	return val, true, nextIdx, nil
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
	maxLeadingBlankSpaces := 0
	maxLeadingBlankLine := 0

	var rawLines []string

	for nextIdx < len(lines) {
		cur := lines[nextIdx]
		if isSpaceOnlyLine(cur.text) {
			if blockIndent == 0 && len(cur.text) > maxLeadingBlankSpaces {
				maxLeadingBlankSpaces = len(cur.text)
				maxLeadingBlankLine = cur.lineNum
			}

			rawLines = append(rawLines, cur.text)
			nextIdx++

			continue
		}

		if err := checkBlockScalarIndent(cur, 0, blockIndent); err != nil {
			return "", 0, err
		}

		indent := leadingSpaces(cur.text)
		if indent == 0 {
			break
		}

		if blockIndent == 0 {
			if maxLeadingBlankSpaces > indent {
				return "", 0, &FrontmatterError{
					Line:    maxLeadingBlankLine,
					Message: "leading blank line in block scalar exceeds block indentation",
				}
			}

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
// The second return value reports whether an inline # comment was present,
// which terminates the plain scalar under YAML 1.2.
func parsePlainScalar(raw string, lineNum int) (string, bool, error) {
	val := raw
	hasComment := false

	quoteAware := len(val) > 0 && (val[0] == '[' || val[0] == '{')
	if commentIdx := findInlineComment(val, quoteAware); commentIdx >= 0 {
		val = val[:commentIdx]
		hasComment = true
	}

	val = strings.TrimSpace(val)

	if err := checkBalancedFlow(val, lineNum); err != nil {
		return "", false, err
	}

	return val, hasComment, nil
}

// isSpaceOnlyLine reports whether line contains zero or more ASCII spaces and
// no other characters (tabs are non-empty content in YAML block scalars).
func isSpaceOnlyLine(line string) bool {
	return strings.TrimLeft(line, " ") == ""
}

// checkBlockScalarIndent rejects tab indentation before blockIndent while
// allowing literal tabs as content once past the block's indentation column.
func checkBlockScalarIndent(line sourceLine, parentIndent, blockIndent int) error {
	indent := leadingSpaces(line.text)
	if indent >= len(line.text) || line.text[indent] != '\t' {
		return nil
	}

	if blockIndent > 0 && indent >= blockIndent {
		return nil
	}

	if blockIndent == 0 && indent > parentIndent {
		return nil
	}

	return &FrontmatterError{
		Line:    line.lineNum,
		Message: "tabs are not allowed for YAML indentation",
	}
}

// consumePlainContinuation reads indented continuation lines following a
// plain scalar at parentIndent and folds them according to YAML plain-scalar
// rules, stopping at comments or lines not more indented than parentIndent.
func consumePlainContinuation(lines []sourceLine, idx, parentIndent int, firstVal string) (string, int, bool, error) {
	nextIdx := idx + 1
	blankRun := 0
	hasCont := false

	var b strings.Builder

	b.WriteString(firstVal)

	for nextIdx < len(lines) {
		cur := lines[nextIdx]
		trimmed := strings.TrimSpace(cur.text)

		if trimmed == "" {
			blankRun++
			nextIdx++

			continue
		}

		if err := checkNoTabIndent(cur); err != nil {
			return "", 0, false, err
		}

		if leadingSpaces(cur.text) <= parentIndent || strings.HasPrefix(trimmed, "#") {
			break
		}

		part := trimmed
		terminatedByComment := false

		if commentIdx := findInlineComment(part, false); commentIdx >= 0 {
			part = strings.TrimSpace(part[:commentIdx])
			terminatedByComment = true
		}

		appendFoldedLineBreak(&b, blankRun)
		b.WriteString(part)

		hasCont = true
		blankRun = 0
		nextIdx++

		if terminatedByComment {
			break
		}
	}

	return b.String(), nextIdx - blankRun, hasCont, nil
}

// appendFoldedLineBreak writes a YAML folded line break: a single space when
// blankRun is zero, or blankRun newlines when blank lines separated the lines.
func appendFoldedLineBreak(b *strings.Builder, blankRun int) {
	if blankRun == 0 {
		b.WriteByte(' ')

		return
	}

	for range blankRun {
		b.WriteByte('\n')
	}
}

// parseMultilineDoubleQuoted parses a YAML double-quoted scalar that may span
// multiple indented lines starting at lines[idx].
func parseMultilineDoubleQuoted(lines []sourceLine, idx int, rawVal string, parentIndent int) (string, int, error) {
	if val, err := parseDoubleQuoted(rawVal, lines[idx].lineNum); err == nil {
		return val, idx + 1, nil
	} else if !isUnterminatedQuoteErr(err) {
		return "", 0, err
	}

	return scanMultilineDoubleQuoted(lines, idx, rawVal, parentIndent)
}

// isUnterminatedQuoteErr reports whether err indicates a quoted scalar did not
// close on its starting line.
func isUnterminatedQuoteErr(err error) bool {
	var fmErr *FrontmatterError
	if !errors.As(err, &fmErr) {
		return false
	}

	return fmErr.Message == "unterminated double-quoted string" ||
		fmErr.Message == "unterminated single-quoted string" ||
		fmErr.Message == "unterminated escape sequence in double-quoted string"
}

// scanMultilineDoubleQuoted walks continuation lines of a double-quoted scalar,
// applying YAML 1.2 line-folding and escaped-newline rules.
func scanMultilineDoubleQuoted(lines []sourceLine, idx int, rawVal string, parentIndent int) (string, int, error) {
	var b strings.Builder

	curIdx := idx
	curText := rawVal[1:]
	curLineNum := lines[idx].lineNum
	startLineNum := curLineNum

	for {
		valDone, escapedNL, err := scanDoubleQuotedLine(&b, curText, curLineNum)
		if err != nil {
			return "", 0, err
		}

		if valDone {
			return b.String(), curIdx + 1, nil
		}

		var blankRun int

		curIdx, blankRun, err = nextQuotedContinuationLine(lines, curIdx, startLineNum, parentIndent, "double")
		if err != nil {
			return "", 0, err
		}

		if !escapedNL {
			appendFoldedLineBreak(&b, blankRun)
		} else {
			// Under YAML 1.2, a trailing backslash escapes only the immediate
			// line break; any subsequent blank lines still emit newlines.
			for range blankRun {
				b.WriteByte('\n')
			}
		}

		cur := lines[curIdx]
		curLineNum = cur.lineNum
		curText = strings.TrimLeft(cur.text, " \t")
	}
}

// scanDoubleQuotedLine decodes one line of a multiline double-quoted scalar.
// Returns (closed, escapedNewline, err).
func scanDoubleQuotedLine(b *strings.Builder, text string, lineNum int) (bool, bool, error) {
	var lineBuf strings.Builder

	lastNonWS := 0
	i := 0

	for i < len(text) {
		ch := text[i]
		if ch == '"' {
			if err := validateQuotedTrailing(text[i+1:], lineNum); err != nil {
				return false, false, err
			}

			b.WriteString(lineBuf.String())

			return true, false, nil
		}

		if ch != '\\' {
			lineBuf.WriteByte(ch)

			if ch != ' ' && ch != '\t' {
				lastNonWS = lineBuf.Len()
			}

			i++

			continue
		}

		if i+1 == len(text) {
			// Trailing backslash escapes the line break and preserves preceding whitespace.
			b.WriteString(lineBuf.String())

			return false, true, nil
		}

		esc, advance, err := decodeDoubleQuotedEscape(text, i, lineNum)
		if err != nil {
			return false, false, err
		}

		lineBuf.WriteString(esc)
		lastNonWS = lineBuf.Len()
		i += advance
	}

	// Trim unescaped trailing horizontal whitespace before folding the line break.
	b.WriteString(lineBuf.String()[:lastNonWS])

	return false, false, nil
}

// parseMultilineSingleQuoted parses a YAML single-quoted scalar that may span
// multiple indented lines starting at lines[idx].
func parseMultilineSingleQuoted(lines []sourceLine, idx int, rawVal string, parentIndent int) (string, int, error) {
	if val, err := parseSingleQuoted(rawVal, lines[idx].lineNum); err == nil {
		return val, idx + 1, nil
	} else if !isUnterminatedQuoteErr(err) {
		return "", 0, err
	}

	var b strings.Builder

	curIdx := idx
	curText := rawVal[1:]
	curLineNum := lines[idx].lineNum
	startLineNum := curLineNum

	for {
		closed, err := scanSingleQuotedLine(&b, curText, curLineNum)
		if err != nil {
			return "", 0, err
		}

		if closed {
			return b.String(), curIdx + 1, nil
		}

		var blankRun int

		curIdx, blankRun, err = nextQuotedContinuationLine(lines, curIdx, startLineNum, parentIndent, "single")
		if err != nil {
			return "", 0, err
		}

		appendFoldedLineBreak(&b, blankRun)

		cur := lines[curIdx]
		curLineNum = cur.lineNum
		curText = strings.TrimLeft(cur.text, " \t")
	}
}

// scanSingleQuotedLine decodes one line of a multiline single-quoted scalar.
func scanSingleQuotedLine(b *strings.Builder, text string, lineNum int) (bool, error) {
	var lineBuf strings.Builder

	lastNonWS := 0
	i := 0

	for i < len(text) {
		if text[i] == '\'' {
			if i+1 < len(text) && text[i+1] == '\'' {
				lineBuf.WriteByte('\'')
				lastNonWS = lineBuf.Len()
				i += 2

				continue
			}

			if err := validateQuotedTrailing(text[i+1:], lineNum); err != nil {
				return false, err
			}

			b.WriteString(lineBuf.String())

			return true, nil
		}

		lineBuf.WriteByte(text[i])

		if text[i] != ' ' && text[i] != '\t' {
			lastNonWS = lineBuf.Len()
		}

		i++
	}

	b.WriteString(lineBuf.String()[:lastNonWS])

	return false, nil
}

// nextQuotedContinuationLine advances from curIdx to the next non-empty line
// of a multiline quoted scalar, counting intervening blank lines and validating
// indentation against parentIndent.
func nextQuotedContinuationLine(
	lines []sourceLine,
	curIdx, startLineNum, parentIndent int,
	kind string,
) (int, int, error) {
	nextIdx := curIdx + 1
	blankRun := 0

	for nextIdx < len(lines) {
		cur := lines[nextIdx]
		if strings.TrimSpace(cur.text) == "" {
			blankRun++
			nextIdx++

			continue
		}

		if err := checkBlockScalarIndent(cur, parentIndent, 0); err != nil {
			return 0, 0, err
		}

		if leadingSpaces(cur.text) <= parentIndent {
			return 0, 0, &FrontmatterError{
				Line:    cur.lineNum,
				Message: fmt.Sprintf("insufficient indentation in multiline %s-quoted string", kind),
			}
		}

		return nextIdx, blankRun, nil
	}

	return 0, 0, &FrontmatterError{
		Line:    startLineNum,
		Message: fmt.Sprintf("unterminated %s-quoted string", kind),
	}
}

// consumeFlowCollection validates a single-line or multi-line YAML flow
// sequence or mapping starting at lines[idx].
func consumeFlowCollection(lines []sourceLine, idx int, rawVal string) (int, error) {
	stack, err := scanFlowLine(nil, rawVal, lines[idx].lineNum)
	if err != nil {
		return 0, err
	}

	nextIdx := idx + 1
	for len(stack) > 0 {
		if nextIdx >= len(lines) {
			return 0, unclosedFlowError(stack[len(stack)-1], lines[idx].lineNum)
		}

		cur := lines[nextIdx]
		trimmed := strings.TrimSpace(cur.text)

		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			nextIdx++

			continue
		}

		if err := checkNoTabIndent(cur); err != nil {
			return 0, err
		}

		stack, err = scanFlowLine(stack, trimmed, cur.lineNum)
		if err != nil {
			return 0, err
		}

		nextIdx++
	}

	return nextIdx, nil
}

// checkBalancedFlow validates a single-line flow collection starting with '['
// or '{' with proper nesting and quote awareness.
func checkBalancedFlow(val string, lineNum int) error {
	if val == "" || (val[0] != '[' && val[0] != '{') {
		return nil
	}

	stack, err := scanFlowLine(nil, val, lineNum)
	if err != nil {
		return err
	}

	if len(stack) > 0 {
		return unclosedFlowError(stack[len(stack)-1], lineNum)
	}

	return nil
}

// scanFlowLine updates the open-delimiter stack for one line of a flow
// collection, skipping quoted strings and inline comments.
func scanFlowLine(stack []byte, text string, lineNum int) ([]byte, error) {
	closedOutermost := false

	for i := 0; i < len(text); i++ {
		ch := text[i]
		if closedOutermost {
			if err := validateQuotedTrailing(text[i:], lineNum); err != nil {
				return nil, err
			}

			return stack, nil
		}

		if ch == '#' && (i == 0 || text[i-1] == ' ' || text[i-1] == '\t') {
			return stack, nil
		}

		if (ch == '"' || ch == '\'') && isFlowTokenStart(text, i) {
			end, err := scanFlowQuoted(text, i, lineNum)
			if err != nil {
				return nil, err
			}

			i = end

			continue
		}

		nextStack, closed, err := stepFlowDelimiter(stack, ch, lineNum)
		if err != nil {
			return nil, err
		}

		stack = nextStack
		closedOutermost = closed
	}

	return stack, nil
}

// scanFlowQuoted validates a quoted scalar inside a flow collection and returns
// the index of its closing quote.
func scanFlowQuoted(text string, start, lineNum int) (int, error) {
	quote := text[start]
	for i := start + 1; i < len(text); i++ {
		if quote == '"' && text[i] == '\\' && i+1 < len(text) {
			i++

			continue
		}

		if text[i] != quote {
			continue
		}

		if quote == '\'' && i+1 < len(text) && text[i+1] == '\'' {
			i++

			continue
		}

		return i, nil
	}

	return 0, &FrontmatterError{
		Line:    lineNum,
		Message: "unterminated quoted string in flow collection",
	}
}

// stepFlowDelimiter pushes '['/'{' or pops matching ']'/'}' on the flow stack.
func stepFlowDelimiter(stack []byte, ch byte, lineNum int) ([]byte, bool, error) {
	switch ch {
	case '[', '{':
		return append(stack, ch), false, nil
	case ']', '}':
		wantOpen := byte('[')
		if ch == '}' {
			wantOpen = '{'
		}

		if len(stack) == 0 || stack[len(stack)-1] != wantOpen {
			return nil, false, &FrontmatterError{
				Line:    lineNum,
				Message: fmt.Sprintf("unexpected flow delimiter %q", ch),
			}
		}

		stack = stack[:len(stack)-1]

		return stack, len(stack) == 0, nil
	default:
		return stack, false, nil
	}
}

// unclosedFlowError constructs a FrontmatterError for an unclosed '[' or '{'.
func unclosedFlowError(open byte, lineNum int) error {
	if open == '{' {
		return &FrontmatterError{
			Line:    lineNum,
			Message: "unclosed flow mapping '{'",
		}
	}

	return &FrontmatterError{
		Line:    lineNum,
		Message: "unclosed flow sequence '['",
	}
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

	val, colOffset, err := extractNestedValue(trimmed, line.lineNum)
	if err != nil {
		return 0, false, err
	}

	nextIdx, err := consumeNestedValue(lines, idx, indent+colOffset, val, line.lineNum)

	return nextIdx, false, err
}

// consumeNestedValue validates a nested line value (block scalar, flow
// collection, quoted scalar, or multiline plain scalar) and returns the next
// line index.
func consumeNestedValue(lines []sourceLine, idx, indent int, val string, lineNum int) (int, error) {
	if val == "" || strings.HasPrefix(val, "#") {
		return idx + 1, nil
	}

	switch val[0] {
	case '|', '>':
		return skipNestedBlockScalar(lines, idx, indent, val)
	case '[', '{':
		return consumeFlowCollection(lines, idx, val)
	case '"':
		_, nextIdx, err := parseMultilineDoubleQuoted(lines, idx, val, indent)

		return nextIdx, err
	case '\'':
		_, nextIdx, err := parseMultilineSingleQuoted(lines, idx, val, indent)

		return nextIdx, err
	}

	parsed, hasComment, err := parsePlainScalar(val, lineNum)
	if err != nil {
		return 0, err
	}

	if hasComment {
		return idx + 1, nil
	}

	_, nextIdx, _, err := consumePlainContinuation(lines, idx, indent, parsed)

	return nextIdx, err
}

// isSequenceLine reports whether trimmed begins with a YAML block sequence
// indicator ("-", "- ...", or "-\t...").
func isSequenceLine(trimmed string) bool {
	return trimmed == "-" || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "-\t")
}

// extractNestedValue validates a nested sequence item (including deeply nested
// sequences and sequence-of-mappings) or mapping entry and returns its raw
// inline value.
func extractNestedValue(trimmed string, lineNum int) (string, int, error) {
	rest := trimmed
	wasSeq := false
	lastDashOffset := 0

	for isSequenceLine(rest) {
		wasSeq = true
		lastDashOffset = len(trimmed) - len(rest)
		rest = strings.TrimLeft(rest[1:], " \t")
	}

	afterSeqOffset := len(trimmed) - len(rest)

	if wasSeq {
		if rest == "" || rest[0] == '#' || rest[0] == '{' || rest[0] == '[' {
			return rest, lastDashOffset, nil
		}

		if colonIdx := findMappingColon(rest); colonIdx > 0 {
			return strings.TrimLeft(rest[colonIdx+1:], " \t"), afterSeqOffset, nil
		}

		return rest, lastDashOffset, nil
	}

	colonIdx := findMappingColon(rest)
	if colonIdx <= 0 {
		return "", 0, &FrontmatterError{
			Line:    lineNum,
			Message: "expected nested mapping entry or sequence item",
		}
	}

	return strings.TrimLeft(rest[colonIdx+1:], " \t"), 0, nil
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

	maxLeadingBlankSpaces := 0
	maxLeadingBlankLine := 0

	i := idx + 1
	for i < len(lines) {
		cur := lines[i]
		if isSpaceOnlyLine(cur.text) {
			if blockIndent == 0 && len(cur.text) > maxLeadingBlankSpaces {
				maxLeadingBlankSpaces = len(cur.text)
				maxLeadingBlankLine = cur.lineNum
			}

			i++

			continue
		}

		if err := checkBlockScalarIndent(cur, parentIndent, blockIndent); err != nil {
			return 0, err
		}

		indent := leadingSpaces(cur.text)
		if indent <= parentIndent {
			break
		}

		if blockIndent == 0 {
			if maxLeadingBlankSpaces > indent {
				return 0, &FrontmatterError{
					Line:    maxLeadingBlankLine,
					Message: "leading blank line in block scalar exceeds block indentation",
				}
			}

			blockIndent = indent
		}

		if indent < blockIndent {
			break
		}

		i++
	}

	return i, nil
}

// isFlowTokenStart reports whether position i in a flow-collection line starts
// a new scalar token (so quotes inside unquoted words like "don't" stay literal).
func isFlowTokenStart(text string, i int) bool {
	if i == 0 {
		return true
	}

	switch text[i-1] {
	case ' ', '\t', '[', '{', ',', ':':
		return true
	default:
		return false
	}
}

// isInlineCommentAt reports whether s[i] begins an inline YAML comment.
func isInlineCommentAt(s string, i int) bool {
	return s[i] == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t')
}

// isMappingColonAt reports whether s[i] is a YAML mapping separator colon.
func isMappingColonAt(s string, i int) bool {
	return s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t')
}
