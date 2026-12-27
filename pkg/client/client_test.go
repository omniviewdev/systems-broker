package client_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const testInstance = "sdk-contract-instance"

func processRecord(id string, pid uint32, start uint64, name string) *v1.Record {
	return &v1.Record{Id: id, Value: &v1.Record_Process{Process: &v1.Process{
		Ref:  &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "pid:1", Pid: pid, StartToken: start},
		Name: name, Arguments: []string{"program", "argument"},
	}}}
}

func event(kind v1.EventKind, sequence uint64, records ...*v1.Record) *v1.Batch {
	return &v1.Batch{
		Kind:       kind,
		Sequence:   sequence,
		InstanceId: testInstance,
		Records:    records,
		SyncState:  v1.SyncState_SYNCHRONIZED,
	}
}

func apply(t *testing.T, view *client.View, batch *v1.Batch) {
	t.Helper()
	if err := view.Apply(batch); err != nil {
		t.Fatalf("Apply(%v, sequence %d): %v", batch.GetKind(), batch.GetSequence(), err)
	}
}

func seedView(t *testing.T, view *client.View, sequence uint64, records ...*v1.Record) {
	t.Helper()
	apply(t, view, event(v1.EventKind_SNAPSHOT_START, sequence))
	apply(t, view, event(v1.EventKind_SNAPSHOT, sequence, records...))
	apply(t, view, event(v1.EventKind_SNAPSHOT_END, sequence))
}

func assertView(t *testing.T, view *client.View, sequence uint64, state v1.SyncState, records ...*v1.Record) {
	t.Helper()
	got, instance, seq, syncState := view.Snapshot()
	if instance != testInstance || seq != sequence || syncState != state {
		t.Fatalf(
			"Snapshot identity/sequence/state = %q/%d/%v, want %q/%d/%v",
			instance,
			seq,
			syncState,
			testInstance,
			sequence,
			state,
		)
	}
	if len(got) != len(records) {
		t.Fatalf("Snapshot has %d records, want %d: %v", len(got), len(records), got)
	}
	for i := range records {
		if !proto.Equal(got[i], records[i]) {
			t.Fatalf("Snapshot record %d = %v, want %v", i, got[i], records[i])
		}
	}
}

func TestViewSnapshotPublishesAtomically(t *testing.T) {
	t.Parallel()
	var view client.View
	old := processRecord("old", 10, 1, "old")
	apply(t, &view, event(v1.EventKind_SNAPSHOT_START, 4))
	apply(t, &view, event(v1.EventKind_SNAPSHOT, 4, old))
	if records, _, _, _ := view.Snapshot(); len(records) != 0 {
		t.Fatalf("unfinished initial snapshot leaked records: %v", records)
	}
	apply(t, &view, event(v1.EventKind_SNAPSHOT_END, 4))
	assertView(t, &view, 4, v1.SyncState_SYNCHRONIZED, old)

	a := processRecord("a", 11, 2, "new-a")
	z := processRecord("z", 12, 3, "new-z")
	apply(t, &view, event(v1.EventKind_SNAPSHOT_START, 8))
	apply(t, &view, event(v1.EventKind_SNAPSHOT, 8, z))
	apply(t, &view, event(v1.EventKind_SNAPSHOT, 8, a))
	records, instance, sequence, _ := view.Snapshot()
	if instance != testInstance || sequence != 4 || len(records) != 1 || !proto.Equal(records[0], old) {
		t.Fatalf(
			"unfinished replacement changed committed snapshot: records=%v instance=%q sequence=%d",
			records,
			instance,
			sequence,
		)
	}
	apply(t, &view, event(v1.EventKind_SNAPSHOT_END, 8))
	assertView(t, &view, 8, v1.SyncState_SYNCHRONIZED, a, z)

	seedView(t, &view, 9)
	assertView(t, &view, 9, v1.SyncState_SYNCHRONIZED)
}

func TestViewProcessPIDReuseKeepsStableIdentities(t *testing.T) {
	t.Parallel()
	var view client.View
	old := processRecord("host/boot/pid:1/42/100", 42, 100, "old")
	fresh := processRecord("host/boot/pid:1/42/200", 42, 200, "replacement")
	seedView(t, &view, 20, old)
	apply(t, &view, event(v1.EventKind_CREATE, 21, fresh))
	assertView(t, &view, 21, v1.SyncState_SYNCHRONIZED, old, fresh)
	apply(t, &view, event(v1.EventKind_DELETE, 22, &v1.Record{Id: old.GetId()}))
	assertView(t, &view, 22, v1.SyncState_SYNCHRONIZED, fresh)
	updated := proto.Clone(fresh).(*v1.Record)
	updated.GetProcess().Name = "updated"
	apply(t, &view, event(v1.EventKind_UPDATE, 23, updated))
	apply(t, &view, event(v1.EventKind_PROGRESS, 23))
	assertView(t, &view, 23, v1.SyncState_SYNCHRONIZED, updated)
	apply(t, &view, event(v1.EventKind_DELETE, 24, &v1.Record{Id: fresh.GetId()}))
	assertView(t, &view, 24, v1.SyncState_SYNCHRONIZED)
}

