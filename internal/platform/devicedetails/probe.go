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
	DiskProbe          = "host.disk-details"
	NetworkProbe       = "network.interface-details"
	DriveTopologyProbe = "host.drive-topology"
	MaxDevices         = 256
	// MaxTopologyRecords bounds one drive topology reply: block devices,
	// drives, enclosures and slots together.
	MaxTopologyRecords = 4096
	// MaxTopologyBytes keeps one drive topology reply below the batch limit.
	MaxTopologyBytes = 448 << 10
	// CapabilityDriveTopology covers block topology and drive identity.
	CapabilityDriveTopology = "drive.topology"
	// CapabilityEnclosureStatus covers SES enclosure, slot and status reads.
	CapabilityEnclosureStatus = "enclosure.status"
	collectBudget             = 2 * time.Second
	// SES reads add bounded per-command timeouts to the sysfs walk.
	topologyBudget = 8 * time.Second
)

// NetworkCountersField selects identity and counters without link metadata.
const NetworkCountersField = "network.counters"

// Unlike the caller's context, a native call may not be interruptible. A slot
// stays charged until it returns, even after a deadline or canceled request.
//
//nolint:gochecknoglobals // Bounds native workers across probe constructors.
var (
	diskGate     = make(chan struct{}, 1)
	networkGate  = make(chan struct{}, 1)
	topologyGate = make(chan struct{}, 1)
)

type collectFunc func(context.Context, *v1.Batch) error

type probe struct {
	id      string
	gate    chan struct{}
	collect collectFunc
	budget  time.Duration
	queries bool // drive topology only: enclosure queries are granted
}

// Disk returns the opt-in native disk and mount details probe.
func Disk(collect collectFunc) extension.Probe {
	return &probe{id: DiskProbe, gate: diskGate, collect: collect, budget: collectBudget}
}

// Network returns the opt-in native interface details probe.
func Network(collect collectFunc) extension.Probe {
	return &probe{id: NetworkProbe, gate: networkGate, collect: collect, budget: collectBudget}
}

// DriveTopology returns the opt-in physical drive, enclosure and slot probe.
// Its collector must finish before the context deadline to return data.
// enclosureQueries tells whether SES commands are granted; without them the
// probe declares no enclosure.status operation.
func DriveTopology(collect collectFunc, enclosureQueries bool) extension.Probe {
	return &probe{DriveTopologyProbe, topologyGate, collect, topologyBudget, enclosureQueries}
}

// MaxRecords returns the reply record bound of a device details probe.
func MaxRecords(id string) int {
	if id == DriveTopologyProbe {
		return MaxTopologyRecords
	}
	return MaxDevices
}

func (p *probe) Descriptor() *v1.Descriptor {
	if p.id == DriveTopologyProbe {
		return topologyDescriptor(p.queries)
	}
	return Descriptor(p.id)
}

// Descriptor describes the opt-in probe even when server policy disables it.
func Descriptor(id string) *v1.Descriptor {
	var domain, description, capability string
	switch id {
	case DiskProbe:
		domain, description, capability = "host", "Native whole-disk and verified local mount details", "disk.metadata"
	case NetworkProbe:
		domain, description, capability = "network", "Native network interface classification", "network.metadata"
	case DriveTopologyProbe:
		return topologyDescriptor(false)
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

// topologyDescriptor declares enclosure.status only when enclosure queries
// are granted: without SES there is no enclosure status to assess.
func topologyDescriptor(enclosureQueries bool) *v1.Descriptor {
	operation := func(id string) *v1.OperationCapabilityDeclaration {
		return &v1.OperationCapabilityDeclaration{
			Id: id, Operation: v1.Operation_LIST,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
		}
	}
	d := &v1.Descriptor{
		Id:          DriveTopologyProbe,
		Version:     "1",
		Domain:      "host",
		Description: "Native block topology, physical drive identity, enclosures and drive slots",
		Platforms:   []string{"linux"},
		Operations:  []v1.Operation{v1.Operation_LIST},
		Mode:        "snapshot",
		Cost: "one bounded sysfs walk that sends no device command; with the enclosure query grant, " +
			"at most four SES page reads per enclosure processor, never to disks",
		Sensitivity: "drive serial numbers, WWNs, device-mapper, md and ZFS volume names, " +
			"and enclosure identifiers",
		Fallback:              "kernel and HBA numbering without slot status when SES pages are not granted or cannot be read",
		OperationCapabilities: []*v1.OperationCapabilityDeclaration{operation(CapabilityDriveTopology)},
	}
	if enclosureQueries {
		d.OperationCapabilities = append(d.OperationCapabilities, operation(CapabilityEnclosureStatus))
	}
	return d
}

func (p *probe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_AVAILABLE, Source: p.id}
}

func (p *probe) Collect(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
	ctx, cancel := context.WithTimeout(ctx, p.budget)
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
