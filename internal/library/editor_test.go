package library_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/schema"
)

const (
	testEnvArsEditor    = "ARS_EDITOR"
	testEnvEditor       = "EDITOR"
	testSkillRef        = "ref-skill"
	testSkillLinkedEdit = "linked-edit"
)

func TestResolveEditorPrecedence(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		env       map[string]string
		cfgEditor *string
		want      string
		wantNone  bool
	}{
		{
			name:      "ARS_EDITOR beats config, VISUAL, and EDITOR",
			env:       map[string]string{testEnvArsEditor: "hx", "VISUAL": "code -w", testEnvEditor: "vim"},
			cfgEditor: new("nano"),
			want:      "hx",
		},
		{
			name:      "config.json editor beats VISUAL and EDITOR",
			env:       map[string]string{"VISUAL": "code -w", testEnvEditor: "vim"},
			cfgEditor: new("nvim -u NONE"),
			want:      "nvim -u NONE",
		},
		{
			name: "VISUAL beats EDITOR when config unset",
			env:  map[string]string{"VISUAL": "code --wait", testEnvEditor: "vi"},
			want: "code --wait",
		},
		{
			name: "EDITOR fallback",
			env:  map[string]string{testEnvEditor: "vi"},
			want: "vi",
		},
		{
			name:     "none configured",
			env:      map[string]string{},
			wantNone: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := schema.NewConfig()
			cfg.Editor = tc.cfgEditor

			got, err := library.ResolveEditor(cfg, func(k string) string { return tc.env[k] })
			if tc.wantNone {
				if _, ok := errors.AsType[*library.NoEditorError](err); !ok {
					t.Fatalf("expected *NoEditorError, got %v", err)
				}

				if err.Error() != "No editor configured. Set one with 'ars config set editor <cmd>' or $EDITOR." {
					t.Fatalf("unexpected NoEditorError message: %q", err.Error())
				}

				return
			}

			if err != nil {
				t.Fatalf("ResolveEditor() error = %v", err)
			}

			if got != tc.want {
				t.Fatalf("ResolveEditor() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSplitEditorCommand(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		raw     string
		want    []string
		wantErr bool
	}{
		{
			name: "simple command and flags",
			raw:  "code --wait --reuse-window",
			want: []string{"code", "--wait", "--reuse-window"},
		},
		{
			name: "double quoted path with spaces",
			raw:  `"/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code" -w`,
			want: []string{"/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code", "-w"},
		},
		{
			name: "single quoted arg and escaped quote",
			raw:  `open -W -a 'Sublime Text' --arg "a\"b"`,
			want: []string{"open", "-W", "-a", "Sublime Text", "--arg", `a"b`},
		},
		{
			name:    "unclosed double quote",
			raw:     `code "--wait`,
			wantErr: true,
		},
		{
			name:    "unclosed single quote",
			raw:     `code '--wait`,
			wantErr: true,
		},
		{
			name:    "trailing backslash",
			raw:     `code \`,
			wantErr: true,
		},
		{
			name:    "whitespace only",
			raw:     "   \t  ",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := library.SplitEditorCommand(tc.raw)
			if tc.wantErr {
				if _, ok := errors.AsType[*library.EditorCommandError](err); !ok {
					t.Fatalf("expected *EditorCommandError, got %v", err)
				}

				return
			}

			if err != nil {
				t.Fatalf("SplitEditorCommand(%q) error = %v", tc.raw, err)
			}

			if !slices.Equal(got, tc.want) {
				t.Fatalf("SplitEditorCommand(%q) = %#v, want %#v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestEditNoOpAndHashUpdatePolicy(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t0 := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir:     homeDir,
		Name:        "authored-skill",
		Description: "Authored skill description.",
		Now:         func() time.Time { return t0 },
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	noopScript := writeEditorScript(t, "#!/bin/sh\nexit 0\n")

	res, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "authored-skill",
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] },
		Now:       func() time.Time { return t1 },
	})
	if err != nil {
		t.Fatalf("Edit(no-op) error = %v", err)
	}

	if res.Changed || res.HashUpdated {
		t.Fatalf("expected no-op edit, got %+v", res)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	if lf.Skills["authored-skill"].UpdatedAt != t0.Format(time.RFC3339) {
		t.Fatalf("updatedAt changed on no-op edit: got %q, want %q", lf.Skills["authored-skill"].UpdatedAt, t0.Format(time.RFC3339))
	}

	appendScript := writeEditorScript(t, "#!/bin/sh\nprintf '\\nExtra line.\\n' >> \"$1\"\n")

	res, err = library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "authored-skill",
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: appendScript}[k] },
		Now:       func() time.Time { return t1 },
	})
	if err != nil {
		t.Fatalf("Edit(modify) error = %v", err)
	}

	if !res.Changed || !res.HashUpdated || res.MetadataTokens == 0 {
		t.Fatalf("expected modified authored edit with hash update, got %+v", res)
	}

	lf, err = schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	if lf.Skills["authored-skill"].UpdatedAt != t1.Format(time.RFC3339) {
		t.Fatalf("expected updatedAt=%q, got %q", t1.Format(time.RFC3339), lf.Skills["authored-skill"].UpdatedAt)
	}
}

func TestEditLocalWithSourcePathAndGitPreserveLockHash(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t0 := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC)

	seedStoreSkillWithEntry(t, homeDir, "local-src", schema.LockEntry{
		Kind:        schema.KindLocal,
		SourcePath:  "/tmp/original-local-src",
		InstalledAt: t0.Format(time.RFC3339),
		UpdatedAt:   t0.Format(time.RFC3339),
	})

	seedStoreSkillWithEntry(t, homeDir, "git-skill", schema.LockEntry{
		Kind:        schema.KindGit,
		Source:      "github.com/acme/skills",
		Ref:         "main",
		Commit:      "0123456789abcdef0123456789abcdef01234567",
		InstalledAt: t0.Format(time.RFC3339),
		UpdatedAt:   t0.Format(time.RFC3339),
	})

	lfBefore, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	origLocalHash := lfBefore.Skills["local-src"].ContentHash
	origGitHash := lfBefore.Skills["git-skill"].ContentHash

	appendScript := writeEditorScript(t, "#!/bin/sh\nprintf '\\nEdited.\\n' >> \"$1\"\n")

	resLocal, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "local-src",
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: appendScript}[k] },
		Now:       func() time.Time { return t0.Add(time.Hour) },
	})
	if err != nil {
		t.Fatalf("Edit(local-src) error = %v", err)
	}

	if !resLocal.Changed || resLocal.HashUpdated {
		t.Fatalf("expected Changed=true HashUpdated=false for local with sourcePath, got %+v", resLocal)
	}

	var warnings []string

	resGit, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:     homeDir,
		Skill:       "git-skill",
		LookupEnv:   func(k string) string { return map[string]string{testEnvArsEditor: appendScript}[k] },
		EmitWarning: func(msg string) { warnings = append(warnings, msg) },
	})
	if err != nil {
		t.Fatalf("Edit(git-skill) error = %v", err)
	}

	if !resGit.Changed || resGit.HashUpdated {
		t.Fatalf("expected Changed=true HashUpdated=false for git skill, got %+v", resGit)
	}

	wantWarn := "Note: 'git-skill' is git-managed; local edits will block future updates until --force. Use 'ars link' for versioned development."
	if !slices.Contains(warnings, wantWarn) {
		t.Fatalf("expected git warning %q, got %v", wantWarn, warnings)
	}

	lfAfter, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	if lfAfter.Skills["local-src"].ContentHash != origLocalHash {
		t.Fatalf("local-src contentHash was unexpectedly overwritten")
	}

	if lfAfter.Skills["git-skill"].ContentHash != origGitHash {
		t.Fatalf("git-skill contentHash was unexpectedly overwritten")
	}
}

func TestEditCreateNonTruncatingAndRootContainment(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    testSkillRef,
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	noopScript := writeEditorScript(t, "#!/bin/sh\nexit 0\n")
	envFn := func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] }

	_, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     testSkillRef,
		Create:    true,
		LookupEnv: envFn,
	})
	if _, ok := errors.AsType[*library.EditPathError](err); !ok {
		t.Fatalf("expected *EditPathError for --create without relpath, got %v", err)
	}

	_, err = library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     testSkillRef,
		RelPath:   "references/guide.md",
		LookupEnv: envFn,
	})
	if _, ok := errors.AsType[*library.EditPathError](err); !ok {
		t.Fatalf("expected *EditPathError for missing relpath, got %v", err)
	}

	_, err = library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     testSkillRef,
		RelPath:   "../escape.md",
		Create:    true,
		LookupEnv: envFn,
	})
	if _, ok := errors.AsType[*library.EditPathError](err); !ok {
		t.Fatalf("expected *EditPathError for path escape, got %v", err)
	}

	res, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     testSkillRef,
		RelPath:   "references/guide.md",
		Create:    true,
		LookupEnv: envFn,
	})
	if err != nil {
		t.Fatalf("Edit(--create) error = %v", err)
	}

	if !res.Changed || !res.HashUpdated {
		t.Fatalf("expected creating new file to update hash, got %+v", res)
	}

	skillDir := library.SkillStorePath(homeDir, testSkillRef)
	refFile := filepath.Join(skillDir, "references", "guide.md")

	if err := os.WriteFile(refFile, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if _, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     testSkillRef,
		RelPath:   "references/guide.md",
		Create:    true,
		LookupEnv: envFn,
	}); err != nil {
		t.Fatalf("Edit(--create existing) error = %v", err)
	}

	got, err := fsx.ReadFileContained(skillDir, "references/guide.md")
	if err != nil {
		t.Fatalf("ReadFileContained() error = %v", err)
	}

	if string(got) != "keep me" {
		t.Fatalf("expected existing file not to be truncated, got %q", string(got))
	}
}

func TestEditConcurrentRemovalRaceAndUnlockedSession(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "race-skill",
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	noopScript := writeEditorScript(t, "#!/bin/sh\nexit 0\n")

	var stderr bytes.Buffer

	_, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "race-skill",
		Stderr:    &stderr,
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] },
		BeforeRelockHook: func() error {
			l, acquired, lockErr := fsx.TryLock(library.LockPath(homeDir))
			if lockErr != nil || !acquired {
				return errors.New("library lock should not be held while editor is open")
			}

			_ = l.Unlock()

			if rmErr := os.RemoveAll(library.SkillStorePath(homeDir, "race-skill")); rmErr != nil {
				return rmErr
			}

			lf, loadErr := schema.LoadLockFile(library.LockFilePath(homeDir))
			if loadErr != nil {
				return loadErr
			}

			delete(lf.Skills, "race-skill")

			return schema.SaveLockFile(library.LockFilePath(homeDir), lf)
		},
	})
	if _, ok := errors.AsType[*library.ConcurrentEditError](err); !ok {
		t.Fatalf("expected *ConcurrentEditError on concurrent removal, got %v", err)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	if _, exists := lf.Skills["race-skill"]; exists {
		t.Fatalf("expected race-skill to remain absent from lock.json")
	}
}

func writeEditorScript(t *testing.T, body string) string {
	t.Helper()

	script := filepath.Join(t.TempDir(), "editor.sh")
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile(editor.sh) error = %v", err)
	}

	//nolint:gosec // Test helper script must be executable by exec.CommandContext.
	if err := os.Chmod(script, 0o700); err != nil {
		t.Fatalf("Chmod(editor.sh) error = %v", err)
	}

	return script
}

func seedStoreSkillWithEntry(t *testing.T, homeDir, name string, entry schema.LockEntry) {
	t.Helper()

	skillDir := library.SkillStorePath(homeDir, name)
	writeExternalSkill(t, skillDir, name, "Seeded skill description.")

	h, err := fsx.HashSkillDir(skillDir)
	if err != nil {
		t.Fatalf("HashSkillDir() error = %v", err)
	}

	entry.ContentHash = h

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	lf.Skills[name] = entry
	if err := schema.SaveLockFile(library.LockFilePath(homeDir), lf); err != nil {
		t.Fatalf("SaveLockFile() error = %v", err)
	}
}

func TestEditLocalWithoutSourcePathUpdatesHash(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t0 := time.Date(2026, 3, 16, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)

	seedStoreSkillWithEntry(t, homeDir, "local-nosrc", schema.LockEntry{
		Kind:        schema.KindLocal,
		InstalledAt: t0.Format(time.RFC3339),
		UpdatedAt:   t0.Format(time.RFC3339),
	})

	appendScript := writeEditorScript(t, "#!/bin/sh\nprintf '\\nUpdated.\\n' >> \"$1\"\n")

	res, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "local-nosrc",
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: appendScript}[k] },
		Now:       func() time.Time { return t1 },
	})
	if err != nil {
		t.Fatalf("Edit(local-nosrc) error = %v", err)
	}

	if !res.Changed || !res.HashUpdated {
		t.Fatalf("expected Changed=true HashUpdated=true for local without sourcePath, got %+v", res)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	if lf.Skills["local-nosrc"].UpdatedAt != t1.Format(time.RFC3339) {
		t.Fatalf("expected updatedAt=%q, got %q", t1.Format(time.RFC3339), lf.Skills["local-nosrc"].UpdatedAt)
	}
}

func TestEditLinkedDanglingNonZeroAndSymlinkEscape(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	extDir := filepath.Join(t.TempDir(), testSkillLinkedEdit)
	writeExternalSkill(t, extDir, testSkillLinkedEdit, "Linked edit skill.")

	if _, err := library.Link(t.Context(), library.LinkOptions{
		HomeDir:    homeDir,
		SourcePath: extDir,
	}); err != nil {
		t.Fatalf("Link() error = %v", err)
	}

	noopScript := writeEditorScript(t, "#!/bin/sh\nexit 0\n")
	failScript := writeEditorScript(t, "#!/bin/sh\nexit 1\n")

	// 1. Valid linked skill always reports Changed=true (post-edit summary) and never adds ContentHash.
	res, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     testSkillLinkedEdit,
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] },
	})
	if err != nil || !res.Changed || res.HashUpdated {
		t.Fatalf("Edit(linked-edit) = %+v, %v", res, err)
	}

	// 2. Non-zero editor exit returns *EditorExitError.
	_, err = library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     testSkillLinkedEdit,
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: failScript}[k] },
	})
	if _, ok := errors.AsType[*library.EditorExitError](err); !ok {
		t.Fatalf("expected *EditorExitError, got %v", err)
	}

	// 3. Symlink inside skill directory pointing outside is rejected by os.Root (both with and without --create).
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatalf("WriteFile(outsideFile) error = %v", err)
	}

	if err := os.Symlink(outsideFile, filepath.Join(extDir, "escape.md")); err != nil {
		t.Fatalf("Symlink() error = %v", err)
	}

	for _, create := range []bool{false, true} {
		_, err = library.Edit(t.Context(), library.EditOptions{
			HomeDir:   homeDir,
			Skill:     testSkillLinkedEdit,
			RelPath:   "escape.md",
			Create:    create,
			LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] },
		})
		if _, ok := errors.AsType[*library.EditPathError](err); !ok {
			t.Fatalf("expected *EditPathError for symlink escape (create=%v), got %v", create, err)
		}
	}

	// 4. Dangling linked target returns *DanglingLinkError.
	if err := os.RemoveAll(extDir); err != nil {
		t.Fatalf("RemoveAll(extDir) error = %v", err)
	}

	_, err = library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     testSkillLinkedEdit,
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] },
	})
	if _, ok := errors.AsType[*library.DanglingLinkError](err); !ok {
		t.Fatalf("expected *DanglingLinkError, got %v", err)
	}
}

func TestEditConcurrentHashUpdateRace(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	t0 := time.Date(2026, 3, 16, 10, 0, 0, 0, time.UTC)

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "hash-race",
		Now:     func() time.Time { return t0 },
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	noopScript := writeEditorScript(t, "#!/bin/sh\nexit 0\n")

	_, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "hash-race",
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] },
		BeforeRelockHook: func() error {
			lf, loadErr := schema.LoadLockFile(library.LockFilePath(homeDir))
			if loadErr != nil {
				return loadErr
			}

			entry := lf.Skills["hash-race"]
			entry.UpdatedAt = t0.Add(time.Minute).Format(time.RFC3339)
			lf.Skills["hash-race"] = entry

			return schema.SaveLockFile(library.LockFilePath(homeDir), lf)
		},
	})
	if _, ok := errors.AsType[*library.ConcurrentEditError](err); !ok {
		t.Fatalf("expected *ConcurrentEditError when updatedAt changed concurrently, got %v", err)
	}
}

func TestEditDryRunSymlinkParentEscapeAndInRootCanonicalization(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "sym-dry",
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	skillDir := library.SkillStorePath(homeDir, "sym-dry")
	outsideDir := t.TempDir()

	// Escaping symlinked parent directory under --create --dry-run must be rejected.
	if err := os.Symlink(outsideDir, filepath.Join(skillDir, "outlink")); err != nil {
		t.Fatalf("Symlink(outlink) error = %v", err)
	}

	envFn := func(k string) string { return map[string]string{testEnvArsEditor: "echo"}[k] }

	_, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "sym-dry",
		RelPath:   "outlink/new.md",
		Create:    true,
		DryRun:    true,
		LookupEnv: envFn,
	})
	if _, ok := errors.AsType[*library.EditPathError](err); !ok {
		t.Fatalf("expected *EditPathError for escaping parent symlink under --create --dry-run, got %v", err)
	}

	// Existing in-root symlink under --create --dry-run must resolve to canonical SKILL.md path.
	if err := os.Symlink("SKILL.md", filepath.Join(skillDir, "alias.md")); err != nil {
		t.Fatalf("Symlink(alias.md) error = %v", err)
	}

	res, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "sym-dry",
		RelPath:   "alias.md",
		Create:    true,
		DryRun:    true,
		LookupEnv: envFn,
	})
	if err != nil {
		t.Fatalf("Edit(--create --dry-run alias.md) error = %v", err)
	}

	if filepath.Base(res.TargetPath) != "SKILL.md" {
		t.Fatalf("expected canonical SKILL.md path for in-root symlink, got %q", res.TargetPath)
	}
}

func TestEditInvalidLintMetricsAndConcurrentTypeReplacement(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "lint-edit",
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	// Editor corrupts frontmatter -> post-edit LintErrors must be > 0.
	corruptScript := writeEditorScript(t, "#!/bin/sh\nprintf 'no frontmatter\\n' > \"$1\"\n")

	res, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "lint-edit",
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: corruptScript}[k] },
	})
	if err != nil {
		t.Fatalf("Edit(corrupt) error = %v", err)
	}

	if !res.Changed || res.LintErrors == 0 {
		t.Fatalf("expected Changed=true and LintErrors>0, got %+v", res)
	}

	// Concurrent replacement of store directory with a symlink must return *ConcurrentEditError.
	noopScript := writeEditorScript(t, "#!/bin/sh\nexit 0\n")
	altDir := filepath.Join(t.TempDir(), "lint-edit")
	writeExternalSkill(t, altDir, "lint-edit", "External replacement.")

	_, err = library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "lint-edit",
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] },
		BeforeRelockHook: func() error {
			storePath := library.SkillStorePath(homeDir, "lint-edit")
			if rmErr := os.RemoveAll(storePath); rmErr != nil {
				return rmErr
			}

			return os.Symlink(altDir, storePath)
		},
	})
	if _, ok := errors.AsType[*library.ConcurrentEditError](err); !ok {
		t.Fatalf("expected *ConcurrentEditError on dir->symlink replacement, got %v", err)
	}
}

func TestEditTrailingDotAndDotDotRejected(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	if _, err := library.New(t.Context(), library.NewOptions{
		HomeDir: homeDir,
		Name:    "dot-skill",
	}); err != nil {
		t.Fatalf("New() error = %v", err)
	}

	noopScript := writeEditorScript(t, "#!/bin/sh\nexit 0\n")
	envFn := func(k string) string { return map[string]string{testEnvArsEditor: noopScript}[k] }

	for _, badRel := range []string{"SKILL.md/.", "newfile/.", "sub/newfile/.."} {
		for _, dryRun := range []bool{true, false} {
			_, err := library.Edit(t.Context(), library.EditOptions{
				HomeDir:   homeDir,
				Skill:     "dot-skill",
				RelPath:   badRel,
				Create:    dryRun,
				DryRun:    dryRun,
				LookupEnv: envFn,
			})
			if _, ok := errors.AsType[*library.EditPathError](err); !ok {
				t.Fatalf("Edit(rel=%q, dryRun=%v) expected *EditPathError, got %v", badRel, dryRun, err)
			}
		}
	}
}

func TestEditConcurrentLockEntryCreation(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	skillDir := library.SkillStorePath(homeDir, "untracked")

	if err := os.MkdirAll(skillDir, 0o750); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	writeExternalSkill(t, skillDir, "untracked", "Untracked skill.")

	editScript := writeEditorScript(t, "#!/bin/sh\nprintf '\\nUpdated.\\n' >> \"$1\"\n")

	_, err := library.Edit(t.Context(), library.EditOptions{
		HomeDir:   homeDir,
		Skill:     "untracked",
		LookupEnv: func(k string) string { return map[string]string{testEnvArsEditor: editScript}[k] },
		BeforeRelockHook: func() error {
			lf, loadErr := schema.LoadLockFile(library.LockFilePath(homeDir))
			if loadErr != nil {
				return loadErr
			}

			lf.Skills["untracked"] = schema.LockEntry{
				Kind:        schema.KindAuthored,
				ContentHash: "sha256:concurrent",
				InstalledAt: "2026-04-21T09:00:00Z",
				UpdatedAt:   "2026-04-21T09:00:00Z",
			}

			return schema.SaveLockFile(library.LockFilePath(homeDir), lf)
		},
	})
	if _, ok := errors.AsType[*library.ConcurrentEditError](err); !ok {
		t.Fatalf("expected *ConcurrentEditError when lock entry is created concurrently, got %v", err)
	}

	lf, err := schema.LoadLockFile(library.LockFilePath(homeDir))
	if err != nil {
		t.Fatalf("LoadLockFile() error = %v", err)
	}

	if lf.Skills["untracked"].ContentHash != "sha256:concurrent" {
		t.Fatalf("concurrent lock entry was overwritten: got %q", lf.Skills["untracked"].ContentHash)
	}
}
