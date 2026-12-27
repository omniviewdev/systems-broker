package observation

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// scriptedBroker answers each probe according to a mode that the scenario changes between steps.
type scriptedBroker struct {
	mu    sync.Mutex
	modes map[string]string
	calls map[string]int
	tick  atomic.Int64
}

func newScriptedBroker() *scriptedBroker {
	return &scriptedBroker{modes: map[string]string{}, calls: map[string]int{}}
}

func (b *scriptedBroker) count(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls[key]++
}

func (b *scriptedBroker) callCounts() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.calls)
}

func (b *scriptedBroker) set(modes map[string]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.Copy(b.modes, modes)
}

func (b *scriptedBroker) mode(probe string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.modes[probe]
}

func scriptedFailure(mode string) error {
	switch mode {
	case "denied":
		return extension.Status(v1.Code_PERMISSION_DENIED, "denied")
	case "internal":
		return extension.Status(v1.Code_INTERNAL, "internal")
	case "unsupported":
		return extension.Status(v1.Code_UNSUPPORTED, "unsupported")
	case "invalid":
		return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid")
	default:
		return nil
	}
}

func (b *scriptedBroker) handle(_ context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
	if q.GetCapabilityDeclaration() {
		b.count("declare:" + q.GetId())
		return testCapabilityDeclaration(q, emit)
	}
	probe := q.GetProbe()
	b.count(probe)
	mode := b.mode(probe)
	if err := scriptedFailure(mode); err != nil {
		return err
	}
	var at time.Duration
	if probe != devicedetails.DiskProbe && probe != devicedetails.NetworkProbe {
		at = time.Duration(b.tick.Add(1)) * time.Second
	}
	switch probe {
	case "host.metrics":
		return emit(b.hostBatch(mode, at))
	case "processes":
		return b.emitProcesses(mode, at, emit)
	case diskIOProbe:
		return emit(b.ioBatch(Disk, mode, at))
	case networkIOProbe:
		return emit(b.ioBatch(Network, mode, at))
	case devicedetails.DiskProbe:
		return emit(b.detailBatch(Disk, mode))
	case devicedetails.NetworkProbe:
		return emit(b.detailBatch(Network, mode))
	default:
		return extension.Status(v1.Code_INVALID_ARGUMENT, "unrequested probe %s", probe)
	}
}

func (b *scriptedBroker) hostBatch(mode string, at time.Duration) *v1.Batch {
	aggregate := &v1.CPU{Index: math.MaxUint32, UserNs: uint64(at), IdleNs: uint64(at) * 3}
	batch := hostMetricsCut(int(at/time.Second), &v1.CPU{Index: 0, UserNs: uint64(at)}, aggregate)
	batch.InstanceId = ioTestInstance
	h := batch.GetRecords()[0].GetHost()
	h.Os = "linux"
	h.MemorySomeStallUs, h.MemoryFullStallUs = new(uint64(at)), new(uint64(at))
	h.SwapInBytes, h.SwapOutBytes = new(uint64(at)), new(uint64(at))
	h.CpuPressure = &v1.Pressure{Some: &v1.PressureLine{}}
	switch mode {
	case "norecord":
		batch.Records = nil
	case "othergeneration":
		batch.SourceGeneration = "other"
	case "partial":
		h.SwapInBytes, h.MemoryFullStallUs, h.Load1 = nil, nil, nil
		batch.Metadata.EnumerationComplete = new(false)
	case "darwin":
		h.Os, h.MemoryPressureLevel = "darwin", new(v1.MemoryPressureLevel_MEMORY_PRESSURE_LEVEL_WARNING)
	case "noclock":
		batch.CollectionStartMonotonicNs = 0
	}
	return batch
}

func (b *scriptedBroker) emitProcesses(mode string, at time.Duration, emit func(*v1.Batch) error) error {
	batch := testIOBatch(Process, at)
	batch.Metadata.EnumerationComplete = new(mode != "partial")
	if err := emit(batch); err != nil {
		return err
	}
	meta := batch.GetMetadata()
	ref := &v1.ProcessRef{HostId: meta.GetHostId(), BootId: meta.GetBootId(), Namespace: meta.GetNamespace(),
		Pid: 37, StartToken: testSelectionBirth}
	batch.Kind = v1.EventKind_SNAPSHOT
	batch.Records = []*v1.Record{{Id: "opaque", Value: &v1.Record_Process{Process: &v1.Process{
		Ref: ref, Name: "process", State: "running", UserId: "1000", RssBytes: new(uint64(1)),
		Threads: new(uint32(1)), CpuUserNs: new(uint64(0)), CpuSystemNs: new(uint64(0)),
	}}}}
	if err := emit(batch); err != nil {
		return err
	}
	batch.Kind, batch.Records = v1.EventKind_SNAPSHOT_END, nil
	return emit(batch)
}

