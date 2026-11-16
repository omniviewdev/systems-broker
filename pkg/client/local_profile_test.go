package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

type localWatchProfile struct {
	Phase                  string  `json:"phase"`
	ElapsedNS              int64   `json:"elapsed_ns"`
	Drains                 uint64  `json:"drains"`
	Batches                uint64  `json:"batches"`
	RecordDeliveries       uint64  `json:"record_deliveries"`
	ProcessCount           int     `json:"process_count"`
	UnknownLifetimes       int     `json:"unknown_lifetimes"`
	ApplyNS                int64   `json:"apply_ns"`
	ViewSnapshotNS         int64   `json:"view_snapshot_ns"`
	Sequence               uint64  `json:"sequence"`
	SourceGeneration       string  `json:"source_generation"`
	SyncState              string  `json:"sync_state"`
	ReceiverHeapBytes      uint64  `json:"receiver_heap_bytes"`
	ReceiverAllocatedBytes uint64  `json:"receiver_allocated_bytes"`
	ReceiverAllocations    uint64  `json:"receiver_allocations"`
	ReceiverGoroutines     int     `json:"receiver_goroutines"`
	BrokerCPUNS            *uint64 `json:"broker_cpu_ns"`
	BrokerRSSBytes         *uint64 `json:"broker_rss_bytes"`
	BrokerHeapBytes        uint64  `json:"broker_heap_bytes"`
	BrokerAllocatedBytes   uint64  `json:"broker_allocated_bytes"`
	BrokerGoroutines       uint64  `json:"broker_goroutines"`
	BrokerCollectionEndNS  int64   `json:"broker_collection_end_unix_ns"`
}

// TestLocalProcessWatchProfile observes only an explicitly supplied real broker.
// Standard test runs skip it. CPU/heap profiles describe this SDK consumer process;
// native broker CPU and memory counters accompany each logged phase endpoint.
func TestLocalProcessWatchProfile(t *testing.T) {
	t.Parallel()
	path := os.Getenv("BROKER_PROFILE_BINARY")
	if path == "" {
		t.Skip("set BROKER_PROFILE_BINARY to an existing native broker executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	sdk, err := client.Local(ctx, path, &client.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer sdk.Close()
	var view client.View
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	logLocalWatchProfile(ctx, t, sdk, &view, &before, &localWatchProfile{Phase: "before"})
	started := time.Now()
	subscription, err := sdk.Watch(ctx, &v1.Request{
		Probe: "processes", Operation: v1.Operation_WATCH, IntervalMs: 1000, Fields: []string{"cpu_cores"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	initial := &localWatchProfile{Phase: "snapshot"}
	complete := false
	for !complete {
		complete = applyProfileDrain(ctx, t, subscription, &view, initial)
	}
	initial.ElapsedNS = time.Since(started).Nanoseconds()
	logLocalWatchProfile(ctx, t, sdk, &view, &before, initial)
	steadyCtx, stopSteady := context.WithTimeout(ctx, 10*time.Second)
	defer stopSteady()
	steady := &localWatchProfile{Phase: "steady"}
	started = time.Now()
	for steadyCtx.Err() == nil {
		batches, recvErr := subscription.RecvBatch(steadyCtx)
		if errors.Is(recvErr, context.DeadlineExceeded) && steadyCtx.Err() != nil {
			break
		}
		if recvErr != nil {
			t.Fatalf("real process watch stopped: %v", recvErr)
		}
		applyProfileBatches(t, &view, batches, steady)
	}
	steady.ElapsedNS = time.Since(started).Nanoseconds()
	logLocalWatchProfile(ctx, t, sdk, &view, &before, steady)
}

func applyProfileDrain(ctx context.Context, t *testing.T, subscription *client.Subscription,
	view *client.View, profile *localWatchProfile) bool {
	t.Helper()
	batches, err := subscription.RecvBatch(ctx)
	if err != nil {
		t.Fatalf("real process snapshot stopped: %v", err)
	}
	return applyProfileBatches(t, view, batches, profile)
}

func applyProfileBatches(t *testing.T, view *client.View, batches []*v1.Batch,
	profile *localWatchProfile) bool {
	t.Helper()
	if len(batches) == 0 || len(batches) > 8 {
		t.Fatalf("unbounded native drain: %d", len(batches))
	}
	profile.Drains++
	profile.Batches += uint64(len(batches))
	committed, changed := false, false
	for _, batch := range batches {
		if batch.GetLost() != 0 {
			t.Fatalf("real process watch reported known loss: %d", batch.GetLost())
		}
		started := time.Now()
		if err := view.Apply(batch); err != nil {
			t.Fatalf("real process continuity: kind=%s sequence=%d error=%v",
				batch.GetKind(), batch.GetSequence(), err)
		}
		profile.ApplyNS += time.Since(started).Nanoseconds()
		profile.RecordDeliveries += uint64(len(batch.GetRecords()))
		kind := batch.GetKind()
		committed = committed || kind == v1.EventKind_SNAPSHOT_END
		changed = changed || kind == v1.EventKind_SNAPSHOT_END || kind == v1.EventKind_CREATE ||
			kind == v1.EventKind_UPDATE || kind == v1.EventKind_DELETE
	}
	if changed {
		started := time.Now()
		records, _, sequence, state := view.Snapshot()
		profile.ViewSnapshotNS += time.Since(started).Nanoseconds()
		profile.ProcessCount, profile.Sequence, profile.SyncState = len(records), sequence, state.String()
		profile.UnknownLifetimes = 0
		for _, record := range records {
			if record.GetProcess().GetRef() == nil {
				profile.UnknownLifetimes++
			}
		}
	}
	return committed
}

func logLocalWatchProfile(ctx context.Context, t *testing.T, sdk *client.Client, view *client.View,
	before *runtime.MemStats, profile *localWatchProfile) {
	t.Helper()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	profile.ReceiverHeapBytes = after.HeapAlloc
	profile.ReceiverAllocatedBytes = after.TotalAlloc - before.TotalAlloc
	profile.ReceiverAllocations = after.Mallocs - before.Mallocs
	profile.ReceiverGoroutines = runtime.NumGoroutine()
	if token, err := view.ResumeToken(); err == nil {
		profile.SourceGeneration = token.SourceGeneration
	}
	// Keep diagnostic endpoint snapshots outside the runtime's 250ms reuse interval.
	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	batch, err := sdk.Call(ctx, &v1.Request{Probe: "diagnostics", Limit: 1})
	if err != nil {
		t.Fatalf("native broker diagnostics: %v", err)
	}
	var diagnostic *v1.Diagnostics
	for _, record := range batch.GetRecords() {
		if record.GetDiagnostics() != nil {
			diagnostic = record.GetDiagnostics()
			break
		}
	}
	if diagnostic == nil {
		t.Fatal("native broker omitted diagnostics")
	}
	profile.BrokerCPUNS = diagnostic.CpuNs
	profile.BrokerRSSBytes = diagnostic.RssBytes
	profile.BrokerHeapBytes = diagnostic.GetHeapBytes()
	profile.BrokerAllocatedBytes = diagnostic.GetAllocatedBytes()
	profile.BrokerGoroutines = diagnostic.GetGoroutines()
	profile.BrokerCollectionEndNS = batch.GetCollectionEndUnixNano()
	encoded, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(string(encoded))
	*before = after
}
