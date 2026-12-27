//go:build linux

package linuxcgroup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	statusMissing  = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_MISSING
	statusDisabled = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_CONTROLLER_DISABLED
	statusPSIOff   = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_PRESSURE_DISABLED
	statusDenied   = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_PERMISSION_DENIED
	statusBad      = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_MALFORMED
)

func TestResourceGroupsReadValuesThroughHeldGroups(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.group("machine.slice", fullGroup())
	f.group("machine.slice/vm-a.scope", fullGroup())
	f.group("machine.slice/vm-a.scope/vcpu", fullGroup())
	batch := f.collect(newProbe(f.root, false), 1, MaxGroups, "machine.slice")
	m := batch.GetMetadata()
	if !m.GetEnumerationComplete() || m.GetPartial() || m.GetHostId() != fixtureHost || m.GetBootId() != fixtureBoot ||
		m.GetNamespace() != fixtureNamespace || len(batch.GetRecords()) != 2 {
		t.Fatalf("depth-bounded fixture snapshot: %v", batch)
	}
	groups := groupsByPath(batch)
	root, scope := groups["machine.slice"], groups["machine.slice/vm-a.scope"]
	scopeID := f.inode("machine.slice/vm-a.scope")
	if root.GetRef().GetObjectId() != f.inode("machine.slice") || root.GetParent().GetPath() != "." ||
		root.GetParent().GetObjectId() != f.inode(".") || scope.GetParent().GetObjectId() != f.inode("machine.slice") ||
		scope.GetRef().GetObjectId() != scopeID || !scope.GetPopulated() || scope.GetFrozen() {
		t.Fatalf("identity: root=%v scope=%v", root, scope)
	}
	checkFullCPUAndMemory(t, scope)
	checkFullTasksIOAndPressure(t, scope)
}

func checkFullCPUAndMemory(t *testing.T, scope *v1.ResourceGroup) {
	t.Helper()
	cpu := scope.GetCpu()
	if cpu.GetUsageUsec() != 9000 || cpu.GetNrThrottled() != 4 || cpu.GetThrottledUsec() != 1200 ||
		cpu.GetMax().GetValue() != 50000 || cpu.GetMax().GetUnlimited() || cpu.GetPeriodUsec() != 100000 ||
		cpu.NrBursts == nil {
		t.Fatalf("cpu: %v", cpu)
	}
	memory := scope.GetMemory()
	if memory.GetCurrentBytes() != 4096000 || memory.GetPeakBytes() != 8192000 ||
		memory.GetMin().Value == nil || memory.GetMin().GetValue() != 0 || memory.GetMin().GetUnlimited() ||
		memory.GetLow().Value != nil || !memory.GetLow().GetUnlimited() || memory.GetHigh().GetValue() != 1<<30 ||
		!memory.GetMax().GetUnlimited() || memory.GetMax().Value != nil || memory.GetStat().GetAnonBytes() != 1000 ||
		memory.GetStat().GetWorkingsetRefaultFile() != 17 || memory.GetEvents().GetOomKill() != 1 ||
		memory.GetSwapPeakBytes() != 4096 || !memory.GetSwapMax().GetUnlimited() {
		t.Fatalf("memory: %v", memory)
	}
}

func checkFullTasksIOAndPressure(t *testing.T, scope *v1.ResourceGroup) {
	t.Helper()
	if scope.GetPids().GetCurrent() != 5 || scope.GetPids().GetPeak() != 9 ||
		!scope.GetPids().GetMax().GetUnlimited() ||
		scope.GetPids().EventsMax == nil {
		t.Fatalf("pids: %v", scope.GetPids())
	}
	devices := scope.GetIo().GetDevices()
	if len(devices) != 2 || devices[0].GetMajor() != 8 || devices[1].GetMajor() != 253 ||
		devices[0].GetWriteBytes() != 20 || devices[1].GetReadBytes() != 10 {
		t.Fatalf("io rows must stay per device, sorted and unsummed: %v", devices)
	}
	pressure := scope.GetPressure()
	if pressure.GetCpu().GetSome().GetTotalUs() != 4000 || pressure.GetCpu().GetFull().GetTotalUs() != 1000 ||
		pressure.GetIo().GetFull().GetTotalUs() != 20 {
		t.Fatalf("pressure: %v", pressure)
	}
}

