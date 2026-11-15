//go:build !darwin && !linux && !windows

package services

import (
	"context"
	"runtime"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func collectServices(ctx, _ context.Context) (*v1.Batch, error) {
	if err := ctx.Err(); err != nil {
		return nil, nativeError(err, "service collection")
	}
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"Service enumeration is not implemented for %s; no stable public native backend is available",
		runtime.GOOS,
	)
}
