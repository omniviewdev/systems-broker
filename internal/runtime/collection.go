package runtime

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/history"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (r *Runtime) acquire(q *v1.Request, probe extension.Probe) (*group, error) {
	nativeEvents := isEventSource(probe)
	key, queryKey, request := canonicalSource(q, nativeEvents)
	if key == "" {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid collection request")
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	now := time.Now()
	if existing := r.groups[key]; existing != nil {
		if resumeRequest(q) && q.GetSourceGeneration() != existing.generation {
			return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "source generation changed; request fresh snapshot")
		}
		existing.refs++
		existing.lastUsed = now
		if !existing.eventSource && q.GetOperation() != v1.Operation_HISTORY {
			r.refreshLocked(existing, now, q.GetRequireFresh())
		}

		return existing, nil
	}
	if resumeRequest(q) {
		return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "source generation expired; request fresh snapshot")
	}
	if r.nextGeneration == ^uint64(0) {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "source generation limit")
	}
	if len(r.groups) >= r.opts.MaxGroups && !r.evictIdleLocked() {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "shared collector limit")
	}
	r.nextGeneration++

	g := &group{
		key:         key,
		queryKey:    queryKey,
		generation:  strconv.FormatUint(r.nextGeneration, decimalBase),
		request:     request,
		probe:       probe,
		eventSource: nativeEvents,
		journal:     history.New(r.opts.History),
		ready:       make(chan struct{}),
		subscribers: make(map[*subscriber]struct{}),
		refs:        1,
		next:        now,
		lastUsed:    now,
	}
	r.groups[key] = g

	return g, nil
}

func (r *Runtime) refreshLocked(g *group, now time.Time, force bool) {
	if g.running && !g.stopping {
		return
	}
	stale := g.latest == nil || g.latest.err != nil ||
		now.Sub(time.Unix(0, g.latest.batch.GetCollectionEndUnixNano())) > r.opts.MinInterval
	if !force && !stale && !g.stopping {
		return
	}
	select {
	case <-g.ready:
		g.ready = make(chan struct{})
		g.readyOnce = sync.Once{}
	default:
	}
	g.next = now
}

func (r *Runtime) evictIdleLocked() bool {
	var oldest *group
	for _, candidate := range r.groups {
		if candidate.refs != 0 || candidate.running || len(candidate.subscribers) != 0 {
			continue
		}
		if oldest == nil || candidate.lastUsed.Before(oldest.lastUsed) {
			oldest = candidate
		}
	}
	if oldest == nil {
		return false
	}
	r.removeLocked(oldest)

	return true
}

func (r *Runtime) release(g *group) {
	r.mu.Lock()
	defer r.mu.Unlock()
	g.refs--
	g.lastUsed = time.Now()
	if g.refs == 0 && len(g.subscribers) == 0 && g.cancel != nil {
		g.stopping = true
		g.cancel()
	}
}

func (r *Runtime) removeLocked(g *group) {
	r.dropPublicationLocked(g)
	delete(r.groups, g.key)
	if g.lastGood != nil {
		r.snapshotBytes -= g.lastGood.bytes
	}
	g.journal.Close()
}

func (r *Runtime) schedule() {
	defer r.wg.Done()
	ticker := time.NewTicker(schedulerInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case now := <-ticker.C:
			r.scheduleDue(now)
		}
	}
}

func (r *Runtime) scheduleDue(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	for _, g := range r.groups {
		if g.refs == 0 && len(g.subscribers) == 0 {
			if !g.running && now.Sub(g.lastUsed) > idleGroupLifetime {
				r.removeLocked(g)
			}
			continue
		}
		if g.eventSource || g.running || now.Before(g.next) {
			continue
		}
		r.startCollectionLocked(g)
	}
}

func (r *Runtime) startCollectionLocked(g *group) {
	select {
	case r.workers <- struct{}{}:
		ctx, cancel := context.WithTimeout(r.ctx, r.opts.CollectionTimeout)
		g.cancel = cancel
		g.running = true
		r.wg.Add(1)
		previous := g.lastGood
		go r.collect(ctx, cancel, g, previous)
	default:
	}
}

