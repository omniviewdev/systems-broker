package observation

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	linuxDiskNameBytes      = 48 // Longest accepted /sys/block name.
	linuxInterfaceNameBytes = 15 // IFNAMSIZ minus the terminator.
	ioElapsedCadences       = 3  // Sample gaps beyond this many cadences break a rate.
	ioElapsedFloor          = 5 * time.Second
)

const maxIODevices = 256

type ioFrame struct {
	Epoch          string              `json:"epoch"`
	Sequence       int64               `json:"sequence"`
	SampledAtMs    int64               `json:"sampledAtMs"`
	IntervalMs     int32               `json:"intervalMs"`
	Partial        bool                `json:"partial"`
	Truncated      bool                `json:"truncated"`
	Demand         Demand              `json:"demand"`
	Devices        []ioDevice          `json:"devices"`
	IOPressure     *pressure           `json:"ioPressure,omitempty"`
	Capabilities   *CapabilitySnapshot `json:"capabilities,omitempty"`
	counterPartial bool
}

type ioDevice struct {
	ID                   string           `json:"id"`
	Name                 string           `json:"name"`
	FirstBytesPerSecond  *float64         `json:"firstBytesPerSecond"`
	SecondBytesPerSecond *float64         `json:"secondBytesPerSecond"`
	FirstCountPerSecond  *float64         `json:"firstCountPerSecond,omitempty"`
	SecondCountPerSecond *float64         `json:"secondCountPerSecond,omitempty"`
	Warming              bool             `json:"warming,omitempty"`
	Details              *ioDeviceDetails `json:"details,omitempty"`
	Timing               *diskTiming      `json:"timing,omitempty"`
	Health               *networkHealth   `json:"health,omitempty"`
}

type diskTiming struct {
	Source   string   `json:"source"`
	ReadMs   *float64 `json:"readMs,omitempty"`
	WriteMs  *float64 `json:"writeMs,omitempty"`
	InFlight *uint64  `json:"inFlight,omitempty"`
}

type diskTimingCounters struct {
	source          v1.DiskTimingSource
	readNS, writeNS *uint64
}

func readDiskTiming(d *v1.Disk, linux bool) (diskTimingCounters, *diskTiming) {
	c := diskTimingCounters{source: d.GetTimingSource(), readNS: d.ReadTimeNs, writeNS: d.WriteTimeNs}
	switch {
	case linux && c.source == v1.DiskTimingSource_DISK_TIMING_SOURCE_LINUX_DISKSTATS:
		timing := &diskTiming{Source: "linuxDiskstats"}
		if d.GetInFlight() <= maxSafeInt {
			timing.InFlight = d.InFlight
		}
		return c, timing
	case !linux && c.source == v1.DiskTimingSource_DISK_TIMING_SOURCE_DARWIN_IOKIT:
		return c, &diskTiming{Source: "darwinIOKit"}
	default:
		return diskTimingCounters{}, nil
	}
}

func (c diskTimingCounters) resetSince(old diskTimingCounters) bool {
	return c.source != 0 && old.source != 0 && (c.source != old.source ||
		counterDecreased(c.readNS, old.readNS) || counterDecreased(c.writeNS, old.writeNS))
}

func counterDecreased(current, old *uint64) bool {
	return current != nil && old != nil && *current < *old
}

func meanDiskTime(dst *float64, current, old *uint64, completed uint64) *float64 {
	if completed == 0 || current == nil || old == nil {
		return nil
	}
	*dst = float64(*current-*old) / (float64(completed) * float64(time.Millisecond))
	return dst
}

type ioMetricsClient interface {
	Call(context.Context, *v1.Request) (*v1.Batch, error)
	InstanceID() string
}

// Keys are scoped native names and indices, not arbitrary broker IDs. A
// same-key replacement without disappearance, rename, or counter decrease
// cannot be detected when the native collector has no device incarnation.
type ioKey struct {
	index uint32 // Zero for disks; interfaces always have a positive index.
	name  string
}

func (k ioKey) compare(other ioKey) int {
	if k.index == 0 && other.index == 0 {
		return cmp.Compare(k.name, other.name)
	}
	return cmp.Compare(k.index, other.index)
}

func (k ioKey) id(sequence int64, lane int) string {
	lifetime := strconv.FormatInt(sequence, 10)
	if k.index == 0 {
		return "disk:" + strconv.Itoa(lane) + ":" + lifetime
	}
	return "net:" + strconv.FormatUint(uint64(k.index), 10) + ":" + lifetime
}

type ioPoint struct {
	key                     ioKey
	id                      string
	first, second           uint64
	firstCount, secondCount uint64
	diskTiming              diskTimingCounters
	networkHealth           networkHealthCounters
	known                   bool
}

type captureWindow struct {
	start, end uint64
}

// Native captures are timestamped by the broker's monotonic clock. Do not
// derive intervals from the viewer's receipt time or either host's wall clock.
func capture(b *v1.Batch) captureWindow {
	start, end := b.GetCollectionStartMonotonicNs(), b.GetCollectionEndMonotonicNs()
	if start == 0 || end < start || end-start > uint64(scanTimeout) {
		return captureWindow{}
	}
	return captureWindow{start: start, end: end}
}

