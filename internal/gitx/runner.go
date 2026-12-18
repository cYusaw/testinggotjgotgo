package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// EnvGitTimeout is the environment variable controlling per-invocation Git
	// subprocess timeouts (default 60s).
	EnvGitTimeout = "ARS_GIT_TIMEOUT"

	// DefaultGitTimeout is used when ARS_GIT_TIMEOUT is unset or empty.
	DefaultGitTimeout = 60 * time.Second

	gitDirPrefix    = "gitdir:"
	gitInfoDir      = "info"
	gitExcludeFile  = "exclude"
	gitCommonDir    = "commondir"
	dotGitName      = ".git"
	sha1HexLen      = 40
	sha256HexLen    = 64
	stagingDirPerms = 0o750
)

// GitTimeout returns the effective Git subprocess timeout from ARS_GIT_TIMEOUT
// or DefaultGitTimeout when unset. Returns ErrInvalidTimeout if the configured
// value is malformed or non-positive.
func GitTimeout() (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(EnvGitTimeout))
	if raw == "" {
		return DefaultGitTimeout, nil
	}

	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf(
			"%w: %s=%q must be a positive duration",
			ErrInvalidTimeout,
			EnvGitTimeout,
			raw,
		)
	}

	return d, nil
}

// DefaultBranch probes the remote repository's HEAD symbolic reference using
// "git ls-remote --symref -- <repoURL> HEAD" and returns the default branch
// name if available.
func DefaultBranch(ctx context.Context, repoURL string) (string, bool) {
	if err := validateGitRemoteArg(repoURL); err != nil {
		return "", false
	}

	stdout, _, err := runGit(
		ctx,
		"",
		"ls-remote",
		"--symref",
		"--",
		repoURL,
		"HEAD",
	)
	if err != nil {
		return "", false
	}

	return parseDefaultBranchOutput(stdout)
}

// parseDefaultBranchOutput extracts the branch name from "git ls-remote
// --symref ... HEAD" output (e.g. "ref: refs/heads/main\tHEAD").
func parseDefaultBranchOutput(stdout string) (string, bool) {
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimRight(line, "\r")

		refSpec, target, ok := strings.Cut(line, "\t")
		if !ok || target != "HEAD" {
			continue
		}

		branch, ok := strings.CutPrefix(refSpec, "ref: refs/heads/")
		if ok && branch != "" {
			return branch, true
		}
	}

	return "", false
}

// Fetch retrieves repoURL at ref (or the remote default branch when ref is
// empty) into destDir and returns the resolved ref name and full commit SHA.
// Branches and tags use a shallow "--depth 1" clone; full 40- or 64-character
// hex commit SHAs use "git init" + "git fetch --depth 1 origin <sha>" with an
// unshallowed fallback when the remote rejects shallow SHA fetches.
func Fetch(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
	if err := validateGitRemoteArg(repoURL); err != nil {
		return "", "", err
	}

	if err := validateRef(ref); err != nil {
		return "", "", err
	}

	if destDir == "" || strings.HasPrefix(destDir, "-") {
		return "", "", newSourceError(fmt.Sprintf("invalid destination directory %q", destDir), "")
	}

	if isFullCommitSHA(ref) {
		return fetchCommitSHA(
			ctx,
			repoURL,
			ref,
			destDir,
		)
	}

	return fetchShallowBranchOrTag(
		ctx,
		repoURL,
		ref,
		destDir,
	)
}

// fetchShallowBranchOrTag performs a shallow clone of a branch, tag, or remote
// default branch into destDir.
func fetchShallowBranchOrTag(ctx context.Context, repoURL, ref, destDir string) (string, string, error) {
	args := []string{"clone", "--depth", "1", "--single-branch"}
	if ref != "" {
		args = append(args, "--branch", ref)
	}

	args = append(args, "--", repoURL, destDir)

	if _, _, err := runGit(ctx, "", args...); err != nil {
		return "", "", err
	}

	commitOut, _, err := runGit(
		ctx,
		destDir,
		"rev-parse",
		"HEAD",
	)
	if err != nil {
		return "", "", err
	}

	resolvedCommit := strings.TrimSpace(commitOut)
	if ref != "" {
		return ref, resolvedCommit, nil
	}

	branchOut, _, err := runGit(
		ctx,
		destDir,
		"symbolic-ref",
		"--short",
		"HEAD",
	)
	if err == nil {
		if branch := strings.TrimSpace(branchOut); branch != "" {
			return branch, resolvedCommit, nil
		}
	}

	return resolvedCommit, resolvedCommit, nil
}

