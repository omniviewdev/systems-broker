package filesystem

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/filesystemstate"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestReconciliationHintDuringPublicationRemainsPending(t *testing.T) {
	t.Parallel()
	first := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1)}}
	second := &reconciliationTestDirectory{
		entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1), reconciliationEntry("b", 2)},
	}
	native := reconciliationNative(first, second)
	service, root, _ := reconciliationService(t, native, true)
	batches, results, cancel := runReconciliation(t, service, reconciliationRequest(root), func(batch *v1.Batch) error {
		service.mu.Lock()
		workers, reconciliationWorkers := service.activeWorkers, service.reconciliationWorkers
		service.mu.Unlock()
		if workers != 0 || reconciliationWorkers != 0 {
			t.Error("DATA publication retained a native worker")
		}
		if start := batch.GetFilesystemObservation().GetReconciliationStart(); start != nil && start.GetEpoch() == 1 {
			observationSend(t, native.observationTestNative, 1, nil)
		}
		return nil
	})
	reconciliationCommit(t, batches)
	diff := reconciliationCommit(t, batches)
	if diff[0].GetFilesystemObservation().GetDirectoryDirty() == nil ||
		diff[1].GetFilesystemObservation().GetReconciliationStart().GetPreviousEpoch() != 1 {
		t.Fatal("publication cleared a newly accepted hint or skipped its Dirty update")
	}
	end := diff[len(diff)-1].GetFilesystemObservation().GetReconciliationEnd()
	if end.GetEpoch() != 2 || end.GetEntryCount() != 2 || end.GetUpsertCount() != 1 || end.GetRemovalCount() != 0 {
		t.Fatal("post-publication hint did not reconcile against the committed baseline")
	}
	cancel()
	observationReceive(t, results)
}

func TestReconciliationFailedEndRetainsOnlyPriorCommittedBaseline(t *testing.T) {
	t.Parallel()
	first := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("prior", 1)}}
	second := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("candidate", 2)}}
	native := reconciliationNative(first, second)
	service, root, _ := reconciliationService(t, native, true)
	failure := errors.New("end delivery failed")
	batches, results, _ := runReconciliation(t, service, reconciliationRequest(root), func(batch *v1.Batch) error {
		if end := batch.GetFilesystemObservation().GetReconciliationEnd(); end != nil && end.GetEpoch() == 2 {
			return failure
		}
		return nil
	})
	reconciliationCommit(t, batches)
	source := observationSource(t, service)
	observationSend(t, native.observationTestNative, 1, nil)
	if err := observationReceive(t, results); !errors.Is(err, failure) {
		t.Fatalf("failed End got %v", err)
	}
	observationReceive(t, source.done)
	if source.committedEpoch != 1 || len(source.baseline.order) != 1 ||
		string(source.baseline.order[0].GetName()) != "prior" {
		t.Fatal("server replaced its baseline before End emit returned successfully")
	}
	reconciliationResources(t, service, 0, 0)
}

func TestReconciliationNativeGapBypassesCreditStalledChunkAndRetainsCharges(t *testing.T) {
	t.Parallel()
	directory := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("held", 1)}}
	native := reconciliationNative(directory)
	service, root, _ := reconciliationService(t, native, true)
	emitWait, releaseEmit := observationGate(t)
	closeWait, releaseClose := observationGate(t)
	native.closeResume = closeWait
	aborted := make(chan error, 1)
	ctx := extension.WithResponseAbort(t.Context(), func(err error) { aborted <- err })
	entered := make(chan *v1.Batch, 1)
	results := make(chan error, 1)
	var ends atomic.Int32
	go func() {
		results <- service.Observe(ctx, reconciliationRequest(root), observationBufferBytes, func(batch *v1.Batch) error {
			if batch.GetFilesystemObservation().GetReconciliationEntries() != nil {
				entered <- batch
				<-emitWait
			}
			if batch.GetFilesystemObservation().GetReconciliationEnd() != nil {
				ends.Add(1)
			}
			return nil
		})
	}()
	observationReceive(t, entered)
	observationReceive(t, native.runEntered)
	source := observationSource(t, service)
	reservation := 2*observationWorkMaxStateBytes + filesystemstate.WorkBytes
	reconciliationResources(t, service, reservation, 0)
	observationCharges(t, service, 1, 0, nativeRootDescriptors+observationDescriptorReservation)
	observationSend(t, native.observationTestNative, 1, extension.Status(v1.Code_RESYNC_REQUIRED, "native gap"))
	schedulerCode(t, observationReceive(t, aborted), v1.Code_RESYNC_REQUIRED)
	schedulerCode(t, observationReceive(t, results), v1.Code_RESYNC_REQUIRED)
	if source.baseline != nil || native.closeCalls.Load() != 0 || ends.Load() != 0 || source.dirty.Load() {
		t.Fatal("native gap committed candidate facts or tore down a blocked emitter")
	}
	reconciliationResources(t, service, reservation, 0)
	releaseEmit()
	observationReceive(t, native.closeEntered)
	reconciliationResources(t, service, reservation, 0)
	if native.closeFinished.Load() || ends.Load() != 0 {
		t.Fatal("blocked actual Close released ownership or native gap published End")
	}
	releaseClose()
	observationReceive(t, source.done)
	reconciliationResources(t, service, 0, 0)
	if native.closeOrderWrong.Load() || native.closeCalls.Load() != 1 || directory.closed.Load() != 1 {
		t.Fatal("iterator, pump, and observation teardown violated their ownership order")
	}
}

