//go:build !darwin && !linux

package client

import (
	"context"
	"os/exec"
)

func localBrokerCommand(ctx context.Context, path string, args []string, _ bool) (*exec.Cmd, func() error) {
	return exec.CommandContext(ctx, path, args...), nil
}
