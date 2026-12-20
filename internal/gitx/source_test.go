package gitx_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/gitx"
)

const (
	testMainBranch    = "main"
	testAcmeSkillsURL = "https://github.com/acme/skills.git"
	testSkillsSubpath = "skills/pr-review"
	testAcmeRepo      = "acme/repo"
	testTagV100       = "v1.0.0"
)

func TestSourceError_Fallbacks(t *testing.T) {
	t.Parallel()

	empty := &gitx.SourceError{}
	if empty.Error() != gitx.ErrInvalidSource.Error() {
		t.Errorf("empty SourceError.Error() = %q, want %q", empty.Error(), gitx.ErrInvalidSource.Error())
	}

	if !errors.Is(empty, gitx.ErrInvalidSource) {
		t.Errorf("empty SourceError should unwrap to ErrInvalidSource")
	}

	wrapped := &gitx.SourceError{Err: gitx.ErrInvalidTimeout}
	if wrapped.Error() != gitx.ErrInvalidTimeout.Error() || !errors.Is(wrapped, gitx.ErrInvalidTimeout) {
		t.Errorf("wrapped SourceError = (%q, unwrap=%v)", wrapped.Error(), wrapped.Unwrap())
	}
}

func TestParseSource_LocalPaths(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()

	tests := []struct {
		name     string
		raw      string
		wantPath string
	}{
		{
			name:     "dot slash relative",
			raw:      "./skills/my-skill",
			wantPath: filepath.Join(cwd, "skills", "my-skill"),
		},
		{
			name:     "parent relative",
			raw:      "../other-skill",
			wantPath: filepath.Clean(filepath.Join(cwd, "..", "other-skill")),
		},
		{
			name:     "absolute path",
			raw:      filepath.Join(cwd, "abs-skill"),
			wantPath: filepath.Join(cwd, "abs-skill"),
		},
		{
			name:     "local path with spaces",
			raw:      "./my skills/foo",
			wantPath: filepath.Join(cwd, "my skills", "foo"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := gitx.ParseSource(
				tt.raw,
				"",
				"",
				cwd,
			)
			if err != nil {
				t.Fatalf("ParseSource(%q) unexpected error: %v", tt.raw, err)
			}

			if got.Kind != gitx.SourceKindLocal {
				t.Errorf("Kind = %q, want %q", got.Kind, gitx.SourceKindLocal)
			}

			if got.LocalPath != tt.wantPath {
				t.Errorf("LocalPath = %q, want %q", got.LocalPath, tt.wantPath)
			}
		})
	}
}

func TestParseSource_LocalTildeExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	got, err := gitx.ParseSource(
		"~/skills/demo",
		"",
		"",
		t.TempDir(),
	)
	if err != nil {
		t.Fatalf("ParseSource tilde error: %v", err)
	}

	want := filepath.Join(home, "skills", "demo")
	if got.LocalPath != want {
		t.Errorf("LocalPath = %q, want %q", got.LocalPath, want)
	}
}

func TestParseSource_LocalRejectsRefAndSubpath(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()

	for _, tc := range []struct {
		name    string
		ref     string
		subpath string
	}{
		{name: "with ref", ref: testMainBranch},
		{name: "with subpath", subpath: "sub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := gitx.ParseSource(
				"./local-skill",
				tc.ref,
				tc.subpath,
				cwd,
			)
			if !errors.Is(err, gitx.ErrInvalidSource) {
				t.Fatalf("expected ErrInvalidSource, got %v", err)
			}
		})
	}
}

