package project

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

// ConfigMutationResult holds the outcome of a locked project manifest
// ignore-mode update and its accompanying Git hygiene refresh.
type ConfigMutationResult struct {
	ManifestPath string
	Changed      bool
	Hygiene      HygieneResult
}

// withLibraryLock runs fn while holding the shared library lock at
// <homeDir>/.lock unless dryRun is true. Unlock failures surface only when fn
// succeeded, preserving any primary domain error.
func withLibraryLock(
	ctx context.Context,
	homeDir, cmdName string,
	dryRun bool,
	fn func() error,
) error {
	var lock *fsx.Lock

	if !dryRun {
		var err error

		lock, err = storelock.Acquire(ctx, homeDir, cmdName)
		if err != nil {
			return err
		}

		defer func() {
			if lock != nil {
				_ = lock.Unlock()
			}
		}()
	}

	if err := fn(); err != nil {
		return err
	}

	if lock != nil {
		unlockErr := lock.Unlock()
		lock = nil

		if unlockErr != nil {
			return fmt.Errorf("release library lock: %w", unlockErr)
		}
	}

	return nil
}

// MutateConfig loads <homeDir>/config.json under the library lock (skipped on
// dryRun), invokes mutate, and persists the updated config atomically when
// changed && !dryRun.
func MutateConfig(
	ctx context.Context,
	homeDir, cmdName string,
	dryRun bool,
	mutate func(cfg *schema.Config) (bool, error),
) (string, bool, error) {
	cfgPath := filepath.Join(homeDir, schema.ConfigFilename)

	var changed bool

	err := withLibraryLock(ctx, homeDir, cmdName, dryRun, func() error {
		cfg, err := schema.LoadConfig(cfgPath)
		if err != nil {
			return err
		}

		c, err := mutate(cfg)
		if err != nil {
			return err
		}

		changed = c

		if changed && !dryRun {
			if err := schema.SaveConfig(cfgPath, cfg); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return cfgPath, false, err
	}

	return cfgPath, changed, nil
}

// MutateProjectIgnoreMode loads <projectRoot>/ars.json and <homeDir>/config.json
// under the library lock (skipped on dryRun), invokes mutate, preflights Git
// hygiene, persists ars.json when changed && !dryRun, and refreshes Git hygiene.
func MutateProjectIgnoreMode(
	ctx context.Context,
	projectRoot, homeDir, cmdName string,
	dryRun bool,
	mutate func(m *schema.Manifest) bool,
) (ConfigMutationResult, error) {
	manifestPath := filepath.Join(projectRoot, ManifestFilename)
	cfgPath := filepath.Join(homeDir, schema.ConfigFilename)

	out := ConfigMutationResult{ManifestPath: manifestPath}

	err := withLibraryLock(ctx, homeDir, cmdName, dryRun, func() error {
		m, err := schema.LoadManifest(manifestPath)
		if err != nil {
			return err
		}

		cfg, err := schema.LoadConfig(cfgPath)
		if err != nil {
			return err
		}

		changed := mutate(m)
		resolved := ResolveActive(m, cfg)
		effectiveMode, _ := ResolveIgnoreMode(m, cfg)

		// Preflight hygiene before mutating ars.json so invalid ignore files or
		// target containment failures leave the manifest untouched.
		previewRes, err := RefreshGitHygiene(
			ctx,
			projectRoot,
			m.Targets,
			resolved.Active,
			effectiveMode,
			true,
		)
		if err != nil {
			return err
		}

		hygieneRes := previewRes

		if !dryRun {
			if changed {
				if err := schema.SaveManifest(manifestPath, homeDir, m); err != nil {
					return err
				}
			}

			hygieneRes, err = RefreshGitHygiene(
				ctx,
				projectRoot,
				m.Targets,
				resolved.Active,
				effectiveMode,
				false,
			)
			if err != nil {
				return err
			}
		}

		out.Changed = changed
		out.Hygiene = hygieneRes

		return nil
	})
	if err != nil {
		return ConfigMutationResult{}, err
	}

	return out, nil
}

// RunProfileMutationLocked runs a profile mutation under the shared library
// lock (skipped when dryRun is true).
func RunProfileMutationLocked(
	ctx context.Context,
	homeDir, cmdName string,
	dryRun bool,
	fn func() (ProfileMutationResult, error),
) (ProfileMutationResult, error) {
	var res ProfileMutationResult

	err := withLibraryLock(ctx, homeDir, cmdName, dryRun, func() error {
		var opErr error

		res, opErr = fn()

		return opErr
	})
	if err != nil {
		return ProfileMutationResult{}, err
	}

	return res, nil
}

// RunTargetsMutationLocked runs a project targets add/rm operation under the
// shared library lock (skipped when opts.DryRun is true).
func RunTargetsMutationLocked(
	ctx context.Context,
	opts TargetsOptions,
	cmdName string,
	op func(context.Context, TargetsOptions) (TargetsResult, error),
) (TargetsResult, error) {
	var res TargetsResult

	err := withLibraryLock(ctx, opts.HomeDir, cmdName, opts.DryRun, func() error {
		var opErr error

		res, opErr = op(ctx, opts)

		return opErr
	})
	if err != nil {
		return TargetsResult{}, err
	}

	return res, nil
}

// RunActivateMutationLocked runs a project enable/disable operation under the
// shared library lock (skipped when dryRun is true).
func RunActivateMutationLocked(
	ctx context.Context,
	homeDir, cmdName string,
	dryRun bool,
	fn func() (ActivateResult, error),
) (ActivateResult, error) {
	var res ActivateResult

	err := withLibraryLock(ctx, homeDir, cmdName, dryRun, func() error {
		var opErr error

		res, opErr = fn()

		return opErr
	})
	if err != nil {
		return ActivateResult{}, err
	}

	return res, nil
}