func (b *scriptedBroker) ioBatch(demand Demand, mode string, at time.Duration) *v1.Batch {
	var records []*v1.Record
	n := uint64(at / time.Second)
	switch {
	case mode == "empty":
	case demand == Disk:
		records = []*v1.Record{testDisk("disk0", 100*n, 100*n), testDisk("disk1", 50*n, 50*n)}
	default:
		records = []*v1.Record{testInterface(2, "en0", 100*n, 100*n), testInterface(3, "en1", 50*n, 50*n)}
	}
	batch := testIOBatch(demand, at, records...)
	switch {
	case mode != "partial":
		batch.Metadata.Partial, batch.SyncState = false, v1.SyncState_SYNCHRONIZED
	case demand == Disk:
		batch.Metadata.EnumerationComplete = new(false)
	default:
		batch.Metadata.Partial, batch.SyncState = true, v1.SyncState_PARTIAL
	}
	if mode == "othergeneration" {
		batch.SourceGeneration = "other"
	}
	return batch
}

func (b *scriptedBroker) detailBatch(demand Demand, mode string) *v1.Batch {
	var records []*v1.Record
	source := devicedetails.NetworkProbe
	if demand == Disk {
		source = devicedetails.DiskProbe
		records = []*v1.Record{
			diskDetailFixture(&v1.DiskDetails{Name: "disk0", Volumes: []*v1.DiskVolume{{Mount: "/a"}}}),
			diskDetailFixture(&v1.DiskDetails{Name: "disk1", Volumes: []*v1.DiskVolume{{Mount: "/b"}}}),
		}
	} else {
		records = []*v1.Record{
			interfaceDetailFixture(2, "en0", v1.InterfaceKind_INTERFACE_KIND_WIFI),
			interfaceDetailFixture(3, "en1", v1.InterfaceKind_INTERFACE_KIND_ETHERNET),
		}
	}
	switch mode {
	case "partial":
		records = records[:1]
	case "empty":
		records = nil
	}
	batch := detailFixtureBatch(records...)
	batch.Metadata.Source = source
	if mode == "stale" {
		batch.CollectionStartMonotonicNs = 1
	}
	return batch
}

type capabilityStep struct {
	name    string
	modes   map[string]string
	demand  Demand
	recheck bool
	sample  bool
}

type capabilityStepResult struct {
	Step     string
	Err      string
	Snapshot *CapabilitySnapshot
	Frame    *CapabilitySnapshot
	Sampled  map[string]any
	Calls    map[string]int
}

// decodeCapabilityStep reads the capability evidence of a snapshot or sampled frame, naming its epoch stably.
// stableFrameFields decodes a frame without the fields that follow the wall clock or repeat the capability evidence.
func stableFrameFields(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "capabilities")
	delete(fields, "sampledAtMs")
	if host, ok := fields["host"].(map[string]any); ok {
		delete(host, "sampledAtMs")
	}
	return fields
}

func decodeCapabilityStep(t *testing.T, name string, data []byte, err error, sampled bool) capabilityStepResult {
	t.Helper()
	result := capabilityStepResult{Step: name}
	switch {
	case err != nil:
		result.Err = err.Error()
		return result
	case sampled:
		var f struct {
			Capabilities *CapabilitySnapshot `json:"capabilities"`
		}
		if unmarshalErr := json.Unmarshal(data, &f); unmarshalErr != nil {
			t.Fatal(unmarshalErr)
		}
		result.Frame = f.Capabilities
		result.Sampled = stableFrameFields(t, data)
	default:
		var snapshot CapabilitySnapshot
		if unmarshalErr := json.Unmarshal(data, &snapshot); unmarshalErr != nil {
			t.Fatal(unmarshalErr)
		}
		result.Snapshot = &snapshot
	}
	for _, snapshot := range []*CapabilitySnapshot{result.Snapshot, result.Frame} {
		if snapshot != nil && snapshot.Epoch != "" {
			snapshot.Epoch = "epoch"
		}
	}
	return result
}

