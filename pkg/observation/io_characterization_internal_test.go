package observation

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// ioStep is one native cut fed to a sampler. A nil batch builder is not allowed.
type ioStep struct {
	name     string
	cadence  int32
	instance string
	batch    *v1.Batch
}

type ioPointState struct {
	Index      uint32
	Name       string
	ID         string
	Known      bool
	First      uint64
	Second     uint64
	FirstCount uint64
	SecondCnt  uint64
	Timing     string
	Health     string
}

type ioSamplerState struct {
	Sequence   int64
	Usable     bool
	ClockStart uint64
	ClockEnd   uint64
	Source     string
	Devices    []ioPointState
}

type ioStepResult struct {
	Step           string
	Err            string
	Frame          ioFrame
	CounterPartial bool
	State          ioSamplerState
}

func snapshotIOState(s *ioSampler) ioSamplerState {
	out := ioSamplerState{Sequence: s.sequence, Usable: s.usable, ClockStart: s.clock.start, ClockEnd: s.clock.end,
		Source: fmt.Sprintf("%+v", s.source)}
	for i := range s.devices {
		p := &s.devices[i]
		out.Devices = append(out.Devices, ioPointState{
			Index: p.key.index, Name: p.key.name, ID: p.id, Known: p.known,
			First: p.first, Second: p.second, FirstCount: p.firstCount, SecondCnt: p.secondCount,
			Timing: fmt.Sprintf("%d %s %s", p.diskTiming.source, uintText(p.diskTiming.readNS),
				uintText(p.diskTiming.writeNS)),
			Health: fmt.Sprintf("%s %s %s %s", uintText(p.networkHealth.rxErrors), uintText(p.networkHealth.txErrors),
				uintText(p.networkHealth.rxDrops), uintText(p.networkHealth.txDrops)),
		})
	}
	return out
}

func uintText(v *uint64) string {
	if v == nil {
		return "nil"
	}
	return strconv.FormatUint(*v, 10)
}

func runIOSequence(t *testing.T, name string, demand Demand, steps []ioStep) {
	t.Helper()
	s := ioSampler{demand: demand}
	results := make([]ioStepResult, 0, len(steps))
	for _, step := range steps {
		instance := step.instance
		if instance == "" {
			instance = ioTestInstance
		}
		cadence := step.cadence
		if cadence == 0 {
			cadence = 1000
		}
		f, err := s.project(instance, step.batch, cadence)
		result := ioStepResult{Step: step.name, Frame: f, CounterPartial: f.counterPartial, State: snapshotIOState(&s)}
		if err != nil {
			result.Err = err.Error()
		}
		results = append(results, result)
	}
	requireGolden(t, name, results)
}

const (
	linuxCollector = "linux:procfs,sysfs,uname,clock_gettime,statfs"
	darwinDisk     = "darwin:iokit"
)

type diskSpec struct {
	name                string
	read, write         uint64
	reads, writes       uint64
	source              v1.DiskTimingSource
	readTime, writeTime *uint64
	inFlight            *uint64
	id                  string
}

func diskRecord(d *diskSpec) *v1.Record {
	r := testDisk(d.name, d.read, d.write)
	if d.id != "" {
		r.Id = d.id
	}
	disk := r.GetDisk()
	disk.Reads, disk.Writes = d.reads, d.writes
	disk.TimingSource, disk.ReadTimeNs, disk.WriteTimeNs, disk.InFlight = d.source, d.readTime, d.writeTime, d.inFlight
	return r
}

func ioCut(demand Demand, second float64, mutate func(*v1.Batch), records ...*v1.Record) *v1.Batch {
	b := testIOBatch(demand, time.Duration(second*float64(time.Second)), records...)
	if mutate != nil {
		mutate(b)
	}
	return b
}

