//go:build linux

package portable

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxprocess"
)

// ProcessDetail samples one verified Linux process lifetime.
func ProcessDetail(ctx context.Context, ref *v1.ProcessRef) (*v1.ProcessDetail, error) {
	return linuxprocess.ReadDetail(ctx, ref)
}

// ProcessInventory samples one section of a verified Linux process lifetime.
func ProcessInventory(
	ctx context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection, limit int,
) (*v1.ProcessInventory, error) {
	return linuxprocess.ReadInventory(ctx, ref, section, limit)
}
