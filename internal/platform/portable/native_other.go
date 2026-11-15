//go:build !darwin && !windows

package portable

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func nativeFacilities(string) []string { return nil }

func nativeCapability(context.Context, string) (v1.CapabilityStatus, string) {
	return v1.CapabilityStatus_UNSUPPORTED_OS, "portable probes require Darwin or Windows; Linux uses dedicated native platform probes"
}

func nativeCollect(
	context.Context, string, *v1.Request, *processSampling,
) (nativeIdentity, []*v1.Record, limitations, error) {
	return nativeIdentity{}, nil, limitations{}, extension.Status(
		v1.Code_UNSUPPORTED,
		"portable probes require Darwin or Windows",
	)
}
