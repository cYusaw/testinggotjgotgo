package gitx

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/not-lucky/ars/internal/naming"
)

const (
	schemeHTTPS = "https"
	schemeSSH   = "ssh"
	gitSuffix   = ".git"
	scpPrefix   = "git@"
	skillMDFile = "SKILL.md"
	githubHost  = "github.com"
	gitlabHost  = "gitlab.com"
	skillsHost  = "skills.sh"
)

// SourceKind identifies whether a parsed source refers to a local directory or
// a remote Git repository.
type SourceKind string

const (
	// SourceKindLocal represents a local filesystem directory source.
	SourceKindLocal SourceKind = "local"
	// SourceKindGit represents a remote Git repository source.
	SourceKindGit SourceKind = "git"
)

// ParsedSource holds the normalized result of parsing a CLI skill source.
type ParsedSource struct {
	Kind                    SourceKind
	Raw                     string
	RepoURL                 string
	LocalPath               string
	Ref                     string
	Subpath                 string
	SkillSelector           string
	Pinned                  bool
	NeedsDefaultBranchCheck bool
	Notes                   []string
}

// webURLParts holds the split components of a GitHub or GitLab web URL.
type webURLParts struct {
	raw      string
	host     string
	hostPort string
	repoPath string
	marker   string
	tail     string
}

// ParseSource parses and validates a CLI skill source argument along with
// optional --ref and --subpath flags and the current working directory.
// It supports local paths, skills.sh URLs (parsed locally without HTTP),
// GitHub/GitLab web URLs, full Git URLs (https://, ssh://, git@host:path), and
// GitHub shorthand (owner/repo[/subpath][@ref]).
func ParseSource(raw, flagRef, flagSubpath, cwd string) (ParsedSource, error) {
	if err := validateSourceFlags(raw, flagRef); err != nil {
		return ParsedSource{}, err
	}

	normFlagSubpath, err := normalizeOptionalSubpath(flagSubpath)
	if err != nil {
		return ParsedSource{}, err
	}

	if isExplicitLocalPath(raw) {
		return parseLocalSource(
			raw,
			flagRef,
			normFlagSubpath,
			cwd,
		)
	}

	if containsControlOrSpace(raw) {
		return ParsedSource{}, newSourceError(
			fmt.Sprintf("source %q contains whitespace or control characters", raw),
			"",
		)
	}

	if err := checkSchemelessHostGuard(raw, cwd); err != nil {
		return ParsedSource{}, err
	}

	return parseRemoteSource(
		raw,
		flagRef,
		normFlagSubpath,
		cwd,
	)
}

// ValidateManifestSource enforces the remote transport allowlist for project
// manifest (ars.json) sources: only https://, ssh://, git@host:path, or GitHub
// shorthand are allowed; http://, file://, ext::, skills.sh URLs, and local
// paths are rejected.
func ValidateManifestSource(spec string) error {
	if spec == "" || strings.HasPrefix(spec, "-") {
		return newSourceError(fmt.Sprintf("invalid manifest source %q", spec), "")
	}

	if containsControlOrSpace(spec) {
		return newSourceError(fmt.Sprintf("manifest source %q contains whitespace or control characters", spec), "")
	}

	if isExplicitLocalPath(spec) {
		return newSourceError(fmt.Sprintf("local path is not allowed in ars.json: %q", spec), "")
	}

	lower := strings.ToLower(spec)

	switch {
	case strings.HasPrefix(lower, "http://"),
		strings.HasPrefix(lower, "file://"),
		strings.HasPrefix(lower, "ext::"):
		return newSourceError(fmt.Sprintf("disallowed transport in manifest source %q", spec), "")
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "ssh://"):
		return validateManifestURL(spec)
	case strings.HasPrefix(spec, scpPrefix):
		return validateSCPURL(spec)
	default:
		if hasExplicitScheme(spec) {
			return newSourceError(fmt.Sprintf("unsupported transport scheme in manifest source %q", spec), "")
		}

		if err := checkSchemelessHostGuard(spec, ""); err != nil {
			return err
		}

		_, err := parseGitHubShorthand(
			spec,
			"",
			"",
			"",
		)

		return err
	}
}

// validateManifestURL validates an https:// or ssh:// manifest source and
// rejects skills.sh hosts so manifest syncs never contact skills.sh.
func validateManifestURL(spec string) error {
	u, err := url.Parse(spec)
	if err != nil {
		return newSourceError(fmt.Sprintf("invalid URL %q: %v", spec, err), "")
	}

	if isSkillsShHost(u.Hostname()) {
		return newSourceError(
			fmt.Sprintf("skills.sh URL is not allowed in ars.json: %q", spec),
			"use the canonical https://github.com/<owner>/<repo>.git URL in ars.json",
		)
	}

	return validateRemoteURL(spec, false)
}

// CanonicalRepoURL canonicalizes a remote repository URL or GitHub shorthand
// into a consistent form (e.g. https://github.com/owner/repo.git) for
// same-source comparisons across shorthand, skills.sh, web URL, HTTPS, and SSH
// forms.
func CanonicalRepoURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	if strings.HasPrefix(strings.ToLower(trimmed), scpPrefix) {
		return canonicalizeSCPURL(trimmed)
	}

	if strings.Contains(trimmed, "://") {
		return canonicalizeStandardURL(trimmed)
	}

	return canonicalizeShorthandURL(trimmed)
}

