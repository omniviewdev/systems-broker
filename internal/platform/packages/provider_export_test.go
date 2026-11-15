package packages

import (
	"context"
	"os"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// InspectHeldProviderForTest observes a real held file against its native pathname.
// The caller owns file and supplies the actual before-stat, without replacing I/O.
func InspectHeldProviderForTest(
	ctx context.Context,
	inventory *Probe,
	file *os.File,
	before os.FileInfo,
) (*v1.PackageProvider, error) {
	read, err := inspectHeldProviderDatabase(ctx, inventory, file, before)
	if err != nil {
		return nil, err
	}
	provider := newPackageProvider(inventory.provider, inventory.scope)
	applyProviderRead(provider, read)
	return provider, nil
}

// ProviderBatchCapabilityForTest applies production availability aggregation to native fixture evidence.
func ProviderBatchCapabilityForTest(batch *v1.Batch) v1.CapabilityStatus {
	return providerBatchCapability(batch)
}
