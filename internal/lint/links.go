// File links.go extracts relative Markdown link targets from SKILL.md bodies
// (skipping fenced code blocks and inline code spans) and verifies that each
// target exists within the skill directory without escaping it.

package lint

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"strings"
)

// markdownLink records a single extracted relative Markdown link destination
// and its 1-indexed line number in SKILL.md.
type markdownLink struct {
	target string
	line   int
}

// checkBrokenLinks inspects relative Markdown links in body (starting at
// bodyStartLine in SKILL.md) and returns a broken-link finding for any target
// that escapes skillDir or does not exist inside skillDir.
func checkBrokenLinks(skillName, skillDir string, body []byte, bodyStartLine int) ([]Finding, error) {
	links := extractRelativeLinks(string(body), bodyStartLine)
	if len(links) == 0 {
		return nil, nil
	}

	root, err := os.OpenRoot(skillDir)
	if err != nil {
		return nil, fmt.Errorf("open skill directory %s: %w", skillDir, err)
	}
	defer func() { _ = root.Close() }()

	var findings []Finding

	for _, link := range links {
		if f, broken := verifySkillLink(skillName, root, link); broken {
			findings = append(findings, f)
		}
	}

	return findings, nil
}

// verifySkillLink checks whether a single extracted link target stays within
// root and points to an existing entry, falling back to URL percent-decoding
// when an encoded relative path does not match a literal filename.
func verifySkillLink(skillName string, root *os.Root, link markdownLink) (Finding, bool) {
	cleanTarget := strings.ReplaceAll(link.target, "\\", "/")
	if path.IsAbs(cleanTarget) || hasParentEscape(cleanTarget) || hasPercentDecodedEscape(cleanTarget) {
		return escapedLinkFinding(skillName, link), true
	}

	rel, err := statRelativePath(root, cleanTarget)
	if err == nil {
		return Finding{}, false
	}

	if errors.Is(err, os.ErrNotExist) && strings.ContainsRune(cleanTarget, '%') {
		if finding, resolved := verifyPercentDecodedLink(skillName, root, link, cleanTarget); resolved {
			return finding, finding.Rule != ""
		}
	}

	if errors.Is(err, os.ErrNotExist) {
		return Finding{
			Skill:    skillName,
			Rule:     RuleBrokenLink,
			Severity: SeverityError,
			File:     skillMDFile,
			Line:     link.line,
			Message:  fmt.Sprintf("broken link target %q does not exist", link.target),
			Hint:     fmt.Sprintf("Create %q or update the link in %s.", rel, skillMDFile),
		}, true
	}

	return inaccessibleLinkFinding(skillName, link), true
}

// hasParentEscape reports whether a slash-normalized relative path escapes the
// root directory via "..".
func hasParentEscape(p string) bool {
	cleaned := path.Clean(p)

	return cleaned == ".." || strings.HasPrefix(cleaned, "../")
}

// hasPercentDecodedEscape reports whether URL percent-decoding cleanTarget
// reveals an absolute path or parent-directory traversal (for example
// "%2e%2e/.." or "%2e%2e/../SKILL.md") before path.Clean can collapse it.
func hasPercentDecodedEscape(cleanTarget string) bool {
	if !strings.ContainsRune(cleanTarget, '%') {
		return false
	}

	unescaped, err := url.PathUnescape(cleanTarget)
	if err != nil || unescaped == cleanTarget {
		return false
	}

	unescaped = strings.ReplaceAll(unescaped, "\\", "/")

	return path.IsAbs(unescaped) || hasParentEscape(unescaped)
}

// statRelativePath stats slashPath directly through root without lexical
// path.Clean so OS-level resolution catches trailing slashes on regular files,
// missing intermediate directories before "..", and in-tree directory symlinks
// followed by "..". Returns the cleaned display path alongside any stat error.
func statRelativePath(root *os.Root, slashPath string) (string, error) {
	rel := path.Clean(slashPath)
	if slashPath == "" {
		return rel, nil
	}

	if _, err := root.Stat(slashPath); err != nil {
		return rel, err
	}

	return rel, nil
}

