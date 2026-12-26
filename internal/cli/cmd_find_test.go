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

func runFindTestCLI(
	t *testing.T,
	args []string,
	stdinText string,
	stdinTTY bool,
	envVars map[string]string,
) (int, string, string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	code := runWithOptions(t.Context(), args, runOptions{
		stdin:       strings.NewReader(stdinText),
		stdout:      &stdout,
		stderr:      &stderr,
		stdinIsTTY:  new(stdinTTY),
		stdoutIsTTY: new(false),
		getenv:      mapEnv(envVars),
	})

	return code, stdout.String(), stderr.String()
}

func TestFindCommand_HumanAndJSON(t *testing.T) {
	t.Parallel()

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

	envVars := map[string]string{
		skillssh.EnvBaseURL: srv.URL,
		testEnvHome:         homeDir,
	}

	code, out, errOut := runFindTestCLI(t, []string{cmdFindName, testQueryReact}, "", false, envVars)
	if code != ExitOK {
		t.Fatalf("find exit = %d, want 0 (stderr: %s)", code, errOut)
	}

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
	code, jsonOut, errOut := runFindTestCLI(t, []string{cmdFindName, testQueryReact, testJSONArg}, "", false, envVars)
	if code != ExitOK {
		t.Fatalf("find --json exit = %d, want 0 (stderr: %s)", code, errOut)
	}

	var parsed findJSONOutput
	if err := jsonv2.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("unmarshal find --json: %v\nraw: %s", err, jsonOut)
	}

	if parsed.Query != testQueryReact || len(parsed.Results) != 2 {
		t.Fatalf("parsed JSON = %+v, want query=react and 2 results", parsed)
	}

	if parsed.Results[0].Installed || !parsed.Results[1].Installed {
		t.Errorf("installed flags = [%v, %v], want [false, true]", parsed.Results[0].Installed, parsed.Results[1].Installed)
	}
}

func TestFindCommand_TruncationNoteAndSuppression(t *testing.T) {
	t.Parallel()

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

	envVars := map[string]string{
		skillssh.EnvBaseURL: srv.URL,
		testEnvHome:         t.TempDir(),
	}

	// Normal mode emits stderr truncation note.
	code, _, errOut := runFindTestCLI(
		t,
		[]string{cmdFindName, "test", testFlagOwner, "target-org", testFlagLimit, "5"},
		"",
		false,
		envVars,
	)
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr: %s)", code, errOut)
	}

	if !strings.Contains(errOut, "top 50") {
		t.Errorf("stderr = %q, want truncation note mentioning top 50", errOut)
	}

	// Suppressed under --quiet.
	code, out, errOut := runFindTestCLI(
		t,
		[]string{cmdFindName, "test", testFlagOwner, "target-org", testFlagLimit, "5", testFlagQuiet},
		"",
		false,
		envVars,
	)
	if code != ExitOK {
		t.Fatalf("--quiet exit = %d, want 0", code)
	}

	if out != "" || errOut != "" {
		t.Errorf("--quiet output = (stdout=%q, stderr=%q), want both empty", out, errOut)
	}

	// Suppressed under --json.
	code, _, errOut = runFindTestCLI(
		t,
		[]string{cmdFindName, "test", testFlagOwner, "target-org", testFlagLimit, "5", testJSONArg},
		"",
		false,
		envVars,
	)
	if code != ExitOK {
		t.Fatalf("--json exit = %d, want 0", code)
	}

	if errOut != "" {
		t.Errorf("--json stderr = %q, want empty", errOut)
	}
}

func TestFindCommand_UsageErrors(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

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
			t.Parallel()

			envVars := map[string]string{
				testEnvHome:             homeDir,
				skillssh.EnvBaseURL:     tt.baseURL,
				skillssh.EnvHTTPTimeout: tt.timeout,
			}

			code, out, errOut := runFindTestCLI(t, tt.args, "", false, envVars)
			if code != ExitUsage {
				t.Errorf("exit = %d, want %d (stdout=%q stderr=%q)", code, ExitUsage, out, errOut)
			}
		})
	}
}