// fetchCommitSHA initializes an empty destDir and fetches an exact 40- or
// 64-char hex commit SHA, falling back to an unshallowed fetch (including tags)
// if the remote rejects direct shallow SHA fetch.
func fetchCommitSHA(ctx context.Context, repoURL, sha, destDir string) (string, string, error) {
	if err := ensureEmptyDestDir(destDir); err != nil {
		return "", "", err
	}

	if _, _, err := runGit(ctx, destDir, "init"); err != nil {
		return "", "", err
	}

	if _, _, err := runGit(
		ctx,
		destDir,
		"remote",
		"add",
		"origin",
		"--",
		repoURL,
	); err != nil {
		return "", "", err
	}

	if _, _, err := runGit(
		ctx,
		destDir,
		"fetch",
		"--depth",
		"1",
		"origin",
		"--",
		sha,
	); err != nil {
		if isContextError(err) {
			return "", "", err
		}

		// Fall back to an unshallowed fetch (including tags) when the remote
		// disallows direct shallow fetch by commit OID.
		if _, _, fallbackErr := runGit(
			ctx,
			destDir,
			"fetch",
			"--tags",
			"origin",
		); fallbackErr != nil {
			return "", "", err
		}
	}

	// sha is validated as a 40- or 64-char hex OID, so it cannot start with '-'.
	if _, _, err := runGit(
		ctx,
		destDir,
		"checkout",
		"--detach",
		sha,
		"--",
	); err != nil {
		return "", "", err
	}

	commitOut, _, err := runGit(
		ctx,
		destDir,
		"rev-parse",
		"HEAD",
	)
	if err != nil {
		return "", "", err
	}

	return sha, strings.TrimSpace(commitOut), nil
}

// ensureEmptyDestDir creates destDir if missing and fails if it already
// contains entries, matching git clone's non-empty destination guard.
func ensureEmptyDestDir(destDir string) error {
	entries, err := os.ReadDir(destDir)
	if err == nil {
		if len(entries) > 0 {
			return fmt.Errorf("%w: destination directory %q is not empty", ErrGitFailed, destDir)
		}

		return nil
	}

	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect staging directory %s: %w", destDir, err)
	}

	if mkErr := os.MkdirAll(destDir, stagingDirPerms); mkErr != nil {
		return fmt.Errorf("create staging directory %s: %w", destDir, mkErr)
	}

	return nil
}

// isContextError reports whether err was caused by context cancellation or
// deadline expiration.
func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// RepoRoot resolves the enclosing Git working tree root for dir. Returns
// ("", false) when dir is not inside a Git repository.
func RepoRoot(ctx context.Context, dir string) (string, bool) {
	stdout, _, err := runGit(
		ctx,
		dir,
		"rev-parse",
		"--show-toplevel",
	)
	if err == nil {
		if root := strings.TrimSpace(stdout); root != "" {
			return filepath.Clean(root), true
		}
	}

	if errors.Is(err, ErrGitUnavailable) {
		return findGitRootByWalk(dir)
	}

	return "", false
}

// ExcludeInfo resolves the repository's shared info/exclude file path and
// reports whether dir lies inside a linked Git worktree. When git is
// unavailable, it falls back to inspecting the enclosing .git file's gitdir:
// and commondir pointers. Outside a Git repository it returns
// inGit=false with a nil error.
func ExcludeInfo(ctx context.Context, dir string) (string, bool, bool, error) {
	stdout, _, err := runGit(
		ctx,
		dir,
		"rev-parse",
		"--git-dir",
		"--git-common-dir",
		"--git-path",
		"info/exclude",
	)
	if err == nil {
		return parseRevParseExcludeInfo(dir, stdout)
	}

	if errors.Is(err, ErrInvalidTimeout) || isContextError(err) {
		return "", false, false, err
	}

	if errors.Is(err, ErrGitUnavailable) {
		return excludeInfoByWalk(dir)
	}

	// Non-zero rev-parse exit indicates dir is not inside a Git repository.
	return "", false, false, nil
}

// parseRevParseExcludeInfo interprets the three lines emitted by
// "git rev-parse --git-dir --git-common-dir --git-path info/exclude".
func parseRevParseExcludeInfo(dir, stdout string) (string, bool, bool, error) {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) < 3 {
		return "", false, false, fmt.Errorf("%w: unexpected rev-parse output", ErrGitFailed)
	}

	gitDir := resolveAgainstDir(dir, strings.TrimSpace(lines[0]))
	commonDir := resolveAgainstDir(dir, strings.TrimSpace(lines[1]))
	excludePath := resolveAgainstDir(dir, strings.TrimSpace(lines[2]))

	isLinked := canonicalPathForCompare(gitDir) != canonicalPathForCompare(commonDir)

	return excludePath, isLinked, true, nil
}

