// File cmd_doctor.go implements the "ars doctor" command, including symlink
// capability preflight error mapping, repeatable --ignore validation, safe
// local --fix execution, --strict exit codes, and JSON/human reporting.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/not-lucky/ars/internal/doctor"
	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/syncer"
)

// doctorCommandSpec returns the commandSpec for "ars doctor".
func doctorCommandSpec() commandSpec {
	return commandSpec{
		name:    "doctor",
		summary: "Diagnose library and project health and apply safe local fixes",
		usage:   "ars doctor [--fix] [--strict] [--ignore <id>...]",
		flags: []FlagDef{
			{Long: flagFix, Kind: FlagBool, Usage: "Apply safe, local, reversible fixes to managed entries"},
			{Long: flagStrict, Kind: FlagBool, Usage: "Treat warnings as blocking (exit 3)"},
			{Long: flagIgnore, Kind: FlagStringSlice, Usage: "Skip the specified doctor check ID (repeatable)"},
		},
		run: runDoctor,
	}
}

// runDoctor executes "ars doctor".
func runDoctor(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	if len(parsed.Positionals) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("unexpected argument %q", parsed.Positionals[0]),
			Hint:    "Usage: ars doctor [--fix] [--strict] [--ignore <id>...]",
		}
	}

	fixFlag := parsed.Bools[flagFix]
	strictFlag := parsed.Bools[flagStrict]
	ignore := parsed.StringSlices[flagIgnore]

	if err := doctor.ValidateIgnoreFilters(ignore); err != nil {
		return mapDoctorError(err)
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	projectRoot, err := resolveOptionalProjectRoot(env.global)
	if err != nil {
		return err
	}

	res, err := doctor.Run(ctx, doctor.Options{
		HomeDir:     homeDir,
		ProjectRoot: projectRoot,
		Ignore:      ignore,
		DryRun:      env.global.DryRun,
	})
	if err != nil {
		return mapDoctorError(err)
	}

	if fixFlag {
		if err := syncer.ApplyDoctorFixes(ctx, homeDir, projectRoot, &res); err != nil {
			return mapDoctorError(err)
		}
	}

	emitDoctorDiagnostics(env, res)

	if err := writeDoctorOutput(env, res); err != nil {
		return err
	}

	if res.HasBlockingFindings(strictFlag) {
		return &FindingsError{}
	}

	return nil
}

// resolveOptionalProjectRoot locates the enclosing project root when inside an
// initialized project, or returns an empty string outside a project.
func resolveOptionalProjectRoot(global GlobalOptions) (string, error) {
	workDir, err := resolveWorkDir(global)
	if err != nil {
		return "", err
	}

	root, err := project.FindProjectRoot(workDir)
	if err != nil {
		if errors.Is(err, project.ErrNotInProject) {
			return "", nil
		}

		return "", mapProjectError(err)
	}

	return root, nil
}

// mapDoctorError translates internal/doctor and filesystem errors into CLI
// UsageError or RuntimeError values.
func mapDoctorError(err error) error {
	if checkErr, ok := errors.AsType[*doctor.UnknownCheckError](err); ok {
		return &UsageError{
			Message:     checkErr.Error(),
			Suggestions: checkErr.Suggestions,
		}
	}

	if errors.Is(err, fsx.ErrSymlinkUnsupported) {
		return &RuntimeError{
			Message: err.Error(),
			Hint:    "Enable Windows Developer Mode or run with native symlink creation privileges.",
			Err:     err,
		}
	}

	return &RuntimeError{
		Message: err.Error(),
		Err:     err,
	}
}

// writeDoctorOutput writes doctor results as JSON or human-readable text.
func writeDoctorOutput(env *runEnv, res doctor.Result) error {
	if env.global.JSON {
		return WriteJSON(env.stdout, res, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	if len(res.Checks) == 0 {
		if _, err := fmt.Fprintln(env.stdout, "No issues found."); err != nil {
			return fmt.Errorf("write doctor output: %w", err)
		}

		return nil
	}

	return writeDoctorHumanChecks(env.stdout, res)
}

// writeDoctorHumanChecks formats doctor check findings and a summary line.
func writeDoctorHumanChecks(w io.Writer, res doctor.Result) error {
	fixedCount := 0

	for _, c := range res.Checks {
		status := ""

		if c.Fixed {
			fixedCount++
			status = " [fixed]"
		}

		if _, err := fmt.Fprintf(w, "[%s] %s: %s%s\n", c.Severity, c.Check, c.Message, status); err != nil {
			return fmt.Errorf("write doctor check: %w", err)
		}

		if c.Hint != "" {
			if _, err := fmt.Fprintf(w, "  Hint: %s\n", c.Hint); err != nil {
				return fmt.Errorf("write doctor hint: %w", err)
			}
		}
	}

	summary := fmt.Sprintf(
		"\nSummary: %d error(s), %d warning(s), %d info",
		res.ErrorCount,
		res.WarningCount,
		res.InfoCount,
	)
	if fixedCount > 0 {
		summary += fmt.Sprintf(" (%d fixed)", fixedCount)
	}

	if res.DryRun {
		summary += " [dry-run]"
	}

	if _, err := fmt.Fprintln(w, summary); err != nil {
		return fmt.Errorf("write doctor summary: %w", err)
	}

	return nil
}

// emitDoctorDiagnostics writes non-blocking warnings and verbose logs to stderr.
func emitDoctorDiagnostics(env *runEnv, res doctor.Result) {
	if env.global.Quiet {
		return
	}

	for _, warning := range res.Warnings {
		_, _ = fmt.Fprintf(env.stderr, "warning: %s\n", warning)
	}

	if env.global.Verbose {
		for _, line := range res.VerboseLogs {
			_, _ = fmt.Fprintf(env.stderr, "verbose: %s\n", line)
		}
	}
}
