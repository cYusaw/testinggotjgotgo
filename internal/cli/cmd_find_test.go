package cli

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/skillssh"
)

const (
	testFlagLimit       = "--limit"
	testFlagOwner       = "--owner"
	testFlagUninstalled = "--uninstalled"
	testFlagAdd         = "--add"
)

func TestFindCommand_HumanAndJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"skills": [
				{"name": "react-best-practices", "source": "vercel-labs/agent-skills", "installs": 1200},
				{"name": "React_Hooks", "source": "Acme/Tools", "installs": 55},
				{"name": "\u001b[31mattack", "source": "evil/repo", "installs": 999}
			]
		}`))
	}))
	t.Cleanup(srv.Close)

	homeDir := t.TempDir()
	lf := schema.NewLockFile()
	lf.Skills["react-hooks"] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: "https://github.com/acme/tools.git",
	}

	if err := schema.SaveLockFile(library.LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	t.Setenv(skillssh.EnvBaseURL, srv.URL)
	t.Setenv("ARS_HOME", homeDir)

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{cmdFindName, testQueryReact}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("find exit = %d, want 0 (stderr: %s)", code, stderr.String())
	}

	out := stdout.String()
	for _, want := range []string{
		"react-best-practices",
		"vercel-labs/agent-skills",
		"1200 installs",
		"https://skills.sh/vercel-labs/agent-skills/react-best-practices",
		"ars add https://skills.sh/vercel-labs/agent-skills/react-best-practices",
		"React_Hooks",
		"[installed]",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}

	if strings.Contains(out, "\x1b") || strings.Contains(out, "attack") {
		t.Errorf("stdout leaked untrusted control characters:\n%q", out)
	}

	// JSON output check.
	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdFindName, testQueryReact, testJSONArg}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("find --json exit = %d, want 0 (stderr: %s)", code, stderr.String())
	}

	var parsed findJSONOutput
	if err := jsonv2.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal find --json: %v\nraw: %s", err, stdout.String())
	}

	if parsed.Query != testQueryReact || len(parsed.Results) != 2 {
		t.Fatalf("parsed JSON = %+v, want query=react and 2 results", parsed)
	}

	if parsed.Results[0].Installed || !parsed.Results[1].Installed {
		t.Errorf("installed flags = [%v, %v], want [false, true]", parsed.Results[0].Installed, parsed.Results[1].Installed)
	}
}

func TestFindCommand_TruncationNoteAndSuppression(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var b strings.Builder
		b.WriteString(`{"skills":[`)

		for i := range 50 {
			if i > 0 {
				b.WriteByte(',')
			}

			if i == 0 {
				b.WriteString(`{"name":"only-match","source":"target-org/repo","installs":10}`)
			} else {
				b.WriteString(`{"name":"other","source":"other-org/repo","installs":1}`)
			}
		}

		b.WriteString(`]}`)
		_, _ = w.Write([]byte(b.String()))
	}))
	t.Cleanup(srv.Close)

	t.Setenv(skillssh.EnvBaseURL, srv.URL)
	t.Setenv("ARS_HOME", t.TempDir())

	// Normal mode emits stderr truncation note.
	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{cmdFindName, "test", testFlagOwner, "target-org", testFlagLimit, "5"}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr: %s)", code, stderr.String())
	}

	if !strings.Contains(stderr.String(), "top 50") {
		t.Errorf("stderr = %q, want truncation note mentioning top 50", stderr.String())
	}

	// Suppressed under --quiet.
	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdFindName, "test", testFlagOwner, "target-org", testFlagLimit, "5", testFlagQuiet}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("--quiet exit = %d, want 0", code)
	}

	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("--quiet output = (stdout=%q, stderr=%q), want both empty", stdout.String(), stderr.String())
	}

	// Suppressed under --json.
	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdFindName, "test", testFlagOwner, "target-org", testFlagLimit, "5", testJSONArg}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("--json exit = %d, want 0", code)
	}

	if stderr.Len() != 0 {
		t.Errorf("--json stderr = %q, want empty", stderr.String())
	}
}

func TestFindCommand_UsageErrors(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("ARS_HOME", homeDir)

	tests := []struct {
		name    string
		baseURL string
		timeout string
		args    []string
	}{
		{
			name: "missing query",
			args: []string{cmdFindName},
		},
		{
			name: "whitespace query",
			args: []string{cmdFindName, "   "},
		},
		{
			name: "limit zero",
			args: []string{cmdFindName, testQueryReact, testFlagLimit, "0"},
		},
		{
			name: "limit over 50",
			args: []string{cmdFindName, testQueryReact, testFlagLimit, "51"},
		},
		{
			name: "enable without add",
			args: []string{cmdFindName, testQueryReact, "--enable"},
		},
		{
			name: "add in non-TTY",
			args: []string{cmdFindName, testQueryReact, testFlagAdd},
		},
		{
			name: "add with json",
			args: []string{cmdFindName, testQueryReact, testFlagAdd, testJSONArg},
		},
		{
			name:    "invalid ARS_SKILLS_SH_URL",
			baseURL: "http://example.com",
			args:    []string{cmdFindName, testQueryReact},
		},
		{
			name:    "invalid ARS_HTTP_TIMEOUT",
			baseURL: "https://skills.sh",
			timeout: "-1s",
			args:    []string{cmdFindName, testQueryReact},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(skillssh.EnvBaseURL, tt.baseURL)
			t.Setenv(skillssh.EnvHTTPTimeout, tt.timeout)

			var stdout, stderr bytes.Buffer

			code := Run(t.Context(), tt.args, strings.NewReader(""), &stdout, &stderr)
			if code != ExitUsage {
				t.Errorf("exit = %d, want %d (stdout=%q stderr=%q)", code, ExitUsage, stdout.String(), stderr.String())
			}
		})
	}
}

func TestFindCommand_RuntimeErrorsAndHint(t *testing.T) {
	tests := []struct {
		name    string
		timeout string
		handler http.HandlerFunc
	}{
		{
			name: "http 500",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "boom", http.StatusInternalServerError)
			},
		},
		{
			name: "malformed json",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`not-json`))
			},
		},
		{
			name:    "timeout",
			timeout: "40ms",
			handler: func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-time.After(time.Second):
				}

				_, _ = w.Write([]byte(`{"skills":[]}`))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			t.Cleanup(srv.Close)

			t.Setenv(skillssh.EnvBaseURL, srv.URL)
			t.Setenv(skillssh.EnvHTTPTimeout, tt.timeout)
			t.Setenv("ARS_HOME", t.TempDir())

			var stdout, stderr bytes.Buffer

			code := Run(t.Context(), []string{cmdFindName, testQueryReact}, strings.NewReader(""), &stdout, &stderr)
			if code != ExitRuntime {
				t.Fatalf("exit = %d, want %d (stderr: %s)", code, ExitRuntime, stderr.String())
			}

			if !strings.Contains(stderr.String(), skillssh.FallbackHint) {
				t.Errorf("stderr = %q, want fallback hint %q", stderr.String(), skillssh.FallbackHint)
			}
		})
	}
}

func TestFindCommand_AddZeroUninstalledAndPickerAbort(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"skills": [
				{"name": "already-there", "source": "acme/repo", "installs": 10}
			]
		}`))
	}))
	t.Cleanup(srv.Close)

	homeDir := t.TempDir()
	lf := schema.NewLockFile()
	lf.Skills["already-there"] = schema.LockEntry{
		Kind:   schema.KindGit,
		Source: "https://github.com/acme/repo.git",
	}

	if err := schema.SaveLockFile(filepath.Join(homeDir, "lock.json"), lf); err != nil {
		t.Fatalf("SaveLockFile: %v", err)
	}

	t.Setenv(skillssh.EnvBaseURL, srv.URL)
	t.Setenv("ARS_HOME", homeDir)

	tty := true

	// --add --uninstalled with 0 surviving results exits 0 without opening picker.
	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdFindName, "already", testFlagUninstalled, testFlagAdd}, runOptions{
		stdin:      strings.NewReader(""),
		stdout:     &stdout,
		stderr:     &stderr,
		stdinIsTTY: &tty,
	})
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr: %s)", code, stderr.String())
	}

	if !strings.Contains(stdout.String(), "No uninstalled skills") {
		t.Errorf("stdout = %q, want empty-uninstalled message", stdout.String())
	}

	// --add with results and user pressing 'q' aborts cleanly with exit 3.
	stdout.Reset()
	stderr.Reset()

	code = runWithOptions(t.Context(), []string{cmdFindName, "already", testFlagAdd}, runOptions{
		stdin:      strings.NewReader("q\n"),
		stdout:     &stdout,
		stderr:     &stderr,
		stdinIsTTY: &tty,
	})
	if code != ExitFindings {
		t.Fatalf("picker abort exit = %d, want %d (stderr: %s)", code, ExitFindings, stderr.String())
	}

	if !strings.Contains(stderr.String(), "Aborted.") {
		t.Errorf("stderr = %q, want Aborted.", stderr.String())
	}
}

