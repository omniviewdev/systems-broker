package sshauth

import "github.com/omniviewdev/systems-broker/internal/sshfile"

// PermissionError reports a local SSH file or directory that another user
// could change or read, so it cannot be trusted. Problem says what is wrong
// with Path, and Fix is a command that corrects it. Mode is the observed
// POSIX mode; it is zero where the platform has no POSIX mode.
type PermissionError = sshfile.PermissionError

func shellPath(path string) string { return sshfile.ShellPath(path) }
