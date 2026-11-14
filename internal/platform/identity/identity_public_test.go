package identity_test

import (
	"context"
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/identity"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestConstructorsAndCancelledCollection(t *testing.T) {
	t.Parallel()
	probes := identity.New()
	want := []string{"identity.users", "identity.groups", "identity.current"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for index, p := range probes {
		if p.Descriptor().GetId() != want[index] {
			t.Fatalf("descriptor = %s", p.Descriptor().GetId())
		}
		_, err := p.Collect(ctx, nil)
		if native, ok := errors.AsType[*extension.Error](err); !ok || native.Code != v1.Code_CANCELLED {
			t.Fatalf("cancelled %s = %v", want[index], err)
		}
	}
}
