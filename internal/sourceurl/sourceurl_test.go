package sourceurl

import (
	"errors"
	"strings"
	"testing"
)

func TestSplitShorthandRef(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		wantBody  string
		wantRef   string
		wantHasAt bool
		wantErr   bool
	}{
		{
			name:      "no ref",
			raw:       "acme/skills/sub",
			wantBody:  "acme/skills/sub",
			wantRef:   "",
			wantHasAt: false,
		},
		{
			name:      "simple ref",
			raw:       "acme/skills@v1.0.0",
			wantBody:  "acme/skills",
			wantRef:   "v1.0.0",
			wantHasAt: true,
		},
		{
			name:      "ref containing at splits on first at",
			raw:       "acme/skills/sub@feat/a@b",
			wantBody:  "acme/skills/sub",
			wantRef:   "feat/a@b",
			wantHasAt: true,
		},
		{
			name:    "empty ref after at",
			raw:     "acme/skills@",
			wantErr: true,
		},
		{
			name:    "invalid ref with flag prefix",
			raw:     "acme/skills@-main",
			wantErr: true,
		},
		{
			name:    "invalid ref with revspec metachar",
			raw:     "acme/skills@main..other",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body, ref, hasAt, err := SplitShorthandRef(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("SplitShorthandRef(%q) err = %v, want ErrInvalid", tc.raw, err)
				}

				return
			}

			if err != nil {
				t.Fatalf("SplitShorthandRef(%q) unexpected err: %v", tc.raw, err)
			}

			if body != tc.wantBody || ref != tc.wantRef || hasAt != tc.wantHasAt {
				t.Fatalf(
					"SplitShorthandRef(%q) = (%q, %q, %v), want (%q, %q, %v)",
					tc.raw,
					body,
					ref,
					hasAt,
					tc.wantBody,
					tc.wantRef,
					tc.wantHasAt,
				)
			}
		})
	}
}

func TestTrimGitSuffixFold(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{in: "my-repo.git", want: "my-repo"},
		{in: "alpha.GIT", want: "alpha"},
		{in: "beta.Git", want: "beta"},
		{in: ".git.git", want: ".git"},
		{in: "plain", want: "plain"},
		{in: "git", want: "git"},
	}

	for _, tc := range tests {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()

			if got := TrimGitSuffixFold(tc.in); got != tc.want {
				t.Fatalf("TrimGitSuffixFold(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestValidateSCPURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		raw         string
		opts        SCPOptions
		wantErr     bool
		wantContain string
	}{
		{
			name: "valid github scp",
			raw:  "git@github.com:acme/skills.git",
		},
		{
			name:        "double colon in host rejected early",
			raw:         "git@host::evil:acme/skills.git",
			wantErr:     true,
			wantContain: "remote-helper",
		},
		{
			name:        "double colon in path rejected early",
			raw:         "git@github.com:ext::sh -c id",
			wantErr:     true,
			wantContain: "remote-helper",
		},
		{
			name:        "bracketed ipv6 rejected",
			raw:         "git@[::1]:acme/skills.git",
			wantErr:     true,
			wantContain: "remote-helper",
		},
		{
			name:        "bracketed host rejected",
			raw:         "git@[fe80]:acme/skills.git",
			wantErr:     true,
			wantContain: "ssh://",
		},
		{
			name:    "flag-like host rejected",
			raw:     "git@-oProxyCommand=evil:acme/skills.git",
			wantErr: true,
		},
		{
			name: "skills.sh host rejected with custom message",
			raw:  "git@skills.sh:acme/skills.git",
			opts: SCPOptions{
				SkillsShMessage: "skills.sh host is not allowed in ars.json",
				SkillsShHint:    "use https://skills.sh/<owner>/<repo>",
			},
			wantErr:     true,
			wantContain: "skills.sh host is not allowed",
		},
		{
			name:    "parent traversal in path rejected",
			raw:     "git@github.com:acme/../evil.git",
			wantErr: true,
		},
		{
			name:    "query string in path rejected",
			raw:     "git@github.com:acme/skills.git?foo=1",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateSCPURL(tc.raw, tc.opts)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("ValidateSCPURL(%q) err = %v, want ErrInvalid", tc.raw, err)
				}

				if tc.wantContain != "" && !strings.Contains(err.Error(), tc.wantContain) {
					t.Fatalf("ValidateSCPURL(%q) err = %q, want substring %q", tc.raw, err.Error(), tc.wantContain)
				}

				return
			}

			if err != nil {
				t.Fatalf("ValidateSCPURL(%q) unexpected err: %v", tc.raw, err)
			}
		})
	}
}

func TestValidateRemoteURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		opts    URLOptions
		wantErr bool
	}{
		{
			name: "valid https",
			raw:  "https://github.com/acme/skills.git",
		},
		{
			name: "valid ssh with user and port",
			raw:  "ssh://git@gitlab.example.com:2222/acme/skills.git",
		},
		{
			name:    "https with credentials rejected",
			raw:     "https://user:" + "pass@github.com/acme/skills.git",
			wantErr: true,
		},
		{
			name:    "ssh with password rejected",
			raw:     "ssh://git:" + "secret@github.com/acme/skills.git",
			wantErr: true,
		},
		{
			name:    "dangling port colon rejected",
			raw:     "https://github.com:/acme/skills.git",
			wantErr: true,
		},
		{
			name:    "out of range port rejected",
			raw:     "https://github.com:70000/acme/skills.git",
			wantErr: true,
		},
		{
			name:    "query rejected by default",
			raw:     "https://github.com/acme/skills.git?ref=main",
			wantErr: true,
		},
		{
			name: "query allowed when enabled",
			raw:  "https://github.com/acme/skills.git?ref=main",
			opts: URLOptions{AllowQueryOrFragment: true},
		},
		{
			name:    "skills.sh rejected when disallowed",
			raw:     "https://skills.sh/acme/skills",
			opts:    URLOptions{DisallowSkillsSh: true},
			wantErr: true,
		},
		{
			name:    "encoded slash rejected",
			raw:     "https://github.com/acme%2fskills.git",
			wantErr: true,
		},
		{
			name:    "parent traversal rejected",
			raw:     "https://github.com/acme/../evil.git",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateRemoteURL(tc.raw, tc.opts)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("ValidateRemoteURL(%q) err = %v, want ErrInvalid", tc.raw, err)
				}

				return
			}

			if err != nil {
				t.Fatalf("ValidateRemoteURL(%q) unexpected err: %v", tc.raw, err)
			}
		})
	}
}
