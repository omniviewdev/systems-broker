//go:build !linux

package servicecontrol_test

import (
	"slices"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	publicservicecontrol "github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

func TestUnsupportedPlatformsNeverAdvertiseNativeServiceControl(t *testing.T) {
	t.Parallel()
	start := v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START
	service := newService(t, []publicservicecontrol.Grant{
		{
			Manager: "systemd",
			Scope:   "system",
			Units:   []string{"alpha.service"},
			Actions: []v1.ServiceControlAction{start},
		},
	})
	capability := service.Capability(t.Context())
	if capability.GetStatus() != v1.CapabilityStatus_UNSUPPORTED_OS ||
		!slices.Equal(capability.GetDescriptor_().GetPlatforms(), []string{"linux"}) {
		t.Fatal("unsupported platform advertised native control")
	}
	assertNoResult(t.Context(), t, service, inspectRequest("alpha.service"), 8192, v1.Code_UNSUPPORTED)
	assertNoResult(t.Context(), t, service, executeRequest("alpha.service", start), 8192, v1.Code_UNSUPPORTED)
}
