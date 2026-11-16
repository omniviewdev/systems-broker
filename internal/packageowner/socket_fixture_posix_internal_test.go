//go:build darwin || linux

package packageowner

import (
	"errors"
	"os"
	"path/filepath"
)

// makeSocketFixtureRoot allocates a private native transport fixture independently
// of testing's name-derived TempDir paths, which can exceed sockaddr_un limits.
// Callers own cleanup; the factory enforces room for a worker endpoint.
func makeSocketFixtureRoot() (string, error) {
	base, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		return "", err
	}
	root, err := os.MkdirTemp(base, "sbo-")
	if err != nil {
		return "", err
	}
	if err = validateSocketPath(filepath.Join(root, "owner.sock"), true); err != nil {
		return "", errors.Join(err, os.RemoveAll(root))
	}
	return root, nil
}
