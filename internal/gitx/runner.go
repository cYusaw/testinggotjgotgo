package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/not-lucky/ars/internal/fsx"
	"github.com/not-lucky/ars/internal/sourceurl"
)

const (
	// EnvGitTimeout is the environment variable controlling per-invocation Git
	// subprocess timeouts (default 60s).
	EnvGitTimeout = "ARS_GIT_TIMEOUT"

	// DefaultGitTimeout is used when ARS_GIT_TIMEOUT is unset or empty.
	DefaultGitTimeout = 60 * time.Second

	// DefaultFetchConcurrency bounds concurrent remote Git subprocesses across
	// multi-repository update and sync operations.
	DefaultFetchConcurrency = 4

	gitDirPrefix    = "gitdir:"
	gitInfoDir      = "info"
	gitExcludeFile  = "exclude"
	gitCommonDir    = "commondir"
	gitHeadFile     = "HEAD"
	gitObjectsDir   = "objects"
	gitRefsDir      = "refs"
	dotGitName      = ".git"
	sha1HexLen      = 40
	sha256HexLen    = 64
	stagingDirPerms = 0o750
	gitWaitDelay    = 2 * time.Second
)

type envLookupKey struct{}

// WithEnvLookup returns a derived context that supplies getenv to Git
// subprocess configuration lookups (such as ARS_GIT_TIMEOUT). A nil getenv
// falls back to os.Getenv.
func WithEnvLookup(ctx context.Context, getenv func(string) string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}

	return context.WithValue(ctx, envLookupKey{}, getenv)
}

func envLookupFromContext(ctx context.Context) func(string) string {
	if ctx != nil {
		if fn, ok := ctx.Value(envLookupKey{}).(func(string) string); ok && fn != nil {
			return fn
		}
	}

	return os.Getenv
}

// GitTimeout returns the effective Git subprocess timeout from ARS_GIT_TIMEOUT
// or DefaultGitTimeout when unset. A nil getenv falls back to os.Getenv.
// Returns ErrInvalidTimeout if the configured value is malformed or
// non-positive.
func GitTimeout(getenv func(string) string) (time.Duration, error) {
	if getenv == nil {
		getenv = os.Getenv
	}

	raw := strings.TrimSpace(getenv(EnvGitTimeout))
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

// ProbeRemoteRef queries repoURL with "git ls-remote" to resolve ref (or the
// remote default branch when ref is empty) to its ref name and full commit SHA
// without cloning. It returns ("", "", false) when arguments are invalid, the
// remote probe fails, or a definitive commit SHA cannot be determined (such as
// for full commit SHAs, annotated tags, or ambiguous branch/tag names) so
// callers can fall back to Fetch.
func ProbeRemoteRef(ctx context.Context, repoURL, ref string) (string, string, bool) {
	if err := validateGitRemoteArg(repoURL); err != nil {
		return "", "", false
	}

	if err := validateRef(ref); err != nil {
		return "", "", false
	}

	if ref == "" {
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
			return "", "", false
		}

		return parseRemoteHeadOutput(stdout)
	}

	if isFullCommitSHA(ref) {
		return "", "", false
	}

	headRef := "refs/heads/" + ref
	tagRef := "refs/tags/" + ref
	peeledTagRef := tagRef + "^{}"

	stdout, _, err := runGit(
		ctx,
		"",
		"ls-remote",
		"--",
		repoURL,
		headRef,
		tagRef,
		peeledTagRef,
	)
	if err != nil {
		return "", "", false
	}

	return parseRemoteRefOutput(stdout, ref, headRef, tagRef, peeledTagRef)
}

// parseRemoteHeadOutput extracts both the default branch name and HEAD commit
// SHA from "git ls-remote --symref -- <repoURL> HEAD" output.
func parseRemoteHeadOutput(stdout string) (string, string, bool) {
	var (
		branch string
		commit string
	)

	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimRight(line, "\r")

		left, target, ok := strings.Cut(line, "\t")
		if !ok || target != "HEAD" {
			continue
		}

		if b, isSymref := strings.CutPrefix(left, "ref: refs/heads/"); isSymref && b != "" {
			branch = b

			continue
		}

		if isFullCommitSHA(left) {
			commit = left
		}
	}

	if branch == "" || commit == "" {
		return "", "", false
	}

	return branch, commit, true
}