func TestParseSource_SchemelessHostGuard(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	localHostDir := filepath.Join(
		cwd,
		"github.com",
		"acme",
		"local-dir",
	)

	if err := os.MkdirAll(localHostDir, 0o750); err != nil {
		t.Fatalf("mkdir local dir: %v", err)
	}

	tests := []struct {
		name         string
		raw          string
		wantHintSubs []string
	}{
		{
			name:         "skills.sh bare",
			raw:          "skills.sh/acme/repo/my-skill",
			wantHintSubs: []string{"https://skills.sh/acme/repo/my-skill"},
		},
		{
			name:         "www.skills.sh uppercase",
			raw:          "WWW.SKILLS.SH/acme/repo",
			wantHintSubs: []string{"https://WWW.SKILLS.SH/acme/repo"},
		},
		{
			name:         "github.com with @ref",
			raw:          "github.com/acme/repo@v1.2.0",
			wantHintSubs: []string{"https://github.com/acme/repo --ref v1.2.0"},
		},
		{
			name:         "github.com with slash @ref",
			raw:          "github.com/acme/repo@feat/v1",
			wantHintSubs: []string{"https://github.com/acme/repo --ref feat/v1"},
		},
		{
			name:         "www.github.com",
			raw:          "www.github.com/acme/repo",
			wantHintSubs: []string{"https://www.github.com/acme/repo"},
		},
		{
			name:         "gitlab.com",
			raw:          "gitlab.com/acme/repo",
			wantHintSubs: []string{"https://gitlab.com/acme/repo"},
		},
		{
			name:         "www.gitlab.com",
			raw:          "www.gitlab.com/acme/repo",
			wantHintSubs: []string{"https://www.gitlab.com/acme/repo"},
		},
		{
			name:         "matching local directory noted",
			raw:          "github.com/acme/local-dir",
			wantHintSubs: []string{"https://github.com/acme/local-dir", "./github.com/acme/local-dir"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := gitx.ParseSource(
				tt.raw,
				"",
				"",
				cwd,
			)
			if !errors.Is(err, gitx.ErrInvalidSource) {
				t.Fatalf("ParseSource(%q) err = %v, want ErrInvalidSource", tt.raw, err)
			}

			srcErr, ok := errors.AsType[*gitx.SourceError](err)
			if !ok {
				t.Fatalf("expected *gitx.SourceError, got %T", err)
			}

			for _, sub := range tt.wantHintSubs {
				if !strings.Contains(srcErr.Hint, sub) {
					t.Errorf("Hint = %q, want substring %q", srcErr.Hint, sub)
				}
			}
		})
	}
}

func TestParseSource_SkillsShValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		raw         string
		flagRef     string
		flagSubpath string
		wantRepo    string
		wantRef     string
		wantSub     string
		wantSkill   string
		wantPinned  bool
	}{
		{
			name:     "2-segment basic",
			raw:      "https://skills.sh/acme/skills",
			wantRepo: testAcmeSkillsURL,
		},
		{
			name:        "2-segment www uppercase query fragment trailing slash .GIT",
			raw:         "https://WWW.SKILLS.SH/acme/skills.GIT/?tab=readme#top",
			flagRef:     testTagV100,
			flagSubpath: "nested/dir",
			wantRepo:    testAcmeSkillsURL,
			wantRef:     testTagV100,
			wantSub:     "nested/dir",
			wantPinned:  true,
		},
		{
			name:      "3-segment skill selector",
			raw:       "https://skills.sh/acme/skills/pr-review",
			wantRepo:  testAcmeSkillsURL,
			wantSkill: "pr-review",
		},
		{
			name:      "3-segment trailing-dot DNS skills.sh",
			raw:       "https://skills.sh./acme/skills/code-review",
			wantRepo:  testAcmeSkillsURL,
			wantSkill: "code-review",
		},
		{
			name:      "3-segment trailing-dot DNS www.skills.sh",
			raw:       "https://www.skills.sh./acme/skills/sql-tuning",
			wantRepo:  testAcmeSkillsURL,
			wantSkill: "sql-tuning",
		},
		{
			name:       "3-segment with ref and trailing .git on repo",
			raw:        "https://skills.sh/acme/skills.git/pr-review/?ref=ignored#frag",
			flagRef:    testMainBranch,
			wantRepo:   testAcmeSkillsURL,
			wantRef:    testMainBranch,
			wantSkill:  "pr-review",
			wantPinned: true,
		},
		{
			name:     "default port 443 allowed",
			raw:      "https://skills.sh:443/acme/skills",
			wantRepo: testAcmeSkillsURL,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := gitx.ParseSource(
				tt.raw,
				tt.flagRef,
				tt.flagSubpath,
				"",
			)
			if err != nil {
				t.Fatalf("ParseSource(%q) unexpected error: %v", tt.raw, err)
			}

			if got.Kind != gitx.SourceKindGit {
				t.Errorf("Kind = %q, want git", got.Kind)
			}

			if got.RepoURL != tt.wantRepo {
				t.Errorf("RepoURL = %q, want %q", got.RepoURL, tt.wantRepo)
			}

			if got.Ref != tt.wantRef {
				t.Errorf("Ref = %q, want %q", got.Ref, tt.wantRef)
			}

			if got.Subpath != tt.wantSub {
				t.Errorf("Subpath = %q, want %q", got.Subpath, tt.wantSub)
			}

			if got.SkillSelector != tt.wantSkill {
				t.Errorf("SkillSelector = %q, want %q", got.SkillSelector, tt.wantSkill)
			}

			if got.Pinned != tt.wantPinned {
				t.Errorf("Pinned = %v, want %v", got.Pinned, tt.wantPinned)
			}

			if len(got.Notes) == 0 {
				t.Errorf("expected normalization note for skills.sh URL")
			}
		})
	}
}

