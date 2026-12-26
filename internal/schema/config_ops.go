// Configuration key registry, effective-value resolution (with environment
// variable precedence), CLI array parsing, validation, and sparse mutation
// helpers (set, add, remove, unset) for ~/.ars/config.json.

package schema

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/not-lucky/ars/internal/naming"
)

// Built-in default values for global configuration keys.
const (
	DefaultTarget              = ".agents/skills"
	DefaultIgnoreMode          = "exclude"
	DefaultEditor              = ""
	DefaultMaxMetadataTokens   = 4000
	DefaultMaxDescriptionChars = 1024
	DefaultMaxBodyLines        = 500
	DefaultOverlapThreshold    = 0.6
)

// Supported config keys.
const (
	KeyDefaultTargets      = "defaultTargets"
	KeyIgnoreMode          = "ignoreMode"
	KeyEditor              = "editor"
	KeyMaxMetadataTokens   = "tokenBudget.maxMetadataTokens"
	KeyMaxDescriptionChars = "lint.maxDescriptionChars"
	KeyMaxBodyLines        = "lint.maxBodyLines"
	KeyOverlapThreshold    = "lint.overlapThreshold"
	KeyIgnoreRules         = "lint.ignoreRules"
)

// Supported ignoreMode values.
const (
	IgnoreModeExclude   = "exclude"
	IgnoreModeGitignore = "gitignore"
	IgnoreModeNone      = "none"
)

// ConfigValueSource identifies where an effective config value originated.
type ConfigValueSource string

// Valid ConfigValueSource values.
const (
	SourceEnv     ConfigValueSource = "env"
	SourceProject ConfigValueSource = "project"
	SourceConfig  ConfigValueSource = "config"
	SourceDefault ConfigValueSource = "default"
)

// Sentinel errors returned by config operations for caller classification.
var (
	ErrUnknownConfigKey  = errors.New("unknown config key")
	ErrProfilesConfigKey = errors.New("profiles is managed via profile commands")
	ErrNonArrayConfigKey = errors.New("config key is not an array")
	ErrInvalidConfigVal  = errors.New("invalid config value")
	ErrLastDefaultTarget = errors.New("cannot remove the last defaultTargets entry")
)

// UnknownLintRuleError is returned when lint.ignoreRules contains an unknown
// rule ID, carrying fuzzy-matched rule ID suggestions.
type UnknownLintRuleError struct {
	Rule        string
	Suggestions []string
}

// Error implements the error interface.
func (e *UnknownLintRuleError) Error() string {
	return fmt.Sprintf("unknown lint rule %q", e.Rule)
}

// Unwrap returns ErrInvalidConfigVal for errors.Is matching.
func (*UnknownLintRuleError) Unwrap() error {
	return ErrInvalidConfigVal
}

// ResolvedConfigValue pairs a config key with its effective value and origin.
type ResolvedConfigValue struct {
	Key    string
	Value  any
	Source ConfigValueSource
}

// allConfigKeys lists all 8 supported global config keys in lexicographical
// order of their JSON key strings (not Go constant names) so
// ResolveAllConfigValues produces deterministic output.
var allConfigKeys = []string{
	KeyDefaultTargets,
	KeyEditor,
	KeyIgnoreMode,
	KeyIgnoreRules,
	KeyMaxBodyLines,
	KeyMaxDescriptionChars,
	KeyOverlapThreshold,
	KeyMaxMetadataTokens,
}

// trackedEnvVars lists the environment variables reported as active overrides
// by EnvOverrides and `ars config list`.
var trackedEnvVars = []string{
	"ARS_HOME",
	"ARS_GIT_TIMEOUT",
	"ARS_EDITOR",
	"ARS_SKILLS_SH_URL",
	"ARS_HTTP_TIMEOUT",
	"NO_COLOR",
}

// AllConfigKeys returns a copy of the canonical sorted list of all 8 supported
// global configuration keys.
func AllConfigKeys() []string {
	return slices.Clone(allConfigKeys)
}

// IsValidConfigKey reports whether key is one of the 8 supported config keys.
func IsValidConfigKey(key string) bool {
	return slices.Contains(allConfigKeys, key)
}