// parseRemoteRefOutput extracts a definitive commit SHA for ref from
// "git ls-remote" output querying refs/heads/<ref>, refs/tags/<ref>, and
// refs/tags/<ref>^{}. Annotated tags (which emit a ^{} peeled line) and
// ambiguous branch+tag matches return ("", "", false) to force a full fetch.
func parseRemoteRefOutput(stdout, ref, headRef, tagRef, peeledTagRef string) (string, string, bool) {
	var (
		headCommit string
		tagCommit  string
		hasPeeled  bool
	)

	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimRight(line, "\r")

		oid, name, ok := strings.Cut(line, "\t")
		if !ok || !isFullCommitSHA(oid) {
			continue
		}

		switch name {
		case headRef:
			headCommit = oid
		case tagRef:
			tagCommit = oid
		case peeledTagRef:
			hasPeeled = true
		}
	}

	if hasPeeled || (headCommit != "" && tagCommit != "") {
		return "", "", false
	}

	if headCommit != "" {
		return ref, headCommit, true
	}

	if tagCommit != "" {
		return ref, tagCommit, true
	}

	return "", "", false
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

	args = append(
		args,
		"--",
		repoURL,
		destDir,
	)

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
			if isContextError(fallbackErr) {
				return "", "", fallbackErr
			}

			return "", "", errors.Join(err, fallbackErr)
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
// inGit=false with a nil error. Symlinked .git, metadata, or info/exclude
// components are rejected with fsx.ErrPathEscape.
func ExcludeInfo(ctx context.Context, dir string) (string, bool, bool, error) {
	if err := checkDotGitSymlink(dir); err != nil {
		return "", false, false, err
	}

	stdout, _, err := runGit(
		ctx,
		dir,
		"rev-parse",
		"--is-inside-work-tree",
		"--show-toplevel",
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

// parseRevParseExcludeInfo interprets the five lines emitted by
// "git rev-parse --is-inside-work-tree --show-toplevel --git-dir --git-common-dir --git-path info/exclude"
// and validates that .git, gitDir, commonDir, and all components to
// info/exclude do not traverse symlinks.
func parseRevParseExcludeInfo(dir, stdout string) (string, bool, bool, error) {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) < 5 {
		return "", false, false, fmt.Errorf("%w: unexpected rev-parse output", ErrGitFailed)
	}

	if strings.TrimSpace(lines[0]) != "true" {
		return "", false, false, nil
	}

	topLevel := filepath.Clean(strings.TrimSpace(lines[1]))
	if err := validateTopLevelDotGit(topLevel); err != nil {
		return "", false, false, err
	}

	baseDir := fsx.CanonicalPath(dir)
	gitDir := resolveAgainstDir(baseDir, strings.TrimSpace(lines[2]))
	commonDir := resolveAgainstDir(baseDir, strings.TrimSpace(lines[3]))
	excludePath := resolveAgainstDir(baseDir, strings.TrimSpace(lines[4]))

	if err := requireDirNoSymlink(gitDir, "gitdir"); err != nil {
		return "", false, false, err
	}

	if err := requireDirNoSymlink(commonDir, "commondir"); err != nil {
		return "", false, false, err
	}

	if err := validateExcludePathNoSymlinks(commonDir, excludePath); err != nil {
		return "", false, false, err
	}

	isLinked := fsx.CanonicalPath(gitDir) != fsx.CanonicalPath(commonDir)

	return excludePath, isLinked, true, nil
}

// validateTopLevelDotGit inspects <topLevel>/.git without following symlinks.
// If it is a regular gitfile (e.g. linked worktree or submodule), it also
// validates the gitdir: and commondir targets against symlink escapes and
// non-Git directories.
func validateTopLevelDotGit(topLevel string) error {
	dotGit := filepath.Join(topLevel, dotGitName)

	info, err := os.Lstat(dotGit)
	if err != nil {
		return fmt.Errorf("lstat %s: %w", dotGit, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: refusing to follow symlinked %s", fsx.ErrPathEscape, dotGit)
	}

	if info.IsDir() {
		return nil
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("invalid %s entry %s", dotGitName, dotGit)
	}

	gitDir, err := readGitDirFile(dotGit)
	if err != nil {
		return err
	}

	if _, err := readCommonDir(gitDir); err != nil {
		return err
	}

	return nil
}

// excludeInfoByWalk resolves info/exclude and linked-worktree status without
// invoking git by walking upward for a .git directory or gitfile.
func excludeInfoByWalk(dir string) (string, bool, bool, error) {
	if err := checkDotGitSymlink(dir); err != nil {
		return "", false, false, err
	}

	root, ok := findGitRootByWalk(dir)
	if !ok {
		return "", false, false, nil
	}

	dotGit := filepath.Join(root, dotGitName)

	info, err := os.Lstat(dotGit)
	if err != nil {
		return "", false, false, fmt.Errorf("lstat %s: %w", dotGit, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, false, fmt.Errorf("%w: refusing to follow symlinked %s", fsx.ErrPathEscape, dotGit)
	}

	if info.IsDir() {
		excludePath := filepath.Join(dotGit, gitInfoDir, gitExcludeFile)
		if err := validateExcludePathNoSymlinks(dotGit, excludePath); err != nil {
			return "", false, false, err
		}

		return excludePath, false, true, nil
	}

	gitDir, err := readGitDirFile(dotGit)
	if err != nil {
		return "", false, false, err
	}

	commonDir, err := readCommonDir(gitDir)
	if err != nil {
		return "", false, false, err
	}

	excludePath := filepath.Join(commonDir, gitInfoDir, gitExcludeFile)
	if err := validateExcludePathNoSymlinks(commonDir, excludePath); err != nil {
		return "", false, false, err
	}

	isLinked := fsx.CanonicalPath(gitDir) != fsx.CanonicalPath(commonDir) ||
		isWorktreeGitDir(gitDir)

	return excludePath, isLinked, true, nil
}

// isWorktreeGitDir reports whether gitDir has the canonical Git linked-worktree
// layout "<repo>/.git/worktrees/<name>" (avoiding false positives on submodules
// residing under an unrelated parent directory named "worktrees").
func isWorktreeGitDir(gitDir string) bool {
	parent := filepath.Dir(filepath.Clean(gitDir))
	grandParent := filepath.Dir(parent)

	return filepath.Base(parent) == "worktrees" && filepath.Base(grandParent) == dotGitName
}

// readGitDirFile parses a regular ".git" file containing a "gitdir: <path>"
// pointer and verifies that the target is a real, non-symlinked Git metadata
// directory.
func readGitDirFile(dotGitPath string) (string, error) {
	info, err := os.Lstat(dotGitPath)
	if err != nil {
		return "", fmt.Errorf("lstat %s: %w", dotGitPath, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: refusing to follow symlinked %s", fsx.ErrPathEscape, dotGitPath)
	}

	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("invalid %s file %s", dotGitName, dotGitPath)
	}

	data, err := os.ReadFile(dotGitPath) //nolint:gosec // dotGitPath verified regular non-symlink .git file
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

			resolved, resolveErr := resolveDirNoSymlink(filepath.Dir(dotGitPath), target)
			if resolveErr != nil {
				return "", fmt.Errorf("invalid gitdir target %q in %s: %w", target, dotGitPath, resolveErr)
			}

			if err := validateGitDir(resolved); err != nil {
				return "", fmt.Errorf("invalid gitdir target %q in %s: %w", resolved, dotGitPath, err)
			}

			return resolved, nil
		}
	}

	return "", fmt.Errorf("missing gitdir pointer in %s", dotGitPath)
}

// readCommonDir resolves <gitDir>/commondir when present and validates that the
// resulting common directory is a real, non-symlinked Git repository directory.
func readCommonDir(gitDir string) (string, error) {
	if err := requireDirNoSymlink(gitDir, "gitdir"); err != nil {
		return "", err
	}

	commonFile := filepath.Join(gitDir, gitCommonDir)

	info, err := os.Lstat(commonFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if err := validateCommonGitDir(gitDir); err != nil {
				return "", err
			}

			return gitDir, nil
		}

		return "", fmt.Errorf("lstat %s: %w", commonFile, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: refusing to follow symlinked %s", fsx.ErrPathEscape, commonFile)
	}

	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("invalid commondir file %s", commonFile)
	}

	data, err := os.ReadFile(commonFile) //nolint:gosec // commonFile verified regular non-symlink commondir file
	if err != nil {
		return "", fmt.Errorf("read %s: %w", commonFile, err)
	}

	rel := strings.TrimSpace(string(data))
	if rel == "" {
		return "", fmt.Errorf("empty commondir in %s", commonFile)
	}

	commonDir, err := resolveDirNoSymlink(gitDir, rel)
	if err != nil {
		return "", fmt.Errorf("invalid commondir target %q in %s: %w", rel, commonFile, err)
	}

	if err := validateCommonGitDir(commonDir); err != nil {
		return "", fmt.Errorf("invalid commondir target %q in %s: %w", commonDir, commonFile, err)
	}

	return commonDir, nil
}

