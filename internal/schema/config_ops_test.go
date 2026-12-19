// Tests for config key resolution, environment variable precedence, array
// input parsing, validation, and set/add/remove/unset operations.

package schema

import (
	"errors"
	"slices"
	"testing"

	"github.com/not-lucky/ars/internal/naming"
)

const testEditorNvim = "nvim"

func TestResolveAllConfigDefaults(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()
	all := ResolveAllConfigValues(cfg, func(string) string { return "" })

	if len(all) != 8 {
		t.Fatalf("len(ResolveAllConfigValues) = %d, want 8", len(all))
	}

	for _, item := range all {
		if item.Source != SourceDefault {
			t.Errorf("key %q source = %q, want %q", item.Key, item.Source, SourceDefault)
		}
	}
}

func TestResolveEditorPrecedence(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()
	envVisual := func(k string) string {
		if k == "VISUAL" {
			return testEditorNvim
		}

		if k == "EDITOR" {
			return "vi"
		}

		return ""
	}

	got, err := ResolveConfigValue(cfg, KeyEditor, envVisual)
	if err != nil || got.Value != testEditorNvim || got.Source != SourceEnv {
		t.Fatalf("VISUAL fallback = (%+v, %v), want nvim/env", got, err)
	}

	cfg.Editor = new("code --wait")

	got, err = ResolveConfigValue(cfg, KeyEditor, envVisual)
	if err != nil || got.Value != "code --wait" || got.Source != SourceConfig {
		t.Fatalf("config editor = (%+v, %v), want code --wait/config", got, err)
	}

	envArs := func(k string) string {
		if k == "ARS_EDITOR" {
			return "hx"
		}

		return envVisual(k)
	}

	got, err = ResolveConfigValue(cfg, KeyEditor, envArs)
	if err != nil || got.Value != "hx" || got.Source != SourceEnv {
		t.Fatalf("ARS_EDITOR override = (%+v, %v), want hx/env", got, err)
	}
}

func TestConfigSetUnsetAndParentPruning(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()

	changed, err := SetConfigKey(cfg, KeyMaxBodyLines, "250")
	if err != nil || !changed {
		t.Fatalf("SetConfigKey(maxBodyLines) = (%v, %v)", changed, err)
	}

	if cfg.Lint == nil || cfg.Lint.MaxBodyLines == nil || *cfg.Lint.MaxBodyLines != 250 {
		t.Fatalf("unexpected lint config: %+v", cfg.Lint)
	}

	if changed, err := UnsetConfigKey(cfg, KeyMaxBodyLines); err != nil || !changed || cfg.Lint != nil {
		t.Fatalf("UnsetConfigKey(maxBodyLines) = (%v, %v, lint=%+v)", changed, err, cfg.Lint)
	}

	if changed, err := UnsetConfigKey(cfg, KeyMaxBodyLines); err != nil || changed {
		t.Fatalf("second UnsetConfigKey = (%v, %v), want (false, nil)", changed, err)
	}
}

func TestConfigTokenBudgetParentPruning(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()

	if _, err := SetConfigKey(cfg, KeyMaxMetadataTokens, "6000"); err != nil {
		t.Fatalf("SetConfigKey(maxMetadataTokens): %v", err)
	}

	if _, err := UnsetConfigKey(cfg, KeyMaxMetadataTokens); err != nil || cfg.TokenBudget != nil {
		t.Fatalf("UnsetConfigKey(maxMetadataTokens) err=%v, tb=%+v", err, cfg.TokenBudget)
	}
}

func TestConfigAddRemoveArraySemantics(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()

	added, err := AddConfigKey(cfg, KeyDefaultTargets, []string{"./" + testTargetCursor + "/"})
	if err != nil || !slices.Equal(added, []string{testTargetCursor}) {
		t.Fatalf("AddConfigKey(defaultTargets) = (%v, %v)", added, err)
	}

	wantTargets := []string{DefaultTarget, testTargetCursor}
	if cfg.DefaultTargets == nil || !slices.Equal(*cfg.DefaultTargets, wantTargets) {
		t.Fatalf("DefaultTargets = %v, want %v", cfg.DefaultTargets, wantTargets)
	}

	if added, err := AddConfigKey(cfg, KeyDefaultTargets, []string{testTargetCursor}); err != nil || len(added) != 0 {
		t.Fatalf("idempotent AddConfigKey = (%v, %v), want ([], nil)", added, err)
	}

	if removed, err := RemoveConfigKey(cfg, KeyDefaultTargets, []string{DefaultTarget}); err != nil || !slices.Equal(removed, []string{DefaultTarget}) {
		t.Fatalf("RemoveConfigKey = (%v, %v)", removed, err)
	}

	if _, err := RemoveConfigKey(cfg, KeyDefaultTargets, []string{testTargetCursor}); !errors.Is(err, ErrLastDefaultTarget) {
		t.Fatalf("remove last defaultTargets err = %v, want ErrLastDefaultTarget", err)
	}
}

