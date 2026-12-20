// File fix_scripts.go applies safe execute-bit fixes to eligible authored and
// local skill scripts under the library lock and refreshes lock.json hashes.

package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/naming"
	"github.com/not-lucky/ars/internal/schema"
	"github.com/not-lucky/ars/internal/storelock"
)

// ScriptFixTarget identifies a non-executable script inside a skill directory
// eligible for execute-bit repair.
type ScriptFixTarget struct {
	Skill string
	File  string
}

const defaultFixScriptLockCmd = "fix-script-permissions"

// FixScriptPermissions acquires ~/.ars/.lock (using lockCmd, or
// defaultFixScriptLockCmd when empty), sets execute bits on eligible authored
// and local scripts, refreshes lock.json contentHash for authored and
// sourcePath-less local skills, and returns the set of targets actually fixed.
func FixScriptPermissions(
	ctx context.Context,
	homeDir string,
	targets []ScriptFixTarget,
	nowFn func() time.Time,
	lockCmd string,
) (fixed map[ScriptFixTarget]bool, retErr error) {
	if len(targets) == 0 {
		return map[ScriptFixTarget]bool{}, nil
	}

	if nowFn == nil {
		nowFn = time.Now
	}

	if lockCmd == "" {
		lockCmd = defaultFixScriptLockCmd
	}

	lock, err := storelock.Acquire(ctx, homeDir, lockCmd)
	if err != nil {
		return nil, err
	}

	defer func() {
		if unlockErr := lock.Unlock(); unlockErr != nil && retErr == nil {
			retErr = unlockErr
		}
	}()

	lockFilePath := schema.LockFilePath(homeDir)
	storeDir := schema.StoreDir(homeDir)

	lockFile, err := schema.LoadLockFile(lockFilePath)
	if err != nil {
		return nil, fmt.Errorf("reload lockfile: %w", err)
	}

	fixed, rehashSkills, chmodErr := chmodEligibleTargets(storeDir, lockFile, targets)
	if len(rehashSkills) > 0 {
		if refreshErr := refreshFixedLockHashes(lockFilePath, storeDir, lockFile, rehashSkills, nowFn); refreshErr != nil {
			return nil, errors.Join(chmodErr, refreshErr)
		}
	}

	if chmodErr != nil {
		return nil, chmodErr
	}

	return fixed, nil
}

func chmodEligibleTargets(
	storeDir string,
	lockFile *schema.LockFile,
	targets []ScriptFixTarget,
) (map[ScriptFixTarget]bool, map[string]bool, error) {
	fixed := make(map[ScriptFixTarget]bool)
	rehashSkills := make(map[string]bool)

	for _, target := range targets {
		entry, ok := lockFile.Skills[target.Skill]
		if !ok || !isFixableSkillKind(entry.Kind) {
			continue
		}

		if err := naming.ValidateSkillName(target.Skill); err != nil {
			return fixed, rehashSkills, fmt.Errorf("invalid skill name %q: %w", target.Skill, fsx.ErrPathEscape)
		}

		skillDir := filepath.Join(storeDir, target.Skill)
		if linfo, lerr := os.Lstat(skillDir); lerr != nil {
			return fixed, rehashSkills, fmt.Errorf("lstat skill %q: %w", target.Skill, lerr)
		} else if linfo.Mode()&os.ModeSymlink != 0 {
			return fixed, rehashSkills, fmt.Errorf("refusing to chmod symlinked skill %q: %w", target.Skill, fsx.ErrPathEscape)
		}

		if err := chmodScriptFileContained(skillDir, target.File); err != nil {
			return fixed, rehashSkills, fmt.Errorf("chmod %s in %q: %w", target.File, target.Skill, err)
		}

		fixed[target] = true

		// Refresh contentHash for authored skills and sourcePath-less local
		// skills, leaving local skills with sourcePath untouched so local-edit
		// detection against the upstream source stays accurate.
		if entry.Kind == schema.KindAuthored || (entry.Kind == schema.KindLocal && entry.SourcePath == "") {
			rehashSkills[target.Skill] = true
		}
	}

	return fixed, rehashSkills, nil
}

func isFixableSkillKind(kind schema.SkillKind) bool {
	return kind == schema.KindAuthored || kind == schema.KindLocal
}

func chmodScriptFileContained(skillDir, relPath string) error {
	root, err := os.OpenRoot(skillDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(relPath)
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", relPath)
	}

	mode := info.Mode().Perm()
	newMode := mode | ((mode & 0o444) >> 2) | 0o100

	return root.Chmod(relPath, newMode)
}

func refreshFixedLockHashes(
	lockFilePath, storeDir string,
	lockFile *schema.LockFile,
	rehashSkills map[string]bool,
	nowFn func() time.Time,
) error {
	stamp := nowFn().UTC().Format(time.RFC3339)

	for skillName := range rehashSkills {
		hash, err := fsx.HashSkillDir(filepath.Join(storeDir, skillName))
		if err != nil {
			return fmt.Errorf("rehash skill %q: %w", skillName, err)
		}

		entry := lockFile.Skills[skillName]
		entry.ContentHash = hash
		entry.UpdatedAt = stamp
		lockFile.Skills[skillName] = entry
	}

	if err := schema.SaveLockFile(lockFilePath, lockFile); err != nil {
		return fmt.Errorf("save lockfile: %w", err)
	}

	return nil
}