func TestViewRejectsDiscontinuitiesUntilFreshSnapshot(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		bad  *v1.Batch
	}{
		{"duplicate", event(v1.EventKind_UPDATE, 10)},
		{"backward", event(v1.EventKind_UPDATE, 9)},
		{"missing sequence", event(v1.EventKind_CREATE, 12)},
		{"gap event", event(v1.EventKind_GAP, 11)},
		{"reset event", event(v1.EventKind_RESET, 11)},
		{
			"gap state",
			&v1.Batch{
				Kind:       v1.EventKind_PROGRESS,
				Sequence:   10,
				InstanceId: testInstance,
				SyncState:  v1.SyncState_GAP_DETECTED,
			},
		},
		{
			"resync state",
			&v1.Batch{
				Kind:       v1.EventKind_PROGRESS,
				Sequence:   10,
				InstanceId: testInstance,
				SyncState:  v1.SyncState_SYNC_RESYNC_REQUIRED,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var view client.View
			old := processRecord("old", 1, 1, "old")
			seedView(t, &view, 10, old)
			if err := view.Apply(tc.bad); !errors.Is(err, client.ErrResync) {
				t.Fatalf("Apply discontinuity = %v, want ErrResync", err)
			}
			assertView(t, &view, 10, v1.SyncState_SYNC_RESYNC_REQUIRED, old)
			if err := view.Apply(
				event(v1.EventKind_CREATE, 11, processRecord("new", 2, 2, "new")),
			); !errors.Is(
				err,
				client.ErrResync,
			) {
				t.Fatalf("delta after discontinuity = %v, want sticky ErrResync", err)
			}
			assertView(t, &view, 10, v1.SyncState_SYNC_RESYNC_REQUIRED, old)
			fresh := processRecord("fresh", 3, 3, "fresh")
			seedView(t, &view, 30, fresh)
			assertView(t, &view, 30, v1.SyncState_SYNCHRONIZED, fresh)
			apply(t, &view, event(v1.EventKind_DELETE, 31, &v1.Record{Id: fresh.GetId()}))
			assertView(t, &view, 31, v1.SyncState_SYNCHRONIZED)
		})
	}
}

func TestViewRejectsInstanceChanges(t *testing.T) {
	t.Parallel()
	for _, instance := range []string{"another-broker", ""} {
		for _, kind := range []v1.EventKind{v1.EventKind_CREATE, v1.EventKind_PROGRESS} {
			t.Run(fmt.Sprintf("%q/%s", instance, kind), func(t *testing.T) {
				t.Parallel()
				var view client.View
				old := processRecord("old", 1, 1, "old")
				seedView(t, &view, 7, old)
				batch := event(kind, 8, processRecord("new", 2, 2, "new"))
				batch.InstanceId = instance
				if err := view.Apply(batch); !errors.Is(err, client.ErrResync) {
					t.Fatalf("instance change = %v, want ErrResync", err)
				}
				assertView(t, &view, 7, v1.SyncState_SYNC_RESYNC_REQUIRED, old)
			})
		}
	}
}

