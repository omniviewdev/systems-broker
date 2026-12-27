// Package devicedetails provides the shared boundary for optional native I/O metadata.
package devicedetails

import (
	"context"
	"errors"
	"os"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	DiskProbe     = "host.disk-details"
	NetworkProbe  = "network.interface-details"
	MaxDevices    = 256
	collectBudget = 2 * time.Second
)

// NetworkCountersField selects identity and counters without link metadata.
const NetworkCountersField = "network.counters"

// Unlike the caller's context, a native call may not be interruptible. A slot
// stays charged until it returns, even after a deadline or canceled request.
//
//nolint:gochecknoglobals // Bounds native workers across probe constructors.
var (
	diskGate    = make(chan struct{}, 1)
	networkGate = make(chan struct{}, 1)
)

type collectFunc func(context.Context, *v1.Batch) error

type probe struct {
	id      string
	gate    chan struct{}
	collect collectFunc
}

// Disk returns the opt-in native disk and mount details probe.
func Disk(collect collectFunc) extension.Probe {
	return &probe{DiskProbe, diskGate, collect}
}

// Network returns the opt-in native interface details probe.
func Network(collect collectFunc) extension.Probe {
	return &probe{NetworkProbe, networkGate, collect}
}

func (p *probe) Descriptor() *v1.Descriptor { return Descriptor(p.id) }

// Descriptor describes the opt-in probe even when server policy disables it.
func Descriptor(id string) *v1.Descriptor {
	var domain, description, capability string
	switch id {
	case DiskProbe:
		domain, description, capability = "host", "Native whole-disk and verified local mount details", "disk.metadata"
	case NetworkProbe:
		domain, description, capability = "network", "Native network interface classification", "network.metadata"
	default:
		return nil
	}
	return &v1.Descriptor{
		Id: id, Version: "1", Description: description, Domain: domain,
		Platforms: []string{"darwin", "linux"}, Operations: []v1.Operation{v1.Operation_LIST},
		Mode: "snapshot", Cost: "one bounded native snapshot; no polling or history",
		Sensitivity: "native device names; disk details include verified local mount points",
		Fallback:    "none",
		OperationCapabilities: []*v1.OperationCapabilityDeclaration{{
			Id: capability, Operation: v1.Operation_LIST,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
		}},
	}
}

func (p *probe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_AVAILABLE, Source: p.id}
}

func (p *probe) Collect(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
	ctx, cancel := context.WithTimeout(ctx, collectBudget)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case p.gate <- struct{}{}:
	default:
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native device details collection is busy")
	}
	type result struct {
		batch *v1.Batch
		err   error
	}
	done := make(chan result, 1)
	go func() {
		b := &v1.Batch{Metadata: &v1.Metadata{Source: p.id, EnumerationComplete: new(true)}}
		err := p.collect(ctx, b)
		b.Metadata.ObservedUnixNano = time.Now().UnixNano()
		if b.GetMetadata().GetPartial() {
			b.SyncState = v1.SyncState_PARTIAL
		}
		<-p.gate
		done <- result{b, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch {
		case errors.Is(r.err, os.ErrPermission):
			return nil, extension.Status(v1.Code_PERMISSION_DENIED, "native device details permission denied")
		case errors.Is(r.err, os.ErrNotExist):
			return nil, extension.Status(v1.Code_NOT_FOUND, "native device details facility unavailable")
		}
		return r.batch, r.err
	}
}
