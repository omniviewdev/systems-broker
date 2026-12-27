package observation

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"path"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// States a selection section reports for one native value.
const (
	stateAvailable   = "available"
	stateUnavailable = "unavailable"
	stateUnsupported = "unsupported"
	stateDenied      = "denied"
)

const (
	maxSelectionRequest = 512
	maxSelectionReply   = 26 << 10
	selectionTimeout    = 3 * time.Second
	maxExecutableBytes  = 4096
)

type processSelectionRequest struct {
	Epoch              string `json:"epoch"`
	RowID              string `json:"rowId"`
	CapabilityEpoch    string `json:"capabilityEpoch,omitempty"`
	CapabilityRevision uint64 `json:"capabilityRevision,omitempty"`
}

type processSelectionReply struct {
	processSelectionRequest

	State           string                  `json:"state"`
	Sample          *processSelectionSample `json:"sample,omitempty"`
	Capability      *OperationCapability    `json:"capability"`
	GroupCapability *OperationCapability    `json:"groupCapability,omitempty"`
}

type processSelectionSample struct {
	SampledAtMS          int64                  `json:"sampledAtMs"`
	Executable           *string                `json:"executable"`
	ExecutableState      string                 `json:"executableState"`
	CPUUserNS            *uint64                `json:"cpuUserNs"`
	CPUSystemNS          *uint64                `json:"cpuSystemNs"`
	CPUState             string                 `json:"cpuState"`
	RSSBytes             *uint64                `json:"rssBytes"`
	VirtualBytes         *uint64                `json:"virtualBytes"`
	VirtualState         string                 `json:"virtualState"`
	FootprintBytes       *uint64                `json:"footprintBytes"`
	ReadBytes            *uint64                `json:"readBytes"`
	WriteBytes           *uint64                `json:"writeBytes"`
	RusageState          string                 `json:"rusageState"`
	IOKind               *string                `json:"ioKind"`
	PageFaults           *uint64                `json:"pageFaults"`
	PageIns              *uint64                `json:"pageIns"`
	IdleWakeups          *uint64                `json:"idleWakeups"`
	InterruptWakeups     *uint64                `json:"interruptWakeups"`
	PSSBytes             *uint64                `json:"pssBytes,omitempty"`
	PrivateResidentBytes *uint64                `json:"privateResidentBytes,omitempty"`
	SmapsState           string                 `json:"smapsState,omitempty"`
	Cgroup               *processSelectionGroup `json:"cgroup,omitempty"`
}

type processSelectionGroup struct {
	MemoryVersion          string  `json:"memoryVersion"`
	CPUVersion             string  `json:"cpuVersion"`
	MemoryCurrentBytes     *uint64 `json:"memoryCurrentBytes"`
	MemoryMaxBytes         *uint64 `json:"memoryMaxBytes"`
	MemoryUnlimited        bool    `json:"memoryUnlimited"`
	CPUQuotaUS             *uint64 `json:"cpuQuotaUs"`
	CPUPeriodUS            *uint64 `json:"cpuPeriodUs"`
	CPUUnlimited           bool    `json:"cpuUnlimited"`
	MemoryCurrentState     string  `json:"memoryCurrentState"`
	MemoryMaxState         string  `json:"memoryMaxState"`
	CPUState               string  `json:"cpuState"`
	SampledMonotonicMS     uint64  `json:"sampledMonotonicMs"`
	ClockInstance          string  `json:"clockInstance,omitempty"`
	CPUIdentity            string  `json:"cpuIdentity,omitempty"`
	CPUPeriods             *uint64 `json:"cpuPeriods"`
	CPUThrottledPeriods    *uint64 `json:"cpuThrottledPeriods"`
	CPUPeriodsState        string  `json:"cpuPeriodsState"`
	MemoryIdentity         string  `json:"memoryIdentity,omitempty"`
	MemoryLimitEvents      *uint64 `json:"memoryLimitEvents"`
	MemoryLimitEventsState string  `json:"memoryLimitEventsState"`
	TasksVersion           string  `json:"tasksVersion"`
	TasksCurrent           *uint64 `json:"tasksCurrent"`
	TasksMax               *uint64 `json:"tasksMax"`
	TasksUnlimited         bool    `json:"tasksUnlimited"`
	TasksCurrentState      string  `json:"tasksCurrentState"`
	TasksMaxState          string  `json:"tasksMaxState"`
}