// inaccessibleLinkFinding constructs a broken-link finding for targets that
// cannot be accessed inside the skill directory (such as escaping symlinks).
func inaccessibleLinkFinding(skillName string, link markdownLink) Finding {
	return Finding{
		Skill:    skillName,
		Rule:     RuleBrokenLink,
		Severity: SeverityError,
		File:     skillMDFile,
		Line:     link.line,
		Message:  fmt.Sprintf("link target %q is not accessible inside the skill directory", link.target),
		Hint:     "Ensure the link target exists and stays within the skill directory.",
	}
}

// escapedLinkFinding constructs a broken-link finding for escaping link targets.
func escapedLinkFinding(skillName string, link markdownLink) Finding {
	return Finding{
		Skill:    skillName,
		Rule:     RuleBrokenLink,
		Severity: SeverityError,
		File:     skillMDFile,
		Line:     link.line,
		Message:  fmt.Sprintf("link target %q escapes the skill directory", link.target),
		Hint:     "Point relative links to files inside the skill directory.",
	}
}

// verifyPercentDecodedLink retries link verification after URL percent-decoding
// (for example, "references/my%20guide.md"). Returns (Finding{}, true) when the
// decoded target exists, (escapeFinding, true) when decoding reveals a path
// escape, or (Finding{}, false) to fall through to the missing-target finding.
func verifyPercentDecodedLink(skillName string, root *os.Root, link markdownLink, cleanTarget string) (Finding, bool) {
	unescaped, err := url.PathUnescape(cleanTarget)
	if err != nil || unescaped == cleanTarget {
		return Finding{}, false
	}

	unescaped = strings.ReplaceAll(unescaped, "\\", "/")
	if path.IsAbs(unescaped) || hasParentEscape(unescaped) {
		return escapedLinkFinding(skillName, link), true
	}

	_, statErr := statRelativePath(root, unescaped)
	if statErr == nil {
		return Finding{}, true
	}

	if !errors.Is(statErr, os.ErrNotExist) {
		return inaccessibleLinkFinding(skillName, link), true
	}

	return Finding{}, false
}

// extractRelativeLinks scans Markdown body text, skipping fenced code blocks
// (``` or ~~~) and inline code spans (including multi-line code spans), and
// returns all relative inline and reference-definition link targets with their
// 1-indexed line numbers.
func extractRelativeLinks(body string, startLine int) []markdownLink {
	unfenced := blankFencedCodeBlocks(body)
	cleaned := stripInlineCodeAndHTMLComments(unfenced)

	var links []markdownLink

	lineNum := startLine

	for line := range strings.SplitSeq(cleaned, "\n") {
		if dest, ok := parseLinkRefDef(line); ok {
			if target, relOK := normalizeRelativeTarget(dest); relOK {
				links = append(links, markdownLink{target: target, line: lineNum})
			}

			lineNum++

			continue
		}

		for _, dest := range parseLineLinkDestinations(line) {
			if target, ok := normalizeRelativeTarget(dest); ok {
				links = append(links, markdownLink{target: target, line: lineNum})
			}
		}

		lineNum++
	}

	return links
}

// blankFencedCodeBlocks replaces fenced code blocks and their delimiter lines
// with empty lines while preserving exact newline counts for line numbering.
func blankFencedCodeBlocks(body string) string {
	var (
		b             strings.Builder
		inFence       bool
		inHTMLComment bool
		fenceChar     byte
		fenceLen      int
	)

	b.Grow(len(body))

	first := true

	for rawLine := range strings.SplitSeq(body, "\n") {
		if !first {
			b.WriteByte('\n')
		}

		first = false
		line := strings.TrimSuffix(rawLine, "\r")

		if !inFence {
			wasInHTMLComment := inHTMLComment
			inHTMLComment = updateBlockHTMLCommentState(inHTMLComment, line)

			if wasInHTMLComment || inHTMLComment {
				b.WriteString(line)

				continue
			}
		}

		if ch, count, ok := detectFenceMarker(line, !inFence); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = count

				continue
			}

			if ch == fenceChar && count >= fenceLen && isClosingFence(line, ch, count) {
				inFence = false
				fenceChar = 0
				fenceLen = 0

				continue
			}
		}

		if !inFence {
			b.WriteString(line)
		}
	}

	return b.String()
}

