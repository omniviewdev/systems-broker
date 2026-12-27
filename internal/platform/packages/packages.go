// Package packages observes bounded native dpkg, APK, and Homebrew installation
// metadata. It does not inventory every software provider or perform transactions.
package packages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	probeID                 = "packages"
	darwinPlatform          = "darwin"
	defaultDatabasePath     = "/var/lib/dpkg/status"
	dpkgProvider            = "dpkg"
	apkProvider             = "apk"
	defaultAPKDatabasePath  = "/lib/apk/db/installed"
	maxInputBytes           = 64 << 20
	maxSnapshotBytes        = 8 << 20
	responseEnvelopeReserve = 4096
	maxOutputBytes          = maxSnapshotBytes - responseEnvelopeReserve
	maxPackages             = 65536
	maxSelectedFields       = 16
	collectionTimeout       = 5 * time.Second
)

// Options contains operator configuration, never a request-controlled path.
type Options struct {
	// DatabasePath selects an explicit offline installed database on a platform
	// with a supported native regular-file backend. Its default format is dpkg.
	DatabasePath string
	// Provider selects dpkg or apk. Empty selects Linux dpkg, or APK only when
	// the dpkg database is absent; Darwin defaults to installed Homebrew metadata.
	// An explicitly configured path never enables provider fallback.
	Provider string
}

type packageEnrichment struct {
	description bool
	metadata    bool
}

// Probe reads native package installation metadata. It owns no persistent files,
// subprocesses, caches, or goroutines. The runtime supplies paging and polling.
type Probe struct {
	path     string
	scope    string
	source   string
	provider string
	explicit bool
	pathErr  error
	auto     bool
	gate     chan struct{}
}

var _ extension.Probe = (*Probe)(nil)

// New returns a native package database probe. Unsupported defaults and invalid
// operator paths remain explicit collection and capability failures.
func New(options Options) *Probe {
	p := &Probe{
		path: defaultDatabasePath, scope: "system", source: "linux:dpkg-status", provider: dpkgProvider,
		gate: make(chan struct{}, 1),
	}
	switch options.Provider {
	case "", dpkgProvider:
	case apkProvider:
		p.provider, p.path, p.source = apkProvider, defaultAPKDatabasePath, "linux:apk-installed"
		p.scope = "system:layer:0"
	default:
		p.pathErr = extension.Status(v1.Code_INVALID_ARGUMENT, "unsupported configured package inventory provider")
	}
	p.auto = options.Provider == "" && options.DatabasePath == "" && runtime.GOOS == linuxPlatform
	if options.Provider == "" && options.DatabasePath == "" && runtime.GOOS == darwinPlatform {
		p.provider = ""
	}
	if options.DatabasePath != "" {
		p.explicit = true
		p.source = "dpkg:configured-status-file"
		if p.provider == apkProvider {
			p.source = "apk:configured-installed-file"
		}
		if p.pathErr == nil {
			p.path, p.pathErr = filepath.Abs(options.DatabasePath)
			if p.pathErr == nil {
				p.scope = databaseScope(p.path)
			}
		}
	}
	if p.homebrewDefault() {
		p.scope = "homebrew:discovered-prefixes"
		p.source = "darwin:homebrew-installed-metadata"
	}
	return p
}

func (p *Probe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:          probeID,
		Version:     "3",
		Description: "Native dpkg/APK installed database entries or Homebrew formulae and casks; not a universal software inventory or SBOM",
		Domain:      probeID,
		Platforms:   []string{linuxPlatform, darwinPlatform},
		Operations:  []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:        "snapshot",
		Facilities: []string{
			"native deb822 dpkg status database; an operator-configured offline file is supported on other platforms",
			"native APK installed text database, including separately selected offline files; not repository indexes or native package solving",
			"Darwin installed Homebrew receipts and Caskroom metadata; conventional prefixes, HOMEBREW_PREFIX, and absolute PATH brew locations",
		},
		Privileges:     []string{"read access to native regular metadata files and directories; no elevation"},
		Cost:           "64 MiB input, bounded metadata files and fields, 65536 records, less than 8 MiB encoded output, five-second context budget",
		Sensitivity:    "package names, raw versions, architectures and native states; opt-in fields=description or installed_package.description, fields=metadata or installed_package.metadata",
		DefaultEnabled: true,
		Dependencies: []string{
			"Linux dpkg or APK installed data, installed Darwin Homebrew metadata, or an operator-configured offline installed database",
		},
		Fallback: "Default Linux selects APK only when dpkg is absent; no commands, Ruby evaluation, refresh, downloads, repair, or transactions; watches poll weak metadata revisions",
	}
}

