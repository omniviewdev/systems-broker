package runtime_test

import (
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	packagepolicy "github.com/omniviewdev/systems-broker/pkg/packagecontrol"
)

func TestPackageManagementFramedDefaultDenyPreservesOtherRPCs(t *testing.T) {
	t.Parallel()
	connection := managementSession(t, nil, protocol.Options{})
	discovery, err := connection.DiscoverPackageManagement(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if discovery.GetOwner() != nil || len(discovery.GetProviders()) != 0 || len(discovery.GetCatalogues()) != 0 ||
		discovery.GetPublicCataloguePolicy().GetStatus() != v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED {
		t.Fatalf("default-deny discovery invented package authority: %v", discovery)
	}
	_, err = connection.SearchPackageCatalogue(t.Context(), &v1.PackageCatalogueSearchRequest{
		Source: v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA,
	})
	requireManagementCode(t, err, v1.Code_POLICY_DENIED)
	_, err = connection.RefreshPackageUpdates(t.Context(), "exact-provider")
	requireManagementCode(t, err, v1.Code_POLICY_DENIED)
	if managementCapability(t, connection, "packages.management").GetStatus() != v1.CapabilityStatus_CAP_POLICY_DENIED {
		t.Fatal("default-deny package capability claimed availability")
	}
	requireManagementDiagnostics(t, connection)
}

func TestPackageManagementFramedCatalogueGrantHasNoNativeOwner(t *testing.T) {
	t.Parallel()
	connection := managementSession(t, &brokerruntime.Options{
		PackageManagement: packagepolicy.Policy{AllowCatalogue: true},
	}, protocol.Options{})
	discovery, err := connection.DiscoverPackageManagement(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(discovery.GetCatalogues()) != 2 || discovery.GetOwner() != nil || len(discovery.GetProviders()) != 0 ||
		discovery.GetPublicCataloguePolicy().GetStatus() != v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED {
		t.Fatalf("public catalogues required or invented an owner: %v", discovery)
	}
	_, err = connection.SearchPackageCatalogue(t.Context(), &v1.PackageCatalogueSearchRequest{
		Source: v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_CASK,
	})
	requireManagementCode(t, err, v1.Code_NOT_FOUND)
	for _, snapshot := range discovery.GetCatalogues() {
		if snapshot.GetComplete() || snapshot.GetLastAttemptUnixNano() != 0 {
			t.Fatalf("cache-only discovery or search performed a source refresh: %v", snapshot)
		}
	}
	requireManagementDiagnostics(t, connection)
}

func TestPackageManagementFramedBudgetRejectsBeforeRefresh(t *testing.T) {
	t.Parallel()
	connection := managementSession(t, &brokerruntime.Options{
		PackageManagement: packagepolicy.Policy{AllowCatalogue: true},
	}, protocol.Options{InitialWindow: 4096})
	_, err := connection.RefreshPackageCatalogue(
		t.Context(),
		v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA,
	)
	requireManagementCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	requireManagementDiagnostics(t, connection)
}