type processDetailClient interface {
	ProcessDetail(context.Context, *v1.ProcessRef) (*v1.Batch, error)
}

// The admitted prefix of an immutable, encoded process cut is the only lookup
// authority. No map rebuild, process rescan, or browser-provided PID/ref.
type processSelectionCut struct {
	client processDetailClient
	source hostSource
	rows   []row
}

func (c *processSelectionCut) lookup(in processSelectionRequest) (lifetime, bool) {
	if c.source.instance != in.Epoch {
		return lifetime{}, false
	}
	i := sort.Search(len(c.rows), func(i int) bool { return c.rows[i].ID >= in.RowID })
	if i == len(c.rows) || c.rows[i].ID != in.RowID {
		return lifetime{}, false
	}
	return lifetime{pid: c.rows[i].PID, birth: c.rows[i].birth}, true
}

type processSelection struct {
	life       context.Context
	slot       chan struct{}
	mu         sync.RWMutex
	cut        processSelectionCut
	owner      *Sampler
	needsStamp atomic.Bool
}

func (s *processSelection) accept(client processDetailClient, from *hostSource, rows []row) {
	s.mu.Lock()
	s.cut = processSelectionCut{client: client, source: *from, rows: rows}
	s.mu.Unlock()
}

func (s *processSelection) clear() {
	s.mu.Lock()
	s.cut = processSelectionCut{}
	s.mu.Unlock()
}

func (s *processSelection) lookup(in processSelectionRequest) (processDetailClient, hostSource, lifetime, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	key, ok := s.cut.lookup(in)
	return s.cut.client, s.cut.source, key, ok
}

func (s *processSelection) current(in processSelectionRequest, from *hostSource, key lifetime) bool {
	_, latestSource, latest, ok := s.lookup(in)
	return ok && latestSource == *from && latest == key
}

func (s *processSelection) observe(
	ctx context.Context, in processSelectionRequest, section v1.ProcessInventorySection,
) (*v1.Batch, hostSource, lifetime, string, CapabilityReason, error) {
	if s.life.Err() != nil {
		return nil, hostSource{}, lifetime{}, "", "", context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return nil, hostSource{}, lifetime{}, "", "", err
	}
	broker, cutSource, key, ok := s.lookup(in)
	if !ok {
		return nil, hostSource{}, lifetime{}, stateUnavailable, CapabilityStaleSelection, nil
	}
	route := cutSource.target
	ref := &v1.ProcessRef{
		HostId:     route.host,
		BootId:     route.boot,
		Namespace:  route.namespace,
		Pid:        key.pid,
		StartToken: key.birth,
	}
	var batch *v1.Batch
	var err error
	if section == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED {
		batch, err = broker.ProcessDetail(ctx, ref)
	} else if inventory, found := broker.(processInventoryClient); found {
		batch, err = inventory.ProcessInventory(ctx, ref, section)
	} else {
		return nil, cutSource, key, stateUnsupported, CapabilityUnsupported, nil
	}
	if s.life.Err() != nil {
		return nil, hostSource{}, lifetime{}, "", "", context.Canceled
	}
	if errErr := ctx.Err(); errErr != nil {
		return nil, hostSource{}, lifetime{}, "", "", errErr
	}
	if !s.current(in, &cutSource, key) {
		return nil, hostSource{}, lifetime{}, stateUnavailable, CapabilityStaleSelection, nil
	}
	if err != nil {
		return nil, cutSource, key, selectionErrorState(
				err,
			), capabilityOutcome(
				selectedOperation(section),
				false,
				err,
			).Reason, nil
	}
	return batch, cutSource, key, stateUnavailable, CapabilityFailed, nil
}