func TestViewRejectsMalformedSequenceBoundaries(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		prepare func(*testing.T, *client.View)
		batch   *v1.Batch
	}{
		{"nil", nil, nil},
		{"chunk without start", nil, event(v1.EventKind_SNAPSHOT, 0)},
		{"end without start", nil, event(v1.EventKind_SNAPSHOT_END, 0)},
		{"progress without snapshot", nil, event(v1.EventKind_PROGRESS, 0)},
		{"delta without snapshot", nil, event(v1.EventKind_CREATE, 1)},
		{"empty instance", nil, &v1.Batch{Kind: v1.EventKind_SNAPSHOT_START, Sequence: 1}},
		{"unknown kind", nil, event(v1.EventKind(999), 0)},
		{
			"wrong chunk boundary",
			func(t *testing.T, v *client.View) { apply(t, v, event(v1.EventKind_SNAPSHOT_START, 4)) },
			event(v1.EventKind_SNAPSHOT, 5),
		},
		{
			"wrong end boundary",
			func(t *testing.T, v *client.View) { apply(t, v, event(v1.EventKind_SNAPSHOT_START, 4)) },
			event(v1.EventKind_SNAPSHOT_END, 5),
		},
		{
			"delta during snapshot",
			func(t *testing.T, v *client.View) { apply(t, v, event(v1.EventKind_SNAPSHOT_START, 4)) },
			event(v1.EventKind_UPDATE, 5),
		},
		{
			"wrong progress boundary",
			func(t *testing.T, v *client.View) { seedView(t, v, 4) },
			event(v1.EventKind_PROGRESS, 5),
		},
		{
			"sequence overflow",
			func(t *testing.T, v *client.View) { seedView(t, v, math.MaxUint64) },
			event(v1.EventKind_CREATE, 0),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var view client.View
			if tc.prepare != nil {
				tc.prepare(t, &view)
			}
			if err := view.Apply(tc.batch); !errors.Is(err, client.ErrResync) {
				t.Fatalf("malformed batch = %v, want ErrResync", err)
			}
			if _, _, _, state := view.Snapshot(); state != v1.SyncState_SYNC_RESYNC_REQUIRED {
				t.Fatalf("malformed batch left state %v, want SYNC_RESYNC_REQUIRED", state)
			}
		})
	}
}

func TestViewInvalidRecordCannotPartiallyMutateState(t *testing.T) {
	t.Parallel()
	for _, invalid := range []*v1.Record{nil, {}} {
		for _, kind := range []v1.EventKind{v1.EventKind_CREATE, v1.EventKind_UPDATE, v1.EventKind_DELETE, v1.EventKind_SNAPSHOT} {
			t.Run(fmt.Sprintf("%s/nil=%t", kind, invalid == nil), func(t *testing.T) {
				t.Parallel()
				var view client.View
				old := processRecord("old", 1, 1, "original")
				seedView(t, &view, 3, old)
				sequence := uint64(4)
				if kind == v1.EventKind_SNAPSHOT {
					apply(t, &view, event(v1.EventKind_SNAPSHOT_START, 4))
				}
				changed := processRecord("old", 1, 1, "changed")
				if err := view.Apply(event(kind, sequence, changed, invalid)); !errors.Is(err, client.ErrResync) {
					t.Fatalf("invalid record = %v, want ErrResync", err)
				}
				assertView(t, &view, 3, v1.SyncState_SYNC_RESYNC_REQUIRED, old)
				if kind == v1.EventKind_SNAPSHOT {
					if err := view.Apply(event(v1.EventKind_SNAPSHOT_END, 4)); !errors.Is(err, client.ErrResync) {
						t.Fatalf("invalid snapshot committed at end: %v", err)
					}
					assertView(t, &view, 3, v1.SyncState_SYNC_RESYNC_REQUIRED, old)
				}
			})
		}
	}
}

func TestViewClonesInputAndSnapshotOwnership(t *testing.T) {
	t.Parallel()
	var view client.View
	input := processRecord("a", 42, 100, "original")
	want := proto.Clone(input).(*v1.Record)
	apply(t, &view, event(v1.EventKind_SNAPSHOT_START, 1))
	apply(t, &view, event(v1.EventKind_SNAPSHOT, 1, input))
	input.Id = "mutated"
	input.GetProcess().Ref.StartToken = 999
	input.GetProcess().Arguments[0] = "mutated"
	apply(t, &view, event(v1.EventKind_SNAPSHOT_END, 1))
	assertView(t, &view, 1, v1.SyncState_SYNCHRONIZED, want)
	got, _, _, _ := view.Snapshot()
	got[0].Id = "output-mutated"
	got[0].GetProcess().Name = "output-mutated"
	got[0].GetProcess().Ref.Pid = 99
	got[0].GetProcess().Arguments[0] = "output-mutated"
	assertView(t, &view, 1, v1.SyncState_SYNCHRONIZED, want)

	update := processRecord("a", 42, 100, "updated")
	wantUpdate := proto.Clone(update).(*v1.Record)
	apply(t, &view, event(v1.EventKind_UPDATE, 2, update))
	update.GetProcess().Name = "input-mutated"
	update.GetProcess().Ref.StartToken = 200
	update.GetProcess().Arguments[0] = "input-mutated"
	assertView(t, &view, 2, v1.SyncState_SYNCHRONIZED, wantUpdate)
}