func TestResourceGroupsSeparateAbsenceStates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// The parent enables only cpu and pids: memory and io files do not exist.
	f.group("limited", withFiles(fullGroup(), map[string]string{
		"cgroup.controllers": "cpu pids\n", "memory.current": "", "memory.peak": "", "memory.min": "", "memory.low": "",
		"memory.high": "", "memory.max": "", "memory.stat": "", "memory.events": "", "memory.swap.current": "",
		"memory.swap.peak": "", "memory.swap.max": "", "io.stat": "", "pids.peak": "",
		"cpu.pressure": "", "memory.pressure": "", "io.pressure": "", "cgroup.pressure": "0\n",
	}))
	// cpu disabled: throttling keys and cpu.max are absent, usage keys remain.
	f.group("nocpu", withFiles(fullGroup(), map[string]string{
		"cgroup.controllers": "memory pids io\n", "cpu.max": "", "memory.swap.peak": "", "cgroup.pressure": "",
		"cpu.stat": "usage_usec 1\nuser_usec 1\nsystem_usec 0\n", "cpu.pressure": "",
	}))
	batch := f.collect(newProbe(f.root, false), 0, MaxGroups, "limited", "nocpu")
	if batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("disabled and missing states are complete observations: %v", batch.GetMetadata())
	}
	groups := groupsByPath(batch)
	limited, nocpu := groups["limited"], groups["nocpu"]
	memory := limited.GetMemory()
	for _, status := range []v1.ResourceGroupFieldStatus{
		memory.GetCurrentStatus(), memory.GetMax().GetStatus(), memory.GetStatStatus(), memory.GetEventsStatus(),
		memory.GetSwapCurrentStatus(), limited.GetIo().GetStatus(),
	} {
		if status != statusDisabled {
			t.Fatalf("disabled controller reported as %s: %v", status, limited)
		}
	}
	if memory.CurrentBytes != nil || memory.GetMax().Value != nil || memory.GetMax().GetUnlimited() ||
		limited.GetPids().GetPeakStatus() != statusMissing || limited.GetPids().Peak != nil ||
		limited.GetPressure().GetCpuStatus() != statusPSIOff || limited.GetPressure().GetCpu() != nil {
		t.Fatalf("absent values must not look like zero or unlimited: %v", limited)
	}
	cpu := nocpu.GetCpu()
	if cpu.GetStatStatus() != statusOK || cpu.GetThrottlingStatus() != statusDisabled || cpu.NrPeriods != nil ||
		cpu.GetMax().GetStatus() != statusDisabled || nocpu.GetMemory().GetSwapPeakStatus() != statusMissing ||
		nocpu.GetPressure().GetCpuStatus() != statusMissing {
		t.Fatalf("cpu disabled or file missing: %v", nocpu)
	}
}

func TestResourceGroupsKernelWithoutPressure(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := os.Remove(filepath.Join(f.root, "proc/pressure/cpu")); err != nil {
		t.Fatal(err)
	}
	f.group("g", withFiles(fullGroup(), map[string]string{
		"cgroup.pressure": "", "cpu.pressure": "", "memory.pressure": "", "io.pressure": "",
	}))
	pressure := groupsByPath(f.collect(newProbe(f.root, false), 0, 1, "g"))["g"].GetPressure()
	if pressure.GetCpuStatus() != statusPSIOff || pressure.GetMemoryStatus() != statusPSIOff ||
		pressure.GetIoStatus() != statusPSIOff {
		t.Fatalf("kernel without PSI: %v", pressure)
	}
}

func TestResourceGroupsDeniedRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("file modes do not deny reads to root")
	}
	f := newFixture(t)
	f.group("g", fullGroup())
	for _, name := range []string{"memory.stat", "io.stat", "cpu.pressure"} {
		if err := os.Chmod(filepath.Join(f.path("g"), name), 0); err != nil {
			t.Fatal(err)
		}
	}
	batch := f.collect(newProbe(f.root, false), 0, 1, "g")
	group := groupsByPath(batch)["g"]
	if group.GetMemory().GetStatStatus() != statusDenied || group.GetMemory().GetStat() != nil ||
		group.GetIo().GetStatus() != statusDenied || len(group.GetIo().GetDevices()) != 0 ||
		group.GetPressure().GetCpuStatus() != statusDenied || group.GetMemory().GetCurrentStatus() != statusOK ||
		!batch.GetMetadata().GetPartial() || !limitation(batch, "fields denied: 3") {
		t.Fatalf("denied reads: %v %v", group, batch.GetMetadata())
	}
}

