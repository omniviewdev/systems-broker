//go:build !linux

package linuxnetwork

import (
	"context"
	"errors"
	"runtime"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (p *probe) capability(context.Context) *v1.Capability {
	return &v1.Capability{
		Descriptor_: p.Descriptor(),
		Status:      v1.CapabilityStatus_UNSUPPORTED_OS,
		Reason:      "Linux netlink collectors are not implemented on " + runtime.GOOS,
		Source:      "platform capability detection",
		Remediation: "use the Linux broker for these probes; no synthetic network data is returned",
	}
}

func (p *probe) collect(ctx context.Context, _ *v1.Request, _ *networkFilter) (*v1.Batch, error) {
	if err := ctx.Err(); err != nil {
		code := v1.Code_CANCELLED
		if errors.Is(err, context.DeadlineExceeded) {
			code = v1.Code_DEADLINE_EXCEEDED
		}
		return nil, extension.Status(code, "network collection: %s", err)
	}
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"network.%s requires Linux netlink; current operating system is %s",
		p.kind,
		runtime.GOOS,
	)
}