// updateBlockHTMLCommentState tracks CommonMark Type 2 HTML comment blocks
// (starting with 0-3 spaces + "<!--") so fence markers inside HTML comments do
// not open fenced code blocks and swallow the closing "-->".
func updateBlockHTMLCommentState(inComment bool, line string) bool {
	if inComment {
		return !strings.Contains(line, "-->")
	}

	trimmed := strings.TrimLeft(line, " ")
	spaces := len(line) - len(trimmed)

	if spaces > 3 || !strings.HasPrefix(trimmed, "<!--") {
		return false
	}

	afterOpen := trimmed[len("<!--"):]
	if strings.HasPrefix(afterOpen, ">") || strings.HasPrefix(afterOpen, "->") {
		return false
	}

	return !strings.Contains(afterOpen, "-->")
}

// detectFenceMarker checks whether line starts with up to 3 leading spaces
// followed by at least 3 backticks or 3 tildes. When opening is true, backtick
// fences whose trailing info string contains a backtick are rejected so inline
// multi-backtick code spans at line start are not mistaken for fenced blocks.
func detectFenceMarker(line string, opening bool) (byte, int, bool) {
	trimmed := strings.TrimLeft(line, " ")
	spaces := len(line) - len(trimmed)

	if spaces > 3 || trimmed == "" {
		return 0, 0, false
	}

	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}

	rest := strings.TrimLeft(trimmed, string(ch))
	count := len(trimmed) - len(rest)

	if count < 3 {
		return 0, 0, false
	}

	if opening && ch == '`' && strings.ContainsRune(rest, '`') {
		return 0, 0, false
	}

	return ch, count, true
}

// isClosingFence reports whether a fence line contains only optional trailing
// whitespace after the fence characters.
func isClosingFence(line string, ch byte, count int) bool {
	trimmed := strings.TrimLeft(line, " ")
	rest := trimmed[count:]

	return strings.TrimSpace(rest) == "" && strings.Repeat(string(ch), count) == trimmed[:count]
}

// stripInlineCodeAndHTMLComments replaces CommonMark inline backtick code spans
// and HTML comments ("<!-- ... -->", including self-closing "<!-->" / "<!--->")
// in a single left-to-right pass while preserving newlines so line numbers stay
// exact. Single-pass scanning ensures backticks inside HTML comments do not
// swallow links and "<!--" inside inline code spans stays literal.
func stripInlineCodeAndHTMLComments(text string) string {
	if !strings.ContainsRune(text, '`') && !strings.Contains(text, "<!--") {
		return text
	}

	var b strings.Builder
	b.Grow(len(text))

	i := 0
	for i < len(text) {
		if text[i] == '<' && !isBackslashEscaped(text, i) && strings.HasPrefix(text[i:], "<!--") {
			if end, ok := htmlCommentEnd(text, i); ok {
				writeBlankPreservingNewlines(&b, text[i:end])
				i = end

				continue
			}
		}

		if text[i] != '`' || isBackslashEscaped(text, i) {
			b.WriteByte(text[i])
			i++

			continue
		}

		ticks := 0
		for i+ticks < len(text) && text[i+ticks] == '`' {
			ticks++
		}

		closePos := findClosingBackticks(text, i+ticks, ticks)
		if closePos < 0 {
			b.WriteString(text[i : i+ticks])
			i += ticks

			continue
		}

		writeBlankPreservingNewlines(&b, text[i:closePos+ticks])
		i = closePos + ticks
	}

	return b.String()
}