func TestResourceGroupsRemovedDuringReadYieldNoRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.group("parent", fullGroup())
	f.group("parent/gone", fullGroup())
	f.group("parent/kept", fullGroup())
	p := newProbe(f.root, false)
	p.hook = func(group, file string) {
		if group == "parent/gone" && file == "memory.max" {
			if err := os.RemoveAll(f.path(group)); err != nil {
				t.Error(err)
			}
		}
	}
	batch := f.collect(p, 1, MaxGroups, "parent")
	groups := groupsByPath(batch)
	if groups["parent/gone"] != nil || groups["parent/kept"] == nil || len(groups) != 2 ||
		!batch.GetMetadata().GetEnumerationComplete() || batch.GetMetadata().GetPartial() ||
		!limitation(batch, "groups removed during the read and omitted: 1") {
		t.Fatalf("removed group: %v", batch)
	}
}

func TestResourceGroupsReplacementNeverMixesLifetimes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.group("vm", fullGroup())
	p := newProbe(f.root, false)
	first := groupsByPath(f.collect(p, 0, 1, "vm"))["vm"]
	replaced := false
	p.hook = func(group, file string) {
		if file != "pids.current" || replaced {
			return
		}
		replaced = true
		if err := os.RemoveAll(f.path(group)); err != nil {
			t.Error(err)
		}
		f.group(group, withFiles(fullGroup(), map[string]string{"pids.current": "77\n", "memory.current": "1\n"}))
	}
	during := f.collect(p, 0, 1, "vm")
	if len(during.GetRecords()) != 0 {
		t.Fatalf("a group replaced during its read produced a record: %v", during)
	}
	p.hook = nil
	after := f.collect(p, 0, 1, "vm")
	second := groupsByPath(after)["vm"]
	if second.GetRef().GetObjectId() == first.GetRef().GetObjectId() ||
		after.GetRecords()[0].GetId() == recordID(first.GetRef()) ||
		second.GetPids().GetCurrent() != 77 || second.GetMemory().GetCurrentBytes() != 1 {
		t.Fatalf("replacement must be a new lifetime: first=%v second=%v", first.GetRef(), second)
	}
}

func recordID(ref *v1.ResourceGroupRef) string {
	return resourceRecordID(ref.GetHostId(), ref.GetBootId(), ref.GetNamespace(), ref.GetObjectId())
}

func TestResourceGroups4096Bound(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	minimal := map[string]string{"cgroup.controllers": "", "cgroup.events": "populated 0\nfrozen 0\n"}
	f.group("big", minimal)
	for i := range MaxGroups - 1 {
		f.group("big/g"+strconv.Itoa(i), minimal)
	}
	p := newProbe(f.root, false)
	batch, err := p.Collect(t.Context(), &v1.Request{Probe: Probe, Filter: &v1.Filter{
		ResourceGroups: &v1.ResourceGroupSelection{Roots: []string{"big"}, Depth: 1, MaxGroups: MaxGroups},
	}})
	if err != nil || len(batch.GetRecords()) != MaxGroups || !batch.GetMetadata().GetEnumerationComplete() ||
		batch.GetMetadata().GetPartial() || batch.GetRecords()[0].GetResourceGroup().GetCpu() != nil {
		t.Fatalf("4096 groups: err=%v records=%d metadata=%v", err, len(batch.GetRecords()), batch.GetMetadata())
	}
	f.group("big/extra", minimal)
	batch, err = p.Collect(t.Context(), &v1.Request{Probe: Probe, Filter: &v1.Filter{
		ResourceGroups: &v1.ResourceGroupSelection{Roots: []string{"big"}, Depth: 1, MaxGroups: MaxGroups},
	}})
	if err != nil || len(batch.GetRecords()) != MaxGroups || batch.GetMetadata().GetEnumerationComplete() ||
		!batch.GetMetadata().GetPartial() || !limitation(batch, "max_groups") {
		t.Fatalf("4097 groups must be an incomplete snapshot: err=%v metadata=%v", err, batch.GetMetadata())
	}
}

func TestResourceGroupsMalformedFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.group("bad", withFiles(fullGroup(), map[string]string{
		"io.stat":        "8:0 rbytes=1 wbytes=2\nnot-a-device rbytes=1\n",
		"cpu.stat":       "usage_usec 1\nuser_usec x\nsystem_usec 1\n",
		"memory.max":     "lots\n",
		"cgroup.events":  "populated 2\n",
		"memory.events":  "low 0\nhigh 0\nmax 1\nmax 2\noom 0\noom_kill 0\n",
		"pids.events":    "fork 1\n",
		"cpu.max":        "0 100000\n",
		"memory.current": "-1\n",
		"io.pressure":    "some avg10=x\n",
	}))
	batch := f.collect(newProbe(f.root, false), 0, 1, "bad")
	group := groupsByPath(batch)["bad"]
	for name, status := range map[string]v1.ResourceGroupFieldStatus{
		"io.stat": group.GetIo().GetStatus(), "cpu.stat": group.GetCpu().GetStatStatus(),
		"memory.max": group.GetMemory().GetMax().GetStatus(), "cgroup.events": group.GetEventsStatus(),
		"memory.events": group.GetMemory().GetEventsStatus(), "pids.events": group.GetPids().GetEventsStatus(),
		"cpu.max": group.GetCpu().GetMax().GetStatus(), "memory.current": group.GetMemory().GetCurrentStatus(),
		"io.pressure": group.GetPressure().GetIoStatus(),
	} {
		if status != statusBad {
			t.Errorf("%s reported %s", name, status)
		}
	}
	if len(group.GetIo().GetDevices()) != 0 || group.Populated != nil || group.GetCpu().UsageUsec != nil ||
		group.GetMemory().CurrentBytes != nil || !batch.GetMetadata().GetPartial() {
		t.Fatalf("malformed values leaked: %v", group)
	}
}

func TestResourceGroupsSelectionAndTraversal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.group("real", fullGroup())
	if err := os.Symlink("real", f.path("link")); err != nil {
		t.Fatal(err)
	}
	batch := f.collect(newProbe(f.root, false), 0, 2, "link", "absent")
	if len(batch.GetRecords()) != 0 || batch.GetMetadata().GetEnumerationComplete() ||
		!limitation(batch, "groups rejected") || !limitation(batch, "selected roots absent: 1") {
		t.Fatalf("symlinked root must be rejected, not followed: %v", batch)
	}
	for _, selection := range []*v1.ResourceGroupSelection{
		nil, {Roots: []string{"../etc"}, MaxGroups: 1}, {Roots: []string{"/real"}, MaxGroups: 1},
		{Roots: []string{"a//b"}, MaxGroups: 1}, {Roots: []string{"a/./b"}, MaxGroups: 1}, {Roots: []string{""}, MaxGroups: 1},
		{Roots: []string{"real/"}, MaxGroups: 1}, {Roots: []string{"real", "real"}, MaxGroups: 1},
		{Roots: []string{"real"}}, {Roots: []string{"real"}, MaxGroups: MaxGroups + 1},
		{Roots: []string{"real"}, MaxGroups: 1, Depth: MaxDepth + 1}, {Roots: make([]string, MaxRoots+1), MaxGroups: 1},
		{Roots: []string{"bad\x00"}, MaxGroups: 1},
	} {
		_, err := newProbe(f.root, false).Collect(t.Context(), &v1.Request{
			Probe: Probe, Filter: &v1.Filter{ResourceGroups: selection},
		})
		if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_INVALID_ARGUMENT {
			t.Fatalf("selection %v: %v", selection, err)
		}
	}
	_, err := newProbe(f.root, false).Collect(t.Context(), &v1.Request{Probe: Probe, Fields: []string{"environment"},
		Filter: &v1.Filter{ResourceGroups: &v1.ResourceGroupSelection{Roots: []string{"real"}, MaxGroups: 1}}})
	if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_INVALID_ARGUMENT {
		t.Fatalf("unknown field projection: %v", err)
	}
}

