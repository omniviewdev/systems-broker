//go:build !linux

package linuxsensors

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type probe struct{}

// New reports Linux hwmon sensors as unsupported on this operating system.
func New() extension.Probe { return probe{} }

func (probe) Descriptor() *v1.Descriptor { return descriptor() }

func (probe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{
		Descriptor_: descriptor(), Status: v1.CapabilityStatus_UNSUPPORTED_OS,
		Reason: "hwmon sensors are read on Linux only",
	}
}

func (probe) Collect(context.Context, *v1.Request) (*v1.Batch, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, "hwmon sensors are read on Linux only")
}