// htmlCommentEnd returns the exclusive end byte offset of the HTML comment
// starting with "<!--" at text[start:], supporting CommonMark/HTML5 abrupt
// closing forms "<!-->" and "<!--->" as well as standard "<!-- ... -->".
// An unclosed "<!--" extends to EOF only when it begins a CommonMark Type 2
// HTML block (0-3 leading spaces at line start); unclosed mid-line "<!--"
// stays literal text.
func htmlCommentEnd(text string, start int) (int, bool) {
	afterOpen := start + len("<!--")
	if afterOpen < len(text) && text[afterOpen] == '>' {
		return afterOpen + 1, true
	}

	if afterOpen+1 < len(text) && text[afterOpen] == '-' && text[afterOpen+1] == '>' {
		return afterOpen + 2, true
	}

	isBlock := isLineStartHTMLComment(text, start)

	searchEnd := len(text)
	if !isBlock {
		searchEnd = paragraphEnd(text, afterOpen)
	}

	if closeRel := strings.Index(text[afterOpen:searchEnd], "-->"); closeRel >= 0 {
		return afterOpen + closeRel + len("-->"), true
	}

	if isBlock {
		return len(text), true
	}

	return 0, false
}

// paragraphEnd returns the exclusive byte offset of the end of the paragraph
// containing offset start (stopping at the first blank line).
func paragraphEnd(text string, start int) int {
	pos := start
	for pos < len(text) {
		nl := strings.IndexByte(text[pos:], '\n')
		if nl < 0 {
			return len(text)
		}

		nextLineStart := pos + nl + 1
		nextNL := strings.IndexByte(text[nextLineStart:], '\n')

		var nextLine string
		if nextNL < 0 {
			nextLine = text[nextLineStart:]
		} else {
			nextLine = text[nextLineStart : nextLineStart+nextNL]
		}

		if strings.TrimSpace(nextLine) == "" {
			return nextLineStart
		}

		pos = nextLineStart
	}

	return len(text)
}

// isLineStartHTMLComment reports whether start is preceded on its line by at
// most 3 ASCII spaces (CommonMark Type 2 HTML block start condition).
func isLineStartHTMLComment(text string, start int) bool {
	lineStart := strings.LastIndexByte(text[:start], '\n') + 1
	prefix := text[lineStart:start]

	return len(prefix) <= 3 && strings.TrimLeft(prefix, " ") == ""
}

// writeBlankPreservingNewlines writes spaces for a stripped span while keeping
// every newline byte so downstream line numbering remains exact.
func writeBlankPreservingNewlines(b *strings.Builder, span string) {
	b.WriteByte(' ')

	for i := range len(span) {
		if span[i] == '\n' {
			b.WriteByte('\n')
		}
	}
}

// findClosingBackticks finds the index of an exact run of count backticks in s
// starting at from within the same paragraph (stopping at blank lines),
// returning -1 if no matching run exists.
func findClosingBackticks(s string, from, count int) int {
	i := from
	for i < len(s) {
		if s[i] == '\n' && isBlankLineAfter(s, i+1) {
			return -1
		}

		if s[i] != '`' {
			i++

			continue
		}

		run := 0
		for i+run < len(s) && s[i+run] == '`' {
			run++
		}

		if run == count {
			return i
		}

		i += run
	}

	return -1
}

// isBackslashEscaped reports whether the byte at pos in s is preceded by an
// odd number of consecutive backslashes.
func isBackslashEscaped(s string, pos int) bool {
	count := 0
	for i := pos - 1; i >= 0 && s[i] == '\\'; i-- {
		count++
	}

	return count%2 == 1
}

// parseLinkRefDef extracts the destination from a CommonMark link reference
// definition line ("[label]: destination [title]").
func parseLinkRefDef(line string) (string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || !strings.HasPrefix(trimmed, "[") {
		return "", false
	}

	closeBracket := findMatchingCloseBracket(trimmed, 0)
	if closeBracket <= 1 || closeBracket+1 >= len(trimmed) || trimmed[closeBracket+1] != ':' {
		return "", false
	}

	rest := strings.TrimLeft(trimmed[closeBracket+2:], " \t")
	if rest == "" {
		return "", false
	}

	var dest, trailing string

	if rest[0] == '<' {
		closeAngle := findUnescapedByte(rest, 1, '>')
		if closeAngle < 0 {
			return "", false
		}

		dest = strings.TrimSpace(rest[1:closeAngle])
		trailing = rest[closeAngle+1:]
	} else {
		sp := strings.IndexAny(rest, " \t")
		if sp < 0 {
			dest = rest
		} else {
			dest = rest[:sp]
			trailing = rest[sp:]
		}
	}

	if dest == "" || !isValidLinkRefTrailing(trailing) {
		return "", false
	}

	return unescapeCommonMarkDest(dest), true
}

