package main

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type errorWriter struct {
	err error
}

func (writer errorWriter) Write([]byte) (int, error) {
	return 0, writer.err
}

type shortWriter struct{}

func (shortWriter) Write(data []byte) (int, error) {
	return len(data) - 1, nil
}

func TestPrintProcessTreePreservesBatch(t *testing.T) {
	t.Parallel()
	root := processRecord(10, 0, "root-process")
	child := processRecord(20, 10, "child-process")
	grandchild := processRecord(30, 20, "grandchild-process")
	batch := &v1.Batch{Kind: v1.EventKind_SNAPSHOT, Records: []*v1.Record{grandchild, root, child}}
	before := proto.Clone(batch)
	var out bytes.Buffer
	if err := printBatch(&out, batch, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d process rows: %q", len(lines), out.String())
	}
	for index, pid := range []string{"10", "20", "30"} {
		fields := strings.Fields(lines[index])
		if len(fields) == 0 || fields[0] != pid {
			t.Fatalf("row %d loses PID ordering: %q", index, lines[index])
		}
	}
	rootColumn := strings.Index(lines[0], "root-process")
	childColumn := strings.Index(lines[1], "child-process")
	grandchildColumn := strings.Index(lines[2], "grandchild-process")
	if rootColumn < 0 || childColumn <= rootColumn || grandchildColumn <= childColumn {
		t.Fatalf("visible ancestry lost: %q", out.String())
	}
	if !proto.Equal(before, batch) {
		t.Fatal("human output mutated the typed batch")
	}
}

func TestProcessDepthBoundsCyclesAndMissingParents(t *testing.T) {
	t.Parallel()
	first := processRecord(1, 2, "first").GetProcess()
	second := processRecord(2, 1, "second").GetProcess()
	cycle := map[uint32]*v1.Process{1: first, 2: second}
	if depth := processDepth(first, cycle); depth != 1 {
		t.Fatalf("cycle depth = %d; want one visible ancestor", depth)
	}
	if depth := processDepth(first, nil); depth != 0 {
		t.Fatalf("missing parent adds depth %d", depth)
	}
	chain := make(map[uint32]*v1.Process)
	for pid := uint32(1); pid <= uint32(maxProcessDepth)+2; pid++ {
		chain[pid] = processRecord(pid, pid+1, "chain").GetProcess()
	}
	if depth := processDepth(chain[1], chain); depth != maxProcessDepth {
		t.Fatalf("unbounded tree depth %d", depth)
	}
}