func selectionErrorState(err error) string {
	if e, ok := errors.AsType[*client.Error](err); ok {
		if e.Code == v1.Code_RESOURCE_GONE || e.Code == v1.Code_STALE_IDENTITY {
			return "ended"
		}
		if e.Code == v1.Code_POLICY_DENIED || e.Code == v1.Code_PERMISSION_DENIED {
			return stateDenied
		}
		if e.Code == v1.Code_UNSUPPORTED {
			return stateUnsupported
		}
	}
	return stateUnavailable
}

func projectProcessSelection(b *v1.Batch, from *hostSource, key lifetime) *processSelectionSample {
	d := b.GetProcessDetail()
	observed := selectedObservationTime(b, d.GetRef(), from, key)
	if observed == 0 {
		return nil
	}
	out := &processSelectionSample{
		SampledAtMS:     observed / int64(time.Millisecond),
		ExecutableState: selectionFieldState(d.GetExecutableStatus()),
		CPUState:        selectionFieldState(d.GetCpuStatus()),
		VirtualState:    selectionFieldState(d.GetVirtualStatus()),
		RusageState:     selectionFieldState(d.GetRusageStatus()),
	}
	out.admitExecutable(d)
	linux := from.collector == linuxProcessSource
	if linux {
		out.admitSmaps(d)
		out.admitCgroup(b, d, from)
	}
	out.admitCPU(d)
	out.admitVirtual(d, linux)
	out.admitRusage(d, linux)
	out.retireEmptySections(linux)
	return out
}

func (out *processSelectionSample) admitExecutable(d *v1.ProcessDetail) {
	if out.ExecutableState != stateAvailable {
		return
	}
	exe := d.GetExecutable()
	if len(exe) <= maxExecutableBytes && utf8.ValidString(exe) && path.IsAbs(exe) &&
		text(exe, maxExecutableBytes) == exe {
		out.Executable = d.Executable
	} else {
		out.ExecutableState = stateUnavailable
	}
}

// admitSmaps takes Linux proportional memory. Both counters or neither.
func (out *processSelectionSample) admitSmaps(d *v1.ProcessDetail) {
	if d.SmapsStatus == nil {
		return
	}
	out.SmapsState = selectionFieldState(d.GetSmapsStatus())
	if out.SmapsState != stateAvailable {
		return
	}
	out.PSSBytes, out.PrivateResidentBytes = safeCounter(d.PssBytes), safeCounter(d.PrivateResidentBytes)
	if out.PSSBytes == nil || out.PrivateResidentBytes == nil {
		out.SmapsState = stateUnavailable
		out.PSSBytes, out.PrivateResidentBytes = nil, nil
	}
}

// admitCgroup takes the Linux control-group counters and stamps them with the broker's clock.
func (out *processSelectionSample) admitCgroup(b *v1.Batch, d *v1.ProcessDetail, from *hostSource) {
	if d.GetCgroup() == nil {
		return
	}
	out.Cgroup = projectProcessCgroup(d.GetCgroup())
	start, end := b.GetCollectionStartMonotonicNs(), b.GetCollectionEndMonotonicNs()
	if start != 0 && end >= start && validSelectionID(from.instance) {
		out.Cgroup.SampledMonotonicMS = start/uint64(time.Millisecond) + 1
		out.Cgroup.ClockInstance = from.instance
	}
}

func (out *processSelectionSample) admitCPU(d *v1.ProcessDetail) {
	if out.CPUState == stateAvailable {
		out.CPUUserNS, out.CPUSystemNS = safeCounter(d.CpuUserNs), safeCounter(d.CpuSystemNs)
	}
}

func (out *processSelectionSample) admitVirtual(d *v1.ProcessDetail, linux bool) {
	if out.VirtualState != stateAvailable {
		return
	}
	out.VirtualBytes, out.PageFaults = safeCounter(d.VirtualBytes), safeCounter(d.PageFaults)
	if linux {
		out.RSSBytes = safeCounter(d.RssBytes)
	}
}