func TestParseSource_SkillsShInvalid(t *testing.T) {
	t.Parallel()

	userinfoURL := "https://alice:" + "token@skills.sh/acme/repo"

	tests := []struct {
		name        string
		raw         string
		flagSubpath string
	}{
		{name: "http scheme", raw: "http://skills.sh/acme/repo"},
		{name: "http scheme with port", raw: "http://skills.sh:8080/acme/repo"},
		{name: "ssh scheme", raw: "ssh://skills.sh/acme/repo"},
		{name: "scp scheme", raw: "git@skills.sh:acme/repo.git"},
		{name: "userinfo", raw: userinfoURL},
		{name: "non-default port", raw: "https://skills.sh:8443/acme/repo"},
		{name: "empty port", raw: "https://skills.sh:/acme/repo"},
		{name: "1 segment", raw: "https://skills.sh/acme"},
		{name: "4 segments", raw: "https://skills.sh/acme/repo/skill/extra"},
		{name: "percent-encoded slash 1-seg", raw: "https://skills.sh/acme%2Frepo"},
		{name: "percent-encoded slash 2-seg", raw: "https://skills.sh/acme/repo%2Fskill"},
		{name: "percent-encoded chars", raw: "https://skills.sh/acme/%72%65%70%6f"},
		{name: "dotdot in segment", raw: "https://skills.sh/acme/..repo"},
		{name: "leading hyphen segment", raw: "https://skills.sh/-acme/repo"},
		{name: "double .git repo", raw: "https://skills.sh/acme/.git.git"},
		{name: "double uppercase .GIT repo", raw: "https://skills.sh/acme/.git.GIT"},
		{name: "3-segment with --subpath", raw: "https://skills.sh/acme/repo/my-skill", flagSubpath: "sub"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := gitx.ParseSource(
				tt.raw,
				"",
				tt.flagSubpath,
				"",
			)
			if !errors.Is(err, gitx.ErrInvalidSource) {
				t.Fatalf("ParseSource(%q) err = %v, want ErrInvalidSource", tt.raw, err)
			}

			if tt.name == "http scheme with port" {
				srcErr, ok := errors.AsType[*gitx.SourceError](err)
				if !ok || strings.Contains(srcErr.Hint, ":8080") {
					t.Errorf("hint should strip non-default port, got %q", srcErr.Hint)
				}
			}
		})
	}
}

