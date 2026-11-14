//go:build !linux

package servicecontrol

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (s *Service) nativeHandle(_ context.Context, _ operation) (*v1.ServiceControlResult, error) {
	return nil, unsupportedNative()
}

func nativeCapability(_ context.Context) (string, error) {
	return "", unsupportedNative()
}

func unsupportedNative() error {
	return extension.Status(
		v1.Code_UNSUPPORTED,
		"native service control requires Linux systemd on the local system bus",
	)
}
