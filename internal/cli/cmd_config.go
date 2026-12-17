package cli

import (
	"ars/internal/fsx"
	"ars/internal/naming"
	"ars/internal/schema"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	configSubList   = "list"
	configSubGet    = "get"
	configSubSet    = "set"
	configSubAdd    = "add"
	configSubRm     = "rm"
	configSubRemove = "remove"
	configSubUnset  = "unset"
	configSubPath   = "path"
)

var configSubcommands = []string{
	configSubList,
	configSubGet,
	configSubSet,
	configSubAdd,
	configSubRm,
	configSubRemove,
	configSubUnset,
	configSubPath,
}

// ConfigListOutput is the JSON response payload for "ars config [list] --json".
type ConfigListOutput struct {
	Scope        string            `json:"scope"`
	Values       map[string]any    `json:"values"`
	EnvOverrides map[string]string `json:"envOverrides"`
}

// ConfigGetOutput is the JSON response payload for "ars config get <key> --json".
type ConfigGetOutput struct {
	Key    string `json:"key"`
	Value  any    `json:"value"`
	Source string `json:"source"`
}

// ConfigPathOutput is the JSON response payload for "ars config path --json".
type ConfigPathOutput struct {
	Path string `json:"path"`
}

func configCommandSpec() commandSpec {
	return commandSpec{
		name:    "config",
		summary: "Inspect or modify ars configuration",
		usage:   "ars config [list|get <key>|set <key> <value>|add <key> <value...>|rm <key> <value...>|unset <key>|path]",
		run:     runConfig,
	}
}

func resolveHomeDir(global GlobalOptions) (string, error) {
	if global.Home != "" {
		abs, err := filepath.Abs(global.Home)
		if err != nil {
			return "", &RuntimeError{
				Message: fmt.Sprintf("resolve home directory %q: %v", global.Home, err),
				Err:     err,
			}
		}

		return abs, nil
	}

	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", &RuntimeError{
			Message: fmt.Sprintf("resolve home directory: %v", err),
			Hint:    "set ARS_HOME or pass --home <dir>",
			Err:     err,
		}
	}

	return filepath.Join(userHome, ".ars"), nil
}

func runConfig(ctx context.Context, env *runEnv, parsed *ParsedFlags) error {
	sub := configSubList
	args := parsed.Positionals

	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}

	homeDir, err := resolveHomeDir(env.global)
	if err != nil {
		return err
	}

	switch sub {
	case configSubList:
		return runConfigList(env, homeDir, args, parsed.Strings["home"] != "")
	case configSubGet:
		return runConfigGet(env, homeDir, args)
	case configSubSet:
		return runConfigSet(ctx, env, homeDir, args)
	case configSubAdd:
		return runConfigAdd(ctx, env, homeDir, args)
	case configSubRm, configSubRemove:
		return runConfigRm(ctx, env, homeDir, args)
	case configSubUnset:
		return runConfigUnset(ctx, env, homeDir, args)
	case configSubPath:
		return runConfigPath(env, homeDir, args)
	default:
		return &UsageError{
			Message:     fmt.Sprintf("unknown config subcommand %q", sub),
			Suggestions: naming.Suggest(sub, configSubcommands, 3),
			Hint:        "valid subcommands: list, get, set, add, rm, unset, path",
		}
	}
}

func runConfigList(env *runEnv, homeDir string, args []string, homeFlagSet bool) error {
	if len(args) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("config list does not accept positional arguments (got %q)", args[0]),
			Hint:    "usage: ars config [list]",
		}
	}

	cfg, err := loadConfigForCLI(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return err
	}

	resolved := schema.ResolveAllConfigValues(cfg, os.Getenv)

	envOverrides := schema.EnvOverrides(os.Getenv)
	if homeFlagSet {
		delete(envOverrides, "ARS_HOME")
	}

	if env.global.JSON {
		values := make(map[string]any, len(resolved))
		for _, item := range resolved {
			values[item.Key] = item.Value
		}

		return WriteJSON(
			env.stdout,
			ConfigListOutput{
				Scope:        "global",
				Values:       values,
				EnvOverrides: envOverrides,
			},
			env.stdoutIsTTY,
		)
	}

	if env.global.Quiet {
		return nil
	}

	return writeConfigListHuman(env, resolved, envOverrides)
}

