package observation

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func hostMetricsCut(second int, cpus ...*v1.CPU) *v1.Batch {
	const aggregate = math.MaxUint32
	count := 0
	for _, cpu := range cpus {
		if cpu.GetIndex() != aggregate {
			count++
		}
	}
	stamp := time.Duration(second) * time.Second
	h := &v1.Host{Os: "darwin", MonotonicNs: uint64(stamp), LogicalCpus: uint32(count), Cpus: cpus,
		MemoryTotalBytes: 64 << 30, Load1: new(float64(0)), Load5: new(3.5), Load15: new(4.5)}
	return &v1.Batch{
		InstanceId:                 "instance",
		SourceGeneration:           "generation",
		SyncState:                  v1.SyncState_PARTIAL,
		CollectionStartUnixNano:    stamp.Nanoseconds(),
		CollectionEndUnixNano:      (stamp + time.Millisecond).Nanoseconds(),
		CollectionStartMonotonicNs: uint64(stamp),
		CollectionEndMonotonicNs:   uint64(stamp + time.Millisecond),
		Metadata: &v1.Metadata{
			HostId:              "private-machine",
			BootId:              "private-boot",
			Namespace:           "host",
			ObservedUnixNano:    stamp.Nanoseconds(),
			EnumerationComplete: new(true),
			Partial:             true,
		},
		Records: []*v1.Record{{Id: "host", Value: &v1.Record_Host{Host: h}}},
	}
}

func TestHostSparseCoreContinuity(t *testing.T) {
	t.Parallel()
	const offset = 1 << 54
	cpu := func(index uint32, user, idle uint64) *v1.CPU {
		return &v1.CPU{Index: index, UserNs: offset + user, IdleNs: offset + idle}
	}
	var s hostSampler
	first, err := s.project("instance", hostMetricsCut(1,
		cpu(8192, 40, 90), cpu(math.MaxUint32, 400, 900), cpu(2, 10, 90), cpu(17, 5, 10), cpu(91, 7, 20)), 1000)
	if err != nil || first.Partial || first.Host.CPUPercent != nil ||
		!slices.EqualFunc(first.Host.Cores, []uint32{2, 17, 91, 8192}, func(c coreSample, i uint32) bool {
			return c.Index == i && c.CPUPercent == nil
		}) {
		t.Fatal("first host cut did not publish sorted, warming logical lanes")
	}
	cut := hostMetricsCut(2, cpu(8192, 1, 94), cpu(math.MaxUint32, 401, 903), cpu(33, 3, 10), cpu(2, 10, 91))
	cut.GetRecords()[0].GetHost().LogicalCpus++ // One lane's counters were omitted, not the whole CPU sample.
	second, err := s.project("instance", cut, 1000)
	if err != nil || !second.Partial || second.Truncated || second.Host.CPUPercent == nil ||
		*second.Host.CPUPercent != 25 ||
		!slices.EqualFunc(second.Host.Cores, []uint32{2, 33, 8192}, func(c coreSample, index uint32) bool {
			return c.Index == index &&
				((index == 2 && c.CPUPercent != nil && *c.CPUPercent == 0) || (index != 2 && c.CPUPercent == nil))
		}) {
		t.Fatal("only uninterrupted lanes may contribute, even when lanes reorder, disappear, or reset")
	}
	cut = hostMetricsCut(3, cpu(17, 100, 100), cpu(2, 11, 92), cpu(math.MaxUint32, 402, 906), cpu(8192, 2, 95))
	third, err := s.project("instance", cut, 1000)
	if err != nil || third.Host.CPUPercent != nil || len(third.Host.Cores) != 3 ||
		third.Host.Cores[0].CPUPercent == nil || *third.Host.Cores[0].CPUPercent != 50 ||
		third.Host.Cores[1].Index != 17 || third.Host.Cores[1].CPUPercent != nil ||
		third.Host.Cores[2].CPUPercent == nil || *third.Host.Cores[2].CPUPercent != 50 {
		t.Fatal("reactivated lanes crossed a visibility gap, or a valid lane did not resume after reset")
	}
}