func TestFindCommand_JSONErrorEnvelopes(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("ARS_HOME", homeDir)

	type errEnvelope struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Hint    string `json:"hint"`
		} `json:"error"`
	}

	// Exit 2 usage error envelope (--json with missing query).
	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{cmdFindName, testJSONArg}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitUsage {
		t.Fatalf("usage --json exit = %d, want %d", code, ExitUsage)
	}

	var usageEnv errEnvelope
	if err := jsonv2.Unmarshal(stdout.Bytes(), &usageEnv); err != nil {
		t.Fatalf("unmarshal usage envelope (%q): %v", stdout.String(), err)
	}

	if usageEnv.Error.Code != ExitUsage || usageEnv.Error.Message == "" {
		t.Errorf("usage envelope = %+v, want code=2 and non-empty message", usageEnv.Error)
	}

	// Exit 1 runtime SearchError envelope includes FallbackHint.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)

	t.Setenv(skillssh.EnvBaseURL, srv.URL)
	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdFindName, testQueryReact, testJSONArg}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitRuntime {
		t.Fatalf("runtime --json exit = %d, want %d", code, ExitRuntime)
	}

	var rtEnv errEnvelope
	if err := jsonv2.Unmarshal(stdout.Bytes(), &rtEnv); err != nil {
		t.Fatalf("unmarshal runtime envelope (%q): %v", stdout.String(), err)
	}

	if rtEnv.Error.Code != ExitRuntime || rtEnv.Error.Message == "" || rtEnv.Error.Hint != skillssh.FallbackHint {
		t.Errorf("runtime envelope = %+v, want code=1 and FallbackHint", rtEnv.Error)
	}
}

