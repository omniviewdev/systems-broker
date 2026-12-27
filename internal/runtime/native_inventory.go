package runtime

import (
	"context"
	"strconv"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (r *Runtime) handleNativeInventory(
	ctx context.Context, q *v1.Request, source extension.NativeInventoryProbe, emit func(*v1.Batch) error,
) error {
	if resumeRequest(q) {
		return extension.Status(
			v1.Code_RESYNC_REQUIRED,
			"native inventory requires a fresh watch; replay is unavailable",
		)
	}
	if q.GetIntervalMs() != 0 || len(q.GetFields()) != 0 || q.GetFilter() != nil || q.GetAction() != nil ||
		q.GetRequireFresh() || len(q.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "native inventory does not accept telemetry selectors")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	budget := extension.ResponseBudget(ctx)
	if budget == 0 || budget > maxBatchBytes {
		budget = maxBatchBytes
	}
	if err := checkNativeInventoryRequest(q); err != nil {
		return err
	}
	if q.GetOperation() == v1.Operation_WATCH {
		return r.watchNativeInventory(ctx, source, budget, emit)
	}

	bounded, cancelCollection := context.WithTimeout(ctx, r.opts.CollectionTimeout)
	key, _ := canonical(q)
	start := time.Now()
	batch, err := r.collectNativeInventory(bounded, q, source)
	r.collections.Add(1)
	end := time.Now()
	if elapsed := end.Sub(start); elapsed > 0 {
		r.duration.Add(uint64(elapsed))
	}
	if err == nil {
		err = bounded.Err()
	}
	cancelCollection()
	if err != nil {
		r.failures.Add(1)
		return err
	}
	if batch == nil || len(batch.GetRecords()) > maxSnapshotRecords || proto.Size(batch) > maxNativeSnapshotBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native inventory exceeds snapshot budget")
	}
	out := copyEnvelope(batch)
	out.Records = batch.GetRecords()
	out.InstanceId = r.instance
	out.SourceType = "snapshot"
	r.stampCapture(out, start, end)
	page, err := pageWithin(out, q, key, budget)
	if err != nil {
		return err
	}
	return emit(page)
}

func (r *Runtime) collectNativeInventory(
	ctx context.Context, q *v1.Request, source extension.NativeInventoryProbe,
) (*v1.Batch, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	r.wg.Add(1)
	r.mu.Unlock()
	defer r.wg.Done()
	select {
	case r.workers <- struct{}{}:
		defer func() { <-r.workers }()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.ctx.Done():
		return nil, r.ctx.Err()
	}
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// The worker and runtime wait group own native work, not transport credit.
	return source.Collect(ctx, q)
}

func (r *Runtime) watchNativeInventory(
	ctx context.Context, source extension.NativeInventoryProbe, budget int, emit func(*v1.Batch) error,
) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	if r.subscriptions >= r.opts.MaxSubscriptions || r.nextGeneration == ^uint64(0) {
		r.mu.Unlock()
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native inventory subscription limit")
	}
	r.subscriptions++
	r.nextGeneration++
	generation := strconv.FormatUint(r.nextGeneration, decimalBase)
	r.wg.Add(1)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.subscriptions--
		r.mu.Unlock()
		r.wg.Done()
	}()

	var sequence uint64
	err := source.WatchInventory(ctx, func(batch *v1.Batch) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if batch == nil || batch.GetSyncState() != v1.SyncState_SYNCHRONIZED || batch.GetMetadata().GetPartial() {
			return extension.Status(v1.Code_RESYNC_REQUIRED, "native inventory did not establish a complete cut")
		}
		out := copyEnvelope(batch)
		out.InstanceId = r.instance
		out.SourceGeneration = generation
		out.SourceType = eventSourceMode
		out.Kind = batch.GetKind()
		records := batch.GetRecords()
		if sequence == 0 {
			if out.GetKind() != v1.EventKind_SNAPSHOT {
				return extension.Status(v1.Code_INTERNAL, "native inventory omitted its initial snapshot")
			}
			if len(records) > maxSnapshotRecords ||
				proto.Size(batch) > min(maxNativeSnapshotBytes, r.opts.MaxSnapshotBytes) {
				return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native inventory cut exceeds snapshot budget")
			}
			sequence++
			out.Records = records
			return sendSnapshotWithin(&snapshot{batch: out, sequence: sequence}, budget, emit)
		}
		if kind := out.GetKind(); kind != v1.EventKind_CREATE && kind != v1.EventKind_UPDATE &&
			kind != v1.EventKind_DELETE {
			return extension.Status(v1.Code_DATA_GAP, "native inventory stream lost continuity")
		}
		for len(records) != 0 {
			if sequence == ^uint64(0) {
				return extension.Status(v1.Code_DATA_GAP, "native inventory sequence exhausted")
			}
			sequence++
			chunk := copyEnvelope(out)
			chunk.Kind, chunk.Sequence = out.GetKind(), sequence
			end := recordChunkEnd(records, budget-proto.Size(chunk))
			if end == 0 {
				return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native inventory record exceeds frame budget")
			}
			chunk.Records, records = records[:end], records[end:]
			if err := emit(chunk); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return extension.Status(v1.Code_DATA_GAP, "native inventory source ended; request a fresh cut")
}

// checkNativeInventoryRequest validates the operation shape before any native work starts.
func checkNativeInventoryRequest(q *v1.Request) error {
	operation := q.GetOperation()
	if operation == v1.Operation_LIST && q.GetId() != "" {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "native inventory LIST does not accept an ID")
	}
	if operation == v1.Operation_GET && (q.GetId() == "" || q.GetCursor() != "" || q.GetLimit() != 0) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "native inventory GET requires exactly one ID")
	}
	if operation == v1.Operation_WATCH && (q.GetId() != "" || q.GetCursor() != "" || q.GetLimit() != 0) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "native inventory WATCH requires a complete cut")
	}
	if operation != v1.Operation_LIST && operation != v1.Operation_GET && operation != v1.Operation_WATCH {
		return extension.Status(v1.Code_UNSUPPORTED, "native inventory supports only LIST, GET, and WATCH")
	}
	return nil
}
