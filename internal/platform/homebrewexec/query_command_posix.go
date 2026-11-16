//go:build darwin || linux

package homebrewexec

import (
	"os/exec"
	"syscall"
)

func configureNativeQueryCommand(command *exec.Cmd) error {
	// A new session prevents inheriting the foreground owner's controlling TTY.
	// Native trusted code is not prevented from acquiring other capabilities.
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return nil
}
