package devicedetails

import (
	"context"
	"errors"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestDeviceDetailsCancellationDoesNotFreeBusyNativeSlot(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := Network(func(context.Context, *v1.Batch) error {
		close(started)
		<-release // Model the OS call that cannot be interrupted.
		return nil
	})
	finished := make(chan error, 1)
	go func() {
		_, err := p.Collect(ctx, &v1.Request{})
		finished <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("native collector did not start")
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("cancellation returned native data")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation waited for the native syscall")
	}
	other := Network(func(context.Context, *v1.Batch) error { return nil })
	b, err := other.Collect(t.Context(), &v1.Request{})
	if status, ok := errors.AsType[*extension.Error](
		err,
	); !ok || status.Code != v1.Code_RESOURCE_EXHAUSTED ||
		b != nil {
		t.Fatal("repeat requests can accumulate workers while a canceled syscall is still running")
	}
}