func TestPrintJSONBatchesRoundTrip(t *testing.T) {
	t.Parallel()
	batches := []*v1.Batch{
		{Kind: v1.EventKind_SNAPSHOT_START, InstanceId: "instance-1", SourceGeneration: "generation-1"},
		{
			Kind:             v1.EventKind_UPDATE,
			Sequence:         42,
			InstanceId:       "instance-1",
			SourceGeneration: "generation-1",
			Metadata:         &v1.Metadata{Partial: true, Limitations: []string{"visibility restricted"}},
			Records:          []*v1.Record{processRecord(20, 10, "process\nwith newline")},
		},
		{
			Kind:             v1.EventKind_GAP,
			Sequence:         43,
			SourceGeneration: "generation-1",
			Lost:             7,
			Records: []*v1.Record{
				{Id: "socket-1", Value: &v1.Record_Socket{Socket: &v1.Socket{Protocol: "tcp"}}},
			},
		},
	}
	var out bytes.Buffer
	for _, batch := range batches {
		if err := printBatch(&out, batch, true); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.HasSuffix(out.String(), "\n") {
		t.Fatal("NDJSON lacks final newline")
	}
	lines := bytes.Split(bytes.TrimSuffix(out.Bytes(), []byte("\n")), []byte("\n"))
	if len(lines) != len(batches) {
		t.Fatalf("got %d NDJSON lines for %d batches", len(lines), len(batches))
	}
	for index, line := range lines {
		var decoded v1.Batch
		if err := protojson.Unmarshal(line, &decoded); err != nil {
			t.Fatalf("batch %d is not typed Protobuf JSON: %v", index, err)
		}
		if !proto.Equal(&decoded, batches[index]) {
			t.Fatalf("batch %d loses typed envelope or records: %s", index, &decoded)
		}
	}
	if !bytes.Contains(lines[1], []byte(`"parent_pid"`)) {
		t.Fatal("JSON does not use protobuf field names")
	}
}

func TestPrintProcessMetricAvailability(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		process *v1.Process
		rss     string
		cpu     string
	}{
		{name: "unknown", process: &v1.Process{}, rss: "-", cpu: "-"},
		{
			name: "measured zero",
			process: &v1.Process{
				CpuUserNs: proto.Uint64(0), CpuSystemNs: proto.Uint64(0),
				RssBytes: proto.Uint64(0), VirtualBytes: proto.Uint64(0), Threads: proto.Uint32(0),
			},
			rss: "0", cpu: "0",
		},
		{
			name:    "missing user CPU",
			process: &v1.Process{CpuSystemNs: proto.Uint64(12), RssBytes: proto.Uint64(0)},
			rss:     "0", cpu: "-",
		},
		{
			name:    "missing system CPU",
			process: &v1.Process{CpuUserNs: proto.Uint64(12)},
			rss:     "-", cpu: "-",
		},
		{
			name: "measured nonzero",
			process: &v1.Process{
				CpuUserNs: proto.Uint64(12), CpuSystemNs: proto.Uint64(3), RssBytes: proto.Uint64(4096),
			},
			rss: "4096", cpu: "15",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			batch := &v1.Batch{Records: []*v1.Record{{Value: &v1.Record_Process{Process: test.process}}}}
			var out bytes.Buffer
			if err := printBatch(&out, batch, false); err != nil {
				t.Fatal(err)
			}
			fields := strings.Fields(out.String())
			want := []string{test.rss, "B", "RSS", test.cpu, "ns", "CPU"}
			if len(fields) < len(want) || !slices.Equal(fields[len(fields)-len(want):], want) {
				t.Fatalf("human metric availability lost: %q; want suffix %v", out.String(), want)
			}
			out.Reset()
			if err := printBatch(&out, batch, true); err != nil {
				t.Fatal(err)
			}
			var decoded v1.Batch
			if err := protojson.Unmarshal(out.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(&decoded, batch) {
				t.Fatalf("JSON loses metric presence or values: %s", out.String())
			}
		})
	}
}

