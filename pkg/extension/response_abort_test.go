package extension_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestResponseAbortRequiresErrorAndOwnedHook(t *testing.T) {
	t.Parallel()
	failure := errors.New("attachment lost")
	if extension.AbortResponse(t.Context(), failure) {
		t.Fatal("context without a transport hook accepted abort")
	}
	if extension.AbortResponse(extension.WithResponseAbort(t.Context(), nil), failure) {
		t.Fatal("nil transport hook accepted abort")
	}
	var received error
	ctx := extension.WithResponseBudget(t.Context(), 128)
	ctx = extension.WithResponseAbort(ctx, func(err error) { received = err })
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	if extension.AbortResponse(child, nil) || received != nil {
		t.Fatal("nil error aborted a live response")
	}
	if !extension.AbortResponse(child, failure) || !errors.Is(received, failure) {
		t.Fatal("derived context lost the owned hook or exact error")
	}
	if extension.ResponseBudget(child) != 128 || child.Err() != nil {
		t.Fatal("hook changed unrelated response context state")
	}
}

func TestResponseAbortScopesNestedHooks(t *testing.T) {
	t.Parallel()
	failure := errors.New("attachment lost")
	var outerCalls, innerCalls int
	outer := extension.WithResponseAbort(t.Context(), func(error) { outerCalls++ })
	inner := extension.WithResponseAbort(outer, func(error) { innerCalls++ })
	if !extension.AbortResponse(inner, failure) || outerCalls != 0 || innerCalls != 1 {
		t.Fatal("inner response aborted a different response")
	}
	if !extension.AbortResponse(outer, failure) || outerCalls != 1 || innerCalls != 1 {
		t.Fatal("nested hook replaced its parent response hook")
	}
}

func TestResponseAbortSupportsConcurrentCallers(t *testing.T) {
	t.Parallel()
	failure := errors.New("attachment lost")
	const callers = 8
	errorsSeen := make(chan error, callers)
	ctx := extension.WithResponseAbort(t.Context(), func(err error) { errorsSeen <- err })
	var workers sync.WaitGroup
	for range callers {
		workers.Go(func() {
			if !extension.AbortResponse(ctx, failure) {
				t.Error("concurrent caller lost response hook")
			}
		})
	}
	workers.Wait()
	close(errorsSeen)
	for err := range errorsSeen {
		if !errors.Is(err, failure) {
			t.Fatalf("abort error changed: %v", err)
		}
	}
}
