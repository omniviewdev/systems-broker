package observation

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// Resource group capability IDs declared by the resource-groups probe and by
// selected Linux process reads.
const (
	CapabilityResourceGroups        CapabilityID = "cgroup.groups"
	CapabilityResourceGroupIO       CapabilityID = "cgroup.io"
	CapabilityResourceGroupPressure CapabilityID = "cgroup.pressure"
	CapabilityProcessNamespaces     CapabilityID = "process.namespaces"
	CapabilityProcessFileDevices    CapabilityID = "process.fd-devices"
)

// ResourceGroupsProbe is the broker probe that reads Linux cgroup v2 groups.
const ResourceGroupsProbe = linuxcgroup.Probe

// Resource group field projection names for ReadResourceGroups.
const (
	ResourceGroupCPU          = linuxcgroup.FieldCPU
	ResourceGroupMemory       = linuxcgroup.FieldMemory
	ResourceGroupMemoryStat   = linuxcgroup.FieldMemoryStat
	ResourceGroupMemoryEvents = linuxcgroup.FieldMemoryEvents
	ResourceGroupSwap         = linuxcgroup.FieldSwap
	ResourceGroupPids         = linuxcgroup.FieldPids
	ResourceGroupIO           = linuxcgroup.FieldIO
	ResourceGroupPressure     = linuxcgroup.FieldPressure
)

// ResourceGroupSample is one consistent broker cut of the selected groups.
// Groups are sorted by object ID. Records are owned by the sample; do not mutate them.
type ResourceGroupSample struct {
	Instance, HostID, BootID, Namespace string
	// Capture is the runtime's monotonic collection window, for display. Rates do not
	// use it: a busy host can spread one collection over a long time, so each group
	// carries its own read window.
	CaptureStartNs, CaptureEndNs uint64
	ObservedUnixNano             int64
	// Complete proves every group below the roots was enumerated within the bounds.
	Complete    bool
	Partial     bool
	Limitations []string
	Groups      []*v1.ResourceGroup
}

