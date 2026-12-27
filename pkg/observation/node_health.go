package observation

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxsensors"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxzfs"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// Probes read by ReadNodeHealth.
const (
	HostMetricsProbe       = "host.metrics"
	HostDisksProbe         = "host.disks"
	NetworkInterfacesProbe = "network.interfaces"
	ZFSProbe               = linuxzfs.Probe
	SensorsProbe           = linuxsensors.Probe
)

// maxTimingErrorRatio bounds the collection windows against the interval between them.
const (
	maxTimingErrorRatio = 0.1
	halves              = 2
)

func midpoint(start, end uint64) uint64 { return start/halves + end/halves }

// rate and delta read optional counters of two messages. They exist in this file so
// that optional fields can be passed by pointer, which keeps absence distinct from zero.
func rate(old, current *uint64, seconds float64) *float64 { return counterRate(old, current, seconds) }

func delta(old, current *uint64) *uint64 { return counterDelta(old, current) }

// ProbeCut is the first complete native collection of one probe in a fresh watch.
// Records are owned by the cut; do not mutate them.
type ProbeCut struct {
	Probe                        string
	HostID, BootID, Namespace    string
	CaptureStartNs, CaptureEndNs uint64
	ObservedUnixNano             int64
	// Complete proves every native object was enumerated within the bounds.
	Complete, Partial bool
	Limitations       []string
	Records           []*v1.Record
}

// NodeHealthSample holds one cut of each node health probe. A probe the broker does
// not have, or the host cannot serve (no zfs module, no hwmon class, a denied read),
// has a nil cut and its error in Unavailable; it is not an empty result.
type NodeHealthSample struct {
	Instance                              string
	Host, Disks, Interfaces, ZFS, Sensors *ProbeCut
	Unavailable                           map[string]error
}

// ReadNodeHealth reads host metrics, disks, interfaces, ZFS and sensors, each from
// its own fresh native collection. Transport and protocol failures end the read.
func ReadNodeHealth(ctx context.Context, broker *client.Client) (*NodeHealthSample, error) {
	sample := &NodeHealthSample{Instance: broker.InstanceID()}
	for _, section := range [...]struct {
		probe string
		out   **ProbeCut
	}{
		{HostMetricsProbe, &sample.Host}, {HostDisksProbe, &sample.Disks},
		{NetworkInterfacesProbe, &sample.Interfaces}, {ZFSProbe, &sample.ZFS}, {SensorsProbe, &sample.Sensors},
	} {
		cut, err := ReadProbeCut(ctx, broker, section.probe)
		switch {
		case err == nil:
			*section.out = cut
		case hostUnavailable(err):
			if sample.Unavailable == nil {
				sample.Unavailable = make(map[string]error)
			}
			sample.Unavailable[section.probe] = err
		default:
			return nil, err
		}
	}
	return sample, nil
}

// hostUnavailable separates a facility the host lacks from a failed read.
func hostUnavailable(err error) bool {
	status, ok := errors.AsType[*client.Error](err)
	return ok && slices.Contains([]v1.Code{
		v1.Code_NOT_FOUND, v1.Code_UNSUPPORTED, v1.Code_PERMISSION_DENIED, v1.Code_POLICY_DENIED,
	}, status.Code)
}

// ReadProbeCut takes the first snapshot of a fresh watch of probe, so that all records
// come from one native collection, then closes the watch.
func ReadProbeCut(ctx context.Context, broker *client.Client, probe string) (*ProbeCut, error) {
	watch, err := broker.Watch(ctx, &v1.Request{Probe: probe, Operation: v1.Operation_WATCH, RequireFresh: true})
	if err != nil {
		return nil, err
	}
	defer watch.Close()
	cut := probeCutReader{cut: ProbeCut{Probe: probe}}
	for !cut.ended {
		batches, recvErr := watch.RecvBatch(ctx)
		if recvErr != nil {
			return nil, recvErr
		}
		for _, batch := range batches {
			if acceptErr := cut.accept(broker.InstanceID(), batch); acceptErr != nil {
				return nil, acceptErr
			}
			if cut.ended {
				break // Later deltas belong to the next collection.
			}
		}
	}
	return &cut.cut, nil
}