// checkDotGitSymlink walks upward from dir (stopping inside .git) and returns
// fsx.ErrPathEscape if the nearest enclosing .git entry is a symbolic link.
func checkDotGitSymlink(dir string) error {
	if dir == "" {
		return nil
	}

	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil
	}

	if _, err := os.Stat(absDir); err != nil {
		return nil
	}

	cur := fsx.CanonicalPath(absDir)

	for {
		if filepath.Base(cur) == dotGitName {
			return nil
		}

		dotGit := filepath.Join(cur, dotGitName)
		if info, lstatErr := os.Lstat(dotGit); lstatErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%w: refusing to follow symlinked %s", fsx.ErrPathEscape, dotGit)
			}

			return nil
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return nil
		}

		cur = parent
	}
}

// resolveDirNoSymlink resolves target against baseDir and verifies via os.Lstat
// that neither the target directory nor any forward relative path component
// traversed from baseDir is a symbolic link.
func resolveDirNoSymlink(baseDir, target string) (string, error) {
	if filepath.IsAbs(target) {
		resolved := filepath.Clean(target)
		if err := requireDirNoSymlink(resolved, "git metadata directory"); err != nil {
			return "", err
		}

		return resolved, nil
	}

	cur := filepath.Clean(baseDir)

	for seg := range strings.SplitSeq(filepath.ToSlash(target), "/") {
		if seg == "" || seg == "." {
			continue
		}

		if seg == ".." {
			cur = filepath.Dir(cur)

			continue
		}

		cur = filepath.Join(cur, seg)
		if err := requireDirNoSymlink(cur, "git metadata directory"); err != nil {
			return "", err
		}
	}

	if err := requireDirNoSymlink(cur, "git metadata directory"); err != nil {
		return "", err
	}

	return cur, nil
}

