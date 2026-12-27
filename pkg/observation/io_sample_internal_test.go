package observation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const ioTestInstance = "fixture-instance"

func testDisk(name string, read, written uint64) *v1.Record {
	return &v1.Record{
		Id:    name,
		Value: &v1.Record_Disk{Disk: &v1.Disk{Name: name, ReadBytes: read, WriteBytes: written}},
	}
}

func testInterface(index uint32, name string, rx, tx uint64) *v1.Record {
	return &v1.Record{Id: "private-interface-source", Value: &v1.Record_Interface{Interface: &v1.Interface{
		Index: index, Name: name, Namespace: "host", RxBytes: rx, TxBytes: tx,
		HardwareAddress: "00:11:22:33:44:55", Addresses: []string{"192.0.2.15/24", "2001:db8::1/64"},
	}}}
}

func testIOBatch(demand Demand, mono time.Duration, records ...*v1.Record) *v1.Batch {
	const wallOrigin = 1_700_000_000_000_000_000
	wall := int64(mono) + wallOrigin
	start := uint64(mono) + 1
	b := &v1.Batch{
		Kind:                       v1.EventKind_SNAPSHOT_START,
		InstanceId:                 ioTestInstance,
		SourceGeneration:           "private-generation",
		SyncState:                  v1.SyncState_SYNCHRONIZED,
		CollectionStartUnixNano:    wall,
		CollectionEndUnixNano:      wall,
		CollectionStartMonotonicNs: start,
		CollectionEndMonotonicNs:   start + uint64(time.Millisecond),
		Metadata: &v1.Metadata{
			HostId:           "private-machine",
			BootId:           "private-boot",
			Namespace:        "host",
			ObservedUnixNano: wall,
		},
		Records: records,
	}
	if demand == Disk {
		b.Metadata.EnumerationComplete = new(true)
		b.Metadata.Partial = true
		b.SyncState = v1.SyncState_PARTIAL
	}
	return b
}

func projectTestIO(t *testing.T, s *ioSampler, mono time.Duration, records ...*v1.Record) ioFrame {
	t.Helper()
	return requireIOFrame(t, s, testIOBatch(s.demand, mono, records...))
}