func TestCharacterizeDarwinDiskSequence(t *testing.T) {
	t.Parallel()
	const base = uint64(1 << 55)
	darwin := func(b *v1.Batch) { b.Metadata.Source = darwinDisk }
	timing := v1.DiskTimingSource_DISK_TIMING_SOURCE_DARWIN_IOKIT
	disks := func(a, b uint64, rt uint64) []*v1.Record {
		return []*v1.Record{
			diskRecord(&diskSpec{name: "disk1", read: base + b, write: base + b, reads: b, writes: b,
				source: timing, readTime: new(base + rt), writeTime: new(base + rt)}),
			diskRecord(&diskSpec{name: "disk0", read: base + a, write: base + 2*a, reads: a, writes: 2 * a,
				source: timing, readTime: new(base + rt), writeTime: new(base + 3*rt)}),
		}
	}
	mutateEach := func(f func(*v1.Batch)) func(*v1.Batch) {
		return func(b *v1.Batch) { darwin(b); f(b) }
	}
	steps := []ioStep{
		{
			name: "first",
			batch: ioCut(
				Disk,
				0,
				darwin,
				append(disks(10, 20, 1_000_000), diskRecord(&diskSpec{name: "disk01", read: 1}))...),
		},
		{name: "normal", batch: ioCut(Disk, 1, darwin, disks(15, 30, 4_000_000)...)},
		{name: "count reset disk0", batch: ioCut(
			Disk,
			2,
			darwin,
			diskRecord(&diskSpec{name: "disk0", read: base, write: base, reads: 0, writes: 0, source: timing,
				readTime: new(base + 5_000_000), writeTime: new(base + 9_000_000)}),
			diskRecord(
				&diskSpec{name: "disk1", read: base + 40, write: base + 40, reads: 40, writes: 40, source: timing,
					readTime: new(base + 6_000_000), writeTime: new(base + 6_000_000)},
			),
		)},
		{name: "time counter reset disk1", batch: ioCut(
			Disk,
			3,
			darwin,
			diskRecord(&diskSpec{name: "disk0", read: base + 5, write: base + 5, reads: 5, writes: 5, source: timing,
				readTime: new(base + 6_000_000), writeTime: new(base + 10_000_000)}),
			diskRecord(
				&diskSpec{name: "disk1", read: base + 50, write: base + 50, reads: 50, writes: 50, source: timing,
					readTime: new(base + 1), writeTime: new(base + 6_000_100)},
			),
		)},
		{name: "long gap", batch: ioCut(Disk, 11, darwin, disks(20, 60, 9_000_000)...)},
		{name: "recovered", batch: ioCut(Disk, 12, darwin, disks(21, 61, 9_500_000)...)},
		{name: "stale clock", batch: ioCut(Disk, 12, darwin, disks(22, 62, 9_600_000)...)},
		{name: "after stale", batch: ioCut(Disk, 13, darwin, disks(25, 65, 9_700_000)...)},
		{name: "incomplete enumeration", batch: ioCut(Disk, 14, mutateEach(func(b *v1.Batch) {
			b.Metadata.EnumerationComplete = new(false)
		}), disks(26, 66, 9_800_000)...)},
		{name: "after incomplete", batch: ioCut(Disk, 15, darwin, disks(27, 67, 9_900_000)...)},
		{name: "timing disappears", batch: ioCut(Disk, 16, darwin,
			diskRecord(&diskSpec{name: "disk0", read: base + 28, write: base + 56, reads: 28, writes: 56}),
			diskRecord(&diskSpec{name: "disk1", read: base + 68, write: base + 68, reads: 68, writes: 68}))},
		{name: "timing returns", batch: ioCut(Disk, 17, darwin, disks(29, 69, 10_000_000)...)},
		{name: "truncated by cursor", batch: ioCut(Disk, 18, mutateEach(func(b *v1.Batch) {
			b.NextCursor = "next"
		}), disks(30, 70, 10_100_000)...)},
		{name: "empty", batch: ioCut(Disk, 19, darwin)},
		{name: "after empty", batch: ioCut(Disk, 20, darwin, disks(31, 71, 10_200_000)...)},
		{name: "id differs from name", batch: ioCut(Disk, 21, darwin,
			diskRecord(&diskSpec{name: "disk0", id: "other", read: base + 32}),
			diskRecord(&diskSpec{name: "disk1", read: base + 72, write: base + 72, reads: 72, writes: 72}))},
		{name: "duplicate name", batch: ioCut(Disk, 22, darwin, disks(33, 73, 1)[0], disks(33, 73, 1)[0])},
		{name: "other boot", batch: ioCut(Disk, 23, mutateEach(func(b *v1.Batch) { b.Metadata.BootId = "other" }),
			disks(34, 74, 10_300_000)...)},
		{name: "start kind missing", batch: ioCut(Disk, 24, mutateEach(func(b *v1.Batch) {
			b.Kind = v1.EventKind_SNAPSHOT
		}), disks(34, 74, 10_300_000)...)},
		{
			name:     "other instance",
			instance: "someone-else",
			batch:    ioCut(Disk, 25, darwin, disks(34, 74, 10_300_000)...),
		},
		{name: "doubled cadence", cadence: 4000, batch: ioCut(Disk, 26, darwin, disks(35, 75, 10_400_000)...)},
		{name: "wide capture uncertainty", batch: ioCut(Disk, 27, mutateEach(func(b *v1.Batch) {
			b.CollectionEndMonotonicNs = b.GetCollectionStartMonotonicNs() + uint64(900*time.Millisecond)
		}), disks(36, 76, 10_500_000)...)},
		{name: "after uncertainty", batch: ioCut(Disk, 29, darwin, disks(37, 77, 10_600_000)...)},
		{name: "lost batch", batch: ioCut(Disk, 30, mutateEach(func(b *v1.Batch) { b.Lost = 1 }), disks(38, 78, 1)...)},
		{name: "no observed time", batch: ioCut(Disk, 31, mutateEach(func(b *v1.Batch) {
			b.Metadata.ObservedUnixNano = 0
		}), disks(38, 78, 1)...)},
	}
	runIOSequence(t, "io_darwin_disk", Disk, steps)
}