func TestParseSource_WebURLs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		raw         string
		flagRef     string
		flagSubpath string
		wantRepo    string
		wantRef     string
		wantSub     string
		wantCheck   bool
		wantNotes   int
	}{
		{
			name:      "github tree with subpath",
			raw:       "https://github.com/acme/skills/tree/main/skills/pr-review?tab=1#top",
			wantRepo:  testAcmeSkillsURL,
			wantRef:   testMainBranch,
			wantSub:   testSkillsSubpath,
			wantCheck: true,
		},
		{
			name:        "github tree ref only with --subpath",
			raw:         "https://github.com/acme/skills/tree/v1.0",
			flagSubpath: testSkillsSubpath,
			wantRepo:    testAcmeSkillsURL,
			wantRef:     "v1.0",
			wantSub:     testSkillsSubpath,
			wantCheck:   true,
		},
		{
			name:      "github blob SKILL.md",
			raw:       "https://github.com/acme/skills/blob/main/skills/pr-review/SKILL.md",
			wantRepo:  testAcmeSkillsURL,
			wantRef:   testMainBranch,
			wantSub:   testSkillsSubpath,
			wantCheck: true,
			wantNotes: 1,
		},
		{
			name:      "github blob root SKILL.md",
			raw:       "https://github.com/acme/skills/blob/main/SKILL.md",
			wantRepo:  testAcmeSkillsURL,
			wantRef:   testMainBranch,
			wantSub:   "",
			wantCheck: true,
			wantNotes: 1,
		},
		{
			name:      "github blob with tree directory in subpath",
			raw:       "https://github.com/acme/skills/blob/main/foo/tree/bar/SKILL.md",
			wantRepo:  testAcmeSkillsURL,
			wantRef:   testMainBranch,
			wantSub:   "foo/tree/bar",
			wantCheck: true,
			wantNotes: 1,
		},
		{
			name:      "gitlab tree with subgroup",
			raw:       "https://gitlab.com/org/sub/skills/-/tree/v2.0/foo",
			wantRepo:  "https://gitlab.com/org/sub/skills.git",
			wantRef:   "v2.0",
			wantSub:   "foo",
			wantCheck: true,
		},
		{
			name:      "gitlab blob SKILL.md",
			raw:       "https://gitlab.com/org/skills/-/blob/main/bar/SKILL.md#L10",
			wantRepo:  "https://gitlab.com/org/skills.git",
			wantRef:   testMainBranch,
			wantSub:   "bar",
			wantCheck: true,
			wantNotes: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := gitx.ParseSource(
				tt.raw,
				tt.flagRef,
				tt.flagSubpath,
				"",
			)
			if err != nil {
				t.Fatalf("ParseSource(%q) unexpected error: %v", tt.raw, err)
			}

			if got.RepoURL != tt.wantRepo {
				t.Errorf("RepoURL = %q, want %q", got.RepoURL, tt.wantRepo)
			}

			if got.Ref != tt.wantRef {
				t.Errorf("Ref = %q, want %q", got.Ref, tt.wantRef)
			}

			if got.Subpath != tt.wantSub {
				t.Errorf("Subpath = %q, want %q", got.Subpath, tt.wantSub)
			}

			if got.NeedsDefaultBranchCheck != tt.wantCheck {
				t.Errorf("NeedsDefaultBranchCheck = %v, want %v", got.NeedsDefaultBranchCheck, tt.wantCheck)
			}

			if len(got.Notes) != tt.wantNotes {
				t.Errorf(
					"len(Notes) = %d (%v), want %d",
					len(got.Notes),
					got.Notes,
					tt.wantNotes,
				)
			}
		})
	}
}

func TestParseSource_BareGitHubAndGitLabURLs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw      string
		wantRepo string
	}{
		{raw: "https://github.com/acme/skills", wantRepo: testAcmeSkillsURL},
		{raw: "https://www.github.com/acme/skills", wantRepo: testAcmeSkillsURL},
		{raw: "https://github.com/acme/skills?", wantRepo: testAcmeSkillsURL},
		{raw: "https://github.com/acme/skills#", wantRepo: testAcmeSkillsURL},
		{raw: "https://github.com/acme/tree", wantRepo: "https://github.com/acme/tree.git"},
		{raw: "https://github.com/acme/blob", wantRepo: "https://github.com/acme/blob.git"},
		{raw: "https://gitlab.com/org/skills", wantRepo: "https://gitlab.com/org/skills.git"},
	}

	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()

			got, err := gitx.ParseSource(
				tc.raw,
				"",
				"",
				"",
			)
			if err != nil {
				t.Fatalf("ParseSource(%q) unexpected error: %v", tc.raw, err)
			}

			if got.RepoURL != tc.wantRepo || got.NeedsDefaultBranchCheck {
				t.Errorf("got %+v, want repo=%q NeedsDefaultBranchCheck=false", got, tc.wantRepo)
			}
		})
	}
}