// canonicalizeShorthandURL converts owner/repo[/subpath][@ref] to canonical
// https://github.com/<owner>/<repo>.git.
func canonicalizeShorthandURL(trimmed string) string {
	body, _, _ := strings.CutLast(trimmed, "@")
	body = strings.TrimRight(body, "/")

	owner, rest, ok := strings.Cut(body, "/")
	invalidOwner := !ok || owner == "" || rest == "" || strings.Contains(owner, ".")

	if invalidOwner {
		return trimmed
	}

	repo, _, _ := strings.Cut(rest, "/")
	repo = trimGitSuffixFold(repo)

	if repo == "" {
		return trimmed
	}

	return fmt.Sprintf(
		"https://%s/%s/%s.git",
		githubHost,
		strings.ToLower(owner),
		strings.ToLower(repo),
	)
}

// validateSourceFlags checks raw and flagRef for empty values, leading hyphens,
// and disallowed Git ref syntax.
func validateSourceFlags(raw, flagRef string) error {
	if raw == "" {
		return newSourceError("source must not be empty", "")
	}

	if strings.HasPrefix(raw, "-") {
		return newSourceError(fmt.Sprintf("source %q must not start with '-'", raw), "")
	}

	if flagRef != "" {
		return validateRef(flagRef)
	}

	return nil
}

// normalizeOptionalSubpath validates and normalizes a --subpath flag value.
func normalizeOptionalSubpath(flagSubpath string) (string, error) {
	if flagSubpath == "" {
		return "", nil
	}

	if strings.HasPrefix(flagSubpath, "-") {
		return "", newSourceError(fmt.Sprintf("subpath %q must not start with '-'", flagSubpath), "")
	}

	norm, err := naming.NormalizeTargetPath(flagSubpath)
	if err != nil {
		return "", newSourceError(fmt.Sprintf("invalid subpath %q: %v", flagSubpath, err), "")
	}

	return norm, nil
}

// isExplicitLocalPath reports whether raw uses an explicit local filesystem
// prefix (./, ../, /, ~/) or bare relative/home marker (., .., ~).
func isExplicitLocalPath(raw string) bool {
	isBareMarker := raw == "." || raw == ".." || raw == "~"
	if isBareMarker {
		return true
	}

	hasLocalPrefix := strings.HasPrefix(raw, "./") ||
		strings.HasPrefix(raw, "../") ||
		strings.HasPrefix(raw, "/") ||
		strings.HasPrefix(raw, "~/")

	return hasLocalPrefix
}

// parseLocalSource validates and resolves an explicit local directory source.
func parseLocalSource(raw, flagRef, normFlagSubpath, cwd string) (ParsedSource, error) {
	if containsControl(raw) {
		return ParsedSource{}, newSourceError(fmt.Sprintf("local path %q contains control characters", raw), "")
	}

	if flagRef != "" {
		return ParsedSource{}, newSourceError(
			fmt.Sprintf("--ref cannot be used with local source %q", raw),
			"remove --ref when adding a local directory",
		)
	}

	if normFlagSubpath != "" {
		return ParsedSource{}, newSourceError(
			fmt.Sprintf("--subpath cannot be used with local source %q", raw),
			"point the local path directly at the skill directory instead",
		)
	}

	resolved, err := resolveLocalPath(raw, cwd)
	if err != nil {
		return ParsedSource{}, err
	}

	return ParsedSource{
		Kind:      SourceKindLocal,
		Raw:       raw,
		LocalPath: resolved,
		Notes:     []string{},
	}, nil
}

// resolveLocalPath expands a leading ~/ and resolves relative paths against cwd.
func resolveLocalPath(raw, cwd string) (string, error) {
	p := raw

	if raw == "~" || strings.HasPrefix(raw, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", newSourceError(fmt.Sprintf("cannot expand home directory in %q: %v", raw, err), "")
		}

		if raw == "~" {
			p = home
		} else {
			p = filepath.Join(home, strings.TrimPrefix(raw, "~/"))
		}
	}

	if !filepath.IsAbs(p) && cwd != "" {
		p = filepath.Join(cwd, p)
	}

	return filepath.Clean(p), nil
}

// checkSchemelessHostGuard rejects unprefixed sources whose first '/'-delimited
// segment is a known hosting domain (skills.sh, github.com, gitlab.com and
// their www. variants) so they are never silently rewritten as GitHub shorthand.
func checkSchemelessHostGuard(raw, cwd string) error {
	if hasExplicitScheme(raw) || strings.HasPrefix(raw, scpPrefix) {
		return nil
	}

	firstSeg, _, _ := strings.Cut(raw, "/")
	hostCheck, _, _ := strings.Cut(firstSeg, "@")

	if !isGuardedHost(hostCheck) {
		return nil
	}

	suggestion := buildSchemelessSuggestion(raw)
	hint := "use " + suggestion

	if cwd != "" && localDirExists(filepath.Join(cwd, raw)) {
		hint = fmt.Sprintf("%s (or './%s' for the local directory)", hint, raw)
	}

	return newSourceError(
		fmt.Sprintf("source %q looks like a URL missing an explicit https:// scheme", raw),
		hint,
	)
}

// isGuardedHost reports whether host matches one of the scheme-less guard hosts
// case-insensitively.
func isGuardedHost(host string) bool {
	switch strings.ToLower(host) {
	case skillsHost, "www." + skillsHost,
		githubHost, "www." + githubHost,
		gitlabHost, "www." + gitlabHost:
		return true
	default:
		return false
	}
}

// buildSchemelessSuggestion formats an explicit https:// suggestion, splitting
// a trailing @ref into --ref <ref> so the suggested invocation is valid.
func buildSchemelessSuggestion(raw string) string {
	base, ref, hasAt := strings.CutLast(raw, "@")

	hasSplitRef := hasAt && base != "" && ref != ""
	if hasSplitRef {
		return fmt.Sprintf("https://%s --ref %s", base, ref)
	}

	return "https://" + raw
}

