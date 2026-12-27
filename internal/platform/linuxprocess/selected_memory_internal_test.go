//go:build linux

package linuxprocess

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestSelectedSmapsRollup(t *testing.T) {
	t.Parallel()
	const good = "Pss: 12 kB\nPrivate_Clean: 0 kB\nPrivate_Dirty: 4 kB\nPrivate_Hugetlb: 8 kB\nPss_Anon: 9 kB\n"
	pss, private, err := parseSmapsRollup([]byte(good))
	if err != nil || pss != 12<<10 || private != 12<<10 {
		t.Fatalf("smaps_rollup: pss=%d private=%d err=%v", pss, private, err)
	}
	for _, bad := range []string{"Pss: 1 kB\nPrivate_Clean: 0 kB\n", good + "Pss: 0 kB\n", good + "Private_Hugetlb: 1 B\n"} {
		if _, _, parseSmapsRollupErr := parseSmapsRollup([]byte(bad)); parseSmapsRollupErr == nil {
			t.Fatalf("accepted malformed smaps_rollup %q", bad)
		}
	}
}

func TestSelectedCgroupV1AndV2Membership(t *testing.T) {
	dir := t.TempDir()
	fixtureWrite(t, dir, "proc/self/mountinfo", "12 1 0:12 /legacy /sys/memory rw - cgroup cgroup rw,memory\n"+
		"13 1 0:13 /delegated /sys/path\\040with\\040space rw - cgroup2 cgroup rw\n"+
		"14 1 0:14 / /sys/cpu rw - cgroup cgroup rw,cpu,cpuacct\n")
	fixtureWrite(t, dir, "proc/42/cgroup", "4:memory:/legacy/task\n0::/delegated/task\n")
	fixtureWrite(t, dir, "sys/memory/task/memory.usage_in_bytes", "0\n")
	page := uint64(os.Getpagesize())
	sentinel := uint64(math.MaxInt64) / page * page
	if strconv.IntSize == 32 {
		sentinel = uint64(math.MaxInt32) * page
	}
	fixtureWrite(t, dir, "sys/memory/task/memory.limit_in_bytes", fmt.Sprintf("%d\n", sentinel))
	fixtureWrite(t, dir, "sys/memory/task/memory.failcnt", "11\n")
	fixtureWrite(t, dir, "sys/path with space/task/cpu.max", "12500 100000\n")
	fixtureWrite(t, dir, "sys/path with space/task/memory.max", "4321\n")
	fixtureWrite(t, dir, "sys/path with space/task/cpu.stat", "usage_usec 4200\nnr_periods 12\nnr_throttled 5\n")
	fixtureWrite(t, dir, "sys/path with space/task/pids.current", "3\n")
	fixtureWrite(t, dir, "sys/path with space/task/pids.max", "max\n")
	probe := newProbe(dir, false)
	root, proc, err := probe.openRoots()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	defer proc.Close()
	target, err := proc.OpenRoot("42")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	s := &scan{p: probe, ctx: t.Context(), remaining: selectedProcBytes}
	got := s.detailCgroup(root, proc, target)
	if got.GetMemoryVersion() != "v1" || got.GetCpuVersion() != "v2" || !got.GetMemoryUnlimited() ||
		got.MemoryMaxBytes != nil || got.MemoryCurrentBytes == nil || got.GetMemoryCurrentBytes() != 0 ||
		got.GetCpuQuotaUs() != 12500 || got.GetCpuPeriodUs() != 100000 {
		t.Fatalf("hybrid controllers or v1 sentinel misread: %v", got)
	}
	if got.GetMemoryLimitEvents() != 11 || got.GetCpuPeriods() != 12 || got.GetCpuThrottledPeriods() != 5 ||
		got.GetCpuGroupIdentity() == "" || got.GetMemoryGroupIdentity() == got.GetCpuGroupIdentity() ||
		got.GetTasksVersion() != "v2" || got.GetTasksCurrent() != 3 || !got.GetTasksUnlimited() || got.TasksMax != nil {
		t.Fatalf("hybrid pressure or task counters misread: %v", got)
	}
	beforeCPU := got.GetCpuGroupIdentity()

	fixtureWrite(t, dir, "proc/42/cgroup", "4:memory:/legacy/task\n5:cpu,cpuacct:/task\n0::/delegated/task\n")
	fixtureWrite(t, dir, "sys/memory/task/memory.limit_in_bytes", "4194304\n")
	fixtureWrite(t, dir, "sys/cpu/task/cpu.cfs_quota_us", "-1\n")
	fixtureWrite(t, dir, "sys/cpu/task/cpu.cfs_period_us", "100000\n")
	fixtureWrite(t, dir, "sys/cpu/task/cpu.stat", "nr_periods 0\nnr_throttled 0\n")
	got = s.detailCgroup(root, proc, target)
	if got.GetMemoryMaxBytes() != 4194304 || got.GetMemoryUnlimited() || got.GetCpuVersion() != "v1" ||
		!got.GetCpuUnlimited() || got.CpuQuotaUs != nil || got.GetCpuPeriodUs() != 100000 {
		t.Fatalf("v1 limits misread: %v", got)
	}
	if got.GetCpuGroupIdentity() == "" || got.GetCpuGroupIdentity() == beforeCPU || got.CpuPeriods == nil ||
		got.GetCpuPeriods() != 0 || got.CpuThrottledPeriods == nil || got.GetCpuThrottledPeriods() != 0 {
		t.Fatalf("v1 bandwidth or controller migration misread: %v", got)
	}

	fixtureWrite(t, dir, "proc/42/cgroup", "4:memory:/legacy-sibling/task\n0::/delegated/task\n")
	got = s.detailCgroup(root, proc, target)
	if got.GetMemoryMaxStatus() != v1.Code_UNSUPPORTED || got.GetMemoryUnlimited() || got.MemoryMaxBytes != nil ||
		got.GetCpuQuotaUs() != 12500 {
		t.Fatalf("unmapped v1 membership fell back to another hierarchy: %v", got)
	}
	fixtureWrite(t, dir, "proc/42/cgroup", "0::/delegated/task\n")
	fixtureWrite(t, dir, "sys/path with space/task/memory.events", "max 90\n")
	got = s.detailCgroup(root, proc, target)
	if got.GetMemoryLimitEventsStatus() != v1.Code_UNSUPPORTED || got.MemoryLimitEvents != nil {
		t.Fatalf("hierarchical events masqueraded as local: %v", got)
	}
	fixtureWrite(t, dir, "sys/path with space/task/memory.events.local", "high 42\nmax 7\noom 6\n")
	got = s.detailCgroup(root, proc, target)
	if got.GetMemoryLimitEvents() != 7 || got.GetMemoryGroupIdentity() != got.GetCpuGroupIdentity() {
		t.Fatalf("local v2 max events misread: %v", got)
	}
	fixtureWrite(t, dir, "proc/42/cgroup", "0::/delegated/../task\n")
	got = s.detailCgroup(root, proc, target)
	if got.GetCpuStatus() != v1.Code_INTERNAL || got.CpuQuotaUs != nil {
		t.Fatalf("unsafe membership produced metrics: %v", got)
	}
}