func TestViewPreservesMetricAvailabilityAndOwnership(t *testing.T) {
	t.Parallel()
	const generation = "metric-availability-source"
	var view client.View
	unknown := processRecord("a", 42, 100, "partially measured")
	seedGeneration(t, &view, 1, generation, unknown)
	initial, _, _, _ := view.Snapshot()

	metrics := struct {
		cpuUserNs, cpuSystemNs, rssBytes, virtualBytes uint64
		threads                                        uint32
	}{}
	measured := proto.CloneOf(unknown)
	process := measured.GetProcess()
	process.CpuUserNs = &metrics.cpuUserNs
	process.CpuSystemNs = &metrics.cpuSystemNs
	process.RssBytes = &metrics.rssBytes
	process.VirtualBytes = &metrics.virtualBytes
	process.Threads = &metrics.threads
	wantMeasured := proto.CloneOf(measured)
	update := generatedEvent(v1.EventKind_UPDATE, 2, generation, measured)
	update.SyncState = v1.SyncState_PARTIAL
	apply(t, &view, update)
	metrics.cpuUserNs = 11
	metrics.cpuSystemNs = 12
	metrics.rssBytes = 13
	metrics.virtualBytes = 14
	metrics.threads = 15
	assertView(t, &view, 2, v1.SyncState_PARTIAL, wantMeasured)

	snapshot, _, _, _ := view.Snapshot()
	*snapshot[0].GetProcess().CpuUserNs = 21
	*snapshot[0].GetProcess().CpuSystemNs = 22
	*snapshot[0].GetProcess().RssBytes = 23
	*snapshot[0].GetProcess().VirtualBytes = 24
	*snapshot[0].GetProcess().Threads = 25
	assertView(t, &view, 2, v1.SyncState_PARTIAL, wantMeasured)
	previous, _, _, _ := view.Snapshot()

	update = generatedEvent(v1.EventKind_UPDATE, 3, generation, unknown)
	update.SyncState = v1.SyncState_PARTIAL
	apply(t, &view, update)
	assertView(t, &view, 3, v1.SyncState_PARTIAL, unknown)
	if !proto.Equal(initial[0], unknown) || !proto.Equal(previous[0], wantMeasured) {
		t.Fatalf("availability updates mutated earlier snapshots: initial=%v measured=%v", initial, previous)
	}
}

func TestViewPreservesPartialState(t *testing.T) {
	t.Parallel()
	var view client.View
	record := processRecord("a", 1, 1, "partial")
	apply(t, &view, event(v1.EventKind_SNAPSHOT_START, 5))
	apply(t, &view, event(v1.EventKind_SNAPSHOT, 5, record))
	end := event(v1.EventKind_SNAPSHOT_END, 5)
	end.SyncState = v1.SyncState_PARTIAL
	end.Metadata = &v1.Metadata{Partial: true, Limitations: []string{"process ownership unavailable"}}
	apply(t, &view, end)
	assertView(t, &view, 5, v1.SyncState_PARTIAL, record)
	update := event(v1.EventKind_UPDATE, 6, record)
	update.SyncState = v1.SyncState_PARTIAL
	apply(t, &view, update)
	assertView(t, &view, 6, v1.SyncState_PARTIAL, record)
}

func mutateOwnedSnapshot(view *client.View) error {
	records, instance, sequence, state := view.Snapshot()
	if len(records) != 2 || instance != testInstance || state != v1.SyncState_SYNCHRONIZED {
		return fmt.Errorf("incoherent snapshot: records=%v instance=%q state=%v", records, instance, state)
	}
	for _, record := range records {
		if record.GetProcess().GetName() != strconv.FormatUint(sequence, 10) {
			return fmt.Errorf(
				"record %q belongs to %q, snapshot sequence %d",
				record.GetId(),
				record.GetProcess().GetName(),
				sequence,
			)
		}
		record.GetProcess().Name = "reader-owned"
		record.GetProcess().Arguments[0] = "reader-owned"
	}
	return nil
}

