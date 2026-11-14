//go:build !linux

package linuxprocess

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type unsupportedProbe struct{}

// New reports unsupported on non-Linux systems; it never substitutes local data.
func New() extension.Probe { return unsupportedProbe{} }

// NewAt reports unsupported on non-Linux systems, including fixture roots.
func NewAt(root string) extension.Probe { return unsupportedProbe{} }

func (unsupportedProbe) Descriptor() *v1.Descriptor { return descriptor() }
func (unsupportedProbe) Capability(ctx context.Context) *v1.Capability {
	return &v1.Capability{
		Descriptor_: descriptor(),
		Status:      v1.CapabilityStatus_UNSUPPORTED_OS,
		Reason:      "Native Linux procfs and pidfd interfaces require Linux",
		Source:      "linux/procfs",
		Remediation: "Run the Linux collector on a Linux host",
	}
}
func (unsupportedProbe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"Linux process collection is unavailable on this operating system",
	)
}
func (unsupportedProbe) Execute(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, "Linux pidfd actions are unavailable on this operating system")
}