func (out *processSelectionSample) admitRusage(d *v1.ProcessDetail, linux bool) {
	if out.RusageState != stateAvailable {
		return
	}
	if !linux {
		out.RSSBytes, out.FootprintBytes = safeCounter(d.RssBytes), safeCounter(d.PhysicalFootprintBytes)
		out.PageIns, out.IdleWakeups, out.InterruptWakeups = safeCounter(
			d.PageIns,
		), safeCounter(
			d.IdleWakeups,
		), safeCounter(
			d.InterruptWakeups,
		)
	}
	out.ReadBytes, out.WriteBytes = safeCounter(d.DiskReadBytes), safeCounter(d.DiskWriteBytes)
	if out.ReadBytes != nil || out.WriteBytes != nil {
		out.IOKind = new("disk")
	}
}

// retireEmptySections reports a section as unavailable when the call
// succeeded but no value in it passed the transport bounds.
func (out *processSelectionSample) retireEmptySections(linux bool) {
	if out.CPUState == stateAvailable && out.CPUUserNS == nil && out.CPUSystemNS == nil {
		out.CPUState = stateUnavailable
	}
	if out.VirtualState == stateAvailable && out.VirtualBytes == nil && out.PageFaults == nil &&
		(!linux || out.RSSBytes == nil) {
		out.VirtualState = stateUnavailable
	}
	if out.RusageState == stateAvailable && out.IOKind == nil && (linux ||
		out.RSSBytes == nil && out.FootprintBytes == nil && out.PageIns == nil && out.IdleWakeups == nil && out.InterruptWakeups == nil) {
		out.RusageState = stateUnavailable
	}
}

func projectProcessCgroup(group *v1.ProcessCgroupDetail) *processSelectionGroup {
	out := &processSelectionGroup{
		MemoryVersion: group.GetMemoryVersion(), CPUVersion: group.GetCpuVersion(),
		MemoryCurrentState:     selectionFieldState(group.GetMemoryCurrentStatus()),
		MemoryMaxState:         selectionFieldState(group.GetMemoryMaxStatus()),
		CPUState:               selectionFieldState(group.GetCpuStatus()),
		CPUPeriodsState:        selectionFieldState(group.GetCpuPeriodsStatus()),
		MemoryLimitEventsState: selectionFieldState(group.GetMemoryLimitEventsStatus()),
		TasksVersion:           group.GetTasksVersion(),
		TasksCurrentState:      selectionFieldState(group.GetTasksCurrentStatus()),
		TasksMaxState:          selectionFieldState(group.GetTasksMaxStatus()),
	}
	out.admitMemoryCurrent(group)
	out.admitMemoryMax(group)
	out.admitCPULimit(group)
	out.admitCPUPeriods(group)
	out.admitMemoryLimitEvents(group)
	out.admitTasksCurrent(group)
	out.admitTasksMax(group)
	return out
}

func (out *processSelectionGroup) admitMemoryCurrent(group *v1.ProcessCgroupDetail) {
	if out.MemoryCurrentState != stateAvailable {
		return
	}
	out.MemoryCurrentBytes = safeCounter(group.MemoryCurrentBytes)
	if out.MemoryCurrentBytes == nil {
		out.MemoryCurrentState = stateUnavailable
	}
}

func (out *processSelectionGroup) admitMemoryMax(group *v1.ProcessCgroupDetail) {
	if out.MemoryMaxState != stateAvailable {
		return
	}
	out.MemoryMaxBytes, out.MemoryUnlimited = safeCounter(group.MemoryMaxBytes), group.GetMemoryUnlimited()
	if out.MemoryMaxBytes == nil && !out.MemoryUnlimited {
		out.MemoryMaxState = stateUnavailable
	}
}

// admitCPULimit takes the CPU quota, which needs a period and either a quota or an explicit unlimited mark.
func (out *processSelectionGroup) admitCPULimit(group *v1.ProcessCgroupDetail) {
	if out.CPUState != stateAvailable {
		return
	}
	out.CPUQuotaUS, out.CPUPeriodUS = safeCounter(group.CpuQuotaUs), safeCounter(group.CpuPeriodUs)
	out.CPUUnlimited = group.GetCpuUnlimited()
	if out.CPUPeriodUS == nil || (out.CPUQuotaUS == nil && !out.CPUUnlimited) {
		out.CPUState = stateUnavailable
		out.CPUQuotaUS, out.CPUPeriodUS, out.CPUUnlimited = nil, nil, false
	}
}

