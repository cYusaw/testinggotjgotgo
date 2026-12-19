// Tests for deterministic SHA-256 skill directory hashing, noise filtering,
// executable-bit sensitivity, and symlinked-root canonicalization.

package fsx_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
)

func TestHashSkillDirIgnoresNoise(t *testing.T) {
	t.Parallel()

	dirA := t.TempDir()
	dirB := t.TempDir()

	for _, dir := range []string{dirA, dirB} {
		mustWriteFile(t, filepath.Join(dir, skillMarkdownName), "# Skill\n", 0o600)
	}

	for _, nd := range []string{".git", "__pycache__"} {
		mustMkdirAll(t, filepath.Join(dirB, nd))
		mustWriteFile(t, filepath.Join(dirB, nd, "junk"), "noise", 0o600)
	}

	for _, nf := range []string{".DS_Store", "Thumbs.db", "._SKILL.md", "helper.pyc"} {
		mustWriteFile(t, filepath.Join(dirB, nf), "noise", 0o600)
	}

	hashA, err := fsx.HashSkillDir(dirA)
	if err != nil {
		t.Fatalf("HashSkillDir(dirA) error = %v", err)
	}

	hashB, err := fsx.HashSkillDir(dirB)
	if err != nil {
		t.Fatalf("HashSkillDir(dirB) error = %v", err)
	}

	if !strings.HasPrefix(hashA, "sha256:") || len(hashA) != len("sha256:")+64 {
		t.Fatalf("unexpected hash format: %q", hashA)
	}

	if hashA != hashB {
		t.Fatalf("noise affected hash: %s != %s", hashA, hashB)
	}
}

func TestHashSkillDirDetectsModeFlip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	mustWriteFile(t, script, "#!/bin/sh\necho hi\n", 0o644)

	before, err := fsx.HashSkillDir(dir)
	if err != nil {
		t.Fatalf("HashSkillDir(before) error = %v", err)
	}

	mustChmod(t, script, 0o755)

	after, err := fsx.HashSkillDir(dir)
	if err != nil {
		t.Fatalf("HashSkillDir(after) error = %v", err)
	}

	if before == after {
		t.Fatalf("hash did not change on 0644 -> 0755 mode flip: %s", before)
	}
}

func TestHashSkillDirSymlinkLoopImmunity(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mustSymlink(t, "b", filepath.Join(dir, "a"))
	mustSymlink(t, "a", filepath.Join(dir, "b"))

	h1, err := fsx.HashSkillDir(dir)
	if err != nil {
		t.Fatalf("HashSkillDir(loop) error = %v", err)
	}

	h2, err := fsx.HashSkillDir(dir)
	if err != nil {
		t.Fatalf("HashSkillDir(loop second) error = %v", err)
	}

	if h1 != h2 {
		t.Fatalf("non-deterministic hash on symlink loop: %s != %s", h1, h2)
	}
}

func TestHashSkillDirSymlinkedRoot(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realDir := filepath.Join(root, "real-skill")
	linkDir := filepath.Join(root, "linked-skill")

	mustMkdirAll(t, realDir)
	mustWriteFile(t, filepath.Join(realDir, skillMarkdownName), "# Real\n", 0o644)
	mustSymlink(t, realDir, linkDir)

	realHash, err := fsx.HashSkillDir(realDir)
	if err != nil {
		t.Fatalf("HashSkillDir(real) error = %v", err)
	}

	linkHash, err := fsx.HashSkillDir(linkDir)
	if err != nil {
		t.Fatalf("HashSkillDir(link) error = %v", err)
	}

	if realHash != linkHash {
		t.Fatalf("symlinked dir hash mismatch: %s != %s", linkHash, realHash)
	}
}

func TestHashSkillDirSkipsRegularGitFile(t *testing.T) {
	t.Parallel()

	dirA := t.TempDir()
	dirB := t.TempDir()

	mustWriteFile(t, filepath.Join(dirA, skillMarkdownName), "# Same\n", 0o644)
	mustWriteFile(t, filepath.Join(dirB, skillMarkdownName), "# Same\n", 0o644)
	mustWriteFile(t, filepath.Join(dirB, ".git"), "gitdir: /host/path/.git/worktrees/y\n", 0o644)

	hashA, err := fsx.HashSkillDir(dirA)
	if err != nil {
		t.Fatalf("HashSkillDir(dirA) error = %v", err)
	}

	hashB, err := fsx.HashSkillDir(dirB)
	if err != nil {
		t.Fatalf("HashSkillDir(dirB) error = %v", err)
	}

	if hashA != hashB {
		t.Fatalf("regular .git file affected hash: %s != %s", hashA, hashB)
	}
}