func TestParseSource_WebURLRejections(t *testing.T) {
	t.Parallel()

	t.Run("blob not ending in SKILL.md includes tree hint", func(t *testing.T) {
		t.Parallel()

		_, err := gitx.ParseSource(
			"https://github.com/acme/skills/blob/main/skills/foo/README.md",
			"",
			"",
			"",
		)
		if !errors.Is(err, gitx.ErrInvalidSource) {
			t.Fatalf("expected ErrInvalidSource, got %v", err)
		}

		srcErr, ok := errors.AsType[*gitx.SourceError](err)
		if !ok {
			t.Fatalf("expected *gitx.SourceError, got %T", err)
		}

		if !strings.Contains(srcErr.Hint, "https://github.com/acme/skills/tree/main/skills/foo") {
			t.Errorf("Hint = %q, want parent /tree/ URL", srcErr.Hint)
		}
	})

	t.Run("blob missing ref uses generic hint", func(t *testing.T) {
		t.Parallel()

		_, err := gitx.ParseSource(
			"https://github.com/acme/skills/blob/SKILL.md",
			"",
			"",
			"",
		)
		if !errors.Is(err, gitx.ErrInvalidSource) {
			t.Fatalf("expected ErrInvalidSource, got %v", err)
		}

		srcErr, ok := errors.AsType[*gitx.SourceError](err)
		if !ok || strings.Contains(srcErr.Hint, "/tree/SKILL.md") {
			t.Errorf("unexpected hint %q", srcErr.Hint)
		}
	})

	rejectCases := []struct {
		name    string
		raw     string
		ref     string
		subpath string
	}{
		{
			name: "blob with tree in subpath but not SKILL.md",
			raw:  "https://github.com/acme/skills/blob/main/foo/tree/README.md",
		},
		{
			name:    "root blob SKILL.md with --subpath",
			raw:     "https://github.com/acme/skills/blob/main/SKILL.md",
			subpath: "other/sub",
		},
		{
			name: "trailing /tree/ missing ref",
			raw:  "https://github.com/acme/skills/tree/",
		},
		{
			name: "trailing /blob/ missing ref",
			raw:  "https://github.com/acme/skills/blob/",
		},
		{
			name: "incomplete 1-segment github URL",
			raw:  "https://github.com/acme",
		},
		{
			name: "incomplete repo path before /tree/",
			raw:  "https://github.com/acme/tree/main",
		},
		{
			name: "gitlab /-/tree/ marker on github host",
			raw:  "https://github.com/acme/skills/-/tree/main/foo",
		},
		{
			name: "percent-encoded query smuggling in web URL",
			raw:  "https://github.com/acme/skills%3ffoo=bar/tree/main",
		},
		{
			name: "percent-encoded slash marker spoofing",
			raw:  "https://github.com/acme/repo%2ftree%2fmain",
		},
		{
			name: "conflicting --ref with web URL",
			raw:  "https://github.com/acme/skills/tree/main/foo",
			ref:  "v1.0",
		},
		{
			name:    "conflicting --subpath with web URL",
			raw:     "https://github.com/acme/skills/tree/main/foo",
			subpath: "bar",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := gitx.ParseSource(
				tc.raw,
				tc.ref,
				tc.subpath,
				"",
			)
			if !errors.Is(err, gitx.ErrInvalidSource) {
				t.Fatalf("ParseSource(%q) err = %v, want ErrInvalidSource", tc.raw, err)
			}
		})
	}
}