func TestConfigIgnoreRulesAddRemovePrunesParent(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()
	allRules := naming.AllLintRuleIDs()

	if _, err := AddConfigKey(cfg, KeyIgnoreRules, allRules); err != nil {
		t.Fatalf("AddConfigKey(all lint rules): %v", err)
	}

	if removed, err := RemoveConfigKey(cfg, KeyIgnoreRules, allRules); err != nil || len(removed) != len(allRules) || cfg.Lint != nil {
		t.Fatalf("RemoveConfigKey(all lint rules) = (%d, %v, lint=%+v)", len(removed), err, cfg.Lint)
	}
}

func TestConfigValidationErrors(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()

	cases := []struct {
		name    string
		key     string
		val     string
		wantErr error
	}{
		{name: "profiles key", key: profilesFieldKey, val: "x", wantErr: ErrProfilesConfigKey},
		{name: "profiles nested", key: "profiles.go", val: "x", wantErr: ErrProfilesConfigKey},
		{name: "unknown key", key: "doesNotExist", val: "x", wantErr: ErrUnknownConfigKey},
		{name: "bad ignoreMode", key: KeyIgnoreMode, val: "invalid", wantErr: ErrInvalidConfigVal},
		{name: "zero maxMetadataTokens", key: KeyMaxMetadataTokens, val: "0", wantErr: ErrInvalidConfigVal},
		{name: "neg maxBodyLines", key: KeyMaxBodyLines, val: "-5", wantErr: ErrInvalidConfigVal},
		{name: "zero overlap", key: KeyOverlapThreshold, val: "0", wantErr: ErrInvalidConfigVal},
		{name: "gt1 overlap", key: KeyOverlapThreshold, val: "1.1", wantErr: ErrInvalidConfigVal},
		{name: "nan overlap", key: KeyOverlapThreshold, val: "NaN", wantErr: ErrInvalidConfigVal},
		{name: "bad lint rule", key: KeyIgnoreRules, val: "not-a-rule", wantErr: ErrInvalidConfigVal},
		{name: "empty defaultTargets", key: KeyDefaultTargets, val: "[]", wantErr: ErrInvalidConfigVal},
		{name: "traversal target", key: KeyDefaultTargets, val: "../escape", wantErr: ErrInvalidConfigVal},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := SetConfigKey(cfg, tc.key, tc.val); !errors.Is(err, tc.wantErr) {
				t.Fatalf("SetConfigKey(%q, %q) err = %v, want %v", tc.key, tc.val, err, tc.wantErr)
			}
		})
	}

	if _, err := AddConfigKey(cfg, KeyIgnoreMode, []string{IgnoreModeExclude}); !errors.Is(err, ErrNonArrayConfigKey) {
		t.Fatalf("AddConfigKey non-array err = %v, want ErrNonArrayConfigKey", err)
	}
}

func TestResolveEditorEmptyConfigFallsBackToVisual(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()
	cfg.Editor = new("")

	envVisual := func(k string) string {
		if k == "VISUAL" {
			return testEditorNvim
		}

		return ""
	}

	got, err := ResolveConfigValue(cfg, KeyEditor, envVisual)
	if err != nil || got.Value != testEditorNvim || got.Source != SourceEnv {
		t.Fatalf("empty config.editor fallback = (%+v, %v), want nvim/env", got, err)
	}
}

func TestConfigMutatorsRejectNilConfig(t *testing.T) {
	t.Parallel()

	if _, err := SetConfigKey(nil, KeyIgnoreMode, IgnoreModeExclude); err == nil {
		t.Fatal("expected error for SetConfigKey(nil, ...)")
	}

	if _, err := AddConfigKey(nil, KeyDefaultTargets, []string{testTargetCursor}); err == nil {
		t.Fatal("expected error for AddConfigKey(nil, ...)")
	}

	if _, err := RemoveConfigKey(nil, KeyDefaultTargets, []string{testTargetCursor}); err == nil {
		t.Fatal("expected error for RemoveConfigKey(nil, ...)")
	}

	if _, err := UnsetConfigKey(nil, KeyIgnoreMode); err == nil {
		t.Fatal("expected error for UnsetConfigKey(nil, ...)")
	}
}

