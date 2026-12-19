package skillssh

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/schema"
)

const testQueryReact = "react"

func TestValidateBaseURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		raw          string
		wantURL      string
		wantLoopback bool
		wantErr      bool
	}{
		{
			name:    "empty defaults to skills.sh",
			raw:     "",
			wantURL: DefaultBaseURL,
		},
		{
			name:    "https strips trailing slashes",
			raw:     "https://skills.sh///",
			wantURL: "https://skills.sh",
		},
		{
			name:    "https with path prefix",
			raw:     "https://mirror.example.com/proxy/",
			wantURL: "https://mirror.example.com/proxy",
		},
		{
			name:         "loopback ipv4 http allowed",
			raw:          "http://127.0.0.1:8080/",
			wantURL:      "http://127.0.0.1:8080",
			wantLoopback: true,
		},
		{
			name:         "localhost http allowed",
			raw:          "http://localhost:9000",
			wantURL:      "http://localhost:9000",
			wantLoopback: true,
		},
		{
			name:         "loopback ipv6 http allowed",
			raw:          "http://[::1]:8443/",
			wantURL:      "http://[::1]:8443",
			wantLoopback: true,
		},
		{
			name:    "non-loopback http rejected",
			raw:     "http://skills.sh",
			wantErr: true,
		},
		{
			name:    "unsupported scheme rejected",
			raw:     "ftp://skills.sh",
			wantErr: true,
		},
		{
			name:    "embedded userinfo rejected",
			raw:     "https://alice@skills.sh",
			wantErr: true,
		},
		{
			name:    "query string rejected",
			raw:     "https://skills.sh?foo=bar",
			wantErr: true,
		},
		{
			name:    "empty query marker rejected",
			raw:     "https://skills.sh?",
			wantErr: true,
		},
		{
			name:    "fragment rejected",
			raw:     "https://skills.sh#frag",
			wantErr: true,
		},
		{
			name:    "missing host rejected",
			raw:     "https:///api",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gotURL, gotLoopback, err := ValidateBaseURL(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ValidateBaseURL(%q) succeeded (%q), want error", tt.raw, gotURL)
				}

				if _, ok := errors.AsType[*ConfigError](err); !ok {
					t.Fatalf("ValidateBaseURL(%q) error type = %T, want *ConfigError", tt.raw, err)
				}

				return
			}

			if err != nil {
				t.Fatalf("ValidateBaseURL(%q) unexpected error: %v", tt.raw, err)
			}

			if gotURL != tt.wantURL || gotLoopback != tt.wantLoopback {
				t.Errorf("ValidateBaseURL(%q) = (%q, %v), want (%q, %v)",
					tt.raw, gotURL, gotLoopback, tt.wantURL, tt.wantLoopback)
			}
		})
	}
}