type probeCutReader struct {
	cut            ProbeCut
	route          hostSource
	sequence       uint64
	started, ended bool
}

func (c *probeCutReader) accept(instance string, b *v1.Batch) error {
	route := sampleSource(b)
	if !route.valid(instance, b) || b.GetNextCursor() != "" || c.ended {
		return errCut
	}
	m := b.GetMetadata()
	if !c.started {
		window := capture(b)
		if b.GetKind() != v1.EventKind_SNAPSHOT_START || len(b.GetRecords()) != 0 {
			return errCut
		}
		c.started, c.route, c.sequence = true, route, b.GetSequence()
		c.cut.HostID, c.cut.BootID, c.cut.Namespace = route.host, route.boot, route.namespace
		c.cut.CaptureStartNs, c.cut.CaptureEndNs = window.start, window.end
		c.cut.ObservedUnixNano = m.GetObservedUnixNano()
		c.cut.Complete = m.GetEnumerationComplete()
		c.cut.Partial = m.GetPartial() || b.GetSyncState() == v1.SyncState_PARTIAL
		c.cut.Limitations = m.GetLimitations()
		return nil
	}
	if route != c.route || b.GetSequence() != c.sequence || m.GetObservedUnixNano() != c.cut.ObservedUnixNano {
		return errCut
	}
	if b.GetKind() == v1.EventKind_SNAPSHOT {
		c.cut.Records = append(c.cut.Records, b.GetRecords()...)
		return nil
	}
	if b.GetKind() != v1.EventKind_SNAPSHOT_END || len(b.GetRecords()) != 0 {
		return errCut
	}
	c.ended = true
	return nil
}

// HostRecord returns the host of a host.metrics cut.
func (c *ProbeCut) HostRecord() *v1.Host {
	if c == nil || len(c.Records) != 1 {
		return nil
	}
	return c.Records[0].GetHost()
}

// ZfsArcReclaimableBytes is how much of the ZFS cache the kernel's shrinker can take
// back, following arc_evictable_memory() of OpenZFS: the clean (evictable) part,
// but never below the floor of max(c_min, page cache share). The page cache share
// needs host memory detail only when zfs_arc_pc_percent is above zero. Nil when an
// input is missing.
func ZfsArcReclaimableBytes(arc *v1.ZfsArc, host *v1.Host) *uint64 {
	if arc == nil || arc.SizeBytes == nil || arc.MinBytes == nil || arc.MaxBytes == nil || arc.EvictableBytes == nil ||
		arc.PageCachePercent == nil {
		return nil
	}
	size, floor, evictable := arc.GetSizeBytes(), arc.GetMinBytes(), arc.GetEvictableBytes()
	if percent := uint64(arc.GetPageCachePercent()); percent != 0 {
		detail := host.GetMemoryDetail()
		if detail == nil || detail.CachedBytes == nil || detail.BuffersBytes == nil || detail.SwapCachedBytes == nil {
			return nil
		}
		// nr_file_pages is Cached + SwapCached + Buffers in /proc/meminfo terms.
		file := detail.GetCachedBytes() + detail.GetSwapCachedBytes() + detail.GetBuffersBytes()
		floor = max(floor, min(arc.GetMaxBytes(), file/100*percent))
	}
	dirty := size - min(evictable, size)
	if dirty >= floor {
		return new(evictable)
	}
	if size <= floor {
		return new(uint64(0))
	}
	return new(size - floor)
}

