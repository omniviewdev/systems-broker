package host

import (
	"context"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func readCPUTopology(ctx context.Context, ids []uint32) *v1.CPUTopology {
	logical, err := unix.SysctlUint32("hw.logicalcpu")
	if err != nil || logical != uint32(len(ids)) {
		return nil
	}
	t := &v1.CPUTopology{LogicalCpus: &logical}
	if physical, err := unix.SysctlUint32("hw.physicalcpu"); err == nil && physical > 0 && physical <= logical {
		t.PhysicalCores = &physical
	}
	// Mach processor-load slots have no documented relation to sysctl's
	// performance levels. Publish native counts and names, never lane labels.
	if count, err := unix.SysctlUint32("hw.nperflevels"); err == nil && count > 1 && count <= maxPerformanceLevels {
		var logicalSum, physicalSum uint64
		for i := range count {
			if ctx.Err() != nil {
				return nil
			}
			prefix := "hw.perflevel" + strconv.FormatUint(uint64(i), 10) + "."
			name, nameErr := unix.Sysctl(prefix + "name")
			name = strings.TrimSpace(name)
			l, lErr := unix.SysctlUint32(prefix + "logicalcpu")
			p, pErr := unix.SysctlUint32(prefix + "physicalcpu")
			if nameErr != nil || name == "" || len(name) > 64 || lErr != nil || pErr != nil || p > l {
				break
			}
			logicalSum += uint64(l)
			physicalSum += uint64(p)
			t.PerformanceLevels = append(
				t.PerformanceLevels,
				&v1.CPUPerformanceLevel{Name: name, LogicalCpus: &l, PhysicalCores: &p},
			)
		}
		if len(t.PerformanceLevels) != int(count) || logicalSum != uint64(logical) ||
			t.PhysicalCores != nil && physicalSum != uint64(t.GetPhysicalCores()) {
			t.PerformanceLevels = nil
		}
	}
	if after, err := unix.SysctlUint32("hw.logicalcpu"); err != nil || after != logical {
		return nil
	}
	return t
}
