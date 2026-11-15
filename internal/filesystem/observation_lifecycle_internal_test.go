package filesystem

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestObservationSourcesDoNotMonopolizeUnaryWorkers(t *testing.T) {
	t.Parallel()
	natives := []*observationTestNative{observationNative(), observationNative()}
	backend := observationRoot(nil)
	var next atomic.Int32
	backend.open = func([][]byte) (nativeObservation, error) { return natives[next.Add(1)-1], nil }
	service, root := observationService(t, backend, true)
	ready := make(chan *v1.Batch, observationStreamLimit)
	results := make(chan error, observationStreamLimit)
	cancels := make([]context.CancelFunc, 0, observationStreamLimit)
	for range observationStreamLimit {
		ctx, cancel := context.WithCancel(t.Context())
		cancels = append(cancels, cancel)
		t.Cleanup(cancel)
		go func() {
			results <- service.Observe(ctx, observationRequest(root), observationBufferBytes, func(batch *v1.Batch) error {
				ready <- batch
				return nil
			})
		}()
	}
	for _, native := range natives {
		observationReceive(t, native.runEntered)
		observationReceive(t, ready)
	}
	observationCharges(t, service, observationStreamLimit, 0,
		nativeRootDescriptors+observationStreamLimit*observationDescriptorReservation)
	err := service.Handle(
		t.Context(),
		schedulerRoots(),
		observationBufferBytes,
		func(result *v1.FilesystemResult) error {
			if result.GetRoots() == nil {
				t.Error("ordinary root discovery did not remain available")
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("live observations occupied unary workers: %v", err)
	}
	schedulerCode(t, service.Observe(t.Context(), observationRequest(root), observationBufferBytes,
		func(*v1.Batch) error { t.Error("third source emitted"); return nil }), v1.Code_RESOURCE_EXHAUSTED)
	if backend.calls.Load() != observationStreamLimit || backend.scans.Load() != 0 {
		t.Fatal("source admission allocated a third native attachment or enumerated children")
	}
	for _, cancel := range cancels {
		cancel()
	}
	for range observationStreamLimit {
		if err = observationReceive(t, results); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled observation got %v", err)
		}
	}
	service.observers.Wait()
	observationCharges(t, service, 0, 0, nativeRootDescriptors)
}

func TestObservationSetupUsesExistingWorkerAndDescriptorAdmission(t *testing.T) {
	t.Parallel()
	for _, workersExhausted := range []bool{false, true} {
		name := "descriptors"
		if workersExhausted {
			name = "workers"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			backend := observationRoot(observationNative())
			service, root := observationService(t, backend, true)
			if workersExhausted {
				occupyObservationWorkers(t, service)
			} else {
				service.descriptorLimit = nativeRootDescriptors + nativeWorkerDescriptors + observationDescriptorReservation - 1
			}
			schedulerCode(t, service.Observe(
				t.Context(),
				observationRequest(root),
				observationBufferBytes,
				func(*v1.Batch) error { t.Error("unreserved attachment emitted"); return nil },
			), v1.Code_RESOURCE_EXHAUSTED)
			if backend.calls.Load() != 0 {
				t.Fatal("native attachment began before full source and setup admission")
			}
		})
	}
}

func occupyObservationWorkers(t *testing.T, service *Service) {
	t.Helper()
	service.mu.Lock()
	for range nativeWorkerLimit {
		if err := service.admitLocked(); err != nil {
			service.mu.Unlock()
			t.Fatal(err)
		}
	}
	service.mu.Unlock()
	t.Cleanup(func() {
		for range nativeWorkerLimit {
			service.releaseWorker()
		}
	})
}

