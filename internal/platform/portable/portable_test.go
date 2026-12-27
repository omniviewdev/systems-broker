package portable_test

import (
	"context"
	"errors"
	"runtime"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestPortableDescriptors(t *testing.T) {
	t.Parallel()
	const readOnlyOperationCount = 3
	probes := append([]extension.Probe{portable.Processes()}, portable.Network()...)
	want := []string{"processes", "network.interfaces", "network.sockets", "network.routes", "network.neighbors"}
	if len(probes) != len(want) {
		t.Fatalf("probe count: got %d, want %d", len(probes), len(want))
	}
	for index, collector := range probes {
		descriptor := collector.Descriptor()
		if descriptor.GetId() != want[index] {
			t.Fatalf("probe %d: got %q", index, descriptor.GetId())
		}
		if len(descriptor.GetOperations()) != readOnlyOperationCount {
			t.Fatal("portable probe must expose list/get/sampled watch only")
		}
		descriptor.Id = "mutated"
		if collector.Descriptor().GetId() != want[index] {
			t.Fatal("descriptor mutation escaped into probe state")
		}
	}
}

func TestPortableCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := portable.Processes().Collect(ctx, &v1.Request{})
	requirePortableErrorCode(t, err, v1.Code_CANCELLED)
}

func TestPortableEnvironmentPolicy(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"environment", "env", "process.env", "process.environ", "process.environment"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			_, err := portable.Processes().Collect(t.Context(), &v1.Request{Fields: []string{field}})
			requirePortableErrorCode(t, err, v1.Code_POLICY_DENIED)
		})
	}
}

// Darwin and Windows have no cgroup v2 membership: the selector is refused, never ignored.
func TestPortableRefusesCgroupSubtree(t *testing.T) {
	t.Parallel()
	_, err := portable.Processes().Collect(t.Context(), &v1.Request{Filter: &v1.Filter{CgroupSubtree: "lxc/201"}})
	requirePortableErrorCode(t, err, v1.Code_UNSUPPORTED)
}

func TestPortableReadOnlyPolicy(t *testing.T) {
	t.Parallel()
	_, err := portable.Processes().Collect(t.Context(), &v1.Request{Operation: v1.Operation_EXECUTE})
	requirePortableErrorCode(t, err, v1.Code_UNSUPPORTED)
}

func TestDedicatedPlatformsDoNotUsePortableFallback(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		t.Skip("native portable platform")
	}
	capability := portable.Processes().Capability(t.Context())
	if capability.GetStatus() != v1.CapabilityStatus_UNSUPPORTED_OS {
		t.Fatalf("unexpected portable capability: %v", capability)
	}
	_, err := portable.Processes().Collect(t.Context(), &v1.Request{})
	requirePortableErrorCode(t, err, v1.Code_UNSUPPORTED)
}

func requirePortableErrorCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("portable error: got %v, want %v", err, code)
	}
}
