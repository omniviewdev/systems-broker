package main

import (
	"context"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const (
	diagnosticMidpointDivisor = 2
	maxSlowDrainBatches       = 64
)

type measurement struct {
	client         *client.Client
	e              *evidence
	sample         int
	lastDiagnostic time.Time
}

type diagnosticSample struct {
	RequestStartNS        int64   `json:"request_start_since_run_ns"`
	RequestElapsedNS      int64   `json:"request_elapsed_ns"`
	CollectionStartUnixNS int64   `json:"collection_start_unix_ns"`
	CollectionEndUnixNS   int64   `json:"collection_end_unix_ns"`
	ObservedUnixNS        int64   `json:"observed_unix_ns"`
	Goroutines            uint64  `json:"goroutines"`
	HeapBytes             uint64  `json:"heap_bytes"`
	AllocatedBytes        uint64  `json:"allocated_bytes"`
	GCCycles              uint64  `json:"gc_cycles"`
	RSSBytes              *uint64 `json:"rss_bytes"`
	RSSStatus             string  `json:"rss_status"`
	CPUNS                 *uint64 `json:"cpu_ns"`
	CPUStatus             string  `json:"cpu_status"`
	ActiveStreams         uint32  `json:"active_streams"`
	ActiveProbes          uint32  `json:"active_probes"`
	Collections           uint64  `json:"collections"`
	CollectionErrors      uint64  `json:"collection_errors"`
	CollectionNS          uint64  `json:"collection_ns"`
	Backpressure          uint64  `json:"backpressure"`
	HistoryBytes          uint64  `json:"history_bytes"`
	DroppedEvents         uint64  `json:"dropped_events"`
	EncodedBytes          uint64  `json:"encoded_bytes"`
	QueueDepth            uint64  `json:"queue_depth"`
	midpoint              time.Time
}

func (m *measurement) diagnostics(ctx context.Context) (*diagnosticSample, error) {
	// LIST can reuse a snapshot for the runtime's 250ms minimum interval.
	// Space endpoint requests outside measured intervals to avoid cache reuse.
	if remaining := time.Until(m.lastDiagnostic.Add(freshDiagnosticGap)); remaining > 0 {
		if err := waitDuration(ctx, remaining); err != nil {
			return nil, err
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	start := time.Now()
	batch, err := m.client.Call(callCtx, &v1.Request{Probe: "diagnostics", Limit: 1})
	end := time.Now()
	m.lastDiagnostic = end
	if err != nil {
		return nil, err
	}
	var value *v1.Diagnostics
	for _, record := range batch.GetRecords() {
		if record.GetDiagnostics() != nil {
			value = record.GetDiagnostics()
			break
		}
	}
	if value == nil {
		return nil, errors.New("broker diagnostics returned no diagnostic record")
	}
	return &diagnosticSample{
		RequestStartNS:        start.Sub(m.e.start).Nanoseconds(),
		RequestElapsedNS:      end.Sub(start).Nanoseconds(),
		CollectionStartUnixNS: batch.GetCollectionStartUnixNano(),
		CollectionEndUnixNS:   batch.GetCollectionEndUnixNano(),
		ObservedUnixNS:        batch.GetMetadata().GetObservedUnixNano(),
		Goroutines:            value.GetGoroutines(),
		HeapBytes:             value.GetHeapBytes(),
		AllocatedBytes:        value.GetAllocatedBytes(),
		GCCycles:              value.GetGcCycles(),
		RSSBytes:              value.RssBytes,
		RSSStatus:             optionalStatus(value.RssBytes),
		CPUNS:                 value.CpuNs,
		CPUStatus:             optionalStatus(value.CpuNs),
		ActiveStreams:         value.GetActiveStreams(),
		ActiveProbes:          value.GetActiveProbes(),
		Collections:           value.GetCollections(),
		CollectionErrors:      value.GetCollectionErrors(),
		CollectionNS:          value.GetCollectionNs(),
		Backpressure:          value.GetBackpressure(),
		HistoryBytes:          value.GetHistoryBytes(),
		DroppedEvents:         value.GetDroppedEvents(),
		EncodedBytes:          value.GetEncodedBytes(),
		QueueDepth:            value.GetQueueDepth(),
		midpoint:              start.Add(end.Sub(start) / diagnosticMidpointDivisor),
	}, nil
}

func optionalStatus[T ~uint32 | ~uint64](value *T) string {
	if value == nil {
		return "unknown_native_counter_unavailable"
	}
	return "available"
}

func deltaCounter(before, after uint64) *uint64 {
	if after < before {
		return nil
	}
	value := after - before
	return &value
}

func cpuUsage(before, after *diagnosticSample) (*uint64, *float64, string) {
	if before.CPUNS == nil || after.CPUNS == nil {
		return nil, nil, "unknown_native_counter_unavailable"
	}
	if before.CollectionEndUnixNS == 0 || before.CollectionEndUnixNS == after.CollectionEndUnixNS {
		return nil, nil, "unknown_collection_timestamp_missing_or_cached"
	}
	elapsed := after.midpoint.Sub(before.midpoint).Nanoseconds()
	delta := deltaCounter(*before.CPUNS, *after.CPUNS)
	if elapsed <= 0 || delta == nil {
		return nil, nil, "unknown_elapsed_or_counter_reset"
	}
	cores := float64(*delta) / float64(elapsed)
	return delta, &cores, "available_one_core_normalized"
}

func (m *measurement) phase(
	ctx context.Context,
	name string,
	duration time.Duration,
	queries []*v1.Request,
	slow bool,
) error {
	before, err := m.diagnostics(ctx)
	if err != nil {
		return err
	}
	watchCtx, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan *streamSummary, len(queries))
	started := time.Now()
	var delayed *client.Subscription
	var delayedStart time.Time
	healthy := 0
	for i, query := range queries {
		opened := time.Now()
		requestCtx := watchCtx
		if slow && i == len(queries)-1 {
			requestCtx = ctx
		}
		subscription, openErr := m.client.Watch(requestCtx, query)
		if openErr != nil {
			return openErr
		}
		if slow && i == len(queries)-1 {
			delayed = subscription
			delayedStart = opened
			defer delayed.Close()
		} else {
			healthy++
			go func(index int, q *v1.Request, sub *client.Subscription, start time.Time) {
				results <- consume(watchCtx, index, q, sub, start)
			}(i, query, subscription, opened)
		}
	}
	if err = waitDuration(ctx, time.Until(started.Add(duration))); err != nil {
		return err
	}
	intervalEnd := time.Now()
	// Keep healthy receivers and the delayed stream active for endpoint gauges.
	// This request occurs after the advertised request-free/observation interval.
	after, err := m.diagnostics(ctx)
	stop()
	if err != nil {
		return err
	}
	streams := make([]*streamSummary, healthy)
	streamErrors := 0
	for range healthy {
		result := <-results
		streams[result.Index] = result
		if result.Status != "observation_stopped" {
			streamErrors++
		}
	}
	var delayedResult any
	if delayed != nil {
		delayedResult = drainSlow(ctx, m.client, delayed, time.Since(delayedStart))
	}
	cpuNS, cores, cpuStatus := cpuUsage(before, after)
	return m.e.emit("phase", m.sample, map[string]any{
		"name":                        name,
		"interval_start_utc":          started.UTC().Format(time.RFC3339Nano),
		"interval_start_since_run_ns": started.Sub(m.e.start).Nanoseconds(),
		"interval_elapsed_ns": intervalEnd.Sub(started).
			Nanoseconds(),
		"requested_interval_ns":       duration.Nanoseconds(),
		"counter_elapsed_ns":          after.midpoint.Sub(before.midpoint).Nanoseconds(),
		"counter_clock":               "midpoints of client monotonic diagnostic request/response brackets; not server wall timestamps",
		"diagnostic_before":           before,
		"diagnostic_after":            after,
		"cpu_delta_ns":                cpuNS,
		"cpu_one_core_fraction":       cores,
		"cpu_status":                  cpuStatus,
		"allocated_bytes_delta":       deltaCounter(before.AllocatedBytes, after.AllocatedBytes),
		"gc_cycles_delta":             deltaCounter(before.GCCycles, after.GCCycles),
		"collections_delta":           deltaCounter(before.Collections, after.Collections),
		"collection_errors_delta":     deltaCounter(before.CollectionErrors, after.CollectionErrors),
		"collection_ns_delta":         deltaCounter(before.CollectionNS, after.CollectionNS),
		"backpressure_delta":          deltaCounter(before.Backpressure, after.Backpressure),
		"dropped_events_delta":        deltaCounter(before.DroppedEvents, after.DroppedEvents),
		"encoded_payload_bytes_delta": deltaCounter(before.EncodedBytes, after.EncodedBytes),
		"streams":                     streams,
		"stream_errors_observed":      streamErrors,
		"slow_consumer":               delayedResult,
		"instrumentation":             "no diagnostics inside interval; endpoints include ReadMemStats/native self-query cost; watch setup is inside interval; receivers continue through end diagnostic, then stop; slow drain and peer unary occur afterward",
	})
}

func waitDuration(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type streamSummary struct {
	Index                   int               `json:"index"`
	Probe                   string            `json:"probe"`
	IntervalMS              uint32            `json:"interval_ms"`
	Status                  string            `json:"status"`
	Error                   string            `json:"error,omitempty"`
	ReceiveElapsedNS        int64             `json:"receive_elapsed_ns"`
	Batches                 uint64            `json:"batches"`
	RecordsDelivered        uint64            `json:"record_payloads_delivered"`
	ProtobufPayloadBytes    uint64            `json:"protobuf_payload_bytes"`
	FirstSnapshotNS         *int64            `json:"first_committed_snapshot_ns"`
	FinalCommittedRecords   *int              `json:"final_committed_records"`
	FinalSyncState          string            `json:"final_sync_state"`
	ApplyNS                 int64             `json:"sdk_view_apply_ns"`
	MaxApplyNS              int64             `json:"sdk_view_max_apply_ns"`
	MaxReceiveGapNS         int64             `json:"max_batch_receive_gap_ns"`
	LastReceiveNS           *int64            `json:"last_receive_since_open_ns"`
	LastSequence            uint64            `json:"last_sequence"`
	SourceGeneration        string            `json:"source_generation"`
	SourceGenerationChanges uint64            `json:"source_generation_changes"`
	PartialBatches          uint64            `json:"partial_batches"`
	ReportedLostSum         uint64            `json:"reported_lost_sum"`
	Kinds                   map[string]uint64 `json:"batch_kinds"`
}

func consume(
	ctx context.Context,
	index int,
	query *v1.Request,
	sub *client.Subscription,
	started time.Time,
) *streamSummary {
	defer sub.Close()
	summary := &streamSummary{
		Index:      index,
		Probe:      query.GetProbe(),
		IntervalMS: query.GetIntervalMs(),
		Kinds:      make(map[string]uint64),
	}
	var view client.View
	var last time.Time
	defer summary.finish(&view, started)
	for {
		batch, err := sub.Recv(ctx)
		if err != nil {
			summary.receiveError(ctx, err)
			return summary
		}
		now := time.Now()
		if err = summary.recordBatch(batch, started, last, now); err != nil {
			summary.Status, summary.Error = statusOf(err), errorText(err)
			return summary
		}
		last = now
		if err = summary.applyBatch(&view, batch, started); err != nil {
			summary.Status, summary.Error = "sdk_view_resync_required", errorText(err)
			return summary
		}
	}
}

func (s *streamSummary) finish(view *client.View, started time.Time) {
	s.ReceiveElapsedNS = time.Since(started).Nanoseconds()
	records, _, _, state := view.Snapshot()
	s.FinalSyncState = state.String()
	if s.FirstSnapshotNS != nil {
		count := len(records)
		s.FinalCommittedRecords = &count
	}
}

func (s *streamSummary) receiveError(ctx context.Context, err error) {
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		s.Status = "observation_stopped"
		return
	}
	s.Status, s.Error = statusOf(err), errorText(err)
}

func protobufPayloadSize(batch *v1.Batch) (uint64, error) {
	size := proto.Size(batch)
	if size < 0 {
		return 0, errors.New("protobuf payload size exceeds native integer bounds")
	}
	return uint64(size), nil
}

func (s *streamSummary) recordBatch(batch *v1.Batch, started, last, now time.Time) error {
	payloadBytes, err := protobufPayloadSize(batch)
	if err != nil {
		return err
	}
	s.Batches++
	s.RecordsDelivered += uint64(len(batch.GetRecords()))
	s.ProtobufPayloadBytes += payloadBytes
	s.Kinds[batch.GetKind().String()]++
	s.ReportedLostSum += batch.GetLost()
	if batch.GetMetadata().GetPartial() || batch.GetSyncState() == v1.SyncState_PARTIAL {
		s.PartialBatches++
	}
	if !last.IsZero() {
		s.MaxReceiveGapNS = max(s.MaxReceiveGapNS, now.Sub(last).Nanoseconds())
	}
	if s.LastReceiveNS == nil {
		s.LastReceiveNS = new(int64)
	}
	*s.LastReceiveNS = now.Sub(started).Nanoseconds()
	if s.SourceGeneration != "" && s.SourceGeneration != batch.GetSourceGeneration() {
		s.SourceGenerationChanges++
	}
	s.SourceGeneration = batch.GetSourceGeneration()
	s.LastSequence = batch.GetSequence()
	return nil
}

func (s *streamSummary) applyBatch(view *client.View, batch *v1.Batch, started time.Time) error {
	applyStart := time.Now()
	err := view.Apply(batch)
	applyNS := time.Since(applyStart).Nanoseconds()
	s.ApplyNS += applyNS
	s.MaxApplyNS = max(s.MaxApplyNS, applyNS)
	if err != nil {
		return err
	}
	if batch.GetKind() == v1.EventKind_SNAPSHOT_END && s.FirstSnapshotNS == nil {
		elapsed := time.Since(started).Nanoseconds()
		s.FirstSnapshotNS = &elapsed
	}
	return nil
}

func statusOf(err error) string {
	if err == nil {
		return "ok"
	}
	if remote, ok := errors.AsType[*client.Error](err); ok {
		return remote.Code.String()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return statusError
}

func drainSlow(
	ctx context.Context,
	broker *client.Client,
	sub *client.Subscription,
	held time.Duration,
) map[string]any {
	drainCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	status := "unknown_drain_cap_reached"
	var batches, bytes uint64
	for range maxSlowDrainBatches {
		batch, err := sub.Recv(drainCtx)
		if err != nil {
			status = statusOf(err)
			if drainCtx.Err() != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
				status = "unknown_no_terminal_observed_within_drain_deadline"
			}
			break
		}
		batches++
		payloadBytes, sizeErr := protobufPayloadSize(batch)
		if sizeErr != nil {
			status = statusOf(sizeErr)
			break
		}
		bytes += payloadBytes
	}
	_ = sub.Close()
	callCtx, callCancel := context.WithTimeout(ctx, requestTimeout)
	defer callCancel()
	started := time.Now()
	_, err := broker.Call(callCtx, &v1.Request{Probe: "host.metrics", Limit: 1})
	return map[string]any{
		"no_recv_elapsed_ns":             held.Nanoseconds(),
		"drained_batches":                batches,
		"drained_protobuf_payload_bytes": bytes,
		"terminal_status":                status,
		"peer_unary_status_after_hold":   statusOf(err),
		"peer_unary_elapsed_ns":          time.Since(started).Nanoseconds(),
		scopeKey:                         "SDK receiver deliberately unread; SDK receive-queue cancellation and broker backpressure are distinct; no overflow is assumed",
	}
}
