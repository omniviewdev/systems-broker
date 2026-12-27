package host

import (
	"context"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// perfLevels is the per-performance-level CPU counts that the kernel reports.
type perfLevels struct {
	levels                  []*v1.CPUPerformanceLevel
	logicalSum, physicalSum uint64
}

// readPerfLevels reads up to count performance levels, stopping at the first
// level that is missing or inconsistent. It reports false if ctx ended.
func readPerfLevels(ctx context.Context, count uint32) (perfLevels, bool) {
	var found perfLevels
	for i := range count {
		if ctx.Err() != nil {
			return perfLevels{}, false
		}
		prefix := "hw.perflevel" + strconv.FormatUint(uint64(i), 10) + "."
		name, nameErr := unix.Sysctl(prefix + "name")
		name = strings.TrimSpace(name)
		l, lErr := unix.SysctlUint32(prefix + "logicalcpu")
		p, pErr := unix.SysctlUint32(prefix + "physicalcpu")
		if nameErr != nil || name == "" || len(name) > 64 || lErr != nil || pErr != nil || p > l {
			break
		}
		found.logicalSum += uint64(l)
		found.physicalSum += uint64(p)
		found.levels = append(found.levels, &v1.CPUPerformanceLevel{Name: name, LogicalCpus: &l, PhysicalCores: &p})
	}
	return found, true
}

func readCPUTopology(ctx context.Context, ids []uint32) *v1.CPUTopology {
	logical, err := unix.SysctlUint32("hw.logicalcpu")
	if err != nil || int(logical) != len(ids) {
		return nil
	}
	t := &v1.CPUTopology{LogicalCpus: &logical}
	if physical, physicalErr := unix.SysctlUint32("hw.physicalcpu"); physicalErr == nil &&
		physical > 0 && physical <= logical {
		t.PhysicalCores = &physical
	}
	// Mach processor-load slots have no documented relation to sysctl's
	// performance levels. Publish native counts and names, never lane labels.
	if count, countErr := unix.SysctlUint32("hw.nperflevels"); countErr == nil &&
		count > 1 && count <= maxPerformanceLevels {
		found, ok := readPerfLevels(ctx, count)
		if !ok {
			return nil
		}
		if len(found.levels) == int(count) && found.logicalSum == uint64(logical) &&
			(t.PhysicalCores == nil || found.physicalSum == uint64(t.GetPhysicalCores())) {
			t.PerformanceLevels = found.levels
		}
	}
	if after, afterErr := unix.SysctlUint32("hw.logicalcpu"); afterErr != nil || after != logical {
		return nil
	}
	return t
}
