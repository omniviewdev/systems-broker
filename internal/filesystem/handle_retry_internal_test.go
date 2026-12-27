package filesystem

import (
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	publicfilesystem "github.com/omniviewdev/systems-broker/pkg/filesystem"
)

// A call that fails after its worker finished must not hold its admission slot
// when it returns, or an immediate retry is refused although capacity is free.
func TestHandleRetryAfterEmitErrorIsAdmittedWithOneFreeSlot(t *testing.T) {
	t.Parallel()
	service, err := New(t.Context(), Options{
		Roots: []publicfilesystem.RootGrant{{ID: "root", Path: t.TempDir()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	service.mu.Lock()
	held := 0
	for range nativeWorkerLimit - 1 {
		if err = service.admitLocked(); err != nil {
			service.mu.Unlock()
			t.Fatal(err)
		}
		held++
	}
	service.mu.Unlock()
	t.Cleanup(func() {
		for range held {
			service.releaseWorker()
		}
	})
	request := &v1.FilesystemRequest{
		Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}},
	}
	errEmit := errors.New("consumer refused the result")
	// Each round is a fresh chance for the worker to still hold its slot when Handle returns.
	for round := range 200 {
		err = service.Handle(t.Context(), request, 1<<20, func(*v1.FilesystemResult) error { return errEmit })
		if !errors.Is(err, errEmit) {
			t.Fatalf("round %d: first call: %v", round, err)
		}
		emitted := 0
		err = service.Handle(t.Context(), request, 1<<20, func(*v1.FilesystemResult) error {
			emitted++
			return errEmit
		})
		if !errors.Is(err, errEmit) || emitted != 1 {
			t.Fatalf("round %d: retry after an error was refused or not run: %v (emitted %d)", round, err, emitted)
		}
	}
}