func TestHostCoreClockGaps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second int
		skew   time.Duration
	}{
		{"repeated", 1, time.Millisecond},
		{"stale", 32, time.Millisecond},
		{"skewed", 2, 400 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s hostSampler
			cut := func(second int, idle uint64) *v1.Batch {
				return hostMetricsCut(
					second,
					&v1.CPU{Index: 2, IdleNs: idle},
					&v1.CPU{Index: math.MaxUint32, IdleNs: idle},
				)
			}
			if _, err := s.project("instance", cut(1, 100), 1000); err != nil {
				t.Fatal(err)
			}
			gap := cut(tc.second, 200)
			gap.CollectionEndMonotonicNs = gap.GetCollectionStartMonotonicNs() + uint64(tc.skew)
			f, err := s.project("instance", gap, 1000)
			if err != nil || f.Host.CPUPercent != nil || f.Host.Cores[0].CPUPercent != nil {
				t.Fatal("discontinuous clock produced a CPU measurement")
			}
			recovered, err := s.project("instance", cut(tc.second+2, 280), 2000)
			if err != nil || recovered.Host.CPUPercent == nil || *recovered.Host.CPUPercent != 0 ||
				recovered.Host.Cores[0].CPUPercent == nil || *recovered.Host.Cores[0].CPUPercent != 0 {
				t.Fatal("valid host and lane clocks did not rewarm after a gap")
			}
		})
	}
}

func TestHostProjectsTopologyByNativeLaneID(t *testing.T) {
	t.Parallel()
	cut := hostMetricsCut(1, &v1.CPU{Index: 91}, &v1.CPU{Index: 17}, &v1.CPU{Index: math.MaxUint32})
	host := cut.GetRecords()[0].GetHost()
	host.CpuTopology = &v1.CPUTopology{LogicalCpus: new(uint32(2)), PhysicalCores: new(uint32(1)),
		Lanes: []*v1.CPUTopologyLane{{Index: 91, PackageId: new(int32(0)), ClusterId: new(int32(8))}}}
	var sampler hostSampler
	frame, err := sampler.project("instance", cut, 1000)
	if err != nil || frame.Host.PhysicalCores == nil || *frame.Host.PhysicalCores != 1 ||
		frame.Host.Cores[0].Index != 17 || frame.Host.Cores[0].PackageID != nil ||
		frame.Host.Cores[1].Index != 91 || frame.Host.Cores[1].PackageID == nil || *frame.Host.Cores[1].PackageID != 0 ||
		frame.Host.Cores[1].ClusterID == nil || *frame.Host.Cores[1].ClusterID != 8 {
		t.Fatalf("topology did not follow the original CPU ID: %+v %v", frame.Host, err)
	}
	cut = hostMetricsCut(2, &v1.CPU{Index: 2}, &v1.CPU{Index: math.MaxUint32})
	frame, err = sampler.project("instance", cut, 1000)
	if err != nil || frame.Host.PhysicalCores != nil || len(frame.Host.Cores) != 1 ||
		frame.Host.Cores[0].PackageID != nil || frame.Host.Cores[0].CPUPercent != nil {
		t.Fatalf("hotplug without native topology retained old facts or rates: %+v %v", frame.Host, err)
	}
}

func TestHostLoadAverages(t *testing.T) {
	t.Parallel()
	cut := hostMetricsCut(1, &v1.CPU{Index: 0}, &v1.CPU{Index: math.MaxUint32})
	var s hostSampler
	f, err := s.project("instance", cut, 1000)
	if err != nil || f.Partial || f.Host.Load5 == nil || *f.Host.Load5 != 3.5 || f.Host.Load15 == nil ||
		*f.Host.Load15 != 4.5 {
		t.Fatalf("native load windows not preserved: %+v, %v", f.Host, err)
	}
	h := cut.GetRecords()[0].GetHost()
	h.Load1, h.Load5, h.Load15 = nil, new(math.NaN()), new(-1.0)
	f, err = s.project("instance", cut, 1000)
	if err != nil || !f.Partial || f.Host.Load1 != nil || f.Host.Load5 != nil || f.Host.Load15 != nil {
		t.Fatalf("invalid or absent load windows became readings: %+v, %v", f.Host, err)
	}
}

