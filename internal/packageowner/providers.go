package packageowner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type nativeProvider struct {
	config      homebrewexec.Config
	identity    homebrewexec.Identity
	engine      *homebrewexec.Engine
	unavailable error
	refreshing  bool // guarded by service.mu; explicit refresh never queues behind itself.
}

func (s *service) enrollProviders(ctx context.Context, configs []homebrewexec.Config) error {
	configs = cloneOwnerConfigs(configs)
	for index := range configs {
		if err := validateProviderConfig(&configs[index]); err != nil {
			return err
		}
	}
	for index := range configs {
		config := &configs[index]
		providerID := packages.PackageProviderInstanceID("homebrew", packages.HomebrewProviderScope(config.Prefix))
		if _, exists := s.providers[providerID]; exists {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "duplicate canonical Homebrew provider enrollment")
		}
		provider := &nativeProvider{
			config: *config,
			identity: homebrewexec.Identity{
				ProviderID: providerID, Prefix: config.Prefix,
				Git: homebrewexec.GitIdentity{TrustPolicy: config.GitTrustPolicy},
			},
		}
		s.enrollNativeProvider(ctx, provider)
		s.providers[providerID] = provider
		s.providerOrder = append(s.providerOrder, providerID)
	}
	slices.Sort(s.providerOrder)
	return nil
}

func validateProviderConfig(config *homebrewexec.Config) error {
	policy, err := homebrewexec.NormalizeGitTrustPolicy(config.GitTrustPolicy)
	if err != nil {
		return err
	}
	config.GitTrustPolicy = policy
	if !filepath.IsAbs(config.Prefix) || filepath.Clean(config.Prefix) != config.Prefix ||
		!ownerText(config.Prefix, ownerMaxPathBytes, false) {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"configured Homebrew prefix must be a canonical absolute path",
		)
	}
	if config.AllowFormulaUpgrades && !config.AllowQueries {
		return extension.Status(
			v1.Code_POLICY_DENIED,
			"Homebrew formula upgrades require an independent native query grant",
		)
	}
	return nil
}

func (s *service) enrollNativeProvider(ctx context.Context, provider *nativeProvider) {
	if !provider.config.AllowQueries && !provider.config.AllowFormulaUpgrades {
		provider.unavailable = extension.Status(
			v1.Code_POLICY_DENIED, "native Homebrew execution was not granted; durable receipts remain readable",
		)
		return
	}
	if s.nativeDirectoryError != nil {
		provider.unavailable = ownerError(s.nativeDirectoryError, "prepare native execution context")
		return
	}
	work, cancel := context.WithTimeout(ctx, ownerQueryTimeout)
	engine, err := homebrewexec.Open(work, &provider.config)
	cancel()
	if err != nil {
		provider.unavailable = ownerError(err, "enroll native Homebrew profile")
		return
	}
	identity := engine.Identity()
	if identity.ProviderID != provider.identity.ProviderID || !identity.CredentialsKnown ||
		identity.Prefix != provider.config.Prefix {
		provider.unavailable = extension.Status(
			v1.Code_STALE_IDENTITY,
			"native Homebrew enrollment did not establish exact provider and credential identity",
		)
		return
	}
	if !identity.ControlsReviewed {
		provider.unavailable = extension.Status(
			v1.Code_UNSUPPORTED,
			"Homebrew entry controls lack a supported reviewed profile; code digest approval permits inspection only",
		)
		return
	}
	// Seal workers to this exact enrollment, never later current code.
	provider.config.ExpectedCodeDigest = identity.CodeDigest
	provider.identity, provider.engine = identity, engine
}

func (s *service) setPolicyRevision() error {
	type policyEntry struct {
		Provider    string                 `json:"Provider"`
		Config      *homebrewexec.Config   `json:"Config"`
		Identity    *homebrewexec.Identity `json:"Identity"`
		Unavailable string                 `json:"Unavailable"`
	}
	entries := make([]policyEntry, 0, len(s.providerOrder))
	for _, id := range s.providerOrder {
		provider := s.providers[id]
		entry := policyEntry{Provider: id, Config: &provider.config, Identity: &provider.identity}
		if provider.unavailable != nil {
			entry.Unavailable = provider.unavailable.Error()
		}
		entries = append(entries, entry)
	}
	encoded, err := json.Marshal(entries)
	if err != nil {
		return ownerError(err, "encode package owner policy")
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte("systems-packageowner-policy-v1\x00"))
	_, _ = digest.Write(encoded)
	s.policyRevision = hex.EncodeToString(digest.Sum(nil))
	return nil
}