func TestFindCommand_RuntimeErrorsAndHint(t *testing.T) {
	t.Parallel()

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
			t.Parallel()

			srv := httptest.NewServer(tt.handler)
			t.Cleanup(srv.Close)

			envVars := map[string]string{
				skillssh.EnvBaseURL:     srv.URL,
				skillssh.EnvHTTPTimeout: tt.timeout,
				testEnvHome:             t.TempDir(),
			}

			code, _, errOut := runFindTestCLI(t, []string{cmdFindName, testQueryReact}, "", false, envVars)
			if code != ExitRuntime {
				t.Fatalf("exit = %d, want %d (stderr: %s)", code, ExitRuntime, errOut)
			}

			if !strings.Contains(errOut, skillssh.FallbackHint) {
				t.Errorf("stderr = %q, want fallback hint %q", errOut, skillssh.FallbackHint)
			}
		})
	}
}

func TestFindCommand_AddZeroUninstalledAndPickerAbort(t *testing.T) {
	t.Parallel()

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

	envVars := map[string]string{
		skillssh.EnvBaseURL: srv.URL,
		testEnvHome:         homeDir,
	}

	// --add --uninstalled with 0 surviving results exits 0 without opening picker.
	code, out, errOut := runFindTestCLI(
		t,
		[]string{cmdFindName, "already", testFlagUninstalled, testFlagAdd},
		"",
		true,
		envVars,
	)
	if code != ExitOK {
		t.Fatalf("exit = %d, want 0 (stderr: %s)", code, errOut)
	}

	if !strings.Contains(out, "No uninstalled skills") {
		t.Errorf("stdout = %q, want empty-uninstalled message", out)
	}

	// --add with results and user pressing 'q' aborts cleanly with exit 3.
	code, _, errOut = runFindTestCLI(
		t,
		[]string{cmdFindName, "already", testFlagAdd},
		"q\n",
		true,
		envVars,
	)
	if code != ExitFindings {
		t.Fatalf("picker abort exit = %d, want %d (stderr: %s)", code, ExitFindings, errOut)
	}

	if !strings.Contains(errOut, "Aborted.") {
		t.Errorf("stderr = %q, want Aborted.", errOut)
	}
}

func TestFindCommand_JSONErrorEnvelopes(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	type errEnvelope struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Hint    string `json:"hint"`
		} `json:"error"`
	}

	// Exit 2 usage error envelope (--json with missing query).
	code, out, _ := runFindTestCLI(
		t,
		[]string{cmdFindName, testJSONArg},
		"",
		false,
		map[string]string{testEnvHome: homeDir},
	)
	if code != ExitUsage {
		t.Fatalf("usage --json exit = %d, want %d", code, ExitUsage)
	}

	var usageEnv errEnvelope
	if err := jsonv2.Unmarshal([]byte(out), &usageEnv); err != nil {
		t.Fatalf("unmarshal usage envelope (%q): %v", out, err)
	}

	if usageEnv.Error.Code != ExitUsage || usageEnv.Error.Message == "" {
		t.Errorf("usage envelope = %+v, want code=2 and non-empty message", usageEnv.Error)
	}

	// Exit 1 runtime SearchError envelope includes FallbackHint.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)

	code, out, errOut := runFindTestCLI(
		t,
		[]string{cmdFindName, testQueryReact, testJSONArg},
		"",
		false,
		map[string]string{
			testEnvHome:         homeDir,
			skillssh.EnvBaseURL: srv.URL,
		},
	)
	if code != ExitRuntime {
		t.Fatalf("runtime --json exit = %d, want %d", code, ExitRuntime)
	}

	if !strings.Contains(errOut, skillssh.FallbackHint) {
		t.Errorf("expected stderr diagnostic hint under --json, got %q", errOut)
	}

	var rtEnv errEnvelope
	if err := jsonv2.Unmarshal([]byte(out), &rtEnv); err != nil {
		t.Fatalf("unmarshal runtime envelope (%q): %v", out, err)
	}

	if rtEnv.Error.Code != ExitRuntime || rtEnv.Error.Message == "" || rtEnv.Error.Hint != skillssh.FallbackHint {
		t.Errorf("runtime envelope = %+v, want code=1 and FallbackHint", rtEnv.Error)
	}
}

