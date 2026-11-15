package filesystem

import (
	"bytes"
	"context"
	"errors"
	"math"
	"syscall"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/filesystemstate"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const reconciliationHintCoalescing = 20 * time.Millisecond

type reconciliationMember struct {
	entry *v1.FilesystemEntry
	bytes int
}

type reconciliationState struct {
	entries    map[string]reconciliationMember
	order      []*v1.FilesystemEntry
	entryBytes int
	capacity   int
	bytes      int
}

// Proofs borrow names from the still-retained baseline. Keeping only timestamps
// and pointers avoids a second, whole-transaction protobuf allocation.
type reconciliationAbsence struct {
	entry *v1.FilesystemEntry
	start int64
	end   int64
}

type reconciliationCandidate struct {
	state    *reconciliationState
	removals []reconciliationAbsence
	epoch    uint64
	revision uint64
	start    int64
	end      int64
	upserts  uint32
}

func (state *reconciliationState) add(
	entry *v1.FilesystemEntry,
	encoding v1.FilesystemNameEncoding,
	limits *v1.FilesystemReconciliationLimits,
) error {
	if entry == nil || len(entry.ProtoReflect().GetUnknown()) != 0 ||
		!validNativeComponent(encoding, entry.GetName()) ||
		entry.GetType() < v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_UNSPECIFIED ||
		entry.GetType() > v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REPARSE_POINT {
		return extension.Status(v1.Code_RESYNC_REQUIRED, "filesystem reconciliation received an invalid native entry")
	}
	if _, exists := state.entries[string(entry.GetName())]; exists {
		return extension.Status(v1.Code_RESYNC_REQUIRED, "filesystem reconciliation observed a duplicate exact name")
	}
	if len(state.order) >= int(limits.GetMaxEntries()) {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem reconciliation entry limit exceeded")
	}
	projected := &v1.FilesystemEntry{Name: bytes.Clone(entry.GetName()), Type: entry.GetType()}
	finalizeEntry(encoding, projected)
	charge := filesystemstate.EntryBytes(projected, encoding)
	capacity := max(state.capacity, filesystemstate.Capacity(len(state.order)+1))
	stateBytes := filesystemstate.StateBytes(len(state.order)+1, capacity, state.entryBytes+charge)
	if stateBytes > int(limits.GetMaxStateBytes()) {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem reconciliation state byte limit exceeded")
	}
	state.entries[string(projected.GetName())] = reconciliationMember{entry: projected, bytes: charge}
	state.order = append(state.order, projected)
	state.entryBytes += charge
	state.capacity, state.bytes = capacity, stateBytes
	return nil
}

func (source *directoryObservation) observeReconciliation() error {
	for {
		if err := source.reconcileCycle(); err != nil {
			return err
		}
		for !source.dirty.Load() {
			select {
			case <-source.ctx.Done():
				return source.outcome(source.ctx.Err())
			case <-source.wake:
			}
			if err := source.currentError(); err != nil {
				return err
			}
		}
	}
}

func (source *directoryObservation) reconcileCycle() error {
	ctx, cancel := context.WithTimeout(
		source.ctx,
		time.Duration(source.reconciliation.GetMaxElapsedMs())*time.Millisecond,
	)
	defer cancel()
	work := newObservationWork(source.reconciliation)
	for range source.reconciliation.GetMaxPasses() {
		if err := source.publishPendingReconciliationDirty(ctx); err != nil {
			return err
		}
		if err := source.coalesceReconciliationHints(ctx); err != nil {
			return err
		}
		if source.nextEpoch == math.MaxUint64 {
			return source.reconciliationFailure(
				extension.Status(v1.Code_RESYNC_REQUIRED, "filesystem reconciliation epoch exhausted"),
			)
		}
		source.nextEpoch++
		candidate, overlapped, err := source.runReconciliationPass(ctx, work, source.nextEpoch)
		if err != nil {
			return err
		}
		if overlapped {
			continue
		}
		return source.publishReconciliationCandidate(ctx, candidate, work)
	}
	return source.reconciliationFailure(
		extension.Status(v1.Code_RESYNC_REQUIRED, "filesystem reconciliation exhausted its finite scan passes"),
	)
}

// Each attempt waits once, within the existing cycle deadline and without a
// native worker. Further hints never reset the timer or start filesystem polls.
func (source *directoryObservation) coalesceReconciliationHints(ctx context.Context) error {
	timer := time.NewTimer(reconciliationHintCoalescing)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return source.reconciliationFailure(ctx.Err())
		case <-timer.C:
			return source.currentError()
		case <-source.wake:
			if err := source.publishPendingReconciliationDirty(ctx); err != nil {
				return err
			}
		}
	}
}