func writeConfigListHuman(
	env *runEnv,
	resolved []schema.ResolvedConfigValue,
	envOverrides map[string]string,
) error {
	for _, item := range resolved {
		if _, err := fmt.Fprintf(
			env.stdout,
			"%-30s = %s (%s)\n",
			item.Key,
			formatConfigListValue(item.Value),
			item.Source,
		); err != nil {
			return fmt.Errorf("write config list: %w", err)
		}
	}

	if len(envOverrides) > 0 {
		if _, err := fmt.Fprintln(env.stdout, "\nActive environment overrides:"); err != nil {
			return fmt.Errorf("write env overrides header: %w", err)
		}

		for _, name := range slices.Sorted(maps.Keys(envOverrides)) {
			if _, err := fmt.Fprintf(env.stdout, "  %-20s = %s\n", name, envOverrides[name]); err != nil {
				return fmt.Errorf("write env override: %w", err)
			}
		}
	}

	return nil
}

func runConfigGet(env *runEnv, homeDir string, args []string) error {
	if len(args) != 1 {
		return &UsageError{
			Message: "config get requires exactly one key",
			Hint:    "usage: ars config get <key>",
		}
	}

	key := args[0]
	if err := validateConfigKeyForCLI(key); err != nil {
		return err
	}

	cfg, err := loadConfigForCLI(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return err
	}

	resolved, err := schema.ResolveConfigValue(cfg, key, os.Getenv)
	if err != nil {
		return mapSchemaConfigError(key, err)
	}

	if env.global.JSON {
		return WriteJSON(
			env.stdout,
			ConfigGetOutput{
				Key:    resolved.Key,
				Value:  resolved.Value,
				Source: string(resolved.Source),
			},
			env.stdoutIsTTY,
		)
	}

	if _, err := fmt.Fprintln(env.stdout, formatConfigValue(resolved.Value)); err != nil {
		return fmt.Errorf("write config value: %w", err)
	}

	return nil
}

func runConfigPath(env *runEnv, homeDir string, args []string) error {
	if len(args) > 0 {
		return &UsageError{
			Message: fmt.Sprintf("config path does not accept positional arguments (got %q)", args[0]),
			Hint:    "usage: ars config path",
		}
	}

	cfgPath, err := filepath.Abs(filepath.Join(homeDir, "config.json"))
	if err != nil {
		return &RuntimeError{
			Message: fmt.Sprintf("resolve config path: %v", err),
			Err:     err,
		}
	}

	if env.global.JSON {
		return WriteJSON(env.stdout, ConfigPathOutput{Path: cfgPath}, env.stdoutIsTTY)
	}

	if _, err := fmt.Fprintln(env.stdout, cfgPath); err != nil {
		return fmt.Errorf("write config path: %w", err)
	}

	return nil
}

func runConfigSet(ctx context.Context, env *runEnv, homeDir string, args []string) error {
	if len(args) != 2 {
		return &UsageError{
			Message: "config set requires a key and a value",
			Hint:    "usage: ars config set <key> <value>",
		}
	}

	key, rawVal := args[0], args[1]
	if err := validateConfigKeyForCLI(key); err != nil {
		return err
	}

	if err := schema.ValidateConfigValue(key, rawVal); err != nil {
		return mapSchemaConfigError(key, err)
	}

	return mutateConfig(ctx, env, homeDir, "config set", func(cfg *schema.Config) (bool, ActionItem, string, error) {
		changed, err := schema.SetConfigKey(cfg, key, rawVal)
		if err != nil {
			return false, ActionItem{}, "", mapSchemaConfigError(key, err)
		}

		if !changed {
			return false, ActionItem{}, key + " unchanged", nil
		}

		resolved, err := schema.ResolveConfigValue(cfg, key, nil)
		if err != nil {
			return false, ActionItem{}, "", mapSchemaConfigError(key, err)
		}

		formatted := formatConfigValue(resolved.Value)
		action := ActionItem{
			Kind:   "set",
			Target: key,
			Detail: fmt.Sprintf("set %s = %s", key, formatted),
		}

		return changed, action, fmt.Sprintf("%s = %s", key, formatted), nil
	})
}

type arrayMutationSpec struct {
	kind string
	verb string
	prep string
	op   func(cfg *schema.Config, key string, values []string) ([]string, error)
}

func runConfigAdd(ctx context.Context, env *runEnv, homeDir string, args []string) error {
	return runConfigArrayMutation(ctx, env, homeDir, args, arrayMutationSpec{
		kind: configSubAdd,
		verb: "added",
		prep: "to",
		op:   schema.AddConfigKey,
	})
}

