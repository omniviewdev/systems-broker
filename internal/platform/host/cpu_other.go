//go:build !linux && !darwin

package host

import (
	"context"

	"github.com/shirou/gopsutil/v4/cpu"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Only Windows' native CPU path is reachable. The probe rejects every other
// operating system before entering native collection.
func nativeCPUTimes(ctx context.Context, perCPU bool, _ *v1.Metadata) ([]cpu.TimesStat, error) {
	return cpu.TimesWithContext(ctx, perCPU)
}