func TestResourceGroupsProjectionAndOverlappingRoots(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.group("a", fullGroup())
	f.group("a/b", fullGroup())
	f.group("a/b/c", fullGroup())
	batch, err := newProbe(f.root, false).Collect(t.Context(), &v1.Request{
		Probe:  Probe,
		Fields: []string{FieldIO},
		Filter: &v1.Filter{
			ResourceGroups: &v1.ResourceGroupSelection{Roots: []string{"a", "a/b"}, Depth: 1, MaxGroups: 8},
		},
	})
	if err != nil || len(batch.GetRecords()) != 3 {
		t.Fatalf("overlapping roots must emit each lifetime once: %v %v", err, batch)
	}
	group := groupsByPath(batch)["a/b/c"]
	if group.GetCpu() != nil || group.GetMemory() != nil || group.GetPressure() != nil || group.GetIo() == nil ||
		group.GetEventsStatus() != statusOK {
		t.Fatalf("projection: %v", group)
	}
}

func TestFindUnifiedMountClassifiesHierarchies(t *testing.T) {
	t.Parallel()
	const tmpfs = "25 22 0:22 / /sys/fs/cgroup ro - tmpfs tmpfs ro\n"
	const unified = "26 25 0:23 / /sys/fs/cgroup/unified rw - cgroup2 cgroup2 rw\n"
	const legacy = "27 25 0:24 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n"
	for _, test := range []struct {
		mountinfo string
		reason    string
	}{
		{fixtureMountinfo, ""},
		{tmpfs + unified + legacy, ReasonHybrid},
		{tmpfs + legacy, ReasonLegacy},
		{"22 1 0:21 / /sys rw - sysfs sysfs rw\n", ReasonUnmounted},
		{"30 22 0:26 /lxc/101 /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n", ReasonSubtree},
		// The later mount covers the earlier one.
		{fixtureMountinfo + "31 30 0:30 / /sys/fs/cgroup rw - tmpfs tmpfs rw\n", ReasonUnmounted},
	} {
		mount, err := findUnifiedMount([]byte(test.mountinfo))
		hierarchy, typed := errors.AsType[*hierarchyError](err)
		if test.reason == "" && (err != nil || mount.id != 30 || mount.major != 0 || mount.minor != 26) ||
			test.reason != "" && (!typed || hierarchy.reason != test.reason) {
			t.Fatalf("%q: mount=%v err=%v", test.mountinfo, mount, err)
		}
	}
	if _, err := findUnifiedMount([]byte("garbage\n")); !errors.Is(err, ErrMalformed) {
		t.Fatalf("malformed mountinfo: %v", err)
	}
}

func TestResourceGroupsUnsupportedHierarchyIsAnError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.write("proc/self/mountinfo", "25 22 0:22 / /sys/fs/cgroup ro - tmpfs tmpfs ro\n"+
		"27 25 0:24 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory\n")
	p := newProbe(f.root, false)
	_, err := p.Collect(t.Context(), &v1.Request{Probe: Probe, Filter: &v1.Filter{
		ResourceGroups: &v1.ResourceGroupSelection{Roots: []string{"."}, MaxGroups: 1},
	}})
	status, ok := errors.AsType[*extension.Error](err)
	capability := p.Capability(t.Context())
	if !ok || status.Code != v1.Code_UNSUPPORTED || status.Message != ReasonLegacy ||
		capability.GetStatus() != v1.CapabilityStatus_UNSUPPORTED_KERNEL || capability.GetReason() != ReasonLegacy {
		t.Fatalf("v1 hierarchy: err=%v capability=%v", err, capability)
	}
}

