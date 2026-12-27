//go:build !darwin && !linux

package services

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// ServiceProcesses reads membership only where a native lifetime can be verified.
func ServiceProcesses(context.Context, *v1.ServiceProcessesRequest) (*v1.ServiceProcessesSnapshot, error) {
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"native service process membership is unavailable on this platform",
	)
}
