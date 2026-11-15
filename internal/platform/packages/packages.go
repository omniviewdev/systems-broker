// Package packages observes bounded native dpkg status and Homebrew installation
// metadata. It does not inventory every software provider or perform transactions.
package packages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	probeID                 = "packages"
	darwinPlatform          = "darwin"
	defaultDatabasePath     = "/var/lib/dpkg/status"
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
	// DatabasePath selects an explicit offline dpkg status file on a platform
	// with a supported native regular-file backend.
	// An empty path selects native Linux dpkg or Darwin Homebrew inventory.
	DatabasePath string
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
	explicit bool
	pathErr  error
	gate     chan struct{}
}

var _ extension.Probe = (*Probe)(nil)

// New returns a native package database probe. Unsupported defaults and invalid
// operator paths remain explicit collection and capability failures.
func New(options Options) *Probe {
	p := &Probe{
		path: defaultDatabasePath, scope: "system", source: "linux:dpkg-status",
		gate: make(chan struct{}, 1),
	}
	if options.DatabasePath != "" {
		p.explicit = true
		p.source = "dpkg:configured-status-file"
		p.path, p.pathErr = filepath.Abs(options.DatabasePath)
		if p.pathErr == nil {
			p.scope = databaseScope(p.path)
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
		Version:     "2",
		Description: "Native dpkg status entries or installed Homebrew formulae and casks; not a universal software inventory or SBOM",
		Domain:      probeID,
		Platforms:   []string{"linux", darwinPlatform},
		Operations:  []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:        "snapshot",
		Facilities: []string{
			"native deb822 dpkg status database; an operator-configured offline file is supported on other platforms",
			"Darwin installed Homebrew receipts and Caskroom metadata; conventional prefixes, HOMEBREW_PREFIX, and absolute PATH brew locations",
		},
		Privileges:     []string{"read access to native regular metadata files and directories; no elevation"},
		Cost:           "64 MiB input, bounded metadata files and fields, 65536 records, less than 8 MiB encoded output, five-second context budget",
		Sensitivity:    "package names, raw versions, architectures and native states; opt-in fields=description or installed_package.description, fields=metadata or installed_package.metadata",
		DefaultEnabled: true,
		Dependencies: []string{
			"Linux dpkg status data, installed Darwin Homebrew metadata, or an operator-configured offline dpkg status file",
		},
		Fallback: "No commands, Ruby evaluation, other package providers, refresh, downloads, repair, or transactions; watches poll weak metadata revisions",
	}
}

func (p *Probe) Capability(ctx context.Context) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: p.Descriptor(),
		Status:      v1.CapabilityStatus_AVAILABLE,
		Source:      p.source,
		Requirements: []string{
			"Readable regular dpkg status file; no other package provider is implied",
		},
	}
	if p.homebrewDefault() {
		capability.Requirements = []string{
			"Readable installed Homebrew Cellar/Caskroom metadata; other software providers and application payloads are not inventoried",
		}
	}
	batch, err := p.Collect(ctx, nil)
	if err != nil {
		capability.Status = v1.CapabilityStatus_FAILED
		if native, ok := errors.AsType[*extension.Error](err); ok {
			capability.Status = errorCapability(native.Code)
		}
		capability.Reason = err.Error()
		capability.Remediation = "Provide readable native dpkg status data through operator configuration; no elevation or alternate provider is attempted"
		if p.homebrewDefault() {
			capability.Remediation = "Expose a readable existing Homebrew prefix at /opt/homebrew or /usr/local, set an absolute HOMEBREW_PREFIX, or place its brew executable on an absolute PATH; no install, update, network access, or elevation is attempted"
		}
		return capability
	}
	if batch.GetMetadata().GetPartial() {
		capability.Status = v1.CapabilityStatus_DEGRADED
	}
	capability.Reason = strings.Join(batch.GetMetadata().GetLimitations(), "; ")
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
	if !p.explicit && runtime.GOOS != "linux" && runtime.GOOS != darwinPlatform {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"default package inventory requires Linux dpkg or Darwin Homebrew; no other package provider is enabled",
		)
	}
	if p.pathErr != nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "configured dpkg status path cannot be resolved")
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
		return p.collectHomebrew(bounded, enrichment, start)
	}
	database, err := p.openDatabase(bounded)
	if err != nil {
		return nil, err
	}
	batch, collectErr := p.collectDatabase(bounded, database, enrichment, start)
	closeErr := database.file.Close()
	if collectErr != nil {
		return nil, collectErr
	}
	if closeErr != nil {
		return nil, databaseError(closeErr, "close", p.explicit)
	}
	return batch, nil
}

func (p *Probe) homebrewDefault() bool {
	return !p.explicit && runtime.GOOS == darwinPlatform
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
	if request.GetAction() != nil || request.GetFilesystem() != nil || request.GetServiceControl() != nil {
		return enrichment, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package inventory does not accept action, filesystem, or service-control selectors",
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
		case "provider", "scope", "native_id", "name", fieldVersion, fieldArchitecture,
			"state", "desired_state", "error_state", "provider_revision", "native_kind":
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
		v1.Operation_OPERATION_FILESYSTEM, v1.Operation_OPERATION_SERVICE_CONTROL:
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
		return extension.Status(v1.Code_CANCELLED, "dpkg status %s canceled", operation)
	case errors.Is(err, context.DeadlineExceeded):
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "dpkg status %s exceeded its deadline", operation)
	case errors.Is(err, os.ErrPermission):
		return extension.Status(
			v1.Code_PERMISSION_DENIED,
			"dpkg status database access denied; no elevation is attempted",
		)
	case errors.Is(err, os.ErrNotExist):
		if !explicit {
			return extension.Status(
				v1.Code_UNSUPPORTED,
				"Linux dpkg status provider is unavailable; no other package provider is enabled",
			)
		}
		return extension.Status(v1.Code_NOT_FOUND, "configured dpkg status database is missing")
	default:
		return extension.Status(v1.Code_INTERNAL, "dpkg status %s failed", operation)
	}
}