func TestParseSource_Shorthand(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, "acme", "local-repo"), 0o750); err != nil {
		t.Fatalf("mkdir local repo dir: %v", err)
	}

	t.Run("shorthand with subpath and @ref", func(t *testing.T) {
		t.Parallel()

		got, err := gitx.ParseSource(
			"acme/skills/dir/sub@v1.2.3",
			"",
			"",
			cwd,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		matched := got.RepoURL == testAcmeSkillsURL &&
			got.Subpath == "dir/sub" &&
			got.Ref == "v1.2.3" &&
			got.Pinned
		if !matched {
			t.Errorf("got %+v", got)
		}
	})

	t.Run("shorthand with uppercase .GIT suffix", func(t *testing.T) {
		t.Parallel()

		got, err := gitx.ParseSource(
			"acme/skills.GIT",
			"",
			"",
			cwd,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got.RepoURL != testAcmeSkillsURL {
			t.Errorf("RepoURL = %q, want %q", got.RepoURL, testAcmeSkillsURL)
		}
	})

	t.Run("shorthand matching local dir emits note", func(t *testing.T) {
		t.Parallel()

		got, err := gitx.ParseSource(
			"acme/local-repo",
			"",
			"",
			cwd,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got.Kind != gitx.SourceKindGit {
			t.Fatalf("Kind = %q, want git", got.Kind)
		}

		if len(got.Notes) != 1 || !strings.Contains(got.Notes[0], "./acme/local-repo") {
			t.Errorf("Notes = %v, want note mentioning ./acme/local-repo", got.Notes)
		}
	})
}

func TestParseSource_ShorthandConflicts(t *testing.T) {
	t.Parallel()

	cwd := t.TempDir()

	t.Run("conflicting inline @ref and --ref", func(t *testing.T) {
		t.Parallel()

		_, err := gitx.ParseSource(
			"acme/skills@v1.0",
			"v2.0",
			"",
			cwd,
		)
		if !errors.Is(err, gitx.ErrInvalidSource) {
			t.Fatalf("expected ErrInvalidSource, got %v", err)
		}
	})

	t.Run("conflicting inline subpath and --subpath", func(t *testing.T) {
		t.Parallel()

		_, err := gitx.ParseSource(
			"acme/skills/sub1",
			"",
			"sub2",
			cwd,
		)
		if !errors.Is(err, gitx.ErrInvalidSource) {
			t.Fatalf("expected ErrInvalidSource, got %v", err)
		}
	})
}

func TestParseSource_FullGitURLs(t *testing.T) {
	t.Parallel()

	urls := []string{
		"https://git.example.com/team/repo.git",
		"https://[::1]/team/repo.git",
		"ssh://git@git.example.com:2222/team/repo.git",
		"git@git.example.com:team/repo.git",
	}

	for _, raw := range urls {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()

			got, err := gitx.ParseSource(
				raw,
				"v2.0",
				"skills/a",
				"",
			)
			if err != nil {
				t.Fatalf("ParseSource(%q) unexpected error: %v", raw, err)
			}

			matched := got.RepoURL == raw &&
				got.Ref == "v2.0" &&
				got.Subpath == "skills/a" &&
				got.Pinned
			if !matched {
				t.Errorf("ParseSource(%q) = %+v", raw, got)
			}
		})
	}
}

