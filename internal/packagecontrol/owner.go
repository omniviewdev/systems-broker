package packagecontrol

import (
	"context"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/packageowner"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func ownerDiscoveryRequest() *v1.PackageManagementRequest {
	return &v1.PackageManagementRequest{
		ContractVersion: contractVersion,
		Action:          &v1.PackageManagementRequest_Discover{Discover: &v1.PackageManagementDiscoverRequest{}},
	}
}

func (s *Service) dialOwner(ctx context.Context, budget int) (*client.Client, error) {
	if budget < minimumResultBudget || budget > maxResultBytes {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "package owner response capacity is insufficient")
	}
	dialCtx, cancel := context.WithTimeout(ctx, ownerHandshakeTimeout)
	connection, err := packageowner.Dial(dialCtx, s.policy.OwnerSocket)
	cancel()
	if err != nil {
		return nil, proxyError(err)
	}
	// The SDK client lives for this bounded request, not the shorter handshake.
	// A socket deadline bounds the constructor without cancelling that lifetime.
	if err = connection.SetDeadline(time.Now().Add(ownerHandshakeTimeout)); err != nil {
		_ = connection.Close()
		return nil, proxyError(err)
	}
	owner, err := client.Dial(ctx, connection, client.Options{MaxStreams: 1, InitialWindow: uint64(budget)})
	if err != nil {
		return nil, proxyError(err)
	}
	if err = connection.SetDeadline(time.Time{}); err != nil {
		_ = owner.Close()
		return nil, proxyError(err)
	}
	return owner, nil
}

func (s *Service) readOwnerDiscovery(
	ctx context.Context,
	owner *client.Client,
) (*v1.PackageManagementDiscoverResult, error) {
	result, err := owner.PackageManagement(ctx, ownerDiscoveryRequest())
	if err != nil {
		return nil, proxyError(err)
	}
	discovery := result.GetDiscover()
	identity := discovery.GetOwner()
	if identity.GetOwnerId() == "" || identity.GetStoreEpoch() == "" ||
		identity.GetAuthentication() != v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID {
		return nil, extension.Status(
			v1.Code_INCOMPATIBLE_VERSION,
			"package owner omitted authenticated durable identity",
		)
	}
	if err = s.pinOwner(identity); err != nil {
		return nil, err
	}
	return intersectDiscovery(discovery, s.policy.AllowQueries, s.policy.AllowUpgrades), nil
}

func (s *Service) pinOwner(identity *v1.PackageOwnerIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != nil && !sameOwner(s.owner, identity) {
		return extension.Status(
			v1.Code_STALE_IDENTITY,
			"package owner store changed; reconnect before further operations",
		)
	}
	if s.owner == nil {
		s.owner = proto.CloneOf(identity)
	}
	return nil
}

func (s *Service) discover(ctx context.Context, budget int) (*v1.PackageManagementResult, error) {
	catalogues, err := s.catalogueSnapshots(ctx, budget)
	if err != nil {
		return nil, err
	}
	discovery := &v1.PackageManagementDiscoverResult{
		Catalogues: catalogues,
		PublicCataloguePolicy: &v1.PackagePolicy{
			Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED,
			Reason: "Public catalogue access was not granted at broker launch",
		},
		Limits: &v1.PackageManagementLimits{MaxPageEntries: maxPageEntries, MaxPageBytes: maxResultBytes},
	}
	if s.policy.AllowCatalogue {
		discovery.PublicCataloguePolicy.Status = v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED
		discovery.PublicCataloguePolicy.Reason = "Explicit broker grant permits only fixed official public HTTPS catalogues; no host authority follows"
	}
	if err = s.augmentOwnerDiscovery(ctx, budget, discovery); err != nil {
		return nil, err
	}
	return &v1.PackageManagementResult{
		ContractVersion: contractVersion,
		Result:          &v1.PackageManagementResult_Discover{Discover: discovery},
	}, nil
}