// IsArrayConfigKey reports whether key accepts array add/rm mutations.
func IsArrayConfigKey(key string) bool {
	return key == KeyDefaultTargets || key == KeyIgnoreRules
}

// IsProfilesKey reports whether key references the profiles table.
func IsProfilesKey(key string) bool {
	return key == profilesFieldKey || strings.HasPrefix(key, profilesFieldKey+".")
}

// IsValidIgnoreMode reports whether mode is one of exclude, gitignore, or none.
func IsValidIgnoreMode(mode string) bool {
	return mode == IgnoreModeExclude || mode == IgnoreModeGitignore || mode == IgnoreModeNone
}

// EnvOverrides returns a non-nil map of active tracked environment variables.
// Only variables with non-empty values are included. A nil getenv disables
// environment lookups and returns an empty map.
func EnvOverrides(getenv func(string) string) map[string]string {
	overrides := map[string]string{}
	if getenv == nil {
		return overrides
	}

	for _, name := range trackedEnvVars {
		if val := getenv(name); val != "" {
			overrides[name] = val
		}
	}

	return overrides
}

// ResolveConfigValue computes the effective value and origin for key using
// env overrides, cfg overrides, and built-in defaults. A nil getenv disables
// environment lookups.
func ResolveConfigValue(cfg *Config, key string, getenv func(string) string) (ResolvedConfigValue, error) {
	if err := checkConfigKey(key); err != nil {
		return ResolvedConfigValue{}, err
	}

	if cfg == nil {
		cfg = NewConfig()
	}

	return resolveKnownConfigValue(cfg, key, getenv), nil
}

// ResolveAllConfigValues returns all 8 effective global config entries in
// canonical sorted key order. A nil getenv disables environment lookups.
func ResolveAllConfigValues(cfg *Config, getenv func(string) string) []ResolvedConfigValue {
	if cfg == nil {
		cfg = NewConfig()
	}

	res := make([]ResolvedConfigValue, 0, len(allConfigKeys))
	for _, key := range allConfigKeys {
		res = append(res, resolveKnownConfigValue(cfg, key, getenv))
	}

	return res
}

// resolveKnownConfigValue resolves a pre-validated config key against env,
// cfg, and built-in defaults.
func resolveKnownConfigValue(cfg *Config, key string, getenv func(string) string) ResolvedConfigValue {
	switch key {
	case KeyDefaultTargets:
		return resolveDefaultTargets(cfg)
	case KeyIgnoreMode:
		return resolveIgnoreMode(cfg)
	case KeyEditor:
		return ResolveEditor(cfg, getenv)
	case KeyMaxMetadataTokens:
		return resolveMaxMetadataTokens(cfg)
	case KeyMaxDescriptionChars:
		return resolveMaxDescriptionChars(cfg)
	case KeyMaxBodyLines:
		return resolveMaxBodyLines(cfg)
	case KeyOverlapThreshold:
		return resolveOverlapThreshold(cfg)
	default:
		return resolveIgnoreRules(cfg)
	}
}

func resolveDefaultTargets(cfg *Config) ResolvedConfigValue {
	if cfg.DefaultTargets != nil {
		return ResolvedConfigValue{
			Key:    KeyDefaultTargets,
			Value:  normalizeSortedUnique(*cfg.DefaultTargets),
			Source: SourceConfig,
		}
	}

	return ResolvedConfigValue{
		Key:    KeyDefaultTargets,
		Value:  []string{DefaultTarget},
		Source: SourceDefault,
	}
}

func resolveIgnoreMode(cfg *Config) ResolvedConfigValue {
	if cfg.IgnoreMode != nil {
		return ResolvedConfigValue{
			Key:    KeyIgnoreMode,
			Value:  *cfg.IgnoreMode,
			Source: SourceConfig,
		}
	}

	return ResolvedConfigValue{
		Key:    KeyIgnoreMode,
		Value:  DefaultIgnoreMode,
		Source: SourceDefault,
	}
}

