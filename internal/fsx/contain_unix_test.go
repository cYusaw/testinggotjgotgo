//go:build unix

package fsx_test

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/not-lucky/ars/internal/fsx"
)

func TestStoreReaderRejectsFIFO(t *testing.T) {
	t.Parallel()

	storeDir := t.TempDir()
	fifoSkill := filepath.Join(storeDir, "fifo-skill")
	mustMkdirAll(t, fifoSkill)

	fifoPath := filepath.Join(fifoSkill, skillMarkdownName)
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo %s: %v", fifoPath, err)
	}

	reader, err := fsx.OpenStoreReader(storeDir)
	if err != nil {
		t.Fatalf("OpenStoreReader() error = %v", err)
	}

	defer func() {
		_ = reader.Close()
	}()

	if _, err := reader.ReadSkillFile("fifo-skill", skillMarkdownName); !errors.Is(err, fsx.ErrNotRegularFile) {
		t.Fatalf("ReadSkillFile(FIFO) err = %v, want ErrNotRegularFile", err)
	}
}