func (s *Service) augmentOwnerDiscovery(
	ctx context.Context,
	budget int,
	discovery *v1.PackageManagementDiscoverResult,
) error {
	if s.policy.OwnerSocket == "" {
		return nil
	}
	owner, err := s.dialOwner(ctx, budget)
	if err != nil {
		return ownerDiscoveryFailure(ctx, err)
	}
	defer owner.Close()
	native, err := s.readOwnerDiscovery(ctx, owner)
	if err != nil {
		return ownerDiscoveryFailure(ctx, err)
	}
	discovery.Owner = native.GetOwner()
	discovery.Providers = native.GetProviders()
	discovery.Limits = native.GetLimits()
	return nil
}

func ownerDiscoveryFailure(ctx context.Context, failure error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if status, ok := errors.AsType[*extension.Error](failure); ok && status.Code == v1.Code_STALE_IDENTITY {
		return failure
	}
	// Absence is explicit: no invented provider, owner identity, worker capacity,
	// or execution role stands in for an unavailable listener.
	return nil
}

func (s *Service) handleOwner(
	ctx context.Context,
	request *v1.PackageManagementRequest,
	budget int,
) (*v1.PackageManagementResult, error) {
	owner, err := s.dialOwner(ctx, budget)
	if err != nil {
		return nil, err
	}
	defer owner.Close()
	discovery, err := s.readOwnerDiscovery(ctx, owner)
	if err != nil {
		return nil, err
	}
	if err = authorizeOwner(request, discovery); err != nil {
		return nil, err
	}
	result, err := owner.PackageManagement(ctx, request)
	if err != nil {
		return nil, proxyError(err)
	}
	if !resultMatchesOwner(result, discovery.GetOwner()) {
		if request.GetSubmitUpgrade() != nil {
			return nil, extension.Status(
				v1.Code_TRANSPORT,
				"package submission acknowledgement has another owner binding; use read-only attempt lookup",
			)
		}
		return nil, extension.Status(
			v1.Code_STALE_IDENTITY,
			"package result does not belong to the authenticated owner store",
		)
	}
	return result, nil
}

func intersectDiscovery(
	discovery *v1.PackageManagementDiscoverResult,
	queries, upgrades bool,
) *v1.PackageManagementDiscoverResult {
	owned := proto.CloneOf(discovery)
	// Catalogues and their grant belong only to this broker, never its owner.
	owned.Catalogues = nil
	owned.PublicCataloguePolicy = nil
	for _, provider := range owned.GetProviders() {
		provider.QueryPolicy = intersectPolicy(
			provider.GetQueryPolicy(),
			queries,
			"Native queries are denied by broker launch policy",
		)
		provider.FormulaUpgradePolicy = intersectPolicy(
			provider.GetFormulaUpgradePolicy(),
			queries && upgrades,
			"Formula upgrades are denied by broker launch policy",
		)
	}
	return owned
}

func intersectPolicy(policy *v1.PackagePolicy, allowed bool, denial string) *v1.PackagePolicy {
	if !allowed {
		return &v1.PackagePolicy{Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED, Reason: denial}
	}
	if policy == nil {
		return &v1.PackagePolicy{
			Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNAVAILABLE,
			Reason: "Authenticated owner did not establish this policy",
		}
	}
	return policy
}

func authorizeOwner(request *v1.PackageManagementRequest, discovery *v1.PackageManagementDiscoverResult) error {
	switch {
	case request.GetGetJob() != nil:
		return authorizeOwnerJobLookup(request.GetGetJob(), discovery.GetOwner())
	case request.GetListJobs() != nil:
		return authorizeOwnerJobsList(request.GetListJobs(), discovery.GetOwner())
	case request.GetSubmitUpgrade() != nil:
		return authorizeOwnerSubmission(discovery)
	default:
		return authorizeOwnerQuery(request, discovery)
	}
}

func authorizeOwnerJobLookup(request *v1.PackageJobGetRequest, owner *v1.PackageOwnerIdentity) error {
	if ref := request.GetRef(); ref != nil && !refMatchesOwner(ref, owner) {
		return extension.Status(v1.Code_STALE_IDENTITY, "package job belongs to another owner store")
	}
	return nil
}