func (s *service) discover() *v1.PackageManagementDiscoverResult {
	owner := s.identity()
	result := &v1.PackageManagementDiscoverResult{
		Owner: owner,
		PublicCataloguePolicy: ownerPolicy(
			v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED,
			"Public catalogues are provided separately by an explicitly authorized Broker facade",
		),
		Limits: &v1.PackageManagementLimits{
			MaxAdmittedAttempts: ownerMaxAdmitted,
			MaxNativeWorkers:    ownerMaxNativeWorkers,
			MaxRetainedJobs:     ownerMaxRetainedJobs,
			MaxPendingProposals: ownerMaxProposals,
			MaxProposalBytes:    ownerMaxProposalBytes,
			MaxPageEntries:      ownerMaxPageEntries,
			MaxPageBytes:        ownerMaxPageBytes,
		},
	}
	for _, id := range s.providerOrder {
		provider := s.providers[id]
		managed := &v1.PackageManagedProvider{
			ProviderInstanceId: id,
			Family:             "homebrew",
			DisplayScope:       provider.identity.Prefix,
			NativeKinds: []v1.PackageNativeKind{
				v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA,
				v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK,
			},
			Identity: ownerExecutionIdentity(owner, &provider.identity, &provider.config),
			QueryPolicy: ownerPolicy(
				v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED,
				"Native Homebrew queries were not explicitly granted",
			),
			FormulaUpgradePolicy: ownerPolicy(
				v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED,
				"Native Homebrew formula upgrades were not explicitly granted",
			),
		}
		if provider.config.AllowQueries && provider.identity.ControlsReviewed {
			managed.Roles = append(managed.Roles, v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_NATIVE_QUERY)
			managed.QueryPolicy = ownerPolicy(
				v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED,
				"Explicit bounded full-prefix native queries; cached pages never execute Homebrew",
			)
		}
		if provider.config.AllowFormulaUpgrades && provider.config.AllowQueries && provider.identity.ControlsReviewed {
			managed.Roles = append(managed.Roles, v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_FORMULA_UPGRADE)
			managed.FormulaUpgradePolicy = ownerPolicy(
				v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED,
				"Exact eligible formula only, after explicit native-current-policy effect-envelope approval; no frozen changeset",
			)
		}
		if !provider.identity.ControlsReviewed {
			managed.QueryPolicy = ownerPolicy(
				v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED,
				"Native entry controls lack a supported reviewed profile; code digest is identity evidence, not query authority",
			)
			managed.FormulaUpgradePolicy = ownerPolicy(
				v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED,
				"Native entry controls lack a supported reviewed profile; code digest is identity evidence, not upgrade authority",
			)
		}
		if provider.unavailable != nil {
			managed.Roles = nil
			managed.QueryPolicy = unavailableProviderPolicy(provider.unavailable)
			managed.FormulaUpgradePolicy = unavailableProviderPolicy(provider.unavailable)
		}
		result.Providers = append(result.Providers, managed)
	}
	return result
}

func ownerPolicy(status v1.PackagePolicyStatus, reason string) *v1.PackagePolicy {
	return &v1.PackagePolicy{Status: status, Reason: reason}
}

func ownerQueryLimits() *v1.PackageNativeQueryLimits {
	return &v1.PackageNativeQueryLimits{
		MaxOutputBytes: ownerMaxNativeOutputBytes,
		MaxEntries:     ownerMaxNativeEntries, MaxInstalledVersions: ownerMaxNativeInstalledVersions,
		MaxPageEntries: ownerMaxPageEntries, MaxPageBytes: ownerMaxPageBytes,
		DeadlineMs: uint32(ownerQueryTimeout / time.Millisecond),
	}
}

func unavailableProviderPolicy(err error) *v1.PackagePolicy {
	status := v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNAVAILABLE
	if failure, ok := errors.AsType[*extension.Error](err); ok {
		switch failure.Code {
		case v1.Code_POLICY_DENIED:
			status = v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED
		case v1.Code_UNSUPPORTED:
			status = v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED
		case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_PERMISSION_DENIED, v1.Code_NOT_FOUND,
			v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY, v1.Code_RESOURCE_EXHAUSTED,
			v1.Code_DEADLINE_EXCEEDED, v1.Code_CANCELLED, v1.Code_INTERNAL, v1.Code_TRANSPORT,
			v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED, v1.Code_INCOMPATIBLE_VERSION:
			// These failures affect native availability, not the independent policy grant.
		}
	}
	reason := "New native work is disabled; durable operation lookup remains available"
	if ownerText(err.Error(), ownerPolicyErrorBytes, false) {
		reason += ": " + err.Error()
	}
	return ownerPolicy(status, reason)
}
