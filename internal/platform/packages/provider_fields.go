package packages

import v1 "github.com/omniviewdev/systems-broker/api/v1"

const (
	providerDescriptionField = "description"
	providerMetadataPrefix   = "metadata."
)

func newPackageProvider(family, scope string) *v1.PackageProvider {
	provider := &v1.PackageProvider{
		ProviderFamily: family, Scope: scope,
		Support:    v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED,
		ReadStatus: v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED,
		Limits: &v1.PackageProviderLimits{
			DiscoveryReadBytes: providerDiscoveryBytes, MaxProviderInstances: maxProviderInstances,
			InventoryInputBytes: maxInputBytes, InventoryRecords: maxPackages,
			InventoryResultBytes: maxOutputBytes, CollectionTimeoutMs: providerCollectionTimeoutMS,
		},
		Limitations: []string{
			"Implementation support and field contracts do not establish native readability, broker policy grants, or mutation authority",
			"Installed format identifies the collector's supported metadata format, not an observed native engine version, ABI, or complete file validation",
			"Current engine version is unknown; installed receipt versions and package versions are not current engine evidence",
			"Field contracts describe what the collector can return; conditional fields may be absent from any particular installed entry",
		},
	}
	switch family {
	case providerFamilyDPKG:
		provider.InventoryBackend, provider.InstalledFormat = "dpkg-status-file", "dpkg-status-deb822"
		provider.Limitations = append(
			provider.Limitations,
			"Only the selected status database is inspected; pending update fragments and other package databases are not merged",
		)
	case providerFamilyAPK:
		provider.InventoryBackend, provider.InstalledFormat = "apk-installed-file", "apk-installed-text"
		provider.Limitations = append(
			provider.Limitations,
			"The unversioned APK installed text format does not identify APK2 or APK3 engine versions; a prefix cannot distinguish installed text from APKINDEX text",
			"Only the selected installed database is inspected; other layers, uvol, world selections, repositories, and ADB databases are not read",
		)
	case providerFamilyHomebrew:
		provider.InventoryBackend, provider.InstalledFormat = "homebrew-installed-metadata", "homebrew-receipts-and-caskroom"
		provider.Limitations = append(
			provider.Limitations,
			"Only prefix, Cellar, and Caskroom directory access is checked; no receipt, keg, cask definition, Ruby file, or installed entry is read during discovery",
		)
	default:
		provider.ProviderFamily = providerFamilyUnknown
		provider.InventoryBackend, provider.InstalledFormat = "unsupported", "unknown"
		provider.Support = v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_UNSUPPORTED
	}
	if provider.GetScope() == "" {
		provider.Scope = "unresolved"
	}
	provider.ProviderInstanceId = PackageProviderInstanceID(provider.GetProviderFamily(), provider.GetScope())
	provider.FieldCapabilities = providerFieldCapabilities(provider.GetProviderFamily())
	return provider
}

func providerFieldCapabilities(family string) []*v1.PackageFieldCapability {
	fields := []string{
		fieldProvider,
		fieldScope,
		fieldNativeID,
		fieldName,
		"version",
		"architecture",
		fieldState,
		fieldDesiredState,
		fieldErrorState,
		fieldProviderRevision,
		fieldNativeKind,
		fieldProviderInstanceID,
		providerDescriptionField,
		fieldMetadataHomepage,
		fieldMetadataSourceName,
		"metadata.source_version",
		fieldMetadataMaintainer,
		"metadata.section",
		fieldMetadataInstalledSize,
		"metadata.installed_on_request",
		"metadata.installed_as_dependency",
		"metadata.installed_at_unix_seconds",
		"metadata.source_tap",
		fieldMetadataManagerVersion,
		"metadata.license",
		"metadata.build_at_unix_seconds",
		"metadata.source_commit",
		fieldMetadataBrokenFiles,
		fieldMetadataBrokenScripts,
		fieldMetadataBrokenXattrs,
	}
	capabilities := make([]*v1.PackageFieldCapability, 0, len(fields))
	for _, field := range fields {
		capability := &v1.PackageFieldCapability{Field: field, Support: providerFieldSupport(family, field)}
		if capability.GetSupport() != v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED {
			capability.Selectors = providerFieldSelectors(field)
			capability.Limitation = providerFieldLimitation(family, field)
		}
		capabilities = append(capabilities, capability)
	}
	return capabilities
}