// AvailableMemoryWithZfsArcBytes adds the reclaimable ZFS cache to MemAvailable, which
// does not count it. Nil when either input is missing.
func AvailableMemoryWithZfsArcBytes(host *v1.Host, arc *v1.ZfsArc) *uint64 {
	if host.GetMemoryTotalBytes() == 0 {
		return nil
	}
	reclaimable := ZfsArcReclaimableBytes(arc, host)
	if reclaimable == nil {
		return nil
	}
	return new(min(host.GetMemoryTotalBytes(), host.GetMemoryAvailableBytes()+*reclaimable))
}

// NodeHealthRates holds per-second rates and interval deltas between two samples.
// A nil value has no measurement: no baseline, a reset, another boot, a too-uncertain
// interval or an unavailable counter. Unchanged counters give a known zero.
type NodeHealthRates struct {
	// HostElapsed is the interval between the host collections.
	HostElapsed                                                       time.Duration
	SwapInBytesPerSecond, SwapOutBytesPerSecond, MajorFaultsPerSecond *float64
	// Reclaim rates are pages per second; direct reclaim stalls the allocating task.
	ScannedKswapdPagesPerSecond, ScannedDirectPagesPerSecond     *float64
	ReclaimedKswapdPagesPerSecond, ReclaimedDirectPagesPerSecond *float64
	AllocationStallsPerSecond                                    *float64
	// OOMKills counts kernel out-of-memory kills in the interval.
	OOMKills *uint64
	// Stall values are stall time per wall time, 0 to 1, from the cumulative PSI totals.
	CPUSomeStall, MemorySomeStall, MemoryFullStall, IOSomeStall, IOFullStall, IRQFullStall *float64
	Disks                                                                                  []DiskHealthRate
	Interfaces                                                                             []LinkHealthRate
	// ZfsArcHitRatio is hits / (hits + misses) in the interval; nil without lookups.
	ZfsArcHitRatio, ZfsArcDemandDataHitRatio *float64
}

// DiskHealthRate holds rates of one block device present in both samples.
type DiskHealthRate struct {
	Name string
	// QueueDepth is the average number of requests in the queue or in service: the
	// weighted I/O time delta divided by the interval.
	QueueDepth                                                 *float64
	DiscardsPerSecond, DiscardBytesPerSecond, FlushesPerSecond *float64
	// Average times are per completed request in the interval, in seconds.
	DiscardSeconds, FlushSeconds *float64
}

// LinkHealthRate holds deltas of one interface present in both samples with the same
// namespace, index and name. Error deltas point at cabling when they rise.
type LinkHealthRate struct {
	Namespace                                   string
	Index                                       uint32
	Name                                        string
	CarrierChanges                              *uint64
	RxCRCErrors, RxFrameErrors, RxLengthErrors  *uint64
	RxMissedErrors, TxCarrierErrors, Collisions *uint64
}

// sameSource accepts two cuts of one broker instance, host and boot whose collection
// windows are small against the interval between them.
func sameSource(previous, current *ProbeCut) (time.Duration, bool) {
	if previous == nil || current == nil || previous.HostID != current.HostID || previous.BootID != current.BootID ||
		previous.CaptureEndNs == 0 || current.CaptureEndNs == 0 {
		return 0, false
	}
	before := midpoint(previous.CaptureStartNs, previous.CaptureEndNs)
	after := midpoint(current.CaptureStartNs, current.CaptureEndNs)
	if after <= before || previous.CaptureEndNs < previous.CaptureStartNs ||
		current.CaptureEndNs < current.CaptureStartNs {
		return 0, false
	}
	elapsed := after - before
	// Each counter was read somewhere in its window: half of each window bounds the error.
	uncertainty := (previous.CaptureEndNs-previous.CaptureStartNs)/halves +
		(current.CaptureEndNs-current.CaptureStartNs)/halves
	if float64(uncertainty) > maxTimingErrorRatio*float64(elapsed) || elapsed > math.MaxInt64 {
		return 0, false
	}
	return time.Duration(elapsed), true
}