// isBlankLineAfter reports whether s starting at pos begins with an empty or
// whitespace-only line followed by '\n' (or end of string).
func isBlankLineAfter(s string, pos int) bool {
	for i := pos; i < len(s); i++ {
		if s[i] == '\n' {
			return true
		}

		if s[i] != ' ' && s[i] != '\t' && s[i] != '\r' {
			return false
		}
	}

	return false
}

// isValidLinkRefTrailing verifies that trailing text after a link reference
// destination is empty/whitespace or a single quoted/parenthesized title
// followed only by whitespace (CommonMark §4.7).
func isValidLinkRefTrailing(trailing string) bool {
	trimmed := strings.TrimSpace(trailing)
	if trimmed == "" {
		return true
	}

	// A title must be separated from the destination by at least one space/tab.
	if trailing[0] != ' ' && trailing[0] != '\t' {
		return false
	}

	var closeDelim byte

	switch trimmed[0] {
	case '"', '\'':
		closeDelim = trimmed[0]
	case '(':
		closeDelim = ')'
	default:
		return false
	}

	closeIdx := findUnescapedByte(trimmed, 1, closeDelim)
	if closeIdx < 0 {
		return false
	}

	return strings.TrimSpace(trimmed[closeIdx+1:]) == ""
}

// parseLineLinkDestinations extracts raw destinations from Markdown links
// "[label](dest)" (including images "![alt](dest)") on a single line.
func parseLineLinkDestinations(line string) []string {
	var dests []string

	i := 0
	for i < len(line) {
		openBracket := strings.IndexByte(line[i:], '[')
		if openBracket < 0 {
			break
		}

		pos := i + openBracket
		if isBackslashEscaped(line, pos) {
			i = pos + 1

			continue
		}

		closeBracket := findMatchingCloseBracket(line, pos)
		if closeBracket < 0 || closeBracket+1 >= len(line) || line[closeBracket+1] != '(' {
			i = pos + 1

			continue
		}

		dest, endParen, ok := parseParenDestination(line, closeBracket+2)
		if !ok {
			i = pos + 1

			continue
		}

		if label := line[pos+1 : closeBracket]; strings.ContainsRune(label, '[') {
			dests = append(dests, parseLineLinkDestinations(label)...)
		}

		dests = append(dests, dest)
		i = endParen + 1
	}

	return dests
}

// findMatchingCloseBracket finds the closing ']' for '[' at start, handling
// escaped brackets and nested brackets.
func findMatchingCloseBracket(s string, start int) int {
	depth := 0

	for i := start; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++

			continue
		}

		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
	}

	return -1
}

// parseParenDestination extracts the destination portion inside "(...)"
// starting after '(', supporting optional angle brackets "<...>" and optional
// trailing link titles.
func parseParenDestination(s string, start int) (string, int, bool) {
	i := start
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}

	if i >= len(s) {
		return "", 0, false
	}

	if s[i] == '<' {
		return parseAngleDestination(s, i)
	}

	end, ok := scanBalancedParenEnd(s, i)
	if !ok {
		return "", 0, false
	}

	raw := strings.TrimSpace(s[i:end])
	if raw == "" {
		return "", end, true
	}

	// Strip optional title following whitespace (e.g. "path.md \"Title\"").
	dest, _, _ := strings.Cut(raw, " ")
	dest, _, _ = strings.Cut(dest, "\t")

	return unescapeCommonMarkDest(dest), end, true
}

// parseAngleDestination parses a "<destination>" inside "(...)", skipping any
// optional quoted title before the closing ')'.
func parseAngleDestination(s string, angleStart int) (string, int, bool) {
	closeAngle := findUnescapedByte(s, angleStart+1, '>')
	if closeAngle < 0 {
		return "", 0, false
	}

	dest := s[angleStart+1 : closeAngle]

	endParen, ok := scanBalancedParenEnd(s, closeAngle+1)
	if !ok {
		return "", 0, false
	}

	return unescapeCommonMarkDest(strings.TrimSpace(dest)), endParen, true
}

