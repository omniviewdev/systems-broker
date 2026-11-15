package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	packageProvidersProbeID        = "packages.providers"
	packageProvidersMaxRecords     = 16
	packageProvidersMaxResultBytes = 256 << 10
	packageProvidersMaxFields      = 32
	packageProviderDiscoveryBytes  = 4096
	packageProviderInputBytes      = 64 << 20
	packageProviderTimeoutMS       = 5000
	packageProviderTokenBytes      = 128
	packageProviderScopeBytes      = 256
	packageProviderFieldBytes      = 96
	packageProviderMaxSelectors    = 2
)

// PackageProviders reads one bounded page of native package-provider evidence.
// It does not enumerate installed packages, assemble pages, probe capabilities,
// request enrichment, retry, or fall back to local or executable discovery.
func (c *Client) PackageProviders(ctx context.Context) (*v1.Batch, error) {
	batch, err := c.Call(ctx, &v1.Request{Probe: packageProvidersProbeID, Operation: v1.Operation_LIST})
	if err != nil {
		var status *Error
		if errors.As(err, &status) && status.Code == v1.Code_NOT_FOUND && status.Message == "unknown probe" {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support package provider discovery"}
		}
		return nil, err
	}
	if !validPackageProvidersBatch(batch) {
		return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid package provider discovery result"}
	}
	return batch, nil
}

func validPackageProvidersBatch(batch *v1.Batch) bool {
	if batch == nil || batch.GetFilesystem() != nil || batch.GetServiceControl() != nil ||
		batch.GetFilesystemObservation() != nil || len(batch.GetRecords()) > packageProvidersMaxRecords ||
		proto.Size(batch) > packageProvidersMaxResultBytes {
		return false
	}
	identities := make(map[string]struct{}, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		provider := record.GetPackageProvider()
		if !validPackageProvider(provider) || record.GetId() != provider.GetProviderInstanceId() ||
			int(provider.GetLimits().GetMaxProviderInstances()) < len(batch.GetRecords()) {
			return false
		}
		if _, duplicate := identities[record.GetId()]; duplicate {
			return false
		}
		identities[record.GetId()] = struct{}{}
	}
	return true
}

func validPackageProvider(provider *v1.PackageProvider) bool {
	if provider == nil || !packageProviderToken(provider.GetProviderFamily(), packageProviderTokenBytes) ||
		!packageProviderToken(provider.GetScope(), packageProviderScopeBytes) ||
		!packageProviderToken(provider.GetInventoryBackend(), packageProviderTokenBytes) ||
		!packageProviderToken(provider.GetInstalledFormat(), packageProviderTokenBytes) {
		return false
	}
	digest := sha256.Sum256([]byte(provider.GetScope()))
	identity := "provider/" + provider.GetProviderFamily() + "/" + hex.EncodeToString(digest[:])
	if provider.GetProviderInstanceId() != identity || !validPackageProviderStatuses(provider) ||
		!validPackageProviderVersion(provider) || !validPackageProviderLimits(provider.GetLimits()) ||
		len(provider.GetFieldCapabilities()) == 0 || len(provider.GetFieldCapabilities()) > packageProvidersMaxFields {
		return false
	}
	fields := make(map[string]struct{}, len(provider.GetFieldCapabilities()))
	for _, field := range provider.GetFieldCapabilities() {
		if !validPackageProviderField(field) {
			return false
		}
		if _, duplicate := fields[field.GetField()]; duplicate {
			return false
		}
		fields[field.GetField()] = struct{}{}
	}
	return true
}

func validPackageProviderStatuses(provider *v1.PackageProvider) bool {
	return provider.GetSupport() >= v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_UNSPECIFIED &&
		provider.GetSupport() <= v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_UNSUPPORTED &&
		provider.GetReadStatus() >= v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED &&
		provider.GetReadStatus() <= v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_RESOURCE_LIMIT
}

func validPackageProviderVersion(provider *v1.PackageProvider) bool {
	if provider.EngineVersion == nil {
		return provider.GetEngineVersionSource() == ""
	}
	if !packageProviderToken(provider.GetEngineVersionSource(), packageProviderTokenBytes) {
		return false
	}
	version := provider.GetEngineVersion()
	if version == "" || len(version) > packageProviderTokenBytes || !utf8.ValidString(version) {
		return false
	}
	for _, char := range version {
		if char < ' ' || char == '\u007f' {
			return false
		}
	}
	return true
}

func validPackageProviderLimits(limits *v1.PackageProviderLimits) bool {
	return limits != nil &&
		limits.GetDiscoveryReadBytes() > 0 &&
		limits.GetDiscoveryReadBytes() <= packageProviderDiscoveryBytes &&
		limits.GetMaxProviderInstances() > 0 &&
		limits.GetMaxProviderInstances() <= packageProvidersMaxRecords &&
		limits.GetInventoryInputBytes() > 0 &&
		limits.GetInventoryInputBytes() <= packageProviderInputBytes &&
		limits.GetInventoryRecords() > 0 &&
		limits.GetInventoryRecords() <= packagesMaxRecords &&
		limits.GetInventoryResultBytes() > 0 &&
		limits.GetInventoryResultBytes() < packagesMaxResultBytes &&
		limits.GetCollectionTimeoutMs() > 0 &&
		limits.GetCollectionTimeoutMs() <= packageProviderTimeoutMS
}

func validPackageProviderField(field *v1.PackageFieldCapability) bool {
	if field == nil || !packageProviderToken(field.GetField(), packageProviderFieldBytes) ||
		field.GetSupport() < v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSPECIFIED ||
		field.GetSupport() > v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED ||
		len(field.GetSelectors()) > packageProviderMaxSelectors {
		return false
	}
	if field.GetSupport() == v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED {
		return len(field.GetSelectors()) == 0
	}
	if (field.GetField() == packageDescriptionField || strings.HasPrefix(field.GetField(), "metadata.")) &&
		field.GetSupport() != v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSPECIFIED && len(field.GetSelectors()) == 0 {
		return false
	}
	if len(field.GetSelectors()) == packageProviderMaxSelectors && field.GetSelectors()[0] == field.GetSelectors()[1] {
		return false
	}
	for _, selector := range field.GetSelectors() {
		if !packageProviderFieldSelector(field.GetField(), selector) {
			return false
		}
	}
	return true
}

func packageProviderFieldSelector(field, selector string) bool {
	if field == packageDescriptionField {
		return selector == packageDescriptionField || selector == "installed_package.description"
	}
	if strings.HasPrefix(field, "metadata.") {
		return selector == "metadata" || selector == "installed_package.metadata"
	}
	return false
}

func packageProviderToken(value string, bound int) bool {
	if value == "" || len(value) > bound {
		return false
	}
	for _, char := range value {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9', char == '_', char == '-', char == '.', char == ':':
		default:
			return false
		}
	}
	return true
}