// parseRemoteSource dispatches a non-local source to the skills.sh parser, web
// URL parser, full Git URL parser, or GitHub shorthand parser.
func parseRemoteSource(raw, flagRef, normFlagSubpath, cwd string) (ParsedSource, error) {
	lower := strings.ToLower(raw)

	if strings.HasPrefix(lower, "ext::") {
		return ParsedSource{}, newSourceError(fmt.Sprintf("disallowed git ext:: transport in %q", raw), "")
	}

	if strings.HasPrefix(raw, scpPrefix) {
		return parseSCPSource(raw, flagRef, normFlagSubpath)
	}

	if strings.Contains(raw, "://") {
		return parseSchemeURLSource(raw, flagRef, normFlagSubpath)
	}

	if strings.Contains(raw, "::") {
		return ParsedSource{}, newSourceError(fmt.Sprintf("unsupported remote-helper syntax in %q", raw), "")
	}

	return parseGitHubShorthand(
		raw,
		flagRef,
		normFlagSubpath,
		cwd,
	)
}

// parseSchemeURLSource parses URLs containing "://", routing skills.sh hosts
// to the local skills.sh parser (never falling through to git), GitHub/GitLab
// HTTPS URLs to the web parser, and other https/ssh URLs to the full Git parser.
func parseSchemeURLSource(raw, flagRef, normFlagSubpath string) (ParsedSource, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return ParsedSource{}, newSourceError(fmt.Sprintf("invalid URL %q: %v", raw, err), "")
	}

	if isSkillsShHost(u.Hostname()) {
		return parseSkillsShURL(
			raw,
			u,
			flagRef,
			normFlagSubpath,
		)
	}

	scheme := strings.ToLower(u.Scheme)
	if scheme != schemeHTTPS && scheme != schemeSSH {
		return ParsedSource{}, newSourceError(
			fmt.Sprintf("unsupported URL scheme %q in %q", u.Scheme, raw),
			"use https://, ssh://, git@host:owner/repo.git, or owner/repo shorthand",
		)
	}

	if scheme == schemeHTTPS && isGitWebHost(u.Hostname()) {
		return parseGitWebURL(
			raw,
			u,
			flagRef,
			normFlagSubpath,
		)
	}

	if err := validateRemoteURL(raw, false); err != nil {
		return ParsedSource{}, err
	}

	return ParsedSource{
		Kind:    SourceKindGit,
		Raw:     raw,
		RepoURL: stripTrailingSlash(raw),
		Ref:     flagRef,
		Subpath: normFlagSubpath,
		Pinned:  flagRef != "",
		Notes:   []string{},
	}, nil
}

// isSkillsShHost reports whether host is skills.sh or www.skills.sh
// (case-insensitive).
func isSkillsShHost(host string) bool {
	lower := strings.ToLower(host)

	return lower == skillsHost || lower == "www."+skillsHost
}

// isGitWebHost reports whether host is GitHub or GitLab (including www.).
func isGitWebHost(host string) bool {
	norm := normalizeWebHost(host)

	return norm == githubHost || norm == gitlabHost
}

// parseSkillsShURL locally parses https://skills.sh/<owner>/<repo>[/<skill>]
// without making any network requests.
func parseSkillsShURL(raw string, u *url.URL, flagRef, normFlagSubpath string) (ParsedSource, error) {
	if err := validateSkillsShURLBase(raw, u); err != nil {
		return ParsedSource{}, err
	}

	segments, err := parseSkillsShSegments(raw, u.EscapedPath())
	if err != nil {
		return ParsedSource{}, err
	}

	owner := segments[0]
	repo := trimGitSuffixFold(segments[1])

	if err := validateSkillsShRepoParts(owner, repo); err != nil {
		return ParsedSource{}, err
	}

	repoURL := fmt.Sprintf(
		"https://%s/%s/%s.git",
		githubHost,
		owner,
		repo,
	)

	if len(segments) == 3 {
		skill := segments[2]
		if err := naming.ValidateSkillsShSegment(skill); err != nil {
			return ParsedSource{}, newSourceError(fmt.Sprintf("invalid skills.sh skill segment %q: %v", skill, err), "")
		}

		if normFlagSubpath != "" {
			return ParsedSource{}, newSourceError(
				fmt.Sprintf("cannot combine --subpath with 3-segment skills.sh URL %q", raw),
				"remove --subpath or use the 2-segment skills.sh repository URL",
			)
		}

		return ParsedSource{
			Kind:          SourceKindGit,
			Raw:           raw,
			RepoURL:       repoURL,
			Ref:           flagRef,
			SkillSelector: skill,
			Pinned:        flagRef != "",
			Notes: []string{
				fmt.Sprintf("resolved skills.sh URL to %s (skill %q)", repoURL, skill),
			},
		}, nil
	}

	return ParsedSource{
		Kind:    SourceKindGit,
		Raw:     raw,
		RepoURL: repoURL,
		Ref:     flagRef,
		Subpath: normFlagSubpath,
		Pinned:  flagRef != "",
		Notes: []string{
			"resolved skills.sh URL to " + repoURL,
		},
	}, nil
}

// validateSkillsShURLBase enforces https-only, no userinfo, and default-only
// port rules on skills.sh URLs.
func validateSkillsShURLBase(raw string, u *url.URL) error {
	if !strings.EqualFold(u.Scheme, schemeHTTPS) {
		return newSourceError(
			fmt.Sprintf("skills.sh URL must use https:// scheme: %q", raw),
			fmt.Sprintf("use https://%s%s", u.Hostname(), u.EscapedPath()),
		)
	}

	if u.User != nil {
		return newSourceError(fmt.Sprintf("embedded credentials are not allowed in skills.sh URL %q", raw), "")
	}

	if strings.HasSuffix(u.Host, ":") {
		return newSourceError(fmt.Sprintf("empty port is not allowed in skills.sh URL %q", raw), "")
	}

	if port := u.Port(); port != "" && port != "443" {
		return newSourceError(
			fmt.Sprintf("non-default port %q is not allowed in skills.sh URL %q", port, raw),
			"remove the port and use https://skills.sh/<owner>/<repo>",
		)
	}

	return nil
}

