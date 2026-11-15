package filesystem

import (
	"context"
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestReconciliationHintAfterScanCheckCannotCommitConsumedDirtyCandidate(t *testing.T) {
	t.Parallel()
	first := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("prior", 1)}}
	second := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("prior", 1)}}
	third := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{
		reconciliationEntry("prior", 1), reconciliationEntry("fresh", 2),
	}}
	native := reconciliationNative(first, second, third)
	service, root, _ := reconciliationService(t, native, true)
	closeWait, releaseClose := observationGate(t)
	closeEntered := make(chan struct{}, 1)
	second.closeWait, second.closeEntered = closeWait, closeEntered
	batches, results, cancel := runReconciliation(t, service, reconciliationRequest(root), nil)
	reconciliationCommit(t, batches)

	observationSend(t, native.observationTestNative, 1, nil)
	checkReconciliationDirtyUpdate(t, observationReceive(t, batches))
	// Close starts only after the scan's final revision check. Hold the worker
	// handoff while the controller consumes and publishes another accepted hint.
	observationReceive(t, closeEntered)
	observationSend(t, native.observationTestNative, 1, nil)
	checkReconciliationDirtyUpdate(t, observationReceive(t, batches))
	releaseClose()

	transaction := reconciliationCommit(t, batches)
	start := transaction[0].GetFilesystemObservation().GetReconciliationStart()
	end := transaction[len(transaction)-1].GetFilesystemObservation().GetReconciliationEnd()
	if start.GetEpoch() != 3 || start.GetPreviousEpoch() != 1 || start.GetBaseline() ||
		end.GetEpoch() != 3 || end.GetEntryCount() != 2 || end.GetUpsertCount() != 1 || end.GetRemovalCount() != 0 {
		t.Fatal("consumed Dirty allowed the superseded candidate to become the next consumer commit")
	}
	checkReconciliationFreshUpsert(t, transaction)
	cancel()
	if err := observationReceive(t, results); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func checkReconciliationDirtyUpdate(t *testing.T, batch *v1.Batch) {
	t.Helper()
	if batch.GetFilesystemObservation().GetDirectoryDirty() == nil {
		t.Fatal("accepted native hint did not reach the consumer before worker handoff")
	}
}

func checkReconciliationFreshUpsert(t *testing.T, transaction []*v1.Batch) {
	t.Helper()
	upserts := 0
	for _, batch := range transaction {
		for _, entry := range batch.GetFilesystemObservation().GetReconciliationEntries().GetEntries() {
			upserts++
			if string(entry.GetName()) != "fresh" ||
				entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY {
				t.Fatal("next consumer commit omitted the name accepted after the prior scan completed")
			}
		}
	}
	if upserts != 1 {
		t.Fatal("worker handoff published an obsolete candidate or skipped the required follow-up scan")
	}
}

// The context gates select registration without relying on receiver scheduling.
// The first waiter cancels only when it checks Err after consuming its wake.
type reconciliationWorkerWaitContext struct {
	context.Context

	entered       chan<- struct{}
	resume        <-chan struct{}
	cancelOnRetry context.CancelFunc
	checks        int
}

func (ctx *reconciliationWorkerWaitContext) Done() <-chan struct{} {
	ctx.entered <- struct{}{}
	if ctx.resume != nil {
		<-ctx.resume
	}
	return ctx.Context.Done()
}

func (ctx *reconciliationWorkerWaitContext) Err() error {
	ctx.checks++
	if ctx.checks > 1 && ctx.cancelOnRetry != nil {
		ctx.cancelOnRetry()
	}
	return ctx.Context.Err()
}