func TestReconciliationUsesTwoWorkersWithinFourAndRetainsBlockedNativeCharges(t *testing.T) {
	t.Parallel()
	resume, release := observationGate(t)
	entered := make(chan struct{}, observationStreamLimit)
	natives := []*reconciliationTestNative{
		reconciliationNative(&reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1)}}),
		reconciliationNative(&reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("b", 2)}}),
	}
	for _, native := range natives {
		native.directories[0].onNext = func() { entered <- struct{}{}; <-resume }
	}
	service, root, backend := reconciliationService(t, natives[0], true)
	var next atomic.Int32
	backend.open = func([][]byte) (nativeObservation, error) { return natives[next.Add(1)-1], nil }
	backend.closeCheck = func() bool { return natives[0].closeFinished.Load() && natives[1].closeFinished.Load() }
	results := make([]<-chan error, 0, observationStreamLimit)
	cancels := make([]context.CancelFunc, 0, observationStreamLimit)
	for range observationStreamLimit {
		batches, result, cancel := runReconciliation(t, service, reconciliationRequest(root), nil)
		if observationReceive(t, batches).GetFilesystemObservation().GetReady() == nil {
			t.Fatal("source did not acknowledge native attachment before scanning")
		}
		results = append(results, result)
		cancels = append(cancels, cancel)
	}
	for range observationStreamLimit {
		observationReceive(t, entered)
	}
	reconciliationResources(t, service, reconciliationMemoryLimit, reconciliationWorkerLimit)
	service.mu.Lock()
	firstErr := service.admitLocked()
	secondErr := service.admitLocked()
	fullErr := service.admitLocked()
	service.mu.Unlock()
	if firstErr != nil || secondErr != nil {
		t.Fatalf("reconciliation consumed unary capacity beyond two leases: %v / %v", firstErr, secondErr)
	}
	schedulerCode(t, fullErr, v1.Code_RESOURCE_EXHAUSTED)
	observationCharges(t, service, 2, nativeWorkerLimit,
		nativeRootDescriptors+2*observationDescriptorReservation+nativeWorkerLimit*nativeWorkerDescriptors)
	service.releaseWorker()
	service.releaseWorker()
	for _, cancel := range cancels {
		cancel()
	}
	for _, result := range results {
		if err := observationReceive(t, result); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	reconciliationResources(t, service, reconciliationMemoryLimit, reconciliationWorkerLimit)
	closed := make(chan error, 1)
	go func() { closed <- service.Close() }()
	observationReceive(t, service.ctx.Done())
	if backend.closed.Load() != 0 {
		t.Fatal("service closed a root while cancelled native scans still held their leases")
	}
	schedulerCode(t, service.Observe(t.Context(), reconciliationRequest(root), observationBufferBytes,
		func(*v1.Batch) error { t.Error("closed service admitted reconciliation"); return nil }), v1.Code_CANCELLED)
	release()
	if err := observationReceive(t, closed); err != nil {
		t.Fatal(err)
	}
	reconciliationResources(t, service, 0, 0)
	observationCharges(t, service, 0, 0, 0)
	if backend.closed.Load() != 1 || backend.closeOrderWrong.Load() ||
		natives[0].closeOrderWrong.Load() || natives[1].closeOrderWrong.Load() {
		t.Fatal("root teardown raced actual reconciliation or native pump completion")
	}
}