func (out *processSelectionGroup) admitCPUPeriods(group *v1.ProcessCgroupDetail) {
	if out.CPUPeriodsState != stateAvailable {
		return
	}
	periods, throttled := safeCounter(group.CpuPeriods), safeCounter(group.CpuThrottledPeriods)
	if periods == nil || throttled == nil || group.GetCpuGroupIdentity() == "" {
		out.CPUPeriodsState = stateUnavailable
		return
	}
	out.CPUPeriods, out.CPUThrottledPeriods, out.CPUIdentity = periods, throttled, group.GetCpuGroupIdentity()
}

func (out *processSelectionGroup) admitMemoryLimitEvents(group *v1.ProcessCgroupDetail) {
	if out.MemoryLimitEventsState != stateAvailable {
		return
	}
	events := safeCounter(group.MemoryLimitEvents)
	if events == nil || group.GetMemoryGroupIdentity() == "" {
		out.MemoryLimitEventsState = stateUnavailable
		return
	}
	out.MemoryLimitEvents, out.MemoryIdentity = events, group.GetMemoryGroupIdentity()
}

func (out *processSelectionGroup) admitTasksCurrent(group *v1.ProcessCgroupDetail) {
	if out.TasksCurrentState != stateAvailable {
		return
	}
	out.TasksCurrent = safeCounter(group.TasksCurrent)
	if out.TasksCurrent == nil {
		out.TasksCurrentState = stateUnavailable
	}
}

// admitTasksMax takes the task limit, which is exactly one of a number or an explicit unlimited mark.
func (out *processSelectionGroup) admitTasksMax(group *v1.ProcessCgroupDetail) {
	if out.TasksMaxState != stateAvailable {
		return
	}
	out.TasksMax, out.TasksUnlimited = safeCounter(group.TasksMax), group.GetTasksUnlimited()
	if (out.TasksMax != nil) == out.TasksUnlimited {
		out.TasksMax, out.TasksUnlimited, out.TasksMaxState = nil, false, stateUnavailable
	}
}

const linuxProcessSource = "linux/procfs"

func selectedObservationTime(b *v1.Batch, ref *v1.ProcessRef, from *hostSource, key lifetime) int64 {
	var collector string
	switch from.collector {
	case linuxProcessSource:
		collector = linuxProcessSource
	case "darwin/native/processes":
		collector = "darwin.libproc"
	default:
		return 0
	}
	m := b.GetMetadata()
	identity, ok := from.key(ref)
	start, observed, end := b.GetCollectionStartUnixNano(), m.GetObservedUnixNano(), b.GetCollectionEndUnixNano()
	if !ok || identity != key || b.GetInstanceId() != from.instance || source(m) != from.target ||
		m.GetSource() != collector ||
		b.GetLost() != 0 ||
		start <= 0 ||
		end <= 0 ||
		observed < min(start, end) ||
		observed > max(start, end) {
		return 0
	}
	return observed
}

func selectionFieldState(code v1.Code) string {
	if code == v1.Code_OK {
		return stateAvailable
	}
	if code == v1.Code_PERMISSION_DENIED || code == v1.Code_POLICY_DENIED {
		return stateDenied
	}
	if code == v1.Code_UNSUPPORTED {
		return stateUnsupported
	}
	return stateUnavailable
}

// optional returns a pointer to value only when the proto field was present on the wire.
func optional[T any](present bool, value T) *T {
	if !present {
		return nil
	}
	return &value
}

func safeCounter(v *uint64) *uint64 {
	if v != nil && *v <= maxSafeInt {
		return v
	}
	return nil
}

// conditional reports whether the request pins the capability evidence it was made under.
func (in *processInventoryRequest) conditional() bool {
	return in.CapabilityEpoch != "" || in.CapabilityRevision != 0
}