func TestSecurityHardening_ParseSourceAndManifest(t *testing.T) {
	t.Parallel()

	badInputs := []struct {
		name    string
		source  string
		ref     string
		subpath string
	}{
		{name: "leading hyphen source upload-pack", source: "--upload-pack=touch /tmp/pwn"},
		{name: "leading hyphen ref", source: testAcmeRepo, ref: "--exec=id"},
		{name: "leading hyphen subpath", source: testAcmeRepo, subpath: "-rf"},
		{name: "scp ssh option injection", source: "git@-oProxyCommand=id:acme/repo.git"},
		{name: "scp query suffix", source: "git@github.com:acme/skills.git?foo=1"},
		{name: "scp fragment suffix", source: "git@github.com:acme/skills.git#frag"},
		{name: "scp remote-helper ::", source: "git@host::foo"},
		{name: "scp embedded ::", source: "git@github.com:acme/repo::bar"},
		{name: "scp fd:: transport", source: "git@github.com:fd::17/repo"},
		{name: "double-encoded slash in GitHub web URL", source: "https://github.com/acme/repo%252f/tree/main"},
		{name: "double-encoded traversal in GitHub web URL", source: "https://github.com/acme/%252e%252e/repo"},
		{name: "double-encoded percent in GitHub web URL", source: "https://github.com/acme/repo%25"},
		{name: "bare .git repo in GitHub web URL", source: "https://github.com/acme/.git"},
		{name: "bare .git repo in GitHub tree URL", source: "https://github.com/acme/.git/tree/main"},
		{name: "ssh URL leading hyphen host", source: "ssh://-oProxyCommand=id/acme/repo.git"},
		{name: "ssh URL leading hyphen user", source: "ssh://-evil@example.com/acme/repo.git"},
		{name: "ext transport", source: "ext::sh -c id"},
		{name: "ext transport without spaces", source: "ext::sh"},
		{name: "http transport", source: "http://github.com/acme/repo.git"},
		{name: "file transport", source: "file:///tmp/repo"},
		{name: "https embedded creds", source: "https://token@github.com/acme/repo.git"},
		{name: "percent-encoded traversal", source: "https://github.com/acme/%2e%2e/repo.git"},
		{name: "percent-encoded NUL", source: "https://git.example.com/acme/repo%00.git"},
		{name: "double uppercase .GIT shorthand", source: "acme/.git.GIT"},
		{name: "traversal in subpath", source: testAcmeRepo, subpath: "../escape"},
		{name: "traversal in ref", source: testAcmeRepo, ref: "main..HEAD"},
	}

	for _, tt := range badInputs {
		t.Run("ParseSource/"+tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := gitx.ParseSource(
				tt.source,
				tt.ref,
				tt.subpath,
				"",
			)
			if !errors.Is(err, gitx.ErrInvalidSource) {
				t.Fatalf(
					"ParseSource(%q, %q, %q) err = %v, want ErrInvalidSource",
					tt.source,
					tt.ref,
					tt.subpath,
					err,
				)
			}
		})
	}

	manifestBad := []string{
		"--upload-pack=id",
		"git@-oProxyCommand=id:acme/repo.git",
		"git@github.com:acme/skills.git?x=1",
		"git@host::foo",
		"git@github.com:acme/repo::bar",
		"git@github.com:fd::17/repo",
		"http://github.com/acme/repo.git",
		"file:///tmp/repo",
		"ext::sh -c id",
		"ext::sh",
		"https://skills.sh/acme/repo",
		"https://skills.sh/acme/repo?x=1",
		"ssh://skills.sh/acme/repo",
		"https://skills.sh:8443/acme/repo",
		"https://skills.sh/only-owner",
		"./local/skill",
		"/abs/local/skill",
		"~/home/skill",
		"github.com/acme/repo",
	}

	for _, spec := range manifestBad {
		t.Run("ValidateManifestSource/reject/"+spec, func(t *testing.T) {
			t.Parallel()

			if err := gitx.ValidateManifestSource(spec); !errors.Is(err, gitx.ErrInvalidSource) {
				t.Fatalf("ValidateManifestSource(%q) err = %v, want ErrInvalidSource", spec, err)
			}
		})
	}

	manifestGood := []string{
		testAcmeSkillsURL,
		"ssh://git@git.example.com/acme/skills.git",
		"git@github.com:acme/skills.git",
		"acme/skills",
		"acme/skills/sub@v1.0.0",
	}

	for _, spec := range manifestGood {
		t.Run("ValidateManifestSource/allow/"+spec, func(t *testing.T) {
			t.Parallel()

			if err := gitx.ValidateManifestSource(spec); err != nil {
				t.Fatalf("ValidateManifestSource(%q) unexpected error: %v", spec, err)
			}
		})
	}
}

