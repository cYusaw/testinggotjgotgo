// File remove.go coordinates project-aware library skill removal: preflighting
// projects.json, checking active project and profile references, re-verifying
// references under ~/.ars/.lock to close TOCTOU gaps, and committing removals
// through internal/library.

package syncer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/not-lucky/ars/internal/library"
	"github.com/not-lucky/ars/internal/project"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

// Remove deletes one or more skills from the central library while enforcing
// project and profile reference guards (unless opts.Force is true) and
// re-verifying references under ~/.ars/.lock before committing.
func Remove(ctx context.Context, opts library.RemoveOptions) (library.RemoveResult, error) {
	if err := project.PreflightRegistry(opts.HomeDir); err != nil {
		return library.RemoveResult{}, fmt.Errorf("validate projects.json: %w", err)
	}

	prep, err := library.PrepareRemove(ctx, opts)
	if err != nil {
		return library.RemoveResult{}, err
	}

	res := library.RemoveResult{
		DryRun:        opts.DryRun,
		Removed:       []library.RemovedSkillItem{},
		Blocked:       []library.BlockedRemoveItem{},
		Unknown:       prep.Unknown,
		StaleProjects: []string{},
		Actions:       []library.Action{},
		Warnings:      []string{},
		Errors:        []string{},
	}

	toRemove, staleSet, err := filterRemoveByReferences(opts, prep.Config, prep.Items, &res)
	if err != nil {
		return library.RemoveResult{}, err
	}

	res.StaleProjects = slices.Sorted(maps.Keys(staleSet))

	if len(toRemove) == 0 && len(res.Blocked) == 0 && len(res.Unknown) > 0 {
		return library.RemoveResult{}, &library.AllUnknownRemoveError{Unknown: res.Unknown}
	}

	if opts.DryRun || len(toRemove) == 0 {
		library.PopulateDryRunRemovals(opts.HomeDir, toRemove, &res)

		return res, nil
	}

	if opts.BeforeLockHook != nil {
		if err := opts.BeforeLockHook(); err != nil {
			return library.RemoveResult{}, err
		}
	}

	if err := executeCoordinatedRemovals(ctx, opts, toRemove, &res); err != nil {
		return library.RemoveResult{}, err
	}

	return res, nil
}

// filterRemoveByReferences evaluates project and profile references for each
// prepared skill, recording blocked entries when opts.Force is false.
func filterRemoveByReferences(
	opts library.RemoveOptions,
	cfg *schema.Config,
	items []library.PlannedRemoveItem,
	res *library.RemoveResult,
) ([]library.PlannedRemoveItem, map[string]struct{}, error) {
	staleSet := make(map[string]struct{})
	toRemove := make([]library.PlannedRemoveItem, 0, len(items))

	if len(items) == 0 {
		return toRemove, staleSet, nil
	}

	refIdx, err := project.LoadReferenceIndex(opts.HomeDir, cfg)
	if err != nil {
		return nil, nil, err
	}

	for _, s := range refIdx.StaleProjects() {
		staleSet[s] = struct{}{}
	}

	for _, item := range items {
		refProjects := refIdx.ReferencingProjects(item.Skill)
		refProfiles := library.ProfilesContainingSkill(cfg, item.Skill)

		if (len(refProjects) > 0 || len(refProfiles) > 0) && !opts.Force {
			res.Blocked = append(res.Blocked, library.BlockedRemoveItem{
				Skill:    item.Skill,
				Projects: refProjects,
				Profiles: refProfiles,
				Hints:    library.BuildDetachHints(item.Skill, refProjects, refProfiles),
			})

			continue
		}

		item.AffectedProjects = refProjects
		item.AffectedProfiles = refProfiles
		toRemove = append(toRemove, item)
	}

	return toRemove, staleSet, nil
}

// executeCoordinatedRemovals acquires ~/.ars/.lock, re-verifies project and
// profile references under the lock, and delegates store/lockfile deletion to
// library.CommitRemoveLocked.
func executeCoordinatedRemovals(
	ctx context.Context,
	opts library.RemoveOptions,
	toRemove []library.PlannedRemoveItem,
	res *library.RemoveResult,
) error {
	lock, err := storelock.Acquire(ctx, opts.HomeDir, "remove")
	if err != nil {
		return err
	}

	unlocked := false

	defer func() {
		if !unlocked {
			_ = lock.Unlock()
		}
	}()

	lf, err := schema.LoadLockFile(library.LockFilePath(opts.HomeDir))
	if err != nil {
		return fmt.Errorf("reload lock.json: %w", err)
	}

	if err := recheckRemoveReferencesLocked(opts.HomeDir, opts.Force, toRemove, res); err != nil {
		return err
	}

	deferred, err := library.CommitRemoveLocked(opts.HomeDir, lf, toRemove, opts.Now, res)
	unlockErr := lock.Unlock()
	unlocked = true

	res.Warnings = append(res.Warnings, library.CleanupDeferred(deferred)...)

	if err != nil {
		return errors.Join(err, unlockErr)
	}

	if unlockErr != nil {
		return fmt.Errorf("unlock library: %w", unlockErr)
	}

	return nil
}

// recheckRemoveReferencesLocked reloads config.json under the held library
// lock and re-verifies referencing projects and profiles to close the TOCTOU
// gap between pre-lock planning and deletion.
func recheckRemoveReferencesLocked(
	homeDir string,
	force bool,
	toRemove []library.PlannedRemoveItem,
	res *library.RemoveResult,
) error {
	cfg, err := schema.LoadConfig(library.ConfigFilePath(homeDir))
	if err != nil {
		return fmt.Errorf("reload config.json: %w", err)
	}

	staleSet := make(map[string]struct{}, len(res.StaleProjects))
	for _, s := range res.StaleProjects {
		staleSet[s] = struct{}{}
	}

	if len(toRemove) > 0 {
		refIdx, refErr := project.LoadReferenceIndex(homeDir, cfg)
		if refErr != nil {
			return refErr
		}

		for _, s := range refIdx.StaleProjects() {
			staleSet[s] = struct{}{}
		}

		for i := range toRemove {
			refProjects := refIdx.ReferencingProjects(toRemove[i].Skill)
			refProfiles := library.ProfilesContainingSkill(cfg, toRemove[i].Skill)

			if !force && (len(refProjects) > 0 || len(refProfiles) > 0) {
				return &library.LockDriftError{
					Skill: toRemove[i].Skill,
					Detail: fmt.Sprintf(
						"skill is now referenced by %d project(s) and %d profile(s)",
						len(refProjects),
						len(refProfiles),
					),
				}
			}

			toRemove[i].AffectedProjects = refProjects
			toRemove[i].AffectedProfiles = refProfiles
		}
	}

	res.StaleProjects = slices.Sorted(maps.Keys(staleSet))

	return nil
}