// parseSelectionRequest decodes and validates a selection or inventory request.
// It returns the requested inventory section (unspecified for the overview) and the reply size limit.
func (s *processSelection) parseSelectionRequest(
	request []byte, inventory bool,
) (processInventoryRequest, v1.ProcessInventorySection, int, error) {
	if len(request) == 0 || len(request) > maxSelectionRequest {
		return processInventoryRequest{}, 0, 0, ErrInvalidRequest
	}
	var in processInventoryRequest
	limit := maxSelectionReply
	var section v1.ProcessInventorySection
	if inventory {
		if jsonv2.Unmarshal(request, &in, jsonv2.RejectUnknownMembers(true)) != nil {
			return processInventoryRequest{}, 0, 0, ErrInvalidRequest
		}
		section = inventorySection(in.Section)
		if section == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED {
			return processInventoryRequest{}, 0, 0, ErrInvalidRequest
		}
		limit = maxInventoryReply
	} else if jsonv2.Unmarshal(request, &in.processSelectionRequest, jsonv2.RejectUnknownMembers(true)) != nil {
		return processInventoryRequest{}, 0, 0, ErrInvalidRequest
	}
	if !validSelectionID(in.Epoch) || !validSelectionID(in.RowID) {
		return processInventoryRequest{}, 0, 0, ErrInvalidRequest
	}
	if in.conditional() &&
		(!validSelectionID(in.CapabilityEpoch) || in.CapabilityRevision == 0 || s.owner == nil || s.owner.broker == nil) {
		return processInventoryRequest{}, 0, 0, ErrInvalidRequest
	}
	return in, section, limit, nil
}

// currentCapability reports whether the evidence the request was made under still holds.
// An unconditional request holds only until a capability change needs a stamp.
func (s *processSelection) currentCapability(
	in *processInventoryRequest, id CapabilityID, inventory bool, groupRevision uint64,
) bool {
	if !in.conditional() {
		return !s.needsStamp.Load()
	}
	return s.owner.broker.ObservationEpoch() == in.CapabilityEpoch &&
		s.owner.operationRevision(id) == in.CapabilityRevision &&
		(inventory || s.owner.operationRevision(CapabilityProcessGroupCounters) == groupRevision)
}

func (s *processSelection) reply(ctx context.Context, request []byte, inventory bool) ([]byte, error) {
	in, section, limit, err := s.parseSelectionRequest(request, inventory)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, selectionTimeout)
	defer cancel()
	defer context.AfterFunc(s.life, cancel)()
	select {
	case s.slot <- struct{}{}:
		defer func() { <-s.slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	id := selectedOperation(section)
	var groupRevision uint64
	if in.conditional() && !inventory {
		groupRevision = s.owner.operationRevision(CapabilityProcessGroupCounters)
	}
	if !s.currentCapability(&in, id, inventory, groupRevision) {
		return encodeStaleSelection(in, section)
	}
	batch, from, key, state, reason, err := s.observe(ctx, in.processSelectionRequest, section)
	if err != nil {
		return nil, err
	}
	data, err := encodeSelection(in, section, batch, &from, key, state, reason)
	if err == nil && (!s.currentCapability(&in, id, inventory, groupRevision) ||
		key != (lifetime{}) && !s.current(in.processSelectionRequest, &from, key)) {
		// The capability or table can advance during collection or encoding.
		data, err = encodeStaleSelection(in, section)
	}
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, ErrReplyLimit
	}
	if errErr := s.life.Err(); errErr != nil {
		return nil, errErr
	}
	if errErr := ctx.Err(); errErr != nil {
		return nil, errErr
	}
	return data, nil
}

func encodeStaleSelection(in processInventoryRequest, section v1.ProcessInventorySection) ([]byte, error) {
	return encodeSelection(in, section, nil, &hostSource{}, lifetime{}, stateUnavailable, CapabilityStaleSelection)
}

func encodeSelection(
	in processInventoryRequest,
	section v1.ProcessInventorySection,
	batch *v1.Batch,
	from *hostSource,
	key lifetime,
	state string,
	reason CapabilityReason,
) ([]byte, error) {
	if section == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED {
		return encodeOverview(in.processSelectionRequest, batch, from, key, state, reason)
	}
	return encodeInventory(in, section, batch, from, key, state, reason)
}

