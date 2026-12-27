//go:build unix

package sshconfig

import (
	"errors"
	"os"
	"path/filepath"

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

func systemConfigSource() (configSource, error) {
	return systemSourceIn("/etc/ssh/ssh_config", "/usr/etc/ssh/ssh_config"), nil
}

// systemSourceIn returns primary, or vendor when primary is absent and vendor
// exists: openSUSE's OpenSSH reads its vendor file /usr/etc/ssh/ssh_config in
// place of an absent /etc/ssh/ssh_config. Like its stat check, the test
// follows symlinks, so a dangling symlink counts as absent. Relative Include
// lines of either file resolve against primary's directory, /etc/ssh, as
// "ssh -G -v" shows on openSUSE Tumbleweed.
func systemSourceIn(primary, vendor string) configSource {
	source := configSource{path: primary, includeDir: filepath.Dir(primary), system: true}
	if _, err := os.Stat(primary); !errors.Is(err, os.ErrNotExist) {
		return source
	}
	if _, err := os.Stat(vendor); err == nil {
		source.path = vendor
	}
	return source
}
