//go:build !unix

package bootstrap

import "os"

// openManifest opens normally; FIFOs are a POSIX concern.
func openManifest(path string) (*os.File, error) {
	return os.Open(path)
}
