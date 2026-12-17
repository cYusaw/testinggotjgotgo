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
	if path.IsAbs(cleanTarget) || hasParentEscape(cleanTarget) {
		return escapedLinkFinding(skillName, link), true
	}

	rel := path.Clean(cleanTarget)
	if rel == "." || rel == "" {
		return Finding{}, false
	}

	_, err := root.Stat(rel)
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

	return Finding{
		Skill:    skillName,
		Rule:     RuleBrokenLink,
		Severity: SeverityError,
		File:     skillMDFile,
		Line:     link.line,
		Message:  fmt.Sprintf("link target %q is not accessible inside the skill directory", link.target),
		Hint:     "Ensure the link target exists and stays within the skill directory.",
	}, true
}

// hasParentEscape reports whether a slash-normalized relative path escapes the
// root directory via "..".
func hasParentEscape(p string) bool {
	cleaned := path.Clean(p)

	return cleaned == ".." || strings.HasPrefix(cleaned, "../")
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

	rel := path.Clean(unescaped)
	if rel == "." || rel == "" {
		return Finding{}, true
	}

	if _, statErr := root.Stat(rel); statErr == nil {
		return Finding{}, true
	}

	return Finding{}, false
}

// extractRelativeLinks scans Markdown body text line by line, skipping fenced
// code blocks (``` or ~~~) and inline code spans, and returns all relative
// link targets with their 1-indexed line numbers.
func extractRelativeLinks(body string, startLine int) []markdownLink {
	var (
		links     []markdownLink
		inFence   bool
		fenceChar byte
		fenceLen  int
	)

	lineNum := startLine

	for rawLine := range strings.SplitSeq(body, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")

		if ch, count, ok := detectFenceMarker(line, !inFence); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
				fenceLen = count
				lineNum++

				continue
			}

			if ch == fenceChar && count >= fenceLen && isClosingFence(line, ch, count) {
				inFence = false
				fenceChar = 0
				fenceLen = 0
				lineNum++

				continue
			}
		}

		if !inFence {
			cleaned := stripInlineCodeSpans(line)
			for _, dest := range parseLineLinkDestinations(cleaned) {
				if target, ok := normalizeRelativeTarget(dest); ok {
					links = append(links, markdownLink{
						target: target,
						line:   lineNum,
					})
				}
			}
		}

		lineNum++
	}

	return links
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

// stripInlineCodeSpans replaces CommonMark inline backtick code spans with
// spaces so link syntax inside inline code is ignored.
func stripInlineCodeSpans(line string) string {
	if !strings.ContainsRune(line, '`') {
		return line
	}

	var b strings.Builder
	b.Grow(len(line))

	i := 0
	for i < len(line) {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++

			continue
		}

		ticks := 0
		for i+ticks < len(line) && line[i+ticks] == '`' {
			ticks++
		}

		closePos := findClosingBackticks(line, i+ticks, ticks)
		if closePos < 0 {
			b.WriteString(line[i : i+ticks])
			i += ticks

			continue
		}

		b.WriteByte(' ')

		i = closePos + ticks
	}

	return b.String()
}

// findClosingBackticks finds the index of an exact run of count backticks in s
// starting at from, returning -1 if no matching run exists.
func findClosingBackticks(s string, from, count int) int {
	i := from
	for i < len(s) {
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
		if pos > 0 && line[pos-1] == '\\' {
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
			i = closeBracket + 1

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

// parseAngleDestination parses a "<destination>" inside "(...)".
func parseAngleDestination(s string, angleStart int) (string, int, bool) {
	closeAngle := strings.IndexByte(s[angleStart+1:], '>')
	if closeAngle < 0 {
		return "", 0, false
	}

	dest := s[angleStart+1 : angleStart+1+closeAngle]

	closeParen := strings.IndexByte(s[angleStart+2+closeAngle:], ')')
	if closeParen < 0 {
		return "", 0, false
	}

	return unescapeCommonMarkDest(strings.TrimSpace(dest)), angleStart + 2 + closeAngle + closeParen, true
}

// scanBalancedParenEnd scans from start until the matching ')' at paren depth 0.
func scanBalancedParenEnd(s string, start int) (int, bool) {
	depth := 1
	end := start

	for end < len(s) && depth > 0 {
		if s[end] == '\\' && end+1 < len(s) {
			end += 2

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

// normalizeRelativeTarget filters out external URLs and pure #anchors, and
// strips any #anchor fragment from relative link destinations.
func normalizeRelativeTarget(dest string) (string, bool) {
	trimmed := strings.TrimSpace(dest)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", false
	}

	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "mailto:") {
		return "", false
	}

	target, _, _ := strings.Cut(trimmed, "#")
	if target == "" {
		return "", false
	}

	return target, true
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
