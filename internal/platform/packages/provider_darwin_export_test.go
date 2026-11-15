//go:build darwin

package packages

import (
	"context"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// CollectHomebrewProvidersForTest checks actual isolated prefix directories only.
func CollectHomebrewProvidersForTest(ctx context.Context, prefixes []string) (*v1.Batch, error) {
	bounded, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	return collectHomebrewProviderPrefixes(bounded, prefixes, time.Now())
}

// DiscoverHomebrewProvidersForTest uses production safe prefix discovery without changing process environment.
func DiscoverHomebrewProvidersForTest(ctx context.Context, configured, searchPath string) (*v1.Batch, error) {
	bounded, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	prefixes, err := discoverHomebrewPrefixes(bounded, configured, searchPath)
	if err != nil {
		return nil, providerDiscoveryError(err)
	}
	return collectHomebrewProviderPrefixes(bounded, prefixes, time.Now())
}
