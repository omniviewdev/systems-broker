//go:build !unix && !windows

package sshfile

import (
	"errors"
	"os"
)

// CheckWritable cannot verify file ownership on this platform and refuses.
func CheckWritable(file *os.File) error {
	return errors.New("ssh: ownership of " + file.Name() + " cannot be verified on this platform")
}