func TestFindCommand_UninstalledFlagHumanAndJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"skills":[
			{"name":"installed-skill","source":"org/repo","installs":100},
			{"name":"fresh-skill","source":"org/repo","installs":50}
		]}`))
	}))
	t.Cleanup(srv.Close)

	homeDir := t.TempDir()

	lockJSON := `{"schemaVersion":1,"skills":{"installed-skill":{"kind":"git","source":"https://github.com/org/repo.git"}}}`
	if err := os.WriteFile(filepath.Join(homeDir, "lock.json"), []byte(lockJSON), 0o600); err != nil {
		t.Fatalf("write lock.json: %v", err)
	}

	t.Setenv(skillssh.EnvBaseURL, srv.URL)
	t.Setenv("ARS_HOME", homeDir)

	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{cmdFindName, "skill", testFlagUninstalled}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("human --uninstalled exit = %d, want 0 (stderr: %s)", code, stderr.String())
	}

	if strings.Contains(stdout.String(), "installed-skill") || !strings.Contains(stdout.String(), "fresh-skill") {
		t.Errorf("human --uninstalled stdout = %q, want only fresh-skill", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdFindName, "skill", testFlagUninstalled, testJSONArg}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("json --uninstalled exit = %d, want 0", code)
	}

	var parsed struct {
		Results []struct {
			Name string `json:"name"`
		} `json:"results"`
	}
	if err := jsonv2.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if len(parsed.Results) != 1 || parsed.Results[0].Name != "fresh-skill" {
		t.Errorf("json --uninstalled results = %+v, want only fresh-skill", parsed.Results)
	}
}

func TestFindCommand_AddPostPickerSelectionAndMergeExitCode(t *testing.T) {
	// Exercise post-picker addSelectedSkill path with a canceled context after
	// selecting item 1 (or dry-run with unreachable host) so lines 288-370 execute
	// deterministically without hitting the public internet.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"skills":[{"name":"demo-skill","source":"invalid-org/nonexistent-repo-xyz","installs":10}]}`))
	}))
	t.Cleanup(srv.Close)

	homeDir := t.TempDir()
	t.Setenv(skillssh.EnvBaseURL, srv.URL)
	t.Setenv("ARS_HOME", homeDir)
	// Point git to a nonexistent proxy/binary via PATH so library.Add fails fast offline.
	t.Setenv("PATH", t.TempDir())

	tty := true

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), []string{cmdFindName, "demo", testFlagAdd, testFlagDryRun, testFlagYes}, runOptions{
		stdin:      strings.NewReader("1\n"),
		stdout:     &stdout,
		stderr:     &stderr,
		stdinIsTTY: &tty,
	})
	if code == ExitOK {
		t.Errorf("expected non-zero exit when git is unavailable in offline test, got 0")
	}

	// Unit-test mergeFindAddExitCode signal and severity precedence directly.
	if got := mergeFindAddExitCode(ExitRuntime, ExitSIGINT); got != ExitSIGINT {
		t.Errorf("mergeFindAddExitCode(Runtime, SIGINT) = %d, want %d", got, ExitSIGINT)
	}

	if got := mergeFindAddExitCode(ExitSIGTERM, ExitRuntime); got != ExitSIGTERM {
		t.Errorf("mergeFindAddExitCode(SIGTERM, Runtime) = %d, want %d", got, ExitSIGTERM)
	}

	if got := mergeFindAddExitCode(ExitFindings, ExitUsage); got != ExitUsage {
		t.Errorf("mergeFindAddExitCode(Findings, Usage) = %d, want %d", got, ExitUsage)
	}

	if got := mergeFindAddExitCode(ExitUsage, ExitRuntime); got != ExitRuntime {
		t.Errorf("mergeFindAddExitCode(Usage, Runtime) = %d, want %d", got, ExitRuntime)
	}
}

