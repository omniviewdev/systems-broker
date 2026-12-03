//go:build !darwin && !linux

package portable

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// ProcessInventory is unavailable on this platform.
func ProcessInventory(
	context.Context, *v1.ProcessRef, v1.ProcessInventorySection, int,
) (*v1.ProcessInventory, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, "native process inventory requires Darwin or Linux")
}
