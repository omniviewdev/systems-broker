package runtime

import (
	"context"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/history"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (r *Runtime) history(q *v1.Request, emit func(*v1.Batch) error) error {
	key, _ := canonical(q)
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	g, err := r.historyGroupLocked(q, key)
	if err != nil {
		r.mu.Unlock()
		return err
	}
	// Hold the group against eviction until Replay has made owned copies.
	batches, err := g.journal.Replay(q.GetAfterSequence(), int(defaultLimit(q.GetLimit())))
	g.lastUsed = time.Now()
	r.mu.Unlock()
	if err != nil {
		return extension.Status(v1.Code_RESYNC_REQUIRED, "history no longer covers requested sequence")
	}
	for _, batch := range batches {
		if err = emit(batch); err != nil {
			return err
		}
	}

	return nil
}

func (r *Runtime) historyGroupLocked(q *v1.Request, queryKey string) (*group, error) {
	for _, g := range r.groups {
		if g.generation != q.GetSourceGeneration() {
			continue
		}
		if g.queryKey != queryKey {
			return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "source generation belongs to a different query")
		}

		return g, nil
	}

	return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "source generation expired; request fresh snapshot")
}

func (r *Runtime) watch(ctx context.Context, q *v1.Request, g *group, emit func(*v1.Batch) error) error {
	current, sub, err := r.subscribePolling(q, g)
	if err != nil {
		return err
	}
	defer r.unsubscribe(g, sub)

	switch {
	case resumeRequest(q):
		err = replayThrough(g.journal, q.GetAfterSequence(), current.sequence, emit)
	default:
		err = sendSnapshot(current, emit)
	}
	if err != nil {
		return err
	}

	return r.watchPolling(ctx, g, sub, emit)
}

func (r *Runtime) subscribePolling(q *v1.Request, g *group) (*snapshot, *subscriber, error) {
	interval := defaultWatchInterval
	if q.GetIntervalMs() != 0 {
		interval = requestInterval(q)
	}
	interval = max(interval, r.opts.MinInterval)
	now := time.Now()
	sub := &subscriber{
		updates:  make(chan *snapshot, pollingQueueDepth),
		failed:   make(chan struct{}),
		interval: interval,
		next:     now.Add(interval),
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, nil, extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	if r.subscriptions >= r.opts.MaxSubscriptions {
		return nil, nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "subscription limit")
	}
	current := g.latest
	if current == nil {
		return nil, nil, extension.Status(v1.Code_INTERNAL, "missing snapshot")
	}
	if current.err != nil {
		return nil, nil, current.err
	}
	sub.sequence = current.sequence
	g.subscribers[sub] = struct{}{}
	r.subscriptions++
	g.next = now.Add(r.opts.MinInterval)

	return current, sub, nil
}

func (r *Runtime) unsubscribe(g *group, sub *subscriber) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(g.subscribers, sub)
	r.subscriptions--
	g.lastUsed = time.Now()
	if !g.eventSource {
		r.releasePublicationLocked(g)
	}
	if g.eventSource && len(g.subscribers) == 0 && g.cancel != nil {
		g.stopping = true
		g.cancel()
	}
}

func (r *Runtime) watchPolling(
	ctx context.Context,
	g *group,
	sub *subscriber,
	emit func(*v1.Batch) error,
) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-sub.failed:
			r.mu.Lock()
			removed := g.removed
			r.mu.Unlock()
			if removed {
				return extension.Status(v1.Code_RESYNC_REQUIRED, "collection policy was unloaded")
			}
			return extension.Status(v1.Code_RESYNC_REQUIRED, "slow subscriber exceeded bounded queue")
		case next := <-sub.updates:
			if next.err != nil {
				return next.err
			}
			if err := r.deliverPolling(ctx, g, sub, next.sequence, emit); err != nil {
				return err
			}
		}
	}
}

// replayThrough drains every retained page up to one captured publication boundary.
// It never treats a truncated replay page as successful catch-up.
func replayThrough(journal *history.Journal, after, boundary uint64, emit func(*v1.Batch) error) error {
	if after > boundary {
		return extension.Status(v1.Code_RESYNC_REQUIRED, "resume sequence exceeds snapshot boundary")
	}
	for after < boundary {
		batches, err := journal.Replay(after, maxReplayBatches)
		if err != nil || len(batches) == 0 {
			return extension.Status(v1.Code_RESYNC_REQUIRED, "subscriber history expired")
		}
		for _, batch := range batches {
			sequence := batch.GetSequence()
			if sequence > boundary {
				return extension.Status(v1.Code_RESYNC_REQUIRED, "subscriber history is discontinuous")
			}
			if sequence != after+1 {
				return extension.Status(v1.Code_RESYNC_REQUIRED, "subscriber history is discontinuous")
			}
			if err = emit(batch); err != nil {
				return err
			}
			after = sequence
			if after == boundary {
				return nil
			}
		}
	}

	return nil
}
