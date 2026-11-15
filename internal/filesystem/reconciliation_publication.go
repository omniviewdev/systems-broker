package filesystem

import (
	"context"
	"math"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	reconciliationChunkRecordLimit                          = 128
	reconciliationChunkEnvelopeGrowthBytes                  = 16
	reconciliationChunkEntriesFieldNumber  protowire.Number = 2
	reconciliationChunkRemovalsFieldNumber protowire.Number = 3
)

// The publisher retains one chunk at a time. Entries borrow the candidate;
// emitReconciliation gives the emitter an independently owned, bounded clone.
type reconciliationChunkPublisher struct {
	source       *directoryObservation
	ctx          context.Context
	work         *observationWork
	epoch        uint64
	budget       int
	encodedBytes int
	chunk        *v1.FilesystemReconciliationEntries
	observation  *v1.FilesystemObservation
}

func (source *directoryObservation) revalidateReconciliation(ctx context.Context, work *observationWork) error {
	if err := source.currentError(); err != nil {
		return err
	}
	if err := work.check(ctx); err != nil {
		return err
	}
	if err := source.service.acquireReconciliationWorker(ctx); err != nil {
		return err
	}
	defer source.service.releaseReconciliationWorker()
	if err := work.check(ctx); err != nil {
		return err
	}
	backend, supported := source.native.(nativeReconciliationObservation)
	if !supported {
		return extension.Status(v1.Code_UNSUPPORTED, "native attachment does not support bounded reconciliation")
	}
	if err := backend.RevalidateReconciliation(ctx, work); err != nil {
		return err
	}
	if err := work.check(ctx); err != nil {
		return err
	}
	return source.currentError()
}

func (source *directoryObservation) reconciliationObservation() *v1.FilesystemObservation {
	return &v1.FilesystemObservation{
		ContractVersion: reconciliationContractVersion, Target: source.target,
		ObservedAtUnixNano: time.Now().UnixNano(),
	}
}

func (source *directoryObservation) reconciliationBatch(observation *v1.FilesystemObservation) *v1.Batch {
	return &v1.Batch{
		FilesystemObservation: observation, SourceGeneration: source.generation, Sequence: source.sequence + 1,
	}
}

// Native validation has already released its worker when this function starts.
// An independent pump can abort the transport even if emit waits for DATA credit.
func (source *directoryObservation) emitReconciliation(observation *v1.FilesystemObservation) error {
	if err := source.currentError(); err != nil {
		return err
	}
	if source.sequence == math.MaxUint64 {
		err := extension.Status(v1.Code_RESYNC_REQUIRED, "filesystem observation sequence exhausted")
		source.fail(err)
		return err
	}
	batch := source.reconciliationBatch(observation)
	size := proto.Size(batch)
	if size > source.budget || size+source.targetBytes > observationBufferBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem observation exceeds encoded byte budget")
	}
	if err := source.emit(proto.CloneOf(batch)); err != nil {
		return source.outcome(err)
	}
	source.sequence++
	return source.currentError()
}

func (source *directoryObservation) publishReconciliationSignal(
	ctx context.Context,
	ready *v1.FilesystemObservationReady,
	work *observationWork,
) error {
	if ready == nil {
		observation := source.reconciliationObservation()
		observation.Update = &v1.FilesystemObservation_DirectoryDirty{DirectoryDirty: &v1.FilesystemDirectoryDirty{}}
		return source.emitReconciliation(observation)
	}
	if work == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(source.reconciliation.GetMaxElapsedMs())*time.Millisecond)
		defer cancel()
		work = newObservationWork(source.reconciliation)
	}
	if err := source.revalidateReconciliation(ctx, work); err != nil {
		return source.reconciliationFailure(err)
	}
	observation := source.reconciliationObservation()
	observation.Update = &v1.FilesystemObservation_Ready{Ready: ready}
	return source.emitReconciliation(observation)
}

func (source *directoryObservation) publishReconciliationCandidate(
	ctx context.Context,
	candidate *reconciliationCandidate,
	work *observationWork,
) error {
	if err := source.revalidateReconciliation(ctx, work); err != nil {
		return source.reconciliationFailure(err)
	}
	start := source.reconciliationObservation()
	start.Update = &v1.FilesystemObservation_ReconciliationStart{ReconciliationStart: &v1.FilesystemReconciliationStart{
		Epoch: candidate.epoch, PreviousEpoch: source.committedEpoch, Baseline: source.baseline == nil,
		CollectionStartUnixNano: candidate.start,
	}}
	if err := source.emitReconciliation(start); err != nil {
		return err
	}

	if err := source.publishReconciliationChunks(ctx, candidate, work); err != nil {
		return err
	}
	if err := source.revalidateReconciliation(ctx, work); err != nil {
		return source.reconciliationFailure(err)
	}
	evidence, err := reconciliationEndEvidence(candidate, work)
	if err != nil {
		return source.reconciliationFailure(err)
	}
	end := source.reconciliationObservation()
	end.Update = &v1.FilesystemObservation_ReconciliationEnd{ReconciliationEnd: evidence}
	if emitErr := source.emitReconciliation(end); emitErr != nil {
		return emitErr
	}
	// Delivery of End is the only commit point. Pending native hints remain set
	// and produce another Dirty/cycle, including hints received during End.
	source.baseline = candidate.state
	source.committedEpoch = candidate.epoch
	return nil
}

