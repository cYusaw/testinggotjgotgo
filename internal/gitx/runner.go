package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
// inGit=false with a nil error.
func ExcludeInfo(ctx context.Context, dir string) (string, bool, bool, error) {
	stdout, _, err := runGit(
		ctx,
		dir,
		"rev-parse",
		"--is-inside-work-tree",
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

// parseRevParseExcludeInfo interprets the four lines emitted by
// "git rev-parse --is-inside-work-tree --git-dir --git-common-dir --git-path info/exclude".
func parseRevParseExcludeInfo(dir, stdout string) (string, bool, bool, error) {
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) < 4 {
		return "", false, false, fmt.Errorf("%w: unexpected rev-parse output", ErrGitFailed)
	}

	if strings.TrimSpace(lines[0]) != "true" {
		return "", false, false, nil
	}

	baseDir := fsx.CanonicalPath(dir)
	gitDir := resolveAgainstDir(baseDir, strings.TrimSpace(lines[1]))
	commonDir := resolveAgainstDir(baseDir, strings.TrimSpace(lines[2]))
	excludePath := resolveAgainstDir(baseDir, strings.TrimSpace(lines[3]))

	isLinked := fsx.CanonicalPath(gitDir) != fsx.CanonicalPath(commonDir)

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
	isLinked := fsx.CanonicalPath(gitDir) != fsx.CanonicalPath(commonDir) ||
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

// readGitDirFile parses a ".git" file containing a "gitdir: <path>" pointer
// and verifies that the target directory exists.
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

			resolved := resolveAgainstDir(filepath.Dir(dotGitPath), target)

			info, statErr := os.Stat(resolved)
			if statErr != nil || !info.IsDir() {
				return "", fmt.Errorf("invalid gitdir target %q in %s", resolved, dotGitPath)
			}

			return resolved, nil
		}
	}

	return "", fmt.Errorf("missing gitdir pointer in %s", dotGitPath)
}

// readCommonDir resolves <gitDir>/commondir when present, resolving symlinks on
// gitDir first so relative commondir pointers (e.g. "../..") follow the real
// target directory.
func readCommonDir(gitDir string) string {
	realGitDir := fsx.CanonicalPath(gitDir)
	commonFile := filepath.Join(realGitDir, gitCommonDir)

	data, err := os.ReadFile(commonFile) //nolint:gosec // commonFile is resolved from a repository gitdir
	if err != nil {
		return gitDir
	}

	rel := strings.TrimSpace(string(data))
	if rel == "" {
		return gitDir
	}

	return resolveAgainstDir(realGitDir, rel)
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
