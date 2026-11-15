//go:build darwin

package packages

import (
	"context"
	"errors"
	"os"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (p *ProviderProbe) collectHomebrewProviders(ctx context.Context, start time.Time) (*v1.Batch, error) {
	prefixes, err := discoverHomebrewPrefixes(ctx, os.Getenv("HOMEBREW_PREFIX"), os.Getenv("PATH"))
	if err != nil {
		return nil, providerDiscoveryError(err)
	}
	return collectHomebrewProviderPrefixes(ctx, prefixes, start)
}

func collectHomebrewProviderPrefixes(ctx context.Context, prefixes []string, start time.Time) (*v1.Batch, error) {
	if len(prefixes) > maxProviderInstances {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"package provider discovery exceeds its 16-instance bound",
		)
	}
	records := make([]*v1.Record, 0, len(prefixes))
	for _, prefix := range prefixes {
		if err := ctx.Err(); err != nil {
			return nil, providerDiscoveryError(err)
		}
		provider := newPackageProvider(providerFamilyHomebrew, HomebrewProviderScope(prefix))
		read, err := inspectHomebrewProvider(ctx, prefix)
		if err != nil {
			return nil, providerDiscoveryError(err)
		}
		applyProviderRead(provider, read)
		records = append(records, packageProviderRecord(provider))
	}
	if err := ctx.Err(); err != nil {
		return nil, providerDiscoveryError(err)
	}
	return boundedProviderBatch(records, start)
}

func inspectHomebrewProvider(ctx context.Context, prefix string) (providerRead, error) {
	before, err := os.Lstat(prefix)
	if err != nil {
		return providerReadError(err), nil
	}
	if !before.IsDir() {
		return malformedProviderRead(), nil
	}
	tree, err := openHomebrewTree(&homebrewInventory{ctx: ctx}, prefix)
	if err != nil {
		return providerReadError(err), nil
	}
	defer tree.close()
	if !os.SameFile(before, tree.evidence[0].before) {
		return changedProviderRead(), nil
	}
	present := false
	for _, name := range []string{homebrewCellarDirectory, "Caskroom"} {
		if contextErr := ctx.Err(); contextErr != nil {
			return providerRead{}, contextErr
		}
		info, statErr := tree.root.Lstat(name)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return providerReadError(statErr), nil
		}
		if !info.IsDir() {
			return malformedProviderRead(), nil
		}
		directory, openErr := tree.open(tree.directory, name, name, true)
		if openErr != nil {
			return providerReadError(openErr), nil
		}
		if closeErr := directory.Close(); closeErr != nil {
			return providerReadError(closeErr), nil
		}
		present = true
	}
	if !present {
		return providerReadError(os.ErrNotExist), nil
	}
	return inspectHomebrewProviderRevisions(tree, before), nil
}

func inspectHomebrewProviderRevisions(tree *homebrewTree, before os.FileInfo) providerRead {
	pathAfter, err := os.Lstat(tree.prefix)
	if err != nil ||
		!sameRevision(before, pathAfter, revision(before, tree.scope), revisionIfPresent(pathAfter, tree.scope)) {
		return changedProviderRead()
	}
	for _, evidence := range tree.evidence {
		after, statErr := tree.root.Lstat(evidence.path)
		if statErr != nil || !sameRevision(evidence.before, after,
			revision(evidence.before, tree.scope), revisionIfPresent(after, tree.scope)) {
			return changedProviderRead()
		}
	}
	return providerRead{status: v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_READABLE}
}