func (source *directoryObservation) publishReconciliationChunks(
	ctx context.Context,
	candidate *reconciliationCandidate,
	work *observationWork,
) error {
	publisher := reconciliationChunkPublisher{
		source: source, ctx: ctx, work: work, epoch: candidate.epoch,
		budget: min(source.budget, observationBufferBytes-source.targetBytes),
	}
	for _, entry := range candidate.state.order {
		if !source.reconciliationEntryChanged(entry) {
			continue
		}
		encodedSize := protowire.SizeTag(reconciliationChunkEntriesFieldNumber) + protowire.SizeBytes(proto.Size(entry))
		if err := publisher.makeRoom(encodedSize); err != nil {
			return err
		}
		publisher.chunk.Entries = append(publisher.chunk.Entries, entry)
		publisher.encodedBytes += encodedSize
	}
	for _, absence := range candidate.removals {
		proof := &v1.FilesystemNameAbsence{
			NativeName:          absence.entry.GetName(),
			Proof:               v1.FilesystemNameAbsenceProof_FILESYSTEM_NAME_ABSENCE_PROOF_HELD_PARENT_NOFOLLOW_ENOENT,
			LookupStartUnixNano: absence.start,
			LookupEndUnixNano:   absence.end,
		}
		encodedSize := protowire.SizeTag(
			reconciliationChunkRemovalsFieldNumber,
		) + protowire.SizeBytes(
			proto.Size(proof),
		)
		if err := publisher.makeRoom(encodedSize); err != nil {
			return err
		}
		publisher.chunk.Removals = append(publisher.chunk.Removals, proof)
		publisher.encodedBytes += encodedSize
	}
	return publisher.flush()
}

func (publisher *reconciliationChunkPublisher) reset() {
	publisher.chunk = &v1.FilesystemReconciliationEntries{Epoch: publisher.epoch}
	publisher.observation = publisher.source.reconciliationObservation()
	publisher.observation.Update = &v1.FilesystemObservation_ReconciliationEntries{
		ReconciliationEntries: publisher.chunk,
	}
	publisher.encodedBytes = proto.Size(publisher.source.reconciliationBatch(publisher.observation))
}

func (publisher *reconciliationChunkPublisher) flush() error {
	if publisher.chunk == nil || len(publisher.chunk.GetEntries())+len(publisher.chunk.GetRemovals()) == 0 {
		return nil
	}
	if err := publisher.source.revalidateReconciliation(publisher.ctx, publisher.work); err != nil {
		return publisher.source.reconciliationFailure(err)
	}
	if err := publisher.source.emitReconciliation(publisher.observation); err != nil {
		return err
	}
	publisher.chunk = nil
	publisher.observation = nil
	return nil
}

func (publisher *reconciliationChunkPublisher) makeRoom(encodedSize int) error {
	if publisher.chunk == nil {
		publisher.reset()
	}
	// Encoded bytes undercount protobuf clone objects for short names. Bound
	// the owned delivery copy independently of its wire size.
	if len(publisher.chunk.GetEntries())+len(publisher.chunk.GetRemovals()) >= reconciliationChunkRecordLimit {
		if err := publisher.flush(); err != nil {
			return err
		}
		publisher.reset()
	}
	// Both enclosing length prefixes can grow as records are added. Reserve
	// their maximum growth; emitReconciliation verifies the complete batch.
	if publisher.encodedBytes+encodedSize+reconciliationChunkEnvelopeGrowthBytes <= publisher.budget {
		return nil
	}
	if err := publisher.flush(); err != nil {
		return err
	}
	publisher.reset()
	if publisher.encodedBytes+encodedSize+reconciliationChunkEnvelopeGrowthBytes > publisher.budget {
		return publisher.source.reconciliationFailure(
			extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem reconciliation record exceeds chunk budget"),
		)
	}
	return nil
}

func reconciliationEndEvidence(
	candidate *reconciliationCandidate,
	work *observationWork,
) (*v1.FilesystemReconciliationEnd, error) {
	entryCount, err := reconciliationWireCount(len(candidate.state.order))
	if err != nil {
		return nil, err
	}
	removalCount, err := reconciliationWireCount(len(candidate.removals))
	if err != nil {
		return nil, err
	}
	return &v1.FilesystemReconciliationEnd{
		Epoch: candidate.epoch, EntryCount: entryCount, UpsertCount: candidate.upserts,
		RemovalCount: removalCount, CollectionEndUnixNano: candidate.end,
		EnumerationComplete: true, RemovalChecksComplete: true, NotificationsObservedDuringScan: false,
		Records: work.records, Inspections: work.inspections, NativeCalls: work.nativeCalls,
	}, nil
}

func reconciliationWireCount(count int) (uint32, error) {
	value := int64(count)
	if value < 0 || value > math.MaxUint32 {
		return 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem reconciliation count exceeds wire range")
	}
	return uint32(value), nil
}