func (source *directoryObservation) publishPendingReconciliationDirty(ctx context.Context) error {
	if err := source.currentError(); err != nil {
		return err
	}
	// Swap only before publishing this hint. A callback during publication,
	// scanning, or a later transaction leaves a fresh pending flag behind.
	if !source.dirty.Swap(false) {
		return nil
	}
	// Dirty contains no child fact or absence claim, so it needs no native
	// validation or worker, even while a scan or admission remains blocked.
	return source.publishReconciliationSignal(ctx, nil, nil)
}

type reconciliationPassResult struct {
	candidate  *reconciliationCandidate
	overlapped bool
	err        error
}

// Native work and admission never stop the controller from delivering a
// coalesced invalidation. The worker releases its lease before handing off a
// result, even if the controller is stalled on DATA credit.
func (source *directoryObservation) runReconciliationPass(
	ctx context.Context,
	work *observationWork,
	epoch uint64,
) (*reconciliationCandidate, bool, error) {
	completed := make(chan reconciliationPassResult, 1)
	done := make(chan struct{})
	source.scanDone = done
	go func() {
		result := reconciliationPassResult{}
		result.err = source.service.acquireReconciliationWorker(ctx)
		if result.err == nil {
			result.candidate, result.overlapped, result.err = source.collectReconciliation(ctx, work, epoch)
			source.service.releaseReconciliationWorker()
		}
		close(done)
		completed <- result
	}()
	for {
		select {
		case result := <-completed:
			if result.err == nil && result.candidate != nil &&
				source.hintRevision.Load() != result.candidate.revision {
				// The wake branch may already have delivered and cleared Dirty.
				// A hint accepted during cleanup still requires another pass.
				return nil, true, nil
			}
			return result.candidate, result.overlapped, source.reconciliationFailure(result.err)
		case <-ctx.Done():
			return nil, false, source.reconciliationFailure(ctx.Err())
		case <-source.wake:
			if err := source.publishPendingReconciliationDirty(ctx); err != nil {
				return nil, false, err
			}
		}
	}
}

// collectReconciliation holds one worker and one independently opened iterator.
// Closing the iterator remains part of the lease, even after cancellation.
func (source *directoryObservation) collectReconciliation(
	ctx context.Context,
	work *observationWork,
	epoch uint64,
) (*reconciliationCandidate, bool, error) {
	if err := work.check(ctx); err != nil {
		return nil, false, err
	}
	backend, supported := source.native.(nativeReconciliationObservation)
	if !supported {
		return nil, false, extension.Status(
			v1.Code_UNSUPPORTED,
			"native attachment does not support bounded reconciliation",
		)
	}
	candidate := source.newReconciliationCandidate(epoch)
	directory, err := backend.OpenReconciliationDirectory(ctx, work)
	if directory == nil {
		if err != nil {
			return nil, false, err
		}
		return nil, false, extension.Status(
			v1.Code_RESYNC_REQUIRED,
			"native filesystem omitted a reconciliation directory",
		)
	}
	overlapped := false
	if err == nil {
		overlapped, err = source.collectReconciliationDirectory(ctx, work, backend, directory, candidate)
	}
	// All fallible collection runs in the helper, so every opened iterator closes
	// here before the lease ends, including open failures and cancellation.
	if closeErr := directory.Close(); closeErr != nil {
		if err == nil {
			err = closeErr
		} else {
			err = errors.Join(err, closeErr)
		}
	}
	if err != nil || overlapped {
		return nil, overlapped, err
	}
	return candidate, false, nil
}

func (source *directoryObservation) newReconciliationCandidate(epoch uint64) *reconciliationCandidate {
	candidate := &reconciliationCandidate{
		state: &reconciliationState{entries: make(map[string]reconciliationMember)},
		epoch: epoch, revision: source.hintRevision.Load(), start: time.Now().UnixNano(),
	}
	if source.baseline != nil {
		candidate.state.capacity = source.baseline.capacity
	}
	candidate.state.bytes = filesystemstate.StateBytes(0, candidate.state.capacity, 0)
	return candidate
}

func (source *directoryObservation) collectReconciliationDirectory(
	ctx context.Context,
	work *observationWork,
	backend nativeReconciliationObservation,
	directory nativeReconciliationDirectory,
	candidate *reconciliationCandidate,
) (bool, error) {
	if candidate.state.bytes > int(source.reconciliation.GetMaxStateBytes()) {
		return false, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"filesystem reconciliation state byte limit exceeded",
		)
	}
	if err := source.enumerateReconciliation(ctx, work, directory, candidate.state); err != nil {
		return false, err
	}
	if err := source.checkReconciliationRemovals(ctx, work, directory, candidate); err != nil {
		return false, err
	}
	if err := backend.RevalidateReconciliation(ctx, work); err != nil {
		return false, err
	}
	if err := work.check(ctx); err != nil {
		return false, err
	}
	if err := source.currentError(); err != nil {
		return false, err
	}
	candidate.end = max(candidate.start, time.Now().UnixNano())
	if source.hintRevision.Load() != candidate.revision {
		return true, nil
	}
	return false, source.sizeReconciliationCandidate(candidate)
}

