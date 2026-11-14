//go:build unix

package packages

import (
	"os"

	"golang.org/x/sys/unix"
)

func openNative(path string) (*os.File, error) {
	// Nonblocking and no-follow keep a pathname race from blocking on a FIFO
	// or following a substituted final symlink. The caller still verifies fstat.
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "dpkg-status"), nil
}