func TestReconciliationDiscardedCandidatesNeverPublishStart(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		entries []*v1.FilesystemEntry
		err     error
		options func(*v1.FilesystemReconciliationOptions)
		code    v1.Code
	}{
		{
			name:    "duplicate",
			entries: []*v1.FilesystemEntry{reconciliationEntry("same", 1), reconciliationEntry("same", 2)},
			code:    v1.Code_RESYNC_REQUIRED,
		},
		{
			name:    "partial-error",
			entries: []*v1.FilesystemEntry{reconciliationEntry("partial", 1)},
			err:     errors.New("native enumeration failed"),
			code:    v1.Code_RESYNC_REQUIRED,
		},
		{
			name:    "invalid-name",
			entries: []*v1.FilesystemEntry{reconciliationEntry("not/a/name", 1)},
			code:    v1.Code_RESYNC_REQUIRED,
		},
		{
			name:    "entry-limit",
			entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1), reconciliationEntry("b", 1)},
			options: func(options *v1.FilesystemReconciliationOptions) { options.MaxEntries = 1 },
			code:    v1.Code_RESOURCE_EXHAUSTED,
		},
		{
			name:    "state-limit",
			entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1)},
			options: func(options *v1.FilesystemReconciliationOptions) { options.MaxStateBytes = 1 },
			code:    v1.Code_RESOURCE_EXHAUSTED,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			directory := &reconciliationTestDirectory{entries: test.entries, nextErr: test.err}
			native := reconciliationNative(directory)
			service, root, _ := reconciliationService(t, native, true)
			request := reconciliationRequest(root)
			if test.options != nil {
				test.options(request.GetReconciliation())
			}
			batches, results, _ := runReconciliation(t, service, request, nil)
			schedulerCode(t, observationReceive(t, results), test.code)
			service.observers.Wait()
			if directory.closed.Load() != 1 {
				t.Fatal("failed candidate did not close its held iterator")
			}
			for len(batches) > 0 {
				if update := observationReceive(t, batches).GetFilesystemObservation(); update.GetReady() == nil {
					t.Fatal("incomplete, duplicate, unsafe, or over-limit candidate published transaction data")
				}
			}
			reconciliationResources(t, service, 0, 0)
		})
	}
}

func TestReconciliationHintsDrainWhileAllNativeWorkersAreBusy(t *testing.T) {
	t.Parallel()
	native := reconciliationNative(
		&reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1)}},
	)
	service, root, _ := reconciliationService(t, native, true)
	readyWait, releaseReady := observationGate(t)
	readyEntered := make(chan struct{}, 1)
	batches, results, cancel := runReconciliation(t, service, reconciliationRequest(root), func(batch *v1.Batch) error {
		if batch.GetFilesystemObservation().GetReady() != nil {
			readyEntered <- struct{}{}
			<-readyWait
		}
		return nil
	})
	observationReceive(t, readyEntered)
	service.mu.Lock()
	var admissionErr error
	for range nativeWorkerLimit {
		if admissionErr = service.admitLocked(); admissionErr != nil {
			break
		}
	}
	service.mu.Unlock()
	if admissionErr != nil {
		t.Fatal(admissionErr)
	}
	observationSend(t, native.observationTestNative, observationWorkMaxRecords, nil)
	source := observationSource(t, service)
	if len(source.wake) != 1 || source.hintRevision.Load() != observationWorkMaxRecords {
		t.Fatal("native callback storm allocated wake backlog or confused hint and publication revisions")
	}
	releaseReady()
	observationReceive(t, batches)
	if observationReceive(t, batches).GetFilesystemObservation().GetDirectoryDirty() == nil {
		t.Fatal("coalesced Ready-time hints did not invalidate the view")
	}
	observationSend(t, native.observationTestNative, 1, nil)
	if observationReceive(t, batches).GetFilesystemObservation().GetDirectoryDirty() == nil {
		t.Fatal("worker wait stopped the independent source pump or Dirty publication")
	}
	if native.opens.Load() != 0 {
		t.Fatal("reconciliation scanned without acquiring a native worker")
	}
	cancel()
	if err := observationReceive(t, results); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	service.observers.Wait()
	for range nativeWorkerLimit {
		service.releaseWorker()
	}
	reconciliationResources(t, service, 0, 0)
}

func TestReconciliationPublicationRevalidationSharesNativeBudget(t *testing.T) {
	t.Parallel()
	directory := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1)}}
	native := reconciliationNative(directory)
	service, root, _ := reconciliationService(t, native, true)
	request := reconciliationRequest(root)
	request.GetReconciliation().MaxNativeCalls = 5
	batches, results, _ := runReconciliation(t, service, request, nil)
	schedulerCode(t, observationReceive(t, results), v1.Code_RESOURCE_EXHAUSTED)
	service.observers.Wait()
	starts, chunks := 0, 0
	for len(batches) > 0 {
		update := observationReceive(t, batches).GetFilesystemObservation()
		if update.GetReconciliationStart() != nil {
			starts++
		}
		if update.GetReconciliationEntries() != nil {
			chunks++
		}
		if update.GetReconciliationEnd() != nil {
			t.Fatal("End bypassed its charged native revalidation")
		}
	}
	if starts != 1 || chunks != 1 || directory.work.nativeCalls != 5 {
		t.Fatal("publication did not use the same bounded native work as collection")
	}
	reconciliationResources(t, service, 0, 0)
}