// NodeHealthDelta derives rates from two samples of the same broker instance.
func NodeHealthDelta(previous, current *NodeHealthSample) NodeHealthRates {
	var out NodeHealthRates
	if previous == nil || current == nil || previous.Instance != current.Instance {
		return out
	}
	if elapsed, ok := sameSource(previous.Host, current.Host); ok {
		out.HostElapsed = elapsed
		out.deriveHost(previous.Host.HostRecord(), current.Host.HostRecord(), elapsed.Seconds())
	}
	if elapsed, ok := sameSource(previous.Disks, current.Disks); ok {
		out.Disks = diskRates(previous.Disks, current.Disks, elapsed.Seconds())
	}
	if _, ok := sameSource(previous.Interfaces, current.Interfaces); ok {
		out.Interfaces = linkDeltas(previous.Interfaces, current.Interfaces)
	}
	if _, ok := sameSource(previous.ZFS, current.ZFS); ok {
		out.ZfsArcHitRatio, out.ZfsArcDemandDataHitRatio = arcRatios(arcOf(previous.ZFS), arcOf(current.ZFS))
	}
	return out
}

func (out *NodeHealthRates) deriveHost(previous, current *v1.Host, seconds float64) {
	if previous == nil || current == nil {
		return
	}
	per := seconds // counterRate divides by the interval in seconds.
	out.SwapInBytesPerSecond = rate(previous.SwapInBytes, current.SwapInBytes, per)
	out.SwapOutBytesPerSecond = rate(previous.SwapOutBytes, current.SwapOutBytes, per)
	old, now := previous.GetVmstat(), current.GetVmstat()
	if old != nil && now != nil {
		out.MajorFaultsPerSecond = rate(old.MajorFaults, now.MajorFaults, per)
		out.ScannedKswapdPagesPerSecond = rate(old.ScannedKswapdPages, now.ScannedKswapdPages, per)
		out.ScannedDirectPagesPerSecond = rate(old.ScannedDirectPages, now.ScannedDirectPages, per)
		out.ReclaimedKswapdPagesPerSecond = rate(old.ReclaimedKswapdPages, now.ReclaimedKswapdPages, per)
		out.ReclaimedDirectPagesPerSecond = rate(old.ReclaimedDirectPages, now.ReclaimedDirectPages, per)
		out.AllocationStallsPerSecond = rate(old.AllocationStalls, now.AllocationStalls, per)
		out.OOMKills = delta(old.OomKills, now.OomKills)
	}
	stall := func(a, b *v1.PressureLine) *float64 {
		if a == nil || b == nil || b.GetTotalUs() < a.GetTotalUs() {
			return nil
		}
		return new(min(1, float64(b.GetTotalUs()-a.GetTotalUs())/1e6/seconds))
	}
	out.CPUSomeStall = stall(previous.GetCpuPressure().GetSome(), current.GetCpuPressure().GetSome())
	out.MemorySomeStall = stall(previous.GetMemoryPressure().GetSome(), current.GetMemoryPressure().GetSome())
	out.MemoryFullStall = stall(previous.GetMemoryPressure().GetFull(), current.GetMemoryPressure().GetFull())
	out.IOSomeStall = stall(previous.GetIoPressure().GetSome(), current.GetIoPressure().GetSome())
	out.IOFullStall = stall(previous.GetIoPressure().GetFull(), current.GetIoPressure().GetFull())
	out.IRQFullStall = stall(previous.GetIrqPressure().GetFull(), current.GetIrqPressure().GetFull())
}

