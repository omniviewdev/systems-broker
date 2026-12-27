//go:build darwin || linux

package serviceprocesses

import (
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// SampleClock returns the target's monotonic time, not a wall time or a transport timestamp.
func SampleClock() (uint64, error) {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &now); err != nil {
		return 0, extension.Status(v1.Code_INTERNAL, "native monotonic clock unavailable")
	}
	nano := now.Nano()
	if nano <= 0 {
		return 0, extension.Status(v1.Code_INTERNAL, "native monotonic clock unavailable")
	}
	return uint64(nano), nil
}
