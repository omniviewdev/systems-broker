//go:build !linux && !darwin

package host

import (
	"context"

	"github.com/shirou/gopsutil/v4/mem"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func nativePhysicalMemory(ctx context.Context, _ *v1.Host, _ *v1.Metadata) (uint64, uint64, error) {
	memory, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return 0, 0, err
	}
	return memory.Total, memory.Available, nil
}
