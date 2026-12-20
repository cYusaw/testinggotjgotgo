// Package sourceurl provides pure validation and normalization primitives for
// remote Git repository URLs, SCP-style SSH remotes, GitHub shorthands, and
// Git refs. It performs no filesystem or subprocess I/O.
package sourceurl

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/not-lucky/ars/internal/naming"
)

const (
	scpPrefix   = "git@"
	schemeHTTPS = "https"
	gitSuffix   = ".git"
)

// ErrInvalid is the sentinel error for malformed or disallowed remote source
// URLs, shorthands, subpaths, or Git refs.
var ErrInvalid = errors.New("invalid source")

// Error describes a source validation failure along with an optional remedy
// hint for user-facing diagnostics.
type Error struct {
	Message string
	Hint    string
	Err     error
}

// Error returns the human-readable validation message.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}

	if e.Message != "" {
		return e.Message
	}

	if e.Err != nil {
		return e.Err.Error()
	}

	return ErrInvalid.Error()
}

// Unwrap returns the underlying sentinel or wrapped error.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}

	if e.Err != nil {
		return e.Err
	}

	return ErrInvalid
}

func newError(message, hint string) error {
	return &Error{
		Message: message,
		Hint:    hint,
		Err:     ErrInvalid,
	}
}

// URLOptions configures validation of https:// and ssh:// repository URLs.
type URLOptions struct {
	AllowQueryOrFragment bool
	DisallowSkillsSh     bool
	SkillsShHint         string
}

// SCPOptions configures validation of git@host:path SCP-style SSH remotes.
type SCPOptions struct {
	SkillsShMessage string
	SkillsShHint    string
}

// HasExplicitScheme reports whether raw contains a URL scheme separator ("://")
// or git remote-helper separator ("::").
func HasExplicitScheme(raw string) bool {
	return strings.Contains(raw, "://") || strings.Contains(raw, "::")
}

// ContainsControlOrSpace reports whether s contains any Unicode whitespace or
// control rune.
func ContainsControlOrSpace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}

	return false
}