// requireHostCoreCap checks that a host with more lanes than the cap kept a bounded, ordered, truncated frame.
func requireHostCoreCap(t *testing.T, f *frame[hostMetrics]) {
	t.Helper()
	b, marshalErr := json.Marshal(f)
	if marshalErr != nil || len(b) > maxFrameBytes || !f.Partial || !f.Truncated ||
		len(f.Host.Cores) != maxHostCores ||
		f.Host.LogicalCPUs == nil ||
		*f.Host.LogicalCPUs != maxHostCores+1 {
		t.Fatal("core cap did not preserve bounded lanes and reported logical capacity")
	}
	for i, c := range f.Host.Cores {
		if c.Index != 4096+uint32(i)*2 {
			t.Fatal("core cap used index as count or kept unstable lane order")
		}
	}
	if f.Host.MemoryAvailableBytes == nil || *f.Host.MemoryAvailableBytes != 0 || f.Host.Load1 == nil ||
		*f.Host.Load1 != 0 ||
		f.Host.SwapFreeBytes == nil ||
		*f.Host.SwapFreeBytes != 0 ||
		f.Host.SwapTotalBytes == nil ||
		*f.Host.SwapTotalBytes != 0 {
		t.Fatal("native measured zeros became unavailable")
	}
}

// requireHostSwapWireShape checks that a host-only frame encodes empty arrays and that swap is a measured value only when known.
func requireHostSwapWireShape(t *testing.T, f *frame[hostMetrics], known bool) {
	t.Helper()
	innerB, err := json.Marshal(f)
	var wire struct {
		Host map[string]json.RawMessage `json:"host"`
		Rows json.RawMessage            `json:"rows"`
	}
	if err != nil || json.Unmarshal(innerB, &wire) != nil || string(wire.Rows) != "[]" ||
		string(wire.Host["cores"]) != "[]" {
		t.Fatal("host-only observation did not encode empty arrays")
	}
	if known {
		if string(wire.Host["swapTotalBytes"]) != "1024" || string(wire.Host["swapFreeBytes"]) != "0" {
			t.Fatal("full swap became unavailable")
		}
	} else if string(wire.Host["swapTotalBytes"]) != "null" || string(wire.Host["swapFreeBytes"]) != "null" {
		t.Fatal("missing or invalid swap looked like measured capacity on the wire")
	}
}

func TestHostBoundsAndScalarPresence(t *testing.T) {
	t.Parallel()
	cpus := make([]*v1.CPU, 0, maxHostCores+2)
	cpus = append(cpus, &v1.CPU{Index: math.MaxUint32})
	for i := maxHostCores; i >= 0; i-- {
		cpus = append(cpus, &v1.CPU{Index: 4096 + uint32(i)*2})
	}
	var s hostSampler
	f, err := s.project("instance", hostMetricsCut(1, cpus...), 2000)
	if err != nil {
		t.Fatal(err)
	}
	requireHostCoreCap(t, &f)

	for _, tc := range []struct {
		name, limitation string
		total, free      uint64
		known            bool
	}{
		{name: "full", total: 1024, known: true},
		{name: "unavailable", limitation: "swap counters unavailable"},
		{name: "omitted limitations", limitation: "additional native collection limitations omitted"},
		{name: "impossible capacity", total: 1, free: 2},
		{name: "unsafe integer", total: maxSafeInt + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sampler hostSampler
			cut := hostMetricsCut(2)
			if tc.limitation != "" {
				cut.Metadata.Limitations = append(cut.Metadata.Limitations, tc.limitation)
			}
			host := cut.GetRecords()[0].GetHost()
			host.SwapTotalBytes, host.SwapFreeBytes = tc.total, tc.free
			innerF, projectErr := sampler.project("instance", cut, 2000)
			if projectErr != nil {
				t.Fatal(projectErr)
			}
			requireHostSwapWireShape(t, &innerF, tc.known)
		})
	}
}