// requireDirNoSymlink verifies via os.Lstat that path exists, is not a symlink,
// and is a directory.
func requireDirNoSymlink(path, label string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("lstat %s %s: %w", label, path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: refusing to follow symlinked %s %s", fsx.ErrPathEscape, label, path)
	}

	if !info.IsDir() {
		return fmt.Errorf("%s %s is not a directory", label, path)
	}

	return nil
}

// validateGitDir verifies that dir is a real, non-symlinked Git metadata
// directory: either a full common Git directory (HEAD, objects/, refs/) or a
// linked-worktree Git directory (HEAD + regular commondir file).
func validateGitDir(dir string) error {
	if err := requireDirNoSymlink(dir, "gitdir"); err != nil {
		return err
	}

	hasHead, err := isRegularNoSymlink(filepath.Join(dir, gitHeadFile))
	if err != nil {
		return err
	}

	if !hasHead {
		return fmt.Errorf("missing regular %s in %s", gitHeadFile, dir)
	}

	hasCommonFile, err := isRegularNoSymlink(filepath.Join(dir, gitCommonDir))
	if err != nil {
		return err
	}

	if hasCommonFile {
		return nil
	}

	return validateCommonGitDir(dir)
}

// validateCommonGitDir verifies that dir is a real, non-symlinked common Git
// directory containing a regular HEAD file and real objects/ and refs/
// directories.
func validateCommonGitDir(dir string) error {
	if err := requireDirNoSymlink(dir, "commondir"); err != nil {
		return err
	}

	hasHead, err := isRegularNoSymlink(filepath.Join(dir, gitHeadFile))
	if err != nil {
		return err
	}

	hasObjects, err := isDirNoSymlink(filepath.Join(dir, gitObjectsDir))
	if err != nil {
		return err
	}

	hasRefs, err := isDirNoSymlink(filepath.Join(dir, gitRefsDir))
	if err != nil {
		return err
	}

	if !hasHead || !hasObjects || !hasRefs {
		return fmt.Errorf("directory %s is not a valid git repository", dir)
	}

	return nil
}

// isRegularNoSymlink reports whether path exists as a regular non-symlink file.
// Symlinks return fsx.ErrPathEscape.
func isRegularNoSymlink(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("lstat %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%w: refusing to follow symlinked git metadata %s", fsx.ErrPathEscape, path)
	}

	return info.Mode().IsRegular(), nil
}

// isDirNoSymlink reports whether path exists as a non-symlink directory.
// Symlinks return fsx.ErrPathEscape.
func isDirNoSymlink(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("lstat %s: %w", path, err)
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%w: refusing to follow symlinked git metadata %s", fsx.ErrPathEscape, path)
	}

	return info.IsDir(), nil
}