func requireIOFrame(t *testing.T, s *ioSampler, b *v1.Batch) ioFrame {
	t.Helper()
	f, err := s.project(ioTestInstance, b, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func requireIOGap(t *testing.T, device *ioDevice) {
	t.Helper()
	if device.FirstBytesPerSecond != nil || device.SecondBytesPerSecond != nil ||
		device.FirstCountPerSecond != nil || device.SecondCountPerSecond != nil {
		t.Fatal("an unmeasured interval produced a rate")
	}
}

func requireIORate(t *testing.T, device *ioDevice, first, second float64) {
	t.Helper()
	if device.FirstBytesPerSecond == nil || *device.FirstBytesPerSecond != first ||
		device.SecondBytesPerSecond == nil || *device.SecondBytesPerSecond != second {
		t.Fatalf("expected %.1f and %.1f bytes/s for observed device", first, second)
	}
}

func decodeTestIO(t *testing.T, data []byte) ioFrame {
	t.Helper()
	var fields map[string]json.RawMessage
	var devices []map[string]json.RawMessage
	var f ioFrame
	if len(data) > maxFrameBytes || json.Unmarshal(data, &fields) != nil || len(fields) != 8 ||
		json.Unmarshal(fields["devices"], &devices) != nil || devices == nil || json.Unmarshal(data, &f) != nil {
		t.Fatal("invalid I/O frame envelope")
	}
	for _, key := range []string{"epoch", "sequence", "sampledAtMs", "intervalMs", "partial", "truncated", "demand"} {
		if fields[key] == nil {
			t.Fatal("missing I/O frame field", key)
		}
	}
	for i, device := range devices {
		optional := 0
		if device["firstCountPerSecond"] != nil {
			optional++
		}
		if device["secondCountPerSecond"] != nil {
			optional++
		}
		if device["details"] != nil {
			optional++
		}
		if device["warming"] != nil {
			optional++
		}
		if len(device) != 4+optional || device["id"] == nil || device["name"] == nil ||
			device["firstBytesPerSecond"] == nil || device["secondBytesPerSecond"] == nil ||
			len(
				f.Devices[i].ID,
			) == 0 || len(f.Devices[i].ID) > 64 || len(f.Devices[i].Name) == 0 || len(f.Devices[i].Name) > 64 {
			t.Fatal("invalid I/O device projection")
		}
	}
	return f
}

type ioFixtureClient func(*v1.Request) (*v1.Batch, error)

func (c ioFixtureClient) InstanceID() string { return ioTestInstance }
func (c ioFixtureClient) Call(_ context.Context, q *v1.Request) (*v1.Batch, error) {
	return c(q)
}

// requireBoundedIOCut checks that one credit delivered exactly one truncated cut, without private broker fields.
func requireBoundedIOCut(t *testing.T, data []byte, demand Demand, credit, calls int) {
	t.Helper()
	f := decodeTestIO(t, data)
	if f.Sequence != int64(credit+1) || calls != credit+1 || f.Demand != demand || !f.Truncated || !f.Partial ||
		len(f.Devices) != 1 {
		t.Fatal("one credit did not deliver one bounded I/O cut")
	}
	for _, private := range []string{"private-", "00:11:22:33:44:55", "192.0.2.15", "2001:db8::1"} {
		if bytes.Contains(data, []byte(private)) {
			t.Fatal("I/O cut exposed private broker fields")
		}
	}
}

func TestIOCreditCollectsOnlyDemand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		demand Demand
		probe  string
		record *v1.Record
	}{
		{Disk, "host.disks", testDisk("disk0", 10, 15)},
		{Network, "network.interfaces", testInterface(2, "en0", 10, 15)},
	} {
		t.Run(string(tc.demand), func(t *testing.T) {
			t.Parallel()
			calls := 0
			s := ioSampler{demand: tc.demand, client: ioFixtureClient(func(q *v1.Request) (*v1.Batch, error) {
				calls++
				expected := &v1.Request{Probe: tc.probe, Limit: maxIODevices}
				if tc.demand == Network {
					expected.Fields = []string{"network.counters"}
				}
				if !proto.Equal(q, expected) {
					t.Fatal("credit changed probe, followed a cursor, or requested enrichment")
				}
				b := testIOBatch(tc.demand, time.Duration(calls)*time.Second, tc.record)
				b.NextCursor = "private-cursor"
				b.Metadata.Limitations = []string{"private-native-limitation"}
				return b, nil
			})}
			for i := range 2 {
				data, err := s.sample(t.Context(), 1000)
				if err != nil {
					t.Fatal(err)
				}
				requireBoundedIOCut(t, data, tc.demand, i, calls)
			}
		})
	}
}

func TestIOCountRatesUseNativeDeltasAndFenceResets(t *testing.T) {
	t.Parallel()
	const base = 1 << 55
	for _, demand := range []Demand{Disk, Network} {
		t.Run(string(demand), func(t *testing.T) {
			t.Parallel()
			s := ioSampler{demand: demand}
			record := func(first, second uint64) *v1.Record {
				if demand == Disk {
					r := testDisk("disk0", base, base)
					r.GetDisk().Reads, r.GetDisk().Writes = first, second
					return r
				}
				r := testInterface(1, "lo0", base, base)
				r.GetInterface().RxPackets, r.GetInterface().TxPackets = first, second
				return r
			}
			first := projectTestIO(t, &s, 0, record(base, base)).Devices[0]
			requireIOGap(t, &first)
			next := projectTestIO(t, &s, 2*time.Second, record(base+3, base)).Devices[0]
			if next.ID != first.ID || next.FirstCountPerSecond == nil || *next.FirstCountPerSecond != 1.5 ||
				next.SecondCountPerSecond == nil || *next.SecondCountPerSecond != 0 {
				t.Fatalf("native count deltas not preserved: %+v", next)
			}
			reset := projectTestIO(t, &s, 3*time.Second, record(0, base)).Devices[0]
			requireIOGap(t, &reset)
			if reset.ID == next.ID {
				t.Fatal("count reset reused the prior device lifetime")
			}
		})
	}
}

