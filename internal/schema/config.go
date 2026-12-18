// Typed overlay and sparse JSON persistence for ~/.ars/config.json.
//
// Pointer fields distinguish unset values (which inherit built-in defaults and
// are omitted on save) from explicit user overrides. Unknown keys are retained
// at top level and within nested tokenBudget/lint objects across round-trips.

package schema

import (
	"ars/internal/naming"
	"encoding/json/jsontext"
	"fmt"
	"math"
)

// TokenBudgetConfig holds optional token-budget overrides in config.json.
type TokenBudgetConfig struct {
	MaxMetadataTokens *int

	// extra preserves unknown keys inside the tokenBudget object across saves.
	extra map[string]jsontext.Value
}

// IsEmpty reports whether no known or unknown fields are set. Returning false
// when extra is non-empty prevents SaveConfig from pruning a parent object
// that still holds forward-compatible keys.
func (t *TokenBudgetConfig) IsEmpty() bool {
	if t == nil {
		return true
	}

	return t.MaxMetadataTokens == nil && len(t.extra) == 0
}

// LintConfig holds optional lint overrides in config.json.
type LintConfig struct {
	MaxDescriptionChars *int
	MaxBodyLines        *int
	OverlapThreshold    *float64
	IgnoreRules         *[]string

	// extra preserves unknown keys inside the lint object across saves.
	extra map[string]jsontext.Value
}

// IsEmpty reports whether no known or unknown fields are set. Returning false
// when extra is non-empty prevents SaveConfig from pruning a parent object
// that still holds forward-compatible keys.
func (l *LintConfig) IsEmpty() bool {
	if l == nil {
		return true
	}

	return l.MaxDescriptionChars == nil &&
		l.MaxBodyLines == nil &&
		l.OverlapThreshold == nil &&
		l.IgnoreRules == nil &&
		len(l.extra) == 0
}

// Config represents ~/.ars/config.json with sparse overrides and unknown-key
// preservation. Nil pointer fields denote unset overrides that inherit built-in
// defaults and are omitted when saving.
type Config struct {
	SchemaVersion  int
	DefaultTargets *[]string
	IgnoreMode     *string
	Editor         *string
	TokenBudget    *TokenBudgetConfig
	Lint           *LintConfig
	Profiles       map[string][]string

	// extra preserves unknown top-level keys; hasMigration/migratedFrom record
	// a load-time schemaVersion < CurrentSchemaVersion so SaveConfig backs up
	// the pre-migration file before rewriting.
	extra map[string]jsontext.Value
}

// NewConfig returns an empty v1 Config with no overrides materialized.
func NewConfig() *Config {
	return &Config{
		SchemaVersion: CurrentSchemaVersion,
		extra:         map[string]jsontext.Value{},
	}
}

