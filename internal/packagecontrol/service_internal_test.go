package packagecontrol

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/packagecatalog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicpolicy "github.com/omniviewdev/systems-broker/pkg/packagecontrol"
)

func facadeStatus(t *testing.T, err error, code v1.Code) {
	t.Helper()
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != code {
		t.Fatalf("status=%v; want %s", err, code)
	}
}

func facadeOwner() *v1.PackageOwnerIdentity {
	return &v1.PackageOwnerIdentity{
		OwnerId: "owner", StoreEpoch: "epoch", PolicyRevision: "policy-revision",
		Authentication: v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID,
	}
}

func facadeProvider() *v1.PackageManagedProvider {
	return &v1.PackageManagedProvider{
		ProviderInstanceId: "provider", Family: "homebrew", DisplayScope: "enrolled-prefix",
		NativeKinds: []v1.PackageNativeKind{v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA},
		Roles: []v1.PackageManagementRole{
			v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_NATIVE_QUERY,
			v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_FORMULA_UPGRADE,
		},
		Identity: &v1.PackageExecutionIdentity{
			Owner: facadeOwner(), ProviderInstanceId: "provider", EngineKind: "homebrew",
			ExecutionProfileId: "reviewed-profile", CodeDigest: strings.Repeat("a", 64),
			ConfigDigest: strings.Repeat("b", 64), ContextDigest: strings.Repeat("c", 64),
		},
		QueryPolicy:          &v1.PackagePolicy{Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED},
		FormulaUpgradePolicy: &v1.PackagePolicy{Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED},
	}
}

func facadeDiscovery() *v1.PackageManagementDiscoverResult {
	return &v1.PackageManagementDiscoverResult{
		Owner: facadeOwner(), Providers: []*v1.PackageManagedProvider{facadeProvider()},
		PublicCataloguePolicy: &v1.PackagePolicy{
			Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED, Reason: "Catalogues belong to the broker",
		},
		Limits: &v1.PackageManagementLimits{
			MaxAdmittedAttempts: 4, MaxNativeWorkers: 2, MaxRetainedJobs: 128,
			MaxPendingProposals: 16, MaxProposalBytes: 64 << 10, MaxPageEntries: 128, MaxPageBytes: 512 << 10,
		},
	}
}

func facadeRefreshRequest() *v1.PackageManagementRequest {
	return &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_RefreshUpdates{
			RefreshUpdates: &v1.PackageUpdatesRefreshRequest{ProviderInstanceId: "provider"},
		},
	}
}

func facadeSubmitRequest() *v1.PackageManagementRequest {
	return &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_SubmitUpgrade{SubmitUpgrade: &v1.PackageUpgradeSubmitRequest{
			ProposalId: "proposal", IntentDigest: strings.Repeat("d", 64),
			AttemptToken: "owner-authenticated-attempt", ApprovalPhrase: "UPGRADE exact/formula",
		}},
	}
}

