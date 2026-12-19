// Package skillssh implements a hardened, read-only, zero-telemetry HTTP client
// for searching the public skills.sh skill directory.
package skillssh

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/gitx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	// DefaultBaseURL is the default skills.sh API base URL.
	DefaultBaseURL = "https://skills.sh"

	// DefaultTimeout is the default HTTP timeout for skills.sh requests.
	DefaultTimeout = 15 * time.Second

	// DefaultLimit is the default number of results returned by Search.
	DefaultLimit = 10

	// MinLimit is the minimum allowed search result limit.
	MinLimit = 1

	// MaxLimit is the maximum allowed search result limit.
	MaxLimit = 50

	// MaxResponseBytes caps upstream HTTP response bodies at 1 MiB.
	MaxResponseBytes = 1 << 20

	// EnvBaseURL overrides the skills.sh API base URL.
	EnvBaseURL = "ARS_SKILLS_SH_URL"

	// EnvHTTPTimeout overrides the skills.sh HTTP request timeout.
	EnvHTTPTimeout = "ARS_HTTP_TIMEOUT"

	// FallbackHint is the actionable hint surfaced when skills.sh search fails.
	FallbackHint = "You can still install directly via 'ars add owner/repo'"

	maxRedirects = 10
	baseURLHint  = "use an https:// base URL (or http:// on localhost, 127.0.0.1, or ::1)"
)

// ConfigError reports an invalid client configuration or search parameter.
type ConfigError struct {
	Message string
	Hint    string
}

// Error implements the error interface.
func (e *ConfigError) Error() string {
	return e.Message
}

// SearchError reports a runtime failure communicating with or decoding
// responses from the skills.sh directory API.
type SearchError struct {
	Message string
	Err     error
}

// Error implements the error interface.
func (e *SearchError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Err)
	}

	return e.Message
}

// Unwrap returns the underlying cause for errors.Is/As inspection.
func (e *SearchError) Unwrap() error {
	return e.Err
}

// ClientOptions configures a skills.sh HTTP Client.
type ClientOptions struct {
	// BaseURL overrides DefaultBaseURL when non-empty.
	BaseURL string

	// Timeout overrides DefaultTimeout when non-empty.
	Timeout string

	// HTTPClient optionally supplies a base HTTP client (for example, a TLS test
	// server client). Its transport is reused while timeout and redirect policy
	// are always enforced by Client.
	HTTPClient *http.Client
}

// Client performs hardened read-only searches against the skills.sh API.
type Client struct {
	baseURL           string
	allowLoopbackHTTP bool
	timeout           time.Duration
	httpClient        *http.Client
}

// SearchOptions configures a single skills.sh directory search.
type SearchOptions struct {
	Query       string
	Owner       string
	Limit       int
	Uninstalled bool
	Lock        *schema.LockFile
}

// SkillResult represents a single validated skill entry from skills.sh.
type SkillResult struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	Installs  int    `json:"installs"`
	URL       string `json:"url"`
	Installed bool   `json:"installed"`
}

// SearchResult holds the filtered, validated results of a directory search.
type SearchResult struct {
	Query              string
	Results            []SkillResult
	UpstreamCount      int
	TruncatedFromTop50 bool
}