// requireDiskInFlightGauge checks the in-flight gauge of an active and an idle cut: Linux only, kept at zero.
func requireDiskInFlightGauge(t *testing.T, linux bool, active, idle *diskTiming) {
	t.Helper()
	if !linux {
		if active.InFlight != nil || idle.InFlight != nil {
			t.Fatal("Darwin must not report an in-flight gauge")
		}
		return
	}
	if active.InFlight == nil || *active.InFlight != 7 || idle.InFlight == nil || *idle.InFlight != 0 {
		t.Fatal("in-flight gauge became a counter or disappeared at zero")
	}
}

func TestDiskTimingKeepsIdleMissingAndFencesReset(t *testing.T) {
	t.Parallel()
	const base = uint64(1 << 55)
	for _, sys := range []struct {
		name, source, projected string
		kind                    v1.DiskTimingSource
		readDelta               uint64
	}{
		{"vda", "linux:procfs", "linuxDiskstats", v1.DiskTimingSource_DISK_TIMING_SOURCE_LINUX_DISKSTATS, 3_000_000},
		{"disk0", "darwin:iokit", "darwinIOKit", v1.DiskTimingSource_DISK_TIMING_SOURCE_DARWIN_IOKIT, 300_000},
	} {
		t.Run(sys.projected, func(t *testing.T) {
			t.Parallel()
			s := ioSampler{demand: Disk}
			project := func(at time.Duration, readTime, reads, writes, inFlight uint64) ioDevice {
				r := testDisk(sys.name, base, base)
				d := r.GetDisk()
				d.TimingSource, d.ReadTimeNs, d.WriteTimeNs, d.InFlight = sys.kind, &readTime, new(base), &inFlight
				d.Reads, d.Writes = reads, writes
				b := testIOBatch(Disk, at, r)
				b.Metadata.Source = sys.source
				return requireIOFrame(t, &s, b).Devices[0]
			}
			first := project(0, base, base, base, 0)
			if first.Timing == nil || first.Timing.Source != sys.projected || first.Timing.ReadMs != nil ||
				first.Timing.WriteMs != nil {
				t.Fatalf("first cut has no timing interval: %+v", first.Timing)
			}
			active := project(time.Second, base+sys.readDelta, base+3, base+1, 7)
			timing := active.Timing
			if active.ID != first.ID || timing.ReadMs == nil || *timing.ReadMs != float64(sys.readDelta)/3e6 ||
				timing.WriteMs == nil || *timing.WriteMs != 0 {
				t.Fatalf("timed reads and zero-duration write not kept: %+v", timing)
			}
			idle := project(2*time.Second, base+sys.readDelta, base+3, base+1, 0)
			if idle.Timing.ReadMs != nil || idle.Timing.WriteMs != nil {
				t.Fatalf("idle cut invented a timing measurement: %+v", idle.Timing)
			}
			requireDiskInFlightGauge(t, sys.projected == "linuxDiskstats", timing, idle.Timing)
			reset := project(3*time.Second, 0, base+4, base+1, 0)
			requireIOGap(t, &reset)
			if reset.ID == idle.ID || reset.Timing.ReadMs != nil || reset.Timing.WriteMs != nil {
				t.Fatal("time counter reset reused an old device lifetime")
			}
		})
	}
}

