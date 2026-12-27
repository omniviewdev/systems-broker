package client_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func inventoryFixtureBatch(ref *v1.ProcessRef, section v1.ProcessInventorySection) *v1.Batch {
	return &v1.Batch{
		InstanceId: testInstance, CollectionStartUnixNano: 10, CollectionEndUnixNano: 20,
		Metadata: &v1.Metadata{HostId: ref.GetHostId(), BootId: ref.GetBootId(), Namespace: ref.GetNamespace(),
			Source: "darwin.libproc", ObservedUnixNano: 20},
		ProcessInventory: &v1.ProcessInventory{Ref: proto.CloneOf(ref), Section: section},
	}
}

func TestProcessInventoryRejectsSwappedLifetimeOrSource(t *testing.T) {
	t.Parallel()
	ref := &v1.ProcessRef{HostId: "target", BootId: "boot", Namespace: "host", Pid: 26, StartToken: 811}
	section := v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
	for _, change := range []struct {
		name   string
		mutate func(*v1.Batch)
	}{
		{"ref", func(b *v1.Batch) { b.ProcessInventory.Ref.StartToken++ }},
		{"broker", func(b *v1.Batch) { b.InstanceId = "other-broker" }},
		{"target", func(b *v1.Batch) { b.Metadata.BootId = "other-boot" }},
		{"unsupported source", func(b *v1.Batch) { b.GetMetadata().Source = "linux/procfs" }},
		{"replay", func(b *v1.Batch) { b.SourceGeneration = "retained" }},
		{"partial lost", func(b *v1.Batch) { b.ProcessInventory.Skipped = 1 }},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, func(_ context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
				b := inventoryFixtureBatch(q.GetProcessInventory().GetRef(), q.GetProcessInventory().GetSection())
				change.mutate(b)
				return emit(b)
			})
			b, err := sdk.ProcessInventory(ctx, ref, section)
			status, ok := errors.AsType[*client.Error](err)
			if b != nil || !ok || status.Code != v1.Code_INCOMPATIBLE_VERSION {
				t.Fatalf("invalid inventory returned evidence or wrong status: %v, %v", b, err)
			}
		})
	}
}

func TestProcessInventoryOlderBrokerDoesNotFallBack(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(_ context.Context, q *v1.Request, _ func(*v1.Batch) error) error {
		if q.GetOperation() != v1.Operation_OPERATION_PROCESS_INVENTORY {
			t.Error("unexpected fallback to another probe")
		}
		return &protocol.Error{Code: v1.Code_INVALID_ARGUMENT, Message: "unknown operation"}
	})
	ref := &v1.ProcessRef{HostId: "target", BootId: "boot", Namespace: "host", Pid: 26, StartToken: 811}
	b, err := sdk.ProcessInventory(ctx, ref, v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES)
	status, ok := errors.AsType[*client.Error](err)
	if b != nil || !ok || status.Code != v1.Code_UNSUPPORTED {
		t.Fatalf("older broker did not return unsupported without data: %v, %v", b, err)
	}
}

func TestLocalProcessInventoryIndependentGrant(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ref := &v1.ProcessRef{HostId: "source", BootId: "boot", Namespace: "host", Pid: 26, StartToken: 811}
	for _, tc := range []struct {
		name    string
		granted bool
	}{
		{"detail-and-control", false},
		{"inventory-only", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sdk, localErr := client.Local(t.Context(), executable, &client.LocalOptions{
				AllowProcessControl: !tc.granted, AllowProcessDetail: !tc.granted, AllowProcessInventory: tc.granted,
			})
			if localErr != nil {
				t.Fatal(localErr)
			}
			t.Cleanup(func() { _ = sdk.Close() })
			b, localErr := sdk.ProcessInventory(
				t.Context(),
				ref,
				v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS,
			)
			if tc.granted {
				if localErr != nil || !proto.Equal(b.GetProcessInventory().GetRef(), ref) {
					t.Fatalf("independent grant did not authorize: %v, %v", b, localErr)
				}
				b, localErr = sdk.ProcessDetail(t.Context(), ref)
			}
			status, ok := errors.AsType[*client.Error](localErr)
			if b != nil || !ok || status.Code != v1.Code_POLICY_DENIED {
				t.Fatalf("grant crossed domains: %v, %v", b, localErr)
			}
		})
	}
}
