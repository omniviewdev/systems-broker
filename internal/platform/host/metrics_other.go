//go:build !linux

package host

import (
	"context"
	"fmt"
	"runtime"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func collectCPUs(ctx context.Context, h *v1.Host, m *v1.Metadata) error {
	for _, perCPU := range []bool{false, true} {
		if err := ctx.Err(); err != nil {
			return err
		}
		times, timesErr := nativeCPUTimes(ctx, perCPU, m)
		if timesErr != nil {
			limitation(m, fmt.Sprintf("CPU counters unavailable (per_cpu=%t)", perCPU))
			continue
		}
		if len(times) > maxRecords-1 {
			times = times[:maxRecords-1]
			limitation(m, "CPU scan reached 65536-entry cap")
		}
		if err := appendCPUs(ctx, h, m, times, perCPU); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func collectMemory(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	total, available, memoryErr := nativePhysicalMemory(ctx, h, m)
	if memoryErr != nil {
		limitation(m, "physical memory counters unavailable")
	} else {
		h.MemoryTotalBytes, h.MemoryAvailableBytes = total, available
	}
	if runtime.GOOS == osWindows || ctx.Err() != nil {
		return
	}
	swap, swapErr := mem.SwapMemoryWithContext(ctx)
	if swapErr != nil {
		limitation(m, "swap counters unavailable")
	} else {
		h.SwapTotalBytes, h.SwapFreeBytes = swap.Total, swap.Free
	}
}

func appendCPUs(ctx context.Context, h *v1.Host, m *v1.Metadata, times []cpu.TimesStat, perCPU bool) error {
	for i := range times {
		if err := ctx.Err(); err != nil {
			return err
		}
		index := uint32(AggregateCPUIndex)
		if perCPU {
			h.LogicalCpus++
			var indexErr error
			index, indexErr = cpuIndex(times[i].CPU)
			if indexErr != nil {
				limitation(m, "unrecognized native CPU index")
				continue
			}
		}
		converted, valid := convertCPU(index, &times[i])
		if !valid {
			limitation(m, "invalid or overflowing CPU counter omitted")
			continue
		}
		h.Cpus = append(h.GetCpus(), converted)
	}
	return nil
}