func TestPrintHumanRecords(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		record *v1.Record
		values []string
	}{
		{
			name:   "host",
			record: &v1.Record{Value: &v1.Record_Host{Host: &v1.Host{Hostname: "host-1", Os: "linux", Arch: "arm64"}}},
			values: []string{"host-1", "linux/arm64"},
		},
		{
			name: "socket owners",
			record: &v1.Record{Value: &v1.Record_Socket{Socket: &v1.Socket{
				Protocol: "tcp", LocalAddress: "127.0.0.1", LocalPort: 9000,
				Owners: []*v1.ProcessRef{{Pid: 11}, {Pid: 22}},
			}}},
			values: []string{"127.0.0.1:9000", "11,22"},
		},
		{
			name: "capability",
			record: &v1.Record{
				Id:    "probe-1",
				Value: &v1.Record_Capability{Capability: &v1.Capability{Reason: "restricted"}},
			},
			values: []string{"probe-1", "restricted"},
		},
		{
			name:   "service",
			record: &v1.Record{Value: &v1.Record_Service{Service: &v1.Service{Name: "service-1", MainPid: 25}}},
			values: []string{"service-1", "25"},
		},
		{
			name:   "identity",
			record: &v1.Record{Value: &v1.Record_Identity{Identity: &v1.Identity{Name: "user-1", UserId: "uid-1"}}},
			values: []string{"user-1", "uid-1"},
		},
		{
			name: "interface",
			record: &v1.Record{
				Value: &v1.Record_Interface{
					Interface: &v1.Interface{Name: "interface-1", Addresses: []string{"192.0.2.1"}},
				},
			},
			values: []string{"interface-1", "192.0.2.1"},
		},
		{
			name: "route",
			record: &v1.Record{
				Value: &v1.Record_Route{Route: &v1.Route{Destination: "192.0.2.0/24", Gateway: "192.0.2.1"}},
			},
			values: []string{"192.0.2.0/24", "192.0.2.1"},
		},
		{
			name: "neighbor",
			record: &v1.Record{
				Value: &v1.Record_Neighbor{
					Neighbor: &v1.Neighbor{Address: "192.0.2.2", HardwareAddress: "aa:bb:cc:dd:ee:ff"},
				},
			},
			values: []string{"192.0.2.2", "aa:bb:cc:dd:ee:ff"},
		},
		{
			name: "filesystem",
			record: &v1.Record{
				Value: &v1.Record_Filesystem{Filesystem: &v1.Filesystem{Mount: "/data", Device: "device-1"}},
			},
			values: []string{"/data", "device-1"},
		},
		{
			name:   "disk",
			record: &v1.Record{Value: &v1.Record_Disk{Disk: &v1.Disk{Name: "disk-1", ReadBytes: 123}}},
			values: []string{"disk-1", "123"},
		},
		{
			name: "disk without newer counters",
			record: &v1.Record{Value: &v1.Record_Disk{Disk: &v1.Disk{
				Name: "sda", InFlight: new(uint64(2)), Flushes: new(uint64(0)),
			}}},
			values: []string{"in_flight=2", "discards=n/a", "flushes=0"},
		},
		{
			name: "host health",
			record: &v1.Record{Value: &v1.Record_Host{Host: &v1.Host{
				Hostname: "pve", Os: "linux", Vmstat: &v1.HostVmstat{OomKills: new(uint64(3))},
				Clock: &v1.HostClock{Synchronized: true, OffsetNs: 1500},
			}}},
			values: []string{"oom_kills=3", "clock=synchronized offset=1.5µs", "psi.memory=n/a"},
		},
		{
			name: "bond member",
			record: &v1.Record{Value: &v1.Record_Interface{Interface: &v1.Interface{
				Name: "eno2", MasterIndex: new(uint32(5)), BondMember: &v1.BondMember{
					State: v1.BondMemberState_BOND_MEMBER_STATE_BACKUP, Link: v1.BondMemberLink_BOND_MEMBER_LINK_DOWN,
				},
			}}},
			values: []string{"master=5", "member=backup/down"},
		},
		{
			name: "zfs pool with unknown state",
			record: &v1.Record{Value: &v1.Record_ZfsPool{ZfsPool: &v1.ZfsPool{
				Name: "tank\x1b", StateText: "RESILVERING",
			}}},
			values: []string{`"tank\x1b"`, "unknown:RESILVERING"},
		},
		{
			name:   "zfs cache",
			record: &v1.Record{Value: &v1.Record_ZfsArc{ZfsArc: &v1.ZfsArc{SizeBytes: new(uint64(42))}}},
			values: []string{"size=42 B", "target=n/a"},
		},
		{
			name: "sensor",
			record: &v1.Record{Value: &v1.Record_Sensor{Sensor: &v1.Sensor{
				Chip: "drivetemp", DevicePath: "pci0000:00/0000:00:17.0", Kind: v1.SensorKind_SENSOR_KIND_TEMPERATURE,
				Channel: 1, Status: v1.SensorReadStatus_SENSOR_READ_STATUS_NOT_READ_WAKES_DEVICE,
				Critical: new(60.0), Access: v1.SensorAccess_SENSOR_ACCESS_DEVICE_COMMAND,
			}}},
			values: []string{"temperature1", "not-read-wakes-device", "crit=60 °C", "access=device-command"},
		},
		{
			name: "sensor without label",
			record: &v1.Record{Value: &v1.Record_Sensor{Sensor: &v1.Sensor{
				Chip: "lm75", Kind: v1.SensorKind_SENSOR_KIND_TEMPERATURE, Channel: 1, Value: new(25.5),
			}}},
			values: []string{"temperature1  -  25.5 °C"},
		},
		{
			name:   "process without ref",
			record: &v1.Record{Value: &v1.Record_Process{Process: &v1.Process{Name: "unidentified-process"}}},
			values: []string{"?", "unidentified-process"},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			if err := printBatch(&out, &v1.Batch{Records: []*v1.Record{test.record}}, false); err != nil {
				t.Fatal(err)
			}
			for _, value := range test.values {
				if !strings.Contains(out.String(), value) {
					t.Fatalf("record value %q missing from %q", value, out.String())
				}
			}
		})
	}
}

func TestPrintEmptyPartialAndEventBatches(t *testing.T) {
	t.Parallel()
	batch := &v1.Batch{
		Kind:     v1.EventKind_GAP,
		Sequence: 73,
		Lost:     17,
		Metadata: &v1.Metadata{Partial: true, Limitations: []string{"permission gap", "missing namespace"}},
	}
	var out bytes.Buffer
	if err := printBatch(&out, batch, false); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{batch.GetKind().String(), "73", "17", "permission gap", "missing namespace"} {
		if !strings.Contains(out.String(), value) {
			t.Fatalf("empty batch loses %q: %q", value, out.String())
		}
	}
}