func TestCharacterizeLinuxDiskSequence(t *testing.T) {
	t.Parallel()
	linux := func(b *v1.Batch) {
		b.Metadata.Namespace, b.Metadata.Source = "mnt:[4026531841]", linuxCollector
		b.IoPressure = &v1.Pressure{
			Some: &v1.PressureLine{Avg10: 1.5, Avg60: 2, Avg300: 3, TotalUs: 99},
			Full: &v1.PressureLine{Avg10: 101},
		}
	}
	timing := v1.DiskTimingSource_DISK_TIMING_SOURCE_LINUX_DISKSTATS
	rec := func(name string, n, rt uint64, inFlight *uint64) *v1.Record {
		return diskRecord(&diskSpec{name: name, read: 512 * n, write: 1024 * n, reads: n, writes: 2 * n,
			source: timing, readTime: new(rt), writeTime: new(2 * rt), inFlight: inFlight})
	}
	steps := []ioStep{
		{
			name: "first",
			batch: ioCut(
				Disk,
				0,
				linux,
				rec("vda", 10, 1_000_000, new(uint64(3))),
				rec("nvme0n1p1", 5, 2_000_000, new(uint64(maxSafeInt+1))),
				rec("bad name/slash", 1, 1, nil),
				rec("..", 1, 1, nil),
			),
		},
		{
			name: "normal",
			batch: ioCut(
				Disk,
				1,
				linux,
				rec("vda", 14, 4_000_000, new(uint64(0))),
				rec("nvme0n1p1", 9, 6_000_000, nil),
			),
		},
		{
			name:  "reset",
			batch: ioCut(Disk, 2, linux, rec("vda", 3, 4_000_001, new(uint64(1))), rec("nvme0n1p1", 9, 6_000_000, nil)),
		},
		{
			name:  "idle",
			batch: ioCut(Disk, 3, linux, rec("vda", 3, 4_000_001, new(uint64(1))), rec("nvme0n1p1", 9, 6_000_000, nil)),
		},
		{name: "timing source wrong for os", batch: ioCut(Disk, 4, linux,
			diskRecord(&diskSpec{
				name:      "vda",
				read:      512 * 3,
				write:     1024 * 3,
				reads:     3,
				writes:    6,
				source:    v1.DiskTimingSource_DISK_TIMING_SOURCE_DARWIN_IOKIT,
				readTime:  new(uint64(1)),
				writeTime: new(uint64(1)),
			}),
			rec("nvme0n1p1", 9, 6_000_000, nil))},
		{name: "incomplete", batch: ioCut(Disk, 5, func(b *v1.Batch) {
			linux(b)
			b.Metadata.EnumerationComplete = new(false)
		}, rec("vda", 4, 4_100_000, nil), rec("nvme0n1p1", 10, 6_100_000, nil))},
		{
			name:  "after incomplete",
			batch: ioCut(Disk, 6, linux, rec("vda", 5, 4_200_000, nil), rec("nvme0n1p1", 11, 6_200_000, nil)),
		},
		{name: "sync state synchronized no pressure", batch: ioCut(Disk, 7, func(b *v1.Batch) {
			linux(b)
			b.IoPressure = nil
			b.SyncState, b.Metadata.Partial = v1.SyncState_SYNCHRONIZED, false
		}, rec("vda", 6, 4_300_000, nil), rec("nvme0n1p1", 12, 6_300_000, nil))},
		{name: "stale clock with pressure", batch: ioCut(Disk, 7, linux, rec("vda", 7, 4_400_000, nil))},
		{name: "partial state", batch: ioCut(Disk, 8, func(b *v1.Batch) {
			linux(b)
			b.SyncState = v1.SyncState_PARTIAL
		}, rec("vda", 8, 4_500_000, nil), rec("nvme0n1p1", 13, 6_400_000, nil))},
		{name: "other namespace", batch: ioCut(Disk, 9, func(b *v1.Batch) {
			linux(b)
			b.Metadata.Namespace = "mnt:[2]"
		}, rec("vda", 9, 4_600_000, nil))},
		{name: "other collector", batch: ioCut(Disk, 10, func(b *v1.Batch) {
			linux(b)
			b.Metadata.Source = "darwin:iokit"
		}, rec("vda", 9, 4_600_000, nil))},
	}
	runIOSequence(t, "io_linux_disk", Disk, steps)
}

