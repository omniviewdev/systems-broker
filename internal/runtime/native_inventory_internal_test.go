package runtime

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type inventoryTestSource struct {
	collect func(context.Context) (*v1.Batch, error)
}

func (*inventoryTestSource) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{Id: "test-native-inventory", Mode: "event"}
}

func (*inventoryTestSource) Capability(context.Context) *v1.Capability {
	return &v1.Capability{Status: v1.CapabilityStatus_AVAILABLE}
}

func (p *inventoryTestSource) Collect(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
	return p.collect(ctx)
}

func (*inventoryTestSource) WatchInventory(ctx context.Context, _ func(*v1.Batch) error) error {
	return ctx.Err()
}

func TestNativeInventoryBackpressureDoesNotHoldCollectionWorkers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		probe := &inventoryTestSource{collect: func(context.Context) (*v1.Batch, error) {
			return &v1.Batch{Records: []*v1.Record{{Id: "example.service"}}}, nil
		}}
		r, err := New(t.Context(), nil, probe)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		q := &v1.Request{Probe: probe.Descriptor().GetId()}
		blocked := make(chan struct{}, collectionWorkers)
		release := make(chan struct{})
		defer close(release)
		for range collectionWorkers {
			go func() {
				handleErr := r.Handle(t.Context(), q, func(*v1.Batch) error {
					blocked <- struct{}{}
					<-release
					return nil
				})
				if handleErr != nil {
					t.Error(handleErr)
				}
			}()
		}
		for range collectionWorkers {
			<-blocked
		}
		var id string
		if err = r.Handle(t.Context(), q, func(batch *v1.Batch) error {
			id = batch.GetRecords()[0].GetId()
			return nil
		}); err != nil || id != "example.service" {
			t.Fatalf("unrelated unary inventory stalled behind response credit: %s, %v", id, err)
		}
	})
}

func TestNativeInventoryCloseWaitsForNativeCleanup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		probe := &inventoryTestSource{collect: func(ctx context.Context) (*v1.Batch, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			<-release
			return nil, ctx.Err()
		}}
		r, err := New(t.Context(), nil, probe)
		if err != nil {
			t.Fatal(err)
		}
		requestDone := make(chan error, 1)
		q := &v1.Request{Probe: probe.Descriptor().GetId()}
		go func() { requestDone <- r.Handle(t.Context(), q, func(*v1.Batch) error { return nil }) }()
		<-started
		closeDone := make(chan error, 1)
		go func() { closeDone <- r.Close() }()
		<-canceled
		synctest.Wait()
		select {
		case err = <-closeDone:
			close(release)
			t.Fatalf("runtime closed before private native connection could close: %v", err)
		default:
			close(release)
		}
		if err = <-closeDone; err != nil {
			t.Fatal(err)
		}
		if err = <-requestDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("collection termination = %v", err)
		}
	})
}