type ioSampler struct {
	client   ioMetricsClient
	demand   Demand
	source   hostSource
	sequence int64
	life     context.Context
	clock    captureWindow
	usable   bool
	devices  []ioPoint
	scratch  []ioPoint
	details  *ioEnrichment
	owner    *Sampler
}

func (s *ioSampler) sample(ctx context.Context, cadence int32) ([]byte, error) {
	base, _ := ioOperations(s.demand)
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	var capSnapshot *CapabilitySnapshot
	if s.owner != nil && ctx.Err() == nil {
		capSnapshot = s.owner.capabilitySnapshot(scanCtx, s.demand)
	}
	batch, err := s.client.Call(scanCtx, base.counterRequest(false))
	var f ioFrame
	if err != nil {
		if capSnapshot == nil || !recoverableObservationError(err) || scanCtx.Err() != nil || s.sequence == maxSafeInt {
			return nil, err
		}
		failed := capabilityOutcome(base.id, false, err)
		s.owner.updateCapability(capSnapshot, &failed)
		s.sequence++
		s.usable, s.devices = false, s.devices[:0]
		s.clearDetails(capSnapshot, s.sequence)
		f = ioFrame{Epoch: s.client.InstanceID(), Sequence: s.sequence, SampledAtMs: time.Now().UnixMilli(),
			IntervalMs: cadence, Partial: true, Demand: s.demand, Devices: []ioDevice{}}
	} else {
		f, err = s.project(s.client.InstanceID(), batch, cadence)
		if err != nil {
			return nil, err
		}
		if capSnapshot != nil {
			counters := capabilityOutcome(base.id, f.counterPartial, nil)
			s.owner.updateCapability(capSnapshot, &counters)
		}
		if s.details != nil {
			evidence := s.details.add(s.life, s, &f, time.Now())
			if capSnapshot != nil && evidence.ID != "" {
				s.owner.updateCapability(capSnapshot, &evidence)
			}
		}
	}
	f.Capabilities = capSnapshot
	data, err := json.Marshal(f)
	if len(data) > maxFrameBytes {
		return nil, errCut
	}
	return data, err
}

func diskKey(r *v1.Record) ioKey { return ioKey{name: r.GetDisk().GetName()} }

func interfaceKey(r *v1.Record) ioKey {
	i := r.GetInterface()
	return ioKey{index: i.GetIndex(), name: i.GetName()}
}

func diskName(name string) bool {
	number, ok := strings.CutPrefix(name, "disk")
	if !ok || len(number) == 0 || len(number) > 10 || (len(number) > 1 && number[0] == '0') {
		return false
	}
	for i := range len(number) {
		if number[i] < '0' || number[i] > '9' {
			return false
		}
	}
	return true
}

func interfaceName(name string) bool {
	if len(name) == 0 || len(name) > 15 { // Darwin IFNAMSIZ includes the NUL.
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
			(i == 0 || (c < '0' || c > '9') && c != '_' && c != '-') {
			return false
		}
	}
	return true
}

func linuxDeviceName(name string, limit int) bool {
	if name == "" || len(name) > limit || name == "." || name == ".." {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
			(c < '0' || c > '9') && strings.IndexByte("_.!+@~-", c) < 0 {
			return false
		}
	}
	return true
}

