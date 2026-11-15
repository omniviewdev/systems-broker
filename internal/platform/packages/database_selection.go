package packages

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// resolveDatabase snapshots the selected adapter without changing a shared probe.
// Only absence of dpkg permits automatic APK selection; denial is never fallback.
// The selected clone remains available on error for provider discovery evidence.
func (p *Probe) resolveDatabase(ctx context.Context) (*Probe, error) {
	if p.auto {
		return selectLinuxDatabase(ctx, p, p.path, defaultAPKDatabasePath)
	}
	selected := *p
	return &selected, selected.databaseSelectionError(ctx)
}

func selectLinuxDatabase(ctx context.Context, original *Probe, dpkgPath, apkPath string) (*Probe, error) {
	value := *original
	value.auto = false
	selected := &value
	if err := selected.databaseSelectionError(ctx); err != nil {
		return selected, err
	}
	_, err := os.Lstat(dpkgPath)
	if err == nil {
		return selected, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return selected, err
	}
	selected.provider, selected.path = apkProvider, apkPath
	selected.scope, selected.source = "system:layer:0", "linux:apk-installed"
	if err = ctx.Err(); err != nil {
		return selected, err
	}
	if _, err = os.Lstat(apkPath); err != nil {
		return selected, err
	}
	return selected, nil
}

func (p *Probe) databaseSelectionError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.pathErr != nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid configured package provider or database path")
	}
	return nil
}

func (p *Probe) collectInstalled(
	ctx context.Context, database *openedDatabase, enrichment packageEnrichment, start time.Time,
) (*v1.Batch, error) {
	var batch *v1.Batch
	var err error
	switch p.provider {
	case dpkgProvider:
		batch, err = p.collectDatabase(ctx, database, enrichment, start)
	case apkProvider:
		batch, err = p.collectAPK(ctx, database, enrichment, start)
	default:
		return nil, extension.Status(v1.Code_UNSUPPORTED, "selected installed package adapter is unsupported")
	}
	if err != nil {
		return nil, err
	}
	return qualifyPackageProviders(batch)
}

type packageProviderKey struct {
	family string
	scope  string
}

func qualifyPackageProviders(batch *v1.Batch) (*v1.Batch, error) {
	identities := make(map[packageProviderKey]string)
	for _, record := range batch.GetRecords() {
		entry := record.GetInstalledPackage()
		if entry == nil {
			return nil, extension.Status(v1.Code_INTERNAL, "installed package snapshot has an invalid domain")
		}
		key := packageProviderKey{family: entry.GetProvider(), scope: entry.GetScope()}
		id, exists := identities[key]
		if !exists {
			providerScope := key.scope
			if key.family == "homebrew" {
				providerScope = HomebrewProviderScope(strings.TrimPrefix(key.scope, "prefix:"))
			}
			id = PackageProviderInstanceID(key.family, providerScope)
			identities[key] = id
		}
		entry.ProviderInstanceId = id
	}
	if proto.Size(batch) >= maxSnapshotBytes {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"qualified package snapshot exceeds its encoded output bound",
		)
	}
	return batch, nil
}