func runConfigRm(ctx context.Context, env *runEnv, homeDir string, args []string) error {
	return runConfigArrayMutation(ctx, env, homeDir, args, arrayMutationSpec{
		kind: configSubRm,
		verb: "removed",
		prep: "from",
		op:   schema.RemoveConfigKey,
	})
}

func runConfigArrayMutation(
	ctx context.Context,
	env *runEnv,
	homeDir string,
	args []string,
	spec arrayMutationSpec,
) error {
	if len(args) < 2 {
		return &UsageError{
			Message: fmt.Sprintf("config %s requires a key and at least one value", spec.kind),
			Hint:    fmt.Sprintf("usage: ars config %s <key> <value...>", spec.kind),
		}
	}

	key, values := args[0], args[1:]
	if err := validateArrayConfigKeyForCLI(key); err != nil {
		return err
	}

	if err := schema.ValidateArrayValues(key, values); err != nil {
		return mapSchemaConfigError(key, err)
	}

	return mutateConfig(ctx, env, homeDir, "config "+spec.kind, func(cfg *schema.Config) (bool, ActionItem, string, error) {
		items, err := spec.op(cfg, key, values)
		if err != nil {
			return false, ActionItem{}, "", mapSchemaConfigError(key, err)
		}

		if len(items) == 0 {
			return false, ActionItem{}, key + " unchanged", nil
		}

		detail := fmt.Sprintf("%s %s %s %s", spec.verb, strings.Join(items, ", "), spec.prep, key)
		action := ActionItem{
			Kind:   spec.kind,
			Target: key,
			Detail: detail,
		}

		return true, action, detail, nil
	})
}

func runConfigUnset(ctx context.Context, env *runEnv, homeDir string, args []string) error {
	if len(args) != 1 {
		return &UsageError{
			Message: "config unset requires exactly one key",
			Hint:    "usage: ars config unset <key>",
		}
	}

	key := args[0]
	if err := validateConfigKeyForCLI(key); err != nil {
		return err
	}

	return mutateConfig(ctx, env, homeDir, "config unset", func(cfg *schema.Config) (bool, ActionItem, string, error) {
		changed, err := schema.UnsetConfigKey(cfg, key)
		if err != nil {
			return false, ActionItem{}, "", mapSchemaConfigError(key, err)
		}

		if !changed {
			return false, ActionItem{}, key + " already unset", nil
		}

		detail := "unset " + key
		action := ActionItem{
			Kind:   "unset",
			Target: key,
			Detail: detail,
		}

		return true, action, detail, nil
	})
}

func mutateConfig(
	ctx context.Context,
	env *runEnv,
	homeDir string,
	cmdName string,
	mutate func(cfg *schema.Config) (changed bool, action ActionItem, summary string, err error),
) (retErr error) {
	cfgPath := filepath.Join(homeDir, "config.json")

	var lock *fsx.Lock

	if !env.global.DryRun {
		var err error

		lock, err = acquireConfigLock(ctx, homeDir, cmdName)
		if err != nil {
			return err
		}

		defer func() {
			if lock != nil {
				releaseConfigLock(env, lock, &retErr)
			}
		}()
	}

	cfg, err := loadConfigForCLI(cfgPath)
	if err != nil {
		return err
	}

	changed, action, summary, err := mutate(cfg)
	if err != nil {
		return err
	}

	if changed && !env.global.DryRun {
		if err := schema.SaveConfig(cfgPath, cfg); err != nil {
			return &RuntimeError{
				Message: err.Error(),
				Err:     err,
			}
		}
	}

	if lock != nil {
		unlockErr := lock.Unlock()
		lock = nil

		if unlockErr != nil {
			return &RuntimeError{
				Message: unlockErr.Error(),
				Err:     unlockErr,
			}
		}
	}

	if env.global.Verbose {
		logVerboseConfigMutation(env, cfgPath, changed, summary)
	}

	return writeConfigMutationOutput(env, cmdName, changed, action, summary)
}

func writeConfigMutationOutput(
	env *runEnv,
	cmdName string,
	changed bool,
	action ActionItem,
	summary string,
) error {
	if env.global.JSON {
		envelope := NewMutatingEnvelope(cmdName, env.global.DryRun)
		if changed {
			envelope.Actions = append(envelope.Actions, action)
		}

		return WriteJSON(env.stdout, envelope, env.stdoutIsTTY)
	}

	if env.global.Quiet {
		return nil
	}

	prefix := ""
	if env.global.DryRun {
		prefix = "[dry-run] "
	}

	if _, err := fmt.Fprintf(env.stdout, "%s%s\n", prefix, summary); err != nil {
		return fmt.Errorf("write config output: %w", err)
	}

	return nil
}