func TestParseTimeout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{name: "empty defaults to 15s", raw: "", want: DefaultTimeout},
		{name: "seconds", raw: "5s", want: 5 * time.Second},
		{name: "milliseconds", raw: "250ms", want: 250 * time.Millisecond},
		{name: "zero rejected", raw: "0s", wantErr: true},
		{name: "negative rejected", raw: "-5s", wantErr: true},
		{name: "invalid syntax rejected", raw: "fast", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseTimeout(tt.raw)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseTimeout(%q) succeeded (%v), want error", tt.raw, got)
				}

				if _, ok := errors.AsType[*ConfigError](err); !ok {
					t.Fatalf("ParseTimeout(%q) error type = %T, want *ConfigError", tt.raw, err)
				}

				return
			}

			if err != nil {
				t.Fatalf("ParseTimeout(%q) unexpected error: %v", tt.raw, err)
			}

			if got != tt.want {
				t.Errorf("ParseTimeout(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestClient_Search_ValidAndInstalledMatching(t *testing.T) {
	t.Parallel()

	var gotPath, gotQuery, gotLimit, gotAuth, gotCookie string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query().Get("q")
		gotLimit = r.URL.Query().Get("limit")
		gotAuth = r.Header.Get("Authorization")
		gotCookie = r.Header.Get("Cookie")

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"skills": [
				{"id": "extra-ignored", "name": "react-best-practices", "source": "vercel-labs/agent-skills", "installs": 1200},
				{"name": "React_Hooks", "source": "Acme/Tools", "installs": 42},
				{"name": "renamed-upstream", "source": "org/repo", "installs": 7},
				{"name": "subpath-skill", "source": "SubOrg/SubRepo", "installs": 0},
				{"name": "local-only", "source": "someone/other", "installs": 99}
			]
		}`))
	}))
	t.Cleanup(srv.Close)

	lock := schema.NewLockFile()
	lock.Skills["react-best-practices"] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: "https://github.com/VERCEL-LABS/AGENT-SKILLS.git",
	}
	lock.Skills["react-hooks"] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: "git@github.com:acme/tools.git",
	}
	lock.Skills["my-custom-alias"] = schema.LockEntry{
		Kind:         schema.KindGit,
		Source:       "https://github.com/org/repo",
		OriginalName: "renamed-upstream",
	}
	lock.Skills["custom-sub"] = schema.LockEntry{
		Kind:    schema.KindGit,
		Source:  "https://github.com/suborg/subrepo.git",
		Subpath: "skills/subpath-skill",
	}
	lock.Skills["local-only"] = schema.LockEntry{
		Kind:   schema.KindLocal,
		Source: "https://github.com/someone/other.git",
	}

	client, err := NewClient(ClientOptions{BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	res, err := client.Search(t.Context(), SearchOptions{
		Query: testQueryReact,
		Limit: 10,
		Lock:  lock,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}

	if gotPath != "/api/search" || gotQuery != testQueryReact || gotLimit != "10" {
		t.Errorf("request = %s?q=%s&limit=%s, want /api/search?q=react&limit=10", gotPath, gotQuery, gotLimit)
	}

	if gotAuth != "" || gotCookie != "" {
		t.Errorf("unexpected auth/cookie headers: auth=%q cookie=%q", gotAuth, gotCookie)
	}

	if len(res.Results) != 5 {
		t.Fatalf("len(Results) = %d, want 5", len(res.Results))
	}

	wantInstalled := []bool{true, true, true, true, false}
	for i, want := range wantInstalled {
		if res.Results[i].Installed != want {
			t.Errorf("result[%d] (%s) Installed = %v, want %v", i, res.Results[i].Name, res.Results[i].Installed, want)
		}
	}

	if res.Results[0].URL != "https://skills.sh/vercel-labs/agent-skills/react-best-practices" {
		t.Errorf("result[0].URL = %q, want canonical skills.sh URL", res.Results[0].URL)
	}
}

func TestClient_Search_OwnerUninstalledAndTruncation(t *testing.T) {
	t.Parallel()

	var gotLimit string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLimit = r.URL.Query().Get("limit")

		var b strings.Builder
		b.WriteString(`{"skills":[`)

		for i := range 50 {
			if i > 0 {
				b.WriteByte(',')
			}

			switch i {
			case 0:
				b.WriteString(`{"name":"installed-one","source":"Vercel-Labs/skills","installs":100}`)
			case 1:
				b.WriteString(`{"name":"fresh-one","source":"vercel-labs/skills","installs":80}`)
			default:
				b.WriteString(`{"name":"other-skill","source":"other/repo","installs":10}`)
			}
		}

		b.WriteString(`]}`)
		_, _ = w.Write([]byte(b.String()))
	}))
	t.Cleanup(srv.Close)

	lock := schema.NewLockFile()
	lock.Skills["installed-one"] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: "https://github.com/vercel-labs/skills.git",
	}

	client, err := NewClient(ClientOptions{BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	res, err := client.Search(t.Context(), SearchOptions{
		Query:       "skills",
		Owner:       "VERCEL-LABS",
		Limit:       5,
		Uninstalled: true,
		Lock:        lock,
	})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}

	if gotLimit != "50" {
		t.Errorf("upstream limit = %q, want 50 when client filters are active", gotLimit)
	}

	if len(res.Results) != 1 || res.Results[0].Name != "fresh-one" {
		t.Fatalf("Results = %+v, want only fresh-one", res.Results)
	}

	if !res.TruncatedFromTop50 {
		t.Errorf("TruncatedFromTop50 = false, want true")
	}
}

func TestClient_Search_SkipsMaliciousEntries(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"skills": [
				{"name": "\u001b[31mpwned", "source": "good/repo", "installs": 10},
				{"name": "bad\nline", "source": "good/repo", "installs": 10},
				{"name": "-leading-dash", "source": "good/repo", "installs": 10},
				{"name": "a..b", "source": "good/repo", "installs": 10},
				{"name": "ok", "source": "../evil", "installs": 10},
				{"name": "ok", "source": "a/b/c", "installs": 10},
				{"name": "ok", "source": "onlyowner", "installs": 10},
				{"name": "neg", "source": "good/repo", "installs": -1},
				{"name": "missing-installs", "source": "good/repo"},
				{"name": "null-installs", "source": "good/repo", "installs": null},
				{"name": "float-installs", "source": "good/repo", "installs": 12.5},
				{"source": "good/repo", "installs": 5},
				"not-an-object",
				{"name": "safe.skill_1", "source": "good-org/good.repo", "installs": 3}
			]
		}`))
	}))
	t.Cleanup(srv.Close)

	client, err := NewClient(ClientOptions{BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	res, err := client.Search(t.Context(), SearchOptions{Query: "test", Limit: 10})
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}

	if len(res.Results) != 1 || res.Results[0].Name != "safe.skill_1" {
		t.Fatalf("Results = %+v, want only safe.skill_1", res.Results)
	}
}

