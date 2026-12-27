package observation

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Operating systems whose native evidence the host and process samples interpret.
const (
	osDarwin = "darwin"
	osLinux  = "linux"
)

// Positions of the host capabilities in hostCapabilities, in declaration order.
const (
	hostSlotCPU = iota
	hostSlotTopology
	hostSlotCPUPressure
	hostSlotMemory
	hostSlotMemoryPressure
	hostSlotSwapCapacity
	hostSlotSwapActivity
	hostSlotCount
)

const (
	percentMax = 100
	// PSI totals are microseconds; one percent of a second is 10,000 of them.
	stallMicrosecondsPerPercentSecond = 10_000
)

const maxHostCores = 256

type hostMetrics struct {
	hostSample

	Cores                  []coreSample       `json:"cores"`
	SwapTotalBytes         *uint64            `json:"swapTotalBytes"`
	SwapFreeBytes          *uint64            `json:"swapFreeBytes"`
	SwapInBytesPerSecond   *float64           `json:"swapInBytesPerSecond"`
	SwapOutBytesPerSecond  *float64           `json:"swapOutBytesPerSecond"`
	MemorySomeStallPercent *float64           `json:"memorySomeStallPercent"`
	MemoryFullStallPercent *float64           `json:"memoryFullStallPercent"`
	MemoryPressureLevel    *string            `json:"memoryPressureLevel"`
	CPUPressure            *pressure          `json:"cpuPressure,omitempty"`
	PhysicalCores          *uint32            `json:"physicalCores,omitempty"`
	PerformanceLevels      []performanceLevel `json:"performanceLevels,omitempty"`
}

type coreSample struct {
	Index      uint32   `json:"index"`
	CPUPercent *float64 `json:"cpuPercent"`
	PackageID  *int32   `json:"packageId,omitempty"`
	DieID      *int32   `json:"dieId,omitempty"`
	ClusterID  *int32   `json:"clusterId,omitempty"`
	CoreID     *int32   `json:"coreId,omitempty"`
}

type performanceLevel struct {
	Name          string  `json:"name"`
	LogicalCPUs   *uint32 `json:"logicalCPUs,omitempty"`
	PhysicalCores *uint32 `json:"physicalCores,omitempty"`
}

// The host sampler has no process or generic probe operations.
type hostMetricsClient interface {
	HostMetrics(context.Context) (*v1.Batch, error)
	InstanceID() string
}

type hostSource struct {
	target

	instance, generation string
	collector            string
}

func sampleSource(b *v1.Batch) hostSource {
	m := b.GetMetadata()
	return hostSource{
		target:     source(m),
		instance:   b.GetInstanceId(),
		generation: b.GetSourceGeneration(),
		collector:  m.GetSource(),
	}
}

func (s *hostSource) valid(instance string, b *v1.Batch) bool {
	state := b.GetSyncState()
	return validSelectionID(instance) && s.instance == instance && s.generation != "" &&
		s.host != "" && s.boot != "" && s.namespace != "" && b.GetMetadata().GetObservedUnixNano() > 0 &&
		b.GetLost() == 0 && (state == v1.SyncState_SYNCHRONIZED || state == v1.SyncState_PARTIAL)
}

func observedHost(instance string, b *v1.Batch) (hostSource, *v1.Host) {
	from := sampleSource(b)
	if !from.valid(instance, b) || b.GetNextCursor() != "" || len(b.GetRecords()) != 1 {
		return from, nil
	}
	record := b.GetRecords()[0]
	if record.GetId() != "host" {
		return from, nil
	}
	h := record.GetHost()
	switch h.GetOs() {
	case osDarwin, osLinux:
		return from, h
	default:
		return from, nil
	}
}

// hostCapabilityIDs lists the host capabilities in slot order.
func hostCapabilityIDs() [hostSlotCount]CapabilityID {
	return [hostSlotCount]CapabilityID{
		CapabilityHostCPU, CapabilityHostCPUTopology, CapabilityHostCPUPressure,
		CapabilityHostMemory, CapabilityHostMemoryPressure, CapabilityHostSwapCapacity, CapabilityHostSwapActivity,
	}
}

// hostCapabilityEvidence collects one outcome per host capability, in slot order.
type hostCapabilityEvidence [hostSlotCount]OperationCapability