// validateExcludePathNoSymlinks verifies that excludePath lies beneath
// commonDir and that no existing path component between commonDir and
// excludePath (e.g. info or info/exclude) is a symbolic link. Missing
// components (such as an absent info/ directory) are permitted.
func validateExcludePathNoSymlinks(commonDir, excludePath string) error {
	cleanBase := filepath.Clean(commonDir)
	cleanTarget := filepath.Clean(excludePath)

	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil || rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: git exclude path %s escapes %s", fsx.ErrPathEscape, cleanTarget, cleanBase)
	}

	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := cleanBase

	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}

		cur = filepath.Join(cur, seg)

		info, lstatErr := os.Lstat(cur)
		if lstatErr != nil {
			if errors.Is(lstatErr, fs.ErrNotExist) {
				return nil
			}

			return fmt.Errorf("lstat %s: %w", cur, lstatErr)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: git exclude path traverses symlink at %s", fsx.ErrPathEscape, cur)
		}

		isLeaf := i == len(parts)-1
		if !isLeaf && !info.IsDir() {
			return fmt.Errorf("git exclude path component %s is not a directory", cur)
		}
	}

	return nil
}

// TrackedPaths returns the subset of relPaths under repoRoot that have at least
// one Git-tracked file. If repoRoot contains a .git entry but the git binary is
// unavailable, all deduplicated relPaths are conservatively returned as tracked.
func TrackedPaths(ctx context.Context, repoRoot string, relPaths []string) ([]string, error) {
	if len(relPaths) == 0 {
		return []string{}, nil
	}

	if err := validateTrackedRelPaths(relPaths); err != nil {
		return nil, err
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
	args = append(args, relPaths...)

	stdout, _, err := runGit(ctx, repoRoot, args...)
	if err != nil {
		if errors.Is(err, ErrGitUnavailable) {
			return dedupeStrings(relPaths), nil
		}

		return nil, err
	}

	return matchTrackedPaths(relPaths, stdout), nil
}

// validateTrackedRelPaths ensures every candidate path for TrackedPaths is a
// safe, non-empty relative path without leading hyphens or parent traversal.
func validateTrackedRelPaths(relPaths []string) error {
	for _, p := range relPaths {
		if p == "" {
			return newSourceError("tracked path must not be empty", "")
		}

		if strings.HasPrefix(p, "-") {
			return newSourceError(fmt.Sprintf("path %q must not start with '-'", p), "")
		}

		if filepath.IsAbs(p) {
			return newSourceError(fmt.Sprintf("path %q must be relative to repository root", p), "")
		}

		if sourceurl.HasParentTraversal(p) {
			return newSourceError(fmt.Sprintf("path %q must not contain '..'", p), "")
		}
	}

	return nil
}

// dedupeStrings returns a copy of items with duplicate entries removed while
// preserving first-seen order.
func dedupeStrings(items []string) []string {
	out := make([]string, 0, len(items))
	seen := map[string]struct{}{}

	for _, item := range items {
		if _, dup := seen[item]; dup {
			continue
		}

		seen[item] = struct{}{}
		out = append(out, item)
	}

	return out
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
// sanitized repository environment, non-interactive prompting disabled, and an
// explicit timeout.
func runGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	timeout, err := GitTimeout(envLookupFromContext(ctx))
	if err != nil {
		return "", "", err
	}

	gitPath, err := exec.LookPath("git")
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrGitUnavailable, err)
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	fullArgs := make([]string, 0, 8+len(args))
	fullArgs = append(
		fullArgs,
		"-c",
		"protocol.ext.allow=never",
		"-c",
		"core.hooksPath=/dev/null",
		"-c",
		"submodule.recurse=false",
		"-c",
		"core.fsmonitor=false",
	)
	fullArgs = append(fullArgs, args...)

	//nolint:gosec // gitPath comes from LookPath and args are hardened
	cmd := exec.CommandContext(runCtx, gitPath, fullArgs...)
	cmd.WaitDelay = gitWaitDelay

	if dir != "" {
		cmd.Dir = dir
	}

	cmd.Env = sanitizedGitEnv(os.Environ())

	stdout := newLimitedBuffer(maxGitOutputBytes)
	stderr := newLimitedBuffer(maxGitOutputBytes)

	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.String(), stderr.String(), fmt.Errorf("%w: %w", ErrGitFailed, ctx.Err())
		}

		return stdout.String(), stderr.String(), formatGitRunError(
			runCtx,
			timeout,
			stderr.String(),
			err,
		)
	}

	if stdout.truncated || stderr.truncated {
		return "", "", fmt.Errorf(
			"%w: git output exceeded %d byte limit",
			ErrGitFailed,
			maxGitOutputBytes,
		)
	}

	return stdout.String(), stderr.String(), nil
}