func TestReconciliationCancelledWakeConsumerWakesOtherQueuedSource(t *testing.T) {
	t.Parallel()
	service, _, _ := reconciliationService(t, reconciliationNative(), true)
	heldWorkers := 0
	t.Cleanup(func() {
		for range heldWorkers {
			service.releaseWorker()
		}
	})
	service.mu.Lock()
	service.workerWake = make(chan struct{}, 1)
	var admissionErr error
	for range nativeWorkerLimit {
		if admissionErr = service.admitLocked(); admissionErr != nil {
			break
		}
		heldWorkers++
	}
	service.mu.Unlock()
	if admissionErr != nil {
		t.Fatal(admissionErr)
	}

	firstContext, cancelFirst := context.WithCancel(t.Context())
	t.Cleanup(cancelFirst)
	firstWaiting := make(chan struct{}, 1)
	firstResult := make(chan error, 1)
	first := &reconciliationWorkerWaitContext{
		Context: firstContext, entered: firstWaiting, cancelOnRetry: cancelFirst,
	}
	go func() { firstResult <- service.acquireReconciliationWorker(first) }()
	observationReceive(t, firstWaiting)

	secondContext, cancelSecond := context.WithCancel(t.Context())
	t.Cleanup(cancelSecond)
	secondWait, releaseSecond := observationGate(t)
	secondWaiting := make(chan struct{}, 1)
	secondResult := make(chan error, 1)
	second := &reconciliationWorkerWaitContext{
		Context: secondContext, entered: secondWaiting, resume: secondWait,
	}
	go func() {
		err := service.acquireReconciliationWorker(second)
		if err == nil {
			service.releaseReconciliationWorker()
		}
		secondResult <- err
	}()
	observationReceive(t, secondWaiting)

	// Both sources are queued, but only the first can receive this sole wake.
	// The second enters its select only after cancellation cleanup has finished.
	service.releaseWorker()
	heldWorkers--
	if err := observationReceive(t, firstResult); !errors.Is(err, context.Canceled) {
		t.Fatalf("wake consumer did not cancel at admission: %v", err)
	}
	releaseSecond()
	if err := observationReceive(t, secondResult); err != nil {
		t.Fatalf("queued source could not use the worker freed before cancellation: %v", err)
	}
	reconciliationResources(t, service, 0, 0)
	service.mu.Lock()
	waiters := service.reconciliationWaiters
	service.mu.Unlock()
	if waiters != 0 {
		t.Fatalf("finished admissions retained %d queued source waiters", waiters)
	}
}

func TestReconciliationIteratorCloseFailureDiscardsCompleteCandidate(t *testing.T) {
	t.Parallel()
	directory := &reconciliationTestDirectory{
		entries:  []*v1.FilesystemEntry{reconciliationEntry("uncommitted", 1)},
		closeErr: errors.New("iterator close failed"),
	}
	native := reconciliationNative(directory)
	service, root, _ := reconciliationService(t, native, true)
	batches, results, _ := runReconciliation(t, service, reconciliationRequest(root), nil)
	schedulerCode(t, observationReceive(t, results), v1.Code_RESYNC_REQUIRED)
	service.observers.Wait()
	if directory.closed.Load() != 1 {
		t.Fatal("failed iterator cleanup did not complete before worker release")
	}
	for len(batches) > 0 {
		if observationReceive(t, batches).GetFilesystemObservation().GetReady() == nil {
			t.Fatal("failed iterator cleanup published candidate facts")
		}
	}
	reconciliationResources(t, service, 0, 0)
}

func TestReconciliationFailurePreservesSafeResourceStatus(t *testing.T) {
	t.Parallel()
	resource := observationWorkExhausted()
	for _, test := range []struct {
		name string
		err  error
		code v1.Code
	}{
		{"work-budget", resource, v1.Code_RESOURCE_EXHAUSTED},
		{
			"budget-with-private-cleanup",
			errors.Join(resource, errors.New("private native close failure")),
			v1.Code_RESOURCE_EXHAUSTED,
		},
		{"cycle-deadline", context.DeadlineExceeded, v1.Code_RESOURCE_EXHAUSTED},
		{"native-failure", errors.New("private native lookup failure"), v1.Code_RESYNC_REQUIRED},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			source := &directoryObservation{ctx: ctx, cancel: cancel}
			result := source.reconciliationFailure(test.err)
			schedulerCode(t, result, test.code)
			if test.code == v1.Code_RESOURCE_EXHAUSTED && result.Error() != resource.Error() {
				t.Fatal("resource status leaked joined native details or lost the bounded-work cause")
			}
		})
	}
}

