//go:build unix

package sshconfig

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// openConfig opens without blocking, so a FIFO swapped in after the regular
// file check cannot hang the reader; the caller rechecks the descriptor.
func openConfig(path string) (*os.File, error) {
	descriptor, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(descriptor), path), nil
}

func systemConfigPath() (string, error) {
	return systemConfigPathIn("/etc/ssh/ssh_config", "/usr/etc/ssh/ssh_config"), nil
}

// systemConfigPathIn returns primary, or vendor when primary is absent and
// vendor exists: openSUSE's OpenSSH reads its vendor file /usr/etc/ssh/ssh_config
// in place of an absent /etc/ssh/ssh_config.
func systemConfigPathIn(primary, vendor string) string {
	if _, err := os.Lstat(primary); !errors.Is(err, os.ErrNotExist) {
		return primary
	}
	if _, err := os.Lstat(vendor); err == nil {
		return vendor
	}
	return primary
}
