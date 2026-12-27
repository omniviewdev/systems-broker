package services

import (
	"context"
	"errors"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const unitInventorySource = "linux:systemd-system-bus"

type unitInventory struct{}

// NewUnitInventory returns the read-only loaded systemd service and timer probe.
func NewUnitInventory() extension.Probe { return &unitInventory{} }

func (*unitInventory) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:             "service-units",
		Version:        "1",
		Description:    "Loaded system-manager services and timers, selected details, and native changes",
		Domain:         servicesDomain,
		Platforms:      []string{"linux"},
		Operations:     []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:           "event",
		Facilities:     []string{"systemd system-bus D-Bus API"},
		Privileges:     []string{"local system-bus status access; no elevation"},
		Cost:           "one bounded manager list per cut; batched invalidations; property reads only for selected GET",
		Sensitivity:    "unit names, description, state, selected runtime properties and relationships",
		DefaultEnabled: true,
		Dependencies:   []string{"org.freedesktop.systemd1 on the local system bus"},
		Fallback:       "No shell or polling fallback; obtain a fresh cut after loss",
	}
}

func (p *unitInventory) Capability(ctx context.Context) *v1.Capability {
	status, reason := checkUnitInventory(ctx, true)
	return &v1.Capability{Descriptor_: p.Descriptor(), Status: status, Reason: reason, Source: unitInventorySource}
}

func (*unitInventory) AssessCapability(ctx context.Context) (v1.CapabilityStatus, string) {
	return checkUnitInventory(ctx, false)
}

func unitCapabilityFailure(err error) (v1.CapabilityStatus, string) {
	status, _ := errors.AsType[*extension.Error](err)
	code := statusCode(status)
	if code == v1.Code_UNSUPPORTED {
		return v1.CapabilityStatus_UNSUPPORTED_OS, err.Error()
	}
	if code == v1.Code_PERMISSION_DENIED {
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED, err.Error()
	}
	if code == v1.Code_RESOURCE_EXHAUSTED {
		return v1.CapabilityStatus_RESOURCE_LIMIT, err.Error()
	}
	return v1.CapabilityStatus_FAILED, err.Error()
}

func statusCode(status *extension.Error) v1.Code {
	if status == nil {
		return v1.Code_INTERNAL
	}
	return status.Code
}