func TestHostMemoryRatesKeepIndependentContinuity(t *testing.T) {
	t.Parallel()
	var s hostSampler
	project := func(second int, some, full, in, out *uint64) hostMetrics {
		t.Helper()
		batch := hostMetricsCut(second)
		h := batch.GetRecords()[0].GetHost()
		h.Os = "linux"
		h.MemorySomeStallUs, h.MemoryFullStallUs = some, full
		h.SwapInBytes, h.SwapOutBytes = in, out
		f, err := s.project("instance", batch, 1000)
		if err != nil {
			t.Fatal(err)
		}
		return f.Host
	}
	require := func(host hostMetrics, some, full, in, out *float64) {
		t.Helper()
		got := [4]*float64{
			host.MemorySomeStallPercent,
			host.MemoryFullStallPercent,
			host.SwapInBytesPerSecond,
			host.SwapOutBytesPerSecond,
		}
		for i, want := range [4]*float64{some, full, in, out} {
			if (got[i] == nil) != (want == nil) || want != nil && *got[i] != *want {
				t.Fatalf("field %d: got %v, want %v", i, got[i], want)
			}
		}
	}
	const large = uint64(1 << 54)
	require(project(1, new(uint64(0)), new(uint64(0)), new(large), new(large)), nil, nil, nil, nil)
	require(
		project(2, new(uint64(250_000)), new(uint64(100_000)), new(large), new(large+3)),
		new(25.0),
		new(10.0),
		new(0.0),
		new(3.0),
	)
	require(project(3, nil, new(uint64(100_000)), new(uint64(4)), new(large+6)), nil, new(0.0), nil, new(3.0))
	require(
		project(4, new(uint64(300_000)), new(uint64(100_000)), new(uint64(8)), new(large+6)),
		nil,
		new(0.0),
		new(4.0),
		new(0.0),
	)
	require(project(6, new(uint64(310_000)), new(uint64(100_000)), new(uint64(12)), new(large+9)), nil, nil, nil, nil)
	require(
		project(7, new(uint64(310_000)), new(uint64(100_000)), new(uint64(12)), new(large+9)),
		new(0.0),
		new(0.0),
		new(0.0),
		new(0.0),
	)
}

func TestHostDarwinPressureIsAGauge(t *testing.T) {
	t.Parallel()
	var s hostSampler
	for i, tc := range []struct {
		level *v1.MemoryPressureLevel
		want  *string
	}{
		{new(v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_NORMAL), new("normal")},
		{new(v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_WARNING), new("warning")},
		{new(v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_CRITICAL), new("critical")},
		{nil, nil},
		{new(v1.MemoryPressureLevel(255)), nil},
	} {
		cut := hostMetricsCut(i + 1)
		cut.GetRecords()[0].GetHost().MemoryPressureLevel = tc.level
		f, err := s.project("instance", cut, 1000)
		got := f.Host.MemoryPressureLevel
		if err != nil || (got == nil) != (tc.want == nil) || tc.want != nil && *got != *tc.want ||
			f.Host.MemorySomeStallPercent != nil || f.Host.MemoryFullStallPercent != nil {
			t.Fatalf("macOS pressure was misreported at cut %d: %+v, %v", i+1, f.Host, err)
		}
	}
}

func TestHostObservationFencesTarget(t *testing.T) {
	t.Parallel()
	var s hostSampler
	if _, err := s.project("instance", hostMetricsCut(1), 1000); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*v1.Batch)
	}{
		{"different host", func(b *v1.Batch) { b.Metadata.HostId = "different" }},
		{"different boot", func(b *v1.Batch) { b.Metadata.BootId = "different" }},
		{"unqualified namespace", func(b *v1.Batch) { b.Metadata.Namespace = "" }},
		{"different generation", func(b *v1.Batch) { b.SourceGeneration = "different" }},
		{"different broker", func(b *v1.Batch) { b.InstanceId = "different" }},
		{"lost data", func(b *v1.Batch) { b.Lost++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cut := hostMetricsCut(2)
			tc.change(cut)
			if _, err := s.project(cut.GetInstanceId(), cut, 1000); !errors.Is(err, errCut) {
				t.Fatal("discontinuous host source entered the observation")
			}
		})
	}
}

