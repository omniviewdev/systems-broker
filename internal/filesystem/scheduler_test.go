//nolint:testpackage // Scheduler ownership tests need controlled stalls around real native handles, not native-containment substitutes.
package filesystem

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicfilesystem "github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const schedulerWaitLimit = 5 * time.Second

// Stalls model an uninterruptible native call only for admission accounting.
// Real backends still open, inspect, and close all handles used by these tests.
type stalledStatRoot struct {
	nativeRoot

	entered chan struct{}
	resume  <-chan struct{}
	closed  atomic.Int32
}

func (r *stalledStatRoot) Stat(components [][]byte) (*v1.FilesystemEntry, error) {
	r.entered <- struct{}{}
	<-r.resume
	return r.nativeRoot.Stat(components)
}

func (r *stalledStatRoot) Close() error {
	r.closed.Add(1)
	return r.nativeRoot.Close()
}

type stalledNextRoot struct {
	nativeRoot

	entered chan struct{}
	resume  <-chan struct{}
	once    sync.Once
}

func (r *stalledNextRoot) OpenDirectory(components [][]byte) (nativeDirectory, error) {
	directory, err := r.nativeRoot.OpenDirectory(components)
	if err != nil {
		return directory, err
	}
	return &stalledNextDirectory{nativeDirectory: directory, root: r}, nil
}

type stalledNextDirectory struct {
	nativeDirectory

	root *stalledNextRoot
}

func (d *stalledNextDirectory) Next(limit int) ([]*v1.FilesystemEntry, bool, error) {
	d.root.once.Do(func() {
		close(d.root.entered)
		<-d.root.resume
	})
	return d.nativeDirectory.Next(limit)
}

func TestCancelledNativeWorkRetainsAdmissionAndRootOwnership(t *testing.T) {
	t.Parallel()
	service, root := schedulerService(t)
	resume := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(resume) }) })
	stalled := &stalledStatRoot{
		nativeRoot: root.native, entered: make(chan struct{}, nativeWorkerLimit), resume: resume,
	}
	root.native = stalled
	results := make(chan error, nativeWorkerLimit)
	cancels := make([]context.CancelFunc, nativeWorkerLimit)
	var emitted atomic.Int32
	for index := range nativeWorkerLimit {
		ctx, cancel := context.WithCancel(t.Context())
		cancels[index] = cancel
		go func() {
			results <- service.Handle(ctx, schedulerStat(root), maxFilesystemResultBytes,
				func(*v1.FilesystemResult) error { emitted.Add(1); return nil })
		}()
	}
	for range nativeWorkerLimit {
		schedulerReceive(t, stalled.entered)
	}
	for _, cancel := range cancels {
		cancel()
	}
	for range nativeWorkerLimit {
		select {
		case err := <-results:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled caller got %v", err)
			}
		case <-time.After(schedulerWaitLimit):
			t.Fatal("caller did not return while native work remained stalled")
		}
	}
	err := service.Handle(t.Context(), schedulerRoots(), maxFilesystemResultBytes,
		func(*v1.FilesystemResult) error { t.Error("exhausted request emitted result"); return nil })
	schedulerCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	closed := make(chan error, 1)
	go func() { closed <- service.Close() }()
	select {
	case err = <-closed:
		t.Fatalf("service closed roots while native work still owned them: %v", err)
	case <-time.After(10 * time.Millisecond):
	}
	if stalled.closed.Load() != 0 {
		t.Fatal("root closed before native work completed")
	}
	release.Do(func() { close(resume) })
	select {
	case err = <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(schedulerWaitLimit):
		t.Fatal("shutdown did not finish after actual native completion")
	}
	if stalled.closed.Load() != 1 || emitted.Load() != 0 {
		t.Fatal("cancelled work emitted results or root ownership closed more than once")
	}
}