// observed records evidence for slot i from what the native input carried.
func (e *hostCapabilityEvidence) observed(i int, anyPresent, complete bool, absent CapabilityReason) {
	if !anyPresent {
		e[i] = capability(hostCapabilityIDs()[i], CapabilityUnavailable, absent)
		return
	}
	e[i] = capabilityOutcome(hostCapabilityIDs()[i], !complete, nil)
	e[i].Coverage = CapabilityCoverageHost
}

// Availability describes the native input, not whether two samples can form a rate.
func hostCapabilities(batch *v1.Batch, err error) [7]OperationCapability {
	var evidence hostCapabilityEvidence
	m := batch.GetMetadata()
	_, h := observedHost(batch.GetInstanceId(), batch)
	if err != nil || h == nil {
		if err == nil {
			err = errCut
		}
		for i, id := range hostCapabilityIDs() {
			evidence[i] = capabilityOutcome(id, false, err)
		}
		return evidence
	}
	gauges := hostGauges(m, h)
	hasLoad := gauges.Load1 != nil && gauges.Load5 != nil && gauges.Load15 != nil
	lanes, aggregates := countHostCPUs(h)
	point := hostCPUPoint(batch, h)
	evidence.observed(
		hostSlotCPU,
		aggregates != 0 || lanes != 0 || gauges.LogicalCPUs != nil || gauges.Load1 != nil || gauges.Load5 != nil ||
			gauges.Load15 != nil,
		aggregates == 1 && lanes == h.GetLogicalCpus() && lanes > 0 && lanes <= maxHostCores &&
			m.GetEnumerationComplete() && point.mono != 0 && point.skew >= 0 && hasLoad,
		CapabilityFailed,
	)
	topology := hostTopology(h)
	evidence.observed(hostSlotTopology, topology != nil, topology != nil, CapabilityFailed)
	linux := h.GetOs() == osLinux
	cpuPressure := linux && projectPressureLine(h.GetCpuPressure().GetSome()) != nil
	cpuPressureAbsent := CapabilityFailed
	if !linux {
		cpuPressureAbsent = CapabilityUnsupported
	}
	evidence.observed(hostSlotCPUPressure, cpuPressure, cpuPressure, cpuPressureAbsent)
	physical := gauges.MemoryTotalBytes != nil
	evidence.observed(hostSlotMemory, physical, physical, CapabilityFailed)
	evidence.observeMemoryPressure(h)
	swap, _ := swapCapacity(m, h)
	evidence.observed(hostSlotSwapCapacity, swap != nil, swap != nil, CapabilityFailed)
	evidence.observed(
		hostSlotSwapActivity,
		h.SwapInBytes != nil || h.SwapOutBytes != nil,
		h.SwapInBytes != nil && h.SwapOutBytes != nil,
		CapabilityFailed,
	)
	return evidence
}

// countHostCPUs counts the per-lane and aggregate CPU entries of a host record.
func countHostCPUs(h *v1.Host) (uint32, int) {
	var lanes uint32
	var aggregates int
	for _, cpu := range h.GetCpus() {
		if cpu == nil {
			continue
		}
		if cpu.GetIndex() == math.MaxUint32 {
			aggregates++
		} else {
			lanes++
		}
	}
	return lanes, aggregates
}

// observeMemoryPressure reads Linux pressure-stall totals, or the Darwin pressure level.
func (e *hostCapabilityEvidence) observeMemoryPressure(h *v1.Host) {
	if h.GetOs() == osLinux {
		e.observed(hostSlotMemoryPressure, h.MemorySomeStallUs != nil || h.MemoryFullStallUs != nil,
			h.MemorySomeStallUs != nil && h.MemoryFullStallUs != nil, CapabilityFailed)
		return
	}
	hasLevel := pressureLevel(h.GetMemoryPressureLevel()) != nil
	e.observed(hostSlotMemoryPressure, hasLevel, hasLevel, CapabilityFailed)
}

func hostTopology(h *v1.Host) *v1.CPUTopology {
	t := h.GetCpuTopology()
	if t == nil || t.GetLogicalCpus() != h.GetLogicalCpus() || h.GetLogicalCpus() == 0 {
		return nil
	}
	if t.PhysicalCores != nil || len(t.GetLanes()) != 0 || len(t.GetPerformanceLevels()) != 0 {
		return t
	}
	return nil
}

type corePoint struct {
	index    uint32
	counters cpuCounters
}

type memoryCounters struct {
	someStall, fullStall *uint64
	swapIn, swapOut      *uint64
}