func TestClient_Search_RejectsNonHTTPSRedirect(t *testing.T) {
	t.Parallel()

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/downgraded", http.StatusFound)
	}))
	t.Cleanup(tlsSrv.Close)

	client, err := NewClient(ClientOptions{
		BaseURL:    tlsSrv.URL,
		HTTPClient: tlsSrv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	_, err = client.Search(t.Context(), SearchOptions{Query: testQueryReact, Limit: 5})
	if err == nil {
		t.Fatal("Search succeeded across non-HTTPS redirect, want error")
	}

	if _, ok := errors.AsType[*SearchError](err); !ok {
		t.Fatalf("error type = %T, want *SearchError", err)
	}

	if !strings.Contains(err.Error(), "non-HTTPS") {
		t.Errorf("error = %q, want mention of non-HTTPS redirect", err.Error())
	}
}

func TestClient_Search_ErrorModes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		timeout string
		handler http.HandlerFunc
	}{
		{
			name: "non-200 status",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			},
		},
		{
			name: "malformed json",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"skills":[`))
			},
		},
		{
			name: "missing skills key",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"items":[]}`))
			},
		},
		{
			name: "non-array skills key",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"skills":"none"}`))
			},
		},
		{
			name: "exceeds 1 MiB response cap",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"skills":[],"pad":"` + strings.Repeat("a", MaxResponseBytes+10) + `"}`))
			},
		},
		{
			name:    "request timeout",
			timeout: "50ms",
			handler: func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}

				_, _ = w.Write([]byte(`{"skills":[]}`))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(tt.handler)
			t.Cleanup(srv.Close)

			client, err := NewClient(ClientOptions{
				BaseURL: srv.URL,
				Timeout: tt.timeout,
			})
			if err != nil {
				t.Fatalf("NewClient failed: %v", err)
			}

			_, err = client.Search(t.Context(), SearchOptions{Query: testQueryReact, Limit: 5})
			if err == nil {
				t.Fatal("Search succeeded, want *SearchError")
			}

			if _, ok := errors.AsType[*SearchError](err); !ok {
				t.Fatalf("error type = %T, want *SearchError", err)
			}
		})
	}
}

