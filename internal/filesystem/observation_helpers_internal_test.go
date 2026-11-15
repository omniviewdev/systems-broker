package filesystem

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const observationTestWait = 5 * time.Second

type observationReadRoot struct {
	scans           atomic.Int32
	closed          atomic.Int32
	closeOrderWrong atomic.Bool
	closeCheck      func() bool
}

func (*observationReadRoot) Capabilities() nativeCapabilities {
	return nativeCapabilities{encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES}
}

func (root *observationReadRoot) Stat([][]byte) (*v1.FilesystemEntry, error) {
	root.scans.Add(1)
	return nil, errors.New("unexpected observation stat")
}

func (root *observationReadRoot) OpenDirectory([][]byte) (nativeDirectory, error) {
	root.scans.Add(1)
	return nil, errors.New("unexpected observation enumeration")
}

func (root *observationReadRoot) OpenRegular([][]byte) (*os.File, *v1.FilesystemMetadata, error) {
	root.scans.Add(1)
	return nil, nil, errors.New("unexpected observation content read")
}

func (root *observationReadRoot) Close() error {
	if root.closeCheck != nil && !root.closeCheck() {
		root.closeOrderWrong.Store(true)
	}
	root.closed.Add(1)
	return nil
}

type observationTestRoot struct {
	*observationReadRoot

	open  func([][]byte) (nativeObservation, error)
	calls atomic.Int32
}

func (root *observationTestRoot) OpenObservation(components [][]byte) (nativeObservation, error) {
	root.calls.Add(1)
	return root.open(components)
}

type observationTestEvent struct {
	dirty int
	err   error
	done  chan struct{}
}

type observationTestNative struct {
	evidence        observationEvidence
	events          chan observationTestEvent
	runEntered      chan struct{}
	runResume       <-chan struct{}
	runStarted      atomic.Bool
	runFinished     atomic.Bool
	validate        func(int32) error
	validations     atomic.Int32
	revalidating    atomic.Bool
	closeEntered    chan struct{}
	closeResume     <-chan struct{}
	closeCalls      atomic.Int32
	closeFinished   atomic.Bool
	closeOrderWrong atomic.Bool
}

func (native *observationTestNative) Evidence() observationEvidence {
	return native.evidence
}

func (native *observationTestNative) Revalidate() error {
	if !native.revalidating.CompareAndSwap(false, true) {
		native.closeOrderWrong.Store(true)
	}
	defer native.revalidating.Store(false)
	call := native.validations.Add(1)
	if native.validate != nil {
		return native.validate(call)
	}
	return nil
}

func (native *observationTestNative) Run(ctx context.Context, dirty func()) error {
	native.runStarted.Store(true)
	close(native.runEntered)
	defer native.runFinished.Store(true)
	for {
		select {
		case event := <-native.events:
			for range event.dirty {
				dirty()
			}
			close(event.done)
			if event.err != nil {
				return event.err
			}
		case <-ctx.Done():
			if native.runResume != nil {
				<-native.runResume
			}
			return ctx.Err()
		}
	}
}

func (native *observationTestNative) Close() error {
	native.closeCalls.Add(1)
	if (native.runStarted.Load() && !native.runFinished.Load()) || native.revalidating.Load() {
		native.closeOrderWrong.Store(true)
	}
	close(native.closeEntered)
	if native.closeResume != nil {
		<-native.closeResume
	}
	native.closeFinished.Store(true)
	return nil
}

func observationNative() *observationTestNative {
	return &observationTestNative{
		evidence: observationEvidence{
			backend: "fake-native", directoryIdentity: []byte("held-directory"),
			limitations: []string{"Invalidation only; no enumeration, names, content, or history"},
		},
		events: make(chan observationTestEvent), runEntered: make(chan struct{}), closeEntered: make(chan struct{}),
	}
}

func observationRoot(native nativeObservation) *observationTestRoot {
	return &observationTestRoot{
		observationReadRoot: &observationReadRoot{},
		open:                func([][]byte) (nativeObservation, error) { return native, nil },
	}
}

func observationService(t *testing.T, native nativeRoot, allowed bool) (*Service, *heldRoot) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	root := &heldRoot{
		id: "selected", generation: "held-root-generation", observeMetadata: allowed,
		capabilities: native.Capabilities(), native: native,
	}
	service := &Service{
		ctx: ctx, cancel: cancel, closedDone: make(chan struct{}),
		roots: map[string]*heldRoot{root.id: root}, rootOrder: []*heldRoot{root},
		cursors: make(map[*directoryCursor]struct{}), tokens: make(map[string]*directoryCursor),
		observations: make(map[*directoryObservation]struct{}), maxCursors: 1, cursorIdle: defaultCursorIdle,
		descriptors: nativeRootDescriptors,
		descriptorLimit: nativeRootDescriptors + nativeCursorDescriptors +
			nativeWorkerLimit*nativeWorkerDescriptors + observationStreamLimit*observationDescriptorReservation,
	}
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Error(err)
		}
	})
	return service, root
}

func observationRequest(root *heldRoot) *v1.FilesystemObserveRequest {
	return &v1.FilesystemObserveRequest{
		ContractVersion: observationContractVersion,
		Target: &v1.FilesystemTarget{
			Root: &v1.FilesystemRootRef{Id: root.id, Generation: root.generation},
			Path: &v1.FilesystemPath{Encoding: root.capabilities.encoding},
		},
	}
}

func observationGate(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	resume := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(release)
	return resume, release
}

func observationReceive[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(observationTestWait):
		t.Fatal("filesystem observation gate did not complete")
		var zero T
		return zero
	}
}

func observationSend(t *testing.T, native *observationTestNative, dirty int, err error) {
	t.Helper()
	event := observationTestEvent{dirty: dirty, err: err, done: make(chan struct{})}
	select {
	case native.events <- event:
	case <-time.After(observationTestWait):
		t.Fatal("native observation pump stopped draining")
	}
	observationReceive(t, event.done)
}

func observationSource(t *testing.T, service *Service) *directoryObservation {
	t.Helper()
	service.mu.Lock()
	defer service.mu.Unlock()
	if len(service.observations) != 1 {
		t.Fatalf("got %d observation sources, want one", len(service.observations))
	}
	for source := range service.observations {
		return source
	}
	t.Fatal("missing observation source")
	return nil
}

func observationCharges(t *testing.T, service *Service, sources, workers, descriptors int) {
	t.Helper()
	service.mu.Lock()
	defer service.mu.Unlock()
	if len(service.observations) != sources || service.activeWorkers != workers || service.descriptors != descriptors {
		t.Fatalf("sources/workers/descriptors = %d/%d/%d, want %d/%d/%d",
			len(service.observations), service.activeWorkers, service.descriptors, sources, workers, descriptors)
	}
}