func TestViewConcurrentApplyAndOwnedSnapshots(t *testing.T) {
	t.Parallel()
	var view client.View
	seedView(t, &view, 1, processRecord("a", 1, 1, "1"), processRecord("b", 2, 2, "1"))
	start := make(chan struct{})
	errs := make(chan error, 5)
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			<-start
			for range 200 {
				if err := mutateOwnedSnapshot(&view); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	workers.Go(func() {
		<-start
		for sequence := uint64(2); sequence <= 101; sequence++ {
			name := strconv.FormatUint(sequence, 10)
			if err := view.Apply(
				event(v1.EventKind_UPDATE, sequence, processRecord("a", 1, 1, name), processRecord("b", 2, 2, name)),
			); err != nil {
				errs <- err
				return
			}
		}
	})
	close(start)
	done := make(chan struct{})
	go func() { workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent View operations did not finish")
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	assertView(
		t,
		&view,
		101,
		v1.SyncState_SYNCHRONIZED,
		processRecord("a", 1, 1, "101"),
		processRecord("b", 2, 2, "101"),
	)
}

func pipeClient(t *testing.T, handler protocol.Handler) (*client.Client, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	local, remote := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- protocol.Serve(ctx, remote, protocol.Options{InstanceID: testInstance}, handler) }()
	sdk, err := client.Dial(ctx, local, client.Options{})
	if err != nil {
		cancel()
		_ = local.Close()
		_ = remote.Close()
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() {
		_ = sdk.Close()
		cancel()
		_ = local.Close()
		_ = remote.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("protocol.Serve did not stop after transport close")
		}
	})
	if sdk.InstanceID() != testInstance {
		t.Fatalf("InstanceID = %q, want %q", sdk.InstanceID(), testInstance)
	}
	return sdk, ctx
}

func TestClientCallsPreserveRequestAndPartialMetadata(t *testing.T) {
	t.Parallel()
	request := &v1.Request{
		Probe:     "processes",
		Operation: v1.Operation_GET,
		Id:        "stable-identity",
		Limit:     13,
		Cursor:    "cursor",
		Fields:    []string{"name", "ref"},
		Filter:    &v1.Filter{Pid: 42, Namespace: "pid:1"},
		TimeoutMs: 500,
	}
	response := event(v1.EventKind_SNAPSHOT, 17, processRecord("stable-identity", 42, 100, "visible"))
	response.SyncState = v1.SyncState_PARTIAL
	response.Metadata = &v1.Metadata{
		HostId:           "host",
		BootId:           "boot",
		Namespace:        "pid:1",
		ObservedUnixNano: 123456,
		Source:           "native",
		Partial:          true,
		Limitations:      []string{"restricted executable", "restricted ownership"},
	}
	response.NextCursor = "next"
	response.CollectionStartUnixNano = 100
	response.CollectionEndUnixNano = 200
	response.IntervalMs = 250
	response.SourceType = "native-snapshot"
	captured := make(chan *v1.Request, 1)
	sdk, ctx := pipeClient(t, func(_ context.Context, got *v1.Request, emit func(*v1.Batch) error) error {
		captured <- proto.Clone(got).(*v1.Request)
		return emit(response)
	})
	got, err := sdk.Call(ctx, request)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !proto.Equal(got, response) {
		t.Fatalf("wire response changed metadata or records: got %v, want %v", got, response)
	}
	select {
	case gotRequest := <-captured:
		if !proto.Equal(gotRequest, request) {
			t.Fatalf("wire request = %v, want %v", gotRequest, request)
		}
	case <-ctx.Done():
		t.Fatal("handler did not receive request")
	}
	got.Metadata.Limitations[0] = "caller-owned"
	got.Records[0].GetProcess().Ref.StartToken = 999
	if response.GetMetadata().GetLimitations()[0] != "restricted executable" ||
		response.GetRecords()[0].GetProcess().GetRef().GetStartToken() != 100 {
		t.Fatal("client response aliases server-owned protobuf")
	}
}

func TestClientStructuredErrorsAndConnectionReuse(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetProbe() == "denied" {
			return &protocol.Error{Code: v1.Code_PERMISSION_DENIED, Message: "native permission denied"}
		}
		return emit(event(v1.EventKind_SNAPSHOT, 1, &v1.Record{Id: request.GetProbe()}))
	})
	if _, err := sdk.Call(ctx, &v1.Request{Probe: "denied"}); err == nil {
		t.Fatal("permission error unexpectedly succeeded")
	} else {
		var status *client.Error
		if !errors.As(err, &status) || status.Code != v1.Code_PERMISSION_DENIED ||
			status.Message != "native permission denied" {
			t.Fatalf("Call error = %#v, want structured PERMISSION_DENIED", err)
		}
	}
	calls := []struct {
		probe string
		call  func(context.Context) (*v1.Batch, error)
	}{{"processes", sdk.Processes}, {"host.metrics", sdk.HostMetrics}, {"network.sockets", sdk.Sockets}}
	for _, call := range calls {
		batch, err := call.call(ctx)
		if err != nil || batch == nil || len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetId() != call.probe {
			t.Fatalf("%s after remote error: batch=%v err=%v", call.probe, batch, err)
		}
	}
}