func TestFindCommand_AdditionalFlagAndFormattingEdgeCases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("q") {
		case "-react":
			_, _ = w.Write([]byte(`{"skills":[{"name":"solo-skill","source":"org/repo","installs":1}]}`))
		default:
			_, _ = w.Write([]byte(`{"skills":[]}`))
		}
	}))
	t.Cleanup(srv.Close)

	homeDir := t.TempDir()
	t.Setenv(skillssh.EnvBaseURL, srv.URL)
	t.Setenv("ARS_HOME", homeDir)

	usageCases := [][]string{
		{cmdFindName, testQueryReact, testFlagLimit, "-1"},
		{cmdFindName, testQueryReact, testFlagLimit, "abc"},
		{cmdFindName, testQueryReact, testFlagOwner, ""},
		{cmdFindName, testQueryReact, "hooks"},
	}

	for _, args := range usageCases {
		var stdout, stderr bytes.Buffer

		code := Run(t.Context(), args, strings.NewReader(""), &stdout, &stderr)
		if code != ExitUsage {
			t.Errorf("Run(%v) exit = %d, want %d (stderr: %s)", args, code, ExitUsage, stderr.String())
		}
	}

	// Double-dash before leading-dash query and singular "1 install" grammar.
	var stdout, stderr bytes.Buffer

	code := Run(t.Context(), []string{cmdFindName, "--", "-react"}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("find -- -react exit = %d, want 0 (stderr: %s)", code, stderr.String())
	}

	if !strings.Contains(stdout.String(), "(1 install)") {
		t.Errorf("stdout = %q, want singular (1 install)", stdout.String())
	}

	// Non-add --uninstalled with 0 results prints uninstalled-specific message.
	stdout.Reset()
	stderr.Reset()

	code = Run(t.Context(), []string{cmdFindName, "nothing", testFlagUninstalled}, strings.NewReader(""), &stdout, &stderr)
	if code != ExitOK {
		t.Fatalf("find --uninstalled empty exit = %d, want 0", code)
	}

	if !strings.Contains(stdout.String(), "No uninstalled skills found") {
		t.Errorf("stdout = %q, want No uninstalled skills found", stdout.String())
	}
}
