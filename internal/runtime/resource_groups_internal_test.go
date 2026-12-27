package runtime

import (
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestResourceGroupSelectionIsValidatedAndProbeBound(t *testing.T) {
	t.Parallel()
	selection := &v1.ResourceGroupSelection{Roots: []string{"qemu.slice"}, Depth: 1, MaxGroups: 16}
	if err := validate(
		&v1.Request{Probe: "resource-groups", Filter: &v1.Filter{ResourceGroups: selection}},
	); err != nil {
		t.Fatalf("valid selection: %v", err)
	}
	for _, request := range []*v1.Request{
		{Probe: processesProbeID, Filter: &v1.Filter{ResourceGroups: selection}},
		{Probe: "resource-groups", Filter: &v1.Filter{ResourceGroups: &v1.ResourceGroupSelection{
			Roots: []string{"../etc"}, MaxGroups: 1,
		}}},
		{Probe: "resource-groups", Filter: &v1.Filter{ResourceGroups: &v1.ResourceGroupSelection{
			Roots: []string{"qemu.slice"}, MaxGroups: 4097,
		}}},
	} {
		err := validate(request)
		if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_INVALID_ARGUMENT {
			t.Fatalf("%v: %v", request, err)
		}
	}
}