// ValidateBaseURL validates a skills.sh base URL and returns its normalized
// form without trailing slashes, along with whether loopback HTTP is allowed.
func ValidateBaseURL(raw string) (string, bool, error) {
	if raw == "" {
		return DefaultBaseURL, false, nil
	}

	if strings.ContainsAny(raw, "?#") {
		return "", false, &ConfigError{
			Message: fmt.Sprintf("invalid %s %q: query and fragment components are not allowed", EnvBaseURL, raw),
			Hint:    baseURLHint,
		}
	}

	u, err := url.Parse(raw)
	if err != nil {
		return "", false, &ConfigError{
			Message: fmt.Sprintf("invalid %s %q: %v", EnvBaseURL, raw, err),
			Hint:    baseURLHint,
		}
	}

	if u.User != nil {
		return "", false, &ConfigError{
			Message: fmt.Sprintf("invalid %s %q: embedded credentials are not allowed", EnvBaseURL, raw),
			Hint:    "remove userinfo from the base URL",
		}
	}

	host := u.Hostname()
	if host == "" {
		return "", false, &ConfigError{
			Message: fmt.Sprintf("invalid %s %q: missing host", EnvBaseURL, raw),
			Hint:    baseURLHint,
		}
	}

	scheme := strings.ToLower(u.Scheme)
	allowLoopbackHTTP := false

	switch scheme {
	case "https":
		// Allowed for any non-empty hostname.
	case "http":
		if !isLoopbackHost(host) {
			return "", false, &ConfigError{
				Message: fmt.Sprintf("invalid %s %q: http is only allowed for loopback hosts (127.0.0.1, localhost, ::1)", EnvBaseURL, raw),
				Hint:    "use https:// for non-loopback hosts",
			}
		}

		allowLoopbackHTTP = true
	default:
		return "", false, &ConfigError{
			Message: fmt.Sprintf("invalid %s %q: unsupported scheme %q", EnvBaseURL, raw, u.Scheme),
			Hint:    baseURLHint,
		}
	}

	normalized := u.Clone()
	normalized.Scheme = scheme
	normalized.Path = strings.TrimRight(normalized.Path, "/")
	normalized.RawPath = ""

	return normalized.String(), allowLoopbackHTTP, nil
}

// ParseTimeout parses an HTTP timeout duration string, defaulting to
// DefaultTimeout when empty and rejecting non-positive durations.
func ParseTimeout(raw string) (time.Duration, error) {
	if raw == "" {
		return DefaultTimeout, nil
	}

	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, &ConfigError{
			Message: fmt.Sprintf("invalid %s %q: must be a positive Go duration (e.g. 15s)", EnvHTTPTimeout, raw),
			Hint:    "set ARS_HTTP_TIMEOUT to a positive duration such as 10s or 1m",
		}
	}

	return d, nil
}

// NewClient constructs a hardened skills.sh HTTP client.
func NewClient(opts ClientOptions) (*Client, error) {
	baseURL, allowLoopbackHTTP, err := ValidateBaseURL(opts.BaseURL)
	if err != nil {
		return nil, err
	}

	timeout, err := ParseTimeout(opts.Timeout)
	if err != nil {
		return nil, err
	}

	transport := buildTransport(opts.HTTPClient)

	client := &Client{
		baseURL:           baseURL,
		allowLoopbackHTTP: allowLoopbackHTTP,
		timeout:           timeout,
	}

	client.httpClient = &http.Client{
		Transport:     transport,
		Timeout:       timeout,
		CheckRedirect: client.checkRedirect,
	}

	return client, nil
}

// buildTransport extracts or clones a hardened HTTP transport enforcing TLS 1.2+.
func buildTransport(base *http.Client) http.RoundTripper {
	raw := http.DefaultTransport
	if base != nil && base.Transport != nil {
		raw = base.Transport
	}

	if dt, ok := raw.(*http.Transport); ok {
		cloned := dt.Clone()
		if cloned.TLSClientConfig == nil {
			cloned.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else if cloned.TLSClientConfig.MinVersion < tls.VersionTLS12 {
			cloned.TLSClientConfig.MinVersion = tls.VersionTLS12
		}

		return cloned
	}

	return raw
}

// checkRedirect enforces HTTPS-only redirects (allowing loopback HTTP only when
// the configured base URL itself uses loopback HTTP) and caps redirect depth.
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("stopped after too many redirects")
	}

	if req.URL.User != nil {
		return errors.New("redirect with embedded credentials is not allowed")
	}

	scheme := strings.ToLower(req.URL.Scheme)
	host := req.URL.Hostname()

	if scheme == "https" {
		if host == "" {
			return errors.New("redirect URL is missing host")
		}

		return nil
	}

	if scheme == "http" && c.allowLoopbackHTTP && isLoopbackHost(host) {
		return nil
	}

	return fmt.Errorf("redirect to non-HTTPS URL %q is not allowed", req.URL.Redacted())
}

