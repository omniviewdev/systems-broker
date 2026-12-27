// Package services exposes read-only service-manager snapshots.
package services

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const servicesDomain = "services"

const (
	maxServices          = 65536
	maxRelationships     = 4096
	maxRelationshipTotal = 262144
	maxTextBytes         = 16 << 10
	collectionTimeout    = 5 * time.Second
	darwinPlatform       = "darwin"
)

type probe struct{ gate chan struct{} }

type serviceResult struct {
	batch *v1.Batch
	err   error
}

// New returns the system service-manager probe. The runtime supplies polling
// watches and common pagination; this probe does not own a subscription.
func New() extension.Probe { return &probe{gate: make(chan struct{}, 1)} }

func (p *probe) Descriptor() *v1.Descriptor {
	facility := "systemd system-bus D-Bus API"
	dependency := "org.freedesktop.systemd1 on the local system bus"
	privilege := "system-bus access permitted by local D-Bus policy"
	cost := "one unit list and at most three property calls per service, four workers, five-second budget"
	if runtime.GOOS == "windows" {
		facility = "Windows Service Control Manager API"
		dependency = "local Service Control Manager"
		privilege = "SC_MANAGER_CONNECT, SC_MANAGER_ENUMERATE_SERVICE, and readable service query permissions"
		cost = "bounded 256 KiB SCM pages and 8 KiB configuration reads, five-second context budget"
	}
	if runtime.GOOS == darwinPlatform {
		facility = "public ServiceManagement and CoreFoundation launchd observation APIs (deprecated)"
		dependency = "local launchd and the public SMCopyAllJobDictionaries symbol"
		privilege = "caller-accessible system and caller-UID bootstrap contexts; no elevation"
		cost = "up to two full native array reads, 4096 converted jobs and 4 MiB labels; five-second caller budget, one worker per probe"
	}
	return &v1.Descriptor{
		Id:             servicesDomain,
		Version:        "1",
		Description:    "Native local service-manager state, process IDs and direct dependencies",
		Domain:         servicesDomain,
		Platforms:      []string{darwinPlatform, "linux", "windows"},
		Operations:     []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:           "snapshot",
		Facilities:     []string{facility},
		Privileges:     []string{privilege},
		Cost:           cost,
		Sensitivity:    "service names, states, process IDs and dependencies",
		DefaultEnabled: true,
		Dependencies:   []string{dependency},
		Fallback:       "No shell fallback; watches use runtime polling and do not promise every transition",
	}
}

func (p *probe) Capability(ctx context.Context) *v1.Capability {
	batch, err := p.Collect(ctx, nil)
	capability := &v1.Capability{
		Descriptor_: p.Descriptor(),
		Status:      v1.CapabilityStatus_AVAILABLE,
		Source:      runtime.GOOS + ":native-services",
	}
	if err != nil {
		capability.Status = v1.CapabilityStatus_FAILED
		if native, ok := errors.AsType[*extension.Error](err); ok {
			switch native.Code {
			case v1.Code_UNSUPPORTED:
				capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
			case v1.Code_PERMISSION_DENIED:
				capability.Status = v1.CapabilityStatus_CAP_PERMISSION_DENIED
			case v1.Code_RESOURCE_EXHAUSTED:
				capability.Status = v1.CapabilityStatus_RESOURCE_LIMIT
			case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_POLICY_DENIED,
				v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY,
				v1.Code_DEADLINE_EXCEEDED, v1.Code_CANCELLED, v1.Code_INTERNAL,
				v1.Code_TRANSPORT, v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED,
				v1.Code_INCOMPATIBLE_VERSION:
				// Other codes do not refine the failed collection status.
			}
		}
		capability.Reason = err.Error()
		capability.Remediation = "Use a supported local service manager with read/query access; no elevation is attempted"
		return capability
	}
	capability.Source = batch.GetMetadata().GetSource()
	if batch.GetMetadata().GetPartial() {
		capability.Status = v1.CapabilityStatus_DEGRADED
	}
	capability.Reason = strings.Join(batch.GetMetadata().GetLimitations(), "; ")
	return capability
}

func (p *probe) Collect(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
	if err := ctx.Err(); err != nil {
		return nil, nativeError(err, "service collection")
	}
	bounded, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	select {
	case p.gate <- struct{}{}:
	case <-bounded.Done():
		return nil, nativeError(bounded.Err(), "service collection concurrency limit")
	}
	if runtime.GOOS == darwinPlatform {
		return p.collectUncancellable(bounded, ctx)
	}
	defer func() { <-p.gate }()
	return collectServices(bounded, ctx)
}

// ServiceManagement cannot interrupt a native job-list call. The runtime owns
// one persistent service probe, whose admission stays charged until native
// cleanup completes, even when the requesting caller has already returned.
func (p *probe) collectUncancellable(ctx, caller context.Context) (*v1.Batch, error) {
	done := make(chan serviceResult, 1)
	go func() {
		defer func() { <-p.gate }()
		batch, err := collectServices(ctx, caller)
		done <- serviceResult{batch: batch, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, nativeError(ctx.Err(), launchdCollectionOperation)
	case result := <-done:
		if err := ctx.Err(); err != nil {
			return nil, nativeError(err, launchdCollectionOperation)
		}
		return result.batch, result.err
	}
}

func relationships(value any) ([]string, bool, error) {
	values, ok := value.([]string)
	if !ok {
		return nil, false, extension.Status(v1.Code_INTERNAL, "systemd returned a non-string relationship array")
	}
	limited := len(values) > maxRelationships
	if limited {
		values = values[:maxRelationships]
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if len(value) > maxTextBytes || !strings.Contains(value, ".") || strings.IndexByte(value, 0) >= 0 ||
			!utf8.ValidString(value) {
			return nil, limited, extension.Status(v1.Code_INTERNAL, "systemd returned an invalid unit relationship")
		}
		result = append(result, value)
	}
	slices.Sort(result)
	return slices.Compact(result), limited, nil
}

func mainPID(value any) (uint32, error) {
	pid, ok := value.(uint32)
	if !ok {
		return 0, extension.Status(v1.Code_INTERNAL, "systemd returned a non-uint32 MainPID")
	}
	return pid, nil
}

func partial(batch *v1.Batch, reason string) {
	metadata := batch.GetMetadata()
	metadata.Partial = true
	batch.SyncState = v1.SyncState_PARTIAL
	if !slices.Contains(metadata.GetLimitations(), reason) {
		metadata.Limitations = append(metadata.GetLimitations(), reason)
	}
}

func nativeError(err error, operation string) error {
	if _, ok := errors.AsType[*extension.Error](err); ok {
		return err
	}
	code := v1.Code_INTERNAL
	switch {
	case errors.Is(err, context.Canceled):
		code = v1.Code_CANCELLED
	case errors.Is(err, context.DeadlineExceeded):
		code = v1.Code_DEADLINE_EXCEEDED
	case errors.Is(err, os.ErrPermission):
		code = v1.Code_PERMISSION_DENIED
	}
	return extension.Status(code, "%s: %v", operation, err)
}