func (r *Runtime) collect(ctx context.Context, cancel context.CancelFunc, g *group, previous *snapshot) {
	defer r.wg.Done()
	defer func() { <-r.workers }()
	defer cancel()

	start := time.Now()
	if r.processIcons != nil && processicon.Requested(g.request) {
		ctx = processicon.WithScan(ctx, r.processIcons, start)
	}
	batch, err := g.probe.Collect(ctx, g.request)
	r.collections.Add(1)
	if err == nil {
		err = ctx.Err()
	}
	current := &snapshot{err: err}
	if err == nil {
		current = r.prepareSnapshot(g, batch, start)
	}
	if current.err == nil {
		proof := confirmMembership(ctx, g, current, previous)
		current.err = retainPartial(current, previous, proof)
	}
	if elapsed := time.Since(start); elapsed > 0 {
		r.duration.Add(uint64(elapsed))
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if g.removed {
		g.running, g.cancel = false, nil
		return
	}
	if g.stopping || r.ctx.Err() != nil {
		r.finishAbandonedLocked(g)
		return
	}
	r.publishCollectionLocked(g, current)
}

func (r *Runtime) prepareSnapshot(g *group, original *v1.Batch, start time.Time) *snapshot {
	if original == nil {
		return &snapshot{err: extension.Status(v1.Code_INTERNAL, "probe returned no snapshot")}
	}
	if hasPackageManagementBatch(original) {
		return &snapshot{
			err: extension.Status(v1.Code_INTERNAL, "package management cannot enter a telemetry snapshot"),
		}
	}
	if hasProcessDetailBatch(original) {
		return &snapshot{err: extension.Status(v1.Code_INTERNAL, "process detail cannot enter a telemetry snapshot")}
	}
	if hasProcessInventoryBatch(original) {
		return &snapshot{err: extension.Status(v1.Code_INTERNAL, "process inventory cannot enter a telemetry snapshot")}
	}
	if hasProcessIconsBatch(original) {
		return &snapshot{err: extension.Status(v1.Code_INTERNAL, "process icon data cannot enter a telemetry snapshot")}
	}
	if hasServiceProcessesBatch(original) {
		return &snapshot{
			err: extension.Status(v1.Code_INTERNAL, "service process membership cannot enter a telemetry snapshot"),
		}
	}
	if nativelog.HasBatch(original) {
		return &snapshot{err: extension.Status(v1.Code_INTERNAL, "native logs cannot enter a telemetry snapshot")}
	}
	if hasCollectionPolicyBatch(original) {
		return &snapshot{
			err: extension.Status(v1.Code_INTERNAL, "collection policy results cannot enter a telemetry snapshot"),
		}
	}
	if len(original.GetRecords()) > maxSnapshotRecords {
		return &snapshot{err: extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native snapshot exceeds budget")}
	}
	batch := copyEnvelope(original)
	batch.Metadata = proto.CloneOf(original.GetMetadata())
	if batch.GetMetadata() == nil {
		batch.Metadata = &v1.Metadata{Source: g.request.GetProbe()}
	}
	batch.Records = sortedRecords(original.GetRecords())
	batch.InstanceId = r.instance
	batch.SourceGeneration = g.generation
	r.stampCapture(batch, start, time.Now())
	batch.SourceType = pollingSource
	if batch.GetMetadata().GetObservedUnixNano() == 0 {
		batch.GetMetadata().ObservedUnixNano = batch.GetCollectionEndUnixNano()
	}
	if batch.GetMetadata().GetPartial() || batch.GetSyncState() == v1.SyncState_PARTIAL {
		batch.GetMetadata().Partial = true
		batch.SyncState = v1.SyncState_PARTIAL
	}

	current := &snapshot{batch: batch, state: make(map[string]*v1.Record, len(batch.GetRecords()))}
	current.err = indexSnapshot(current, r.processIcons != nil && processicon.Requested(g.request))

	return current
}

func (r *Runtime) stampCapture(b *v1.Batch, start, end time.Time) {
	b.CollectionStartUnixNano, b.CollectionEndUnixNano = start.UnixNano(), end.UnixNano()
	// Reserve zero for responses without a monotonic capture bound.
	// A negative offset cannot be represented, so the bound stays absent rather than invented.
	startOffset, endOffset := start.Sub(r.captureOrigin), end.Sub(r.captureOrigin)
	if startOffset < 0 || endOffset < 0 {
		return
	}
	b.CollectionStartMonotonicNs = uint64(startOffset) + 1
	b.CollectionEndMonotonicNs = uint64(endOffset) + 1
}

func indexSnapshot(current *snapshot, allowIcons bool) error {
	batch := current.batch
	envelopeBytes := proto.Size(copyEnvelope(batch))
	current.bytes = envelopeBytes
	if batch.GetSyncState() != v1.SyncState_SYNCHRONIZED && batch.GetSyncState() != v1.SyncState_PARTIAL {
		return extension.Status(v1.Code_RESYNC_REQUIRED, "native snapshot reports a coverage gap")
	}
	for _, record := range batch.GetRecords() {
		if key := record.GetProcess().GetIconKey(); key != "" && (!allowIcons || !processicon.ValidKey(key)) {
			return extension.Status(v1.Code_INTERNAL, "probe returned an ungranted or invalid icon key")
		}
		id := record.GetId()
		if id == "" || !validText(id, maxIdentityBytes) {
			return extension.Status(v1.Code_INTERNAL, "probe returned invalid identity")
		}
		if _, duplicate := current.state[id]; duplicate {
			return extension.Status(v1.Code_INTERNAL, "probe returned duplicate identity")
		}
		wireBytes := recordWireSize(record)
		current.maxRecordWireBytes = max(current.maxRecordWireBytes, wireBytes)
		current.bytes += wireBytes
		current.state[id] = record
	}

	return checkSnapshotBudget(current, envelopeBytes)
}

func checkSnapshotBudget(current *snapshot, envelopeBytes int) error {
	if current.bytes > maxNativeSnapshotBytes || len(current.state) > maxSnapshotRecords {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native snapshot exceeds budget")
	}
	if envelopeBytes+maxRecordFrameReserve+current.maxRecordWireBytes > maxBatchBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "single resource or metadata exceeds frame budget")
	}

	return nil
}