func TestCanonicalRepoURL(t *testing.T) {
	t.Parallel()

	githubInputs := []string{
		"acme/skills",
		"Acme/Skills",
		"acme/skills.GIT",
		"https://github.com/acme/skills",
		testAcmeSkillsURL,
		"https://github.com/Acme/Skills/",
		"https://github.com/acme/skills.GIT",
		"https://www.github.com/acme/skills.git",
		"https://skills.sh/acme/skills",
		"https://skills.sh/acme/skills.GIT",
		"https://skills.sh/acme/skills/pr-review",
		"https://github.com/acme/skills/tree/main/skills/foo",
		"git@github.com:acme/skills.git",
		"GIT@github.com:acme/skills.GIT",
		"ssh://git@github.com/acme/skills.git",
		"ssh://git@github.com:22/acme/skills",
	}

	for _, in := range githubInputs {
		t.Run(in, func(t *testing.T) {
			t.Parallel()

			if got := gitx.CanonicalRepoURL(in); got != testAcmeSkillsURL {
				t.Errorf(
					"CanonicalRepoURL(%q) = %q, want %q",
					in,
					got,
					testAcmeSkillsURL,
				)
			}
		})
	}

	otherCases := []struct {
		in   string
		want string
	}{
		{
			in:   "https://[::1]:8443/Team/Repo.git",
			want: "https://[::1]:8443/Team/Repo.git",
		},
		{
			in:   "https://[::1]/Team/Repo",
			want: "https://[::1]/Team/Repo.git",
		},
		{
			in:   "ssh://git@git.example.com:2222/Team/Repo",
			want: "https://git.example.com:2222/Team/Repo.git",
		},
	}

	for _, tc := range otherCases {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()

			if got := gitx.CanonicalRepoURL(tc.in); got != tc.want {
				t.Errorf(
					"CanonicalRepoURL(%q) = %q, want %q",
					tc.in,
					got,
					tc.want,
				)
			}
		})
	}
}

func TestCanonicalRepoURL_EscapesPercentInPath(t *testing.T) {
	t.Parallel()

	got := gitx.CanonicalRepoURL("https://github.com/acme/repo%252f")
	want := "https://github.com/acme/repo%252f.git"

	if got != want {
		t.Errorf("CanonicalRepoURL(double-encoded) = %q, want %q", got, want)
	}
}

func TestParseSource_RepoNamedTreeOrBlob(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		raw     string
		wantURL string
		wantRef string
	}{
		{
			name:    "GitHub repo named tree with /tree/main",
			raw:     "https://github.com/acme/tree/tree/main",
			wantURL: "https://github.com/acme/tree.git",
			wantRef: "main",
		},
		{
			name:    "GitHub repo named blob with /blob/main/SKILL.md",
			raw:     "https://github.com/acme/blob/blob/main/SKILL.md",
			wantURL: "https://github.com/acme/blob.git",
			wantRef: "main",
		},
		{
			name:    "GitLab repo named tree with /-/tree/main",
			raw:     "https://gitlab.com/acme/tree/-/tree/main",
			wantURL: "https://gitlab.com/acme/tree.git",
			wantRef: "main",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := gitx.ParseSource(
				tc.raw,
				"",
				"",
				"",
			)
			if err != nil {
				t.Fatalf("ParseSource(%q) error: %v", tc.raw, err)
			}

			matched := got.RepoURL == tc.wantURL &&
				got.Ref == tc.wantRef &&
				got.NeedsDefaultBranchCheck
			if !matched {
				t.Errorf("ParseSource(%q) = %+v", tc.raw, got)
			}

			if canon := gitx.CanonicalRepoURL(tc.raw); canon != tc.wantURL {
				t.Errorf(
					"CanonicalRepoURL(%q) = %q, want %q",
					tc.raw,
					canon,
					tc.wantURL,
				)
			}
		})
	}
}

func TestCanonicalRepoURL_SingleGitSuffixStrip(t *testing.T) {
	t.Parallel()

	const doubleGitURL = "https://github.com/acme/repo.git.git"

	cases := []struct {
		in   string
		want string
	}{
		{in: doubleGitURL, want: doubleGitURL},
		{in: "git@github.com:acme/repo.git.git", want: doubleGitURL},
		{in: "acme/repo.git.git", want: doubleGitURL},
	}

	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()

			if got := gitx.CanonicalRepoURL(tc.in); got != tc.want {
				t.Errorf(
					"CanonicalRepoURL(%q) = %q, want %q",
					tc.in,
					got,
					tc.want,
				)
			}
		})
	}
}