type ifaceSpec struct {
	index     uint32
	name      string
	namespace string
	rx, tx    uint64
	rxp, txp  uint64
	health    [4]*uint64
	counters  *bool
}

func ifaceRecord(s *ifaceSpec) *v1.Record {
	r := testInterface(s.index, s.name, s.rx, s.tx)
	n := r.GetInterface()
	if s.namespace != "" {
		n.Namespace = s.namespace
	}
	n.RxPackets, n.TxPackets = s.rxp, s.txp
	n.RxErrors, n.TxErrors, n.RxDrops, n.TxDrops = s.health[0], s.health[1], s.health[2], s.health[3]
	n.CountersAvailable = s.counters
	return r
}

func TestCharacterizeDarwinNetworkSequence(t *testing.T) {
	t.Parallel()
	const base = uint64(1 << 55)
	h := func(a, b, c, d uint64) [4]*uint64 {
		return [4]*uint64{new(a), new(b), new(c), new(d)}
	}
	eth := func(n uint64, health [4]*uint64) *v1.Record {
		return ifaceRecord(
			&ifaceSpec{index: 4, name: "en0", rx: base + n, tx: base + 2*n, rxp: n, txp: 2 * n, health: health},
		)
	}
	lo := func(n uint64) *v1.Record {
		return ifaceRecord(&ifaceSpec{index: 1, name: "lo0", rx: base + n, tx: base + n, rxp: n, txp: n})
	}
	steps := []ioStep{
		{name: "first", batch: ioCut(Network, 0, nil, eth(10, h(1, 2, 3, 4)), lo(5),
			ifaceRecord(&ifaceSpec{index: 0, name: "en9"}),
			ifaceRecord(&ifaceSpec{index: 9, name: "bad name"}),
			ifaceRecord(&ifaceSpec{index: 5, name: "en5", namespace: "other"}))},
		{name: "normal", batch: ioCut(Network, 1, nil, eth(20, h(1, 4, 3, 9)), lo(7))},
		{name: "health counter reset", batch: ioCut(Network, 2, nil, eth(30, h(0, 4, 3, 9)), lo(9))},
		{name: "health unsafe", batch: ioCut(Network, 3, nil, eth(31, h(maxSafeInt+1, 4, 3, 9)), lo(10))},
		{name: "health absent", batch: ioCut(Network, 4, nil, eth(32, [4]*uint64{}), lo(11))},
		{name: "count reset", batch: ioCut(Network, 5, nil, eth(1, h(1, 1, 1, 1)), lo(12))},
		{name: "index replaced", batch: ioCut(Network, 6, nil,
			ifaceRecord(&ifaceSpec{index: 5, name: "en0", rx: base, tx: base}), lo(13))},
		{name: "partial portable", batch: ioCut(Network, 7, func(b *v1.Batch) {
			b.Metadata.Partial, b.SyncState = true, v1.SyncState_PARTIAL
		}, lo(14))},
		{name: "after partial", batch: ioCut(Network, 8, nil, lo(15))},
		{name: "enumeration explicitly incomplete", batch: ioCut(Network, 9, func(b *v1.Batch) {
			b.Metadata.EnumerationComplete = new(false)
		}, lo(16))},
		{name: "after incomplete", batch: ioCut(Network, 10, nil, lo(17))},
		{name: "enumeration explicitly complete under partial", batch: ioCut(Network, 11, func(b *v1.Batch) {
			b.Metadata.EnumerationComplete, b.Metadata.Partial = new(true), true
		}, lo(18))},
		{name: "too long", batch: ioCut(Network, 20, nil, lo(19))},
		{name: "recover", batch: ioCut(Network, 21, nil, lo(20))},
		{
			name:  "duplicate index",
			batch: ioCut(Network, 22, nil, lo(21), ifaceRecord(&ifaceSpec{index: 1, name: "lo1"})),
		},
		{name: "same index and name twice", batch: ioCut(Network, 23, nil, lo(21), lo(21))},
		{
			name:  "other namespace in batch",
			batch: ioCut(Network, 24, func(b *v1.Batch) { b.Metadata.Namespace = "other" }, lo(22)),
		},
		{
			name:  "other generation",
			batch: ioCut(Network, 25, func(b *v1.Batch) { b.SourceGeneration = "other" }, lo(22)),
		},
		{name: "empty", batch: ioCut(Network, 26, nil)},
		{
			name:  "wide index",
			batch: ioCut(Network, 27, nil, ifaceRecord(&ifaceSpec{index: 70000, name: "en70000"}), lo(23)),
		},
	}
	runIOSequence(t, "io_darwin_network", Network, steps)
}

