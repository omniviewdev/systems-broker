package observation

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const maxHostCores = 256

type hostMetrics struct {
	hostSample
	Cores          []coreSample `json:"cores"`
	SwapTotalBytes *uint64      `json:"swapTotalBytes"`
	SwapFreeBytes  *uint64      `json:"swapFreeBytes"`
}

type coreSample struct {
	Index      uint32   `json:"index"`
	CPUPercent *float64 `json:"cpuPercent"`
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
	return hostSource{target: source(m), instance: b.GetInstanceId(), generation: b.GetSourceGeneration(), collector: m.GetSource()}
}

func (s hostSource) valid(instance string, b *v1.Batch) bool {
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
	case "darwin", "linux":
		return from, h
	default:
		return from, nil
	}
}

type corePoint struct {
	index    uint32
	counters cpuCounters
}

type hostSampler struct {
	client       hostMetricsClient
	source       hostSource
	sequence     int64
	baseline     cpuPoint
	hasAggregate bool
	lanes        []corePoint
	scratch      []corePoint
}

func (s *hostSampler) sample(ctx context.Context, cadence int32) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	batch, err := s.client.HostMetrics(ctx)
	if err != nil {
		return nil, err
	}
	f, err := s.project(s.client.InstanceID(), batch, cadence)
	if err != nil {
		return nil, err
	}
	return json.Marshal(f)
}

func (s *hostSampler) project(instance string, batch *v1.Batch, cadence int32) (frame[hostMetrics], error) {
	m := batch.GetMetadata()
	route, h := observedHost(instance, batch)
	if h == nil || s.sequence == maxSafeInt || s.sequence != 0 && route != s.source {
		return frame[hostMetrics]{}, errCut
	}

	// This unary response is owned by this sampler. Sort it in place so the
	// lowest admitted indices are stable even across reordered, sparse cuts.
	cpus := h.GetCpus()
	slices.SortFunc(cpus, func(a, b *v1.CPU) int { return cmp.Compare(a.GetIndex(), b.GetIndex()) })
	point := hostCPUPoint(batch, h)
	var aggregate *v1.CPU
	if len(cpus) != 0 && cpus[len(cpus)-1].GetIndex() == math.MaxUint32 {
		aggregate = cpus[len(cpus)-1]
		cpus = cpus[:len(cpus)-1]
		if len(cpus) != 0 && cpus[len(cpus)-1].GetIndex() == math.MaxUint32 {
			return frame[hostMetrics]{}, errCut
		}
		point.counters = hostCounters(h.GetOs(), aggregate)
	}

	n := min(len(cpus), maxHostCores)
	out := hostMetrics{hostSample: hostGauges(m, h), Cores: make([]coreSample, n)}
	if aggregate != nil && s.hasAggregate {
		out.CPUPercent = cpuRate(s.baseline, point)
	}
	out.SwapTotalBytes, out.SwapFreeBytes = swapCapacity(m, h)
	current := slices.Grow(s.scratch[:0], n)
	continuous := continuousCPUClock(s.baseline, point)
	var rates []float64
	previous := s.lanes
	for i, cpu := range cpus[:n] {
		index := cpu.GetIndex()
		if cpu == nil || (i+1 < len(cpus) && index == cpus[i+1].GetIndex()) {
			return frame[hostMetrics]{}, errCut
		}
		counters := hostCounters(h.GetOs(), cpu)
		current = append(current, corePoint{index, counters})
		out.Cores[i].Index = index
		if !continuous {
			continue
		}
		for len(previous) != 0 && previous[0].index < index {
			previous = previous[1:]
		}
		if len(previous) != 0 && previous[0].index == index {
			if rate, ok := cpuPercent(previous[0].counters, counters); ok {
				if rates == nil {
					rates = make([]float64, n)
				}
				rates[i] = rate
				out.Cores[i].CPUPercent = &rates[i]
			}
		}
	}

	s.baseline, s.hasAggregate = point, aggregate != nil
	s.lanes, s.scratch = current, s.lanes
	s.source = route
	s.sequence++
	truncated := len(cpus) > n
	partial := truncated || !m.GetEnumerationComplete() || uint32(len(cpus)) != h.GetLogicalCpus() ||
		out.LogicalCPUs == nil || out.Load1 == nil || out.Load5 == nil || out.Load15 == nil ||
		out.MemoryTotalBytes == nil || out.SwapTotalBytes == nil ||
		aggregate == nil || point.mono == 0 || point.skew < 0
	return frame[hostMetrics]{Epoch: route.instance, Sequence: s.sequence, SampledAtMs: out.SampledAtMs,
		IntervalMs: cadence, Partial: partial, Truncated: truncated, Host: out, Rows: []row{}}, nil
}

func swapCapacity(m *v1.Metadata, h *v1.Host) (total, free *uint64) {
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