func TestFacadeDefaultDenyAndNoImplicitCatalogueRefresh(t *testing.T) {
	t.Parallel()
	service, err := New(t.Context(), publicpolicy.Policy{}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	result, err := service.Handle(t.Context(), ownerDiscoveryRequest(), maxResultBytes)
	if err != nil {
		t.Fatal(err)
	}
	if result.GetDiscover().GetOwner() != nil || len(result.GetDiscover().GetProviders()) != 0 ||
		len(result.GetDiscover().GetCatalogues()) != 0 ||
		result.GetDiscover().
			GetPublicCataloguePolicy().
			GetStatus() !=
			v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED {
		t.Fatalf("default deny invented native or network authority: %v", result)
	}
	if service.Capability(t.Context()).GetStatus() != v1.CapabilityStatus_CAP_POLICY_DENIED {
		t.Fatal("default package capability claimed authority")
	}
	_, err = service.Handle(t.Context(), facadeRefreshRequest(), maxResultBytes)
	facadeStatus(t, err, v1.Code_POLICY_DENIED)
}

func TestFacadeCatalogueGrantDoesNotRequireOwner(t *testing.T) {
	t.Parallel()
	service, err := New(t.Context(), publicpolicy.Policy{AllowCatalogue: true}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	result, err := service.Handle(t.Context(), ownerDiscoveryRequest(), maxResultBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.GetDiscover().GetCatalogues()) != 2 || result.GetDiscover().GetOwner() != nil ||
		len(result.GetDiscover().GetProviders()) != 0 {
		t.Fatalf("catalogue discovery fabricated native providers: %v", result)
	}
	for _, snapshot := range result.GetDiscover().GetCatalogues() {
		if snapshot.GetComplete() || snapshot.GetLastAttemptUnixNano() != 0 || snapshot.GetGeneration() != 0 {
			t.Fatalf("catalogue discovery performed a refresh: %v", snapshot)
		}
	}
	if service.Capability(t.Context()).GetStatus() != v1.CapabilityStatus_AVAILABLE {
		t.Fatal("independently granted public catalogue facility was unavailable")
	}
}

func TestFacadeRejectsBeforeNetworkAndSubmissionCapacity(t *testing.T) {
	t.Parallel()
	service, err := New(t.Context(), publicpolicy.Policy{
		OwnerSocket: "/explicit/nonexistent/owner.sock", AllowCatalogue: true, AllowQueries: true, AllowUpgrades: true,
	}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	invalid := ownerDiscoveryRequest()
	invalid.ContractVersion = 2
	_, err = service.Handle(t.Context(), invalid, maxResultBytes)
	facadeStatus(t, err, v1.Code_INVALID_ARGUMENT)
	invalid = &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_RefreshCatalogue{
			RefreshCatalogue: &v1.PackageCatalogueRefreshRequest{Source: 999},
		},
	}
	_, err = service.Handle(t.Context(), invalid, maxResultBytes)
	facadeStatus(t, err, v1.Code_INVALID_ARGUMENT)
	_, err = service.Handle(t.Context(), facadeSubmitRequest(), maxProposalBytes-1)
	facadeStatus(t, err, v1.Code_RESOURCE_EXHAUSTED)
}

func TestFacadeIntersectedPolicyIsOwnedAndNeverWidened(t *testing.T) {
	t.Parallel()
	original := facadeDiscovery()
	before := proto.CloneOf(original)
	intersected := intersectDiscovery(original, false, true)
	provider := intersected.GetProviders()[0]
	if policyAllowed(provider.GetQueryPolicy()) || policyAllowed(provider.GetFormulaUpgradePolicy()) {
		t.Fatal("upgrade flag bypassed the required broker query grant")
	}
	if len(provider.GetRoles()) != 2 || provider.GetIdentity().EngineVersion != nil {
		t.Fatal("policy intersection rewrote native support or invented an engine version")
	}
	if !proto.Equal(original, before) {
		t.Fatal("intersection mutated immutable owner discovery")
	}
	original.Providers[0].FormulaUpgradePolicy = &v1.PackagePolicy{
		Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED, Reason: "Native support is absent",
	}
	intersected = intersectDiscovery(original, true, true)
	if intersected.GetProviders()[0].GetFormulaUpgradePolicy().
		GetStatus() !=
		v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED {
		t.Fatal("broker grant widened owner-native support")
	}
	facadeStatus(t, authorizeOwner(facadeSubmitRequest(), intersected), v1.Code_POLICY_DENIED)
}

func TestFacadeQueriesUseExactProviderPolicyNotDisplayNames(t *testing.T) {
	t.Parallel()
	discovery := intersectDiscovery(facadeDiscovery(), true, false)
	if err := authorizeOwner(facadeRefreshRequest(), discovery); err != nil {
		t.Fatal(err)
	}
	request := facadeRefreshRequest()
	request.GetRefreshUpdates().ProviderInstanceId = discovery.GetProviders()[0].GetDisplayScope()
	facadeStatus(t, authorizeOwner(request, discovery), v1.Code_NOT_FOUND)
	discovery.Providers[0].QueryPolicy = &v1.PackagePolicy{
		Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED, Reason: "Owner query grant is absent",
	}
	facadeStatus(t, authorizeOwner(facadeRefreshRequest(), discovery), v1.Code_POLICY_DENIED)
}

func TestFacadeExplicitEndpointPermitsReadOnlyReceiptLookup(t *testing.T) {
	t.Parallel()
	service, err := New(t.Context(), publicpolicy.Policy{OwnerSocket: "/explicit/owner.sock"}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	request := &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_GetJob{GetJob: &v1.PackageJobGetRequest{
			Lookup: &v1.PackageJobGetRequest_Ref{
				Ref: &v1.PackageJobRef{OwnerId: "owner", StoreEpoch: "epoch", JobId: "job"},
			},
		}},
	}
	if err = service.authorize(request); err != nil {
		t.Fatalf("read-only lookup inherited query or upgrade policy: %v", err)
	}
	discovery := intersectDiscovery(facadeDiscovery(), false, false)
	if err = authorizeOwner(request, discovery); err != nil {
		t.Fatal(err)
	}
	request.GetGetJob().GetRef().StoreEpoch = "other-epoch"
	facadeStatus(t, authorizeOwner(request, discovery), v1.Code_STALE_IDENTITY)
	facadeStatus(t, service.authorize(facadeRefreshRequest()), v1.Code_POLICY_DENIED)
}

func TestFacadePinsStoreEpochButAcceptsPolicyRevisionChange(t *testing.T) {
	t.Parallel()
	service, err := New(t.Context(), publicpolicy.Policy{}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	identity := facadeOwner()
	if err = service.pinOwner(identity); err != nil {
		t.Fatal(err)
	}
	identity.PolicyRevision = "new-policy"
	if err = service.pinOwner(identity); err != nil {
		t.Fatal(err)
	}
	identity.StoreEpoch = "replacement-epoch"
	facadeStatus(t, service.pinOwner(identity), v1.Code_STALE_IDENTITY)
	if service.owner.GetStoreEpoch() != "epoch" {
		t.Fatal("caller mutation replaced the pinned owner store")
	}
}

func TestFacadeCatalogueProjectionPreservesEvidenceAndOwnership(t *testing.T) {
	t.Parallel()
	knownFalse := false
	native := packagecatalog.Page{
		Snapshot: packagecatalog.Snapshot{
			Kind: packagecatalog.KindFormula, Generation: "source-generation", GenerationNumber: 7,
			Digest: strings.Repeat("e", 64), Complete: true, Total: 1,
			DecodedBytes: 12345, ProjectionBytes: 3456, TransportOriginVerified: true,
			RetrievedAt: time.Unix(100, 0), LastAttemptAt: time.Unix(101, 0),
			Limits: packagecatalog.Limits{
				DecodedBytes: 96 << 20, Records: 65536, RetainedBytes: 16 << 20,
				PageEntries: 128, PageBytes: 512 << 10, QueryBytes: 256, QueryTerms: 8,
			},
		},
		Entries: []packagecatalog.Entry{{
			Kind: packagecatalog.KindFormula, Name: "formula", FullName: "homebrew/core/formula", Version: "1.0_1",
			Revision: 0, RevisionPresent: true, Aliases: []string{"alias"}, OldNames: []string{"old-name"},
			Tap: "homebrew/core", KegOnly: &knownFalse,
			Lifecycle: packagecatalog.Lifecycle{Disabled: &knownFalse},
		}},
	}
	projected, err := cataloguePage(&native)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := projected.GetSnapshot()
	entry := projected.GetEntries()[0]
	if snapshot.GetSnapshotId() != "source-generation" || snapshot.GetGeneration() != 7 ||
		snapshot.GetDecodedBytes() != 12345 || snapshot.GetProjectionBytes() != 3456 || snapshot.GetEntryCount() != 1 ||
		snapshot.GetVerification() != v1.PackageSourceVerification_PACKAGE_SOURCE_VERIFICATION_HTTPS_ORIGIN {
		t.Fatalf("native source evidence was changed or invented: %v", snapshot)
	}
	if entry.Revision == nil || entry.GetRevision() != 0 || entry.Disabled == nil || entry.GetDisabled() ||
		entry.Deprecated != nil || entry.AutoUpdates != nil || entry.GetMetadata().BottleAvailable != nil ||
		entry.GetMetadata().KegOnly == nil || entry.GetMetadata().GetKegOnly() ||
		entry.GetRef().GetCanonicalName() != "formula" || entry.GetFullName() != "homebrew/core/formula" {
		t.Fatalf("catalogue optional/source-scoped facts changed: %v", entry)
	}
	native.Entries[0].Aliases[0] = "mutated"
	knownFalse = true
	if entry.GetMetadata().GetAliases()[0] != "alias" || entry.GetDisabled() || entry.GetMetadata().GetKegOnly() {
		t.Fatal("wire result retained mutable native metadata")
	}
	if proto.Size(projected) > 512<<10 {
		t.Fatal("bounded native catalogue projection exceeded the wire page budget")
	}
}

func TestFacadeAdmissionIsFiniteAndCloseRevokesObservation(t *testing.T) {
	t.Parallel()
	service, err := New(t.Context(), publicpolicy.Policy{}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	for range maxOperations {
		if err = service.admit(); err != nil {
			t.Fatal(err)
		}
	}
	facadeStatus(t, service.admit(), v1.Code_RESOURCE_EXHAUSTED)
	for range maxOperations {
		service.release()
	}
	if err = service.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = service.Handle(context.Background(), ownerDiscoveryRequest(), maxResultBytes)
	facadeStatus(t, err, v1.Code_CANCELLED)
}

func TestFacadeCatalogueCountersFailClosedBeforeUnsignedProjection(t *testing.T) {
	t.Parallel()
	mutations := map[string]func(*packagecatalog.Snapshot){
		"negative count":         func(snapshot *packagecatalog.Snapshot) { snapshot.Total = -1 },
		"oversized count":        func(snapshot *packagecatalog.Snapshot) { snapshot.Total = maxCatalogueEntries + 1 },
		"negative decoded bytes": func(snapshot *packagecatalog.Snapshot) { snapshot.DecodedBytes = -1 },
		"oversized decoded bytes": func(snapshot *packagecatalog.Snapshot) {
			snapshot.DecodedBytes = maxCatalogueDecodedBytes + 1
		},
		"negative projection bytes": func(snapshot *packagecatalog.Snapshot) { snapshot.ProjectionBytes = -1 },
		"oversized projection bytes": func(snapshot *packagecatalog.Snapshot) {
			snapshot.ProjectionBytes = maxCatalogueProjectionBytes + 1
		},
		"negative record limit": func(snapshot *packagecatalog.Snapshot) { snapshot.Limits.Records = -1 },
		"oversized record limit": func(snapshot *packagecatalog.Snapshot) {
			snapshot.Limits.Records = maxCatalogueEntries + 1
		},
		"oversized page limit": func(snapshot *packagecatalog.Snapshot) {
			snapshot.Limits.PageEntries = maxPageEntries + 1
		},
		"negative page bytes": func(snapshot *packagecatalog.Snapshot) { snapshot.Limits.PageBytes = -1 },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			snapshot := &packagecatalog.Snapshot{Limits: packagecatalog.Limits{
				DecodedBytes: maxCatalogueDecodedBytes, Records: maxCatalogueEntries,
				RetainedBytes: maxCatalogueProjectionBytes, PageEntries: maxPageEntries,
				PageBytes: maxResultBytes, QueryBytes: maxCatalogueQueryBytes, QueryTerms: maxCatalogueQueryTerms,
			}}
			mutate(snapshot)
			projected, err := catalogueSnapshot(snapshot)
			facadeStatus(t, err, v1.Code_INTERNAL)
			if projected != nil {
				t.Fatal("invalid native counters were clamped, wrapped, or projected")
			}
		})
	}
}