func TestCancelledIteratorRetainsDescriptorAndCursorBudget(t *testing.T) {
	t.Parallel()
	service, root := schedulerService(t)
	service.maxCursors = 1
	resume := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(resume) }) })
	stalled := &stalledNextRoot{nativeRoot: root.native, entered: make(chan struct{}), resume: resume}
	root.native = stalled
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- service.Handle(ctx, schedulerList(root), maxFilesystemResultBytes,
			func(*v1.FilesystemResult) error { t.Error("cancelled page emitted result"); return nil })
	}()
	schedulerReceive(t, stalled.entered)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled iterator got %v", err)
		}
	case <-time.After(schedulerWaitLimit):
		t.Fatal("cancelled page did not return")
	}
	err := service.Handle(t.Context(), schedulerList(root), maxFilesystemResultBytes,
		func(*v1.FilesystemResult) error { t.Error("cursor quota bypass emitted result"); return nil })
	schedulerCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	service.mu.Lock()
	if len(service.cursors) != 1 || service.descriptors < nativeRootDescriptors+nativeCursorDescriptors {
		t.Error("native iterator descriptor charge disappeared before completion")
	}
	service.mu.Unlock()
	release.Do(func() { close(resume) })
	schedulerDrain(t, service)
	if err = service.Handle(t.Context(), schedulerList(root), maxFilesystemResultBytes,
		func(*v1.FilesystemResult) error { return nil }); err != nil {
		t.Fatalf("completed cancelled cursor retained ownership: %v", err)
	}
}

func TestEmitFailureReleasesCursor(t *testing.T) {
	t.Parallel()
	service, root := schedulerService(t)
	service.maxCursors = 1
	emitErr := errors.New("consumer closed")
	err := service.Handle(t.Context(), schedulerList(root), maxFilesystemResultBytes,
		func(*v1.FilesystemResult) error { return emitErr })
	if !errors.Is(err, emitErr) {
		t.Fatalf("emitter failure lost: %v", err)
	}
	schedulerDrain(t, service)
	err = service.Handle(t.Context(), schedulerList(root), listResultOverhead,
		func(*v1.FilesystemResult) error { t.Error("oversized entry emitted result"); return nil })
	schedulerCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	schedulerDrain(t, service)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = service.Handle(ctx, schedulerList(root), maxFilesystemResultBytes,
		func(*v1.FilesystemResult) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation during emit returned %v", err)
	}
	schedulerDrain(t, service)
	service.mu.Lock()
	if len(service.cursors) != 0 || len(service.tokens) != 0 ||
		service.descriptors != nativeRootDescriptors || service.activeWorkers != 0 {
		t.Error("failed emit retained iterator or descriptor ownership")
	}
	service.mu.Unlock()
}

func schedulerService(t *testing.T) (*Service, *heldRoot) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("native filesystem backend unavailable on this OS")
	}
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "child"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := New(t.Context(), Options{Roots: []publicfilesystem.RootGrant{{ID: "root", Path: directory}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := service.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return service, service.rootOrder[0]
}

func schedulerTarget(root *heldRoot) *v1.FilesystemTarget {
	return &v1.FilesystemTarget{
		Root: &v1.FilesystemRootRef{Id: root.id, Generation: root.generation},
		Path: &v1.FilesystemPath{Encoding: root.capabilities.encoding},
	}
}

func schedulerStat(root *heldRoot) *v1.FilesystemRequest {
	return &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_Stat{Stat: &v1.FilesystemStatRequest{
		Target: schedulerTarget(root),
	}}}
}

func schedulerList(root *heldRoot) *v1.FilesystemRequest {
	return &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_List{List: &v1.FilesystemListRequest{
		Target: schedulerTarget(root), Limit: 1,
	}}}
}

func schedulerRoots() *v1.FilesystemRequest {
	return &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}}}
}

func schedulerReceive(t *testing.T, channel <-chan struct{}) {
	t.Helper()
	select {
	case <-channel:
	case <-time.After(schedulerWaitLimit):
		t.Fatal("native scheduler stall did not start")
	}
}

func schedulerDrain(t *testing.T, service *Service) {
	t.Helper()
	done := make(chan struct{})
	go func() { service.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(schedulerWaitLimit):
		t.Fatal("native worker ownership did not drain")
	}
}

func schedulerCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("got %v, want status %s", err, code)
	}
}