// HasParentTraversal reports whether p contains any ".." path segment after
// normalizing backslashes to forward slashes.
func HasParentTraversal(p string) bool {
	cleaned := strings.ReplaceAll(p, `\`, "/")
	for seg := range strings.SplitSeq(cleaned, "/") {
		if seg == ".." {
			return true
		}
	}

	return false
}

// HasEncodedPathDelimiter reports whether escapedPath contains percent-encoded
// path, query, fragment, or NUL delimiters (%2f, %5c, %3f, %23, %00) that could
// smuggle segments or delimiters after decoding.
func HasEncodedPathDelimiter(escapedPath string) bool {
	lower := strings.ToLower(escapedPath)
	for _, seq := range []string{"%2f", "%5c", "%3f", "%23", "%00"} {
		if strings.Contains(lower, seq) {
			return true
		}
	}

	return false
}

// TrimGitSuffixFold trims a single trailing ".git" suffix case-insensitively.
func TrimGitSuffixFold(p string) string {
	if len(p) >= len(gitSuffix) && strings.EqualFold(p[len(p)-len(gitSuffix):], gitSuffix) {
		return p[:len(p)-len(gitSuffix)]
	}

	return p
}

// ValidateRef rejects Git ref values that start with '-', contain whitespace or
// control characters, or contain Git revision-spec metacharacters.
func ValidateRef(ref string) error {
	if ref == "" {
		return nil
	}

	invalidRef := strings.HasPrefix(ref, "-") ||
		ContainsControlOrSpace(ref) ||
		strings.Contains(ref, "..") ||
		strings.Contains(ref, "@{") ||
		strings.ContainsAny(ref, `~^:\?*[]`)

	if invalidRef {
		return newError(fmt.Sprintf("invalid ref %q", ref), "")
	}

	return nil
}

// SplitShorthandRef splits an optional "@ref" suffix from raw at the first "@"
// so refs containing "@" (for example "feat/a@b") remain intact, validates the
// ref, and rejects empty refs after "@".
func SplitShorthandRef(raw string) (string, string, bool, error) {
	body, ref, hasAt := strings.Cut(raw, "@")
	if hasAt {
		if ref == "" {
			return "", "", true, newError(fmt.Sprintf("empty ref after '@' in %q", raw), "")
		}

		if err := ValidateRef(ref); err != nil {
			return "", "", true, err
		}
	}

	return body, ref, hasAt, nil
}

// ValidateGitHubSegment validates a GitHub owner or repository name segment.
func ValidateGitHubSegment(label, seg string) error {
	if err := naming.ValidateSkillsShSegment(seg); err != nil {
		return &Error{
			Message: fmt.Sprintf("invalid %s %q: %v", label, seg, err),
			Err:     fmt.Errorf("%w: %w", ErrInvalid, err),
		}
	}

	return nil
}

// ValidateSubpath normalizes and validates a repository subpath using target
// path safety rules.
func ValidateSubpath(subpath string) (string, error) {
	norm, err := naming.NormalizeTargetPath(subpath)
	if err != nil {
		return "", &Error{
			Message: fmt.Sprintf("invalid subpath %q: %v", subpath, err),
			Err:     fmt.Errorf("%w: %w", ErrInvalid, err),
		}
	}

	return norm, nil
}

// ValidateRemoteURL validates an https:// or ssh:// URL against whitespace or
// control characters, embedded credentials, invalid hostnames/ports, disallowed
// query/fragment components, optional skills.sh host rejection, encoded path
// delimiters, and parent traversal.
func ValidateRemoteURL(raw string, opts URLOptions) error {
	if ContainsControlOrSpace(raw) {
		return newError(fmt.Sprintf("URL %q contains whitespace or control characters", raw), "")
	}

	u, err := url.Parse(raw)
	if err != nil {
		return &Error{
			Message: fmt.Sprintf("invalid URL %q: %v", raw, err),
			Err:     fmt.Errorf("%w: %w", ErrInvalid, err),
		}
	}

	if err := validateURLUser(raw, u); err != nil {
		return err
	}

	if err := validateURLHostAndPort(raw, u); err != nil {
		return err
	}

	hasQueryOrFrag := u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "?#")
	if !opts.AllowQueryOrFragment && hasQueryOrFrag {
		return newError(fmt.Sprintf("URL %q must not include query or fragment", raw), "")
	}

	if opts.DisallowSkillsSh && naming.IsSkillsShHost(u.Hostname()) {
		return newError(fmt.Sprintf("skills.sh URL is not allowed in ars.json: %q", raw), opts.SkillsShHint)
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
		return newError(fmt.Sprintf("embedded credentials are not allowed in %q", raw), "")
	}

	if _, hasPass := u.User.Password(); hasPass {
		return newError(fmt.Sprintf("embedded password is not allowed in %q", raw), "")
	}

	user := u.User.Username()
	invalidUser := user == "" || strings.HasPrefix(user, "-") || ContainsControlOrSpace(user)

	if invalidUser {
		return newError(fmt.Sprintf("invalid username in %q", raw), "")
	}

	return nil
}

// validateURLHostAndPort rejects empty, leading-hyphen, or whitespace/control
// hostnames, dangling port colons, and ports outside [1, 65535].
func validateURLHostAndPort(raw string, u *url.URL) error {
	host := u.Hostname()
	invalidHost := host == "" || strings.HasPrefix(host, "-") || ContainsControlOrSpace(host)

	if invalidHost {
		return newError(fmt.Sprintf("invalid hostname in %q", raw), "")
	}

	// Check trailing ':' explicitly because url.URL.Port() returns "" for
	// "host:/path", which would otherwise hide an empty port specification.
	if strings.HasSuffix(u.Host, ":") {
		return newError(fmt.Sprintf("empty port in %q", raw), "")
	}

	if port := u.Port(); port != "" {
		p, err := strconv.Atoi(port)
		invalidPort := err != nil || p < 1 || p > 65535

		if invalidPort {
			return newError(fmt.Sprintf("invalid port %q in %q", port, raw), "")
		}
	}

	return nil
}

// validateURLPath rejects encoded path/query/fragment delimiters, control
// characters, ".." traversal, and empty paths.
func validateURLPath(raw string, u *url.URL) error {
	if HasEncodedPathDelimiter(u.EscapedPath()) {
		return newError(fmt.Sprintf("URL path contains disallowed percent-encoded delimiter in %q", raw), "")
	}

	if ContainsControlOrSpace(u.Path) {
		return newError(fmt.Sprintf("URL path contains whitespace or control characters in %q", raw), "")
	}

	if HasParentTraversal(u.Path) {
		return newError(fmt.Sprintf("URL path must not contain '..' in %q", raw), "")
	}

	if strings.Trim(u.Path, "/.") == "" {
		return newError(fmt.Sprintf("missing repository path in %q", raw), "")
	}

	return nil
}

// ValidateSCPURL validates git@host:path SCP-style SSH URLs against git
// remote-helper transports ("::"), whitespace/control characters, bracketed
// IPv6 hosts (which require ssh://), SSH option injection, skills.sh host
// misuse, traversal, query/fragment suffixes, and nested transport schemes.
func ValidateSCPURL(raw string, opts SCPOptions) error {
	if strings.Contains(raw, "::") {
		return newError(fmt.Sprintf("disallowed git remote-helper transport in %q", raw), "")
	}

	if ContainsControlOrSpace(raw) {
		return newError(fmt.Sprintf("SCP URL %q contains whitespace or control characters", raw), "")
	}

	rest := strings.TrimPrefix(raw, scpPrefix)
	if strings.HasPrefix(rest, "[") {
		return newError(fmt.Sprintf("bracketed host requires ssh:// scheme in %q", raw), "")
	}

	host, repoPath, ok := strings.Cut(rest, ":")
	invalidHost := !ok || host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, `/\@[]`)

	if invalidHost {
		return newError(fmt.Sprintf("invalid git@host:path source %q", raw), "")
	}

	if naming.IsSkillsShHost(host) {
		msg := opts.SkillsShMessage
		if msg == "" {
			msg = fmt.Sprintf("skills.sh URL must use https:// scheme: %q", raw)
		}

		return newError(msg, opts.SkillsShHint)
	}

	if IsInvalidSCPRepoPath(repoPath) {
		return newError(fmt.Sprintf("invalid repository path in %q", raw), "")
	}

	return nil
}

// IsInvalidSCPRepoPath reports whether an SCP repository path is empty,
// option-like, contains query/fragment delimiters, uses a nested scheme/ext::,
// or contains parent traversal.
func IsInvalidSCPRepoPath(repoPath string) bool {
	badPrefixOrDelim := repoPath == "" ||
		strings.HasPrefix(repoPath, "-") ||
		strings.ContainsAny(repoPath, "?#")
	if badPrefixOrDelim {
		return true
	}

	lower := strings.ToLower(repoPath)
	if strings.HasPrefix(lower, "ext::") || strings.Contains(repoPath, "://") || strings.Contains(repoPath, "::") {
		return true
	}

	return HasParentTraversal(repoPath) || strings.Trim(repoPath, "/.") == ""
}