// findUnescapedByte returns the index of the first unescaped target byte in s
// starting at from, or -1 if none is found.
func findUnescapedByte(s string, from int, target byte) int {
	for i := from; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++

			continue
		}

		if s[i] == target {
			return i
		}
	}

	return -1
}

// scanBalancedParenEnd scans from start until the matching ')' at paren depth 0,
// ignoring parentheses inside quoted link titles ("..." or '...').
func scanBalancedParenEnd(s string, start int) (int, bool) {
	depth := 1
	end := start

	for end < len(s) && depth > 0 {
		if s[end] == '\\' && end+1 < len(s) {
			end += 2

			continue
		}

		if nextEnd, skipped := skipQuotedTitle(s, start, end); skipped {
			end = nextEnd

			continue
		}

		switch s[end] {
		case '(':
			depth++
		case ')':
			depth--
		}

		if depth > 0 {
			end++
		}
	}

	return end, depth == 0
}

// normalizeRelativeTarget filters out external URLs, protocol-relative URLs,
// and pure #anchor / ?query targets, and strips any #fragment or ?query suffix
// from relative link destinations.
func normalizeRelativeTarget(dest string) (string, bool) {
	trimmed := strings.TrimSpace(dest)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
		return "", false
	}

	if hasURIScheme(trimmed) {
		return "", false
	}

	target, _, _ := strings.Cut(trimmed, "#")
	target, _, _ = strings.Cut(target, "?")

	if target == "" {
		return "", false
	}

	return target, true
}

// skipQuotedTitle skips a quoted link title ("..." or '...') preceded by
// whitespace inside a "(...)" destination so inner parentheses are ignored.
func skipQuotedTitle(s string, start, pos int) (int, bool) {
	if pos <= start || (s[pos] != '"' && s[pos] != '\'') {
		return pos, false
	}

	if s[pos-1] != ' ' && s[pos-1] != '\t' {
		return pos, false
	}

	closeQuote := findUnescapedByte(s, pos+1, s[pos])
	if closeQuote < 0 {
		return pos, false
	}

	return closeQuote + 1, true
}

// hasURIScheme reports whether s begins with an RFC 3986 URI scheme of length
// >= 2 followed by ':' (for example "https:", "mailto:", "tel:", or "ftp:").
func hasURIScheme(s string) bool {
	colon := strings.IndexByte(s, ':')
	if colon < 2 || !isASCIIAlpha(s[0]) {
		return false
	}

	for i := 1; i < colon; i++ {
		if !isURISchemeChar(s[i]) {
			return false
		}
	}

	return true
}

// isASCIIAlpha reports whether c is an ASCII letter.
func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isURISchemeChar reports whether c is valid after the first byte of an RFC 3986 scheme.
func isURISchemeChar(c byte) bool {
	return isASCIIAlpha(c) || (c >= '0' && c <= '9') || c == '+' || c == '-' || c == '.'
}

// unescapeCommonMarkDest removes CommonMark backslash escapes before ASCII
// punctuation characters (such as \(, \), and \ ) in link destinations.
func unescapeCommonMarkDest(dest string) string {
	if !strings.ContainsRune(dest, '\\') {
		return dest
	}

	var b strings.Builder

	b.Grow(len(dest))

	for i := 0; i < len(dest); i++ {
		if dest[i] == '\\' && i+1 < len(dest) && isASCIIPunct(dest[i+1]) {
			i++
			b.WriteByte(dest[i])

			continue
		}

		b.WriteByte(dest[i])
	}

	return b.String()
}

// isASCIIPunct reports whether c is an ASCII punctuation character per CommonMark.
func isASCIIPunct(c byte) bool {
	return (c >= '!' && c <= '/') ||
		(c >= ':' && c <= '@') ||
		(c >= '[' && c <= '`') ||
		(c >= '{' && c <= '~')
}