// ResolveEditor applies the 5-tier editor precedence chain:
// ARS_EDITOR > non-empty cfg.Editor > VISUAL > EDITOR > DefaultEditor ("").
// All candidate values are whitespace-trimmed; an explicit empty or
// whitespace-only cfg.Editor falls through to VISUAL/EDITOR so clearing the
// override restores standard shell editor detection. A nil getenv disables
// environment lookups.
func ResolveEditor(cfg *Config, getenv func(string) string) ResolvedConfigValue {
	if getenv != nil {
		if v := strings.TrimSpace(getenv("ARS_EDITOR")); v != "" {
			return ResolvedConfigValue{Key: KeyEditor, Value: v, Source: SourceEnv}
		}
	}

	if cfg != nil && cfg.Editor != nil {
		if v := strings.TrimSpace(*cfg.Editor); v != "" {
			return ResolvedConfigValue{Key: KeyEditor, Value: v, Source: SourceConfig}
		}
	}

	if getenv != nil {
		if v := strings.TrimSpace(getenv("VISUAL")); v != "" {
			return ResolvedConfigValue{Key: KeyEditor, Value: v, Source: SourceEnv}
		}

		if v := strings.TrimSpace(getenv("EDITOR")); v != "" {
			return ResolvedConfigValue{Key: KeyEditor, Value: v, Source: SourceEnv}
		}
	}

	return ResolvedConfigValue{Key: KeyEditor, Value: DefaultEditor, Source: SourceDefault}
}

func resolveMaxMetadataTokens(cfg *Config) ResolvedConfigValue {
	if cfg.TokenBudget != nil && cfg.TokenBudget.MaxMetadataTokens != nil {
		return ResolvedConfigValue{
			Key:    KeyMaxMetadataTokens,
			Value:  *cfg.TokenBudget.MaxMetadataTokens,
			Source: SourceConfig,
		}
	}

	return ResolvedConfigValue{
		Key:    KeyMaxMetadataTokens,
		Value:  DefaultMaxMetadataTokens,
		Source: SourceDefault,
	}
}

func resolveMaxDescriptionChars(cfg *Config) ResolvedConfigValue {
	if cfg.Lint != nil && cfg.Lint.MaxDescriptionChars != nil {
		return ResolvedConfigValue{
			Key:    KeyMaxDescriptionChars,
			Value:  *cfg.Lint.MaxDescriptionChars,
			Source: SourceConfig,
		}
	}

	return ResolvedConfigValue{
		Key:    KeyMaxDescriptionChars,
		Value:  DefaultMaxDescriptionChars,
		Source: SourceDefault,
	}
}

func resolveMaxBodyLines(cfg *Config) ResolvedConfigValue {
	if cfg.Lint != nil && cfg.Lint.MaxBodyLines != nil {
		return ResolvedConfigValue{
			Key:    KeyMaxBodyLines,
			Value:  *cfg.Lint.MaxBodyLines,
			Source: SourceConfig,
		}
	}

	return ResolvedConfigValue{
		Key:    KeyMaxBodyLines,
		Value:  DefaultMaxBodyLines,
		Source: SourceDefault,
	}
}

func resolveOverlapThreshold(cfg *Config) ResolvedConfigValue {
	if cfg.Lint != nil && cfg.Lint.OverlapThreshold != nil {
		return ResolvedConfigValue{
			Key:    KeyOverlapThreshold,
			Value:  *cfg.Lint.OverlapThreshold,
			Source: SourceConfig,
		}
	}

	return ResolvedConfigValue{
		Key:    KeyOverlapThreshold,
		Value:  DefaultOverlapThreshold,
		Source: SourceDefault,
	}
}

func resolveIgnoreRules(cfg *Config) ResolvedConfigValue {
	if cfg.Lint != nil && cfg.Lint.IgnoreRules != nil {
		return ResolvedConfigValue{
			Key:    KeyIgnoreRules,
			Value:  normalizeSortedUnique(*cfg.Lint.IgnoreRules),
			Source: SourceConfig,
		}
	}

	return ResolvedConfigValue{
		Key:    KeyIgnoreRules,
		Value:  []string{},
		Source: SourceDefault,
	}
}

