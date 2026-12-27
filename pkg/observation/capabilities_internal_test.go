package observation

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func capabilityTestConnection(t *testing.T, handler protocol.Handler) *client.Client {
	t.Helper()
	server, conn := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	options := protocol.Options{InstanceID: ioTestInstance}
	finished := make(chan error, 1)
	go func() { finished <- protocol.Serve(ctx, server, options, handler) }()
	c, err := client.Dial(ctx, conn, options)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		cancel()
		<-finished
	})
	return c
}

func testCapabilityDeclaration(req *v1.Request, emit func(*v1.Batch) error) error {
	id := req.GetId()
	return emit(&v1.Batch{InstanceId: ioTestInstance, Kind: v1.EventKind_SNAPSHOT_START,
		Records: []*v1.Record{{Id: id, Value: &v1.Record_Capability{Capability: &v1.Capability{
			Descriptor_: &v1.Descriptor{Id: id}, Status: v1.CapabilityStatus_CAP_NOT_ASSESSED,
		}}}}})
}

func readCapabilityTestSnapshot(t *testing.T, sampler *Sampler, demand Demand, recheck bool) CapabilitySnapshot {
	t.Helper()
	data, err := sampler.Capabilities(t.Context(), demand, recheck)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot CapabilitySnapshot
	if unmarshalErr := json.Unmarshal(data, &snapshot); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	return snapshot
}

func TestCapabilityDiskFailureRecoveryAndConnectionEpoch(t *testing.T) {
	var native, declarations, fresh atomic.Int32
	var diskStatus atomic.Int32
	handler := func(_ context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
		if q.GetCapabilityDeclaration() && q.GetProbe() == "capabilities" && q.GetId() == diskIOProbe {
			declarations.Add(1)
			return testCapabilityDeclaration(q, emit)
		}
		if q.GetProbe() != diskIOProbe {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "unrequested probe %s", q.GetProbe())
		}
		n := native.Add(1)
		if q.GetRequireFresh() {
			fresh.Add(1)
		}
		if code := v1.Code(diskStatus.Load()); code != v1.Code_OK {
			return extension.Status(code, "native detail is not part of the observation wire")
		}
		b := testIOBatch(Disk, time.Duration(n)*time.Second, testDisk("disk0", uint64(n)*10, uint64(n)*10))
		b.Metadata.Partial, b.SyncState = false, v1.SyncState_SYNCHRONIZED
		return emit(b)
	}
	c := capabilityTestConnection(t, handler)
	m := New(t.Context(), c, Options{})
	initial := readCapabilityTestSnapshot(t, m, Disk, false)
	cached := readCapabilityTestSnapshot(t, m, Disk, false)
	if initial.Version != 1 || initial.Epoch == "" || initial.Revision == 0 || cached.Revision != initial.Revision ||
		len(initial.Entries) != 1 || initial.Entries[0].Availability != CapabilityUnknown ||
		declarations.Load() != 1 || native.Load() != 0 {
		t.Fatalf("initial snapshot must be cheap, unknown and stable: %+v", initial)
	}
	diskStatus.Store(int32(v1.Code_PERMISSION_DENIED))
	data, err := m.Sample(t.Context(), Disk, 1000)
	var frame ioFrame
	if err != nil || json.Unmarshal(data, &frame) != nil || frame.Capabilities == nil || len(frame.Devices) != 0 ||
		frame.Capabilities.Revision <= initial.Revision || frame.Capabilities.Entries[0].Reason != CapabilityPermissionDenied {
		t.Fatalf("disk denial must retain the stream and report permission evidence: %s (%v)", data, err)
	}
	denied := frame.Capabilities.Revision
	diskStatus.Store(int32(v1.Code_INTERNAL))
	failed := readCapabilityTestSnapshot(t, m, Disk, true)
	if failed.Revision <= denied || failed.Entries[0].Reason != CapabilityFailed || fresh.Load() != 1 {
		t.Fatalf("explicit recheck missed native API failure: %+v", failed)
	}
	diskStatus.Store(int32(v1.Code_OK))
	data, err = m.Sample(t.Context(), Disk, 1000)
	frame = ioFrame{}
	if err != nil || json.Unmarshal(data, &frame) != nil || frame.Sequence != 2 || len(frame.Devices) != 1 ||
		frame.Capabilities == nil || frame.Capabilities.Revision <= failed.Revision ||
		frame.Capabilities.Entries[0].Availability != CapabilityAvailable ||
		frame.Capabilities.Entries[0].Coverage != CapabilityCoverageNativeVisible {
		t.Fatalf("normal disk read did not recover on same stream: %s (%v)", data, err)
	}
	requireIOGap(t, &frame.Devices[0])
	stable := readCapabilityTestSnapshot(t, m, Disk, true)
	if stable.Revision != frame.Capabilities.Revision || stable.Epoch != initial.Epoch || fresh.Load() != 2 {
		t.Fatalf("unchanged recheck advanced evidence: %+v", stable)
	}
	otherSampler := readCapabilityTestSnapshot(t, New(t.Context(), c, Options{}), Disk, false)
	reconnected := readCapabilityTestSnapshot(
		t,
		New(t.Context(), capabilityTestConnection(t, handler), Options{}),
		Disk,
		false,
	)
	if otherSampler.Epoch != initial.Epoch || otherSampler.Revision <= stable.Revision ||
		reconnected.Epoch == initial.Epoch ||
		reconnected.Revision != 1 ||
		reconnected.Entries[0].Availability != CapabilityUnknown {
		t.Fatal("capability epoch followed the sampler or survived a reconnect")
	}
}

