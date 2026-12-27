//go:build !linux

package linuxcgroup

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type probe struct{}

// New reports Linux cgroup v2 resource groups as unsupported on this operating system.
func New() extension.Probe { return probe{} }

func (probe) Descriptor() *v1.Descriptor { return descriptor() }

func (probe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{
		Descriptor_: descriptor(), Status: v1.CapabilityStatus_UNSUPPORTED_OS,
		Reason: "Linux cgroup v2 resource groups require Linux",
	}
}

func (probe) Collect(_ context.Context, request *v1.Request) (*v1.Batch, error) {
	if _, err := parseRequest(request); err != nil {
		return nil, err
	}
	return nil, extension.Status(v1.Code_UNSUPPORTED, "Linux cgroup v2 resource groups require Linux")
}
