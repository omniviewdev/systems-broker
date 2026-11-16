package packagecontrol

import (
	"context"
	"errors"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Capability describes broker facilities independently from enrolled providers.
// No installed provider, display name, or catalogue row grants execution authority.
func (s *Service) Capability(ctx context.Context) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id:          "packages.management",
			Version:     "1",
			Domain:      "packages",
			Mode:        "unary",
			Description: "Explicit public Homebrew catalogues and authenticated durable-owner package operations",
			Operations:  []v1.Operation{v1.Operation_OPERATION_PACKAGE_MANAGEMENT},
			Facilities: []string{
				"Fixed official HTTPS formula/cask JSON catalogues with immutable cache-only pages",
				"Explicit same-native-UID Unix owner endpoint; initial native apply supports reviewed Darwin Homebrew formulas only",
			},
			Privileges: []string{
				"Independent launch grants for public catalogues, native queries, and weaker-envelope formula upgrades",
			},
			Dependencies: []string{
				"Explicitly started durable package owner for native operations; catalogue browsing does not require an owner",
			},
			Cost:        "Four bounded broker observations; two catalogue source slots; pages at most 128 entries and 512 KiB; durable owner admission is separate",
			Sensitivity: "Public definition metadata, enrolled native package evidence, explicit approval, and reconnectable durable job receipts",
			Fallback:    "No owner auto-start, inventory-derived authority, install, cask apply, native write cancellation, automatic retry, or rollback",
		},
		Source: "broker.packages.management", Status: v1.CapabilityStatus_AVAILABLE,
	}
	if ctx == nil {
		capability.Status = v1.CapabilityStatus_FAILED
		capability.Reason = "Package management capability requires a context"
		return capability
	}
	if !s.policy.AllowCatalogue && s.policy.OwnerSocket == "" {
		capability.Status = v1.CapabilityStatus_CAP_POLICY_DENIED
		capability.Reason = "No public catalogue grant or package owner endpoint was configured"
		capability.Remediation = "Explicitly grant public catalogues or configure an operator-started private owner endpoint"
		return capability
	}
	if s.policy.OwnerSocket == "" {
		capability.Reason = "Public catalogue access is granted; no owner endpoint or native authority is configured"
		return capability
	}
	bounded, cancel := context.WithTimeout(ctx, ownerHandshakeTimeout)
	defer cancel()
	result, err := s.Handle(bounded, ownerDiscoveryRequest(), maxResultBytes)
	if err != nil {
		capability.Status = v1.CapabilityStatus_DEGRADED
		capability.Reason = "Configured package owner discovery is unavailable; no native availability is inferred"
		if status, ok := errors.AsType[*extension.Error](err); ok && status.Code == v1.Code_RESOURCE_EXHAUSTED {
			capability.Status = v1.CapabilityStatus_RESOURCE_LIMIT
		}
		return capability
	}
	if result.GetDiscover().GetOwner() == nil {
		capability.Status = v1.CapabilityStatus_DEGRADED
		capability.Reason = "Configured package owner is unavailable; independently granted public catalogues remain separate"
		capability.Remediation = "Start the explicitly configured owner yourself; the broker never starts or installs it"
		return capability
	}
	capability.Reason = "Authenticated owner capability and read-only receipts are available; native grants are intersected per exact provider"
	if !s.policy.AllowQueries {
		capability.Reason = "Authenticated owner capability and read-only receipts are available; native queries and upgrades are denied by broker policy"
	}
	return capability
}