func TestObservationCancelledConstructionRetainsWorkerAndRootOwnership(t *testing.T) {
	t.Parallel()
	native := observationNative()
	backend := observationRoot(native)
	service, root := observationService(t, backend, true)
	setupResume, releaseSetup := observationGate(t)
	closeResume, releaseClose := observationGate(t)
	native.closeResume = closeResume
	entered := make(chan [][]byte, 1)
	backend.open = func(components [][]byte) (nativeObservation, error) {
		entered <- components
		<-setupResume
		return native, nil
	}
	backend.closeCheck = native.closeFinished.Load
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	result := make(chan error, 1)
	request := observationRequest(root)
	request.GetTarget().GetPath().Components = [][]byte{[]byte("owned")}
	go func() {
		result <- service.Observe(ctx, request, observationBufferBytes,
			func(*v1.Batch) error { t.Error("cancelled construction emitted Ready"); return nil })
	}()
	components := observationReceive(t, entered)
	source := observationSource(t, service)
	cancel()
	if err := observationReceive(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled setup got %v", err)
	}
	request.GetTarget().GetPath().GetComponents()[0][0] = 'x'
	if string(components[0]) != "owned" {
		t.Fatal("cancelled constructor retained caller-owned path bytes")
	}
	observationCharges(t, service, 1, 1,
		nativeRootDescriptors+observationDescriptorReservation+nativeWorkerDescriptors)
	closed := make(chan error, 1)
	go func() { closed <- service.Close() }()
	observationReceive(t, service.ctx.Done())
	if backend.closed.Load() != 0 {
		t.Fatal("service closed root while attachment construction still owned it")
	}
	releaseSetup()
	observationReceive(t, native.closeEntered)
	observationCharges(t, service, 1, 0, nativeRootDescriptors+observationDescriptorReservation)
	if native.runStarted.Load() || backend.closed.Load() != 0 {
		t.Fatal("cancelled constructor started pump or closed root before native Close returned")
	}
	releaseClose()
	if err := observationReceive(t, closed); err != nil {
		t.Fatal(err)
	}
	observationReceive(t, source.done)
	if backend.closed.Load() != 1 || backend.closeOrderWrong.Load() || native.closeOrderWrong.Load() {
		t.Fatal("root or native observation closed outside its charged lifetime")
	}
}

func TestObservationBlockedNativeCloseRetainsBothSourceReservations(t *testing.T) {
	t.Parallel()
	natives := []*observationTestNative{observationNative(), observationNative()}
	backend := observationRoot(nil)
	var next atomic.Int32
	backend.open = func([][]byte) (nativeObservation, error) { return natives[next.Add(1)-1], nil }
	service, root := observationService(t, backend, true)
	resume, release := observationGate(t)
	for _, native := range natives {
		native.closeResume = resume
	}
	backend.closeCheck = func() bool { return natives[0].closeFinished.Load() && natives[1].closeFinished.Load() }
	for _, native := range natives {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		ready := make(chan *v1.Batch, 1)
		result := make(chan error, 1)
		go func() {
			result <- service.Observe(ctx, observationRequest(root), observationBufferBytes, func(batch *v1.Batch) error {
				ready <- batch
				return nil
			})
		}()
		observationReceive(t, ready)
		cancel()
		if err := observationReceive(t, result); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled source got %v", err)
		}
		observationReceive(t, native.closeEntered)
	}
	observationCharges(t, service, observationStreamLimit, 0,
		nativeRootDescriptors+observationStreamLimit*observationDescriptorReservation)
	schedulerCode(t, service.Observe(
		t.Context(),
		observationRequest(root),
		observationBufferBytes,
		func(*v1.Batch) error { t.Error("closing source reservation was reused"); return nil },
	), v1.Code_RESOURCE_EXHAUSTED)
	if backend.calls.Load() != observationStreamLimit {
		t.Fatal("blocked native Close released source admission early")
	}
	closed := make(chan error, 1)
	go func() { closed <- service.Close() }()
	observationReceive(t, service.ctx.Done())
	if backend.closed.Load() != 0 {
		t.Fatal("root closed before attached native handles")
	}
	release()
	if err := observationReceive(t, closed); err != nil {
		t.Fatal(err)
	}
	if backend.closed.Load() != 1 || backend.closeOrderWrong.Load() {
		t.Fatal("service root teardown did not follow both native observation closes")
	}
	observationCharges(t, service, 0, 0, 0)
}