// maxGitOutputBytes caps captured stdout and stderr per git subprocess so a
// misbehaving remote or hook cannot exhaust memory before timeout.
const maxGitOutputBytes = 16 << 20

// limitedBuffer wraps bytes.Buffer and silently discards bytes beyond limit
// while reporting len(p) to callers so git subprocesses never fail with a
// spurious short-write error on verbose output.
type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

// newLimitedBuffer returns a limitedBuffer retaining up to limit bytes.
func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{limit: limit}
}

// Write appends up to the remaining capacity to buf and discards any overflow.
func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		if len(p) > 0 {
			b.truncated = true
		}

		return len(p), nil
	}

	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
	} else {
		_, _ = b.buf.Write(p)
	}

	return len(p), nil
}

// String returns the retained output.
func (b *limitedBuffer) String() string {
	return b.buf.String()
}

// sanitizedGitEnv strips repository-override variables (such as GIT_DIR and
// GIT_WORK_TREE) that would cause git to ignore cmd.Dir inside Git hooks, while
// preserving SSH/credential settings and disabling interactive prompts.
func sanitizedGitEnv(environ []string) []string {
	env := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		if isGitRepoOverrideEnv(key) || key == "GIT_TERMINAL_PROMPT" {
			continue
		}

		env = append(env, kv)
	}

	return append(env, "GIT_TERMINAL_PROMPT=0")
}

// isGitRepoOverrideEnv reports whether key overrides Git's repository or work
// tree discovery.
func isGitRepoOverrideEnv(key string) bool {
	switch key {
	case "GIT_DIR",
		"GIT_WORK_TREE",
		"GIT_COMMON_DIR",
		"GIT_INDEX_FILE",
		"GIT_OBJECT_DIRECTORY",
		"GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_NAMESPACE",
		"GIT_SUPER_PREFIX":
		return true
	default:
		return false
	}
}

// formatGitRunError classifies a failed git subprocess into a per-invocation
// timeout or stderr-backed execution error while preserving runErr in the chain.
func formatGitRunError(
	runCtx context.Context,
	timeout time.Duration,
	stderrText string,
	runErr error,
) error {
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
		return fmt.Errorf(
			"%w: %s: %w",
			ErrGitFailed,
			errMsg,
			runErr,
		)
	}

	return fmt.Errorf("%w: %w", ErrGitFailed, runErr)
}

// validateGitRemoteArg validates a remote repository argument before passing it
// to git, blocking option injection, skills.sh hosts, remote-helper syntax
// ("::"), disallowed schemes (such as git+ssh://, http://, file://), and
// non-git@ SCP remotes while allowing explicit local filesystem paths for
// offline tests.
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

	lower := strings.ToLower(repoURL)
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "ssh://") {
		if u, err := url.Parse(repoURL); err == nil && isSkillsShHost(u.Hostname()) {
			return newSourceError(
				fmt.Sprintf("skills.sh URL must be resolved locally before invoking git: %q", repoURL),
				"",
			)
		}

		return validateRemoteURL(repoURL, false)
	}

	if strings.Contains(repoURL, "::") {
		return newSourceError(fmt.Sprintf("disallowed git remote-helper transport in %q", repoURL), "")
	}

	if strings.Contains(repoURL, "://") {
		return newSourceError(fmt.Sprintf("disallowed URL scheme in %q", repoURL), "")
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

// findGitRootByWalk walks up from an existing dir until a .git entry (file,
// directory, or symlink) is found. Stops on a broken .git symlink rather than
// climbing into an unrelated parent repository.
func findGitRootByWalk(dir string) (string, bool) {
	if dir == "" {
		return "", false
	}

	cur, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}

	if _, err := os.Stat(cur); err != nil {
		return "", false
	}

	cur = fsx.CanonicalPath(cur)

	for {
		if filepath.Base(cur) == dotGitName {
			return "", false
		}

		dotGit := filepath.Join(cur, dotGitName)
		if _, err := os.Lstat(dotGit); err == nil {
			// Verify the .git entry is not a dangling symlink before accepting cur.
			if _, statErr := os.Stat(dotGit); statErr != nil {
				return "", false
			}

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