func runCapabilityScenario(
	t *testing.T,
	name string,
	options Options,
	initial map[string]string,
	steps []capabilityStep,
) {
	t.Helper()
	script := newScriptedBroker()
	script.set(initial)
	c := capabilityTestConnection(t, script.handle)
	s := New(t.Context(), c, options)
	t.Cleanup(s.Wait)
	results := make([]capabilityStepResult, 0, len(steps))
	for _, step := range steps {
		script.set(step.modes)
		var data []byte
		var err error
		if step.sample {
			data, err = s.Sample(t.Context(), step.demand, 1000)
		} else {
			data, err = s.Capabilities(t.Context(), step.demand, step.recheck)
		}
		s.Wait() // A metadata request ends before the next step starts.
		result := decodeCapabilityStep(t, step.name, data, err, step.sample)
		result.Calls = script.callCounts()
		results = append(results, result)
	}
	requireGolden(t, name, results)
}

func TestCharacterizeHostCapabilityRecheck(t *testing.T) {
	t.Parallel()
	runCapabilityScenario(t, "capabilities_host", Options{}, map[string]string{"host.metrics": "ok"}, []capabilityStep{
		{name: "declared", demand: Host},
		{name: "recheck ok", demand: Host, recheck: true},
		{name: "recheck partial", demand: Host, recheck: true, modes: map[string]string{"host.metrics": "partial"}},
		{
			name:    "recheck without capture clock",
			demand:  Host,
			recheck: true,
			modes:   map[string]string{"host.metrics": "noclock"},
		},
		{name: "sample", demand: Host, sample: true, modes: map[string]string{"host.metrics": "ok"}},
		{name: "recheck after sample", demand: Host, recheck: true},
		{name: "recheck denied", demand: Host, recheck: true, modes: map[string]string{"host.metrics": "denied"}},
		{name: "recheck internal", demand: Host, recheck: true, modes: map[string]string{"host.metrics": "internal"}},
		{
			name:    "recheck unsupported",
			demand:  Host,
			recheck: true,
			modes:   map[string]string{"host.metrics": "unsupported"},
		},
		{
			name:    "recheck invalid is fatal",
			demand:  Host,
			recheck: true,
			modes:   map[string]string{"host.metrics": "invalid"},
		},
		{
			name:    "recheck without host record",
			demand:  Host,
			recheck: true,
			modes:   map[string]string{"host.metrics": "norecord"},
		},
		{
			name:    "recheck other generation",
			demand:  Host,
			recheck: true,
			modes:   map[string]string{"host.metrics": "othergeneration"},
		},
		{name: "recover darwin os", demand: Host, recheck: true, modes: map[string]string{"host.metrics": "darwin"}},
		{name: "wrong demand", demand: Disk},
		{name: "invalid demand", demand: Demand("nonsense")},
		{name: "sample after recheck", demand: Host, sample: true, modes: map[string]string{"host.metrics": "ok"}},
		{name: "recheck again", demand: Host, recheck: true},
	})
}

func TestCharacterizeHostCapabilityRecheckBeforeSampling(t *testing.T) {
	t.Parallel()
	runCapabilityScenario(
		t,
		"capabilities_host_unsampled",
		Options{},
		map[string]string{"host.metrics": "ok"},
		[]capabilityStep{
			{name: "recheck first", demand: Host, recheck: true},
			{name: "recheck other generation allowed", demand: Host, recheck: true,
				modes: map[string]string{"host.metrics": "othergeneration"}},
			{name: "recheck denied", demand: Host, recheck: true, modes: map[string]string{"host.metrics": "denied"}},
			{name: "recheck ok again", demand: Host, recheck: true, modes: map[string]string{"host.metrics": "ok"}},
			{
				name:    "recheck without record",
				demand:  Host,
				recheck: true,
				modes:   map[string]string{"host.metrics": "norecord"},
			},
		},
	)
}

