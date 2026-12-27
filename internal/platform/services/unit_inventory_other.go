//go:build !linux

package services

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const noSystemdInventory = "native unit inventory requires Linux systemd"

func checkUnitInventory(context.Context, bool) (v1.CapabilityStatus, string) {
	return v1.CapabilityStatus_UNSUPPORTED_OS, noSystemdInventory
}

func (*unitInventory) Collect(context.Context, *v1.Request) (*v1.Batch, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, noSystemdInventory)
}

func (*unitInventory) WatchInventory(context.Context, func(*v1.Batch) error) error {
	return extension.Status(v1.Code_UNSUPPORTED, noSystemdInventory)
}