func TestFindCommand_UninstalledFlagHumanAndJSON(t *testing.T) {
	t.Parallel()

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

	envVars := map[string]string{
		skillssh.EnvBaseURL: srv.URL,
		testEnvHome:         homeDir,
	}

	code, out, errOut := runFindTestCLI(t, []string{cmdFindName, "skill", testFlagUninstalled}, "", false, envVars)
	if code != ExitOK {
		t.Fatalf("human --uninstalled exit = %d, want 0 (stderr: %s)", code, errOut)
	}

	if strings.Contains(out, "installed-skill") || !strings.Contains(out, "fresh-skill") {
		t.Errorf("human --uninstalled stdout = %q, want only fresh-skill", out)
	}

	code, out, _ = runFindTestCLI(t, []string{cmdFindName, "skill", testFlagUninstalled, testJSONArg}, "", false, envVars)
	if code != ExitOK {
		t.Fatalf("json --uninstalled exit = %d, want 0", code)
	}

	var parsed struct {
		Results []struct {
			Name string `json:"name"`
		} `json:"results"`
	}
	if err := jsonv2.Unmarshal([]byte(out), &parsed); err != nil {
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
	// Point git to a nonexistent proxy/binary via PATH so library.Add fails fast offline.
	t.Setenv("PATH", t.TempDir())

	envVars := map[string]string{
		skillssh.EnvBaseURL: srv.URL,
		testEnvHome:         homeDir,
	}

	code, _, _ := runFindTestCLI(
		t,
		[]string{cmdFindName, "demo", testFlagAdd, testFlagDryRun, testFlagYes},
		"1\n",
		true,
		envVars,
	)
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
	t.Parallel()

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
	envVars := map[string]string{
		skillssh.EnvBaseURL: srv.URL,
		testEnvHome:         homeDir,
	}

	usageCases := [][]string{
		{cmdFindName, testQueryReact, testFlagLimit, "-1"},
		{cmdFindName, testQueryReact, testFlagLimit, "abc"},
		{cmdFindName, testQueryReact, testFlagOwner, ""},
		{cmdFindName, testQueryReact, "hooks"},
	}

	for _, args := range usageCases {
		code, _, errOut := runFindTestCLI(t, args, "", false, envVars)
		if code != ExitUsage {
			t.Errorf("runFindTestCLI(%v) exit = %d, want %d (stderr: %s)", args, code, ExitUsage, errOut)
		}
	}

	// Double-dash before leading-dash query and singular "1 install" grammar.
	code, out, errOut := runFindTestCLI(t, []string{cmdFindName, "--", "-react"}, "", false, envVars)
	if code != ExitOK {
		t.Fatalf("find -- -react exit = %d, want 0 (stderr: %s)", code, errOut)
	}

	if !strings.Contains(out, "(1 install)") {
		t.Errorf("stdout = %q, want singular (1 install)", out)
	}

	// Non-add --uninstalled with 0 results prints uninstalled-specific message.
	code, out, _ = runFindTestCLI(t, []string{cmdFindName, "nothing", testFlagUninstalled}, "", false, envVars)
	if code != ExitOK {
		t.Fatalf("find --uninstalled empty exit = %d, want 0", code)
	}

	if !strings.Contains(out, "No uninstalled skills found") {
		t.Errorf("stdout = %q, want No uninstalled skills found", out)
	}
}
