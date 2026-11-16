//go:build !darwin && !linux

package homebrewexec

import (
	"errors"
	"os/exec"
)

func configureNativeQueryCommand(_ *exec.Cmd) error {
	return errors.New("native Homebrew query sessions are unsupported on this operating system")
}