func providerFieldSupport(family, field string) v1.PackageFieldSupport {
	if family != providerFamilyDPKG && family != providerFamilyAPK && family != providerFamilyHomebrew {
		return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED
	}
	switch field {
	case fieldProvider,
		fieldScope,
		fieldNativeID,
		fieldName,
		fieldState,
		fieldProviderRevision,
		fieldNativeKind,
		fieldProviderInstanceID:
		return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_SUPPORTED
	case "version":
		if family == providerFamilyHomebrew {
			return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_SUPPORTED
		}
		return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED
	case "architecture", providerDescriptionField:
		return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED
	case fieldDesiredState:
		if family == providerFamilyDPKG {
			return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_SUPPORTED
		}
	case fieldErrorState:
		if family == providerFamilyDPKG {
			return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_SUPPORTED
		}
		if family == providerFamilyAPK {
			return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED
		}
	default:
		return providerMetadataSupport(family, field)
	}
	return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED
}

func providerMetadataSupport(family, field string) v1.PackageFieldSupport {
	supported := false
	switch family {
	case providerFamilyDPKG:
		switch field {
		case fieldMetadataHomepage, fieldMetadataSourceName, "metadata.source_version", fieldMetadataMaintainer,
			"metadata.section", fieldMetadataInstalledSize:
			supported = true
		}
	case providerFamilyAPK:
		switch field {
		case fieldMetadataHomepage, fieldMetadataSourceName, fieldMetadataMaintainer, fieldMetadataInstalledSize,
			"metadata.license", "metadata.build_at_unix_seconds", "metadata.source_commit":
			supported = true
		case fieldMetadataBrokenFiles, fieldMetadataBrokenScripts, fieldMetadataBrokenXattrs:
			return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_SUPPORTED
		}
	case providerFamilyHomebrew:
		switch field {
		case fieldMetadataHomepage, "metadata.installed_on_request", "metadata.installed_as_dependency",
			"metadata.installed_at_unix_seconds", "metadata.source_tap", fieldMetadataManagerVersion:
			supported = true
		}
	}
	if supported {
		return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED
	}
	return v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED
}

func providerFieldSelectors(field string) []string {
	if field == providerDescriptionField {
		return []string{providerDescriptionField, "installed_package.description"}
	}
	if len(field) > len(providerMetadataPrefix) && field[:len(providerMetadataPrefix)] == providerMetadataPrefix {
		return []string{"metadata", "installed_package.metadata"}
	}
	return nil
}

func providerFieldLimitation(family, field string) string {
	switch {
	case family == providerFamilyHomebrew && (field == providerDescriptionField || field == fieldMetadataHomepage):
		return "Only structured installed cask metadata supplies this field; formula or Ruby definitions are not evaluated"
	case field == fieldMetadataManagerVersion:
		return "Recorded installation receipt version only; not the current native engine version"
	case family == providerFamilyAPK && (field == fieldMetadataBrokenFiles || field == fieldMetadataBrokenScripts ||
		field == fieldMetadataBrokenXattrs):
		return "False means no native broken bit was recorded; no payload integrity check is performed"
	case field == fieldProviderRevision:
		return "Weak native metadata observation, not a locked or immutable snapshot"
	case field == fieldMetadataInstalledSize:
		return "Native installed-size estimate, not measured payload usage"
	case field == fieldState:
		return "Native installed-metadata state does not establish payload presence or health"
	case family == providerFamilyHomebrew && field == fieldScope:
		return "Installation display scopes retain legacy prefix-qualified identities; provider scope and join identifiers are separately opaque"
	default:
		return ""
	}
}
