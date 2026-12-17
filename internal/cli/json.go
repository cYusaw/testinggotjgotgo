// File json.go defines the shared JSON output envelopes and serialization
// helpers used when commands run with --json.

package cli

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"strings"
)

// ErrorEnvelope is the JSON payload emitted to stdout when --json is enabled
// and a command exits with ExitRuntime or ExitUsage. Human-readable diagnostics
// are still written to stderr alongside the JSON envelope.
type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody holds structured diagnostic details inside ErrorEnvelope.
type ErrorBody struct {
	Code        int      `json:"code"`
	Message     string   `json:"message"`
	Hint        string   `json:"hint,omitempty"`
	Suggestions []string `json:"suggestions,omitempty"`
}

// MutatingEnvelope is the shared JSON response structure for mutating commands.
// Projects is omitted for single-project or global-only commands.
type MutatingEnvelope struct {
	Command  string          `json:"command"`
	DryRun   bool            `json:"dryRun"`
	Actions  []ActionItem    `json:"actions"`
	Projects []ProjectResult `json:"projects,omitempty"`
	Warnings []string        `json:"warnings"`
	Errors   []string        `json:"errors"`
}

// ActionItem describes a single planned or applied mutation.
type ActionItem struct {
	Kind    string `json:"kind"`
	Target  string `json:"target"`
	Detail  string `json:"detail"`
	Project string `json:"project,omitempty"`
	Diff    string `json:"diff,omitempty"`
}

// ProjectResult describes the per-project outcome for multi-project operations.
type ProjectResult struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// VersionOutput is the JSON response payload for "ars version --json".
type VersionOutput struct {
	Version string `json:"version"`
}

// NewMutatingEnvelope constructs a MutatingEnvelope with non-nil empty slices
// so JSON serialization always emits [] rather than null.
func NewMutatingEnvelope(command string, dryRun bool) MutatingEnvelope {
	return MutatingEnvelope{
		Command:  command,
		DryRun:   dryRun,
		Actions:  []ActionItem{},
		Warnings: []string{},
		Errors:   []string{},
	}
}

// WriteJSON encodes v as a single JSON document to w. When pretty is true
// (TTY stdout), output is indented with two spaces; otherwise it is compact.
func WriteJSON(w io.Writer, v any, pretty bool) error {
	var (
		data []byte
		err  error
	)

	if pretty {
		data, err = json.Marshal(v, jsontext.WithIndent("  "))
	} else {
		data, err = json.Marshal(v)
	}

	if err != nil {
		return fmt.Errorf("encode json: %w", err)
	}

	data = append(data, '\n')
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write json: %w", err)
	}

	return nil
}

// writeErrorOutput emits an error to stdout as ErrorEnvelope when jsonMode is
// enabled, prints the human-readable message, suggestions, and hint to stderr,
// and returns code. If writing the JSON envelope fails, it logs the write error
// to stderr and returns ExitRuntime immediately.
func (e *runEnv) writeErrorOutput(code int, body ErrorBody, jsonMode bool) int {
	body.Code = code

	if jsonMode {
		if err := WriteJSON(e.stdout, ErrorEnvelope{Error: body}, e.stdoutIsTTY); err != nil {
			_, _ = fmt.Fprintf(e.stderr, "ars: %v\n", err)

			return ExitRuntime
		}
	}

	_, _ = fmt.Fprintf(e.stderr, "ars: %s\n", body.Message)
	if len(body.Suggestions) > 0 {
		_, _ = fmt.Fprintf(e.stderr, "Did you mean: %s?\n", strings.Join(body.Suggestions, ", "))
	}

	if body.Hint != "" {
		_, _ = fmt.Fprintf(e.stderr, "Hint: %s\n", body.Hint)
	}

	return code
}
