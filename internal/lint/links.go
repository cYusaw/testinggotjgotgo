// File links.go extracts relative Markdown link targets from SKILL.md bodies
// using a CommonMark AST parser (skipping fenced/indented code blocks, inline
// code spans, and HTML comments) and verifies that each target exists within
// the skill directory without escaping it.

package lint

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

// markdownParser is a shared stateless CommonMark parser used to extract link
// and image destinations from SKILL.md bodies.
var markdownParser = goldmark.New().Parser()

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
// escape or inaccessible symlink, or (Finding{}, false) to fall through to the
// missing-target finding.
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

// extractRelativeLinks parses Markdown body text with goldmark and returns all
// relative inline, image, and reference link targets with their 1-indexed line
// numbers.
func extractRelativeLinks(body string, startLine int) []markdownLink {
	source := []byte(body)
	pc := parser.NewContext()
	doc := markdownParser.Parse(text.NewReader(source), parser.WithContext(pc))

	var (
		links    []markdownLink
		seenDest = make(map[string]bool)
	)

	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}

		var dest []byte

		switch node := n.(type) {
		case *ast.Link:
			dest = node.Destination
		case *ast.Image:
			dest = node.Destination
		default:
			return ast.WalkContinue, nil
		}

		if target, ok := normalizeRelativeTarget(string(dest)); ok {
			seenDest[target] = true
			links = append(links, markdownLink{
				target: target,
				line:   nodeLineNumber(n, source, startLine),
			})
		}

		return ast.WalkContinue, nil
	})

	// Also validate unused CommonMark link reference definitions (e.g.
	// "[ref]: missing.md" with no matching "[text][ref]" usage).
	for _, ref := range pc.References() {
		target, ok := normalizeRelativeTarget(string(ref.Destination()))
		if !ok || seenDest[target] {
			continue
		}

		links = append(links, markdownLink{
			target: target,
			line:   findRefDefLine(body, string(ref.Label()), startLine),
		})
	}

	return links
}

// nodeLineNumber returns the 1-indexed line number in SKILL.md for an inline
// AST node by locating its first text segment (or enclosing block line).
func nodeLineNumber(n ast.Node, source []byte, startLine int) int {
	if offset, ok := firstNodeOffset(n); ok && offset <= len(source) {
		return startLine + bytes.Count(source[:offset], []byte{'\n'})
	}

	for parent := n.Parent(); parent != nil; parent = parent.Parent() {
		if parent.Type() == ast.TypeBlock && parent.Lines().Len() > 0 {
			offset := parent.Lines().At(0).Start
			if offset <= len(source) {
				return startLine + bytes.Count(source[:offset], []byte{'\n'})
			}
		}
	}

	return startLine
}

// firstNodeOffset finds the earliest source byte offset among n's descendant
// text segments.
func firstNodeOffset(n ast.Node) (int, bool) {
	found := false
	minOff := 0

	_ = ast.Walk(n, func(cur ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}

		if txt, ok := cur.(*ast.Text); ok {
			if !found || txt.Segment.Start < minOff {
				found = true
				minOff = txt.Segment.Start
			}
		}

		return ast.WalkContinue, nil
	})

	return minOff, found
}

// findRefDefLine locates the 1-indexed line number of a CommonMark link
// reference definition matching label in body, falling back to startLine.
func findRefDefLine(body, label string, startLine int) int {
	wantLabel := strings.ToLower(strings.TrimSpace(label))
	lineNum := startLine

	for rawLine := range strings.SplitSeq(body, "\n") {
		trimmed := strings.TrimLeft(strings.TrimSuffix(rawLine, "\r"), " ")
		if strings.HasPrefix(trimmed, "[") {
			if closeIdx := strings.Index(trimmed, "]:"); closeIdx > 1 {
				gotLabel := strings.ToLower(strings.TrimSpace(trimmed[1:closeIdx]))
				if gotLabel == wantLabel {
					return lineNum
				}
			}
		}

		lineNum++
	}

	return startLine
}

// normalizeRelativeTarget strips optional query/fragment suffixes and filters
// out external URI schemes, protocol-relative URLs, and pure #anchor or ?query
// references.
func normalizeRelativeTarget(raw string) (string, bool) {
	dest := unescapeMarkdownDest(strings.TrimSpace(raw))
	if dest == "" {
		return "", false
	}

	if strings.HasPrefix(dest, "#") || strings.HasPrefix(dest, "?") || strings.HasPrefix(dest, "//") {
		return "", false
	}

	if hasURIScheme(dest) {
		return "", false
	}

	if hashIdx := strings.IndexByte(dest, '#'); hashIdx >= 0 {
		dest = dest[:hashIdx]
	}

	if queryIdx := strings.IndexByte(dest, '?'); queryIdx >= 0 {
		dest = dest[:queryIdx]
	}

	dest = strings.TrimSpace(dest)
	if dest == "" {
		return "", false
	}

	return dest, true
}

// hasURIScheme reports whether dest starts with an RFC 3986 URI scheme
// ("scheme:", e.g. "https:", "mailto:", "tel:", "ftp:", "data:").
func hasURIScheme(dest string) bool {
	colonIdx := strings.IndexByte(dest, ':')
	if colonIdx <= 0 {
		return false
	}

	scheme := dest[:colonIdx]
	if !isASCIIAlpha(scheme[0]) {
		return false
	}

	for i := 1; i < len(scheme); i++ {
		ch := scheme[i]
		if !isASCIIAlpha(ch) && (ch < '0' || ch > '9') && ch != '+' && ch != '-' && ch != '.' {
			return false
		}
	}

	return true
}

// isASCIIAlpha reports whether ch is an ASCII letter.
func isASCIIAlpha(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
}

// unescapeMarkdownDest unescapes CommonMark ASCII punctuation backslash
// escapes (such as "\(" -> "(") in raw AST link destinations.
func unescapeMarkdownDest(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))

	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && isASCIIPunct(s[i+1]) {
			b.WriteByte(s[i+1])
			i++

			continue
		}

		b.WriteByte(s[i])
	}

	return b.String()
}

// isASCIIPunct reports whether ch is a CommonMark ASCII punctuation character.
func isASCIIPunct(ch byte) bool {
	return (ch >= '!' && ch <= '/') ||
		(ch >= ':' && ch <= '@') ||
		(ch >= '[' && ch <= '`') ||
		(ch >= '{' && ch <= '~')
}
