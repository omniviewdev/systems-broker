//go:build unix

package sshfile

import (
	"fmt"
	"os"
	"syscall"
)

const untrustedWriteMask os.FileMode = 0o022

// CheckWritable requires file to be owned by the current user or root and
// not writable by group or other users, as OpenSSH requires of its
// configuration files.
func CheckWritable(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if problem := OwnerProblem(file.Name(), info, true); problem != nil {
		return problem
	}
	if info.Mode().Perm()&untrustedWriteMask != 0 {
		return &PermissionError{
			Path: file.Name(), Mode: info.Mode(), Problem: "is writable by group or other users",
			Fix: "chmod go-w " + ShellPath(file.Name()),
		}
	}
	return nil
}

// OwnerProblem reports a path owned by someone other than the current user,
// or than root when root is allowed.
func OwnerProblem(path string, info os.FileInfo, rootAllowed bool) error {
	native, ok := info.Sys().(*syscall.Stat_t)
	uid := os.Geteuid()
	if ok && uid >= 0 && (uint64(native.Uid) == uint64(uid) || rootAllowed && native.Uid == 0) {
		return nil
	}
	owner, allowed := "an unknown user", "you"
	if ok {
		owner = fmt.Sprintf("uid %d", native.Uid)
	}
	if rootAllowed {
		allowed = "you or root"
	}
	return &PermissionError{
		Path: path, Mode: info.Mode(), Problem: "is owned by " + owner + ", not " + allowed,
		// Another user may have written it: adopting it unread would trust that content.
		Fix: "inspect " + ShellPath(path) + " first; only if its content is yours, run: sudo chown \"$(id -un)\" " +
			ShellPath(path),
	}
}
