//go:build !linux

package linuxnetwork_test

import (
	"context"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxnetwork"
)

func TestNonLinuxProbesAreHonestlyUnsupported(t *testing.T) {
	t.Parallel()
	for _, p := range linuxnetwork.New() {
		capability := p.Capability(t.Context())
		if capability.GetStatus() != v1.CapabilityStatus_UNSUPPORTED_OS || capability.GetReason() == "" ||
			capability.GetDescriptor_().GetId() != p.Descriptor().GetId() {
			t.Fatalf("unsupported platform capability: %v", capability)
		}
		batch, err := p.Collect(t.Context(), nil)
		assertNetworkCode(t, err, v1.Code_UNSUPPORTED)
		if batch != nil {
			t.Fatal("unsupported collector returned synthetic data")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = p.Collect(ctx, nil)
		assertNetworkCode(t, err, v1.Code_CANCELLED)
	}
}