func TestConfigEdgeValuesAndUnknownLintRuleSuggestions(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()

	if _, err := SetConfigKey(cfg, KeyOverlapThreshold, "1.0"); err != nil {
		t.Fatalf("SetConfigKey(overlapThreshold=1.0): %v", err)
	}

	if _, err := SetConfigKey(cfg, KeyOverlapThreshold, "+Inf"); !errors.Is(err, ErrInvalidConfigVal) {
		t.Fatalf("SetConfigKey(overlapThreshold=+Inf) err = %v, want ErrInvalidConfigVal", err)
	}

	if _, err := SetConfigKey(cfg, KeyDefaultTargets, `["./`+testTargetCursor+`/","`+DefaultTarget+`"]`); err != nil {
		t.Fatalf("SetConfigKey(JSON defaultTargets): %v", err)
	}

	_, err := SetConfigKey(cfg, KeyIgnoreRules, "body-too-lon")
	ruleErr, ok := errors.AsType[*UnknownLintRuleError](err)

	if !ok || !slices.Contains(ruleErr.Suggestions, "body-too-long") {
		t.Fatalf("expected UnknownLintRuleError suggesting body-too-long, got %v", err)
	}
}

func TestConfigOpsSparseUnsetsAndEdgeCases(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()

	// Setting editor to "" on unset config is a no-op; setting after non-empty unsets it.
	if changed, err := SetConfigKey(cfg, KeyEditor, ""); err != nil || changed {
		t.Fatalf("SetConfigKey(editor, empty) on unset = (%v, %v), want (false, nil)", changed, err)
	}

	if changed, err := SetConfigKey(cfg, KeyEditor, "vim"); err != nil || !changed {
		t.Fatalf("SetConfigKey(editor, vim) = (%v, %v)", changed, err)
	}

	if changed, err := SetConfigKey(cfg, KeyEditor, ""); err != nil || !changed || cfg.Editor != nil {
		t.Fatalf("SetConfigKey(editor, empty) = (%v, %v, %v), want (true, nil, nil)", changed, err, cfg.Editor)
	}

	// Setting ignoreRules to "" or "[]" unsets and prunes empty lint object.
	if _, err := SetConfigKey(cfg, KeyIgnoreRules, "description-length"); err != nil {
		t.Fatalf("SetConfigKey(ignoreRules): %v", err)
	}

	if changed, err := SetConfigKey(cfg, KeyIgnoreRules, "[]"); err != nil || !changed || cfg.Lint != nil {
		t.Fatalf("SetConfigKey(ignoreRules, []) = (%v, %v, lint=%v), want (true, nil, nil)", changed, err, cfg.Lint)
	}
}

func TestConfigOpsUnsetAllKeysAndEditorFallback(t *testing.T) {
	t.Parallel()

	cfg := NewConfig()

	// ParseArrayInput rejects JSON arrays containing null elements.
	if _, err := ParseArrayInput(`["a", null]`); !errors.Is(err, ErrInvalidConfigVal) {
		t.Fatalf("ParseArrayInput with null err = %v, want ErrInvalidConfigVal", err)
	}

	// Set and unset all remaining keys including lint.maxDescriptionChars.
	if _, err := SetConfigKey(cfg, KeyMaxDescriptionChars, "512"); err != nil {
		t.Fatalf("SetConfigKey(maxDescriptionChars): %v", err)
	}

	if _, err := SetConfigKey(cfg, KeyMaxMetadataTokens, "2048"); err != nil {
		t.Fatalf("SetConfigKey(maxMetadataTokens): %v", err)
	}

	for _, key := range AllConfigKeys() {
		if _, err := UnsetConfigKey(cfg, key); err != nil {
			t.Fatalf("UnsetConfigKey(%s): %v", key, err)
		}
	}

	if cfg.TokenBudget != nil || cfg.Lint != nil {
		t.Fatalf("expected pruned parents after unsetting all keys: tb=%v lint=%v", cfg.TokenBudget, cfg.Lint)
	}

	// $EDITOR fallback when VISUAL and ARS_EDITOR are unset.
	envEditor := func(k string) string {
		if k == "EDITOR" {
			return "nano"
		}

		return ""
	}

	got, err := ResolveConfigValue(cfg, KeyEditor, envEditor)
	if err != nil || got.Value != "nano" || got.Source != SourceEnv {
		t.Fatalf("EDITOR fallback = (%+v, %v), want nano/env", got, err)
	}
}