// LoadConfig reads and parses ~/.ars/config.json. A missing file is not an
// error and returns an empty default Config without creating any file.
func LoadConfig(path string) (*Config, error) {
	obj, _, exists, err := loadOptionalJSONDocument(path, "config")
	if err != nil {
		return nil, err
	}

	cfg := NewConfig()
	if !exists {
		return cfg, nil
	}

	if err := decodeConfigFields(path, obj, cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

// decodeConfigFields overlays all top-level JSON fields from obj onto cfg.
func decodeConfigFields(path string, obj map[string]jsontext.Value, cfg *Config) error {
	for key, raw := range obj {
		if err := decodeConfigField(path, key, raw, cfg); err != nil {
			return err
		}
	}

	return nil
}

// decodeConfigField routes a single top-level config.json key to its typed
// decoder or stores it in cfg.extra if unrecognized.
func decodeConfigField(path, key string, raw jsontext.Value, cfg *Config) error {
	switch key {
	case schemaVersionKey:
		return nil
	case KeyDefaultTargets, KeyIgnoreMode, KeyEditor:
		return decodeConfigScalarField(path, key, raw, cfg)
	case "tokenBudget":
		tb, err := decodeTokenBudgetConfig(path, raw)
		if err != nil {
			return err
		}

		cfg.TokenBudget = tb
	case "lint":
		lc, err := decodeLintConfig(path, raw)
		if err != nil {
			return err
		}

		cfg.Lint = lc
	case profilesFieldKey:
		profiles, err := decodeProfileSkillMap(path, profilesFieldKey, raw)
		if err != nil {
			return err
		}

		cfg.Profiles = profiles
	default:
		cfg.extra[key] = raw
	}

	return nil
}

// decodeConfigScalarField validates and decodes top-level scalar and array
// configuration fields (defaultTargets, ignoreMode, editor).
func decodeConfigScalarField(path, key string, raw jsontext.Value, cfg *Config) error {
	switch key {
	case KeyDefaultTargets:
		targets, err := unmarshalStringSlice(path, key, raw)
		if err != nil {
			return err
		}

		if len(targets) == 0 {
			return fmt.Errorf("%s: %w: %s must contain at least one target path", path, ErrCorruptJSON, key)
		}

		normalized, err := validateTargetPaths(targets)
		if err != nil {
			return fmt.Errorf("%s: %w: %s: %w", path, ErrCorruptJSON, key, err)
		}

		cfg.DefaultTargets = &normalized
	case KeyIgnoreMode:
		var mode string
		if err := unmarshalRawValue(path, key, raw, &mode); err != nil {
			return err
		}

		if !IsValidIgnoreMode(mode) {
			return fmt.Errorf(
				"%s: %w: %s %q must be one of exclude, gitignore, none",
				path,
				ErrCorruptJSON,
				key,
				mode,
			)
		}

		cfg.IgnoreMode = &mode
	case KeyEditor:
		var ed string
		if err := unmarshalRawValue(path, key, raw, &ed); err != nil {
			return err
		}

		cfg.Editor = &ed
	}

	return nil
}

// decodeTokenBudgetConfig decodes the nested tokenBudget object while
// preserving unknown sibling keys.
func decodeTokenBudgetConfig(path string, raw jsontext.Value) (*TokenBudgetConfig, error) {
	obj, err := decodeJSONObject(path+" (tokenBudget)", raw)
	if err != nil {
		return nil, err
	}

	tb := &TokenBudgetConfig{extra: map[string]jsontext.Value{}}

	for key, val := range obj {
		if key == "maxMetadataTokens" {
			n, err := decodePositiveIntField(path, KeyMaxMetadataTokens, val)
			if err != nil {
				return nil, err
			}

			tb.MaxMetadataTokens = &n

			continue
		}

		tb.extra[key] = val
	}

	return tb, nil
}

// decodeLintConfig decodes the nested lint object while preserving unknown
// sibling keys.
func decodeLintConfig(path string, raw jsontext.Value) (*LintConfig, error) {
	obj, err := decodeJSONObject(path+" (lint)", raw)
	if err != nil {
		return nil, err
	}

	lc := &LintConfig{extra: map[string]jsontext.Value{}}

	for key, val := range obj {
		if err := decodeLintField(path, key, val, lc); err != nil {
			return nil, err
		}
	}

	return lc, nil
}

// decodeLintField decodes and validates a single field inside the lint object.
func decodeLintField(path, key string, val jsontext.Value, lc *LintConfig) error {
	switch key {
	case "maxDescriptionChars":
		n, err := decodePositiveIntField(path, KeyMaxDescriptionChars, val)
		if err != nil {
			return err
		}

		lc.MaxDescriptionChars = &n
	case "maxBodyLines":
		n, err := decodePositiveIntField(path, KeyMaxBodyLines, val)
		if err != nil {
			return err
		}

		lc.MaxBodyLines = &n
	case "overlapThreshold":
		f, err := decodeOverlapThresholdField(path, val)
		if err != nil {
			return err
		}

		lc.OverlapThreshold = &f
	case "ignoreRules":
		rules, err := unmarshalStringSlice(path, KeyIgnoreRules, val)
		if err != nil {
			return err
		}

		normalized, err := validateLintRuleIDs(rules)
		if err != nil {
			return fmt.Errorf("%s: %w: %s: %w", path, ErrCorruptJSON, KeyIgnoreRules, err)
		}

		lc.IgnoreRules = &normalized
	default:
		lc.extra[key] = val
	}

	return nil
}

// decodePositiveIntField unmarshals val as a strictly positive (> 0) integer.
func decodePositiveIntField(path, key string, val jsontext.Value) (int, error) {
	var n int
	if err := unmarshalRawValue(path, key, val, &n); err != nil {
		return 0, err
	}

	if n <= 0 {
		return 0, fmt.Errorf("%s: %w: %s must be a positive integer", path, ErrCorruptJSON, key)
	}

	return n, nil
}

// decodeOverlapThresholdField unmarshals val as a finite float in (0, 1].
func decodeOverlapThresholdField(path string, val jsontext.Value) (float64, error) {
	var f float64
	if err := unmarshalRawValue(path, KeyOverlapThreshold, val, &f); err != nil {
		return 0, err
	}

	if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > 1 {
		return 0, fmt.Errorf("%s: %w: %s must be in (0, 1]", path, ErrCorruptJSON, KeyOverlapThreshold)
	}

	return f, nil
}

// SaveConfig writes cfg atomically to path with mode 0600, preserving unknown
// keys, omitting unconfigured defaults, and pruning empty parent objects.
func SaveConfig(path string, cfg *Config) error {
	if cfg == nil {
		cfg = NewConfig()
	}

	obj, err := encodeConfigMap(cfg)
	if err != nil {
		return err
	}

	return saveLibraryJSONDocument(
		path,
		"config",
		cfg.SchemaVersion,
		obj,
	)
}

// encodeConfigMap builds the raw JSON map for cfg, starting from preserved
// unknown keys and overlaying only explicitly configured fields.
func encodeConfigMap(cfg *Config) (map[string]jsontext.Value, error) {
	obj := cloneExtraMap(cfg.extra)

	if err := setRawField(obj, schemaVersionKey, CurrentSchemaVersion); err != nil {
		return nil, err
	}

	if err := encodeConfigScalars(obj, cfg); err != nil {
		return nil, err
	}

	// Gate on !IsEmpty() rather than != nil so empty parent objects are pruned
	// while objects that still hold preserved unknown keys are retained.
	if !cfg.TokenBudget.IsEmpty() {
		tbObj, err := encodeTokenBudgetMap(cfg.TokenBudget)
		if err != nil {
			return nil, err
		}

		if err := setRawField(obj, "tokenBudget", tbObj); err != nil {
			return nil, err
		}
	}

	if !cfg.Lint.IsEmpty() {
		lintObj, err := encodeLintMap(cfg.Lint)
		if err != nil {
			return nil, err
		}

		if err := setRawField(obj, "lint", lintObj); err != nil {
			return nil, err
		}
	}

	if cfg.Profiles != nil {
		profiles, err := validateProfileMap(cfg.Profiles)
		if err != nil {
			return nil, err
		}

		if err := setRawField(obj, profilesFieldKey, profiles); err != nil {
			return nil, err
		}
	}

	return obj, nil
}

// encodeConfigScalars validates and encodes non-nil top-level scalar/array
// overrides into obj.
func encodeConfigScalars(obj map[string]jsontext.Value, cfg *Config) error {
	if cfg.DefaultTargets != nil {
		normTargets, err := validateConfigTargetPaths(*cfg.DefaultTargets)
		if err != nil {
			return err
		}

		if err := setRawField(obj, KeyDefaultTargets, normTargets); err != nil {
			return err
		}
	}

	if cfg.IgnoreMode != nil {
		if !IsValidIgnoreMode(*cfg.IgnoreMode) {
			return fmt.Errorf("%w: invalid %s %q", ErrInvalidConfigVal, KeyIgnoreMode, *cfg.IgnoreMode)
		}

		if err := setRawField(obj, KeyIgnoreMode, *cfg.IgnoreMode); err != nil {
			return err
		}
	}

	if cfg.Editor != nil {
		if err := setRawField(obj, KeyEditor, *cfg.Editor); err != nil {
			return err
		}
	}

	return nil
}

// validateConfigTargetPaths ensures defaultTargets is non-empty and every
// entry is a valid normalized relative target path.
func validateConfigTargetPaths(targets []string) ([]string, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("%w: %s must contain at least one target path", ErrInvalidConfigVal, KeyDefaultTargets)
	}

	return validateTargetPaths(targets)
}

// validateProfileMap validates profile names and their member skill names,
// returning a normalized sorted/deduplicated copy.
func validateProfileMap(src map[string][]string) (map[string][]string, error) {
	out := make(map[string][]string, len(src))
	for _, name := range sortedMapKeys(src) {
		if err := naming.ValidateProfileName(name); err != nil {
			return nil, fmt.Errorf("%w: invalid profile name %q: %w", ErrInvalidConfigVal, name, err)
		}

		skills := src[name]
		for _, skill := range skills {
			if err := naming.ValidateSkillName(skill); err != nil {
				return nil, fmt.Errorf("%w: invalid skill name %q in profile %q: %w", ErrInvalidConfigVal, skill, name, err)
			}
		}

		out[name] = normalizeSortedUnique(skills)
	}

	return out, nil
}

// encodeTokenBudgetMap validates and serializes tb while preserving its
// unknown sibling keys.
func encodeTokenBudgetMap(tb *TokenBudgetConfig) (map[string]jsontext.Value, error) {
	obj := cloneExtraMap(tb.extra)

	if tb.MaxMetadataTokens != nil {
		if *tb.MaxMetadataTokens <= 0 {
			return nil, fmt.Errorf("%w: %s must be a positive integer", ErrInvalidConfigVal, KeyMaxMetadataTokens)
		}

		if err := setRawField(obj, "maxMetadataTokens", *tb.MaxMetadataTokens); err != nil {
			return nil, err
		}
	}

	return obj, nil
}

// encodeLintMap validates and serializes lc while preserving its unknown
// sibling keys and sorting/deduplicating ignoreRules.
func encodeLintMap(lc *LintConfig) (map[string]jsontext.Value, error) {
	obj := cloneExtraMap(lc.extra)

	if err := encodeLintPositiveInt(obj, "maxDescriptionChars", KeyMaxDescriptionChars, lc.MaxDescriptionChars); err != nil {
		return nil, err
	}

	if err := encodeLintPositiveInt(obj, "maxBodyLines", KeyMaxBodyLines, lc.MaxBodyLines); err != nil {
		return nil, err
	}

	if lc.OverlapThreshold != nil {
		f := *lc.OverlapThreshold
		if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > 1 {
			return nil, fmt.Errorf("%w: %s must be in (0, 1]", ErrInvalidConfigVal, KeyOverlapThreshold)
		}

		if err := setRawField(obj, "overlapThreshold", f); err != nil {
			return nil, err
		}
	}

	if lc.IgnoreRules != nil {
		for _, rule := range *lc.IgnoreRules {
			if !naming.IsValidLintRuleID(rule) {
				return nil, fmt.Errorf("%w: unknown lint rule %q", ErrInvalidConfigVal, rule)
			}
		}

		if err := setRawField(obj, "ignoreRules", normalizeSortedUnique(*lc.IgnoreRules)); err != nil {
			return nil, err
		}
	}

	return obj, nil
}

func encodeLintPositiveInt(obj map[string]jsontext.Value, field, key string, val *int) error {
	if val == nil {
		return nil
	}

	if *val <= 0 {
		return fmt.Errorf("%w: %s must be a positive integer", ErrInvalidConfigVal, key)
	}

	return setRawField(obj, field, *val)
}