func TestReconciliationActualSourceCancellationOutranksBudgetFailure(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		newContext func(context.Context) (context.Context, context.CancelFunc)
		err        error
	}{
		{"cancelled", context.WithCancel, context.Canceled},
		{
			"deadline",
			func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, -1)
			},
			context.DeadlineExceeded,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := test.newContext(t.Context())
			cancel()
			source := &directoryObservation{ctx: ctx, cancel: cancel}
			result := source.reconciliationFailure(observationWorkExhausted())
			if !errors.Is(result, test.err) || source.terminal.Load() != nil {
				t.Fatal("caller cancellation or deadline became a reconciliation budget terminal")
			}
		})
	}
}

func TestReconciliationHintCoalescingSharesFiniteCycleDeadline(t *testing.T) {
	t.Parallel()
	native := reconciliationNative(&reconciliationTestDirectory{
		entries: []*v1.FilesystemEntry{reconciliationEntry("not-scanned", 1)},
	})
	service, root, _ := reconciliationService(t, native, true)
	request := reconciliationRequest(root)
	request.GetReconciliation().MaxElapsedMs = 1
	configuration, err := normalizedReconciliation(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	published := make(chan *v1.Batch, 1)
	source := &directoryObservation{
		service: service, reconciliation: configuration.limits,
		ctx: ctx, cancel: cancel, native: native, target: request.GetTarget(),
		wake: make(chan struct{}, 1), budget: observationBufferBytes,
		emit: func(batch *v1.Batch) error {
			select {
			case published <- batch:
			default:
			}
			return errors.New("cycle expired before publication was allowed")
		},
	}
	schedulerCode(t, source.reconcileCycle(), v1.Code_RESOURCE_EXHAUSTED)
	if native.opens.Load() != 0 || source.nextEpoch != 0 || len(published) != 0 {
		t.Fatal("hint coalescing reset the cycle deadline or admitted native work after the finite wait expired")
	}
}

func TestReconciliationCollectionChecksOptionalNativeBackend(t *testing.T) {
	t.Parallel()
	source := &directoryObservation{ctx: t.Context(), native: observationNative()}
	_, _, err := source.collectReconciliation(t.Context(), newObservationWork(nil), 1)
	schedulerCode(t, err, v1.Code_UNSUPPORTED)
}

func TestReconciliationInspectionBudgetRetainsPriorConsumerMembership(t *testing.T) {
	t.Parallel()
	first := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{
		reconciliationEntry("a", 1), reconciliationEntry("b", 2),
	}}
	second := &reconciliationTestDirectory{}
	native := reconciliationNative(first, second)
	service, root, _ := reconciliationService(t, native, true)
	request := reconciliationRequest(root)
	request.GetReconciliation().MaxInspections = 1
	batches, results, _ := runReconciliation(t, service, request, nil)
	reconciliationCommit(t, batches)
	source := observationSource(t, service)
	observationSend(t, native.observationTestNative, 1, nil)
	schedulerCode(t, observationReceive(t, results), v1.Code_RESOURCE_EXHAUSTED)
	observationReceive(t, source.done)
	if source.committedEpoch != 1 || len(source.baseline.order) != 2 || len(second.lookups) != 1 {
		t.Fatal("inspection exhaustion committed a partial removal proof or reset the finite work budget")
	}
	for len(batches) > 0 {
		checkReconciliationDirtyUpdate(t, observationReceive(t, batches))
	}
	reconciliationResources(t, service, 0, 0)
}