func diskRates(previous, current *ProbeCut, seconds float64) []DiskHealthRate {
	old := make(map[string]*v1.Disk, len(previous.Records))
	for _, r := range previous.Records {
		if d := r.GetDisk(); d != nil {
			old[d.GetName()] = d
		}
	}
	per := seconds
	var out []DiskHealthRate
	for _, r := range current.Records {
		d := r.GetDisk()
		was := old[d.GetName()]
		if d == nil || was == nil || d.GetMajor() != was.GetMajor() || d.GetMinor() != was.GetMinor() {
			continue
		}
		entry := DiskHealthRate{Name: d.GetName()}
		if weighted := delta(was.WeightedIoTimeNs, d.WeightedIoTimeNs); weighted != nil {
			entry.QueueDepth = new(float64(*weighted) / 1e9 / seconds)
		}
		entry.DiscardsPerSecond = rate(was.Discards, d.Discards, per)
		entry.DiscardBytesPerSecond = rate(was.DiscardBytes, d.DiscardBytes, per)
		entry.FlushesPerSecond = rate(was.Flushes, d.Flushes, per)
		entry.DiscardSeconds = perRequest(was.DiscardTimeNs, d.DiscardTimeNs, was.Discards, d.Discards)
		entry.FlushSeconds = perRequest(was.FlushTimeNs, d.FlushTimeNs, was.Flushes, d.Flushes)
		out = append(out, entry)
	}
	return out
}

func perRequest(oldTime, newTime, oldCount, newCount *uint64) *float64 {
	timeDelta, countDelta := delta(oldTime, newTime), delta(oldCount, newCount)
	if timeDelta == nil || countDelta == nil || *countDelta == 0 {
		return nil
	}
	return new(float64(*timeDelta) / 1e9 / float64(*countDelta))
}

func linkDeltas(previous, current *ProbeCut) []LinkHealthRate {
	type key struct {
		namespace string
		index     uint32
		name      string
	}
	old := make(map[key]*v1.Interface, len(previous.Records))
	for _, r := range previous.Records {
		if link := r.GetInterface(); link != nil {
			old[key{link.GetNamespace(), link.GetIndex(), link.GetName()}] = link
		}
	}
	var out []LinkHealthRate
	for _, r := range current.Records {
		link := r.GetInterface()
		was := old[key{link.GetNamespace(), link.GetIndex(), link.GetName()}]
		if link == nil || was == nil {
			continue
		}
		entry := LinkHealthRate{Namespace: link.GetNamespace(), Index: link.GetIndex(), Name: link.GetName()}
		if was.CarrierChanges != nil && link.CarrierChanges != nil &&
			link.GetCarrierChanges() >= was.GetCarrierChanges() {
			entry.CarrierChanges = new(uint64(link.GetCarrierChanges() - was.GetCarrierChanges()))
		}
		if a, b := was.GetErrors(), link.GetErrors(); a != nil && b != nil {
			change := func(x, y uint64) *uint64 { return delta(&x, &y) }
			entry.RxCRCErrors = change(a.GetRxCrcErrors(), b.GetRxCrcErrors())
			entry.RxFrameErrors = change(a.GetRxFrameErrors(), b.GetRxFrameErrors())
			entry.RxLengthErrors = change(a.GetRxLengthErrors(), b.GetRxLengthErrors())
			entry.RxMissedErrors = change(a.GetRxMissedErrors(), b.GetRxMissedErrors())
			entry.TxCarrierErrors = change(a.GetTxCarrierErrors(), b.GetTxCarrierErrors())
			entry.Collisions = change(a.GetCollisions(), b.GetCollisions())
		}
		out = append(out, entry)
	}
	return out
}

func arcOf(cut *ProbeCut) *v1.ZfsArc {
	for _, r := range cut.Records {
		if arc := r.GetZfsArc(); arc != nil {
			return arc
		}
	}
	return nil
}

func arcRatios(previous, current *v1.ZfsArc) (*float64, *float64) {
	if previous == nil || current == nil {
		return nil, nil
	}
	return hitRatio(previous.Hits, current.Hits, previous.Misses, current.Misses),
		hitRatio(previous.DemandDataHits, current.DemandDataHits, previous.DemandDataMisses, current.DemandDataMisses)
}

func hitRatio(oldHits, newHits, oldMisses, newMisses *uint64) *float64 {
	hits, misses := delta(oldHits, newHits), delta(oldMisses, newMisses)
	if hits == nil || misses == nil || *hits+*misses == 0 {
		return nil
	}
	return new(float64(*hits) / float64(*hits+*misses))
}
