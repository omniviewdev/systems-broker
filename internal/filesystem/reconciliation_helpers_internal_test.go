package filesystem

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type reconciliationTestRoot struct {
	*observationTestRoot

	supported bool
}

func (root *reconciliationTestRoot) SupportsReconciliation() bool { return root.supported }

type reconciliationTestNative struct {
	*observationTestNative

	directories []*reconciliationTestDirectory
	opens       atomic.Int32
}

func (native *reconciliationTestNative) OpenReconciliationDirectory(
	ctx context.Context,
	work *observationWork,
) (nativeReconciliationDirectory, error) {
	if err := work.nativeCall(ctx); err != nil {
		return nil, err
	}
	index := int(native.opens.Add(1)) - 1
	if index >= len(native.directories) {
		return nil, errors.New("unexpected extra reconciliation pass")
	}
	directory := native.directories[index]
	directory.work = work
	return directory, nil
}

func (native *reconciliationTestNative) RevalidateReconciliation(ctx context.Context, work *observationWork) error {
	if err := work.nativeCall(ctx); err != nil {
		return err
	}
	return native.Revalidate()
}

type reconciliationTestDirectory struct {
	entries      []*v1.FilesystemEntry
	bindings     map[string]*v1.FilesystemEntry
	lookupErrs   map[string]error
	lookups      []string
	onNext       func()
	nextErr      error
	offset       int
	work         *observationWork
	closed       atomic.Int32
	closeEntered chan<- struct{}
	closeWait    <-chan struct{}
	closeErr     error
}

func (directory *reconciliationTestDirectory) NextBounded(
	ctx context.Context,
	maxEntries int,
	work *observationWork,
) ([]*v1.FilesystemEntry, bool, error) {
	if err := work.nativeCall(ctx); err != nil {
		return nil, false, err
	}
	end := min(len(directory.entries), directory.offset+maxEntries)
	entries := directory.entries[directory.offset:end]
	for range entries {
		if err := work.record(ctx); err != nil {
			return nil, false, err
		}
	}
	directory.offset = end
	if directory.onNext != nil {
		hook := directory.onNext
		directory.onNext = nil
		hook()
	}
	return entries, end == len(directory.entries), directory.nextErr
}

func (directory *reconciliationTestDirectory) StatChildBounded(
	ctx context.Context,
	name []byte,
	work *observationWork,
) (*v1.FilesystemEntry, error) {
	if err := work.inspection(ctx); err != nil {
		return nil, err
	}
	if err := work.nativeCall(ctx); err != nil {
		return nil, err
	}
	key := string(name)
	directory.lookups = append(directory.lookups, key)
	if err := directory.lookupErrs[key]; err != nil {
		return nil, err
	}
	if binding, found := directory.bindings[key]; found {
		return binding, nil
	}
	return nil, syscall.ENOENT
}

func (directory *reconciliationTestDirectory) Close() error {
	if directory.closeEntered != nil {
		directory.closeEntered <- struct{}{}
	}
	if directory.closeWait != nil {
		<-directory.closeWait
	}
	directory.closed.Add(1)
	return directory.closeErr
}

func reconciliationNative(directories ...*reconciliationTestDirectory) *reconciliationTestNative {
	return &reconciliationTestNative{observationTestNative: observationNative(), directories: directories}
}

func reconciliationEntry(name string, kind v1.FilesystemEntryType) *v1.FilesystemEntry {
	return &v1.FilesystemEntry{Name: []byte(name), Type: kind}
}

func reconciliationService(
	t *testing.T,
	native *reconciliationTestNative,
	allowed bool,
) (*Service, *heldRoot, *reconciliationTestRoot) {
	t.Helper()
	backend := &reconciliationTestRoot{observationTestRoot: observationRoot(native), supported: true}
	service, root := observationService(t, backend, allowed)
	return service, root, backend
}

func reconciliationRequest(root *heldRoot) *v1.FilesystemObserveRequest {
	request := observationRequest(root)
	request.ContractVersion = reconciliationContractVersion
	request.Reconciliation = &v1.FilesystemReconciliationOptions{
		Projection: v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES,
	}
	return request
}

func runReconciliation(
	t *testing.T,
	service *Service,
	request *v1.FilesystemObserveRequest,
	beforeEmit func(*v1.Batch) error,
) (<-chan *v1.Batch, <-chan error, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	batches := make(chan *v1.Batch, 64)
	result := make(chan error, 1)
	go func() {
		result <- service.Observe(ctx, request, observationBufferBytes, func(batch *v1.Batch) error {
			if beforeEmit != nil {
				if err := beforeEmit(batch); err != nil {
					return err
				}
			}
			batches <- batch
			return nil
		})
	}()
	return batches, result, cancel
}

func reconciliationCommit(t *testing.T, batches <-chan *v1.Batch) []*v1.Batch {
	t.Helper()
	var transaction []*v1.Batch
	for {
		batch := observationReceive(t, batches)
		if batch.GetFilesystemObservation().GetContractVersion() != reconciliationContractVersion ||
			batch.GetSourceGeneration() == "" || batch.GetSequence() == 0 {
			t.Fatal("reconciliation omitted its ordered version-two envelope")
		}
		if len(transaction) > 0 {
			prior := transaction[len(transaction)-1]
			if batch.GetSequence() != prior.GetSequence()+1 ||
				batch.GetSourceGeneration() != prior.GetSourceGeneration() {
				t.Fatal("reconciliation changed source or skipped a published sequence")
			}
		}
		transaction = append(transaction, batch)
		if batch.GetFilesystemObservation().GetReconciliationEnd() != nil {
			return transaction
		}
	}
}

func reconciliationResources(t *testing.T, service *Service, bytes, workers int) {
	t.Helper()
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.reconciliationBytes != bytes || service.reconciliationWorkers != workers ||
		service.reconciliationWaiters > observationStreamLimit {
		t.Fatalf("reconciliation bytes/workers/waiters = %d/%d/%d, want %d/%d/<=2",
			service.reconciliationBytes, service.reconciliationWorkers, service.reconciliationWaiters, bytes, workers)
	}
}
