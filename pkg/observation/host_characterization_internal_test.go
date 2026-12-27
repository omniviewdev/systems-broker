package observation

import (
	"fmt"
	"math"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type hostStep struct {
	name     string
	cadence  int32
	instance string
	batch    *v1.Batch
}

type hostLaneState struct {
	Index    uint32
	Counters [8]uint64
}

type hostSamplerState struct {
	Sequence     int64
	Source       string
	Mono         uint64
	Skew         int64
	Cores        uint32
	OS           string
	Counters     [8]uint64
	Memory       [4]string
	HasAggregate bool
	Lanes        []hostLaneState
}

type hostStepResult struct {
	Step         string
	Err          string
	Frame        frame[hostMetrics]
	Capabilities [7]OperationCapability
	State        hostSamplerState
}

func snapshotHostState(s *hostSampler) hostSamplerState {
	out := hostSamplerState{Sequence: s.sequence, Source: fmt.Sprintf("%+v", s.source), Mono: s.baseline.mono,
		Skew: s.baseline.skew, Cores: s.baseline.cores, OS: s.baseline.os, Counters: s.baseline.counters,
		Memory: [4]string{uintText(s.memory.someStall), uintText(s.memory.fullStall), uintText(s.memory.swapIn),
			uintText(s.memory.swapOut)},
		HasAggregate: s.hasAggregate}
	for _, lane := range s.lanes {
		out.Lanes = append(out.Lanes, hostLaneState{Index: lane.index, Counters: lane.counters})
	}
	return out
}

func runHostSequence(t *testing.T, name string, steps []hostStep) {
	t.Helper()
	var s hostSampler
	results := make([]hostStepResult, 0, len(steps))
	for _, step := range steps {
		instance := step.instance
		if instance == "" {
			instance = "instance"
		}
		cadence := step.cadence
		if cadence == 0 {
			cadence = 1000
		}
		result := hostStepResult{Step: step.name}
		result.Capabilities = hostCapabilities(step.batch, nil)
		f, err := s.project(instance, step.batch, cadence)
		result.Frame, result.State = f, snapshotHostState(&s)
		if err != nil {
			result.Err = err.Error()
		}
		results = append(results, result)
	}
	requireGolden(t, name, results)
}

func hostCut(second int, mutate func(*v1.Host, *v1.Batch), cpus ...*v1.CPU) *v1.Batch {
	b := hostMetricsCut(second, cpus...)
	if mutate != nil {
		mutate(b.GetRecords()[0].GetHost(), b)
	}
	return b
}

func lane(index uint32, user, system, idle, wait, irq, softIRQ, steal uint64) *v1.CPU {
	const offset = 1 << 50
	return &v1.CPU{Index: index, UserNs: offset + user, SystemNs: offset + system, IdleNs: offset + idle,
		IowaitNs: offset + wait, IrqNs: offset + irq, SoftirqNs: offset + softIRQ, StealNs: offset + steal}
}

func TestCharacterizeLinuxHostSequence(t *testing.T) {
	t.Parallel()
	const agg = math.MaxUint32
	linux := func(some, full, in, out *uint64, extra func(*v1.Host, *v1.Batch)) func(*v1.Host, *v1.Batch) {
		return func(h *v1.Host, b *v1.Batch) {
			h.Os = "linux"
			b.Metadata.Namespace, b.Metadata.Source = "mnt:[4026531841]", "linux:procfs,sysfs,uname,clock_gettime,statfs"
			h.MemorySomeStallUs, h.MemoryFullStallUs, h.SwapInBytes, h.SwapOutBytes = some, full, in, out
			h.CpuPressure = &v1.Pressure{Some: &v1.PressureLine{Avg10: 1, Avg60: 2, Avg300: 3, TotalUs: 4}}
			h.SwapTotalBytes, h.SwapFreeBytes = 1000, 400
			if extra != nil {
				extra(h, b)
			}
		}
	}
	cpus := func(n uint64, lanes ...uint32) []*v1.CPU {
		out := make([]*v1.CPU, 0, 1+len(lanes))
		out = append(out, lane(agg, 40*n, 20*n, 100*n, 5*n, n, n, 2*n))
		for _, index := range lanes {
			out = append(out, lane(index, 10*n, 5*n, 25*n, n, 0, 0, n))
		}
		return out
	}
	topology := func(h *v1.Host, _ *v1.Batch) {
		h.CpuTopology = &v1.CPUTopology{LogicalCpus: new(uint32(2)), PhysicalCores: new(uint32(1)),
			PerformanceLevels: []*v1.CPUPerformanceLevel{{Name: "P", LogicalCpus: new(uint32(2))}, {Name: "E"}},
			Lanes: []*v1.CPUTopologyLane{{Index: 0, PackageId: new(int32(1)), CoreId: new(int32(7))},
				{Index: 5, DieId: new(int32(2))}, {Index: 1, ClusterId: new(int32(3))}}}
	}
	both := func(a, b func(*v1.Host, *v1.Batch)) func(*v1.Host, *v1.Batch) {
		return func(h *v1.Host, batch *v1.Batch) { a(h, batch); b(h, batch) }
	}
	n := func(v uint64) *uint64 { return new(v) }
	steps := []hostStep{
		{name: "first", batch: hostCut(1, both(linux(n(0), n(0), n(100), n(200), nil), topology), cpus(1, 1, 0)...)},
		{name: "normal", batch: hostCut(2, linux(n(250_000), n(100_000), n(140), n(260), nil), cpus(2, 0, 1)...)},
		{
			name:  "stall saturates",
			batch: hostCut(3, linux(n(5_000_000), n(100_000), n(141), n(260), nil), cpus(3, 0, 1)...),
		},
		{
			name:  "swap counter decrease",
			batch: hostCut(4, linux(n(5_000_000), n(100_000), n(1), n(300), nil), cpus(4, 0, 1)...),
		},
		{name: "lane reset", batch: hostCut(5, linux(n(5_100_000), n(100_000), n(5), n(310), nil),
			append(cpus(5, 0), lane(1, 1, 1, 1, 1, 1, 1, 1))...)},
		{name: "iowait regression on aggregate", batch: hostCut(6, linux(n(5_200_000), n(200_000), n(9), n(320), nil),
			append(cpus(6, 0, 1)[1:], lane(agg, 40*6, 20*6, 100*6, 1, 6, 6, 12))...)},
		{
			name:  "after regression",
			batch: hostCut(7, linux(n(5_300_000), n(300_000), n(13), n(330), nil), cpus(7, 0, 1)...),
		},
		{name: "swap counters absent", batch: hostCut(8, linux(n(5_400_000), nil, nil, nil, nil), cpus(8, 0, 1)...)},
		{
			name:  "counters return",
			batch: hostCut(9, linux(n(5_500_000), n(400_000), n(1000), n(2000), nil), cpus(9, 0, 1)...),
		},
		{
			name:  "gap of two cadences",
			batch: hostCut(11, linux(n(5_600_000), n(500_000), n(1100), n(2100), nil), cpus(11, 0, 1)...),
		},
		{
			name:  "after gap",
			batch: hostCut(12, linux(n(5_700_000), n(600_000), n(1200), n(2200), nil), cpus(12, 0, 1)...),
		},
		{
			name:    "cadence two seconds",
			cadence: 2000,
			batch: hostCut(14, linux(n(5_800_000), n(700_000), n(1300), n(2300), nil),
				cpus(14, 0, 1)...),
		},
		{
			name:  "stale far gap",
			batch: hostCut(60, linux(n(5_900_000), n(800_000), n(1400), n(2400), nil), cpus(60, 0, 1)...),
		},
		{name: "no aggregate", batch: hostCut(61, linux(n(6_000_000), n(900_000), n(1500), n(2500), nil),
			cpus(61, 0, 1)[1:]...)},
		{
			name:  "aggregate returns",
			batch: hostCut(62, linux(n(6_100_000), n(1_000_000), n(1600), n(2600), nil), cpus(62, 0, 1)...),
		},
		{
			name: "logical cpu count mismatch",
			batch: hostCut(63, both(linux(n(6_200_000), n(1_100_000), n(1700), n(2700), nil),
				func(h *v1.Host, _ *v1.Batch) { h.LogicalCpus = 3 }), cpus(63, 0, 1)...),
		},
		{
			name:  "after count change",
			batch: hostCut(64, linux(n(6_300_000), n(1_200_000), n(1800), n(2800), nil), cpus(64, 0, 1)...),
		},
		{
			name: "enumeration incomplete",
			batch: hostCut(65, both(linux(n(6_400_000), n(1_300_000), n(1900), n(2900), nil),
				func(_ *v1.Host, b *v1.Batch) { b.Metadata.EnumerationComplete = new(false) }), cpus(65, 0, 1)...),
		},
		{name: "swap limitation", batch: hostCut(66, both(linux(n(6_500_000), n(1_400_000), n(2000), n(3000), nil),
			func(_ *v1.Host, b *v1.Batch) { b.Metadata.Limitations = []string{"swap counters unavailable"} }),
			cpus(66, 0, 1)...)},
		{
			name: "memory unavailable and load invalid",
			batch: hostCut(67, both(linux(n(6_600_000), n(1_500_000), n(2100), n(3100), nil),
				func(h *v1.Host, _ *v1.Batch) {
					h.MemoryAvailableBytes = h.GetMemoryTotalBytes() + 1
					h.Load1, h.Load5, h.Load15 = new(math.Inf(1)), new(-1.0), nil
				}), cpus(67, 0, 1)...),
		},
		{name: "unsafe pressure", batch: hostCut(68, both(linux(n(6_700_000), n(1_600_000), n(2200), n(3200), nil),
			func(h *v1.Host, _ *v1.Batch) { h.CpuPressure = &v1.Pressure{Some: &v1.PressureLine{Avg10: 101}} }),
			cpus(68, 0, 1)...)},
		{
			name:  "duplicate lane",
			batch: hostCut(69, linux(n(6_800_000), n(1_700_000), n(2300), n(3300), nil), cpus(69, 0, 0, 1)...),
		},
		{name: "two aggregates", batch: hostCut(70, linux(n(6_900_000), n(1_800_000), n(2400), n(3400), nil),
			append(cpus(70, 0, 1), lane(agg, 1, 1, 1, 1, 1, 1, 1))...)},
		{name: "nil lane", batch: hostCut(71, linux(n(7_000_000), n(1_900_000), n(2500), n(3500), nil),
			append(cpus(71, 0, 1), nil)...)},
		{
			name:     "different broker",
			instance: "other",
			batch: hostCut(72, linux(n(7_100_000), n(2_000_000), n(2600), n(3600), nil),
				cpus(72, 0, 1)...),
		},
		{name: "unknown os", batch: hostCut(73, both(linux(n(7_200_000), n(2_100_000), n(2700), n(3700), nil),
			func(h *v1.Host, _ *v1.Batch) { h.Os = "plan9" }), cpus(73, 0, 1)...)},
		{
			name:  "recover",
			batch: hostCut(74, linux(n(7_300_000), n(2_200_000), n(2800), n(3800), nil), cpus(74, 0, 1)...),
		},
		{
			name:  "monotonic clock stuck",
			batch: hostCut(74, linux(n(7_400_000), n(2_300_000), n(2900), n(3900), nil), cpus(74, 0, 1)...),
		},
	}
	runHostSequence(t, "host_linux", steps)
}

func TestCharacterizeDarwinHostSequence(t *testing.T) {
	t.Parallel()
	const agg = math.MaxUint32
	level := func(l v1.MemoryPressureLevel) func(*v1.Host, *v1.Batch) {
		return func(h *v1.Host, _ *v1.Batch) { h.MemoryPressureLevel = &l }
	}
	cpus := func(n uint64, lanes ...uint32) []*v1.CPU {
		out := make([]*v1.CPU, 0, 1+len(lanes))
		out = append(out, lane(agg, 40*n, 20*n, 100*n, 0, 0, 0, 0))
		for _, index := range lanes {
			out = append(out, lane(index, 10*n, 5*n, 25*n, 0, 0, 0, 0))
		}
		return out
	}
	steps := []hostStep{
		{
			name:  "first",
			batch: hostCut(1, level(v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_NORMAL), cpus(1, 2, 0, 1)...),
		},
		{
			name:  "normal",
			batch: hostCut(2, level(v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_WARNING), cpus(2, 0, 1, 2)...),
		},
		{name: "swap on darwin", batch: hostCut(3, func(h *v1.Host, _ *v1.Batch) {
			h.SwapInBytes, h.SwapOutBytes, h.MemorySomeStallUs = new(uint64(5)), new(uint64(6)), new(uint64(7))
			h.MemoryPressureLevel = new(v1.MemoryPressureLevel(255))
		}, cpus(3, 0, 1, 2)...)},
		{name: "swap rate", batch: hostCut(4, func(h *v1.Host, _ *v1.Batch) {
			h.SwapInBytes, h.SwapOutBytes, h.MemorySomeStallUs = new(uint64(9)), new(uint64(16)), new(uint64(70))
			h.SwapTotalBytes, h.SwapFreeBytes = 10, 3
		}, cpus(4, 0, 1, 2)...)},
		{
			name:  "lane disappears",
			batch: hostCut(5, level(v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_CRITICAL), cpus(5, 0, 2)...),
		},
		{name: "lane reappears", batch: hostCut(6, nil, cpus(6, 0, 1, 2)...)},
		{
			name:  "core count change",
			batch: hostCut(7, func(h *v1.Host, _ *v1.Batch) { h.LogicalCpus = 4 }, cpus(7, 0, 1, 2)...),
		},
		{name: "wall time only", batch: hostCut(8, nil, cpus(8, 0, 1, 2)...)},
		{name: "empty cpus", batch: hostCut(9, nil)},
		{name: "after empty", batch: hostCut(10, nil, cpus(10, 0, 1, 2)...)},
		{name: "skewed capture", batch: hostCut(11, func(_ *v1.Host, b *v1.Batch) {
			b.CollectionEndMonotonicNs = b.GetCollectionStartMonotonicNs() + 800_000_000
		}, cpus(11, 0, 1, 2)...)},
		{name: "after skew", batch: hostCut(12, nil, cpus(12, 0, 1, 2)...)},
		{
			name: "wrong namespace-less cut",
			batch: hostCut(13, func(_ *v1.Host, b *v1.Batch) { b.Metadata.Namespace = "" },
				cpus(13, 0, 1, 2)...),
		},
		{name: "two records", batch: hostCut(14, func(_ *v1.Host, b *v1.Batch) {
			b.Records = append(b.Records, b.GetRecords()[0])
		}, cpus(14, 0, 1, 2)...)},
		{
			name:  "cursor",
			batch: hostCut(15, func(_ *v1.Host, b *v1.Batch) { b.NextCursor = "next" }, cpus(15, 0, 1, 2)...),
		},
		{
			name:  "record id",
			batch: hostCut(16, func(_ *v1.Host, b *v1.Batch) { b.Records[0].Id = "not-host" }, cpus(16, 0, 1, 2)...),
		},
		{name: "final", batch: hostCut(17, nil, cpus(17, 0, 1, 2)...)},
	}
	runHostSequence(t, "host_darwin", steps)
}

func TestCharacterizeHostCoreCap(t *testing.T) {
	t.Parallel()
	cpus := []*v1.CPU{{Index: math.MaxUint32}}
	for i := maxHostCores + 2; i >= 0; i-- {
		cpus = append(cpus, &v1.CPU{Index: uint32(i) * 3, UserNs: uint64(i)})
	}
	steps := []hostStep{
		{name: "capped", batch: hostCut(1, func(h *v1.Host, _ *v1.Batch) {
			h.CpuTopology = &v1.CPUTopology{LogicalCpus: new(h.GetLogicalCpus()), Lanes: []*v1.CPUTopologyLane{
				{Index: 3, PackageId: new(int32(9))}, {Index: 99999, CoreId: new(int32(1))}}}
		}, cpus...)},
		{name: "capped again", batch: hostCut(2, nil, cpus...)},
	}
	runHostSequence(t, "host_core_cap", steps)
}