// Search queries the skills.sh search endpoint, strictly validates every entry,
// applies optional owner/uninstalled filters, and truncates to the requested limit.
func (c *Client) Search(ctx context.Context, opts SearchOptions) (*SearchResult, error) {
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		return nil, &ConfigError{
			Message: "search query cannot be empty",
			Hint:    "usage: ars find <query>",
		}
	}

	limit := cmp.Or(opts.Limit, DefaultLimit)
	if limit < MinLimit || limit > MaxLimit {
		return nil, &ConfigError{
			Message: fmt.Sprintf("--limit must be between %d and %d (got %d)", MinLimit, MaxLimit, limit),
			Hint:    "pass an integer between 1 and 50",
		}
	}

	owner := strings.TrimSpace(opts.Owner)
	if opts.Owner != "" && owner == "" {
		return nil, &ConfigError{
			Message: "--owner cannot be empty",
			Hint:    "pass a non-empty GitHub owner name",
		}
	}

	opts.Owner = owner
	clientFiltered := owner != "" || opts.Uninstalled
	reqLimit := limit

	if clientFiltered {
		reqLimit = MaxLimit
	}

	body, err := c.fetchSearchJSON(ctx, query, reqLimit)
	if err != nil {
		return nil, err
	}

	rawItems, err := decodeSkillsArray(body)
	if err != nil {
		return nil, err
	}

	results := filterAndValidateResults(rawItems, opts, limit)
	truncated := clientFiltered && len(rawItems) >= MaxLimit && len(results) < limit

	return &SearchResult{
		Query:              query,
		Results:            results,
		UpstreamCount:      len(rawItems),
		TruncatedFromTop50: truncated,
	}, nil
}

// fetchSearchJSON performs the bounded, credential-free GET request.
func (c *Client) fetchSearchJSON(ctx context.Context, query string, reqLimit int) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	endpoint := c.baseURL + "/api/search?q=" + url.QueryEscape(query) + "&limit=" + strconv.Itoa(reqLimit)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return nil, &SearchError{Message: "build skills.sh request", Err: err}
	}

	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, &SearchError{Message: "request to skills.sh failed", Err: err}
	}

	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, &SearchError{
			Message: fmt.Sprintf("skills.sh returned HTTP %d", resp.StatusCode),
		}
	}

	limited := io.LimitReader(resp.Body, MaxResponseBytes+1)

	body, err := io.ReadAll(limited)
	if err != nil {
		return nil, &SearchError{Message: "read skills.sh response", Err: err}
	}

	if len(body) > MaxResponseBytes {
		return nil, &SearchError{
			Message: fmt.Sprintf("skills.sh response exceeded %d bytes limit", MaxResponseBytes),
		}
	}

	return body, nil
}

// decodeSkillsArray parses the top-level JSON object and extracts the raw
// elements of the required "skills" array.
func decodeSkillsArray(body []byte) ([]jsontext.Value, error) {
	var top map[string]jsontext.Value
	if err := jsonv2.Unmarshal(body, &top); err != nil {
		return nil, &SearchError{Message: "invalid JSON from skills.sh", Err: err}
	}

	rawSkills, ok := top["skills"]
	if !ok || rawSkills.Kind() != '[' {
		return nil, &SearchError{Message: "invalid skills.sh response: missing or non-array \"skills\" field"}
	}

	var items []jsontext.Value
	if err := jsonv2.Unmarshal(rawSkills, &items); err != nil {
		return nil, &SearchError{Message: "invalid skills.sh response: malformed \"skills\" array", Err: err}
	}

	return items, nil
}

