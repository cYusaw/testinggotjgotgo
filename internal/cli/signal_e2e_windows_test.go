//go:build windows

package cli

import "testing"

// assertAC29SIGINT is a no-op on Windows where POSIX SIGINT delivery differs.
func assertAC29SIGINT(t *testing.T) {
	t.Helper()
}
