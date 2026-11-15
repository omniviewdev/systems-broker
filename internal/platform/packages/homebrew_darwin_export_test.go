//go:build darwin

package packages

import (
	"context"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// CollectHomebrewForTest reads real native metadata under isolated test prefixes.
func CollectHomebrewForTest(ctx context.Context, prefixes []string, description bool) (*v1.Batch, error) {
	bounded, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	return newHomebrewInventory(bounded, description, time.Now()).collectPrefixes(prefixes)
}

// DiscoverHomebrewPrefixesForTest exercises discovery without running Homebrew.
func DiscoverHomebrewPrefixesForTest(ctx context.Context, configured, searchPath string) ([]string, error) {
	return discoverHomebrewPrefixes(ctx, configured, searchPath)
}