func TestCapabilityFilesResultsStaySelectedAndEmptyIsAvailable(t *testing.T) {
	var fileDeclarations atomic.Int32
	handler := func(_ context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
		if !q.GetCapabilityDeclaration() || q.GetId() != "processes" && q.GetId() != processinventory.Probe {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "unexpected probe")
		}
		if q.GetId() == processinventory.Probe {
			fileDeclarations.Add(1)
		}
		return testCapabilityDeclaration(q, emit)
	}
	c := capabilityTestConnection(t, handler)
	ungranted := readCapabilityTestSnapshot(t, New(t.Context(), c, Options{ProcessListOnly: true}), Process, false)
	if len(ungranted.Entries) != 1 || ungranted.Entries[0].ID != CapabilityProcessList || fileDeclarations.Load() != 0 {
		t.Fatalf("process-only lease queried or exposed Files: %+v", ungranted)
	}
	m := New(t.Context(), c, Options{ProcessInventory: true, ProcessListOnly: true})
	initial := readCapabilityTestSnapshot(t, m, Process, false)
	if len(initial.Entries) != 4 || initial.Entries[1].Availability != CapabilityUnknown ||
		fileDeclarations.Load() != 1 {
		t.Fatalf("inventory declarations must share one request and not claim target visibility: %+v", initial)
	}
	calls := 0
	advance := false
	changeFiles := false
	m.selection.accept(
		inventoryClientFunc{
			inventory: func(_ context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection) (*v1.Batch, error) {
				calls++
				if ref.GetPid() == 37 {
					return nil, &client.Error{Code: v1.Code_PERMISSION_DENIED}
				}
				if advance {
					advanced := capabilityOutcome(CapabilityProcessList, true, nil)
					m.updateCapability(m.processCapabilities, &advanced)
				}
				if changeFiles {
					denied := capability(CapabilityProcessFiles, CapabilityUnavailable, CapabilityPolicyDenied)
					m.updateCapability(m.processCapabilities, &denied)
				}
				batch := testNativeThreadInventory(ref)
				batch.ProcessInventory = &v1.ProcessInventory{Ref: ref, Section: section}
				return batch, nil
			},
		},
		testSelectionSource(),
		[]row{
			{ID: "first", PID: 37, birth: testSelectionBirth},
			{ID: "second", PID: 38, birth: testSelectionBirth},
		},
	)
	read := func(row string, revision uint64) processInventoryReply {
		t.Helper()
		request := fmt.Appendf(
			nil,
			`{"epoch":"instance","rowId":%q,"section":"files","capabilityEpoch":%q,"capabilityRevision":%d}`,
			row,
			initial.Epoch,
			revision,
		)
		data, err := m.ProcessInventory(t.Context(), request)
		var out processInventoryReply
		if err != nil || json.Unmarshal(data, &out) != nil || out.Capability == nil || out.RowID != row {
			t.Fatalf("invalid selected result: %s (%v)", data, err)
		}
		return out
	}
	if out := read(
		"first",
		initial.Revision,
	); out.State != "denied" || out.Capability.Reason != CapabilityPermissionDenied ||
		out.Capability.Scope != CapabilitySelectedProcess ||
		out.Sample != nil {
		t.Fatalf("denial not isolated to selected row: %+v", out)
	}
	if out := read(
		"second",
		initial.Revision,
	); out.State != "available" || out.Capability.Availability != CapabilityAvailable ||
		out.Sample == nil ||
		len(out.Sample.Rows.([]any)) != 0 {
		t.Fatalf("successful empty inventory was not available: %+v", out)
	}
	if out := read("first", initial.Revision+1); out.Capability.Reason != CapabilityStaleSelection || calls != 2 {
		t.Fatal("stale condition reached native read")
	}
	if stable := readCapabilityTestSnapshot(
		t,
		m,
		Process,
		false,
	); stable.Revision != initial.Revision ||
		stable.Entries[1] != initial.Entries[1] {
		t.Fatal("selected capability outcome poisoned the stream declaration")
	}
	advance = true
	if out := read("second", initial.Revision); out.State != "available" || out.Sample == nil || calls != 3 {
		t.Fatal("unrelated evidence change discarded selected Files")
	}
	changeFiles = true
	if out := read(
		"second",
		initial.Revision,
	); out.Capability.Reason != CapabilityStaleSelection || out.Sample != nil ||
		calls != 4 {
		t.Fatal("inflight result crossed its own operation revision")
	}
}

