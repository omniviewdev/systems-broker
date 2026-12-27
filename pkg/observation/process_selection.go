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
	if out.ExecutableState == stateAvailable {
		exe := d.GetExecutable()
		if len(exe) <= maxExecutableBytes && utf8.ValidString(exe) && path.IsAbs(exe) &&
			text(exe, maxExecutableBytes) == exe {
			out.Executable = d.Executable
		} else {
			out.ExecutableState = stateUnavailable
		}
	}
	linux := from.collector == linuxProcessSource
	if linux && d.SmapsStatus != nil {
		out.SmapsState = selectionFieldState(d.GetSmapsStatus())
		if out.SmapsState == stateAvailable {
			out.PSSBytes, out.PrivateResidentBytes = safeCounter(d.PssBytes), safeCounter(d.PrivateResidentBytes)
			if out.PSSBytes == nil || out.PrivateResidentBytes == nil {
				out.SmapsState = stateUnavailable
				out.PSSBytes, out.PrivateResidentBytes = nil, nil
			}
		}
	}
	if linux && d.GetCgroup() != nil {
		out.Cgroup = projectProcessCgroup(d.GetCgroup())
		start, end := b.GetCollectionStartMonotonicNs(), b.GetCollectionEndMonotonicNs()
		if start != 0 && end >= start && validSelectionID(from.instance) {
			out.Cgroup.SampledMonotonicMS = start/uint64(time.Millisecond) + 1
			out.Cgroup.ClockInstance = from.instance
		}
	}
	if out.CPUState == stateAvailable {
		out.CPUUserNS, out.CPUSystemNS = safeCounter(d.CpuUserNs), safeCounter(d.CpuSystemNs)
	}
	if out.VirtualState == stateAvailable {
		out.VirtualBytes, out.PageFaults = safeCounter(d.VirtualBytes), safeCounter(d.PageFaults)
		if linux {
			out.RSSBytes = safeCounter(d.RssBytes)
		}
	}
	if out.RusageState == stateAvailable {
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
	return out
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
	if out.MemoryCurrentState == stateAvailable {
		out.MemoryCurrentBytes = safeCounter(group.MemoryCurrentBytes)
		if out.MemoryCurrentBytes == nil {
			out.MemoryCurrentState = stateUnavailable
		}
	}
	if out.MemoryMaxState == stateAvailable {
		out.MemoryMaxBytes, out.MemoryUnlimited = safeCounter(group.MemoryMaxBytes), group.GetMemoryUnlimited()
		if out.MemoryMaxBytes == nil && !out.MemoryUnlimited {
			out.MemoryMaxState = stateUnavailable
		}
	}
	if out.CPUState == stateAvailable {
		out.CPUQuotaUS, out.CPUPeriodUS = safeCounter(group.CpuQuotaUs), safeCounter(group.CpuPeriodUs)
		out.CPUUnlimited = group.GetCpuUnlimited()
		if out.CPUPeriodUS == nil || (out.CPUQuotaUS == nil && !out.CPUUnlimited) {
			out.CPUState = stateUnavailable
			out.CPUQuotaUS, out.CPUPeriodUS, out.CPUUnlimited = nil, nil, false
		}
	}
	if out.CPUPeriodsState == stateAvailable {
		periods, throttled := safeCounter(group.CpuPeriods), safeCounter(group.CpuThrottledPeriods)
		if periods == nil || throttled == nil || group.GetCpuGroupIdentity() == "" {
			out.CPUPeriodsState = stateUnavailable
		} else {
			out.CPUPeriods, out.CPUThrottledPeriods, out.CPUIdentity = periods, throttled, group.GetCpuGroupIdentity()
		}
	}
	if out.MemoryLimitEventsState == stateAvailable {
		events := safeCounter(group.MemoryLimitEvents)
		if events == nil || group.GetMemoryGroupIdentity() == "" {
			out.MemoryLimitEventsState = stateUnavailable
		} else {
			out.MemoryLimitEvents, out.MemoryIdentity = events, group.GetMemoryGroupIdentity()
		}
	}
	if out.TasksCurrentState == stateAvailable {
		out.TasksCurrent = safeCounter(group.TasksCurrent)
		if out.TasksCurrent == nil {
			out.TasksCurrentState = stateUnavailable
		}
	}
	if out.TasksMaxState == stateAvailable {
		out.TasksMax, out.TasksUnlimited = safeCounter(group.TasksMax), group.GetTasksUnlimited()
		if (out.TasksMax != nil) == out.TasksUnlimited {
			out.TasksMax, out.TasksUnlimited, out.TasksMaxState = nil, false, stateUnavailable
		}
	}
	return out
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

func (s *processSelection) reply(ctx context.Context, request []byte, inventory bool) ([]byte, error) {
	if len(request) == 0 || len(request) > maxSelectionRequest {
		return nil, ErrInvalidRequest
	}
	var in processInventoryRequest
	limit := maxSelectionReply
	var section v1.ProcessInventorySection
	if inventory {
		if jsonv2.Unmarshal(request, &in, jsonv2.RejectUnknownMembers(true)) != nil {
			return nil, ErrInvalidRequest
		}
		section = inventorySection(in.Section)
		if section == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED {
			return nil, ErrInvalidRequest
		}
		limit = maxInventoryReply
	} else if jsonv2.Unmarshal(request, &in.processSelectionRequest, jsonv2.RejectUnknownMembers(true)) != nil {
		return nil, ErrInvalidRequest
	}
	if !validSelectionID(in.Epoch) || !validSelectionID(in.RowID) {
		return nil, ErrInvalidRequest
	}
	conditional := in.CapabilityEpoch != "" || in.CapabilityRevision != 0
	if conditional &&
		(!validSelectionID(in.CapabilityEpoch) || in.CapabilityRevision == 0 || s.owner == nil || s.owner.broker == nil) {
		return nil, ErrInvalidRequest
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
	if conditional && !inventory {
		groupRevision = s.owner.operationRevision(CapabilityProcessGroupCounters)
	}
	currentCapability := func() bool {
		if !conditional {
			return !s.needsStamp.Load()
		}
		return s.owner.broker.ObservationEpoch() == in.CapabilityEpoch &&
			s.owner.operationRevision(id) == in.CapabilityRevision &&
			(inventory || s.owner.operationRevision(CapabilityProcessGroupCounters) == groupRevision)
	}
	if !currentCapability() {
		return encodeSelection(in, section, nil, &hostSource{}, lifetime{}, stateUnavailable, CapabilityStaleSelection)
	}
	batch, from, key, state, reason, err := s.observe(ctx, in.processSelectionRequest, section)
	if err != nil {
		return nil, err
	}
	data, err := encodeSelection(in, section, batch, &from, key, state, reason)
	if err == nil &&
		(!currentCapability() || key != (lifetime{}) && !s.current(in.processSelectionRequest, &from, key)) {
		// The capability or table can advance during collection or encoding.
		data, err = encodeSelection(
			in,
			section,
			nil,
			&hostSource{},
			lifetime{},
			stateUnavailable,
			CapabilityStaleSelection,
		)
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
		entry := capability(CapabilityProcessOverview, CapabilityUnavailable, reason)
		out := processSelectionReply{
			processSelectionRequest: in.processSelectionRequest,
			State:                   state,
			Capability:              &entry,
		}
		linux := from.collector == linuxProcessSource
		if linux {
			group := capability(CapabilityProcessGroupCounters, CapabilityUnavailable, reason)
			out.GroupCapability = &group
		}
		if sample := projectProcessSelection(batch, from, key); sample != nil {
			fields := [...]string{
				sample.ExecutableState,
				sample.CPUState,
				sample.VirtualState,
				sample.RusageState,
				sample.SmapsState,
			}
			entry = selectedFieldEvidence(CapabilityProcessOverview, fields[:])
			if linux {
				group := capability(CapabilityProcessGroupCounters, CapabilityUnavailable, CapabilityUnsupported)
				if c := sample.Cgroup; c != nil {
					group = selectedFieldEvidence(CapabilityProcessGroupCounters, []string{
						c.MemoryCurrentState, c.MemoryMaxState, c.CPUState, c.CPUPeriodsState,
						c.MemoryLimitEventsState, c.TasksCurrentState, c.TasksMaxState,
					})
				}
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
		return json.Marshal(out)
	}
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
