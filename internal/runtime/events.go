package runtime

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (r *Runtime) event(
	ctx context.Context,
	q *v1.Request,
	probe extension.Probe,
	emit func(*v1.Batch) error,
) error {
	if q.GetOperation() == v1.Operation_HISTORY {
		return r.history(q, emit)
	}
	if q.GetOperation() != v1.Operation_WATCH {
		return extension.Status(v1.Code_UNSUPPORTED, "event source requires watch/history")
	}
	g, err := r.acquire(q, probe)
	if err != nil {
		return err
	}
	defer r.release(g)

	sub, boundary, err := r.subscribeEvents(ctx, g)
	if err != nil {
		return err
	}
	defer r.unsubscribe(g, sub)
	if resumeRequest(q) {
		if err = replayThrough(g.journal, q.GetAfterSequence(), boundary, emit); err != nil {
			return err
		}
	}

	return r.watchEvents(ctx, sub, boundary, emit)
}

func (r *Runtime) subscribeEvents(ctx context.Context, g *group) (*subscriber, uint64, error) {
	for {
		r.mu.Lock()
		if !g.stopping {
			break
		}
		done := g.eventDone
		r.mu.Unlock()
		if err := r.waitReady(ctx, done); err != nil {
			return nil, 0, err
		}
	}
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	if r.closed {
		return nil, 0, extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	if r.subscriptions >= r.opts.MaxSubscriptions {
		return nil, 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "subscription limit")
	}

	sub := &subscriber{updates: make(chan *snapshot, eventQueueDepth), failed: make(chan struct{})}
	g.subscribers[sub] = struct{}{}
	r.subscriptions++
	_, boundary, _ := g.journal.Bounds()
	if !g.running {
		r.startEventsLocked(g)
	}

	return sub, boundary, nil
}

func (r *Runtime) startEventsLocked(g *group) {
	ctx, cancel := context.WithCancel(r.ctx)
	g.cancel = cancel
	g.running = true
	g.eventDone = make(chan struct{})
	r.wg.Add(1)
	go r.runEvents(ctx, g)
}

func (r *Runtime) runEvents(ctx context.Context, g *group) {
	defer r.wg.Done()
	request := proto.CloneOf(g.request)
	request.Operation = v1.Operation_WATCH
	source, ok := g.probe.(extension.EventProbe)
	if !ok {
		r.finishEvents(g, extension.Status(v1.Code_INTERNAL, "probe omitted event source"))
		return
	}
	err := source.Run(ctx, request, func(batch *v1.Batch) error {
		return r.publishEvent(ctx, g, batch)
	})
	if err == nil {
		err = ctx.Err()
	}
	r.finishEvents(g, err)
}

func (r *Runtime) publishEvent(ctx context.Context, g *group, original *v1.Batch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if original == nil {
		return extension.Status(v1.Code_INTERNAL, "native source returned no event")
	}
	if hasPackageManagementBatch(original) {
		return extension.Status(v1.Code_INTERNAL, "package management cannot enter a telemetry journal")
	}
	if hasProcessDetailBatch(original) {
		return extension.Status(v1.Code_INTERNAL, "process detail cannot enter a telemetry journal")
	}
	if hasProcessInventoryBatch(original) {
		return extension.Status(v1.Code_INTERNAL, "process inventory cannot enter a telemetry journal")
	}
	if hasProcessIconsBatch(original) {
		return extension.Status(v1.Code_INTERNAL, "process icon data cannot enter a telemetry journal")
	}
	if hasServiceProcessesBatch(original) {
		return extension.Status(v1.Code_INTERNAL, "service process membership cannot enter a telemetry journal")
	}
	if nativelog.HasBatch(original) {
		return extension.Status(v1.Code_INTERNAL, "native logs cannot enter a telemetry journal")
	}
	for _, record := range original.GetRecords() {
		if record.GetProcess().GetIconKey() != "" {
			return extension.Status(v1.Code_INTERNAL, "process icon keys require a fresh process snapshot")
		}
	}
	batch := copyEnvelope(original)
	batch.Records = original.GetRecords()
	batch.NextCursor = original.GetNextCursor()
	batch.Kind = original.GetKind()
	batch.InstanceId = r.instance
	batch.SourceGeneration = g.generation

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	_, last, _ := g.journal.Bounds()
	if last == ^uint64(0) {
		return extension.Status(v1.Code_DATA_GAP, "native journal sequence exhausted")
	}
	batch.Sequence = last + 1
	if proto.Size(batch) > maxBatchBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native event exceeds budget")
	}
	// Append and subscriber registration share this lock. No event can land on both sides
	// of a subscriber's replay/live boundary.
	stored, err := g.journal.Append(batch)
	if err != nil {
		return extension.Status(v1.Code_DATA_GAP, "native journal overflow")
	}
	delete(r.health, g.request.GetProbe())
	update := &snapshot{batch: stored}
	for sub := range g.subscribers {
		r.enqueueLocked(sub, update)
	}

	return nil
}

func (r *Runtime) finishEvents(g *group, err error) {
	if err == nil {
		err = extension.Status(v1.Code_RESOURCE_GONE, "native event source ended")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	g.running = false
	if g.cancel != nil {
		g.cancel()
	}
	g.cancel = nil
	g.stopping = false
	g.lastUsed = time.Now()
	close(g.eventDone)
	r.updateHealthLocked(g.request.GetProbe(), err)
	update := &snapshot{err: err}
	for sub := range g.subscribers {
		r.enqueueLocked(sub, update)
	}
}

func (r *Runtime) watchEvents(
	ctx context.Context,
	sub *subscriber,
	previous uint64,
	emit func(*v1.Batch) error,
) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-sub.failed:
			return extension.Status(v1.Code_DATA_GAP, "native event subscriber overflow")
		case update := <-sub.updates:
			if update.err != nil {
				return update.err
			}
			if previous == ^uint64(0) || update.batch.GetSequence() != previous+1 {
				return extension.Status(v1.Code_DATA_GAP, "native event sequence discontinuity")
			}
			if err := emit(update.batch); err != nil {
				return err
			}
			previous = update.batch.GetSequence()
		}
	}
}