// ParseArrayInput parses a CLI array value encoded either as a JSON string
// array (starting with '[') or as a comma-separated string. Empty or
// whitespace-only input returns an empty slice.
func ParseArrayInput(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []string{}, nil
	}

	if strings.HasPrefix(trimmed, "[") {
		items, err := unmarshalStringSlice("input", "value", jsontext.Value(trimmed))
		if err != nil {
			return nil, fmt.Errorf("%w: invalid JSON array: %w", ErrInvalidConfigVal, err)
		}

		return items, nil
	}

	out := []string{}

	for part := range strings.SplitSeq(trimmed, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			return nil, fmt.Errorf("%w: empty item in list %q", ErrInvalidConfigVal, raw)
		}

		out = append(out, item)
	}

	return out, nil
}

// ValidateConfigValue checks whether rawValue is syntactically and semantically
// valid for key without mutating any Config.
func ValidateConfigValue(key, rawValue string) error {
	// Delegate to SetConfigKey on a throwaway Config so validation and mutation
	// rules share a single source of truth and can never drift.
	_, err := SetConfigKey(NewConfig(), key, rawValue)

	return err
}

// ValidateArrayValues checks whether all values are valid for an array config
// key without mutating any Config.
func ValidateArrayValues(key string, values []string) error {
	if err := checkArrayConfigKey(key); err != nil {
		return err
	}

	if len(values) == 0 {
		return fmt.Errorf("%w: at least one value is required", ErrInvalidConfigVal)
	}

	if key == KeyDefaultTargets {
		_, err := validateTargetPaths(values)

		return err
	}

	_, err := validateLintRuleIDs(values)

	return err
}

// SetConfigKey validates rawValue and updates key on cfg. It reports whether
// cfg was modified.
func SetConfigKey(cfg *Config, key, rawValue string) (bool, error) {
	if cfg == nil {
		return false, errors.New("config is nil")
	}

	if err := checkConfigKey(key); err != nil {
		return false, err
	}

	switch key {
	case KeyDefaultTargets:
		return setDefaultTargets(cfg, rawValue)
	case KeyIgnoreMode:
		return setIgnoreMode(cfg, rawValue)
	case KeyEditor:
		return setEditor(cfg, rawValue), nil
	case KeyMaxMetadataTokens:
		return setPositiveInt(key, rawValue, func(n int) bool {
			return setTokenBudgetInt(cfg, n)
		})
	case KeyMaxDescriptionChars:
		return setPositiveInt(key, rawValue, func(n int) bool {
			return setLintMaxDesc(cfg, n)
		})
	case KeyMaxBodyLines:
		return setPositiveInt(key, rawValue, func(n int) bool {
			return setLintMaxBody(cfg, n)
		})
	case KeyOverlapThreshold:
		return setOverlapThreshold(cfg, rawValue)
	case KeyIgnoreRules:
		return setIgnoreRules(cfg, rawValue)
	default:
		return false, fmt.Errorf("%w: %q", ErrUnknownConfigKey, key)
	}
}

func setDefaultTargets(cfg *Config, rawValue string) (bool, error) {
	items, err := ParseArrayInput(rawValue)
	if err != nil {
		return false, err
	}

	if len(items) == 0 {
		return false, fmt.Errorf("%w: %s must contain at least one target path", ErrInvalidConfigVal, KeyDefaultTargets)
	}

	normalized, err := validateTargetPaths(items)
	if err != nil {
		return false, err
	}

	changed := cfg.DefaultTargets == nil || !slices.Equal(*cfg.DefaultTargets, normalized)
	cfg.DefaultTargets = &normalized

	return changed, nil
}

func setIgnoreMode(cfg *Config, rawValue string) (bool, error) {
	if !IsValidIgnoreMode(rawValue) {
		return false, fmt.Errorf(
			"%w: ignoreMode %q must be one of exclude, gitignore, none",
			ErrInvalidConfigVal,
			rawValue,
		)
	}

	changed := cfg.IgnoreMode == nil || *cfg.IgnoreMode != rawValue
	cfg.IgnoreMode = new(rawValue)

	return changed, nil
}

// setEditor updates cfg.Editor. Passing "" unsets the pointer rather than
// persisting an empty string so config.json stays sparse.
func setEditor(cfg *Config, rawValue string) bool {
	if rawValue == "" {
		changed := cfg.Editor != nil
		cfg.Editor = nil

		return changed
	}

	changed := cfg.Editor == nil || *cfg.Editor != rawValue
	cfg.Editor = new(rawValue)

	return changed
}

