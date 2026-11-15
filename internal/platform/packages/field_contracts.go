package packages

const (
	linuxPlatform                = "linux"
	nativeSnapshotSource         = "native-snapshot"
	nativeCancellationLimitation = "Cancellation is checked between bounded reads and native metadata calls; a blocking filesystem call cannot be preempted"
	nativeInstalledState         = "installed"
	homebrewCellarDirectory      = "Cellar"

	fieldProvider           = "provider"
	fieldScope              = "scope"
	fieldNativeID           = "native_id"
	fieldName               = "name"
	fieldState              = "state"
	fieldDesiredState       = "desired_state"
	fieldErrorState         = "error_state"
	fieldProviderRevision   = "provider_revision"
	fieldNativeKind         = "native_kind"
	fieldProviderInstanceID = "provider_instance_id"

	fieldMetadataHomepage       = "metadata.homepage"
	fieldMetadataSourceName     = "metadata.source_name"
	fieldMetadataMaintainer     = "metadata.maintainer"
	fieldMetadataInstalledSize  = "metadata.installed_size_bytes"
	fieldMetadataManagerVersion = "metadata.package_manager_version"
	fieldMetadataBrokenFiles    = "metadata.broken_files"
	fieldMetadataBrokenScripts  = "metadata.broken_scripts"
	fieldMetadataBrokenXattrs   = "metadata.broken_xattrs"
)