func encodeOverview(
	in processSelectionRequest, batch *v1.Batch, from *hostSource, key lifetime, state string, reason CapabilityReason,
) ([]byte, error) {
	entry := capability(CapabilityProcessOverview, CapabilityUnavailable, reason)
	out := processSelectionReply{
		processSelectionRequest: in,
		State:                   state,
		Capability:              &entry,
	}
	linux := from.collector == linuxProcessSource
	if linux {
		group := capability(CapabilityProcessGroupCounters, CapabilityUnavailable, reason)
		out.GroupCapability = &group
	}
	if sample := projectProcessSelection(batch, from, key); sample != nil {
		out.admitSample(sample, linux)
	}
	return json.Marshal(out)
}

// admitSample takes the projected sample into the reply, together with the
// evidence its fields give. A sample without any usable section is not published.
func (out *processSelectionReply) admitSample(sample *processSelectionSample, linux bool) {
	fields := [...]string{
		sample.ExecutableState,
		sample.CPUState,
		sample.VirtualState,
		sample.RusageState,
		sample.SmapsState,
	}
	entry := out.Capability
	*entry = selectedFieldEvidence(CapabilityProcessOverview, fields[:])
	if linux {
		group := cgroupEvidence(sample.Cgroup)
		*out.GroupCapability = group
		if group.Availability == CapabilityUnavailable {
			sample.Cgroup = nil
		}
	}
	if entry.Availability != CapabilityUnavailable || sample.Cgroup != nil {
		out.State, out.Sample = stateAvailable, sample
	} else {
		out.State = selectionEvidenceState(entry.Reason)
	}
}

// cgroupEvidence is the Linux group-counter evidence for a sample's control group, if it has one.
func cgroupEvidence(c *processSelectionGroup) OperationCapability {
	if c == nil {
		return capability(CapabilityProcessGroupCounters, CapabilityUnavailable, CapabilityUnsupported)
	}
	return selectedFieldEvidence(CapabilityProcessGroupCounters, []string{
		c.MemoryCurrentState, c.MemoryMaxState, c.CPUState, c.CPUPeriodsState,
		c.MemoryLimitEventsState, c.TasksCurrentState, c.TasksMaxState,
	})
}

func encodeInventory(
	in processInventoryRequest,
	section v1.ProcessInventorySection,
	batch *v1.Batch,
	from *hostSource,
	key lifetime,
	state string,
	reason CapabilityReason,
) ([]byte, error) {
	out := processInventoryReply{processInventoryRequest: in, State: state}
	if sample := projectProcessInventory(batch, from, key, section); sample != nil {
		out.State, out.Sample = stateAvailable, sample
	}
	id := selectedOperation(section)
	entry := capability(id, CapabilityUnavailable, reason)
	if out.Sample != nil {
		entry = capabilityOutcome(id, out.Sample.Partial || out.Sample.Truncated || out.Sample.Skipped != 0, nil)
	}
	out.Capability = &entry
	return json.Marshal(out)
}

func selectionEvidenceState(reason CapabilityReason) string {
	if reason == CapabilityPermissionDenied || reason == CapabilityPolicyDenied {
		return stateDenied
	}
	if reason == CapabilityUnsupported || reason == CapabilityAPIMissing {
		return stateUnsupported
	}
	return stateUnavailable
}

// A successful call may still read only some of the fields. A field's presence
// is evidence only after its projected values pass the transport bounds.
func selectedFieldEvidence(id CapabilityID, fields []string) OperationCapability {
	total, available, denied, unsupported := 0, 0, 0, 0
	for _, field := range fields {
		if field == "" {
			continue
		}
		total++
		switch field {
		case stateAvailable:
			available++
		case stateDenied:
			denied++
		case stateUnsupported:
			unsupported++
		}
	}
	if available != 0 {
		return capabilityOutcome(id, available != total, nil)
	}
	reason := CapabilityFailed
	if denied != 0 {
		reason = CapabilityPermissionDenied
	} else if total != 0 && unsupported == total {
		reason = CapabilityUnsupported
	}
	return capability(id, CapabilityUnavailable, reason)
}

func validSelectionID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for i := range len(value) {
		if b := value[i]; b < '!' || b > '~' {
			return false
		}
	}
	return true
}
