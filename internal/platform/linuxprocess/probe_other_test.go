//go:build !linux

package linuxprocess_test

import (
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxprocess"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestNonLinuxReportsUnsupported(t *testing.T) {
	t.Parallel()
	for _, probe := range []extension.Probe{linuxprocess.New(), linuxprocess.NewAt(t.TempDir())} {
		if capability := probe.Capability(t.Context()); capability.GetStatus() != v1.CapabilityStatus_UNSUPPORTED_OS {
			t.Fatalf("native support fabricated: %v", capability)
		}
		if batch, err := probe.Collect(t.Context(), &v1.Request{}); batch != nil {
			t.Fatalf("unsupported collector returned data: %v", batch)
		} else {
			var status *extension.Error
			if !errors.As(err, &status) || status.Code != v1.Code_UNSUPPORTED {
				t.Fatalf("wrong unsupported error: %v", err)
			}
		}
		action, ok := probe.(extension.ActionProbe)
		if !ok {
			t.Fatal("unsupported probe must explicitly reject typed actions")
		}
		if _, err := action.Execute(t.Context(), &v1.Request{}); err == nil {
			t.Fatal("unsupported native action accepted")
		}
	}
}