func multiplexHandler(cancelled chan<- string) protocol.Handler {
	return func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetOperation() != v1.Operation_WATCH {
			return emit(event(v1.EventKind_SNAPSHOT, 1, &v1.Record{Id: request.GetId()}))
		}
		for _, batch := range []*v1.Batch{
			event(v1.EventKind_SNAPSHOT_START, 10),
			event(v1.EventKind_SNAPSHOT, 10, processRecord(request.GetId(), 1, 1, request.GetId())),
			event(v1.EventKind_SNAPSHOT_END, 10),
		} {
			if err := emit(batch); err != nil {
				return err
			}
		}
		<-ctx.Done()
		cancelled <- request.GetId()
		return ctx.Err()
	}
}

func awaitCancelledSubscriptions(ctx context.Context, t *testing.T, cancelled <-chan string) {
	t.Helper()
	seen := make(map[string]bool, 2)
	for len(seen) < 2 {
		select {
		case id := <-cancelled:
			seen[id] = true
		case <-ctx.Done():
			t.Fatalf("subscriptions did not cancel independently: %v", seen)
		}
	}
	if !seen["first"] || !seen["second"] {
		t.Fatalf("wrong cancelled subscriptions: %v", seen)
	}
}

func TestClientMultiplexesCallsAndSubscriptionsWithCancellation(t *testing.T) {
	t.Parallel()
	cancelled := make(chan string, 2)
	sdk, ctx := pipeClient(t, multiplexHandler(cancelled))
	first, err := sdk.Watch(ctx, &v1.Request{Probe: "processes", Operation: v1.Operation_WATCH, Id: "first"})
	if err != nil {
		t.Fatalf("first Watch: %v", err)
	}
	defer first.Close()
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	second, err := sdk.Watch(watchCtx, &v1.Request{Probe: "processes", Operation: v1.Operation_WATCH, Id: "second"})
	if err != nil {
		t.Fatalf("second Watch: %v", err)
	}
	defer second.Close()
	var firstView, secondView client.View
	for range 3 {
		for _, stream := range []struct {
			subscription *client.Subscription
			view         *client.View
		}{{first, &firstView}, {second, &secondView}} {
			batch, recvErr := stream.subscription.Recv(ctx)
			if recvErr != nil {
				t.Fatalf("Recv snapshot: %v", recvErr)
			}
			apply(t, stream.view, batch)
		}
	}
	assertView(t, &firstView, 10, v1.SyncState_SYNCHRONIZED, processRecord("first", 1, 1, "first"))
	assertView(t, &secondView, 10, v1.SyncState_SYNCHRONIZED, processRecord("second", 1, 1, "second"))
	during, err := sdk.Call(ctx, &v1.Request{Probe: "processes", Id: "during-watch"})
	if err != nil || during == nil || len(during.GetRecords()) != 1 ||
		during.GetRecords()[0].GetId() != "during-watch" {
		t.Fatalf("Call alongside active subscriptions: batch=%v err=%v", during, err)
	}
	if closeErr := first.Close(); closeErr != nil {
		t.Fatalf("subscription Close: %v", closeErr)
	}
	if closeErr := first.Close(); closeErr != nil {
		t.Fatalf("second subscription Close: %v", closeErr)
	}
	cancelWatch()
	awaitCancelledSubscriptions(ctx, t, cancelled)
	for n := range 4 {
		id := fmt.Sprintf("request-%d", n)
		batch, callErr := sdk.Call(ctx, &v1.Request{Probe: "processes", Id: id})
		if callErr != nil || batch == nil || len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetId() != id {
			t.Fatalf("Call after cancel: batch=%v err=%v", batch, callErr)
		}
	}
}

func receiveOrderedBatches(ctx context.Context, t *testing.T, stream *client.Subscription, batches []*v1.Batch) {
	t.Helper()
	for n, want := range batches {
		got, err := stream.Recv(ctx)
		if err != nil || !proto.Equal(got, want) {
			t.Fatalf("Recv %d = %v, %v; want %v", n, got, err, want)
		}
	}
}

func assertHistoryTerminal(t *testing.T, err, terminal error) {
	t.Helper()
	if terminal == nil {
		if !errors.Is(err, io.EOF) {
			t.Fatalf("terminal = %v, want EOF", err)
		}
		return
	}
	var status *client.Error
	if !errors.As(err, &status) || status.Code != v1.Code_RESOURCE_EXHAUSTED ||
		status.Message != "bounded history exhausted" {
		t.Fatalf("terminal = %v, want structured RESOURCE_EXHAUSTED", err)
	}
}

