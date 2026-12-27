//go:build unix

package bootstrap

import (
	"os"

	"golang.org/x/sys/unix"
)

// openManifest never blocks: a FIFO swapped in after the regular-file check
// opens at once and is then refused by the descriptor check.
func openManifest(path string) (*os.File, error) {
	descriptor, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(descriptor), path), nil
}