// excludeInfoByWalk resolves info/exclude and linked-worktree status without
// invoking git by walking upward for a .git directory or gitfile.
func excludeInfoByWalk(dir string) (string, bool, bool, error) {
	root, ok := findGitRootByWalk(dir)
	if !ok {
		return "", false, false, nil
	}

	dotGit := filepath.Join(root, dotGitName)

	info, err := os.Stat(dotGit)
	if err != nil {
		return "", false, false, fmt.Errorf("stat %s: %w", dotGit, err)
	}

	if info.IsDir() {
		return filepath.Join(dotGit, gitInfoDir, gitExcludeFile), false, true, nil
	}

	gitDir, err := readGitDirFile(dotGit)
	if err != nil {
		return "", false, false, err
	}

	commonDir := readCommonDir(gitDir)
	isLinked := canonicalPathForCompare(gitDir) != canonicalPathForCompare(commonDir) ||
		isWorktreeGitDir(gitDir)

	return filepath.Join(commonDir, gitInfoDir, gitExcludeFile), isLinked, true, nil
}

// isWorktreeGitDir reports whether gitDir has the canonical Git linked-worktree
// layout "<repo>/.git/worktrees/<name>" (avoiding false positives on submodules
// residing under an unrelated parent directory named "worktrees").
func isWorktreeGitDir(gitDir string) bool {
	parent := filepath.Dir(filepath.Clean(gitDir))
	grandParent := filepath.Dir(parent)

	return filepath.Base(parent) == "worktrees" && filepath.Base(grandParent) == dotGitName
}

// readGitDirFile parses a ".git" file containing a "gitdir: <path>" pointer.
func readGitDirFile(dotGitPath string) (string, error) {
	data, err := os.ReadFile(dotGitPath) //nolint:gosec // dotGitPath is a discovered .git file
	if err != nil {
		return "", fmt.Errorf("read %s: %w", dotGitPath, err)
	}

	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, gitDirPrefix); ok {
			target := strings.TrimSpace(rest)
			if target == "" {
				return "", fmt.Errorf("empty gitdir pointer in %s", dotGitPath)
			}

			return resolveAgainstDir(filepath.Dir(dotGitPath), target), nil
		}
	}

	return "", fmt.Errorf("missing gitdir pointer in %s", dotGitPath)
}

// readCommonDir resolves <gitDir>/commondir when present, returning gitDir
// itself otherwise.
func readCommonDir(gitDir string) string {
	commonFile := filepath.Join(gitDir, gitCommonDir)

	data, err := os.ReadFile(commonFile) //nolint:gosec // commonFile is resolved from a repository gitdir
	if err != nil {
		return gitDir
	}

	rel := strings.TrimSpace(string(data))
	if rel == "" {
		return gitDir
	}

	return resolveAgainstDir(gitDir, rel)
}

// TrackedPaths returns the subset of relPaths under repoRoot that have at least
// one Git-tracked file. If repoRoot contains a .git entry but the git binary is
// unavailable, all relPaths are conservatively returned as tracked.
func TrackedPaths(ctx context.Context, repoRoot string, relPaths []string) ([]string, error) {
	if len(relPaths) == 0 {
		return []string{}, nil
	}

	if _, ok := findGitRootByWalk(repoRoot); !ok {
		return []string{}, nil
	}

	args := make([]string, 0, 4+len(relPaths))
	args = append(
		args,
		"--literal-pathspecs",
		"ls-files",
		"-z",
		"--",
	)

	for _, p := range relPaths {
		if strings.HasPrefix(p, "-") {
			return nil, newSourceError(fmt.Sprintf("path %q must not start with '-'", p), "")
		}

		args = append(args, p)
	}

	stdout, _, err := runGit(ctx, repoRoot, args...)
	if err != nil {
		if errors.Is(err, ErrGitUnavailable) {
			return slices.Clone(relPaths), nil
		}

		return nil, err
	}

	return matchTrackedPaths(relPaths, stdout), nil
}

// matchTrackedPaths matches NUL-delimited "git ls-files -z" output against
// relPaths, preserving input order without duplicates.
func matchTrackedPaths(relPaths []string, lsFilesOutput string) []string {
	trackedFiles := []string{}

	for entry := range strings.SplitSeq(lsFilesOutput, "\x00") {
		if entry != "" {
			trackedFiles = append(trackedFiles, filepath.ToSlash(entry))
		}
	}

	if len(trackedFiles) == 0 {
		return []string{}
	}

	matched := []string{}
	seen := map[string]struct{}{}

	for _, rel := range relPaths {
		if _, dup := seen[rel]; dup {
			continue
		}

		normRel := path.Clean(filepath.ToSlash(rel))
		if isRelPathTracked(normRel, trackedFiles) {
			seen[rel] = struct{}{}
			matched = append(matched, rel)
		}
	}

	return matched
}

// isRelPathTracked reports whether any tracked file equals normRel or lies
// beneath normRel/. A cleaned "." matches any tracked file in the repository.
func isRelPathTracked(normRel string, trackedFiles []string) bool {
	if normRel == "." {
		return len(trackedFiles) > 0
	}

	prefix := normRel + "/"
	for _, f := range trackedFiles {
		if f == normRel || strings.HasPrefix(f, prefix) {
			return true
		}
	}

	return false
}