func TestCharacterizeLinuxNetworkSequence(t *testing.T) {
	t.Parallel()
	const ns = "net:[4026531840]"
	linux := func(b *v1.Batch) {
		b.Metadata.Namespace, b.Metadata.Source = ns, "linux/netlink"
		b.Metadata.Partial, b.Metadata.EnumerationComplete, b.SyncState = true, new(true), v1.SyncState_PARTIAL
	}
	yes, no := new(true), new(false)
	rec := func(index uint32, name string, n uint64, counters *bool) *v1.Record {
		return ifaceRecord(&ifaceSpec{index: index, name: name, namespace: ns, rx: 100 * n, tx: 200 * n, rxp: n, txp: n,
			counters: counters, health: [4]*uint64{new(n), nil, new(n), nil}})
	}
	steps := []ioStep{
		{
			name: "first",
			batch: ioCut(
				Network,
				0,
				linux,
				rec(1, "lo", 1, yes),
				rec(2, "eth0", 2, yes),
				rec(65_537, "eth0.100", 3, yes),
			),
		},
		{
			name: "one link unavailable",
			batch: ioCut(
				Network,
				1,
				linux,
				rec(1, "lo", 2, yes),
				rec(2, "eth0", 3, no),
				rec(65_537, "eth0.100", 4, yes),
			),
		},
		{
			name: "recovered",
			batch: ioCut(
				Network,
				2,
				linux,
				rec(1, "lo", 3, yes),
				rec(2, "eth0", 4, yes),
				rec(65_537, "eth0.100", 5, yes),
			),
		},
		{
			name: "after recovered",
			batch: ioCut(
				Network,
				3,
				linux,
				rec(1, "lo", 4, yes),
				rec(2, "eth0", 5, yes),
				rec(65_537, "eth0.100", 6, yes),
			),
		},
		{
			name:  "counter presence absent",
			batch: ioCut(Network, 4, linux, rec(1, "lo", 5, nil), rec(2, "eth0", 6, yes)),
		},
		{name: "reset", batch: ioCut(Network, 5, linux, rec(1, "lo", 1, yes), rec(2, "eth0", 7, yes))},
		{name: "incomplete enumeration", batch: ioCut(Network, 6, func(b *v1.Batch) {
			linux(b)
			b.Metadata.EnumerationComplete = new(false)
		}, rec(1, "lo", 2, yes), rec(2, "eth0", 8, yes))},
		{name: "after incomplete", batch: ioCut(Network, 7, linux, rec(1, "lo", 3, yes), rec(2, "eth0", 9, yes))},
		{
			name: "invalid linux names",
			batch: ioCut(Network, 8, linux, rec(1, "lo", 4, yes), rec(2, "a-very-long-name-over", 9, yes),
				rec(3, "bad name", 1, yes), rec(4, "", 1, yes)),
		},
		{name: "foreign namespace link", batch: ioCut(Network, 9, linux, rec(1, "lo", 5, yes),
			ifaceRecord(&ifaceSpec{index: 2, name: "eth0", namespace: "net:[2]", rx: 1}))},
		{name: "foreign batch namespace", batch: ioCut(Network, 10, func(b *v1.Batch) {
			linux(b)
			b.Metadata.Namespace = "net:[2]"
		}, rec(1, "lo", 6, yes))},
	}
	runIOSequence(t, "io_linux_network", Network, steps)
}