// parseSkillsShSegments splits and validates the path segment count (2 or 3)
// from the escaped path of a skills.sh URL so percent-encoded slashes (%2F)
// cannot smuggle extra segments.
func parseSkillsShSegments(raw, escapedPath string) ([]string, error) {
	if containsControlOrSpace(escapedPath) || strings.Contains(escapedPath, `\`) {
		return nil, newSourceError(fmt.Sprintf("invalid path in skills.sh URL %q", raw), "")
	}

	trimmed := strings.Trim(escapedPath, "/")
	if trimmed == "" {
		return nil, newSourceError(
			fmt.Sprintf("skills.sh URL %q must include <owner>/<repo>", raw),
			"use https://skills.sh/<owner>/<repo> or https://skills.sh/<owner>/<repo>/<skill>",
		)
	}

	segments := strings.Split(trimmed, "/")
	if len(segments) < 2 || len(segments) > 3 {
		return nil, newSourceError(
			fmt.Sprintf("skills.sh URL %q must have 2 or 3 path segments, got %d", raw, len(segments)),
			"use https://skills.sh/<owner>/<repo> or https://skills.sh/<owner>/<repo>/<skill>",
		)
	}

	return segments, nil
}

// validateSkillsShRepoParts validates the owner and repo segments of a
// skills.sh URL after case-insensitive trailing .git stripping.
func validateSkillsShRepoParts(owner, repo string) error {
	if err := naming.ValidateSkillsShSegment(owner); err != nil {
		return newSourceError(fmt.Sprintf("invalid skills.sh owner %q: %v", owner, err), "")
	}

	if strings.EqualFold(repo, gitSuffix) {
		return newSourceError(fmt.Sprintf("invalid skills.sh repo %q", repo), "")
	}

	if err := naming.ValidateSkillsShSegment(repo); err != nil {
		return newSourceError(fmt.Sprintf("invalid skills.sh repo %q: %v", repo, err), "")
	}

	return nil
}

// webMarkersForHost returns the supported web URL markers for host.
func webMarkersForHost(host string) []string {
	if host == gitlabHost {
		return []string{"/-/tree/", "/-/blob/", "/tree/", "/blob/"}
	}

	return []string{"/tree/", "/blob/"}
}

// hasTrailingWebMarker reports whether trimmedPath ends with a bare web marker
// preceded by at least <owner>/<repo>.
func hasTrailingWebMarker(host, trimmedPath string) bool {
	suffixes := []string{"/tree", "/blob"}
	if host == gitlabHost {
		suffixes = []string{"/-/tree", "/-/blob", "/tree", "/blob"}
	}

	for _, suffix := range suffixes {
		if before, ok := strings.CutSuffix(trimmedPath, suffix); ok && strings.Contains(before, "/") {
			return true
		}
	}

	return false
}

// parseGitWebURL parses GitHub and GitLab HTTPS repository and /tree/, /blob/,
// /-/tree/, and /-/blob/ web URLs, stripping query/fragment and enforcing
// /SKILL.md on blobs.
func parseGitWebURL(raw string, u *url.URL, flagRef, normFlagSubpath string) (ParsedSource, error) {
	if err := validateRemoteURL(raw, true); err != nil {
		return ParsedSource{}, err
	}

	host := normalizeWebHost(u.Hostname())
	hostPort := formatHostPort(host, u.Scheme, u.Port())
	trimmedPath := strings.Trim(u.Path, "/")

	parts, hasMarker, err := splitWebMarker(
		raw,
		host,
		hostPort,
		trimmedPath,
	)
	if err != nil {
		return ParsedSource{}, err
	}

	if !hasMarker {
		return buildPlainWebRepoSource(
			parts,
			trimmedPath,
			flagRef,
			normFlagSubpath,
		)
	}

	return buildMarkedWebSource(parts, flagRef, normFlagSubpath)
}

// buildMarkedWebSource validates and builds a ParsedSource from a split web
// /tree/ or /blob/ URL.
func buildMarkedWebSource(parts webURLParts, flagRef, normFlagSubpath string) (ParsedSource, error) {
	if err := validateWebRepoPath(parts.host, parts.raw, parts.repoPath); err != nil {
		return ParsedSource{}, err
	}

	isBlob := parts.marker == "/blob/" || parts.marker == "/-/blob/"
	notes := []string{}
	tail := parts.tail

	if isBlob {
		if normFlagSubpath != "" {
			return ParsedSource{}, newSourceError(
				fmt.Sprintf("cannot combine --subpath %q with blob URL %q", normFlagSubpath, parts.raw),
				"remove --subpath or pass the repository URL without /blob/",
			)
		}

		var err error

		tail, err = stripBlobSkillMD(parts)
		if err != nil {
			return ParsedSource{}, err
		}

		notes = append(notes, fmt.Sprintf("stripped '/%s' from web URL", skillMDFile))
	}

	inlineRef, inlineSubpath, err := splitWebRefAndSubpath(parts.raw, tail)
	if err != nil {
		return ParsedSource{}, err
	}

	if flagRef != "" {
		msg := fmt.Sprintf(
			"cannot combine --ref %q with ref %q from web URL %q",
			flagRef,
			inlineRef,
			parts.raw,
		)

		return ParsedSource{}, newSourceError(msg, "remove --ref or pass the bare repository URL")
	}

	if inlineSubpath != "" && normFlagSubpath != "" {
		msg := fmt.Sprintf(
			"cannot combine --subpath %q with subpath %q from web URL %q",
			normFlagSubpath,
			inlineSubpath,
			parts.raw,
		)

		return ParsedSource{}, newSourceError(msg, "remove --subpath or pass the repository URL without a subpath")
	}

	repoURL := formatHTTPSRepoURL(parts.hostPort, trimGitSuffixFold(parts.repoPath))

	return ParsedSource{
		Kind:                    SourceKindGit,
		Raw:                     parts.raw,
		RepoURL:                 repoURL,
		Ref:                     inlineRef,
		Subpath:                 cmp.Or(inlineSubpath, normFlagSubpath),
		Pinned:                  false,
		NeedsDefaultBranchCheck: true,
		Notes:                   notes,
	}, nil
}

// buildPlainWebRepoSource handles bare GitHub/GitLab HTTPS repository URLs
// (with or without query parameters or fragments) consistently.
func buildPlainWebRepoSource(
	parts webURLParts,
	trimmedPath string,
	flagRef string,
	normFlagSubpath string,
) (ParsedSource, error) {
	if err := validateWebRepoPath(parts.host, parts.raw, trimmedPath); err != nil {
		return ParsedSource{}, err
	}

	repoURL := formatHTTPSRepoURL(parts.hostPort, trimGitSuffixFold(trimmedPath))

	return ParsedSource{
		Kind:    SourceKindGit,
		Raw:     parts.raw,
		RepoURL: repoURL,
		Ref:     flagRef,
		Subpath: normFlagSubpath,
		Pinned:  flagRef != "",
		Notes:   []string{},
	}, nil
}

// validateWebRepoPath ensures a GitHub/GitLab web URL repository path has
// valid owner/repo segments (exactly two on GitHub, at least two on GitLab)
// with no delimiter or percent-escape characters.
func validateWebRepoPath(host, raw, repoPath string) error {
	if repoPath == "" {
		return newSourceError(fmt.Sprintf("missing repository path in web URL %q", raw), "")
	}

	segments := strings.Split(repoPath, "/")
	if len(segments) < 2 {
		return newSourceError(fmt.Sprintf("incomplete repository path %q in web URL %q", repoPath, raw), "")
	}

	if host == githubHost && len(segments) != 2 {
		return newSourceError(fmt.Sprintf("invalid GitHub repository path %q in web URL %q", repoPath, raw), "")
	}

	for _, seg := range segments {
		invalidSeg := seg == "" ||
			seg == "." ||
			seg == ".." ||
			strings.HasPrefix(seg, "-") ||
			strings.ContainsAny(seg, "?#@%")
		if invalidSeg {
			return newSourceError(fmt.Sprintf("invalid repository path segment %q in web URL %q", seg, raw), "")
		}
	}

	if trimGitSuffixFold(segments[len(segments)-1]) == "" {
		return newSourceError(fmt.Sprintf("invalid repository name in web URL %q", raw), "")
	}

	return nil
}

// splitWebMarker splits a trimmed URL path at the earliest host-appropriate
// tree/blob web marker. Returns an error if the URL ends with a bare marker
// lacking a ref (e.g. ".../tree/").
func splitWebMarker(raw, host, hostPort, trimmedPath string) (webURLParts, bool, error) {
	bestIdx := -1
	bestMarker := ""

	if firstSlash := strings.IndexByte(trimmedPath, '/'); firstSlash >= 0 {
		searchStart := firstSlash + 1
		searchRegion := trimmedPath[searchStart:]

		for _, marker := range webMarkersForHost(host) {
			relIdx := strings.Index(searchRegion, marker)
			if relIdx < 0 {
				continue
			}

			idx := searchStart + relIdx

			// Pick the earliest marker; prefer longer GitLab /-/ markers on ties.
			isEarlier := bestIdx < 0 || idx < bestIdx || (idx == bestIdx && len(marker) > len(bestMarker))
			if isEarlier {
				bestIdx = idx
				bestMarker = marker
			}
		}
	}

	if bestIdx >= 0 {
		return webURLParts{
			raw:      raw,
			host:     host,
			hostPort: hostPort,
			repoPath: trimmedPath[:bestIdx],
			marker:   bestMarker,
			tail:     trimmedPath[bestIdx+len(bestMarker):],
		}, true, nil
	}

	if hasTrailingWebMarker(host, trimmedPath) {
		return webURLParts{}, false, newSourceError(fmt.Sprintf("missing ref in web URL %q", raw), "")
	}

	return webURLParts{raw: raw, host: host, hostPort: hostPort}, false, nil
}

// stripBlobSkillMD enforces that /blob/ and /-/blob/ URLs end in /SKILL.md and
// returns the remaining <ref>[/<subpath>] tail after stripping /SKILL.md.
func stripBlobSkillMD(parts webURLParts) (string, error) {
	stripped, ok := strings.CutSuffix(parts.tail, "/"+skillMDFile)
	if !ok || stripped == "" {
		hint := buildBlobFailureHint(parts)

		return "", newSourceError(
			fmt.Sprintf("blob URL %q must point to a %s file", parts.raw, skillMDFile),
			hint,
		)
	}

	return stripped, nil
}

// buildBlobFailureHint constructs an actionable /tree/ hint when parts.tail
// includes a ref + path, or a generic --ref/--subpath hint when ref is absent.
func buildBlobFailureHint(parts webURLParts) string {
	parent, _, hasSlash := strings.CutLast(parts.tail, "/")
	if !hasSlash || parent == "" {
		return "pass the repository URL with --ref and --subpath"
	}

	treeMarker := strings.Replace(
		parts.marker,
		"blob",
		"tree",
		1,
	)
	treeURL := fmt.Sprintf(
		"https://%s/%s%s%s",
		parts.hostPort,
		parts.repoPath,
		treeMarker,
		parent,
	)

	return fmt.Sprintf("use %s or pass the repository URL with --subpath", treeURL)
}

// splitWebRefAndSubpath extracts the single-segment ref and optional subpath
// from the portion of a web URL following /tree/ or /blob/.
func splitWebRefAndSubpath(raw, tail string) (string, string, error) {
	inlineRef, rest, hasSub := strings.Cut(tail, "/")
	if inlineRef == "" {
		return "", "", newSourceError(fmt.Sprintf("missing ref in web URL %q", raw), "")
	}

	if err := validateRef(inlineRef); err != nil {
		return "", "", err
	}

	if !hasSub || rest == "" {
		return inlineRef, "", nil
	}

	normSub, err := naming.NormalizeTargetPath(rest)
	if err != nil {
		msg := fmt.Sprintf(
			"invalid subpath %q in web URL %q: %v",
			rest,
			raw,
			err,
		)

		return "", "", newSourceError(msg, "")
	}

	return inlineRef, normSub, nil
}

// parseSCPSource validates and parses a git@host:owner/repo.git source.
func parseSCPSource(raw, flagRef, normFlagSubpath string) (ParsedSource, error) {
	if err := validateSCPURL(raw); err != nil {
		return ParsedSource{}, err
	}

	return ParsedSource{
		Kind:    SourceKindGit,
		Raw:     raw,
		RepoURL: stripTrailingSlash(raw),
		Ref:     flagRef,
		Subpath: normFlagSubpath,
		Pinned:  flagRef != "",
		Notes:   []string{},
	}, nil
}

// parseGitHubShorthand parses owner/repo[/subpath][@ref] into a canonical
// GitHub repository source.
func parseGitHubShorthand(raw, flagRef, normFlagSubpath, cwd string) (ParsedSource, error) {
	body, inlineRef, hasAt := strings.CutLast(raw, "@")
	if hasAt {
		if inlineRef == "" {
			return ParsedSource{}, newSourceError(fmt.Sprintf("empty ref after '@' in %q", raw), "")
		}

		if err := validateRef(inlineRef); err != nil {
			return ParsedSource{}, err
		}

		if flagRef != "" {
			msg := fmt.Sprintf(
				"cannot combine --ref %q with inline ref %q in %q",
				flagRef,
				inlineRef,
				raw,
			)

			return ParsedSource{}, newSourceError(
				msg,
				"specify the ref either inline with @ref or via --ref, not both",
			)
		}
	}

	body = strings.TrimRight(body, "/")

	owner, rest, ok := strings.Cut(body, "/")
	missingOwnerRepo := !ok || owner == "" || rest == ""

	if missingOwnerRepo {
		return ParsedSource{}, newSourceError(
			fmt.Sprintf("invalid source %q: expected owner/repo[/subpath][@ref], a URL, or a local path", raw),
			"prefix local directories with './' (for example './my-skill')",
		)
	}

	repo, inlineSubpath, hasSubpath := strings.Cut(rest, "/")

	if err := validateShorthandSegments(owner, repo); err != nil {
		return ParsedSource{}, err
	}

	repo = trimGitSuffixFold(repo)

	normInlineSub, err := parseInlineSubpath(
		raw,
		inlineSubpath,
		hasSubpath,
		normFlagSubpath,
	)
	if err != nil {
		return ParsedSource{}, err
	}

	notes := []string{}
	matchesLocalDir := cwd != "" && !hasAt && localDirExists(filepath.Join(cwd, raw))

	if matchesLocalDir {
		notes = append(notes, fmt.Sprintf("treating '%s' as GitHub repo; use './%s' for the local directory", raw, raw))
	}

	resolvedRef := cmp.Or(inlineRef, flagRef)
	repoURL := fmt.Sprintf(
		"https://%s/%s/%s.git",
		githubHost,
		owner,
		repo,
	)

	return ParsedSource{
		Kind:    SourceKindGit,
		Raw:     raw,
		RepoURL: repoURL,
		Ref:     resolvedRef,
		Subpath: cmp.Or(normInlineSub, normFlagSubpath),
		Pinned:  resolvedRef != "",
		Notes:   notes,
	}, nil
}

// validateShorthandSegments validates owner and repo segments of GitHub
// shorthand, rejecting dotted host-like owners and invalid repository names.
func validateShorthandSegments(owner, repo string) error {
	if strings.Contains(owner, ".") {
		return newSourceError(
			fmt.Sprintf("invalid GitHub owner %q: scheme-less hostnames require https:// or ssh://", owner),
			"",
		)
	}

	if err := naming.ValidateSkillsShSegment(owner); err != nil {
		return newSourceError(fmt.Sprintf("invalid GitHub owner %q: %v", owner, err), "")
	}

	trimmedRepo := trimGitSuffixFold(repo)
	if strings.EqualFold(trimmedRepo, gitSuffix) {
		return newSourceError(fmt.Sprintf("invalid GitHub repo %q", repo), "")
	}

	if err := naming.ValidateSkillsShSegment(trimmedRepo); err != nil {
		return newSourceError(fmt.Sprintf("invalid GitHub repo %q: %v", repo, err), "")
	}

	return nil
}

// parseInlineSubpath validates an inline shorthand subpath and rejects
// conflicts with --subpath.
func parseInlineSubpath(raw, inlineSubpath string, hasSubpath bool, normFlagSubpath string) (string, error) {
	if !hasSubpath {
		return "", nil
	}

	normInline, err := naming.NormalizeTargetPath(inlineSubpath)
	if err != nil {
		msg := fmt.Sprintf(
			"invalid subpath %q in %q: %v",
			inlineSubpath,
			raw,
			err,
		)

		return "", newSourceError(msg, "")
	}

	if normFlagSubpath != "" {
		msg := fmt.Sprintf(
			"cannot combine --subpath %q with inline subpath %q in %q",
			normFlagSubpath,
			normInline,
			raw,
		)

		return "", newSourceError(msg, "specify the subpath either inline or via --subpath, not both")
	}

	return normInline, nil
}

// validateRemoteURL validates an https:// or ssh:// URL against embedded
// credentials, invalid hostnames/ports, traversal, encoded path delimiters, and
// disallowed query/fragment.
func validateRemoteURL(raw string, allowQueryOrFragment bool) error {
	if containsControlOrSpace(raw) {
		return newSourceError(fmt.Sprintf("URL %q contains whitespace or control characters", raw), "")
	}

	u, err := url.Parse(raw)
	if err != nil {
		return newSourceError(fmt.Sprintf("invalid URL %q: %v", raw, err), "")
	}

	if err := validateURLUser(raw, u); err != nil {
		return err
	}

	if err := validateURLHostAndPort(raw, u); err != nil {
		return err
	}

	hasQueryOrFrag := u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "?#")
	if !allowQueryOrFragment && hasQueryOrFrag {
		return newSourceError(fmt.Sprintf("URL %q must not include query or fragment", raw), "")
	}

	return validateURLPath(raw, u)
}

// validateURLUser forbids userinfo on https:// and passwords or option-like
// usernames on ssh://.
func validateURLUser(raw string, u *url.URL) error {
	if u.User == nil {
		return nil
	}

	if strings.EqualFold(u.Scheme, schemeHTTPS) {
		return newSourceError(fmt.Sprintf("embedded credentials are not allowed in %q", raw), "")
	}

	if _, hasPass := u.User.Password(); hasPass {
		return newSourceError(fmt.Sprintf("embedded password is not allowed in %q", raw), "")
	}

	user := u.User.Username()
	invalidUser := user == "" || strings.HasPrefix(user, "-") || containsControlOrSpace(user)

	if invalidUser {
		return newSourceError(fmt.Sprintf("invalid username in %q", raw), "")
	}

	return nil
}

// validateURLHostAndPort rejects empty, leading-hyphen, or whitespace/control
// hostnames and malformed port specifications.
func validateURLHostAndPort(raw string, u *url.URL) error {
	host := u.Hostname()
	invalidHost := host == "" || strings.HasPrefix(host, "-") || containsControlOrSpace(host)

	if invalidHost {
		return newSourceError(fmt.Sprintf("invalid hostname in %q", raw), "")
	}

	if strings.HasSuffix(u.Host, ":") {
		return newSourceError(fmt.Sprintf("empty port in %q", raw), "")
	}

	if port := u.Port(); port != "" {
		p, err := strconv.Atoi(port)
		invalidPort := err != nil || p < 1 || p > 65535

		if invalidPort {
			return newSourceError(fmt.Sprintf("invalid port %q in %q", port, raw), "")
		}
	}

	return nil
}

// validateURLPath rejects encoded path/query/fragment delimiters, control
// characters, ".." traversal, and empty paths.
func validateURLPath(raw string, u *url.URL) error {
	if hasEncodedPathDelimiter(u.EscapedPath()) {
		return newSourceError(fmt.Sprintf("URL path contains disallowed percent-encoded delimiter in %q", raw), "")
	}

	if containsControlOrSpace(u.Path) {
		return newSourceError(fmt.Sprintf("URL path contains whitespace or control characters in %q", raw), "")
	}

	if hasParentTraversal(u.Path) {
		return newSourceError(fmt.Sprintf("URL path must not contain '..' in %q", raw), "")
	}

	if strings.Trim(u.Path, "/.") == "" {
		return newSourceError(fmt.Sprintf("missing repository path in %q", raw), "")
	}

	return nil
}

// hasEncodedPathDelimiter reports whether escapedPath contains percent-encoded
// path/query/fragment/NUL delimiters (%2f, %5c, %3f, %23, %00) that could
// smuggle segments or delimiters after decoding.
func hasEncodedPathDelimiter(escapedPath string) bool {
	lower := strings.ToLower(escapedPath)
	for _, seq := range []string{"%2f", "%5c", "%3f", "%23", "%00"} {
		if strings.Contains(lower, seq) {
			return true
		}
	}

	return false
}

// validateSCPURL validates git@host:path SCP-style SSH URLs against SSH option
// injection (leading "-" in host), skills.sh host misuse, traversal, query or
// fragment suffixes, and nested transport schemes.
func validateSCPURL(raw string) error {
	if strings.Contains(raw, "::") {
		return newSourceError(fmt.Sprintf("disallowed git remote-helper transport in %q", raw), "")
	}

	if containsControlOrSpace(raw) {
		return newSourceError(fmt.Sprintf("SCP URL %q contains whitespace or control characters", raw), "")
	}

	rest := strings.TrimPrefix(raw, scpPrefix)
	if strings.HasPrefix(rest, "[") {
		return newSourceError(fmt.Sprintf("bracketed host requires ssh:// scheme in %q", raw), "")
	}

	host, repoPath, ok := strings.Cut(rest, ":")
	invalidHost := !ok || host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, `/\@[]`)

	if invalidHost {
		return newSourceError(fmt.Sprintf("invalid git@host:path source %q", raw), "")
	}

	if isSkillsShHost(host) {
		return newSourceError(
			fmt.Sprintf("skills.sh URL must use https:// scheme: %q", raw),
			"use https://skills.sh/<owner>/<repo>",
		)
	}

	if isInvalidSCPRepoPath(repoPath) {
		return newSourceError(fmt.Sprintf("invalid repository path in %q", raw), "")
	}

	return nil
}

// isInvalidSCPRepoPath reports whether an SCP repository path is empty,
// option-like, contains query/fragment delimiters, uses a nested scheme/ext::,
// or contains parent traversal.
func isInvalidSCPRepoPath(repoPath string) bool {
	badPrefixOrDelim := repoPath == "" ||
		strings.HasPrefix(repoPath, "-") ||
		strings.ContainsAny(repoPath, "?#")
	if badPrefixOrDelim {
		return true
	}

	lower := strings.ToLower(repoPath)
	if strings.HasPrefix(lower, "ext::") || strings.Contains(repoPath, "://") {
		return true
	}

	return hasParentTraversal(repoPath) || strings.Trim(repoPath, "/.") == ""
}

// ValidateRef rejects Git ref values that start with '-', contain whitespace or
// control characters, or contain Git revision-spec metacharacters.
func ValidateRef(ref string) error {
	return validateRef(ref)
}

// validateRef rejects leading hyphens, whitespace/control characters, and Git
// rev-spec metacharacters ("..", "@{", ~^:\?*[]).
func validateRef(ref string) error {
	if ref == "" {
		return nil
	}

	invalidRef := strings.HasPrefix(ref, "-") ||
		containsControlOrSpace(ref) ||
		strings.Contains(ref, "..") ||
		strings.Contains(ref, "@{") ||
		strings.ContainsAny(ref, `~^:\?*[]`)

	if invalidRef {
		return newSourceError(fmt.Sprintf("invalid ref %q", ref), "")
	}

	return nil
}

// canonicalizeSCPURL normalizes git@host:path into https://<host>/<path>.git.
func canonicalizeSCPURL(raw string) string {
	rest := raw[len(scpPrefix):]

	host, repoPath, ok := strings.Cut(rest, ":")
	missingParts := !ok || host == "" || repoPath == ""

	if missingParts {
		return raw
	}

	host = normalizeWebHost(host)
	cleanPath := trimGitSuffixFold(strings.Trim(repoPath, "/"))

	if cleanPath == "" {
		return raw
	}

	if host == githubHost || host == gitlabHost {
		cleanPath = strings.ToLower(cleanPath)
	}

	return formatHTTPSRepoURL(host, cleanPath)
}

// canonicalizeStandardURL normalizes an https:// or ssh:// URL (including
// skills.sh and GitHub/GitLab web URLs) into canonical
// https://<host>[:port]/<path>.git form for same-source comparison.
func canonicalizeStandardURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return raw
	}

	if isSkillsShHost(u.Hostname()) {
		parsed, parseErr := parseSkillsShURL(
			raw,
			u,
			"",
			"",
		)
		if parseErr == nil {
			return canonicalizeStandardURL(parsed.RepoURL)
		}
	}

	host := normalizeWebHost(u.Hostname())
	hostPort := formatHostPort(host, u.Scheme, u.Port())
	cleanPath := strings.Trim(u.Path, "/")

	if host == githubHost || host == gitlabHost {
		parts, hasMarker, splitErr := splitWebMarker(
			raw,
			host,
			hostPort,
			cleanPath,
		)
		if splitErr == nil && hasMarker {
			cleanPath = parts.repoPath
		}
	}

	cleanPath = trimGitSuffixFold(cleanPath)
	if cleanPath == "" {
		return raw
	}

	if host == githubHost || host == gitlabHost {
		cleanPath = strings.ToLower(cleanPath)
	}

	return formatHTTPSRepoURL(hostPort, cleanPath)
}

// formatHTTPSRepoURL constructs a normalized https://<host>/<path>.git URL via
// net/url so decoded path bytes are properly escaped rather than interpolated.
func formatHTTPSRepoURL(hostPort, cleanPath string) string {
	return (&url.URL{
		Scheme: schemeHTTPS,
		Host:   hostPort,
		Path:   "/" + cleanPath + ".git",
	}).String()
}

// formatHostPort formats host and optional non-default port, preserving IPv6
// brackets cleanly.
func formatHostPort(host, scheme, port string) string {
	if port != "" && !isDefaultPort(scheme, port) {
		return net.JoinHostPort(host, port)
	}

	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}

	return host
}

// trimGitSuffixFold removes a single trailing ".git" suffix case-insensitively.
func trimGitSuffixFold(p string) string {
	if len(p) >= len(gitSuffix) && strings.EqualFold(p[len(p)-len(gitSuffix):], gitSuffix) {
		return p[:len(p)-len(gitSuffix)]
	}

	return p
}

// isDefaultPort reports whether port is the standard default for scheme.
func isDefaultPort(scheme, port string) bool {
	return (strings.EqualFold(scheme, schemeHTTPS) && port == "443") ||
		(strings.EqualFold(scheme, schemeSSH) && port == "22")
}

// normalizeWebHost lowercases host and collapses www.github.com /
// www.gitlab.com to their apex domain names.
func normalizeWebHost(host string) string {
	lower := strings.ToLower(host)

	switch lower {
	case "www." + githubHost:
		return githubHost
	case "www." + gitlabHost:
		return gitlabHost
	default:
		return lower
	}
}

// hasExplicitScheme reports whether raw contains a URL scheme separator ("://")
// or Git remote-helper separator ("::").
func hasExplicitScheme(raw string) bool {
	return strings.Contains(raw, "://") || strings.Contains(raw, "::")
}

// hasParentTraversal reports whether p contains any ".." path segment after
// normalizing backslashes to forward slashes.
func hasParentTraversal(p string) bool {
	cleaned := strings.ReplaceAll(p, `\`, "/")
	for seg := range strings.SplitSeq(cleaned, "/") {
		if seg == ".." {
			return true
		}
	}

	return false
}

// containsControlOrSpace reports whether s contains any Unicode whitespace or
// control rune.
func containsControlOrSpace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}

	return false
}

// containsControl reports whether s contains any Unicode control rune.
func containsControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}

	return false
}

// stripTrailingSlash removes trailing '/' characters from a URL string.
func stripTrailingSlash(raw string) string {
	return strings.TrimRight(raw, "/")
}

// localDirExists reports whether path exists on disk and is a directory.
func localDirExists(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.IsDir()
}
