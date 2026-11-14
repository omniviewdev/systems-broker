//go:build !linux || (!amd64 && !arm64)

package tracing

import (
	"context"
	"runtime"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type nativeState struct{}

func nativeCapability(ctx context.Context, p *probe) *v1.Capability {
	c := &v1.Capability{
		Descriptor_: p.Descriptor(),
		Status:      v1.CapabilityStatus_UNSUPPORTED_OS,
		Source:      tracingSource,
		Reason:      "Native lifecycle tracing requires Linux amd64 or arm64; current target is " + runtime.GOOS + "/" + runtime.GOARCH,
		Remediation: "Use " + p.fallback() + " without advanced tracing",
	}
	if err := ctx.Err(); err != nil {
		c.Status, c.Reason = v1.CapabilityStatus_FAILED, err.Error()
	}
	return c
}

func (*probe) openNative(context.Context, string, kernelFilter) (eventSession, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, "native lifecycle tracing requires Linux amd64 or arm64")
}
