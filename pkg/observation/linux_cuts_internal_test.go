package observation

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestLinuxHostCPUAccountsForWaitInterruptAndSteal(t *testing.T) {
	t.Parallel()
	const offset = 1 << 55
	cut := func(second int, user, nice, system, idle, wait, irq, softIRQ, steal uint64) *v1.Batch {
		cpu := func(index uint32) *v1.CPU {
			return &v1.CPU{
				Index:     index,
				UserNs:    offset + user,
				NiceNs:    offset + nice,
				SystemNs:  offset + system,
				IdleNs:    offset + idle,
				IowaitNs:  offset + wait,
				IrqNs:     offset + irq,
				SoftirqNs: offset + softIRQ,
				StealNs:   offset + steal,
			}
		}
		b := hostMetricsCut(second, cpu(1), cpu(math.MaxUint32))
		b.GetRecords()[0].GetHost().Os = "linux"
		b.Metadata.Namespace, b.Metadata.Source = "mnt:[4026531841]", "linux:procfs,sysfs,uname,clock_gettime,statfs"
		return b
	}
	var sampler hostSampler
	first := cut(1, 0, 0, 0, 0, 10, 0, 0, 0)
	if f, err := sampler.project("instance", first, 1000); err != nil || f.Host.CPUPercent != nil {
		t.Fatal("first Linux CPU cut must warm", err)
	}
	second := cut(2, 10, 5, 10, 20, 30, 5, 10, 20)
	f, err := sampler.project("instance", second, 1000)
	if err != nil || f.Host.CPUPercent == nil || *f.Host.CPUPercent != 40 ||
		len(f.Host.Cores) != 1 || f.Host.Cores[0].CPUPercent == nil || *f.Host.Cores[0].CPUPercent != 40 {
		t.Fatal("Linux aggregate and core CPU must each count actual execution out of all elapsed CPU time", err)
	}
	regressed := cut(3, 20, 5, 15, 20, 29, 6, 11, 20)
	if innerF, projectErr := sampler.project(
		"instance",
		regressed,
		1000,
	); projectErr != nil || innerF.Host.CPUPercent != nil ||
		innerF.Host.Cores[0].CPUPercent != nil {
		t.Fatal("regressing Linux I/O wait counter produced a rate", projectErr)
	}
	processRoute := hostSource{
		host: first.GetMetadata().GetHostId(), boot: first.GetMetadata().GetBootId(), namespace: "pid:[4026531836]",
		instance:  "instance",
		collector: linuxProcessSource,
	}
	_, baseline, _, err := projectHost(first, &processRoute, &cpuPoint{})
	if err != nil {
		t.Fatal("Linux process and host collectors need not share their native namespace", err)
	}
	gauges, _, _, err := projectHost(second, &processRoute, &baseline)
	if err != nil || gauges.CPUPercent == nil || *gauges.CPUPercent != 40 {
		t.Fatal("process summary used different Linux CPU semantics", err)
	}
	second.Metadata.BootId = "other-boot"
	if _, _, _, projectHostErr := projectHost(second, &processRoute, &baseline); !errors.Is(projectHostErr, errCut) {
		t.Fatal("attached host gauges from another boot to process cut")
	}
}

func TestLinuxIOTracksScopedDeviceBytesAndAvailability(t *testing.T) {
	t.Parallel()
	const mountNS, netNS = "mnt:[4026531841]", "net:[4026531840]"
	disks := ioSampler{demand: Disk}
	diskCut := func(at time.Duration, n uint64) *v1.Batch {
		b := testIOBatch(Disk, at, testDisk("pmem0.1", n, n))
		b.Metadata.Namespace, b.Metadata.Source = mountNS, "linux:procfs,sysfs,uname,clock_gettime,statfs"
		return b
	}
	a := requireIOFrame(t, &disks, diskCut(0, 512))
	b := requireIOFrame(t, &disks, diskCut(2*time.Second, 1024))
	if len(a.Devices) != 1 || len(b.Devices) != 1 || b.Devices[0].ID != a.Devices[0].ID ||
		b.Devices[0].Name != "pmem0.1" {
		t.Fatal("valid Linux block device name and lifetime must survive projection")
	}
	requireIOGap(t, &a.Devices[0])
	requireIORate(t, &b.Devices[0], 256, 256)
	virtual := projectDiskDetails(
		&v1.DiskDetails{
			Name:          "vda",
			VirtualDevice: true,
			Volumes:       []*v1.DiskVolume{{Mount: "/", TotalBytes: new(uint64(4096))}},
		},
		maxIOVolumes,
	)
	if !virtual.Virtual || virtual.Medium != "" || virtual.Location != "" || len(virtual.Volumes) != 1 ||
		virtual.Volumes[0].TotalBytes == nil || *virtual.Volumes[0].TotalBytes != 4096 {
		t.Fatal("virtual classification lost capacity or invented physical disk properties")
	}

	links := ioSampler{demand: Network}
	linkCut := func(at time.Duration, n uint64, vlanOK bool) *v1.Batch {
		lo := testInterface(1, "lo", n, n)
		lo.GetInterface().Namespace, lo.GetInterface().CountersAvailable = netNS, new(true)
		vlan := testInterface(65_537, "eth0.100", n, n)
		vlan.GetInterface().Namespace, vlan.GetInterface().CountersAvailable = netNS, &vlanOK
		b := testIOBatch(Network, at, lo, vlan)
		b.Metadata.Namespace, b.Metadata.Source = netNS, "linux/netlink"
		// Address coverage can be partial while the link dump and stats are complete.
		b.Metadata.Partial, b.Metadata.EnumerationComplete, b.SyncState = true, new(true), v1.SyncState_PARTIAL
		return b
	}
	requireIOFrame(t, &links, linkCut(0, 100, true))
	live := requireIOFrame(t, &links, linkCut(time.Second, 200, false))
	if len(live.Devices) != 2 || !live.Partial || live.Devices[1].Name != "eth0.100" {
		t.Fatal("one unavailable interface suppressed the verified Linux interface cut")
	}
	requireIORate(t, &live.Devices[0], 100, 100)
	requireIOGap(t, &live.Devices[1])
	recovered := requireIOFrame(t, &links, linkCut(2*time.Second, 250, true))
	requireIORate(t, &recovered.Devices[0], 50, 50)
	requireIOGap(t, &recovered.Devices[1])
	requireIORate(t, &requireIOFrame(t, &links, linkCut(3*time.Second, 300, true)).Devices[1], 50, 50)
	foreign := linkCut(4*time.Second, 350, true)
	foreign.Metadata.Namespace = "net:[2]"
	if _, err := links.project(ioTestInstance, foreign, 1000); !errors.Is(err, errCut) {
		t.Fatal("Linux rates crossed network namespaces")
	}
}