func TestClient_Search_RejectsUnsafeRedirects(t *testing.T) {
	t.Parallel()

	t.Run("redirect with embedded userinfo rejected", func(t *testing.T) {
		t.Parallel()

		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://alice@example.com/api/search", http.StatusFound)
		}))
		t.Cleanup(tlsSrv.Close)

		client, err := NewClient(ClientOptions{BaseURL: tlsSrv.URL, HTTPClient: tlsSrv.Client()})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}

		_, err = client.Search(t.Context(), SearchOptions{Query: testQueryReact, Limit: 5})
		if err == nil || !strings.Contains(err.Error(), "embedded credentials") {
			t.Fatalf("err = %v, want embedded credentials redirect error", err)
		}
	})

	t.Run("loopback base rejecting non-loopback http redirect", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://example.com/downgraded", http.StatusFound)
		}))
		t.Cleanup(srv.Close)

		client, err := NewClient(ClientOptions{BaseURL: srv.URL})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}

		_, err = client.Search(t.Context(), SearchOptions{Query: testQueryReact, Limit: 5})
		if err == nil || !strings.Contains(err.Error(), "non-HTTPS") {
			t.Fatalf("err = %v, want non-HTTPS redirect error", err)
		}
	})

	t.Run("too many redirects rejected", func(t *testing.T) {
		t.Parallel()

		var srv *httptest.Server

		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, srv.URL+"/api/search?loop=1", http.StatusFound)
		}))
		t.Cleanup(srv.Close)

		client, err := NewClient(ClientOptions{BaseURL: srv.URL})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}

		_, err = client.Search(t.Context(), SearchOptions{Query: testQueryReact, Limit: 5})
		if err == nil || !strings.Contains(err.Error(), "too many redirects") {
			t.Fatalf("err = %v, want too many redirects error", err)
		}
	})
}

func TestValidateBaseURL_AdditionalEdgeCases(t *testing.T) {
	t.Parallel()

	validCases := []struct {
		raw  string
		want string
	}{
		{"HTTP://LOCALHOST:8080/", "http://LOCALHOST:8080"},
		{"http://[::1]:8080/prefix/", "http://[::1]:8080/prefix"},
	}

	for _, tc := range validCases {
		got, allowHTTP, err := ValidateBaseURL(tc.raw)
		if err != nil {
			t.Errorf("ValidateBaseURL(%q) unexpected error: %v", tc.raw, err)

			continue
		}

		if got != tc.want || !allowHTTP {
			t.Errorf("ValidateBaseURL(%q) = (%q, %v), want (%q, true)", tc.raw, got, allowHTTP, tc.want)
		}
	}

	invalidCases := []string{
		"http://127.0.0.2:8080",
		" https://skills.sh ",
		"/api/search",
		"skills.sh",
	}

	for _, raw := range invalidCases {
		if _, _, err := ValidateBaseURL(raw); err == nil {
			t.Errorf("ValidateBaseURL(%q) = nil error, want *ConfigError", raw)
		}
	}
}

func TestClient_CheckRedirect_HTTPSDowngradeAndEmptyHost(t *testing.T) {
	t.Parallel()

	client, err := NewClient(ClientOptions{BaseURL: "https://127.0.0.1:8443"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	downgradeReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:8080/api/search", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	if err := client.checkRedirect(downgradeReq, nil); err == nil {
		t.Fatal("expected error when HTTPS base redirects to loopback HTTP")
	}

	emptyHostReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https:///empty-host", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}

	err = client.checkRedirect(emptyHostReq, nil)
	if err == nil || !strings.Contains(err.Error(), "missing host") {
		t.Fatalf("checkRedirect empty host err = %v, want missing host error", err)
	}
}

func TestClient_Search_StrictJSONv2EdgeCases(t *testing.T) {
	t.Parallel()

	badPayloads := []struct {
		name string
		body string
	}{
		{"duplicate top-level keys", `{"skills":[],"skills":[]}`},
		{"trailing garbage", `{"skills":[]} trailing`},
		{"skills null", `{"skills":null}`},
		{"skills object", `{"skills":{}}`},
		{"duplicate entry keys", `{"skills":[{"name":"a","name":"b","source":"o/r","installs":1}]}`},
	}

	for _, tc := range badPayloads {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)

			client, err := NewClient(ClientOptions{BaseURL: srv.URL})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}

			if _, err := client.Search(t.Context(), SearchOptions{Query: "test"}); err == nil {
				t.Fatalf("expected error for payload %s", tc.body)
			}
		})
	}
}