func setPositiveInt(key, rawValue string, apply func(int) bool) (bool, error) {
	n, err := strconv.Atoi(strings.TrimSpace(rawValue))
	if err != nil || n <= 0 {
		return false, fmt.Errorf("%w: %s must be a positive integer (got %q)", ErrInvalidConfigVal, key, rawValue)
	}

	return apply(n), nil
}

func setTokenBudgetInt(cfg *Config, n int) bool {
	if cfg.TokenBudget == nil {
		cfg.TokenBudget = &TokenBudgetConfig{}
	}

	changed := cfg.TokenBudget.MaxMetadataTokens == nil || *cfg.TokenBudget.MaxMetadataTokens != n
	cfg.TokenBudget.MaxMetadataTokens = new(n)

	return changed
}

func setLintMaxDesc(cfg *Config, n int) bool {
	if cfg.Lint == nil {
		cfg.Lint = &LintConfig{}
	}

	changed := cfg.Lint.MaxDescriptionChars == nil || *cfg.Lint.MaxDescriptionChars != n
	cfg.Lint.MaxDescriptionChars = new(n)

	return changed
}

func setLintMaxBody(cfg *Config, n int) bool {
	if cfg.Lint == nil {
		cfg.Lint = &LintConfig{}
	}

	changed := cfg.Lint.MaxBodyLines == nil || *cfg.Lint.MaxBodyLines != n
	cfg.Lint.MaxBodyLines = new(n)

	return changed
}

func setOverlapThreshold(cfg *Config, rawValue string) (bool, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(rawValue), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f > 1 {
		return false, fmt.Errorf(
			"%w: %s must be a number in (0, 1] (got %q)",
			ErrInvalidConfigVal,
			KeyOverlapThreshold,
			rawValue,
		)
	}

	if cfg.Lint == nil {
		cfg.Lint = &LintConfig{}
	}

	changed := cfg.Lint.OverlapThreshold == nil || *cfg.Lint.OverlapThreshold != f
	cfg.Lint.OverlapThreshold = new(f)

	return changed, nil
}

// setIgnoreRules updates cfg.Lint.IgnoreRules. Clearing the list (via "" or
// "[]") unsets the field and prunes cfg.Lint when no other keys remain.
func setIgnoreRules(cfg *Config, rawValue string) (bool, error) {
	items, err := ParseArrayInput(rawValue)
	if err != nil {
		return false, err
	}

	normalized, err := validateLintRuleIDs(items)
	if err != nil {
		return false, err
	}

	if len(normalized) == 0 {
		if cfg.Lint == nil || cfg.Lint.IgnoreRules == nil {
			return false, nil
		}

		cfg.Lint.IgnoreRules = nil
		if cfg.Lint.IsEmpty() {
			cfg.Lint = nil
		}

		return true, nil
	}

	if cfg.Lint == nil {
		cfg.Lint = &LintConfig{}
	}

	changed := cfg.Lint.IgnoreRules == nil || !slices.Equal(*cfg.Lint.IgnoreRules, normalized)
	cfg.Lint.IgnoreRules = &normalized

	return changed, nil
}

// AddConfigKey appends values to an array config key (defaultTargets or
// lint.ignoreRules), seeding from the effective value when unset. It returns
// the newly added items (empty on idempotent no-op).
func AddConfigKey(cfg *Config, key string, values []string) ([]string, error) {
	if cfg == nil {
		return nil, errors.New("config is nil")
	}

	if err := checkArrayConfigKey(key); err != nil {
		return nil, err
	}

	if len(values) == 0 {
		return nil, fmt.Errorf("%w: at least one value is required", ErrInvalidConfigVal)
	}

	switch key {
	case KeyDefaultTargets:
		normalized, err := validateTargetPaths(values)
		if err != nil {
			return nil, err
		}

		// Seed from effectiveDefaultTargets so adding a target when unset
		// preserves the built-in DefaultTarget instead of silently dropping it.
		current := effectiveDefaultTargets(cfg)
		merged, added := mergeArrayItems(current, normalized)

		if len(added) > 0 {
			cfg.DefaultTargets = &merged
		}

		return added, nil
	case KeyIgnoreRules:
		normalized, err := validateLintRuleIDs(values)
		if err != nil {
			return nil, err
		}

		current := effectiveIgnoreRules(cfg)
		merged, added := mergeArrayItems(current, normalized)

		if len(added) > 0 {
			if cfg.Lint == nil {
				cfg.Lint = &LintConfig{}
			}

			cfg.Lint.IgnoreRules = &merged
		}

		return added, nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrNonArrayConfigKey, key)
	}
}