func (p *Probe) Capability(ctx context.Context) *v1.Capability {
	capability := NewProviderProbe(p).Capability(ctx)
	capability.Descriptor_ = p.Descriptor()
	return capability
}

func (p *Probe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	enrichment, err := requestedEnrichment(request)
	if err != nil {
		return nil, err
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, p.collectionError(contextErr, "collection")
	}
	if !p.explicit && runtime.GOOS != linuxPlatform && !p.homebrewDefault() {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"default package inventory requires native Linux installed data or Darwin Homebrew; configure an offline database for another platform",
		)
	}
	if p.pathErr != nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid configured package provider or database path")
	}
	bounded, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	select {
	case p.gate <- struct{}{}:
	case <-bounded.Done():
		return nil, p.collectionError(bounded.Err(), "collection admission")
	}
	defer func() { <-p.gate }()
	start := time.Now()
	if p.homebrewDefault() {
		batch, collectErr := p.collectHomebrew(bounded, enrichment, start)
		if collectErr != nil {
			return nil, collectErr
		}
		return qualifyPackageProviders(batch)
	}
	selected, err := p.resolveDatabase(bounded)
	if err != nil {
		return nil, databaseError(err, "selection", p.explicit)
	}
	database, err := selected.openDatabase(bounded)
	if err != nil {
		return nil, err
	}
	batch, collectErr := selected.collectInstalled(bounded, database, enrichment, start)
	closeErr := database.file.Close()
	if collectErr != nil {
		return nil, collectErr
	}
	if closeErr != nil {
		return nil, databaseError(closeErr, "close", selected.explicit)
	}
	return batch, nil
}

func (p *Probe) homebrewDefault() bool {
	return !p.explicit && p.provider == "" && runtime.GOOS == darwinPlatform
}

func (p *Probe) collectionError(err error, operation string) error {
	if p.homebrewDefault() {
		return homebrewError(err, operation)
	}
	return databaseError(err, operation, p.explicit)
}

func homebrewError(err error, operation string) error {
	if _, ok := errors.AsType[*extension.Error](err); ok {
		return err
	}
	switch {
	case errors.Is(err, context.Canceled):
		return extension.Status(v1.Code_CANCELLED, "Homebrew inventory %s canceled", operation)
	case errors.Is(err, context.DeadlineExceeded):
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "Homebrew inventory %s exceeded its deadline", operation)
	case errors.Is(err, os.ErrPermission):
		return extension.Status(
			v1.Code_PERMISSION_DENIED,
			"Homebrew installed metadata access denied; no elevation is attempted",
		)
	case errors.Is(err, os.ErrNotExist):
		return extension.Status(v1.Code_NOT_FOUND, "Homebrew installed metadata is missing")
	default:
		return extension.Status(v1.Code_DATA_GAP, "Homebrew installed metadata %s failed", operation)
	}
}

