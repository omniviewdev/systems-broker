package observation_test

import (
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/observation"
)

func hostCut(start time.Duration, boot string, h *v1.Host) *observation.ProbeCut {
	return &observation.ProbeCut{
		HostID: "host", BootID: boot, CaptureStartNs: uint64(start), CaptureEndNs: uint64(start + time.Millisecond),
		Records: []*v1.Record{{Id: "host", Value: &v1.Record_Host{Host: h}}},
	}
}

func testHost(oom, scanned, stall uint64) *v1.Host {
	return &v1.Host{
		Vmstat:         &v1.HostVmstat{PageSizeBytes: 4096, OomKills: &oom, ScannedDirectPages: &scanned},
		MemoryPressure: &v1.Pressure{Some: &v1.PressureLine{TotalUs: stall}},
	}
}

func TestNodeHealthDeltaHostRates(t *testing.T) {
	t.Parallel()
	previous := &observation.NodeHealthSample{Instance: "i", Host: hostCut(time.Second, "b", testHost(1, 100, 100_000))}
	current := &observation.NodeHealthSample{
		Instance: "i",
		Host:     hostCut(3*time.Second, "b", testHost(3, 500, 600_000)),
	}
	rates := observation.NodeHealthDelta(previous, current)
	if rates.HostElapsed != 2*time.Second || rates.OOMKills == nil || *rates.OOMKills != 2 ||
		rates.ScannedDirectPagesPerSecond == nil || *rates.ScannedDirectPagesPerSecond != 200 ||
		rates.MemorySomeStall == nil || *rates.MemorySomeStall != 0.25 || rates.ReclaimedDirectPagesPerSecond != nil {
		t.Fatalf("host rates: %+v", rates)
	}
	reset := &observation.NodeHealthSample{Instance: "i", Host: hostCut(3*time.Second, "b", testHost(0, 50, 0))}
	rates = observation.NodeHealthDelta(previous, reset)
	if rates.OOMKills != nil || rates.ScannedDirectPagesPerSecond != nil || rates.MemorySomeStall != nil {
		t.Fatalf("decreasing counters must have no rate: %+v", rates)
	}
	for _, other := range []*observation.NodeHealthSample{
		{Instance: "i", Host: hostCut(3*time.Second, "other boot", testHost(3, 500, 0))},
		{Instance: "j", Host: hostCut(3*time.Second, "b", testHost(3, 500, 0))},
		{Instance: "i", Host: hostCut(time.Second+5*time.Millisecond, "b", testHost(3, 500, 0))},
	} {
		if rates = observation.NodeHealthDelta(previous, other); rates.HostElapsed != 0 || rates.OOMKills != nil {
			t.Fatalf("another boot, instance or an uncertain interval must give no rates: %+v", rates)
		}
	}
}

