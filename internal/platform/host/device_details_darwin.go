//go:build darwin

package host

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// DiskDetails returns the native whole-disk and local mount details probe.
func DiskDetails() extension.Probe {
	return devicedetails.Disk(func(ctx context.Context, b *v1.Batch) error {
		collectIdentity(ctx, b.GetMetadata())
		if err := ctx.Err(); err != nil {
			return err
		}
		return collectDiskDetails(ctx, b)
	})
}
