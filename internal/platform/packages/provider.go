package packages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"runtime"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	providerProbeID             = "packages.providers"
	providerDiscoveryBytes      = 4096
	maxProviderInstances        = 16
	providerSnapshotBytes       = 256 << 10
	providerDiscoverySource     = "native:package-provider-discovery"
	providerFamilyDPKG          = "dpkg"
	providerFamilyAPK           = "apk"
	providerFamilyHomebrew      = "homebrew"
	providerFamilyUnknown       = "unknown"
	providerCollectionTimeoutMS = uint32(collectionTimeout / time.Millisecond)
)

// ProviderProbe observes bounded native access and installed-field contracts.
// It shares inventory admission but never collects installed package entries.
type ProviderProbe struct {
	inventory *Probe
}

var _ extension.Probe = (*ProviderProbe)(nil)

// NewProviderProbe returns cheap discovery for the same operator-selected inventory.
// A nil inventory selects the normal native defaults, not an executable adapter.
func NewProviderProbe(inventory *Probe) *ProviderProbe {
	if inventory == nil {
		inventory = New(Options{})
	}
	return &ProviderProbe{inventory: inventory}
}

func (p *ProviderProbe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:             providerProbeID,
		Version:        "1",
		Domain:         probeID,
		Description:    "Native installed-package provider scopes, bounded readability evidence, and implemented field contracts",
		Platforms:      []string{linuxPlatform, darwinPlatform},
		Operations:     []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:           "snapshot",
		DefaultEnabled: true,
		Facilities:     []string{"Selected native installed database or discovered Homebrew prefix directories"},
		Privileges:     []string{"Native read access only; no elevation or management authority"},
		Cost:           "At most 4096 bytes per selected database, 16 prefix instances, 256 KiB output, and five seconds; no installed-entry scan",
		Sensitivity:    "Opaque provider scopes and native access evidence; no native paths, configuration, package entries, or executable locations",
		Dependencies: []string{
			"Operator-selected package inventory configuration and a supported native regular-file backend",
		},
		Fallback: "No provider execution, engine-version guessing, alternate-provider permission fallback, network access, or transactions",
	}
}

func (p *ProviderProbe) Capability(ctx context.Context) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: p.Descriptor(),
		Source:      providerDiscoverySource,
		Status:      v1.CapabilityStatus_AVAILABLE,
		Requirements: []string{
			"Bounded native access to the selected installed metadata; implementation support does not grant access",
		},
		Remediation: "Expose readable existing native metadata through operator configuration; no elevation or provider execution is attempted",
	}
	batch, err := p.Collect(ctx, nil)
	if err != nil {
		capability.Status = v1.CapabilityStatus_FAILED
		if native, ok := errors.AsType[*extension.Error](err); ok {
			capability.Status = errorCapability(native.Code)
		}
		capability.Reason = "Native package provider discovery did not complete"
		return capability
	}
	capability.Status = providerBatchCapability(batch)
	if capability.GetStatus() != v1.CapabilityStatus_AVAILABLE {
		capability.Reason = "Selected native scopes include unavailable metadata; inspect per-provider read evidence"
		return capability
	}
	capability.Reason = "Native access was checked without enumerating installed packages; current engine version remains unknown"
	return capability
}

func (p *ProviderProbe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	if err := validateProviderRequest(request); err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	if err := bounded.Err(); err != nil {
		return nil, providerDiscoveryError(err)
	}
	select {
	case p.inventory.gate <- struct{}{}:
	case <-bounded.Done():
		return nil, providerDiscoveryError(bounded.Err())
	}
	defer func() { <-p.inventory.gate }()
	start := time.Now()
	if p.inventory.homebrewDefault() {
		return p.collectHomebrewProviders(bounded, start)
	}
	if !p.inventory.explicit && runtime.GOOS != linuxPlatform && runtime.GOOS != darwinPlatform {
		provider := newPackageProvider(p.inventory.provider, p.inventory.scope)
		applyProviderRead(provider, providerStatusRead(v1.Code_UNSUPPORTED))
		return boundedProviderBatch([]*v1.Record{packageProviderRecord(provider)}, start)
	}
	selected, resolveErr := p.inventory.resolveDatabase(bounded)
	if selected == nil {
		selected = p.inventory
	}
	provider := newPackageProvider(selected.provider, selected.scope)
	if resolveErr != nil {
		if err := bounded.Err(); err != nil {
			return nil, providerDiscoveryError(err)
		}
		applyProviderRead(provider, providerReadError(resolveErr))
		if native, ok := errors.AsType[*extension.Error](resolveErr); ok && native.Code == v1.Code_UNSUPPORTED {
			provider.Support = v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_UNSUPPORTED
		}
	} else {
		read, err := inspectProviderDatabase(bounded, selected)
		if err != nil {
			return nil, providerDiscoveryError(err)
		}
		applyProviderRead(provider, read)
	}
	if err := bounded.Err(); err != nil {
		return nil, providerDiscoveryError(err)
	}
	return boundedProviderBatch([]*v1.Record{packageProviderRecord(provider)}, start)
}

// PackageProviderInstanceID joins installations to one opaque provider scope.
// Pass the provider's opaque scope, not a legacy Homebrew display scope.
func PackageProviderInstanceID(family, scope string) string {
	digest := sha256.Sum256([]byte(scope))
	return "provider/" + family + "/" + hex.EncodeToString(digest[:])
}