func TestIORatesTrackDiskLifetimes(t *testing.T) {
	t.Parallel()
	const base = 1 << 55
	s := ioSampler{demand: Disk}
	a := projectTestIO(t, &s, 0, testDisk("disk2", 10, 20), testDisk("disk0", base, base))
	if a.Devices[0].Name != "disk0" || a.Devices[1].Name != "disk2" {
		t.Fatal("device order depends on broker row order")
	}
	for _, d := range a.Devices {
		requireIOGap(t, &d)
	}
	b := projectTestIO(t, &s, 2*time.Second, testDisk("disk0", base, base+3), testDisk("disk2", 11, 1))
	requireIORate(t, &b.Devices[0], 0, 1.5)
	requireIOGap(t, &b.Devices[1])
	if b.Devices[0].ID != a.Devices[0].ID || b.Devices[1].ID == a.Devices[1].ID {
		t.Fatal("stable counters lost identity, or a reset reused the previous lifetime")
	}
	c := projectTestIO(t, &s, 3*time.Second, testDisk("disk2", 15, 2))
	requireIORate(t, &c.Devices[0], 4, 1)
	d := projectTestIO(t, &s, 4*time.Second, testDisk("disk0", base+20, base+20))
	requireIOGap(t, &d.Devices[0])
	if d.Devices[0].ID == a.Devices[0].ID {
		t.Fatal("reappearing BSD name reused an old device lifetime")
	}
}

func TestIORatesTrackInterfaceLifetimes(t *testing.T) {
	t.Parallel()
	s := ioSampler{demand: Network}
	a := projectTestIO(t, &s, 0, testInterface(2, "en0", 100, 200))
	b := projectTestIO(t, &s, time.Second, testInterface(2, "en0", 120, 235))
	requireIORate(t, &b.Devices[0], 20, 35)
	if a.Devices[0].ID != b.Devices[0].ID || b.Partial {
		t.Fatal("synchronized Darwin interfaces did not keep their identity and coverage")
	}
	c := projectTestIO(t, &s, 2*time.Second, testInterface(2, "en1", 130, 239), testInterface(3, "en0", 150, 300))
	if c.Devices[0].ID == a.Devices[0].ID || c.Devices[1].ID == a.Devices[0].ID || c.Devices[0].ID == c.Devices[1].ID {
		t.Fatal("a reused index or name entered the previous interface lifetime")
	}
	for _, d := range c.Devices {
		requireIOGap(t, &d)
	}
}

func TestIOPartialCutsCannotSupplyCounterBaselines(t *testing.T) {
	t.Parallel()
	for _, demand := range []Demand{Disk, Network} {
		t.Run(string(demand), func(t *testing.T) {
			t.Parallel()
			s := ioSampler{demand: demand}
			device := func(n uint64) *v1.Record {
				if demand == Disk {
					return testDisk("disk0", n, 0)
				}
				return testInterface(2, "en0", n, 0)
			}
			projectTestIO(t, &s, 0, device(100))
			b := testIOBatch(demand, time.Second, device(100)) // May be retained by the broker.
			if demand == Disk {
				b.Metadata.EnumerationComplete = new(false)
			}
			b.Metadata.Partial = true
			b.Metadata.Limitations = []string{"addresses unavailable"} // Text cannot prove the counters present.
			b.SyncState = v1.SyncState_PARTIAL
			f := requireIOFrame(t, &s, b)
			if !f.Partial || f.Truncated || len(f.Devices) != 1 {
				t.Fatal("partial visibility did not retain the device with unknown rates")
			}
			requireIOGap(t, &f.Devices[0])
			requireIOGap(t, &projectTestIO(t, &s, 2*time.Second, device(600)).Devices[0])
			requireIORate(t, &projectTestIO(t, &s, 3*time.Second, device(600)).Devices[0], 0, 0)

			empty := projectTestIO(t, &s, 4*time.Second)
			if empty.Devices == nil || len(empty.Devices) != 0 || !empty.Partial {
				t.Fatal("empty native cut was not an explicit no-data frame")
			}
			requireIOGap(t, &projectTestIO(t, &s, 5*time.Second, device(650)).Devices[0])
		})
	}
}