func logVerboseConfigMutation(env *runEnv, cfgPath string, changed bool, summary string) {
	if !changed {
		_, _ = fmt.Fprintf(env.stderr, "verbose: no-op (%s)\n", summary)

		return
	}

	if env.global.DryRun {
		_, _ = fmt.Fprintf(env.stderr, "verbose: dry-run would write %s (%s)\n", cfgPath, summary)

		return
	}

	_, _ = fmt.Fprintf(env.stderr, "verbose: wrote %s (%s)\n", cfgPath, summary)
}

func loadConfigForCLI(cfgPath string) (*schema.Config, error) {
	cfg, err := schema.LoadConfig(cfgPath)
	if err != nil {
		return nil, &RuntimeError{
			Message: err.Error(),
			Err:     err,
		}
	}

	return cfg, nil
}

func validateConfigKeyForCLI(key string) error {
	if schema.IsProfilesKey(key) {
		return &UsageError{
			Message: fmt.Sprintf("key %q is managed via profile commands", key),
			Hint:    "Use 'ars profile list|show|...'",
		}
	}

	if !schema.IsValidConfigKey(key) {
		return &UsageError{
			Message:     fmt.Sprintf("unknown config key %q", key),
			Suggestions: naming.Suggest(key, schema.AllConfigKeys(), 3),
		}
	}

	return nil
}

func validateArrayConfigKeyForCLI(key string) error {
	if err := validateConfigKeyForCLI(key); err != nil {
		return err
	}

	if !schema.IsArrayConfigKey(key) {
		return &UsageError{
			Message: fmt.Sprintf("key %q is not an array setting", key),
			Hint:    "array settings: defaultTargets, lint.ignoreRules",
		}
	}

	return nil
}

func mapSchemaConfigError(key string, err error) error {
	if ruleErr, ok := errors.AsType[*schema.UnknownLintRuleError](err); ok {
		return &UsageError{
			Message:     ruleErr.Error(),
			Suggestions: ruleErr.Suggestions,
		}
	}

	switch {
	case errors.Is(err, schema.ErrProfilesConfigKey):
		return &UsageError{
			Message: fmt.Sprintf("key %q is managed via profile commands", key),
			Hint:    "Use 'ars profile list|show|...'",
		}
	case errors.Is(err, schema.ErrUnknownConfigKey):
		return &UsageError{
			Message:     fmt.Sprintf("unknown config key %q", key),
			Suggestions: naming.Suggest(key, schema.AllConfigKeys(), 3),
		}
	case errors.Is(err, schema.ErrLastDefaultTarget):
		return &UsageError{
			Message: err.Error(),
			Hint:    "run 'ars config unset defaultTargets' to revert to the built-in default",
		}
	case errors.Is(err, schema.ErrNonArrayConfigKey), errors.Is(err, schema.ErrInvalidConfigVal):
		return &UsageError{Message: err.Error()}
	default:
		return &RuntimeError{Message: err.Error(), Err: err}
	}
}

func formatConfigValue(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case int:
		return strconv.Itoa(val)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case []string:
		return strings.Join(val, ",")
	default:
		return fmt.Sprint(v)
	}
}

func formatConfigListValue(v any) string {
	switch val := v.(type) {
	case string:
		if val == "" {
			return `""`
		}

		return val
	case []string:
		if len(val) == 0 {
			return "[]"
		}

		return strings.Join(val, ",")
	default:
		return formatConfigValue(v)
	}
}

func acquireConfigLock(ctx context.Context, homeDir, cmdName string) (*fsx.Lock, error) {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, &RuntimeError{
			Message: fmt.Sprintf("create home directory %s: %v", homeDir, err),
			Err:     err,
		}
	}

	lockPath := filepath.Join(homeDir, ".lock")

	lock, err := fsx.AcquireLock(ctx, lockPath, cmdName, fsx.DefaultLockTimeout)
	if err != nil {
		return nil, &RuntimeError{
			Message: err.Error(),
			Err:     err,
		}
	}

	return lock, nil
}

func releaseConfigLock(env *runEnv, lock *fsx.Lock, retErr *error) {
	unlockErr := lock.Unlock()
	if unlockErr == nil {
		return
	}

	if *retErr != nil {
		_, _ = fmt.Fprintf(env.stderr, "warning: release lock: %v\n", unlockErr)

		return
	}

	*retErr = &RuntimeError{
		Message: unlockErr.Error(),
		Err:     unlockErr,
	}
}