func TestNodeHealthDeltaDevices(t *testing.T) {
	t.Parallel()
	disk := func(weighted, flushes, flushTime uint64) *v1.Record {
		return &v1.Record{Id: "sda", Value: &v1.Record_Disk{Disk: &v1.Disk{
			Name: "sda", WeightedIoTimeNs: &weighted, Flushes: &flushes, FlushTimeNs: &flushTime,
		}}}
	}
	link := func(changes uint32, crc uint64) *v1.Record {
		return &v1.Record{Id: "eth0", Value: &v1.Record_Interface{Interface: &v1.Interface{
			Name: "eth0", Index: 2, Namespace: "net:[1]", CarrierChanges: &changes,
			Errors: &v1.InterfaceErrorCounters{RxCrcErrors: crc},
		}}}
	}
	arc := func(hits, misses uint64) *v1.Record {
		return &v1.Record{Id: "zfs-arc", Value: &v1.Record_ZfsArc{ZfsArc: &v1.ZfsArc{Hits: &hits, Misses: &misses}}}
	}
	cut := func(at time.Duration, records ...*v1.Record) *observation.ProbeCut {
		c := hostCut(at, "b", nil)
		c.Records = records
		return c
	}
	previous := &observation.NodeHealthSample{Instance: "i", Disks: cut(time.Second, disk(0, 10, 0)),
		Interfaces: cut(time.Second, link(2, 0)), ZFS: cut(time.Second, arc(100, 0))}
	current := &observation.NodeHealthSample{
		Instance:   "i",
		Disks:      cut(2*time.Second, disk(1_500_000_000, 14, 8_000_000)),
		Interfaces: cut(2*time.Second, link(6, 3)),
		ZFS:        cut(2*time.Second, arc(190, 10)),
	}
	rates := observation.NodeHealthDelta(previous, current)
	if len(rates.Disks) != 1 || *rates.Disks[0].QueueDepth != 1.5 || *rates.Disks[0].FlushesPerSecond != 4 ||
		*rates.Disks[0].FlushSeconds != 0.002 || rates.Disks[0].DiscardsPerSecond != nil {
		t.Fatalf("disk rates: %+v", rates.Disks)
	}
	if len(rates.Interfaces) != 1 || *rates.Interfaces[0].CarrierChanges != 4 || *rates.Interfaces[0].RxCRCErrors != 3 {
		t.Fatalf("link deltas: %+v", rates.Interfaces)
	}
	if rates.ZfsArcHitRatio == nil || *rates.ZfsArcHitRatio != 0.9 || rates.ZfsArcDemandDataHitRatio != nil {
		t.Fatalf("cache hit ratio: %+v", rates)
	}
}

func TestZfsArcReclaimableFollowsTheShrinker(t *testing.T) {
	t.Parallel()
	arc := func(size, minimum, evictable uint64, percent uint32) *v1.ZfsArc {
		return &v1.ZfsArc{SizeBytes: &size, MinBytes: &minimum, MaxBytes: new(uint64(1 << 40)),
			EvictableBytes: &evictable, PageCachePercent: &percent}
	}
	host := &v1.Host{MemoryTotalBytes: 100 << 30, MemoryAvailableBytes: 10 << 30}
	for _, tc := range []struct {
		arc  *v1.ZfsArc
		want uint64
	}{
		{arc(8<<30, 1<<30, 6<<30, 0), 6 << 30}, // dirty 2 GiB above the floor: all clean data
		{arc(8<<30, 4<<30, 6<<30, 0), 4 << 30}, // dirty below the floor: down to the floor
		{arc(1<<30, 4<<30, 1<<20, 0), 0},       // below c_min: nothing
	} {
		got := observation.ZfsArcReclaimableBytes(tc.arc, host)
		if got == nil || *got != tc.want {
			t.Fatalf("reclaimable %v, want %d", got, tc.want)
		}
	}
	if observation.ZfsArcReclaimableBytes(arc(8<<30, 1<<30, 6<<30, 10), host) != nil {
		t.Fatal("a page cache share without memory detail must be unknown")
	}
	cached, buffers, swapCached := uint64(50<<30), uint64(0), uint64(0)
	host.MemoryDetail = &v1.HostMemoryDetail{CachedBytes: &cached, BuffersBytes: &buffers, SwapCachedBytes: &swapCached}
	if got := observation.ZfsArcReclaimableBytes(arc(8<<30, 1<<30, 6<<30, 10), host); got == nil || *got != 3<<30 {
		t.Fatalf("10%% of 50 GiB page cache raises the floor to 5 GiB: %v", got)
	}
	if got := observation.AvailableMemoryWithZfsArcBytes(
		host,
		arc(8<<30, 1<<30, 6<<30, 0),
	); got == nil ||
		*got != 16<<30 {
		t.Fatalf("available with cache: %v", got)
	}
	if observation.ZfsArcReclaimableBytes(&v1.ZfsArc{}, host) != nil {
		t.Fatal("missing inputs must be unknown")
	}
}