func TestPrintFallbackRecordRetainsTypedValue(t *testing.T) {
	t.Parallel()
	record := &v1.Record{Id: "trace-1", Value: &v1.Record_Trace{Trace: &v1.Trace{}}}
	var out bytes.Buffer
	if err := printBatch(&out, &v1.Batch{Records: []*v1.Record{record}}, false); err != nil {
		t.Fatal(err)
	}
	var decoded v1.Record
	if err := protojson.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(record, &decoded) {
		t.Fatalf("fallback loses typed value: %s", &decoded)
	}
}

func TestPrintBatchPropagatesWriterErrors(t *testing.T) {
	t.Parallel()
	failure := errors.New("output unavailable")
	cases := []struct {
		name  string
		batch *v1.Batch
		json  bool
	}{
		{name: "json", batch: &v1.Batch{}, json: true},
		{name: "event", batch: &v1.Batch{Kind: v1.EventKind_UPDATE, Sequence: 1}},
		{name: "table", batch: &v1.Batch{Records: []*v1.Record{processRecord(1, 0, "process")}}},
		{name: "partial", batch: &v1.Batch{Metadata: &v1.Metadata{Partial: true}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := printBatch(errorWriter{err: failure}, test.batch, test.json); !errors.Is(err, failure) {
				t.Fatalf("writer error lost: %v", err)
			}
		})
	}
	if err := printBatch(shortWriter{}, &v1.Batch{}, true); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short JSON write returned %v", err)
	}
	if err := printBatch(io.Discard, nil, true); err == nil {
		t.Fatal("nil batch accepted")
	}
}

func TestCompareRecordsGivesMixedRecordsTotalOrder(t *testing.T) {
	t.Parallel()
	records := []*v1.Record{
		{Id: "a"}, processRecord(30, 0, "third"), {Id: "z"}, processRecord(10, 0, "first"),
	}
	slices.SortStableFunc(records, compareRecords)
	if records[0].GetProcess().GetRef().GetPid() != 10 || records[1].GetProcess().GetRef().GetPid() != 30 ||
		records[2].GetId() != "a" || records[3].GetId() != "z" {
		t.Fatalf("mixed records have inconsistent order: %v", records)
	}
}

func processRecord(pid, parent uint32, name string) *v1.Record {
	return &v1.Record{
		Id: strconv.FormatUint(uint64(pid), 10),
		Value: &v1.Record_Process{Process: &v1.Process{
			Ref:       &v1.ProcessRef{Pid: pid},
			ParentPid: parent,
			Name:      name,
		}},
	}
}

func TestDriveSlotsSortByNumber(t *testing.T) {
	t.Parallel()
	slot := func(id string) *v1.Record {
		return &v1.Record{Id: id, Value: &v1.Record_DriveSlot{DriveSlot: &v1.DriveSlot{}}}
	}
	batch := &v1.Batch{Records: []*v1.Record{
		{Id: "drive/wwn:a", Value: &v1.Record_PhysicalDrive{PhysicalDrive: &v1.PhysicalDrive{}}},
		slot("slot/a/b10"), slot("slot/a/b2"), slot("slot/a/b1"), slot("slot/b/n0"),
	}}
	sortDriveTopology(batch)
	ids := make([]string, 0, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		ids = append(ids, record.GetId())
	}
	if want := []string{"drive/wwn:a", "slot/a/b1", "slot/a/b2", "slot/a/b10", "slot/b/n0"}; !slices.Equal(ids, want) {
		t.Fatalf("slot order %v, want %v", ids, want)
	}
}

func TestDriveSlotLinePrintsEvidence(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	slot := &v1.DriveSlot{DriveKey: new("wwn:naa.1"), Join: v1.SlotJoin_SLOT_JOIN_FIRMWARE_BAY,
		Occupancy: v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED}
	err := printDriveSlot(&out, "slot/1/b0", slot)
	if err != nil || !strings.Contains(out.String(), "evidence=one-reader") {
		t.Fatalf("slot line without evidence: %q %v", out.String(), err)
	}
}