func TestCharacterizeHostCapabilityRecheckAfterFailedFirstSample(t *testing.T) {
	t.Parallel()
	runCapabilityScenario(t, "capabilities_host_failed_first_sample", Options{},
		map[string]string{"host.metrics": "denied"}, []capabilityStep{
			{name: "sample denied", demand: Host, sample: true},
			{name: "recheck other generation", demand: Host, recheck: true,
				modes: map[string]string{"host.metrics": "othergeneration"}},
			{name: "recheck ok", demand: Host, recheck: true, modes: map[string]string{"host.metrics": "ok"}},
			{name: "sample ok", demand: Host, sample: true},
			{name: "recheck other generation after sample", demand: Host, recheck: true,
				modes: map[string]string{"host.metrics": "othergeneration"}},
		})
}

func TestCharacterizeProcessCapabilityRecheck(t *testing.T) {
	t.Parallel()
	options := Options{ProcessDetail: true, ProcessInventory: true, ProcessListOnly: true}
	runCapabilityScenario(t, "capabilities_process", options, map[string]string{"processes": "ok"}, []capabilityStep{
		{name: "declared", demand: Process},
		{name: "recheck ok", demand: Process, recheck: true},
		{name: "recheck partial", demand: Process, recheck: true, modes: map[string]string{"processes": "partial"}},
		{name: "sample", demand: Process, sample: true, modes: map[string]string{"processes": "ok"}},
		{name: "recheck denied", demand: Process, recheck: true, modes: map[string]string{"processes": "denied"}},
		{
			name:    "recheck invalid is fatal",
			demand:  Process,
			recheck: true,
			modes:   map[string]string{"processes": "invalid"},
		},
		{name: "sample denied", demand: Process, sample: true, modes: map[string]string{"processes": "denied"}},
		{
			name:    "recheck unsupported",
			demand:  Process,
			recheck: true,
			modes:   map[string]string{"processes": "unsupported"},
		},
		{name: "recover", demand: Process, recheck: true, modes: map[string]string{"processes": "ok"}},
		{name: "sample recover", demand: Process, sample: true},
		{name: "wrong demand", demand: Network},
	})
}

func TestCharacterizeProcessStreamWithHost(t *testing.T) {
	t.Parallel()
	runCapabilityScenario(t, "process_stream_with_host", Options{},
		map[string]string{"processes": "ok", "host.metrics": "ok"}, []capabilityStep{
			{name: "first", demand: Process, sample: true},
			{name: "second", demand: Process, sample: true},
			{name: "third", demand: Process, sample: true},
			{name: "host partial", demand: Process, sample: true, modes: map[string]string{"host.metrics": "partial"}},
			{name: "host ok again", demand: Process, sample: true, modes: map[string]string{"host.metrics": "ok"}},
			{name: "host other generation", demand: Process, sample: true,
				modes: map[string]string{"host.metrics": "othergeneration"}},
			{
				name:   "host without record",
				demand: Process,
				sample: true,
				modes:  map[string]string{"host.metrics": "norecord"},
			},
			{name: "host without capture clock", demand: Process, sample: true,
				modes: map[string]string{"host.metrics": "noclock"}},
			{
				name:   "host clock restored",
				demand: Process,
				sample: true,
				modes:  map[string]string{"host.metrics": "ok"},
			},
			{name: "host denied", demand: Process, sample: true, modes: map[string]string{"host.metrics": "denied"}},
			{name: "host restored", demand: Process, sample: true, modes: map[string]string{"host.metrics": "ok"}},
			{
				name:   "list denied recovers",
				demand: Process,
				sample: true,
				modes:  map[string]string{"processes": "denied"},
			},
			{
				name:   "list restored warms CPU",
				demand: Process,
				sample: true,
				modes:  map[string]string{"processes": "ok"},
			},
			{name: "list partial", demand: Process, sample: true, modes: map[string]string{"processes": "partial"}},
			{
				name:   "list invalid is fatal",
				demand: Process,
				sample: true,
				modes:  map[string]string{"processes": "invalid"},
			},
			{name: "host darwin", demand: Process, sample: true,
				modes: map[string]string{"processes": "ok", "host.metrics": "darwin"}},
			{name: "after darwin", demand: Process, sample: true, modes: map[string]string{"host.metrics": "ok"}},
		})
}