func TestIOClockDiscontinuitiesBreakRates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		mono  time.Duration
		width time.Duration
	}{
		{"long interval", 6 * time.Second, time.Millisecond},
		{"capture uncertainty", time.Second, 400 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := ioSampler{demand: Network}
			device := func(n uint64) *v1.Record { return testInterface(1, "lo0", n, n) }
			first := projectTestIO(t, &s, 0, device(0))
			cut := testIOBatch(Network, tc.mono, device(100))
			cut.CollectionEndMonotonicNs = cut.GetCollectionStartMonotonicNs() + uint64(tc.width)
			requireIOGap(t, &requireIOFrame(t, &s, cut).Devices[0])
			next := projectTestIO(t, &s, tc.mono+2*time.Second, device(200))
			requireIORate(t, &next.Devices[0], 50, 50)
			if next.Devices[0].ID != first.Devices[0].ID {
				t.Fatal("a timing gap changed an otherwise stable identity")
			}
		})
	}
}

func TestIORatesUseBrokerMonotonicTimeDespiteWallStep(t *testing.T) {
	t.Parallel()
	s := ioSampler{demand: Network}
	projectTestIO(t, &s, 0, testInterface(1, "lo0", 10, 20))
	b := testIOBatch(Network, time.Second, testInterface(1, "lo0", 30, 50))
	b.CollectionStartUnixNano -= int64(24 * time.Hour)
	b.CollectionEndUnixNano -= int64(24 * time.Hour)
	b.Metadata.ObservedUnixNano -= int64(24 * time.Hour)
	requireIORate(t, &requireIOFrame(t, &s, b).Devices[0], 20, 30)
}

func TestIOStaleSnapshotDoesNotBecomeBaseline(t *testing.T) {
	t.Parallel()
	s := ioSampler{demand: Disk}
	projectTestIO(t, &s, 0, testDisk("disk0", 10, 20))
	stale := testIOBatch(Disk, 0, testDisk("disk0", 10, 20))
	requireIOGap(t, &requireIOFrame(t, &s, stale).Devices[0])
	requireIOGap(t, &projectTestIO(t, &s, 2*time.Second, testDisk("disk0", 30, 55)).Devices[0])
	requireIORate(t, &projectTestIO(t, &s, 3*time.Second, testDisk("disk0", 40, 60)).Devices[0], 10, 5)
}

func TestIOBoundsAndUnambiguousIdentities(t *testing.T) {
	t.Parallel()
	s := ioSampler{demand: Network}
	var records []*v1.Record
	for i := maxIODevices + 2; i > 0; i-- {
		records = append(records, testInterface(uint32(i), "en"+strconv.Itoa(i), 50, 50))
	}
	f := projectTestIO(t, &s, 0, records...)
	if !f.Truncated || !f.Partial || len(f.Devices) != maxIODevices || f.Devices[0].Name != "en1" ||
		f.Devices[maxIODevices-1].Name != "en256" {
		t.Fatal("I/O output cap selected an unstable or unbounded device page")
	}
	b := testIOBatch(Network, time.Second, testInterface(1, "en1", 100, 100), testInterface(1, "en2", 200, 200))
	if _, err := s.project(ioTestInstance, b, 1000); !errors.Is(err, errCut) {
		t.Fatal("two conflicting records claimed the same interface index")
	}
	b = testIOBatch(Network, time.Second, testInterface(1, "en1", 100, 100))
	b.Metadata.BootId = "another-boot"
	if _, err := s.project(ioTestInstance, b, 1000); !errors.Is(err, errCut) {
		t.Fatal("counters crossed a machine boot")
	}
	f = projectTestIO(t, &s, time.Second, testInterface(1, "en1", 100, 100), testInterface(2, "192.0.2.1", 200, 200))
	if !f.Partial || len(f.Devices) != 1 || f.Devices[0].Name != "en1" {
		t.Fatal("unsafe device name entered the bounded projection")
	}
	requireIORate(t, &f.Devices[0], 50, 50)
}
