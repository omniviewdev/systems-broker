package runtime

import (
	"context"
	"errors"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/history"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const maxPublicationFrames = maxSnapshotRecords

type publicationFrame struct {
	batch *v1.Batch
	bytes int
}

// A group owns one bounded suffix of immutable frames, not one queue per reader.
// All container mutations and subscriber cursors are protected by Runtime.mu.
// Claiming a frame advances a cursor before emit, so a stalled emitter holds at
// most its one bounded frame rather than pinning an entire old publication.
type publication struct {
	frames []publicationFrame
	first  uint64
	last   uint64
	bytes  int
}

func (r *Runtime) preparePublicationLocked(g *group, current *snapshot, deltas []*v1.Batch) (*publication, error) {
	pending, err := sizePublication(g.journal, deltas)
	if err != nil {
		return nil, err
	}
	if err = r.admitPublicationLocked(g, current, pending); err != nil {
		return nil, err
	}

	return pending, nil
}

func (r *Runtime) admitPublicationLocked(g *group, current *snapshot, pending *publication) error {
	r.releasePublicationLocked(g)
	for !r.publicationFitsLocked(g, current, pending) {
		if !r.expireOldestPublicationReadersLocked(g) {
			return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "connection snapshot and delivery budget")
		}
	}

	return nil
}

func sizePublication(journal *history.Journal, deltas []*v1.Batch) (*publication, error) {
	if len(deltas) > maxPublicationFrames {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "publication frame budget")
	}
	_, sequence, _ := journal.Bounds()
	pending := &publication{frames: make([]publicationFrame, len(deltas))}
	for index, delta := range deltas {
		if sequence == ^uint64(0) {
			return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "source sequence exhausted")
		}
		sequence++
		delta.Sequence = sequence
		size := proto.Size(delta)
		if size > maxBatchBytes || size > maxNativeSnapshotBytes-pending.bytes {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "publication byte budget")
		}
		pending.frames[index] = publicationFrame{batch: delta, bytes: size}
		pending.bytes += size
	}
	pending.first = pending.frames[0].batch.GetSequence()
	pending.last = sequence

	return pending, nil
}

func (r *Runtime) publicationFitsLocked(g *group, current *snapshot, pending *publication) bool {
	cached := r.snapshotBytes + current.bytes
	if g.lastGood != nil {
		cached -= g.lastGood.bytes
	}
	if cached > r.opts.MaxSnapshotBytes {
		return false
	}
	additional := 0
	if pending != nil && hasPollingReaders(g) {
		additional = pending.bytes
		if g.publication != nil && (additional > maxNativeSnapshotBytes-g.publication.bytes ||
			len(pending.frames) > maxPublicationFrames-len(g.publication.frames)) {
			return false
		}
	}

	return additional <= r.opts.MaxSnapshotBytes-cached-r.publicationBytes
}

func appendPublication(g *group, pending *publication) error {
	for index := range pending.frames {
		frame := &pending.frames[index]
		stored, err := g.journal.Append(frame.batch)
		switch {
		case err == nil:
			frame.batch = stored
		case errors.Is(err, history.ErrTooLarge):
			// The journal consumed this sequence and reports a gap to resumptions.
			// Its smaller retention budget does not invalidate active delivery.
			frame.batch = proto.CloneOf(frame.batch)
		default:
			return extension.Status(v1.Code_RESYNC_REQUIRED, "history append failed; fresh snapshot required")
		}
	}

	return nil
}

func (r *Runtime) installPublicationLocked(g *group, pending *publication) {
	if !hasPollingReaders(g) {
		r.dropPublicationLocked(g)
		return
	}
	if g.publication != nil && g.publication.last+1 != pending.first {
		r.expirePublicationLocked(g)
	}
	if g.publication == nil {
		g.publication = pending
	} else {
		g.publication.frames = append(g.publication.frames, pending.frames...)
		g.publication.last = pending.last
		g.publication.bytes += pending.bytes
	}
	r.publicationBytes += pending.bytes
	r.validatePublicationReadersLocked(g)
	r.releasePublicationLocked(g)
}

func (r *Runtime) validatePublicationReadersLocked(g *group) {
	first, _, _ := g.journal.Bounds()
	for sub := range g.subscribers {
		if sub.sequence >= g.publication.first-1 || (first != 0 && sub.sequence >= first-1) {
			continue
		}
		r.failPollingReaderLocked(sub)
	}
}

