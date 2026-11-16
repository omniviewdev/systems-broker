package packagecatalog

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

type cancelRead struct {
	ctx     context.Context
	prefix  *strings.Reader
	blocked chan struct{}
}

func (r *cancelRead) Read(destination []byte) (int, error) {
	if r.prefix != nil {
		count, _ := r.prefix.Read(destination)
		if count != 0 {
			return count, nil
		}
		r.prefix = nil
		close(r.blocked)
	}
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

func TestCanceledPartialDecodeRetainsPriorGenerationAndError(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	blocked := make(chan struct{})
	service := testService(t, func(request *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return testResponse(request, http.StatusOK, strings.NewReader(formulaFixture)), nil
		}
		body := &cancelRead{ctx: request.Context(), prefix: strings.NewReader(`[{"name":"new"},`), blocked: blocked}
		return testResponse(request, http.StatusOK, body), nil
	})
	prior := primeSource(t, service, KindFormula)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := asyncRefresh(ctx, service, KindFormula)
	awaitSignal(t, blocked)
	flight := awaitWaiters(t, service, 0, 1)
	cancel()
	completed := awaitResult(t, result)
	if !errors.Is(completed.err, context.Canceled) || completed.snapshot.Generation != prior.Generation ||
		!completed.snapshot.Stale || completed.snapshot.LastError != "refresh canceled" {
		t.Fatalf("canceled staged decode lost prior source/error evidence: %+v, %v", completed.snapshot, completed.err)
	}
	awaitSignal(t, flight.done)
	page, err := service.Page(t.Context(), boundQuery())
	if err != nil || page.Snapshot.Generation != prior.Generation || len(page.Entries) != prior.Total ||
		page.Entries[0].Name != "alpha" || calls.Load() != 2 {
		t.Fatalf("cancellation promoted partial entries or triggered retry: %+v, %v", page, err)
	}
}