// RemoveConfigKey removes values from an array config key (defaultTargets or
// lint.ignoreRules), operating on the effective value. Removing the last
// defaultTargets entry returns ErrLastDefaultTarget; removing the last
// lint.ignoreRules entry unsets lint.ignoreRules and prunes an empty lint
// parent object.
func RemoveConfigKey(cfg *Config, key string, values []string) ([]string, error) {
	if cfg == nil {
		return nil, errors.New("config is nil")
	}

	if err := checkArrayConfigKey(key); err != nil {
		return nil, err
	}

	if len(values) == 0 {
		return nil, fmt.Errorf("%w: at least one value is required", ErrInvalidConfigVal)
	}

	switch key {
	case KeyDefaultTargets:
		return removeDefaultTargets(cfg, values)
	case KeyIgnoreRules:
		return removeIgnoreRules(cfg, values)
	default:
		return nil, fmt.Errorf("%w: %q", ErrNonArrayConfigKey, key)
	}
}

func removeDefaultTargets(cfg *Config, values []string) ([]string, error) {
	normalized, err := validateTargetPaths(values)
	if err != nil {
		return nil, err
	}

	current := effectiveDefaultTargets(cfg)
	remaining, removed := subtractArrayItems(current, normalized)

	if len(removed) == 0 {
		return []string{}, nil
	}

	if len(remaining) == 0 {
		return nil, ErrLastDefaultTarget
	}

	cfg.DefaultTargets = &remaining

	return removed, nil
}

func removeIgnoreRules(cfg *Config, values []string) ([]string, error) {
	normalized, err := validateLintRuleIDs(values)
	if err != nil {
		return nil, err
	}

	current := effectiveIgnoreRules(cfg)
	remaining, removed := subtractArrayItems(current, normalized)

	if len(removed) == 0 {
		return []string{}, nil
	}

	if len(remaining) == 0 {
		if cfg.Lint != nil {
			cfg.Lint.IgnoreRules = nil
			if cfg.Lint.IsEmpty() {
				cfg.Lint = nil
			}
		}

		return removed, nil
	}

	cfg.Lint.IgnoreRules = &remaining

	return removed, nil
}

// UnsetConfigKey deletes key from cfg and prunes any resulting empty parent
// object (tokenBudget or lint). It reports whether cfg was modified.
func UnsetConfigKey(cfg *Config, key string) (bool, error) {
	if cfg == nil {
		return false, errors.New("config is nil")
	}

	if err := checkConfigKey(key); err != nil {
		return false, err
	}

	switch key {
	case KeyDefaultTargets:
		changed := cfg.DefaultTargets != nil
		cfg.DefaultTargets = nil

		return changed, nil
	case KeyIgnoreMode:
		changed := cfg.IgnoreMode != nil
		cfg.IgnoreMode = nil

		return changed, nil
	case KeyEditor:
		changed := cfg.Editor != nil
		cfg.Editor = nil

		return changed, nil
	case KeyMaxMetadataTokens:
		return unsetMaxMetadataTokens(cfg), nil
	case KeyMaxDescriptionChars, KeyMaxBodyLines, KeyOverlapThreshold, KeyIgnoreRules:
		return unsetLintKey(cfg, key), nil
	default:
		return false, fmt.Errorf("%w: %q", ErrUnknownConfigKey, key)
	}
}

func unsetMaxMetadataTokens(cfg *Config) bool {
	if cfg.TokenBudget == nil || cfg.TokenBudget.MaxMetadataTokens == nil {
		return false
	}

	cfg.TokenBudget.MaxMetadataTokens = nil
	if cfg.TokenBudget.IsEmpty() {
		cfg.TokenBudget = nil
	}

	return true
}