type hostSampler struct {
	owner        *Sampler
	client       hostMetricsClient
	source       hostSource
	sequence     int64
	baseline     cpuPoint
	memory       memoryCounters
	hasAggregate bool
	lanes        []corePoint
	scratch      []corePoint
}

// A recheck can observe a gap between credits. Drop invalid inputs without
// advancing the remaining baselines outside the sample cadence.
func (s *hostSampler) invalidateRecheck(batch *v1.Batch) {
	if batch == nil {
		s.baseline, s.memory, s.hasAggregate = cpuPoint{}, memoryCounters{}, false
		s.lanes = s.lanes[:0]
		return
	}
	host := batch.GetRecords()[0].GetHost()
	point := hostCPUPoint(batch, host)
	if point.mono == 0 || point.mono <= s.baseline.mono || point.skew < 0 {
		s.invalidateRecheck(nil)
		return
	}
	keep := func(before, recheck *uint64) *uint64 {
		if before != nil && recheck != nil && *recheck >= *before {
			return before
		}
		return nil
	}
	s.memory.someStall = keep(s.memory.someStall, optional(host.MemorySomeStallUs != nil, host.GetMemorySomeStallUs()))
	s.memory.fullStall = keep(s.memory.fullStall, optional(host.MemoryFullStallUs != nil, host.GetMemoryFullStallUs()))
	s.memory.swapIn = keep(s.memory.swapIn, optional(host.SwapInBytes != nil, host.GetSwapInBytes()))
	s.memory.swapOut = keep(s.memory.swapOut, optional(host.SwapOutBytes != nil, host.GetSwapOutBytes()))
	cpus := host.GetCpus()
	slices.SortFunc(cpus, func(a, b *v1.CPU) int { return cmp.Compare(a.GetIndex(), b.GetIndex()) })
	noReset := func(prior cpuCounters, cpu *v1.CPU) bool {
		for i, value := range hostCounters(host.GetOs(), cpu) {
			if value < prior[i] {
				return false
			}
		}
		return true
	}
	s.hasAggregate = s.hasAggregate && point.cores == s.baseline.cores && len(cpus) > 0 &&
		cpus[len(cpus)-1].GetIndex() == math.MaxUint32 && noReset(s.baseline.counters, cpus[len(cpus)-1])
	retained := s.lanes[:0]
	for _, lane := range s.lanes {
		for len(cpus) > 0 && cpus[0].GetIndex() < lane.index {
			cpus = cpus[1:]
		}
		if len(cpus) > 0 && cpus[0] != nil && cpus[0].GetIndex() == lane.index && noReset(lane.counters, cpus[0]) {
			retained = append(retained, lane)
		}
	}
	s.lanes = retained
}

func (s *hostSampler) sample(ctx context.Context, cadence int32) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	batch, err := s.client.HostMetrics(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var f frame[hostMetrics]
	if err != nil {
		if s.owner == nil || !recoverableObservationError(err) || s.sequence == maxSafeInt {
			return nil, err
		}
		s.sequence++
		s.invalidateRecheck(nil)
		now := time.Now().UnixMilli()
		f = frame[hostMetrics]{
			Epoch:       s.client.InstanceID(),
			Sequence:    s.sequence,
			SampledAtMs: now,
			IntervalMs:  cadence,
			Partial:     true,
			Host:        hostMetrics{hostSample: hostSample{SampledAtMs: now}, Cores: []coreSample{}},
			Rows:        []row{},
		}
	} else {
		var projectErr error
		f, projectErr = s.project(s.client.InstanceID(), batch, cadence)
		if projectErr != nil {
			return nil, projectErr
		}
	}
	if s.owner != nil {
		f.Capabilities = s.owner.capabilitySnapshot(ctx, Host)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		host := hostCapabilities(batch, err)
		for i := range host {
			s.owner.updateCapability(f.Capabilities, &host[i])
		}
	}
	return json.Marshal(f)
}

