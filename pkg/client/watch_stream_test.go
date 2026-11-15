package client_test

import (
	"context"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

type largeProcessSnapshotProbe struct {
	initial *v1.Batch
	next    chan *v1.Batch
	calls   atomic.Uint32
}

func (*largeProcessSnapshotProbe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{Id: "processes", Version: "1", Mode: "polling",
		Operations: []v1.Operation{v1.Operation_LIST, v1.Operation_WATCH}}
}

func (p *largeProcessSnapshotProbe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_AVAILABLE}
}

func (p *largeProcessSnapshotProbe) Collect(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
	if p.calls.Add(1) == 1 {
		return p.initial, nil
	}
	select {
	case batch := <-p.next:
		return batch, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func largeProcessSnapshot(count int, name string) *v1.Batch {
	batch := &v1.Batch{Metadata: &v1.Metadata{Source: "test.process.snapshot"}}
	for index := range count {
		batch.Records = append(batch.GetRecords(), processRecord(
			fmt.Sprintf("process/%05d", index), uint32(index+1), uint64(index+100), name,
		))
	}
	return batch
}

func TestLargeProcessSnapshotSlowSDKDrain(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const recordCount = 4096
	probe := &largeProcessSnapshotProbe{initial: largeProcessSnapshot(recordCount, "before"),
		next: make(chan *v1.Batch, 1)}
	sdk, filled := newLargeProcessSnapshotClient(ctx, t, probe)
	subscription, err := sdk.Watch(ctx, &v1.Request{Probe: "processes", Operation: v1.Operation_WATCH,
		IntervalMs: 250})
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	// Sixteen successful emissions fill eight receive slots and eight sender slots.
	// Do not admit a consumer until the actual runtime publication reaches this point.
	select {
	case <-filled:
	case <-ctx.Done():
		t.Fatal("large snapshot failed before the delayed consumer was admitted")
	}
	if _, err = sdk.Call(ctx, &v1.Request{Probe: "capabilities"}); err != nil {
		t.Fatalf("stalled process snapshot blocked peer unary: %v", err)
	}
	checkLargeProcessPublication(ctx, t, subscription, probe)
}

func newLargeProcessSnapshotClient(
	ctx context.Context,
	t *testing.T,
	probe *largeProcessSnapshotProbe,
) (*client.Client, <-chan struct{}) {
	t.Helper()
	runtime, err := brokerruntime.New(ctx, nil, probe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	streamCtx, cancel := context.WithCancel(ctx)
	local, remote := net.Pipe()
	done := make(chan error, 1)
	filled := make(chan struct{})
	go func() {
		done <- protocol.Serve(streamCtx, remote, protocol.Options{InstanceID: runtime.InstanceID()},
			largeProcessSnapshotHandler(runtime, filled))
	}()
	sdk, err := client.Dial(streamCtx, local, client.Options{})
	if err != nil {
		cancel()
		_ = local.Close()
		_ = remote.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sdk.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("large snapshot session did not stop")
		}
	})
	return sdk, filled
}

func largeProcessSnapshotHandler(runtime *brokerruntime.Runtime, filled chan<- struct{}) protocol.Handler {
	return func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		frames := 0
		return runtime.Handle(ctx, request, func(batch *v1.Batch) error {
			if err := emit(batch); err != nil {
				return err
			}
			frames++
			if request.GetOperation() == v1.Operation_WATCH && frames == 16 {
				close(filled)
			}
			return nil
		})
	}
}

func checkLargeProcessPublication(
	ctx context.Context,
	t *testing.T,
	subscription *client.Subscription,
	probe *largeProcessSnapshotProbe,
) {
	t.Helper()
	var view client.View
	committed := false
	updated := 0
	recordCount := len(probe.initial.GetRecords())
	for updated < recordCount {
		batches, err := subscription.RecvBatch(ctx)
		if err != nil || len(batches) == 0 || len(batches) > 8 {
			t.Fatalf("bounded SDK drain: batches=%d error=%v", len(batches), err)
		}
		for _, batch := range batches {
			var changed int
			committed, changed = applyLargeProcessPublication(t, &view, batch, probe, committed)
			updated += changed
		}
	}
	records, _, _, _ := view.Snapshot()
	if len(records) != recordCount || updated != recordCount {
		t.Fatalf("large publication lost records: snapshot=%d updated=%d", len(records), updated)
	}
	for _, record := range records {
		if record.GetProcess().GetName() != "after" {
			t.Fatalf("ordered publication did not reach process %q", record.GetId())
		}
	}
}

func applyLargeProcessPublication(
	t *testing.T,
	view *client.View,
	batch *v1.Batch,
	probe *largeProcessSnapshotProbe,
	committed bool,
) (bool, int) {
	t.Helper()
	if err := view.Apply(batch); err != nil {
		t.Fatalf("large process continuity: kind=%s sequence=%d error=%v",
			batch.GetKind(), batch.GetSequence(), err)
	}
	switch batch.GetKind() {
	case v1.EventKind_SNAPSHOT_END:
		recordCount := len(probe.initial.GetRecords())
		records, _, _, _ := view.Snapshot()
		if len(records) != recordCount {
			t.Fatalf("snapshot committed %d records, want %d", len(records), recordCount)
		}
		probe.next <- largeProcessSnapshot(recordCount, "after")
		return true, 0
	case v1.EventKind_UPDATE:
		if !committed {
			t.Fatal("update preceded atomic snapshot commit")
		}
		return committed, len(batch.GetRecords())
	case v1.EventKind_SNAPSHOT_START, v1.EventKind_SNAPSHOT, v1.EventKind_CREATE,
		v1.EventKind_DELETE, v1.EventKind_RESET, v1.EventKind_GAP, v1.EventKind_PROGRESS:
		// Only UPDATE contributes to the post-snapshot delivery count.
	}
	return committed, 0
}

func BenchmarkProcessPublicationDrain(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		for _, drain := range []int{1, 8} {
			b.Run(fmt.Sprintf("records=%d/drain=%d", count, drain), func(b *testing.B) {
				benchmarkProcessPublicationDrain(b, count, drain)
			})
		}
	}
}

func benchmarkProcessPublicationDrain(b *testing.B, count, drain int) {
	b.Helper()
	var view client.View
	baseline := largeProcessSnapshot(count, "before")
	for _, batch := range []*v1.Batch{
		event(v1.EventKind_SNAPSHOT_START, 1),
		event(v1.EventKind_SNAPSHOT, 1, baseline.GetRecords()...),
		event(v1.EventKind_SNAPSHOT_END, 1),
	} {
		if err := view.Apply(batch); err != nil {
			b.Fatal(err)
		}
	}
	changed := largeProcessSnapshot(count, "after").GetRecords()
	sequence := uint64(1)
	b.ReportAllocs()
	b.ReportMetric(float64(count), "records/publication")
	for b.Loop() {
		chunks := 0
		for offset := 0; offset < count; offset += 128 {
			sequence++
			end := min(offset+128, count)
			if err := view.Apply(event(v1.EventKind_UPDATE, sequence, changed[offset:end]...)); err != nil {
				b.Fatal(err)
			}
			chunks++
			if chunks%drain == 0 || end == count {
				records, _, _, _ := view.Snapshot()
				if len(records) != count {
					b.Fatal("publication changed process membership")
				}
			}
		}
	}
}