func TestResourceGroupParsers(t *testing.T) {
	t.Parallel()
	if n, unlimited, err := ParseLimit("max"); err != nil || !unlimited || n != 0 {
		t.Fatal("max must be unlimited")
	}
	if n, unlimited, err := ParseLimit("0"); err != nil || unlimited || n != 0 {
		t.Fatal("a zero limit is a finite zero")
	}
	if q, unlimited, p, err := ParseCPUMax("max 100000\n"); err != nil || !unlimited || q != 0 || p != 100000 {
		t.Fatal("unlimited cpu.max")
	}
	for _, bad := range []string{"max", "1 0", "0 100", "1  2", "1 2 3", "-1 100", "max -1"} {
		if _, _, _, err := ParseCPUMax(bad); !errors.Is(err, ErrMalformed) {
			t.Fatalf("cpu.max %q: %v", bad, err)
		}
	}
	stat, err := ParseCPUStat([]byte("usage_usec 5\nnr_periods 2\n"))
	if err != nil || !stat.UsageUsec.Present || stat.UserUsec.Present || stat.Periods.Value != 2 {
		t.Fatalf("cpu.stat presence: %v %v", stat, err)
	}
	if _, err = ParseCPUStat([]byte("usage_usec 5\nusage_usec 5\n")); !errors.Is(err, ErrMalformed) {
		t.Fatal("duplicate keys must be malformed")
	}
	if _, err = ParseCPUStat([]byte("usage_usec 99999999999999999999\n")); !errors.Is(err, ErrMalformed) {
		t.Fatal("overflowing counter must be malformed")
	}
	if got := UnescapeMountPath(`/a\040b\011c\134d\012\0`); got != "/a b\tc\\d\n\\0" {
		t.Fatalf("unescape: %q", got)
	}
}

func TestParseIOStatBoundsAndKeys(t *testing.T) {
	t.Parallel()
	var builder strings.Builder
	for minor := range maxIODevices {
		fmt.Fprintf(&builder, "259:%d rbytes=%d wbytes=0 rios=1 wios=0 dbytes=0 dios=0\n", minor, minor)
	}
	raw := builder.String()
	devices, err := parseIOStat([]byte(raw), nil)
	if err != nil || len(devices) != maxIODevices || devices[7].rbytes.Value != 7 {
		t.Fatalf("256 devices: %d %v", len(devices), err)
	}
	if _, err = parseIOStat([]byte(raw+"8:0 rbytes=1\n"), nil); !errors.Is(err, errIOLimit) {
		t.Fatalf("device bound: %v", err)
	}
	for _, bad := range []string{"8:0 rbytes=1\n8:0 rbytes=2\n", "8:0 rbytes\n", "8 rbytes=1\n", "8:0 rbytes=1 rbytes=2\n",
		"4294967296:0 rbytes=1\n"} {
		if _, err = parseIOStat([]byte(bad), nil); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	devices, err = parseIOStat([]byte("8:0 rbytes=1 cost.vrate=99.5 depth=4\n"), nil)
	if err != nil || len(devices) != 1 || devices[0].wbytes.Present {
		t.Fatalf("unknown io.stat keys must be ignored, absent keys stay absent: %v %v", devices, err)
	}
}

// BenchmarkResourceGroupsFixture100 measures one sample of 100 groups with every field.
func BenchmarkResourceGroupsFixture100(b *testing.B) {
	f := newFixture(b)
	f.group("machine.slice", fullGroup())
	for i := range 99 {
		f.group("machine.slice/vm-"+strconv.Itoa(i)+".scope", fullGroup())
	}
	p := newProbe(f.root, false)
	request := &v1.Request{Probe: Probe, Fields: allFields(), Filter: &v1.Filter{
		ResourceGroups: &v1.ResourceGroupSelection{Roots: []string{"machine.slice"}, Depth: 1, MaxGroups: 100},
	}}
	b.ReportAllocs()
	for b.Loop() {
		batch, err := p.Collect(b.Context(), request)
		if err != nil || len(batch.GetRecords()) != 100 || batch.GetMetadata().GetPartial() {
			b.Fatalf("sample: %v %v", err, batch.GetMetadata())
		}
	}
}

func TestDirentDecoderRejectsTruncatedRecords(t *testing.T) {
	t.Parallel()
	for _, entries := range [][]byte{make([]byte, 10), append(make([]byte, 16), 200, 0, unix.DT_DIR, 'a')} {
		if _, _, _, err := nextDirent(entries); !errors.Is(err, ErrMalformed) {
			t.Fatalf("%v: %v", entries, err)
		}
	}
}

func TestReadBoundedContinuesAfterShortReads(t *testing.T) {
	t.Parallel()
	// /proc/self/mountinfo returns about one page per read, whatever the buffer size.
	source := []byte(strings.Repeat("x", 10000))
	read := func(p []byte) (int, error) {
		n := copy(p[:min(len(p), 4096)], source)
		source = source[n:]
		return n, nil
	}
	data, err := readBounded(read, make([]byte, 64<<10), 64<<10)
	if err != nil || len(data) != 10000 {
		t.Fatalf("short reads ended the file early: %d bytes, %v", len(data), err)
	}
	source = []byte(strings.Repeat("x", 10000))
	if _, err = readBounded(read, make([]byte, 64<<10), 9999); !errors.Is(err, errBudget) {
		t.Fatalf("limit across short reads: %v", err)
	}
}

func TestResourceGroupsLargeMountTable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var mounts strings.Builder
	for i := range 2000 {
		fmt.Fprintf(
			&mounts,
			"%d 22 0:%d / /mnt/long-mount-name-for-a-large-table-%d rw - tmpfs tmpfs rw\n",
			100+i,
			100+i,
			i,
		)
	}
	f.write("proc/self/mountinfo", mounts.String()+fixtureMountinfo)
	f.group("g", fullGroup())
	if records := f.collect(newProbe(f.root, false), 0, 1, "g").GetRecords(); len(records) != 1 {
		t.Fatalf("a mount table above 64 KiB: %v", records)
	}
}

