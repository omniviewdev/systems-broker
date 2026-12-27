package client_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func TestProcessDetailRejectsInvalidSample(t *testing.T) {
	t.Parallel()
	ref := &v1.ProcessRef{HostId: "source-host", BootId: "source-boot", Namespace: "host", Pid: 26, StartToken: 811}
	for _, test := range []struct {
		name   string
		mutate func(*v1.Batch)
	}{
		{"stale process", func(b *v1.Batch) { b.GetProcessDetail().Ref.StartToken++ }},
		{"wrong broker", func(b *v1.Batch) { b.InstanceId = "other-broker" }},
		{"wrong target", func(b *v1.Batch) { b.GetMetadata().BootId = "other-boot" }},
		{"outside collection", func(b *v1.Batch) { b.GetMetadata().ObservedUnixNano = 1 }},
		{"denied but present", func(b *v1.Batch) { b.GetProcessDetail().RusageStatus = v1.Code_PERMISSION_DENIED }},
		{"known but absent", func(b *v1.Batch) { b.GetProcessDetail().DiskReadBytes = nil }},
		{"denial hidden", func(b *v1.Batch) { b.Metadata.Partial = false }},
		{"enters replay", func(b *v1.Batch) { b.Sequence = 1 }},
		{"valid", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				batch := detailFixtureBatch(ref)
				if test.mutate != nil {
					test.mutate(batch)
				}
				return emit(batch)
			})
			batch, err := sdk.ProcessDetail(ctx, ref)
			if test.mutate == nil {
				detail := batch.GetProcessDetail()
				if err != nil || detail == nil || detail.DiskReadBytes == nil || detail.GetDiskReadBytes() != 0 {
					t.Fatalf("measured zero did not survive the detail call: %v, %v", batch, err)
				}
				return
			}
			status, ok := errors.AsType[*client.Error](err)
			if batch != nil || !ok || status.Code != v1.Code_INCOMPATIBLE_VERSION {
				t.Fatalf("invalid detail returned a batch or wrong status: %v, %v", batch, err)
			}
		})
	}
}

func TestLocalProcessDetailIndependentOfProcessControl(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ref := &v1.ProcessRef{HostId: "source-host", BootId: "source-boot", Namespace: "host", Pid: 26, StartToken: 811}
	for _, test := range []struct {
		name    string
		granted bool
	}{
		{"process-control-only", false},
		{"process-detail-only", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, localErr := client.Local(t.Context(), executable, &client.LocalOptions{
				AllowProcessControl: !test.granted,
				AllowProcessDetail:  test.granted,
			})
			if localErr != nil {
				t.Fatal(localErr)
			}
			t.Cleanup(func() { _ = sdk.Close() })
			batch, localErr := sdk.ProcessDetail(t.Context(), ref)
			if test.granted {
				if localErr != nil || !proto.Equal(batch.GetProcessDetail().GetRef(), ref) {
					t.Fatalf("explicit grant did not authorize detail: %v, %v", batch, localErr)
				}
				return
			}
			status, ok := errors.AsType[*client.Error](localErr)
			if batch != nil || !ok || status.Code != v1.Code_POLICY_DENIED {
				t.Fatalf("process control implicitly authorized detail: %v, %v", batch, localErr)
			}
		})
	}
}

func detailFixtureBatch(ref *v1.ProcessRef) *v1.Batch {
	return &v1.Batch{
		InstanceId: testInstance, CollectionStartUnixNano: 10, CollectionEndUnixNano: 20,
		Metadata: &v1.Metadata{
			HostId: ref.GetHostId(), BootId: ref.GetBootId(), Namespace: ref.GetNamespace(),
			Source: "darwin.libproc", ObservedUnixNano: 20, Partial: true,
		},
		ProcessDetail: &v1.ProcessDetail{
			Ref: proto.CloneOf(ref), ExecutableStatus: v1.Code_PERMISSION_DENIED,
			VirtualStatus: v1.Code_INTERNAL, CpuStatus: v1.Code_INTERNAL,
			RssBytes: proto.Uint64(12), PhysicalFootprintBytes: proto.Uint64(18),
			DiskReadBytes: proto.Uint64(0), DiskWriteBytes: proto.Uint64(5),
		},
	}
}