func TestClient_Search_SkipsBlankNameAndWhitespaceSource(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"skills":[
			{"name":"","source":"org/repo","installs":10},
			{"name":null,"source":"org/repo","installs":10},
			{"name":"float-skill","source":"org/repo","installs":12.0},
			{"name":"bool-skill","source":"org/repo","installs":true},
			{"name":"good","source":"org /repo","installs":10},
			{"name":"valid-skill","source":"org/repo","installs":5}
		]}`))
	}))
	t.Cleanup(srv.Close)

	client, err := NewClient(ClientOptions{BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	res, err := client.Search(t.Context(), SearchOptions{Query: "test"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	if len(res.Results) != 1 || res.Results[0].Name != "valid-skill" {
		t.Fatalf("Results = %+v, want only valid-skill", res.Results)
	}
}

func TestIsSkillInstalled_SubpathAndNonGitHubEdgeCases(t *testing.T) {
	t.Parallel()

	lock := &schema.LockFile{
		SchemaVersion: 1,
		Skills: map[string]schema.LockEntry{
			"trailing-slash-key": {
				Kind:    schema.KindGit,
				Source:  "https://github.com/org/repo.git",
				Subpath: "skills/sub-skill/",
			},
			"dot-subpath-key": {
				Kind:    schema.KindGit,
				Source:  "https://github.com/org/repo.git",
				Subpath: ".",
			},
			"single-segment-key": {
				Kind:    schema.KindGit,
				Source:  "https://github.com/org/repo.git",
				Subpath: "solo-skill",
			},
			"gitlab-skill": {
				Kind:   schema.KindGit,
				Source: "https://gitlab.com/org/repo.git",
			},
		},
	}

	if !isSkillInstalled(lock, "org", "repo", "sub-skill") {
		t.Error("expected trailing-slash subpath to match sub-skill")
	}

	if !isSkillInstalled(lock, "org", "repo", "solo-skill") {
		t.Error("expected single-segment subpath to match solo-skill")
	}

	if isSkillInstalled(lock, "org", "repo", "gitlab-skill") {
		t.Error("expected non-GitHub repo URL not to match GitHub org/repo")
	}

	if isSkillInstalled(lock, "org", "repo", "unmatched-skill") {
		t.Error("expected dot subpath not to match unrelated skill")
	}
}

func TestClient_Search_ExactMaxResponseBytesAndPathPrefix(t *testing.T) {
	t.Parallel()

	var gotPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		prefix := `{"skills":[{"name":"exact-skill","source":"org/repo","installs":1}]}`
		padLen := MaxResponseBytes - len(prefix)

		buf := make([]byte, MaxResponseBytes)
		copy(buf, prefix)

		for i := len(prefix); i < len(prefix)+padLen; i++ {
			buf[i] = ' '
		}

		_, _ = w.Write(buf)
	}))
	t.Cleanup(srv.Close)

	client, err := NewClient(ClientOptions{BaseURL: srv.URL + "/v1/prefix/"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	res, err := client.Search(t.Context(), SearchOptions{Query: "exact"})
	if err != nil {
		t.Fatalf("Search at exact MaxResponseBytes: %v", err)
	}

	if gotPath != "/v1/prefix/api/search" {
		t.Errorf("request path = %q, want /v1/prefix/api/search", gotPath)
	}

	if len(res.Results) != 1 || res.Results[0].Name != "exact-skill" {
		t.Errorf("Results = %+v, want [exact-skill]", res.Results)
	}
}
