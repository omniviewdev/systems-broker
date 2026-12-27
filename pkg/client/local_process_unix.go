//go:build darwin || linux

package client

import (
	"context"
	"errors"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

func localBrokerCommand(ctx context.Context, path string, args []string, allowLogs bool) (*exec.Cmd, func() error) {
	if !allowLogs {
		return exec.CommandContext(ctx, path, args...), nil
	}
	// Wire shutdown owns cancellation. CommandContext would kill the broker
	// before it could cancel readers and reap its native child processes.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, func() error {
		process := cmd.Process
		// Only signal the private group configured for this process.
		if err := process.Signal(syscall.Signal(0)); err != nil {
			return err
		}
		pgid, err := unix.Getpgid(process.Pid)
		if err != nil || pgid != process.Pid {
			return process.Kill()
		}
		err = unix.Kill(-pgid, unix.SIGKILL)
		if errors.Is(err, unix.ESRCH) {
			return nil
		}
		return err
	}
}