func unsetLintKey(cfg *Config, key string) bool {
	if cfg.Lint == nil {
		return false
	}

	changed := false

	switch key {
	case KeyMaxDescriptionChars:
		changed = cfg.Lint.MaxDescriptionChars != nil
		cfg.Lint.MaxDescriptionChars = nil
	case KeyMaxBodyLines:
		changed = cfg.Lint.MaxBodyLines != nil
		cfg.Lint.MaxBodyLines = nil
	case KeyOverlapThreshold:
		changed = cfg.Lint.OverlapThreshold != nil
		cfg.Lint.OverlapThreshold = nil
	case KeyIgnoreRules:
		changed = cfg.Lint.IgnoreRules != nil
		cfg.Lint.IgnoreRules = nil
	}

	if cfg.Lint.IsEmpty() {
		cfg.Lint = nil
	}

	return changed
}

// checkConfigKey validates key, returning ErrProfilesConfigKey for "profiles"
// and "profiles.*" keys so callers can direct users to profile subcommands.
func checkConfigKey(key string) error {
	if IsProfilesKey(key) {
		return fmt.Errorf("%w: %q", ErrProfilesConfigKey, key)
	}

	if !IsValidConfigKey(key) {
		return fmt.Errorf("%w: %q", ErrUnknownConfigKey, key)
	}

	return nil
}

// checkArrayConfigKey validates that key is a known array-typed config key.
func checkArrayConfigKey(key string) error {
	if err := checkConfigKey(key); err != nil {
		return err
	}

	if !IsArrayConfigKey(key) {
		return fmt.Errorf("%w: %q", ErrNonArrayConfigKey, key)
	}

	return nil
}

// validateTargetPaths normalizes, sorts, and deduplicates a slice of target
// directory paths, wrapping invalid entries in ErrInvalidConfigVal.
func validateTargetPaths(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		norm, err := naming.NormalizeTargetPath(item)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid target path %q: %w", ErrInvalidConfigVal, item, err)
		}

		out = append(out, norm)
	}

	return normalizeSortedUnique(out), nil
}

// validateLintRuleIDs checks every ID against naming.IsValidLintRuleID,
// returning *UnknownLintRuleError with up to 3 fuzzy suggestions on mismatch.
func validateLintRuleIDs(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if !naming.IsValidLintRuleID(item) {
			return nil, &UnknownLintRuleError{
				Rule:        item,
				Suggestions: naming.Suggest(item, naming.AllLintRuleIDs(), 3),
			}
		}

		out = append(out, item)
	}

	return normalizeSortedUnique(out), nil
}

func effectiveDefaultTargets(cfg *Config) []string {
	if cfg.DefaultTargets != nil {
		return normalizeSortedUnique(*cfg.DefaultTargets)
	}

	return []string{DefaultTarget}
}

func effectiveIgnoreRules(cfg *Config) []string {
	if cfg.Lint != nil && cfg.Lint.IgnoreRules != nil {
		return normalizeSortedUnique(*cfg.Lint.IgnoreRules)
	}

	return []string{}
}

// mergeArrayItems unions toAdd into current and returns both the sorted merged
// slice and the sorted subset of items that were newly added.
func mergeArrayItems(current, toAdd []string) ([]string, []string) {
	merged := slices.Clone(current)
	added := []string{}

	for _, item := range toAdd {
		if !slices.Contains(merged, item) {
			merged = append(merged, item)
			added = append(added, item)
		}
	}

	return normalizeSortedUnique(merged), normalizeSortedUnique(added)
}

// subtractArrayItems removes toRemove from current and returns both the sorted
// remaining slice and the sorted subset of items that were actually removed.
func subtractArrayItems(current, toRemove []string) ([]string, []string) {
	remaining := []string{}
	removed := []string{}

	for _, item := range current {
		if slices.Contains(toRemove, item) {
			removed = append(removed, item)
		} else {
			remaining = append(remaining, item)
		}
	}

	return normalizeSortedUnique(remaining), normalizeSortedUnique(removed)
}