func retainPartial(current, previous *snapshot, proof membershipProof) error {
	if previous == nil || !incompleteMembership(current.batch) {
		return nil
	}
	originalEnvelopeBytes := proto.Size(copyEnvelope(current.batch))
	if proof.limitation != "" {
		current.batch.GetMetadata().Limitations = append(current.batch.GetMetadata().GetLimitations(), proof.limitation)
	}
	if retainMissingRecords(current, previous, proof.absent) {
		current.batch.GetMetadata().Limitations = append(
			current.batch.GetMetadata().GetLimitations(),
			"Unseen previous records retained while native coverage is partial",
		)
		slices.SortFunc(current.batch.GetRecords(), compareRecordIDs)
	}
	envelopeBytes := proto.Size(copyEnvelope(current.batch))
	current.bytes += envelopeBytes - originalEnvelopeBytes

	return checkSnapshotBudget(current, envelopeBytes)
}

func (r *Runtime) publishCollectionLocked(g *group, current *snapshot) {
	previousBytes := 0
	if g.lastGood != nil {
		previousBytes = g.lastGood.bytes
	}
	if current.err == nil {
		current.err = r.appendSnapshot(g, current)
	}
	if current.err == nil {
		r.snapshotBytes += current.bytes - previousBytes
		g.lastGood = current
	} else {
		r.failures.Add(1)
		current.batch = nil
		current.state = nil
		current.bytes = 0
	}
	r.updateHealthLocked(g.request.GetProbe(), current.err)
	g.latest = current
	g.running = false
	g.cancel = nil
	g.lastUsed = time.Now()
	g.next = g.lastUsed.Add(r.notifyPollingLocked(g, current, g.lastUsed))
	g.readyOnce.Do(func() { close(g.ready) })
}

func (r *Runtime) appendSnapshot(g *group, current *snapshot) error {
	var previous map[string]*v1.Record
	if g.lastGood != nil {
		previous = g.lastGood.state
	}
	deltas := diff(previous, current.state, current.batch)
	if len(deltas) == 0 && g.lastGood != nil && coverageChanged(g.lastGood.batch, current.batch) {
		update := copyEnvelope(current.batch)
		update.Kind = v1.EventKind_UPDATE
		deltas = []*v1.Batch{update}
	}
	if len(deltas) == 0 {
		if err := r.admitPublicationLocked(g, current, nil); err != nil {
			return err
		}
		_, current.sequence, _ = g.journal.Bounds()
		return nil
	}
	publication, err := r.preparePublicationLocked(g, current, deltas)
	if err != nil {
		return err
	}
	if err = appendPublication(g, publication); err != nil {
		return err
	}
	current.sequence = publication.last
	r.installPublicationLocked(g, publication)

	return nil
}

func coverageChanged(previous, current *v1.Batch) bool {
	before, after := previous.GetMetadata(), current.GetMetadata()

	return previous.GetSyncState() != current.GetSyncState() ||
		before.GetPartial() != after.GetPartial() ||
		before.GetEnumerationComplete() != after.GetEnumerationComplete() ||
		hasEnumerationComplete(before) != hasEnumerationComplete(after) ||
		!slices.Equal(before.GetLimitations(), after.GetLimitations())
}

func hasEnumerationComplete(metadata *v1.Metadata) bool {
	return metadata != nil && metadata.EnumerationComplete != nil
}

func (r *Runtime) finishAbandonedLocked(g *group) {
	g.running = false
	g.stopping = false
	g.cancel = nil
	g.lastUsed = time.Now()
	g.next = g.lastUsed
	if g.refs == 0 {
		g.readyOnce.Do(func() { close(g.ready) })
	}
	// A caller that joined during cancellation keeps waiting for a fresh run.
}

func (r *Runtime) updateHealthLocked(id string, err error) {
	switch {
	case err == nil:
		delete(r.health, id)
	case !errors.Is(err, context.Canceled):
		r.health[id] = SafeError(err)
	}
}

func (r *Runtime) notifyPollingLocked(g *group, current *snapshot, now time.Time) time.Duration {
	if len(g.subscribers) == 0 {
		return r.opts.MinInterval
	}
	var interval time.Duration
	update := &snapshot{sequence: current.sequence, err: current.err}
	for sub := range g.subscribers {
		if interval == 0 || sub.interval < interval {
			interval = sub.interval
		}
		if current.err == nil && now.Before(sub.next) {
			continue
		}
		if r.enqueueLocked(sub, update) {
			sub.next = now.Add(sub.interval)
		}
	}
	r.releasePublicationLocked(g)

	return interval
}

func (r *Runtime) enqueueLocked(sub *subscriber, update *snapshot) bool {
	select {
	case sub.updates <- update:
		return true
	default:
		r.pressure.Add(1)
		sub.once.Do(func() { close(sub.failed) })

		return false
	}
}
