package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestDeviceDetailsDoNotEnterPollingOrHistory(t *testing.T) {
	t.Parallel()
	p := devicedetails.Disk(func(_ context.Context, b *v1.Batch) error {
		b.Records = []*v1.Record{{Id: "disk0", Value: &v1.Record_DiskDetails{DiskDetails: &v1.DiskDetails{
			Name: "disk0", Volumes: []*v1.DiskVolume{{Mount: "/test-mount", AvailableBytes: new(uint64(0))}},
		}}}}
		return nil
	})
	ctx := t.Context()
	r, err := New(ctx, nil, p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	var result *v1.Batch
	emit := func(b *v1.Batch) error {
		result = b
		return nil
	}
	if handleErr := r.Handle(ctx, &v1.Request{Probe: devicedetails.DiskProbe}, emit); handleErr != nil {
		t.Fatal(handleErr)
	}
	if result.GetKind() != v1.EventKind_SNAPSHOT_START || result.GetInstanceId() != r.InstanceID() ||
		result.GetSourceGeneration() != "" || len(result.GetRecords()) != 1 || result.GetRecords()[0].GetDiskDetails() == nil {
		t.Fatal("device details were not returned as a typed one-shot cut")
	}
	for _, req := range []*v1.Request{
		{Probe: devicedetails.DiskProbe, Operation: v1.Operation_WATCH},
		{Probe: devicedetails.DiskProbe, Operation: v1.Operation_GET, Id: "disk0"},
		{Probe: devicedetails.DiskProbe, Operation: v1.Operation_HISTORY, InstanceId: r.InstanceID(), SourceGeneration: "1"},
		{Probe: devicedetails.DiskProbe, Limit: 1},
		{Probe: devicedetails.DiskProbe, Filter: &v1.Filter{Namespace: "host"}},
	} {
		result = nil
		status, ok := errors.AsType[*extension.Error](r.Handle(ctx, req, emit))
		if !ok || status.Code != v1.Code_INVALID_ARGUMENT || result != nil {
			t.Fatal("device details allowed streaming, replay, or selectors")
		}
	}
	r.mu.Lock()
	retained := len(r.groups) != 0 || r.snapshotBytes != 0 || r.publicationBytes != 0
	r.mu.Unlock()
	if retained {
		t.Fatal("optional mount details entered runtime retention")
	}
}

func TestDriveTopologyPolicyAndBusyMessagesStayTrue(t *testing.T) {
	t.Parallel()
	r, err := New(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	noBatch := func(*v1.Batch) error { return nil }
	err = r.Handle(t.Context(), &v1.Request{Probe: devicedetails.DriveTopologyProbe}, noBatch)
	if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_POLICY_DENIED &&
		status.Code != v1.Code_UNSUPPORTED || status.Code == v1.Code_POLICY_DENIED &&
		!strings.Contains(status.Message, "--allow-drive-topology") {
		t.Fatalf("policy denial must name the drive topology grant: %v", err)
	}

	started, release := make(chan struct{}), make(chan struct{})
	p := devicedetails.DriveTopology(func(context.Context, *v1.Batch) error {
		close(started)
		<-release
		return nil
	}, false)
	busy, err := New(t.Context(), nil, p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.Close() })
	done := make(chan error, 1)
	go func() {
		done <- busy.Handle(t.Context(), &v1.Request{Probe: devicedetails.DriveTopologyProbe}, noBatch)
	}()
	<-started
	err = busy.Handle(t.Context(), &v1.Request{Probe: devicedetails.DriveTopologyProbe}, noBatch)
	close(release)
	if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_RESOURCE_EXHAUSTED ||
		!strings.Contains(status.Message, "busy") {
		t.Fatalf("a second request must say the collection is busy: %v", err)
	}
	if first := <-done; first != nil {
		t.Fatal(first)
	}
}