// runGit executes git via exec.CommandContext with hardened config flags,
// non-interactive environment, and an explicit timeout.
func runGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	timeout, err := GitTimeout()
	if err != nil {
		return "", "", err
	}

	gitPath, err := exec.LookPath("git")
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrGitUnavailable, err)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	fullArgs := make([]string, 0, 6+len(args))
	fullArgs = append(
		fullArgs,
		"-c",
		"protocol.ext.allow=never",
		"-c",
		"core.hooksPath=/dev/null",
		"-c",
		"submodule.recurse=false",
	)
	fullArgs = append(fullArgs, args...)

	//nolint:gosec // gitPath comes from LookPath and args are hardened
	cmd := exec.CommandContext(runCtx, gitPath, fullArgs...)
	if dir != "" {
		cmd.Dir = dir
	}

	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return stdout.String(), stderr.String(), formatGitRunError(
			ctx,
			runCtx,
			timeout,
			stderr.String(),
			err,
		)
	}

	return stdout.String(), stderr.String(), nil
}

// formatGitRunError classifies a failed git subprocess into caller cancellation,
// per-invocation timeout, or stderr-backed execution error.
func formatGitRunError(
	parentCtx context.Context,
	runCtx context.Context,
	timeout time.Duration,
	stderrText string,
	runErr error,
) error {
	if parentCtx.Err() != nil {
		return fmt.Errorf("%w: %w", ErrGitFailed, parentCtx.Err())
	}

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf(
			"%w: git timed out after %s: %w",
			ErrGitFailed,
			timeout,
			runCtx.Err(),
		)
	}

	errMsg := strings.TrimSpace(stderrText)
	if errMsg != "" {
		return fmt.Errorf("%w: %s", ErrGitFailed, errMsg)
	}

	return fmt.Errorf("%w: %w", ErrGitFailed, runErr)
}

// validateGitRemoteArg validates a remote repository argument before passing it
// to git, blocking option injection, remote-helper syntax ("::"), disallowed
// schemes (such as git+ssh://, http://, file://), and non-git@ SCP remotes
// while allowing explicit local filesystem paths for offline tests.
func validateGitRemoteArg(repoURL string) error {
	if repoURL == "" {
		return newSourceError("repository URL must not be empty", "")
	}

	if strings.HasPrefix(repoURL, "-") {
		return newSourceError(fmt.Sprintf("repository URL %q must not start with '-'", repoURL), "")
	}

	if containsControl(repoURL) {
		return newSourceError(fmt.Sprintf("repository URL %q contains control characters", repoURL), "")
	}

	if strings.Contains(repoURL, "::") {
		return newSourceError(fmt.Sprintf("disallowed git remote-helper transport in %q", repoURL), "")
	}

	if strings.Contains(repoURL, "://") {
		lower := strings.ToLower(repoURL)
		if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "ssh://") {
			return newSourceError(fmt.Sprintf("disallowed URL scheme in %q", repoURL), "")
		}

		return validateRemoteURL(repoURL, false)
	}

	if isExplicitLocalRepoPath(repoURL) {
		return nil
	}

	if strings.HasPrefix(repoURL, scpPrefix) {
		return validateSCPURL(repoURL)
	}

	return newSourceError(fmt.Sprintf("unsupported remote repository %q", repoURL), "")
}

// isExplicitLocalRepoPath reports whether p is an explicit local filesystem
// path (absolute or ./ / ../ prefixed) suitable for offline local bare repos.
func isExplicitLocalRepoPath(p string) bool {
	return filepath.IsAbs(p) || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../")
}

// isFullCommitSHA reports whether ref is a 40-char SHA-1 or 64-char SHA-256
// hexadecimal commit OID.
func isFullCommitSHA(ref string) bool {
	if len(ref) != sha1HexLen && len(ref) != sha256HexLen {
		return false
	}

	for i := range len(ref) {
		c := ref[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')

		if !isHex {
			return false
		}
	}

	return true
}

// findGitRootByWalk walks up from dir until a .git file or directory is found.
func findGitRootByWalk(dir string) (string, bool) {
	if dir == "" {
		return "", false
	}

	cur, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}

	for {
		if _, err := os.Stat(filepath.Join(cur, dotGitName)); err == nil {
			return cur, true
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}

		cur = parent
	}
}

// resolveAgainstDir resolves target against base when target is relative.
func resolveAgainstDir(base, target string) string {
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}

	return filepath.Clean(filepath.Join(base, target))
}

// canonicalPathForCompare resolves symlinks when possible so equivalent paths
// compare equal across platforms.
func canonicalPathForCompare(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}

	return filepath.Clean(p)
}