func TestCapabilityProcessReadRecoversWithoutHostOrOldRows(t *testing.T) {
	var denied atomic.Bool
	var fresh atomic.Int32
	handler := func(_ context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
		if q.GetCapabilityDeclaration() {
			return testCapabilityDeclaration(q, emit)
		}
		if q.GetProbe() != "processes" || q.GetOperation() != v1.Operation_WATCH {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "unrequested capability probe %q", q.GetProbe())
		}
		if q.GetRequireFresh() {
			fresh.Add(1)
		}
		if denied.Load() {
			return extension.Status(v1.Code_PERMISSION_DENIED, "process list not readable")
		}
		b := testIOBatch(Process, time.Second)
		b.Metadata.EnumerationComplete = new(true)
		if err := emit(b); err != nil {
			return err
		}
		meta := b.GetMetadata()
		ref := &v1.ProcessRef{HostId: meta.GetHostId(), BootId: meta.GetBootId(), Namespace: meta.GetNamespace(),
			Pid: 37, StartToken: testSelectionBirth}
		b.Kind = v1.EventKind_SNAPSHOT
		b.Records = []*v1.Record{{Id: "opaque", Value: &v1.Record_Process{Process: &v1.Process{
			Ref: ref, Name: "process", State: "running", UserId: "1000", RssBytes: new(uint64(1)),
			Threads: new(uint32(1)), CpuUserNs: new(uint64(0)), CpuSystemNs: new(uint64(0)),
		}}}}
		if err := emit(b); err != nil {
			return err
		}
		b.Kind, b.Records = v1.EventKind_SNAPSHOT_END, nil
		return emit(b)
	}
	m := New(t.Context(), capabilityTestConnection(t, handler), Options{ProcessInventory: true, ProcessListOnly: true})
	read := func() frame[hostSample] {
		t.Helper()
		data, err := m.Sample(t.Context(), Process, 1000)
		var out frame[hostSample]
		if err != nil || json.Unmarshal(data, &out) != nil || out.Capabilities == nil || out.Host.CPUPercent != nil {
			t.Fatalf("unexpected process frame: %s (%v)", data, err)
		}
		return out
	}
	first := read()
	if len(first.Rows) != 1 || first.Capabilities.Entries[0].Availability != CapabilityAvailable {
		t.Fatalf("initial admitted cut missing: %+v", first)
	}
	denied.Store(true)
	refusedRecheck := readCapabilityTestSnapshot(t, m, Process, true)
	if refusedRecheck.Revision <= first.Capabilities.Revision ||
		refusedRecheck.Entries[0].Reason != CapabilityPermissionDenied {
		t.Fatalf("recheck did not publish the refusal: %+v", refusedRecheck)
	}
	request := fmt.Appendf(
		nil,
		`{"epoch":%q,"rowId":%q,"section":"files","capabilityEpoch":%q,"capabilityRevision":%d}`,
		first.Epoch,
		first.Rows[0].ID,
		refusedRecheck.Epoch,
		refusedRecheck.Entries[1].Revision,
	)
	data, err := m.ProcessInventory(t.Context(), request)
	var inventory processInventoryReply
	if err != nil || json.Unmarshal(data, &inventory) != nil || inventory.Capability == nil ||
		inventory.Capability.Reason != CapabilityStaleSelection || inventory.Sample != nil {
		t.Fatalf("previous row remained eligible under the refusal revision: %s (%v)", data, err)
	}
	refusal := read()
	if refusal.Rows == nil || len(refusal.Rows) != 0 ||
		refusal.Capabilities.Entries[0].Reason != CapabilityPermissionDenied ||
		refusal.Capabilities.Revision <= first.Capabilities.Revision {
		t.Fatalf("refusal leaked a previous observation or lacked new evidence: %+v", refusal)
	}
	if _, _, _, ok := m.selection.lookup(processSelectionRequest{Epoch: first.Epoch, RowID: first.Rows[0].ID}); ok {
		t.Fatal("refusal left previous row eligible for inventory")
	}
	denied.Store(false)
	rechecked := readCapabilityTestSnapshot(t, m, Process, true)
	recovered := read()
	if rechecked.Revision <= refusal.Capabilities.Revision || fresh.Load() != 2 ||
		len(
			recovered.Rows,
		) != 1 || recovered.Sequence != 3 || recovered.Capabilities.Epoch != first.Capabilities.Epoch ||
		recovered.Capabilities.Revision != rechecked.Revision {
		t.Fatalf("process recheck or recovery changed the stream identity: %+v", recovered)
	}
}