func (s *ioSampler) project(instance string, batch *v1.Batch, cadence int32) (ioFrame, error) {
	m := batch.GetMetadata()
	route := sampleSource(batch)
	sampledAt := m.GetObservedUnixNano() / int64(time.Millisecond)
	state := batch.GetSyncState()
	if !route.valid(instance, batch) || sampledAt <= 0 || batch.GetKind() != v1.EventKind_SNAPSHOT_START ||
		s.sequence == maxSafeInt || s.source != (hostSource{}) && s.source != route {
		return ioFrame{}, errCut
	}

	nativePartial := m.GetPartial() || state == v1.SyncState_PARTIAL
	// A partial enumeration may contain retained rows from an older cut.
	keyOf, coverage := diskKey, m.GetEnumerationComplete()
	linux := strings.HasPrefix(route.collector, "linux:")
	if s.demand == Network {
		keyOf = interfaceKey
		linux = route.collector == "linux/netlink"
		if !linux {
			// The portable network collector lacks per-link presence bits.
			coverage = !nativePartial && (m.EnumerationComplete == nil || coverage)
		}
	}

	clock := capture(batch)
	fresh := clock.start != 0 && clock.start > s.clock.start && clock.start >= s.clock.end
	usable := coverage && fresh
	var elapsed time.Duration
	if usable && s.usable {
		elapsed = ioElapsed(s.clock, clock, cadence)
	}

	// This response belongs to this sampler. Sort the first page, not another
	// collection for a continuation. Never spread one credit over two cuts.
	records := batch.GetRecords()
	slices.SortFunc(records, func(a, b *v1.Record) int { return keyOf(a).compare(keyOf(b)) })
	truncated := len(records) > maxIODevices || batch.GetNextCursor() != ""
	records = records[:min(len(records), maxIODevices)]
	counterPartial := nativePartial || !coverage || truncated
	out := ioFrame{Epoch: route.instance, Sequence: s.sequence + 1, SampledAtMs: sampledAt,
		IntervalMs: cadence, Partial: counterPartial || !usable, Truncated: truncated, counterPartial: counterPartial,
		Demand: s.demand, Devices: make([]ioDevice, 0, len(records))}
	if s.demand == Disk && linux && fresh {
		out.IOPressure = projectPressure(batch.GetIoPressure())
	}
	current := slices.Grow(s.scratch[:0], len(records))
	previous := s.devices
	var rates [][6]float64
	for i, r := range records {
		k := keyOf(r)
		if i > 0 && k != (ioKey{}) && k.compare(keyOf(records[i-1])) == 0 {
			return ioFrame{}, errCut
		}
		p := ioPoint{key: k, known: usable}
		device := ioDevice{Name: k.name}
		if s.demand == Disk {
			d := r.GetDisk()
			validName := diskName(k.name)
			if linux {
				validName = linuxDeviceName(k.name, linuxDiskNameBytes)
			}
			if !validName || r.GetId() != k.name {
				out.Partial, out.counterPartial = true, true
				continue
			}
			// The collectors already convert native sectors to bytes.
			p.first, p.second = d.GetReadBytes(), d.GetWriteBytes()
			p.firstCount, p.secondCount = d.GetReads(), d.GetWrites()
			if p.known {
				p.diskTiming, device.Timing = readDiskTiming(d, linux)
			}
		} else {
			n := r.GetInterface()
			validName := k.index <= math.MaxUint16 && interfaceName(k.name)
			if linux {
				validName = linuxDeviceName(k.name, linuxInterfaceNameBytes)
				if !n.GetCountersAvailable() {
					p.known = false
					out.counterPartial = true
				}
			}
			if k.index == 0 || !validName || n.GetNamespace() != route.namespace {
				out.Partial, out.counterPartial = true, true
				continue
			}
			p.first, p.second = n.GetRxBytes(), n.GetTxBytes()
			p.firstCount, p.secondCount = n.GetRxPackets(), n.GetTxPackets()
			if usable {
				p.networkHealth, device.Health = readNetworkHealth(n)
			}
		}
		out.Partial = out.Partial || !p.known
		for len(previous) != 0 && previous[0].key.compare(k) < 0 {
			previous = previous[1:]
		}
		if len(previous) != 0 && previous[0].key == k {
			old := previous[0]
			if !p.known || !old.known || (p.first >= old.first && p.second >= old.second &&
				p.firstCount >= old.firstCount && p.secondCount >= old.secondCount && !p.diskTiming.resetSince(old.diskTiming)) {
				p.id = old.id
				if elapsed > 0 && p.known && old.known {
					if rates == nil {
						rates = make([][6]float64, len(records))
					}
					rate := &rates[i]
					// Subtract integers before converting even large lifetime counters.
					seconds := elapsed.Seconds()
					rate[0] = float64(p.first-old.first) / seconds
					rate[1] = float64(p.second-old.second) / seconds
					firstCount, secondCount := p.firstCount-old.firstCount, p.secondCount-old.secondCount
					rate[2] = float64(firstCount) / seconds
					rate[3] = float64(secondCount) / seconds
					device.FirstBytesPerSecond, device.SecondBytesPerSecond = &rate[0], &rate[1]
					device.FirstCountPerSecond, device.SecondCountPerSecond = &rate[2], &rate[3]
					if device.Timing != nil && p.diskTiming.source == old.diskTiming.source {
						device.Timing.ReadMs = meanDiskTime(
							&rate[4],
							p.diskTiming.readNS,
							old.diskTiming.readNS,
							firstCount,
						)
						device.Timing.WriteMs = meanDiskTime(
							&rate[5],
							p.diskTiming.writeNS,
							old.diskTiming.writeNS,
							secondCount,
						)
					}
					device.Health.compare(p.networkHealth, old.networkHealth)
				}
			}
		}
		if p.id == "" {
			p.id = k.id(out.Sequence, i)
		}
		device.ID = p.id
		device.Warming = p.known && device.FirstBytesPerSecond == nil
		current = append(current, p)
		out.Devices = append(out.Devices, device)
	}

	out.Partial = out.Partial || len(out.Devices) == 0
	s.devices, s.scratch = current, s.devices
	if fresh {
		s.clock = clock
	}
	s.source, s.sequence, s.usable = route, out.Sequence, usable
	return out, nil
}

func ioElapsed(previous, current captureWindow, cadence int32) time.Duration {
	elapsed := current.start - previous.start
	if elapsed > math.MaxInt64 ||
		elapsed > uint64(max(ioElapsedCadences*time.Duration(cadence)*time.Millisecond, ioElapsedFloor)) ||
		max(previous.end-previous.start, current.end-current.start) > elapsed/4 {
		return 0
	}
	return time.Duration(elapsed) // elapsed <= math.MaxInt64 was checked above.
}