func (s *hostSampler) project(instance string, batch *v1.Batch, cadence int32) (frame[hostMetrics], error) {
	m := batch.GetMetadata()
	route, h := observedHost(instance, batch)
	if h == nil || s.sequence == maxSafeInt || s.source != (hostSource{}) && route != s.source {
		return frame[hostMetrics]{}, errCut
	}

	cpus, aggregate, err := splitHostCPUs(h)
	if err != nil {
		return frame[hostMetrics]{}, err
	}
	point := hostCPUPoint(batch, h)
	if aggregate != nil {
		point.counters = hostCounters(h.GetOs(), aggregate)
	}

	n := min(len(cpus), maxHostCores)
	out := hostMetrics{hostSample: hostGauges(m, h), Cores: make([]coreSample, n)}
	if h.GetOs() == osLinux {
		if some := projectPressureLine(h.GetCpuPressure().GetSome()); some != nil {
			out.CPUPressure = &pressure{Some: some}
		}
	}
	topologyLanes := out.projectTopology(h)
	if aggregate != nil && s.hasAggregate {
		out.CPUPercent = cpuRate(&s.baseline, &point)
	}
	out.SwapTotalBytes, out.SwapFreeBytes = swapCapacity(m, h)
	continuous := continuousCPUClock(&s.baseline, &point)
	scan := coreScan{h: h, cpus: cpus, n: n, topology: topologyLanes, previous: s.lanes, continuous: continuous,
		current: slices.Grow(s.scratch[:0], n)}
	if scanErr := scan.run(out.Cores); scanErr != nil {
		return frame[hostMetrics]{}, scanErr
	}

	memory := memoryCounters{
		optional(h.MemorySomeStallUs != nil, h.GetMemorySomeStallUs()),
		optional(h.MemoryFullStallUs != nil, h.GetMemoryFullStallUs()),
		optional(h.SwapInBytes != nil, h.GetSwapInBytes()),
		optional(h.SwapOutBytes != nil, h.GetSwapOutBytes()),
	}
	if h.GetOs() == osDarwin {
		out.MemoryPressureLevel = pressureLevel(h.GetMemoryPressureLevel())
	}
	if delta := point.mono - s.baseline.mono; continuous && delta <= math.MaxInt64 {
		s.projectMemoryRates(&out, h.GetOs(), time.Duration(delta), cadence, &memory)
	}
	s.memory = memory
	s.baseline, s.hasAggregate = point, aggregate != nil
	s.lanes, s.scratch = scan.current, s.lanes
	s.source = route
	s.sequence++
	truncated := len(cpus) > n
	partial := truncated || !m.GetEnumerationComplete() || len(cpus) != int(h.GetLogicalCpus()) ||
		out.LogicalCPUs == nil || out.Load1 == nil || out.Load5 == nil || out.Load15 == nil ||
		out.MemoryTotalBytes == nil ||
		aggregate == nil || point.mono == 0 || point.skew < 0
	return frame[hostMetrics]{Epoch: route.instance, Sequence: s.sequence, SampledAtMs: out.SampledAtMs,
		IntervalMs: cadence, Partial: partial, Truncated: truncated, Host: out, Rows: []row{}}, nil
}

// splitHostCPUs sorts the unary response in place, so the lowest admitted
// indices are stable even across reordered, sparse cuts. It separates the
// aggregate entry, and rejects a cut with two of them.
func splitHostCPUs(h *v1.Host) ([]*v1.CPU, *v1.CPU, error) {
	cpus := h.GetCpus()
	slices.SortFunc(cpus, func(a, b *v1.CPU) int { return cmp.Compare(a.GetIndex(), b.GetIndex()) })
	if len(cpus) == 0 || cpus[len(cpus)-1].GetIndex() != math.MaxUint32 {
		return cpus, nil, nil
	}
	aggregate := cpus[len(cpus)-1]
	cpus = cpus[:len(cpus)-1]
	if len(cpus) != 0 && cpus[len(cpus)-1].GetIndex() == math.MaxUint32 {
		return nil, nil, errCut
	}
	return cpus, aggregate, nil
}

// projectTopology publishes the host's verified topology and returns its per-lane facts.
func (out *hostMetrics) projectTopology(h *v1.Host) []*v1.CPUTopologyLane {
	t := hostTopology(h)
	if t == nil {
		return nil
	}
	out.PhysicalCores = t.PhysicalCores
	for _, level := range t.GetPerformanceLevels() {
		out.PerformanceLevels = append(
			out.PerformanceLevels,
			performanceLevel{
				level.GetName(),
				optional(level.LogicalCpus != nil, level.GetLogicalCpus()),
				optional(level.PhysicalCores != nil, level.GetPhysicalCores()),
			},
		)
	}
	return t.GetLanes()
}

// coreScan walks the admitted logical CPUs in step with the topology lanes and the previous cut's lanes.
type coreScan struct {
	h          *v1.Host
	cpus       []*v1.CPU // Every sorted lane, including any beyond the admitted n.
	n          int
	topology   []*v1.CPUTopologyLane
	previous   []corePoint
	continuous bool
	current    []corePoint
	rates      []float64
}

