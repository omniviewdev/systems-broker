//go:build !windows

package sshtest

import (
	"os"
	"testing"
)

// PrivateDir returns a new temporary directory that only the current user
// can use: mode 0700, as SSH requires of private paths.
func PrivateDir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	// A directory needs its search bit; 0700 gives nothing to others.
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // See above.
		t.Fatal(err)
	}
	return dir
}

// WritePrivateFile writes data to a new file at path that only the current
// user can read or change, such as a private key: mode 0600.
func WritePrivateFile(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