func TestClientWatchReturnsTerminalStatusAfterOrderedBatches(t *testing.T) {
	t.Parallel()
	for _, terminal := range []error{nil, &protocol.Error{Code: v1.Code_RESOURCE_EXHAUSTED, Message: "bounded history exhausted"}} {
		t.Run(fmt.Sprintf("terminal=%v", terminal), func(t *testing.T) {
			t.Parallel()
			gap := event(v1.EventKind_GAP, 11)
			gap.SyncState = v1.SyncState_GAP_DETECTED
			gap.Lost = 7
			batches := []*v1.Batch{
				event(v1.EventKind_SNAPSHOT_START, 9),
				event(v1.EventKind_SNAPSHOT, 9, processRecord("a", 1, 1, "a")),
				event(v1.EventKind_SNAPSHOT_END, 9),
				event(v1.EventKind_DELETE, 10, &v1.Record{Id: "a"}),
				gap,
			}
			batches[1].Metadata = &v1.Metadata{
				Partial:     true,
				Limitations: []string{"ownership restricted"},
				Source:      "native",
			}
			batches[1].SyncState = v1.SyncState_PARTIAL
			batches[2].SyncState = v1.SyncState_PARTIAL
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				for _, batch := range batches {
					if err := emit(batch); err != nil {
						return err
					}
				}
				return terminal
			})
			stream, err := sdk.Watch(ctx, &v1.Request{Probe: "processes", Operation: v1.Operation_HISTORY})
			if err != nil {
				t.Fatalf("Watch HISTORY: %v", err)
			}
			defer stream.Close()
			receiveOrderedBatches(ctx, t, stream, batches)
			_, err = stream.Recv(ctx)
			assertHistoryTerminal(t, err, terminal)
		})
	}
}

func TestViewNewInstanceRequiresCompleteFreshSnapshot(t *testing.T) {
	t.Parallel()
	var view client.View
	old := processRecord("old", 1, 1, "old")
	seedView(t, &view, 10, old)
	fresh := processRecord("fresh", 2, 2, "new-instance")
	changed := event(v1.EventKind_CREATE, 11, fresh)
	changed.InstanceId = "replacement-instance"
	if err := view.Apply(changed); !errors.Is(err, client.ErrResync) {
		t.Fatalf("delta from replacement instance = %v, want ErrResync", err)
	}
	assertView(t, &view, 10, v1.SyncState_SYNC_RESYNC_REQUIRED, old)
	for _, batch := range []*v1.Batch{event(v1.EventKind_SNAPSHOT_START, 2), event(v1.EventKind_SNAPSHOT, 2, fresh)} {
		batch.InstanceId = "replacement-instance"
		apply(t, &view, batch)
	}
	records, instance, sequence, recoveryState := view.Snapshot()
	if recoveryState != v1.SyncState_SYNC_RESYNC_REQUIRED {
		t.Fatalf("incomplete replacement snapshot cleared resync: %v", recoveryState)
	}
	if instance != testInstance || sequence != 10 || len(records) != 1 || !proto.Equal(records[0], old) {
		t.Fatalf(
			"replacement instance leaked before commit: records=%v instance=%q sequence=%d",
			records,
			instance,
			sequence,
		)
	}
	end := event(v1.EventKind_SNAPSHOT_END, 2)
	end.InstanceId = "replacement-instance"
	apply(t, &view, end)
	records, instance, sequence, state := view.Snapshot()
	if instance != "replacement-instance" || sequence != 2 || state != v1.SyncState_SYNCHRONIZED || len(records) != 1 ||
		!proto.Equal(records[0], fresh) {
		t.Fatalf(
			"replacement snapshot not committed: records=%v instance=%q sequence=%d state=%v",
			records,
			instance,
			sequence,
			state,
		)
	}
	deleted := event(v1.EventKind_DELETE, 3, &v1.Record{Id: fresh.GetId()})
	deleted.InstanceId = "replacement-instance"
	apply(t, &view, deleted)
}