func (c *coreScan) run(cores []coreSample) error {
	for i, cpu := range c.cpus[:c.n] {
		index := cpu.GetIndex()
		if cpu == nil || (i+1 < len(c.cpus) && index == c.cpus[i+1].GetIndex()) {
			return errCut
		}
		counters := hostCounters(c.h.GetOs(), cpu)
		c.current = append(c.current, corePoint{index, counters})
		cores[i].Index = index
		c.attachTopology(&cores[i], index)
		if c.continuous {
			c.rate(&cores[i], i, counters)
		}
	}
	return nil
}

func (c *coreScan) attachTopology(core *coreSample, index uint32) {
	for len(c.topology) != 0 && c.topology[0].GetIndex() < index {
		c.topology = c.topology[1:]
	}
	if len(c.topology) != 0 && c.topology[0].GetIndex() == index && c.topology[0] != nil {
		lane := c.topology[0]
		core.PackageID, core.DieID = lane.PackageId, lane.DieId
		core.ClusterID, core.CoreID = lane.ClusterId, lane.CoreId
		c.topology = c.topology[1:]
	}
}

// rate gives core a CPU rate when the previous cut measured the same lane without a reset.
func (c *coreScan) rate(core *coreSample, i int, counters cpuCounters) {
	index := core.Index
	for len(c.previous) != 0 && c.previous[0].index < index {
		c.previous = c.previous[1:]
	}
	if len(c.previous) == 0 || c.previous[0].index != index {
		return
	}
	if rate, ok := cpuPercent(c.previous[0].counters, counters); ok {
		if c.rates == nil {
			c.rates = make([]float64, c.n)
		}
		c.rates[i] = rate
		core.CPUPercent = &c.rates[i]
	}
}

// projectMemoryRates publishes swap and stall rates across a continuous interval.
func (s *hostSampler) projectMemoryRates(
	out *hostMetrics, os string, elapsed time.Duration, cadence int32, memory *memoryCounters,
) {
	// Match the history gap; never average counters across a missing cut.
	if elapsed > time.Duration(cadence)*time.Millisecond*7/4 {
		return
	}
	perSecond := 1 / elapsed.Seconds()
	out.SwapInBytesPerSecond = hostCounterRate(s.memory.swapIn, memory.swapIn, perSecond)
	out.SwapOutBytesPerSecond = hostCounterRate(s.memory.swapOut, memory.swapOut, perSecond)
	if os == osLinux {
		out.MemorySomeStallPercent = stallPercent(s.memory.someStall, memory.someStall, perSecond)
		out.MemoryFullStallPercent = stallPercent(s.memory.fullStall, memory.fullStall, perSecond)
	}
}

func pressureLevel(level v1.MemoryPressureLevel) *string {
	switch level {
	case v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_NORMAL:
		return new("normal")
	case v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_WARNING:
		return new("warning")
	case v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_CRITICAL:
		return new("critical")
	case v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_UNSPECIFIED:
	}
	return nil
}

func hostCounterRate(previous, current *uint64, scale float64) *float64 {
	if previous == nil || current == nil || *current < *previous {
		return nil
	}
	return new(float64(*current-*previous) * scale)
}

func stallPercent(previous, current *uint64, perSecond float64) *float64 {
	rate := hostCounterRate(previous, current, perSecond/stallMicrosecondsPerPercentSecond)
	if rate != nil {
		// PSI totals and the host clock are read separately. Bound small timing
		// differences near saturation to the physical 100% limit.
		*rate = min(percentMax, *rate)
	}
	return rate
}

// swapCapacity returns the total and free swap bytes, or nil for both when the host cannot prove them.
func swapCapacity(m *v1.Metadata, h *v1.Host) (*uint64, *uint64) {
	// Host has no typed swap presence bit. The native collector's failure
	// marker distinguishes an unavailable read from measured zero.
	limits := m.GetLimitations()
	if h.GetSwapTotalBytes() > maxSafeInt || h.GetSwapFreeBytes() > h.GetSwapTotalBytes() ||
		slices.Contains(limits, "swap counters unavailable") ||
		(h.GetSwapTotalBytes() == 0 && slices.Contains(limits, "additional native collection limitations omitted")) {
		return nil, nil
	}
	return &h.SwapTotalBytes, &h.SwapFreeBytes
}