func (r *Runtime) expirePublicationLocked(g *group) {
	if g.publication == nil {
		return
	}
	for sub := range g.subscribers {
		if sub.sequence < g.publication.last {
			r.failPollingReaderLocked(sub)
		}
	}
	r.dropPublicationLocked(g)
}

func (r *Runtime) expireOldestPublicationReadersLocked(g *group) bool {
	if g.publication == nil {
		return false
	}
	oldest := g.publication.last
	for sub := range g.subscribers {
		if !pollingReaderFailed(sub) {
			oldest = min(oldest, sub.sequence)
		}
	}
	if oldest == g.publication.last {
		return false
	}
	for sub := range g.subscribers {
		if sub.sequence == oldest {
			r.failPollingReaderLocked(sub)
		}
	}
	// Reclaim only this cohort's prefix, then let admission reconsider ahead readers.
	r.releasePublicationLocked(g)

	return true
}

func (r *Runtime) failPollingReaderLocked(sub *subscriber) {
	sub.once.Do(func() {
		r.pressure.Add(1)
		close(sub.failed)
	})
}

func pollingReaderFailed(sub *subscriber) bool {
	select {
	case <-sub.failed:
		return true
	default:
		return false
	}
}

func hasPollingReaders(g *group) bool {
	for sub := range g.subscribers {
		if !pollingReaderFailed(sub) {
			return true
		}
	}

	return false
}

func (r *Runtime) releasePublicationLocked(g *group) {
	pending := g.publication
	if pending == nil {
		return
	}
	through := pending.last
	for sub := range g.subscribers {
		if !pollingReaderFailed(sub) {
			through = min(through, sub.sequence)
		}
	}
	removed := 0
	for removed < len(pending.frames) && pending.frames[removed].batch.GetSequence() <= through {
		bytes := pending.frames[removed].bytes
		pending.bytes -= bytes
		r.publicationBytes -= bytes
		removed++
	}
	clear(pending.frames[:removed])
	pending.frames = pending.frames[removed:]
	if len(pending.frames) == 0 {
		g.publication = nil
		return
	}
	pending.first = pending.frames[0].batch.GetSequence()
}

func (r *Runtime) dropPublicationLocked(g *group) {
	if g.publication != nil {
		r.publicationBytes -= g.publication.bytes
		g.publication = nil
	}
}

func (r *Runtime) deliverPolling(
	ctx context.Context,
	g *group,
	sub *subscriber,
	boundary uint64,
	emit func(*v1.Batch) error,
) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.ctx.Err(); err != nil {
			return err
		}
		r.mu.Lock()
		if sub.sequence >= boundary {
			r.mu.Unlock()
			return nil
		}
		batch, err := r.claimPollingFrameLocked(g, sub)
		r.mu.Unlock()
		if err != nil {
			return err
		}
		if err = emit(batch); err != nil {
			return err
		}
	}
}

func (r *Runtime) claimPollingFrameLocked(g *group, sub *subscriber) (*v1.Batch, error) {
	if pollingReaderFailed(sub) {
		return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "slow subscriber exceeded bounded delivery")
	}
	sequence := sub.sequence + 1
	batch, err := publicationBatch(g, sequence)
	if err != nil {
		return nil, err
	}
	sub.sequence = sequence
	r.releasePublicationLocked(g)

	return batch, nil
}

func publicationBatch(g *group, sequence uint64) (*v1.Batch, error) {
	pending := g.publication
	if pending != nil && sequence >= pending.first && sequence <= pending.last {
		offset := sequence - pending.first
		if offset >= maxPublicationFrames || offset >= uint64(len(pending.frames)) {
			return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "publication sequence is discontinuous")
		}
		batch := pending.frames[int(offset)].batch
		if batch.GetSequence() != sequence {
			return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "publication sequence is discontinuous")
		}

		return batch, nil
	}
	batches, err := g.journal.Replay(sequence-1, 1)
	if err != nil || len(batches) != 1 || batches[0].GetSequence() != sequence {
		return nil, extension.Status(v1.Code_RESYNC_REQUIRED, "subscriber history expired")
	}

	return batches[0], nil
}