// rawSkillEntry decodes a single upstream skill entry with pointer fields so
// missing required fields can be distinguished from zero values.
type rawSkillEntry struct {
	Name     *string `json:"name"`
	Source   *string `json:"source"`
	Installs *int    `json:"installs"`
}

// filterAndValidateResults validates each upstream entry against strict
// allowlists, applies optional owner and uninstalled filters, and truncates to
// limit.
func filterAndValidateResults(rawItems []jsontext.Value, opts SearchOptions, limit int) []SkillResult {
	results := make([]SkillResult, 0, min(len(rawItems), limit))

	for _, raw := range rawItems {
		owner, repo, name, installs, ok := parseValidatedEntry(raw)
		if !ok {
			continue
		}

		if opts.Owner != "" && !strings.EqualFold(owner, opts.Owner) {
			continue
		}

		installed := isSkillInstalled(opts.Lock, owner, repo, name)
		if opts.Uninstalled && installed {
			continue
		}

		source := owner + "/" + repo
		results = append(results, SkillResult{
			Name:      name,
			Source:    source,
			Installs:  installs,
			URL:       "https://skills.sh/" + source + "/" + name,
			Installed: installed,
		})

		if len(results) >= limit {
			break
		}
	}

	return results
}

// parseValidatedEntry decodes and strictly validates a single upstream entry.
// Entries failing any required-field or allowlist check are rejected.
func parseValidatedEntry(raw jsontext.Value) (string, string, string, int, bool) {
	if raw.Kind() != '{' {
		return "", "", "", 0, false
	}

	var entry rawSkillEntry
	if err := jsonv2.Unmarshal(raw, &entry); err != nil {
		return "", "", "", 0, false
	}

	if entry.Name == nil || entry.Source == nil || entry.Installs == nil {
		return "", "", "", 0, false
	}

	if *entry.Installs < 0 {
		return "", "", "", 0, false
	}

	owner, repo, hasSlash := strings.Cut(*entry.Source, "/")
	if !hasSlash || strings.Contains(repo, "/") {
		return "", "", "", 0, false
	}

	if naming.ValidateSkillsShSegment(owner) != nil ||
		naming.ValidateSkillsShSegment(repo) != nil ||
		naming.ValidateSkillsShSegment(*entry.Name) != nil {
		return "", "", "", 0, false
	}

	return owner, repo, *entry.Name, *entry.Installs, true
}

// isSkillInstalled reports whether lock contains a git-sourced skill matching
// the upstream GitHub repository (case-insensitively) and skill identifier.
func isSkillInstalled(lock *schema.LockFile, owner, repo, name string) bool {
	if lock == nil || len(lock.Skills) == 0 {
		return false
	}

	expectedRepo := "https://github.com/" + strings.ToLower(owner) + "/" + strings.ToLower(repo) + ".git"
	normName, normErr := naming.NormalizeSkillName(name)

	for storeKey, entry := range lock.Skills {
		if entry.Kind != schema.KindGit {
			continue
		}

		if !strings.EqualFold(gitx.CanonicalRepoURL(entry.Source), expectedRepo) {
			continue
		}

		if matchesSkillName(storeKey, name, normName, normErr) {
			return true
		}

		if entry.OriginalName != "" && matchesSkillName(entry.OriginalName, name, normName, normErr) {
			return true
		}

		if entry.Subpath != "" {
			base := path.Base(strings.ReplaceAll(entry.Subpath, "\\", "/"))
			if matchesSkillName(base, name, normName, normErr) {
				return true
			}
		}
	}

	return false
}

// matchesSkillName checks whether candidate equals name or its normalized form.
func matchesSkillName(candidate, name, normName string, normErr error) bool {
	if candidate == name {
		return true
	}

	return normErr == nil && candidate == normName
}

// isLoopbackHost reports whether host is a loopback address or localhost.
func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}