func requestedEnrichment(request *v1.Request) (packageEnrichment, error) {
	var enrichment packageEnrichment
	if request == nil {
		return enrichment, nil
	}
	if request.GetProbe() != "" && request.GetProbe() != probeID {
		return enrichment, extension.Status(v1.Code_INVALID_ARGUMENT, "package collection requires the packages probe")
	}
	if !inventoryOperation(request.GetOperation()) {
		return enrichment, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package inventory supports only LIST, GET, and polling WATCH",
		)
	}
	if request.GetAction() != nil || request.GetFilesystem() != nil || request.GetServiceControl() != nil ||
		request.GetPackageManagement() != nil {
		return enrichment, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package inventory does not accept action, filesystem, service-control, or package-management selectors",
		)
	}
	filter := request.GetFilter()
	if filter != nil && (filter.GetPid() != 0 || filter.GetPort() != 0 || filter.GetProtocol() != "" ||
		filter.GetAddress() != "" || filter.GetState() != "" || filter.GetNamespace() != "" ||
		len(filter.ProtoReflect().GetUnknown()) != 0) {
		return enrichment, extension.Status(v1.Code_INVALID_ARGUMENT, "package inventory does not support filters")
	}
	if len(request.GetFields()) > maxSelectedFields {
		return enrichment, extension.Status(v1.Code_INVALID_ARGUMENT, "too many package field selectors")
	}
	for _, field := range request.GetFields() {
		switch field {
		case fieldDescription, "installed_package.description":
			enrichment.description = true
		case "metadata", "installed_package.metadata":
			enrichment.metadata = true
		case fieldProvider, fieldScope, fieldNativeID, fieldName, fieldVersion, fieldArchitecture,
			fieldState, fieldDesiredState, fieldErrorState, fieldProviderRevision, fieldNativeKind, fieldProviderInstanceID:
			// These bounded native fields are always collected when present.
		default:
			return enrichment, extension.Status(v1.Code_INVALID_ARGUMENT, "unsupported package field selector")
		}
	}
	return enrichment, nil
}

func inventoryOperation(operation v1.Operation) bool {
	switch operation {
	case v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH:
		return true
	case v1.Operation_EXECUTE, v1.Operation_HISTORY,
		v1.Operation_OPERATION_FILESYSTEM, v1.Operation_OPERATION_SERVICE_CONTROL,
		v1.Operation_OPERATION_FILESYSTEM_OBSERVE, v1.Operation_OPERATION_PACKAGE_MANAGEMENT,
		v1.Operation_OPERATION_PROCESS_DETAIL, v1.Operation_OPERATION_PROCESS_INVENTORY,
		v1.Operation_OPERATION_PROCESS_ICONS, v1.Operation_OPERATION_SERVICE_PROCESSES,
		v1.Operation_OPERATION_LOGS, v1.Operation_OPERATION_COLLECTION_POLICY:
		return false
	}
	return false
}

func errorCapability(code v1.Code) v1.CapabilityStatus {
	switch code {
	case v1.Code_UNSUPPORTED:
		return v1.CapabilityStatus_UNSUPPORTED_OS
	case v1.Code_PERMISSION_DENIED:
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED
	case v1.Code_RESOURCE_EXHAUSTED:
		return v1.CapabilityStatus_RESOURCE_LIMIT
	case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_POLICY_DENIED,
		v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY,
		v1.Code_DEADLINE_EXCEEDED, v1.Code_CANCELLED, v1.Code_INTERNAL,
		v1.Code_TRANSPORT, v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED,
		v1.Code_INCOMPATIBLE_VERSION:
		// Other known codes do not refine the failed collection status.
	}
	return v1.CapabilityStatus_FAILED
}

func databaseError(err error, operation string, explicit bool) error {
	if _, ok := errors.AsType[*extension.Error](err); ok {
		return err
	}
	switch {
	case errors.Is(err, context.Canceled):
		return extension.Status(v1.Code_CANCELLED, "package database %s canceled", operation)
	case errors.Is(err, context.DeadlineExceeded):
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "package database %s exceeded its deadline", operation)
	case errors.Is(err, os.ErrPermission):
		return extension.Status(
			v1.Code_PERMISSION_DENIED,
			"package database access denied; no elevation is attempted",
		)
	case errors.Is(err, os.ErrNotExist):
		if !explicit {
			return extension.Status(
				v1.Code_UNSUPPORTED,
				"selected native installed package database is unavailable",
			)
		}
		return extension.Status(v1.Code_NOT_FOUND, "configured installed package database is missing")
	default:
		return extension.Status(v1.Code_INTERNAL, "package database %s failed", operation)
	}
}