func TestObservationNativeLossAbortsCreditStalledReadyImmediately(t *testing.T) {
	t.Parallel()
	native := observationNative()
	backend := observationRoot(native)
	service, root := observationService(t, backend, true)
	resume, release := observationGate(t)
	aborted := make(chan error, 1)
	var aborts atomic.Int32
	ctx := extension.WithResponseAbort(t.Context(), func(err error) {
		aborts.Add(1)
		aborted <- err
	})
	ready := make(chan *v1.Batch, 1)
	result := make(chan error, 1)
	var emitted atomic.Int32
	go func() {
		result <- service.Observe(ctx, observationRequest(root), observationBufferBytes, func(batch *v1.Batch) error {
			emitted.Add(1)
			ready <- batch
			<-resume
			return nil
		})
	}()
	observationReceive(t, ready)
	observationReceive(t, native.runEntered)
	source := observationSource(t, service)
	observationSend(t, native, maxPageLimit, nil)
	observationSend(t, native, 0, extension.Status(v1.Code_RESYNC_REQUIRED, "native observation lost attachment"))
	schedulerCode(t, observationReceive(t, aborted), v1.Code_RESYNC_REQUIRED)
	schedulerCode(t, observationReceive(t, result), v1.Code_RESYNC_REQUIRED)
	if source.dirty.Load() || native.closeCalls.Load() != 0 {
		t.Fatal("terminal loss retained dirtiness or closed handles while ordinary emit remained stalled")
	}
	observationCharges(t, service, 1, 0, nativeRootDescriptors+observationDescriptorReservation)
	release()
	observationReceive(t, source.done)
	if emitted.Load() != 1 || aborts.Load() != 1 || native.closeOrderWrong.Load() {
		t.Fatal("terminal loss published queued dirty hints, repeated abort, or released native ownership early")
	}
}

func TestObservationNativeLossBypassesBlockedRevalidation(t *testing.T) {
	t.Parallel()
	native := observationNative()
	service, root := observationService(t, observationRoot(native), true)
	resume, release := observationGate(t)
	entered := make(chan struct{}, 1)
	native.validate = func(int32) error { entered <- struct{}{}; <-resume; return nil }
	aborted := make(chan error, 1)
	ctx := extension.WithResponseAbort(t.Context(), func(err error) { aborted <- err })
	var emitted atomic.Int32
	result := make(chan error, 1)
	go func() {
		result <- service.Observe(ctx, observationRequest(root), observationBufferBytes, func(*v1.Batch) error {
			emitted.Add(1)
			return nil
		})
	}()
	observationReceive(t, entered)
	observationReceive(t, native.runEntered)
	source := observationSource(t, service)
	observationSend(t, native, 1, extension.Status(v1.Code_RESYNC_REQUIRED, "rooted attachment changed"))
	schedulerCode(t, observationReceive(t, aborted), v1.Code_RESYNC_REQUIRED)
	schedulerCode(t, observationReceive(t, result), v1.Code_RESYNC_REQUIRED)
	observationCharges(t, service, 1, 0, nativeRootDescriptors+observationDescriptorReservation)
	if native.closeCalls.Load() != 0 || emitted.Load() != 0 || source.dirty.Load() {
		t.Fatal("blocked revalidation released handles, established Ready, or retained terminal dirtiness")
	}
	release()
	observationReceive(t, source.done)
	if native.closeOrderWrong.Load() || emitted.Load() != 0 {
		t.Fatal("completed stale revalidation published or raced native Close")
	}
}

func TestObservationCancellationJoinsActualNativePumpBeforeClose(t *testing.T) {
	t.Parallel()
	native := observationNative()
	service, root := observationService(t, observationRoot(native), true)
	resume, release := observationGate(t)
	native.runResume = resume
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ready := make(chan *v1.Batch, 1)
	result := make(chan error, 1)
	go func() {
		result <- service.Observe(ctx, observationRequest(root), observationBufferBytes, func(batch *v1.Batch) error {
			ready <- batch
			return nil
		})
	}()
	observationReceive(t, ready)
	observationReceive(t, native.runEntered)
	source := observationSource(t, service)
	cancel()
	if err := observationReceive(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled pump got %v", err)
	}
	if native.closeCalls.Load() != 0 || native.runFinished.Load() {
		t.Fatal("cancellation claimed native pump completion before Run returned")
	}
	observationCharges(t, service, 1, 0, nativeRootDescriptors+observationDescriptorReservation)
	release()
	observationReceive(t, source.done)
	if native.closeCalls.Load() != 1 || !native.runFinished.Load() || native.closeOrderWrong.Load() {
		t.Fatal("native Close did not follow actual pump completion")
	}
}
