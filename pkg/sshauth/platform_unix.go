//go:build unix

package sshauth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/omniviewdev/systems-broker/internal/sshfile"
)

const (
	privateFileMode      os.FileMode = 0o600
	privateDirectoryMode os.FileMode = 0o700
	privateAccessMask    os.FileMode = 0o077
	untrustedWriteMask   os.FileMode = 0o022
)

func dialNativeAgent(ctx context.Context, path string) (agentConnection, error) {
	dialer := net.Dialer{Timeout: sshTimeout}
	return dialer.DialContext(ctx, "unix", path)
}

func openRegularFile(path string) (*os.File, error) {
	descriptor, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(descriptor), path)
	if file == nil {
		return nil, errors.Join(os.ErrInvalid, unix.Close(descriptor))
	}

	return file, nil
}

func checkPOSIXPrivateIdentity(file *os.File) error {
	info, err := ownedInfo(file)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&privateAccessMask != 0 {
		return &PermissionError{
			Path: file.Name(), Mode: info.Mode(), Problem: "is a private key that group or other users can access",
			Fix: "chmod 600 " + shellPath(file.Name()),
		}
	}

	return nil
}

func checkPOSIXEnrollmentPermissions(file *os.File, private bool) error {
	info, err := ownedInfo(file)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&untrustedWriteMask != 0 {
		return &PermissionError{
			Path: file.Name(), Mode: info.Mode(), Problem: "is writable by group or other users",
			Fix: "chmod go-w " + shellPath(file.Name()),
		}
	}
	if private {
		mode := privateFileMode
		if info.IsDir() {
			mode = privateDirectoryMode
		}
		if info.Mode().Perm() != mode {
			return &PermissionError{
				Path: file.Name(), Mode: info.Mode(),
				Problem: fmt.Sprintf("must have mode %04o to record trusted host keys", mode),
				Fix:     fmt.Sprintf("chmod %o %s", mode, shellPath(file.Name())),
			}
		}
	}

	return nil
}

func ownedInfo(file *os.File) (os.FileInfo, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	native, ok := info.Sys().(*syscall.Stat_t)
	uid := os.Geteuid()
	if !ok || uid < 0 || uint64(native.Uid) != uint64(uid) {
		return nil, ownerProblem(file.Name(), info, "you")
	}

	return info, nil
}

func ownerProblem(path string, info os.FileInfo, allowed string) error {
	return sshfile.OwnerProblem(path, info, allowed != "you")
}

// describeDirectory explains why checkTrustDirectoryChain rejected path.
func describeDirectory(path string, info os.FileInfo) error {
	if problem := posixDirectoryProblem(path, info); problem != nil {
		return problem
	}
	return &PermissionError{
		Path: path, Mode: info.Mode(),
		Problem: "has an access control list or alias that other users could use to change SSH trust",
		Fix:     "chmod -N " + shellPath(path),
	}
}

func posixDirectoryProblem(path string, info os.FileInfo) error {
	if !info.IsDir() {
		return fmt.Errorf("sshauth: %s is not a directory", path)
	}
	native, ok := info.Sys().(*syscall.Stat_t)
	uid := os.Geteuid()
	if !ok || uid < 0 || native.Uid != 0 && uint64(native.Uid) != uint64(uid) {
		return ownerProblem(path, info, "you or root")
	}
	if info.Mode().Perm()&untrustedWriteMask != 0 && info.Mode()&os.ModeSticky == 0 {
		return &PermissionError{
			Path: path, Mode: info.Mode(),
			Problem: "is a directory that group or other users can write, so they could replace SSH trust files",
			Fix:     "chmod go-w " + shellPath(path),
		}
	}
	return nil
}

func createPOSIXEnrollmentDirectory(root *os.Root, name string) error {
	if err := root.Mkdir(name, privateDirectoryMode); err != nil {
		return err
	}
	if err := root.Chmod(name, privateDirectoryMode); err != nil {
		return errors.Join(err, root.Remove(name))
	}

	return nil
}

func createPOSIXEnrollmentFile(root *os.Root, name string) (*os.File, error) {
	file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL|os.O_APPEND, privateFileMode)
	if err != nil {
		return nil, err
	}
	if checkErr := file.Chmod(privateFileMode); checkErr != nil {
		return nil, errors.Join(checkErr, file.Close(), root.Remove(name))
	}

	return file, nil
}

func openEnrollmentFile(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDWR|os.O_APPEND|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}

func trustedPOSIXDirectoryComponent(info os.FileInfo) bool {
	return posixDirectoryProblem(info.Name(), info) == nil
}

func checkPOSIXTrustFileAuthority(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	native, ok := info.Sys().(*syscall.Stat_t)
	uid := os.Geteuid()
	if !ok || uid < 0 || native.Uid != 0 && uint64(native.Uid) != uint64(uid) {
		return ownerProblem(file.Name(), info, "you or root")
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("sshauth: %s is not a regular file", file.Name())
	}
	if info.Mode().Perm()&untrustedWriteMask != 0 {
		return &PermissionError{
			Path: file.Name(), Mode: info.Mode(),
			Problem: "is a known-hosts file that group or other users can write",
			Fix:     "chmod go-w " + shellPath(file.Name()),
		}
	}

	return nil
}