func TestCharacterizeProcessSelectedDeclarationsOnFirstRecheck(t *testing.T) {
	t.Parallel()
	options := Options{ProcessDetail: true, ProcessInventory: true, ProcessListOnly: true}
	runCapabilityScenario(t, "capabilities_process_first_recheck", options, map[string]string{"processes": "ok"},
		[]capabilityStep{
			{name: "recheck first", demand: Process, recheck: true},
			{name: "recheck second", demand: Process, recheck: true},
			{name: "sample", demand: Process, sample: true},
			{name: "recheck after sample", demand: Process, recheck: true},
		})
}

func TestCharacterizeProcessCapabilityRecheckBeforeDeclaration(t *testing.T) {
	t.Parallel()
	options := Options{ProcessListOnly: true}
	runCapabilityScenario(
		t,
		"capabilities_process_plain",
		options,
		map[string]string{"processes": "ok"},
		[]capabilityStep{
			{name: "recheck first", demand: Process, recheck: true},
			{name: "recheck denied", demand: Process, recheck: true, modes: map[string]string{"processes": "denied"}},
			{name: "snapshot", demand: Process},
		},
	)
}

func ioCapabilityScript(demand Demand, counters, details string) []capabilityStep {
	cp, dp := diskIOProbe, devicedetails.DiskProbe
	if demand == Network {
		cp, dp = networkIOProbe, devicedetails.NetworkProbe
	}
	mode := func(c, d string) map[string]string { return map[string]string{cp: c, dp: d} }
	return []capabilityStep{
		{name: "declared", demand: demand},
		{name: "recheck before any sample", demand: demand, recheck: true, modes: mode(counters, details)},
		{name: "recheck again", demand: demand, recheck: true},
		{name: "sample", demand: demand, sample: true},
		{name: "recheck after sample", demand: demand, recheck: true},
		{name: "recheck partial counters", demand: demand, recheck: true, modes: mode("partial", details)},
		{name: "recheck details denied", demand: demand, recheck: true, modes: mode(counters, "denied")},
		{name: "recheck details partial", demand: demand, recheck: true, modes: mode(counters, "partial")},
		{name: "recheck details stale", demand: demand, recheck: true, modes: mode(counters, "stale")},
		{name: "recheck details empty", demand: demand, recheck: true, modes: mode(counters, "empty")},
		{name: "recheck details recover", demand: demand, recheck: true, modes: mode(counters, details)},
		{name: "sample again", demand: demand, sample: true},
		{name: "recheck counters empty", demand: demand, recheck: true, modes: mode("empty", details)},
		{name: "recheck counters recover", demand: demand, recheck: true, modes: mode(counters, details)},
		{name: "recheck counters denied", demand: demand, recheck: true, modes: mode("denied", details)},
		{name: "recheck counters internal", demand: demand, recheck: true, modes: mode("internal", details)},
		{name: "recheck counters unsupported", demand: demand, recheck: true, modes: mode("unsupported", details)},
		{name: "sample while refused", demand: demand, sample: true, modes: mode("denied", details)},
		{name: "recheck counters invalid is fatal", demand: demand, recheck: true, modes: mode("invalid", details)},
		{name: "recheck other generation", demand: demand, recheck: true, modes: mode("othergeneration", details)},
		{name: "recover", demand: demand, recheck: true, modes: mode(counters, details)},
		{name: "sample recovered", demand: demand, sample: true},
		{name: "recheck after recover", demand: demand, recheck: true},
	}
}

func TestCharacterizeIOCapabilityRecheck(t *testing.T) {
	t.Parallel()
	for _, demand := range []Demand{Disk, Network} {
		for _, withDetails := range []bool{true, false} {
			name := "capabilities_" + string(demand)
			if !withDetails {
				name += "_plain"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				cp := diskIOProbe
				if demand == Network {
					cp = networkIOProbe
				}
				runCapabilityScenario(t, name, Options{DeviceDetails: withDetails}, map[string]string{cp: "ok"},
					ioCapabilityScript(demand, "ok", "ok"))
			})
		}
	}
}

func TestCharacterizeIOCapabilityRecheckWithoutSampler(t *testing.T) {
	t.Parallel()
	runCapabilityScenario(t, "capabilities_disk_unsampled", Options{DeviceDetails: true},
		map[string]string{diskIOProbe: "ok", devicedetails.DiskProbe: "ok"}, ioCapabilityScript(Disk, "ok", "ok")[:3])
}
