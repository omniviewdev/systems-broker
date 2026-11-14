// Package packages observes a bounded native dpkg status database. It does not
// inventory every software provider or perform package transactions.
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
	// An empty path selects the Linux system dpkg database, when available.
	DatabasePath string
}

// Probe reads one explicitly scoped dpkg database. It owns no persistent files,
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
	return p
}

func (p *Probe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:          probeID,
		Version:     "1",
		Description: "Native dpkg status entries, including residual and broken states; not a universal software inventory or SBOM",
		Domain:      probeID,
		Platforms:   []string{"linux"},
		Operations:  []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:        "snapshot",
		Facilities: []string{
			"native deb822 dpkg status database; an operator-configured offline file is supported on other platforms",
		},
		Privileges:     []string{"read access to the configured regular status file; no elevation"},
		Cost:           "one sequential read, 64 MiB input, bounded lines and fields, 65536 entries, less than 8 MiB encoded output, five-second context budget",
		Sensitivity:    "package names, raw versions, architectures and native states; descriptions only through fields=description",
		DefaultEnabled: true,
		Dependencies:   []string{"Linux /var/lib/dpkg/status, or an operator-configured dpkg status file"},
		Fallback:       "No commands, other package providers, refresh, downloads, repair, or transactions; watches poll weak file revisions",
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
	batch, err := p.Collect(ctx, nil)
	if err != nil {
		capability.Status = v1.CapabilityStatus_FAILED
		if native, ok := errors.AsType[*extension.Error](err); ok {
			capability.Status = errorCapability(native.Code)
		}
		capability.Reason = err.Error()
		capability.Remediation = "Provide readable native dpkg status data through operator configuration; no elevation or alternate provider is attempted"
		return capability
	}
	if batch.GetMetadata().GetPartial() {
		capability.Status = v1.CapabilityStatus_DEGRADED
	}
	capability.Reason = strings.Join(batch.GetMetadata().GetLimitations(), "; ")
	return capability
}

func (p *Probe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	description, err := requestedDescription(request)
	if err != nil {
		return nil, err
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, databaseError(contextErr, "collection", p.explicit)
	}
	if !p.explicit && runtime.GOOS != "linux" {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"default package inventory requires the Linux dpkg status provider; no other package provider is enabled",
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
		return nil, databaseError(bounded.Err(), "collection admission", p.explicit)
	}
	defer func() { <-p.gate }()
	start := time.Now()
	database, err := p.openDatabase(bounded)
	if err != nil {
		return nil, err
	}
	batch, collectErr := p.collectDatabase(bounded, database, description, start)
	closeErr := database.file.Close()
	if collectErr != nil {
		return nil, collectErr
	}
	if closeErr != nil {
		return nil, databaseError(closeErr, "close", p.explicit)
	}
	return batch, nil
}

func requestedDescription(request *v1.Request) (bool, error) {
	if request == nil {
		return false, nil
	}
	if request.GetProbe() != "" && request.GetProbe() != probeID {
		return false, extension.Status(v1.Code_INVALID_ARGUMENT, "package collection requires the packages probe")
	}
	if !inventoryOperation(request.GetOperation()) {
		return false, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package inventory supports only LIST, GET, and polling WATCH",
		)
	}
	if request.GetAction() != nil || request.GetFilesystem() != nil || request.GetServiceControl() != nil {
		return false, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package inventory does not accept action, filesystem, or service-control selectors",
		)
	}
	filter := request.GetFilter()
	if filter != nil && (filter.GetPid() != 0 || filter.GetPort() != 0 || filter.GetProtocol() != "" ||
		filter.GetAddress() != "" || filter.GetState() != "" || filter.GetNamespace() != "" ||
		len(filter.ProtoReflect().GetUnknown()) != 0) {
		return false, extension.Status(v1.Code_INVALID_ARGUMENT, "package inventory does not support filters")
	}
	if len(request.GetFields()) > maxSelectedFields {
		return false, extension.Status(v1.Code_INVALID_ARGUMENT, "too many package field selectors")
	}
	description := false
	for _, field := range request.GetFields() {
		switch field {
		case fieldDescription, "installed_package.description":
			description = true
		case "provider", "scope", "native_id", "name", fieldVersion, fieldArchitecture,
			"state", "desired_state", "error_state", "provider_revision":
			// These bounded native fields are always collected when present.
		default:
			return false, extension.Status(v1.Code_INVALID_ARGUMENT, "unsupported package field selector")
		}
	}
	return description, nil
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
