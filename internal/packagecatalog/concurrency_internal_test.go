package packagecatalog

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const coalescedWaiters = 16

func TestDefaultDenyAndCacheMissNeverStartNetwork(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls.Add(1)
		return testResponse(request, http.StatusOK, strings.NewReader(formulaFixture)), nil
	})
	denied := newService(Options{}, transport)
	t.Cleanup(func() { _ = denied.Close() })
	if _, err := denied.Refresh(t.Context(), KindFormula); !errors.Is(err, ErrDenied) {
		t.Fatalf("zero policy admitted source work: %v", err)
	}
	if _, err := denied.Page(t.Context(), boundQuery()); !errors.Is(err, ErrDenied) {
		t.Fatalf("zero policy admitted cache access: %v", err)
	}
	allowed := testService(t, transport)
	if _, err := allowed.Page(t.Context(), boundQuery()); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("cache miss did not remain explicit: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("policy denial or cache miss initiated a hidden refresh")
	}
}

func TestCoalescedRefreshCallerCancellationDoesNotCancelOtherWaiters(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return testResponse(request, http.StatusOK, strings.NewReader(formulaFixture)), nil
		case <-request.Context().Done():
			return nil, request.Context().Err()
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := asyncRefresh(ctx, service, KindFormula)
	awaitSignal(t, started)
	results := make([]<-chan refreshResult, 0, coalescedWaiters-1)
	for range coalescedWaiters - 1 {
		results = append(results, asyncRefresh(t.Context(), service, KindFormula))
	}
	awaitWaiters(t, service, 0, coalescedWaiters)
	cancel()
	if result := awaitResult(t, first); !errors.Is(result.err, context.Canceled) {
		t.Fatalf("canceled caller did not detach: %v", result.err)
	}
	close(release)
	generation := ""
	for _, result := range results {
		completed := awaitResult(t, result)
		if completed.err != nil || !completed.snapshot.Complete {
			t.Fatalf("one caller canceled shared source work: %+v, %v", completed.snapshot, completed.err)
		}
		if generation != "" && generation != completed.snapshot.Generation {
			t.Fatal("coalesced callers observed distinct promotions")
		}
		generation = completed.snapshot.Generation
	}
	if calls.Load() != 1 {
		t.Fatalf("coalesced admission launched %d requests", calls.Load())
	}
}

func TestFinalCanceledWaiterCannotPromoteLateSuccessfulResponse(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		close(started)
		// Deliberately ignore request cancellation to exercise the promotion fence.
		<-release
		return testResponse(request, http.StatusOK, strings.NewReader(formulaFixture)), nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := asyncRefresh(ctx, service, KindFormula)
	awaitSignal(t, started)
	flight := awaitWaiters(t, service, 0, 1)
	cancel()
	if completed := awaitResult(t, result); !errors.Is(completed.err, context.Canceled) {
		t.Fatalf("last caller did not detach: %v", completed.err)
	}
	close(release)
	awaitSignal(t, flight.done)
	page, err := service.Page(t.Context(), boundQuery())
	if !errors.Is(err, ErrNoSnapshot) || page.Snapshot.Complete || !page.Snapshot.Stale ||
		page.Snapshot.LastError != "refresh canceled" {
		t.Fatalf("abandoned work promoted after cancellation: %+v, %v", page, err)
	}
}

func TestCloseCancelsRefreshAndDiscardsCurrentGeneration(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	started := make(chan struct{})
	canceled := make(chan struct{})
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return testResponse(request, http.StatusOK, strings.NewReader(formulaFixture)), nil
		}
		close(started)
		<-request.Context().Done()
		close(canceled)
		return nil, request.Context().Err()
	})
	primeSource(t, service, KindFormula)
	result := asyncRefresh(t.Context(), service, KindFormula)
	awaitSignal(t, started)
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	awaitSignal(t, canceled)
	if completed := awaitResult(t, result); !errors.Is(completed.err, ErrClosed) || completed.snapshot.Complete {
		t.Fatalf("close retained generation or misreported canceled work: %+v, %v", completed.snapshot, completed.err)
	}
	if _, err := service.Page(t.Context(), boundQuery()); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed service still serves cache: %v", err)
	}
	if err := service.Close(); err != nil {
		t.Fatalf("close is not idempotent: %v", err)
	}
}

func TestFormulaAdmissionDoesNotBlockIndependentCaskSlot(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		if request.URL.String() == caskURL {
			return testResponse(request, http.StatusOK, strings.NewReader(caskFixture)), nil
		}
		close(started)
		<-request.Context().Done()
		return nil, request.Context().Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	formula := asyncRefresh(ctx, service, KindFormula)
	awaitSignal(t, started)
	cask := asyncRefresh(t.Context(), service, KindCask)
	if completed := awaitResult(t, cask); completed.err != nil || completed.snapshot.Kind != KindCask {
		t.Fatalf("blocked formula held independent cask admission: %+v, %v", completed.snapshot, completed.err)
	}
	cancel()
	if completed := awaitResult(t, formula); !errors.Is(completed.err, context.Canceled) {
		t.Fatalf("blocked formula did not cancel: %v", completed.err)
	}
}

func awaitWaiters(t *testing.T, service *Service, index, count int) *refreshFlight {
	t.Helper()
	deadline := time.NewTimer(testTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		service.mu.Lock()
		flight := service.slots[index].flight
		ready := flight != nil && flight.waiters >= count
		service.mu.Unlock()
		if ready {
			return flight
		}
		select {
		case <-deadline.C:
			t.Fatalf("refresh did not admit %d coalesced waiters", count)
			return nil
		case <-tick.C:
		}
	}
}