// HomebrewProviderScope hides a canonical prefix in provider discovery evidence.
// Existing installation display scopes and record IDs remain prefix-qualified;
// use this opaque scope only for provider records and provider_instance_id joins.
func HomebrewProviderScope(prefix string) string {
	digest := sha256.Sum256([]byte(prefix))
	return "prefix:" + hex.EncodeToString(digest[:])
}

func validateProviderRequest(request *v1.Request) error {
	if request == nil {
		return nil
	}
	if request.GetProbe() != "" && request.GetProbe() != providerProbeID ||
		!inventoryOperation(request.GetOperation()) {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package provider discovery supports only packages.providers LIST, GET, and polling WATCH",
		)
	}
	if request.GetAction() != nil || request.GetFilesystem() != nil || request.GetServiceControl() != nil ||
		len(request.GetFields()) != 0 {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package provider discovery does not accept action, domain, or enrichment selectors",
		)
	}
	filter := request.GetFilter()
	if filter != nil && (filter.GetPid() != 0 || filter.GetPort() != 0 || filter.GetProtocol() != "" ||
		filter.GetAddress() != "" || filter.GetState() != "" || filter.GetNamespace() != "" ||
		len(filter.ProtoReflect().GetUnknown()) != 0) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "package provider discovery does not support filters")
	}
	return nil
}

func providerCapabilityStatus(provider *v1.PackageProvider) v1.CapabilityStatus {
	if provider.GetSupport() == v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_UNSUPPORTED {
		return v1.CapabilityStatus_UNSUPPORTED_OS
	}
	switch provider.GetReadStatus() {
	case v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_READABLE:
		return v1.CapabilityStatus_AVAILABLE
	case v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_DENIED:
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED
	case v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_RESOURCE_LIMIT:
		return v1.CapabilityStatus_RESOURCE_LIMIT
	case v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED,
		v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MISSING,
		v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSUPPORTED,
		v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED:
		return v1.CapabilityStatus_FAILED
	}
	return v1.CapabilityStatus_FAILED
}

func providerDiscoveryError(err error) error {
	if native, ok := errors.AsType[*extension.Error](err); ok {
		return extension.Status(
			native.Code,
			"package provider discovery did not complete within its native backend contract",
		)
	}
	switch {
	case errors.Is(err, context.Canceled):
		return extension.Status(v1.Code_CANCELLED, "package provider discovery canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "package provider discovery exceeded its deadline")
	case errors.Is(err, os.ErrPermission):
		return extension.Status(
			v1.Code_PERMISSION_DENIED,
			"package provider discovery access denied; no alternate provider or elevation is attempted",
		)
	default:
		return extension.Status(v1.Code_DATA_GAP, "package provider discovery did not establish native access")
	}
}

func packageProviderRecord(provider *v1.PackageProvider) *v1.Record {
	return &v1.Record{
		Id:    provider.GetProviderInstanceId(),
		Value: &v1.Record_PackageProvider{PackageProvider: provider},
	}
}

func providerBatch(records []*v1.Record, start time.Time) *v1.Batch {
	observed := time.Now()
	return &v1.Batch{
		Records: records,
		Metadata: &v1.Metadata{
			Namespace: "package-providers", Source: providerDiscoverySource,
			ObservedUnixNano: observed.UnixNano(), EnumerationComplete: new(true),
			Limitations: []string{
				"Discovery checks selected native metadata access without enumerating installed entries or requesting enrichment",
				"Readable means a bounded native discovery read succeeded; full inventory validity, payload integrity, later access, and broker policy grants are not established",
				"Only selected database scopes and discovered Homebrew prefixes are represented; no unselected provider, container, account, or repository coverage is implied",
				"No current engine version, engine ABI, mutation permission, repository advice, or executable authority is inferred",
			},
		},
		Kind: v1.EventKind_SNAPSHOT, SyncState: v1.SyncState_SYNCHRONIZED,
		CollectionStartUnixNano: start.UnixNano(), CollectionEndUnixNano: observed.UnixNano(),
		SourceType: nativeSnapshotSource,
	}
}

func boundedProviderBatch(records []*v1.Record, start time.Time) (*v1.Batch, error) {
	batch := providerBatch(records, start)
	for _, record := range records {
		if record.GetPackageProvider().
			GetReadStatus() ==
			v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED {
			markPartial(batch, "One selected provider's native access remains unknown", false)
		}
	}
	if len(records) > maxProviderInstances || proto.Size(batch) > providerSnapshotBytes {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"package provider discovery exceeds its bounded output",
		)
	}
	return batch, nil
}

func providerBatchCapability(batch *v1.Batch) v1.CapabilityStatus {
	readable := false
	problem := v1.CapabilityStatus_AVAILABLE
	for _, record := range batch.GetRecords() {
		provider := record.GetPackageProvider()
		status := providerCapabilityStatus(provider)
		if status == v1.CapabilityStatus_AVAILABLE {
			readable = true
			continue
		}
		if provider.GetReadStatus() == v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MISSING &&
			provider.GetSupport() == v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED {
			continue
		}
		if problem == v1.CapabilityStatus_AVAILABLE {
			problem = status
		}
	}
	if !readable {
		if problem != v1.CapabilityStatus_AVAILABLE {
			return problem
		}
		return v1.CapabilityStatus_FAILED
	}
	if problem != v1.CapabilityStatus_AVAILABLE || batch.GetMetadata().GetPartial() {
		return v1.CapabilityStatus_DEGRADED
	}
	return v1.CapabilityStatus_AVAILABLE
}