func (source *directoryObservation) enumerateReconciliation(
	ctx context.Context,
	work *observationWork,
	directory nativeReconciliationDirectory,
	state *reconciliationState,
) error {
	for {
		if err := work.check(ctx); err != nil {
			return err
		}
		entries, complete, err := directory.NextBounded(ctx, nativeBatchLimit, work)
		if err != nil {
			return err
		}
		if len(entries) > nativeBatchLimit || len(entries) == 0 && !complete {
			return extension.Status(
				v1.Code_RESYNC_REQUIRED,
				"native filesystem returned an incomplete reconciliation batch",
			)
		}
		if err = source.addReconciliationEntries(ctx, work, state, entries); err != nil {
			return err
		}
		if complete {
			return nil
		}
	}
}

func (source *directoryObservation) addReconciliationEntries(
	ctx context.Context,
	work *observationWork,
	state *reconciliationState,
	entries []*v1.FilesystemEntry,
) error {
	for _, entry := range entries {
		if err := work.check(ctx); err != nil {
			return err
		}
		if err := state.add(entry, source.target.GetPath().GetEncoding(), source.reconciliation); err != nil {
			return err
		}
	}
	return nil
}

func (source *directoryObservation) checkReconciliationRemovals(
	ctx context.Context,
	work *observationWork,
	directory nativeReconciliationDirectory,
	candidate *reconciliationCandidate,
) error {
	if source.baseline == nil {
		return nil
	}
	candidate.removals = make([]reconciliationAbsence, 0, len(source.baseline.order))
	for _, prior := range source.baseline.order {
		if _, found := candidate.state.entries[string(prior.GetName())]; found {
			continue
		}
		if err := source.reconcileMissingName(ctx, work, directory, candidate, prior); err != nil {
			return err
		}
	}
	return nil
}

func (source *directoryObservation) reconcileMissingName(
	ctx context.Context,
	work *observationWork,
	directory nativeReconciliationDirectory,
	candidate *reconciliationCandidate,
	prior *v1.FilesystemEntry,
) error {
	if err := work.check(ctx); err != nil {
		return err
	}
	lookupStart := time.Now().UnixNano()
	binding, err := directory.StatChildBounded(ctx, prior.GetName(), work)
	lookupEnd := max(lookupStart, time.Now().UnixNano())
	switch {
	case errors.Is(err, syscall.ENOENT):
		candidate.removals = append(candidate.removals, reconciliationAbsence{
			entry: prior, start: lookupStart, end: lookupEnd,
		})
		return nil
	case err != nil:
		return err
	case binding == nil || !bytes.Equal(binding.GetName(), prior.GetName()):
		return extension.Status(
			v1.Code_RESYNC_REQUIRED,
			"native filesystem supplied an unresolved prior name",
		)
	default:
		// Enumeration EOF is not absence. A still-bound missing name is
		// retained (or upserted if its projected type changed).
		return candidate.state.add(binding, source.target.GetPath().GetEncoding(), source.reconciliation)
	}
}

func (source *directoryObservation) sizeReconciliationCandidate(candidate *reconciliationCandidate) error {
	upsertBytes := 0
	for _, entry := range candidate.state.order {
		if source.reconciliationEntryChanged(entry) {
			candidate.upserts++
			upsertBytes += candidate.state.entries[string(entry.GetName())].bytes
		}
	}
	mutations := int(candidate.upserts) + len(candidate.removals)
	if !filesystemstate.FitsStage(
		int(candidate.upserts),
		mutations,
		len(candidate.state.order),
		upsertBytes,
		int(source.reconciliation.GetMaxStateBytes()),
	) {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"filesystem reconciliation staged state byte limit exceeded",
		)
	}
	return nil
}

func (source *directoryObservation) reconciliationEntryChanged(entry *v1.FilesystemEntry) bool {
	if source.baseline == nil {
		return true
	}
	prior := source.baseline.entries[string(entry.GetName())].entry
	// Name-derived presentation and accessibility are deterministic. Metadata is
	// absent in both states, so only the projected native type can change.
	return prior == nil || prior.GetType() != entry.GetType()
}

func (source *directoryObservation) reconciliationFailure(err error) error {
	if current := source.currentError(); current != nil {
		return current
	}
	if err == nil {
		return nil
	}
	terminal := extension.Status(
		v1.Code_RESYNC_REQUIRED,
		"bounded filesystem reconciliation could not establish a complete interval",
	)
	var status *extension.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		// The source context remains active, so only the finite cycle expired.
		terminal = observationWorkExhausted()
	case errors.As(err, &status) && status.Code == v1.Code_RESOURCE_EXHAUSTED:
		// Preserve the safe status, not any private native cleanup error joined
		// beside it. Actual source cancellation already took precedence above.
		terminal = status
	}
	source.fail(terminal)
	return source.outcome(terminal)
}