func TestHostCapabilitiesKeepBaseIndependent(t *testing.T) {
	t.Parallel()
	batch := hostMetricsCut(1, &v1.CPU{Index: math.MaxUint32}, &v1.CPU{})
	h := batch.GetRecords()[0].GetHost()
	h.CpuTopology = &v1.CPUTopology{LogicalCpus: new(uint32(1))} // Empty topology does not establish support.
	batch.Metadata.Limitations = []string{"swap counters unavailable"}
	var sampler hostSampler
	f, err := sampler.project("instance", batch, 1000)
	if err != nil || f.Partial || f.Host.SwapTotalBytes != nil || f.Host.CPUPercent != nil {
		t.Fatalf("missing options degraded the native base or appeared measured: %+v, %v", f, err)
	}
	check := func(id CapabilityID, availability CapabilityAvailability, reason CapabilityReason) {
		t.Helper()
		for _, entry := range hostCapabilities(batch, nil) {
			if entry.ID == id {
				if entry.Availability != availability || entry.Reason != reason ||
					(availability == CapabilityAvailable || availability == CapabilityDegraded) &&
						entry.Coverage != CapabilityCoverageHost {
					t.Fatalf("%s: unexpected native evidence: %+v", id, entry)
				}
				return
			}
		}
		t.Fatalf("missing evidence: %s", id)
	}
	check(CapabilityHostCPU, CapabilityAvailable, CapabilityNone)
	check(CapabilityHostMemory, CapabilityAvailable, CapabilityNone)
	check(CapabilityHostCPUTopology, CapabilityUnavailable, CapabilityFailed)
	check(CapabilityHostCPUPressure, CapabilityUnavailable, CapabilityUnsupported)
	check(CapabilityHostMemoryPressure, CapabilityUnavailable, CapabilityFailed)
	check(CapabilityHostSwapCapacity, CapabilityUnavailable, CapabilityFailed)
	check(CapabilityHostSwapActivity, CapabilityUnavailable, CapabilityFailed)

	batch.Metadata.Limitations = nil
	h.Os = "linux"
	h.CpuPressure = &v1.Pressure{Some: &v1.PressureLine{}}
	h.MemorySomeStallUs, h.SwapInBytes, h.SwapOutBytes = new(uint64), new(uint64), new(uint64)
	check(CapabilityHostCPUPressure, CapabilityAvailable, CapabilityNone)
	check(CapabilityHostMemoryPressure, CapabilityDegraded, CapabilityPartial)
	check(CapabilityHostSwapCapacity, CapabilityAvailable, CapabilityNone)
	check(CapabilityHostSwapActivity, CapabilityAvailable, CapabilityNone)
}

func TestHostRecheckLossWarmsOnlyAffectedRates(t *testing.T) {
	t.Parallel()
	cut := func(second int, recheck bool) *v1.Batch {
		t.Helper()
		lane := &v1.CPU{Index: 0, IdleNs: uint64(second) * 100}
		batch := hostMetricsCut(second, lane)
		h := batch.GetRecords()[0].GetHost()
		h.Os = "linux"
		if !recheck {
			h.Cpus = append(h.Cpus, &v1.CPU{Index: math.MaxUint32, IdleNs: lane.GetIdleNs()})
			h.MemorySomeStallUs, h.SwapInBytes = new(uint64(second*1000)), new(uint64(second*8))
		}
		h.MemoryFullStallUs, h.SwapOutBytes = new(uint64(second*500)), new(uint64(second*16))
		if recheck {
			h.MemoryFullStallUs, h.SwapOutBytes = new(uint64(750)), new(uint64(24))
		}
		return batch
	}
	var sampler hostSampler
	sample := func(second int) hostMetrics {
		t.Helper()
		f, err := sampler.project("instance", cut(second, false), 2000)
		if err != nil {
			t.Fatal(err)
		}
		return f.Host
	}
	sample(1)
	sampler.invalidateRecheck(cut(2, true))
	warm := sample(3)
	if warm.CPUPercent != nil || warm.MemorySomeStallPercent != nil || warm.SwapInBytesPerSecond != nil {
		t.Fatal("recovery used counters from before the loss")
	}
	if warm.Cores[0].CPUPercent == nil || *warm.Cores[0].CPUPercent != 0 ||
		warm.MemoryFullStallPercent == nil || *warm.MemoryFullStallPercent != 0.05 ||
		warm.SwapOutBytesPerSecond == nil || *warm.SwapOutBytesPerSecond != 16 {
		t.Fatal("recheck discarded or advanced an independent baseline")
	}
	next := sample(4)
	if next.CPUPercent == nil || *next.CPUPercent != 0 || next.MemorySomeStallPercent == nil ||
		*next.MemorySomeStallPercent != 0.1 || next.SwapInBytesPerSecond == nil || *next.SwapInBytesPerSecond != 8 {
		t.Fatal("affected rates did not recover after a fresh baseline")
	}
}