// ReadResourceGroups takes the first snapshot of a fresh watch, so the groups
// come from one native collection, then closes the watch. Selection must name
// explicit roots and bounds; fields choose the sections to read.
func ReadResourceGroups(
	ctx context.Context, broker *client.Client, selection *v1.ResourceGroupSelection, fields ...string,
) (*ResourceGroupSample, error) {
	if !linuxcgroup.ValidSelection(selection) {
		return nil, ErrInvalidRequest
	}
	watch, err := broker.Watch(ctx, &v1.Request{
		Probe: ResourceGroupsProbe, Operation: v1.Operation_WATCH, Fields: fields, RequireFresh: true,
		Filter: &v1.Filter{ResourceGroups: selection},
	})
	if err != nil {
		return nil, unsupportedResourceGroups(err)
	}
	defer watch.Close()
	cut := resourceGroupCut{limit: int(selection.GetMaxGroups())}
	for !cut.ended {
		batches, recvErr := watch.RecvBatch(ctx)
		if recvErr != nil {
			return nil, unsupportedResourceGroups(recvErr)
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
	slices.SortFunc(cut.sample.Groups, func(a, b *v1.ResourceGroup) int {
		return cmp.Compare(a.GetRef().GetObjectId(), b.GetRef().GetObjectId())
	})
	for i := 1; i < len(cut.sample.Groups); i++ {
		if cut.sample.Groups[i].GetRef().GetObjectId() == cut.sample.Groups[i-1].GetRef().GetObjectId() {
			return nil, errCut
		}
	}
	return &cut.sample, nil
}

// unsupportedResourceGroups reports a broker without the probe as UNSUPPORTED,
// like the other typed reads; every other error is returned unchanged.
func unsupportedResourceGroups(err error) error {
	if client.IsUnknownProbe(err) {
		return &client.Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support resource groups"}
	}
	return err
}

type resourceGroupCut struct {
	sample         ResourceGroupSample
	route          hostSource
	sequence       uint64
	limit          int
	started, ended bool
}

func (c *resourceGroupCut) accept(instance string, b *v1.Batch) error {
	route := sampleSource(b)
	if !route.valid(instance, b) || b.GetNextCursor() != "" || c.ended {
		return errCut
	}
	m := b.GetMetadata()
	if !c.started {
		window := capture(b)
		if b.GetKind() != v1.EventKind_SNAPSHOT_START || len(b.GetRecords()) != 0 || window.start == 0 {
			return errCut
		}
		c.started, c.route, c.sequence = true, route, b.GetSequence()
		c.sample = ResourceGroupSample{
			Instance: instance, HostID: route.host, BootID: route.boot, Namespace: route.namespace,
			CaptureStartNs: window.start, CaptureEndNs: window.end, ObservedUnixNano: m.GetObservedUnixNano(),
			Complete: m.GetEnumerationComplete(), Partial: m.GetPartial() || b.GetSyncState() == v1.SyncState_PARTIAL,
			Limitations: m.GetLimitations(),
		}
		return nil
	}
	if route != c.route || b.GetSequence() != c.sequence || m.GetObservedUnixNano() != c.sample.ObservedUnixNano {
		return errCut
	}
	if b.GetKind() == v1.EventKind_SNAPSHOT_END {
		c.ended = len(b.GetRecords()) == 0
		if !c.ended {
			return errCut
		}
		return nil
	}
	if b.GetKind() != v1.EventKind_SNAPSHOT {
		return errCut
	}
	for _, record := range b.GetRecords() {
		group := record.GetResourceGroup()
		ref := group.GetRef()
		if group == nil || len(c.sample.Groups) == c.limit || ref.GetObjectId() == 0 ||
			ref.GetHostId() != route.host || ref.GetBootId() != route.boot || ref.GetNamespace() != route.namespace {
			return errCut
		}
		c.sample.Groups = append(c.sample.Groups, group)
	}
	return nil
}

// ResourceGroupRate holds per-second rates and interval deltas for one group
// lifetime. A nil value has no measurement: no baseline, a reset, a gap, or an
// unavailable counter. Unchanged counters over a valid interval are a known zero.
type ResourceGroupRate struct {
	ObjectID uint64
	Path     string
	// Elapsed is the interval between the midpoints of this group's read windows in the
	// two samples; zero without a rate.
	Elapsed time.Duration
	// ElapsedError bounds how far Elapsed can differ from the true interval between the
	// two counter reads: half the sum of the two read windows. It is at most 10% of Elapsed.
	ElapsedError time.Duration
	// CPU rates are CPU seconds per second: 1.0 is one fully used logical CPU.
	CPUCores, CPUUserCores, CPUSystemCores *float64
	// ThrottledRunQueueSeconds is throttled_usec per second of wall time. The kernel
	// sums the throttled time of each CPU's run queue, so this is not a fraction of
	// wall time: it can reach the number of CPUs the group runs on. Measured on Linux
	// 6.12 with cpu.max 200000/100000 and six busy threads: 13.0 s in 3.5 s, or 3.7.
	ThrottledRunQueueSeconds *float64
	// ThrottledPeriodRatio is throttled periods per elapsed enforcement period of the
	// group's own cpu.max, from 0 to 1. Use it for "how often was the limit hit".
	ThrottledPeriodRatio                      *float64
	PageFaultsPerSecond, MajorFaultsPerSecond *float64
	// Event deltas count events in the interval; they are not rates.
	MemoryHighEvents, MemoryMaxEvents, OOMEvents, OOMKills, PidsMaxEvents *uint64
	// Pressure values are stall time per wall time, 0 to 1 per pressure line.
	CPUSomeStall, CPUFullStall, MemorySomeStall, MemoryFullStall, IOSomeStall, IOFullStall *float64
	// IO has one entry per device row present in both samples. Rows are never summed:
	// stacked block devices each account the same I/O. A rate is block I/O submitted
	// by this group's tasks; label it so. It excludes I/O the kernel issues from its
	// own threads (ZFS, kernel RBD, writeback of other groups) and network storage
	// I/O (NFS, librbd), so zero or no rows does not mean the group stored nothing.
	IO []ResourceGroupIORate
}

// ResourceGroupIORate holds io.stat rates of one device.
type ResourceGroupIORate struct {
	Major, Minor                               uint32
	ReadBytesPerSecond, WriteBytesPerSecond    *float64
	ReadOpsPerSecond, WriteOpsPerSecond        *float64
	DiscardBytesPerSecond, DiscardOpsPerSecond *float64
}

// ResourceGroupRates derives rates for each group of current. A group gets values
// only when previous comes from the same broker instance, host, boot and cgroup
// namespace and holds the same object ID, both samples carry the group's read
// window, the interval between the window midpoints is positive and no longer than
// max(3*cadence, 5s), and the timing error bound is at most 10% of the interval.
// Groups are judged separately: one slowly read group loses only its own rates.
// A counter that decreased has no rate.
func ResourceGroupRates(previous, current *ResourceGroupSample, cadence time.Duration) []ResourceGroupRate {
	if current == nil {
		return nil
	}
	out := make([]ResourceGroupRate, len(current.Groups))
	var old []*v1.ResourceGroup
	if previous != nil && previous.Instance == current.Instance && previous.HostID == current.HostID &&
		previous.BootID == current.BootID && previous.Namespace == current.Namespace {
		old = previous.Groups
	}
	for i, group := range current.Groups {
		out[i] = ResourceGroupRate{ObjectID: group.GetRef().GetObjectId(), Path: group.GetRef().GetPath()}
		j, found := slices.BinarySearchFunc(old, out[i].ObjectID, func(g *v1.ResourceGroup, id uint64) int {
			return cmp.Compare(g.GetRef().GetObjectId(), id)
		})
		if !found {
			continue
		}
		elapsed, bound, ok := groupInterval(old[j], group, cadence)
		if ok {
			out[i].Elapsed, out[i].ElapsedError = elapsed, bound
			out[i].derive(old[j], group, elapsed.Seconds())
		}
	}
	return out
}

// groupInterval measures between the midpoints of one group's two read windows.
// Each counter was read at an unknown instant inside its window, so the true
// interval differs by at most half the sum of the two window lengths.
func groupInterval(old, current *v1.ResourceGroup, cadence time.Duration) (time.Duration, time.Duration, bool) {
	const maxErrorShare, gapCadences, minimumGap = 10, 3, 5 * time.Second
	if old.ReadStartMonotonicNs == nil || old.ReadEndMonotonicNs == nil ||
		current.ReadStartMonotonicNs == nil || current.ReadEndMonotonicNs == nil {
		return 0, 0, false
	}
	s1, e1 := old.GetReadStartMonotonicNs(), old.GetReadEndMonotonicNs()
	s2, e2 := current.GetReadStartMonotonicNs(), current.GetReadEndMonotonicNs()
	if e1 < s1 || e2 < s2 || s2 < e1 {
		return 0, 0, false
	}
	const halves = 2 // Midpoints and the error bound are half a window.
	elapsed := (s2 + (e2-s2)/halves) - (s1 + (e1-s1)/halves)
	bound := (e1 - s1 + e2 - s2) / halves
	if elapsed == 0 || elapsed > math.MaxInt64 || bound > math.MaxInt64 ||
		elapsed > uint64(max(gapCadences*cadence, minimumGap)) || bound*maxErrorShare > elapsed {
		return 0, 0, false
	}
	return time.Duration(elapsed), time.Duration(bound), true
}

func (r *ResourceGroupRate) derive(old, current *v1.ResourceGroup, seconds float64) {
	r.deriveCPU(old.GetCpu(), current.GetCpu(), seconds)
	r.deriveMemory(old.GetMemory(), current.GetMemory(), seconds)
	if okStatus(old.GetPids().GetEventsStatus()) && okStatus(current.GetPids().GetEventsStatus()) {
		r.PidsMaxEvents = counterDelta(old.GetPids().EventsMax, current.GetPids().EventsMax)
	}
	r.derivePressure(old.GetPressure(), current.GetPressure(), seconds)
	r.deriveIO(old.GetIo(), current.GetIo(), seconds)
}

func (r *ResourceGroupRate) deriveCPU(old, current *v1.ResourceGroupCPU, seconds float64) {
	const microsecond = 1e-6
	if okStatus(old.GetStatStatus()) && okStatus(current.GetStatStatus()) {
		r.CPUCores = counterRate(old.UsageUsec, current.UsageUsec, seconds/microsecond)
		r.CPUUserCores = counterRate(old.UserUsec, current.UserUsec, seconds/microsecond)
		r.CPUSystemCores = counterRate(old.SystemUsec, current.SystemUsec, seconds/microsecond)
	}
	if okStatus(old.GetThrottlingStatus()) && okStatus(current.GetThrottlingStatus()) {
		r.ThrottledRunQueueSeconds = counterRate(old.ThrottledUsec, current.ThrottledUsec, seconds/microsecond)
		periods := counterDelta(old.NrPeriods, current.NrPeriods)
		throttled := counterDelta(old.NrThrottled, current.NrThrottled)
		if periods != nil && throttled != nil && *periods != 0 && *throttled <= *periods {
			r.ThrottledPeriodRatio = new(float64(*throttled) / float64(*periods))
		}
	}
}

func (r *ResourceGroupRate) deriveMemory(old, current *v1.ResourceGroupMemory, seconds float64) {
	if okStatus(old.GetStatStatus()) && okStatus(current.GetStatStatus()) {
		r.PageFaultsPerSecond = counterRate(old.GetStat().Pgfault, current.GetStat().Pgfault, seconds)
		r.MajorFaultsPerSecond = counterRate(old.GetStat().Pgmajfault, current.GetStat().Pgmajfault, seconds)
	}
	if okStatus(old.GetEventsStatus()) && okStatus(current.GetEventsStatus()) {
		before, after := old.GetEvents(), current.GetEvents()
		r.MemoryHighEvents = counterDelta(before.High, after.High)
		r.MemoryMaxEvents = counterDelta(before.Max, after.Max)
		r.OOMEvents = counterDelta(before.Oom, after.Oom)
		r.OOMKills = counterDelta(before.OomKill, after.OomKill)
	}
}

func (r *ResourceGroupRate) derivePressure(old, current *v1.ResourceGroupPressure, seconds float64) {
	const microsecond = 1e-6
	stall := func(oldStatus, currentStatus v1.ResourceGroupFieldStatus, before, after *v1.PressureLine) *float64 {
		if !okStatus(oldStatus) || !okStatus(currentStatus) || before == nil || after == nil {
			return nil
		}
		return counterRate(new(before.GetTotalUs()), new(after.GetTotalUs()), seconds/microsecond)
	}
	r.CPUSomeStall = stall(
		old.GetCpuStatus(),
		current.GetCpuStatus(),
		old.GetCpu().GetSome(),
		current.GetCpu().GetSome(),
	)
	r.CPUFullStall = stall(
		old.GetCpuStatus(),
		current.GetCpuStatus(),
		old.GetCpu().GetFull(),
		current.GetCpu().GetFull(),
	)
	r.MemorySomeStall = stall(old.GetMemoryStatus(), current.GetMemoryStatus(),
		old.GetMemory().GetSome(), current.GetMemory().GetSome())
	r.MemoryFullStall = stall(old.GetMemoryStatus(), current.GetMemoryStatus(),
		old.GetMemory().GetFull(), current.GetMemory().GetFull())
	r.IOSomeStall = stall(old.GetIoStatus(), current.GetIoStatus(), old.GetIo().GetSome(), current.GetIo().GetSome())
	r.IOFullStall = stall(old.GetIoStatus(), current.GetIoStatus(), old.GetIo().GetFull(), current.GetIo().GetFull())
}

func (r *ResourceGroupRate) deriveIO(old, current *v1.ResourceGroupIO, seconds float64) {
	if !okStatus(old.GetStatus()) || !okStatus(current.GetStatus()) {
		return
	}
	for _, device := range current.GetDevices() {
		i := slices.IndexFunc(old.GetDevices(), func(d *v1.ResourceGroupIODevice) bool {
			return d.GetMajor() == device.GetMajor() && d.GetMinor() == device.GetMinor()
		})
		if i < 0 {
			continue // A new row has no baseline; a reappearing device restarted its counters.
		}
		before := old.GetDevices()[i]
		r.IO = append(r.IO, ResourceGroupIORate{
			Major: device.GetMajor(), Minor: device.GetMinor(),
			ReadBytesPerSecond:    counterRate(before.ReadBytes, device.ReadBytes, seconds),
			WriteBytesPerSecond:   counterRate(before.WriteBytes, device.WriteBytes, seconds),
			ReadOpsPerSecond:      counterRate(before.ReadIos, device.ReadIos, seconds),
			WriteOpsPerSecond:     counterRate(before.WriteIos, device.WriteIos, seconds),
			DiscardBytesPerSecond: counterRate(before.DiscardBytes, device.DiscardBytes, seconds),
			DiscardOpsPerSecond:   counterRate(before.DiscardIos, device.DiscardIos, seconds),
		})
	}
}

func okStatus(status v1.ResourceGroupFieldStatus) bool {
	return status == v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK
}

// counterDelta subtracts integers before any conversion; a decrease is a reset.
func counterDelta(old, current *uint64) *uint64 {
	if old == nil || current == nil || *current < *old {
		return nil
	}
	return new(*current - *old)
}

func counterRate(old, current *uint64, per float64) *float64 {
	delta := counterDelta(old, current)
	if delta == nil || !(per > 0) {
		return nil
	}
	return new(float64(*delta) / per)
}