func TestLinuxProcessCutPreservesNativeCommAndZeroStart(t *testing.T) {
	t.Parallel()
	const ns = "pid:[4026531836]"
	meta := &v1.Metadata{HostId: "target", BootId: "boot", Namespace: ns, Source: linuxProcessSource,
		ObservedUnixNano: int64(time.Second), EnumerationComplete: new(true)}
	ref := &v1.ProcessRef{HostId: meta.GetHostId(), BootId: meta.GetBootId(), Namespace: ns, Pid: 2, StartToken: 0}
	cut := processCut{rows: []row{}, indices: make(map[lifetime]int)}
	batch := &v1.Batch{
		Kind:             v1.EventKind_SNAPSHOT_START,
		InstanceId:       "target-broker",
		SourceGeneration: "target-processes",
		Metadata:         meta,
	}
	if err := cut.accept(batch.GetInstanceId(), batch); err != nil {
		t.Fatal(err)
	}
	batch.Kind = v1.EventKind_SNAPSHOT
	batch.Records = []*v1.Record{
		{
			Id:    "row",
			Value: &v1.Record_Process{Process: &v1.Process{Ref: ref, Name: "kworker/0:1\n", CpuCores: new(1.25)}},
		},
	}
	if err := cut.accept(batch.GetInstanceId(), batch); err != nil {
		t.Fatal(err)
	}
	batch.Kind, batch.Records = v1.EventKind_SNAPSHOT_END, nil
	if err := cut.accept(batch.GetInstanceId(), batch); err != nil {
		t.Fatal(err)
	}
	data, err := cut.encode(&frame[hostSample]{})
	var projected frame[hostSample]
	if err != nil || json.Unmarshal(data, &projected) != nil || !projected.EnumerationComplete ||
		len(projected.Rows) != 1 ||
		projected.Rows[0].Name != "kworker/0:1\ufffd" ||
		projected.Rows[0].CPUPercent == nil ||
		*projected.Rows[0].CPUPercent != 125 {
		t.Fatal(
			"Linux projection mangled comm, omitted a verified early lifetime, or normalized process CPU per machine",
		)
	}
	batch.CollectionStartUnixNano, batch.CollectionEndUnixNano = meta.GetObservedUnixNano(), meta.GetObservedUnixNano()
	batch.ProcessDetail = &v1.ProcessDetail{Ref: ref, VirtualStatus: v1.Code_OK, VirtualBytes: new(uint64(4096)),
		RssBytes: new(uint64(0)), PageFaults: new(uint64(12)), RusageStatus: v1.Code_PERMISSION_DENIED}
	out := projectProcessSelection(batch, &cut.hostSource, lifetime{pid: 2, birth: 0})
	if out == nil || out.VirtualState != "available" || out.RSSBytes == nil || *out.RSSBytes != 0 ||
		out.PageFaults == nil || *out.PageFaults != 12 || out.RusageState != "denied" || out.ReadBytes != nil || out.IOKind != nil ||
		out.FootprintBytes != nil || out.PageIns != nil || out.IdleWakeups != nil || out.InterruptWakeups != nil {
		t.Fatal("Linux RSS/faults must survive I/O denial without inventing Darwin accounting or measured disk I/O")
	}
}