func TestClientConcurrentRequestsKeepResponseOwnership(t *testing.T) {
	t.Parallel()
	arrived := make(chan string, 4)
	release := make(chan struct{})
	sdk, ctx := pipeClient(t, func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		arrived <- request.GetId()
		select {
		case <-release:
			return emit(event(v1.EventKind_SNAPSHOT, 1, processRecord(request.GetId(), 42, 1, request.GetId())))
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	type result struct {
		id    string
		batch *v1.Batch
		err   error
	}
	results := make(chan result, 4)
	for n := range 4 {
		id := fmt.Sprintf("parallel-%d", n)
		go func() {
			batch, err := sdk.Call(ctx, &v1.Request{Probe: "processes", Operation: v1.Operation_GET, Id: id})
			results <- result{id, batch, err}
		}()
	}
	seen := make(map[string]bool)
	for range 4 {
		select {
		case id := <-arrived:
			if seen[id] {
				t.Fatalf("request %q delivered twice", id)
			}
			seen[id] = true
		case <-ctx.Done():
			t.Fatal("independent requests did not reach handlers concurrently")
		}
	}
	close(release)
	for range 4 {
		select {
		case got := <-results:
			if got.err != nil || got.batch == nil || len(got.batch.GetRecords()) != 1 ||
				got.batch.GetRecords()[0].GetId() != got.id ||
				got.batch.GetRecords()[0].GetProcess().GetName() != got.id {
				t.Fatalf("multiplexed response for %q: batch=%v err=%v", got.id, got.batch, got.err)
			}
			got.batch.Records[0].GetProcess().Name = "caller-owned"
		case <-ctx.Done():
			t.Fatal("concurrent calls did not finish")
		}
	}
}

func unaryTerminalHandler(mode string) protocol.Handler {
	return func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		if mode == "empty" {
			return nil
		}
		if err := emit(event(v1.EventKind_SNAPSHOT, 1)); err != nil {
			return err
		}
		if mode == "extra batch" {
			return emit(event(v1.EventKind_SNAPSHOT, 1))
		}
		return &protocol.Error{Code: v1.Code_PERMISSION_DENIED, Message: "collection permission revoked"}
	}
}

func TestClientUnaryWaitsForTerminalStatus(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"empty", "extra batch", "error after batch"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, unaryTerminalHandler(mode))
			batch, err := sdk.Call(ctx, &v1.Request{Probe: "processes"})
			if err == nil || batch != nil {
				t.Fatalf("invalid unary %q returned success: batch=%v err=%v", mode, batch, err)
			}
			var status *client.Error
			if !errors.As(err, &status) {
				t.Fatalf("unary failure lacks structured status: %v", err)
			}
			if mode == "error after batch" &&
				(status.Code != v1.Code_PERMISSION_DENIED || status.Message != "collection permission revoked") {
				t.Fatalf("terminal error lost after batch: %v", err)
			}
		})
	}
}

func TestClientRejectsInvalidOperationsWithoutPoisoningConnection(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		return emit(event(v1.EventKind_SNAPSHOT, 1))
	})
	assertInvalid := func(err error) {
		t.Helper()
		var status *client.Error
		if !errors.As(err, &status) || status.Code != v1.Code_INVALID_ARGUMENT {
			t.Fatalf("invalid SDK operation = %v, want structured INVALID_ARGUMENT", err)
		}
	}
	for _, request := range []*v1.Request{nil, {Probe: "processes", Operation: v1.Operation_WATCH}, {Probe: "processes", Operation: v1.Operation_HISTORY}} {
		_, err := sdk.Call(ctx, request)
		assertInvalid(err)
	}
	for _, request := range []*v1.Request{nil, {Probe: "processes", Operation: v1.Operation_LIST}, {Probe: "processes", Operation: v1.Operation_GET}, {Probe: "processes", Operation: v1.Operation_EXECUTE}} {
		_, err := sdk.Watch(ctx, request)
		assertInvalid(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sdk.Call(cancelled, &v1.Request{Probe: "processes"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Call with cancelled context = %v, want context.Canceled", err)
	}
	if batch, err := sdk.Processes(ctx); err != nil || batch == nil {
		t.Fatalf("valid Call after local errors: batch=%v err=%v", batch, err)
	}
}

// A host deadline longer than the broker accepts (an SDK's ten minutes) is cut
// to the protocol limit by every typed method, never refused as over limits.
func TestTypedMethodsCutALongDeadlineToTheLimit(t *testing.T) {
	t.Parallel()
	captured := make(chan *v1.Request, 1)
	sdk, _ := pipeClient(t, func(_ context.Context, got *v1.Request, emit func(*v1.Batch) error) error {
		captured <- proto.Clone(got).(*v1.Request)
		return emit(event(v1.EventKind_SNAPSHOT, 1))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	_, _ = sdk.Processes(ctx)
	if got := (<-captured).GetTimeoutMs(); got != protocol.MaxRequestTimeoutMs {
		t.Fatalf("timeout %d ms, want %d", got, protocol.MaxRequestTimeoutMs)
	}
}