func TestResourceGroupsOmitDeviceRowsWithoutCounters(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// The kernel prints a bare row for a device the group has done no read or write I/O on.
	f.group("g", withFiles(fullGroup(), map[string]string{
		"io.stat": "7:7 \n7:6\n8:0 rbytes=1 wbytes=2 rios=3 wios=4 dbytes=0 dios=0\n252:1 cost.vrate=100.00\n",
	}))
	io := groupsByPath(f.collect(newProbe(f.root, false), 0, 1, "g"))["g"].GetIo()
	if io.GetStatus() != statusOK || len(io.GetDevices()) != 1 || io.GetDevices()[0].GetMajor() != 8 {
		t.Fatalf("rows without counters must be omitted: %v", io)
	}
}

func TestResourceGroupsReportRootsCutByTheCap(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, name := range []string{"a", "a/1", "a/2", "b", "c"} {
		f.group(name, fullGroup())
	}
	batch := f.collect(newProbe(f.root, false), 1, 2, "a", "b", "c")
	if batch.GetMetadata().GetEnumerationComplete() ||
		!limitation(batch, `roots not fully read: "a", "b", "c"`) {
		t.Fatalf("cut roots must be named: %v", batch.GetMetadata().GetLimitations())
	}
	batch = f.collect(newProbe(f.root, false), 1, 3, "b", "a")
	if !limitation(batch, `roots not fully read: "a"`) || limitation(batch, `"b"`) {
		t.Fatalf("only the cut root is named: %v", batch.GetMetadata().GetLimitations())
	}
}

func TestResourceGroupsStampEachGroupsReadWindow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.group("p", fullGroup())
	f.group("p/fast", fullGroup())
	f.group("p/slow", fullGroup())
	p := newProbe(f.root, false)
	const delay = 50 * time.Millisecond
	p.hook = func(group, file string) {
		if group == "p/slow" && file == "io.stat" {
			time.Sleep(delay)
		}
	}
	groups := groupsByPath(f.collect(p, 1, 3, "p"))
	fast, slow := groups["p/fast"], groups["p/slow"]
	window := func(g *v1.ResourceGroup) time.Duration {
		return time.Duration(g.GetReadEndMonotonicNs() - g.GetReadStartMonotonicNs())
	}
	if slow.ReadStartMonotonicNs == nil || window(slow) < delay || window(fast) >= delay ||
		fast.GetReadEndMonotonicNs() > slow.GetReadStartMonotonicNs() {
		t.Fatalf("read windows: fast %v, slow %v", window(fast), window(slow))
	}
	batch, err := p.Collect(t.Context(), &v1.Request{Probe: Probe, Filter: &v1.Filter{
		ResourceGroups: &v1.ResourceGroupSelection{Roots: []string{"p"}, MaxGroups: 1},
	}})
	if err != nil || batch.GetRecords()[0].GetResourceGroup().ReadStartMonotonicNs != nil {
		t.Fatalf("without counter fields there is no read window: %v %v", batch, err)
	}
}