func authorizeOwnerJobsList(request *v1.PackageJobsListRequest, owner *v1.PackageOwnerIdentity) error {
	if request.GetOwnerId() != owner.GetOwnerId() || request.GetStoreEpoch() != owner.GetStoreEpoch() {
		return extension.Status(v1.Code_STALE_IDENTITY, "package job list belongs to another owner store")
	}
	return nil
}

func authorizeOwnerSubmission(discovery *v1.PackageManagementDiscoverResult) error {
	for _, provider := range discovery.GetProviders() {
		if policyAllowed(provider.GetQueryPolicy()) && policyAllowed(provider.GetFormulaUpgradePolicy()) {
			// The owner authenticates token/provider/actor/intent binding and
			// rechecks that exact provider; the broker grants no argv or path.
			return nil
		}
	}
	return extension.Status(
		v1.Code_POLICY_DENIED,
		"no provider has intersected native query and formula upgrade grants",
	)
}

func authorizeOwnerQuery(request *v1.PackageManagementRequest, discovery *v1.PackageManagementDiscoverResult) error {
	providerID := request.GetRefreshUpdates().GetProviderInstanceId()
	if page := request.GetPageUpdates(); page != nil {
		providerID = page.GetProviderInstanceId()
	}
	if proposal := request.GetProposeUpgrade(); proposal != nil {
		providerID = proposal.GetSelection().GetProviderInstanceId()
	}
	for _, provider := range discovery.GetProviders() {
		if provider.GetProviderInstanceId() != providerID {
			continue
		}
		if !policyAllowed(provider.GetQueryPolicy()) {
			return policyFailure(provider.GetQueryPolicy(), "native query")
		}
		if request.GetProposeUpgrade() != nil && !policyAllowed(provider.GetFormulaUpgradePolicy()) {
			return policyFailure(provider.GetFormulaUpgradePolicy(), "formula upgrade")
		}
		return nil
	}
	return extension.Status(v1.Code_NOT_FOUND, "exact package provider is not enrolled by the authenticated owner")
}

func policyAllowed(policy *v1.PackagePolicy) bool {
	return policy.GetStatus() == v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED
}

func policyFailure(policy *v1.PackagePolicy, facility string) error {
	code := v1.Code_POLICY_DENIED
	if policy.GetStatus() == v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED {
		code = v1.Code_UNSUPPORTED
	}
	return extension.Status(code, "authenticated owner does not permit %s under current broker policy", facility)
}

func sameOwner(left, right *v1.PackageOwnerIdentity) bool {
	return left != nil && right != nil && left.GetOwnerId() == right.GetOwnerId() &&
		left.GetStoreEpoch() == right.GetStoreEpoch()
}

func refMatchesOwner(ref *v1.PackageJobRef, owner *v1.PackageOwnerIdentity) bool {
	return ref != nil && ref.GetOwnerId() == owner.GetOwnerId() && ref.GetStoreEpoch() == owner.GetStoreEpoch()
}

func resultMatchesOwner(result *v1.PackageManagementResult, owner *v1.PackageOwnerIdentity) bool {
	switch {
	case result.GetRefreshUpdates() != nil:
		return sameOwner(result.GetRefreshUpdates().GetIdentity().GetOwner(), owner)
	case result.GetPageUpdates() != nil:
		return sameOwner(result.GetPageUpdates().GetSnapshot().GetIdentity().GetOwner(), owner)
	case result.GetProposeUpgrade() != nil:
		return sameOwner(result.GetProposeUpgrade().GetIdentity().GetOwner(), owner)
	case result.GetSubmitUpgrade() != nil:
		return receiptMatchesOwner(result.GetSubmitUpgrade(), owner)
	case result.GetGetJob() != nil:
		return receiptMatchesOwner(result.GetGetJob(), owner)
	case result.GetListJobs() != nil:
		if !sameOwner(result.GetListJobs().GetOwner(), owner) {
			return false
		}
		for _, receipt := range result.GetListJobs().GetJobs() {
			if !receiptMatchesOwner(receipt, owner) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func receiptMatchesOwner(receipt *v1.PackageJobReceipt, owner *v1.PackageOwnerIdentity) bool {
	return refMatchesOwner(receipt.GetRef(), owner) && sameOwner(receipt.GetIdentity().GetOwner(), owner)
}
