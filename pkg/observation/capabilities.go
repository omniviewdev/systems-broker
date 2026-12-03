package observation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// CapabilitySnapshot reports operation evidence, never authorization. A new
// broker connection creates a new epoch; revisions are comparable within it.
type CapabilitySnapshot struct {
	Version  int                   `json:"version"`
	Epoch    string                `json:"epoch"`
	Revision uint64                `json:"revision"`
	Entries  []OperationCapability `json:"entries"`
}

type CapabilityID string
type CapabilityAvailability string
type CapabilityReason string
type CapabilityScope string
type CapabilityCoverage string

const (
	CapabilityProcessList          CapabilityID = "process.list"
	CapabilityProcessFiles         CapabilityID = "process.files"
	CapabilityDiskIO               CapabilityID = "disk.io"
	CapabilityProcessOverview      CapabilityID = "process.overview"
	CapabilityProcessGroupCounters CapabilityID = "process.group-counters"
	CapabilityProcessConnections   CapabilityID = "process.connections"
	CapabilityProcessThreads       CapabilityID = "process.threads"
	CapabilityDiskMetadata         CapabilityID = "disk.metadata"
	CapabilityNetworkIO            CapabilityID = "network.io"
	CapabilityNetworkMetadata      CapabilityID = "network.metadata"
	CapabilityHostCPU              CapabilityID = "host.cpu"
	CapabilityHostCPUTopology      CapabilityID = "host.cpu.topology"
	CapabilityHostCPUPressure      CapabilityID = "host.cpu.pressure"
	CapabilityHostMemory           CapabilityID = "host.memory"
	CapabilityHostMemoryPressure   CapabilityID = "host.memory.pressure"
	CapabilityHostSwapCapacity     CapabilityID = "host.swap.capacity"
	CapabilityHostSwapActivity     CapabilityID = "host.swap.activity"

	CapabilityUnknown     CapabilityAvailability = "unknown"
	CapabilityAvailable   CapabilityAvailability = "available"
	CapabilityDegraded    CapabilityAvailability = "degraded"
	CapabilityUnavailable CapabilityAvailability = "unavailable"

	CapabilityNotAssessed      CapabilityReason = "not-assessed"
	CapabilityNone             CapabilityReason = "none"
	CapabilityUnsupported      CapabilityReason = "unsupported"
	CapabilityAPIMissing       CapabilityReason = "api-missing"
	CapabilityPolicyDenied     CapabilityReason = "policy-denied"
	CapabilityPermissionDenied CapabilityReason = "permission-denied"
	CapabilityResourceLimit    CapabilityReason = "resource-limit"
	CapabilityFailed           CapabilityReason = "failed"
	CapabilityStaleSelection   CapabilityReason = "stale-selection"
	CapabilityPartial          CapabilityReason = "partial"

	CapabilityStream          CapabilityScope = "stream"
	CapabilitySelectedProcess CapabilityScope = "selected-process"

	CapabilityCoverageUnknown       CapabilityCoverage = "unknown"
	CapabilityCoverageNativeVisible CapabilityCoverage = "native-visible"
	CapabilityCoverageOwnOnly       CapabilityCoverage = "own-only"
	CapabilityCoverageHost          CapabilityCoverage = "host"
)

// Selected outcomes belong only to their row and process epoch.
// Revisions identify operation evidence in a stream snapshot.
type OperationCapability struct {
	ID           CapabilityID           `json:"id"`
	Availability CapabilityAvailability `json:"availability"`
	Reason       CapabilityReason       `json:"reason"`
	Scope        CapabilityScope        `json:"scope"`
	Coverage     CapabilityCoverage     `json:"coverage"`
	Revision     uint64                 `json:"revision,omitempty"`
}

func capability(id CapabilityID, state CapabilityAvailability, reason CapabilityReason) OperationCapability {
	scope := CapabilityStream
	if selectedCapabilityIndex(id) >= 0 {
		scope = CapabilitySelectedProcess
	}
	coverage := CapabilityCoverageUnknown
	if state == CapabilityAvailable || state == CapabilityDegraded {
		coverage = CapabilityCoverageNativeVisible
	}
	return OperationCapability{ID: id, Availability: state, Reason: reason, Scope: scope, Coverage: coverage}
}

func capabilityOutcome(id CapabilityID, partial bool, err error) OperationCapability {
	if err == nil {
		if partial {
			return capability(id, CapabilityDegraded, CapabilityPartial)
		}
		return capability(id, CapabilityAvailable, CapabilityNone)
	}
	reason := CapabilityFailed
	if e, ok := errors.AsType[*client.Error](err); ok {
		switch e.Code {
		case v1.Code_UNSUPPORTED:
			reason = CapabilityUnsupported
		case v1.Code_POLICY_DENIED:
			reason = CapabilityPolicyDenied
		case v1.Code_PERMISSION_DENIED:
			reason = CapabilityPermissionDenied
		case v1.Code_RESOURCE_EXHAUSTED:
			reason = CapabilityResourceLimit
		case v1.Code_NOT_FOUND:
			if selectedCapabilityIndex(id) < 0 {
				reason = CapabilityAPIMissing
			}
		case v1.Code_STALE_IDENTITY, v1.Code_RESOURCE_GONE:
			if selectedCapabilityIndex(id) >= 0 {
				reason = CapabilityStaleSelection
			}
		}
	}
	return capability(id, CapabilityUnavailable, reason)
}

func declareCapabilities(ctx context.Context, broker *client.Client, probe string, ids ...CapabilityID) ([]OperationCapability, bool) {
	d, err := broker.CapabilityDeclaration(ctx, probe)
	entries := make([]OperationCapability, 0, len(ids))
	for _, id := range ids {
		if id == CapabilityProcessGroupCounters &&
			!slices.ContainsFunc(d.GetDescriptor_().GetOperationCapabilities(), func(op *v1.OperationCapabilityDeclaration) bool {
				return op.GetId() == string(id)
			}) {
			continue
		}
		entry, _ := declaredCapability(id, d, err)
		entries = append(entries, entry)
	}
	status, typed := errors.AsType[*client.Error](err)
	return entries, err == nil || typed && status.Code == v1.Code_NOT_FOUND
}

func declaredCapability(id CapabilityID, d *v1.Capability, err error) (OperationCapability, bool) {
	if status, ok := errors.AsType[*client.Error](err); ok && status.Code == v1.Code_NOT_FOUND {
		return capability(id, CapabilityUnavailable, CapabilityUnsupported), true
	}
	switch d.GetStatus() {
	case v1.CapabilityStatus_CAP_POLICY_DENIED, v1.CapabilityStatus_DISABLED:
		return capability(id, CapabilityUnavailable, CapabilityPolicyDenied), true
	case v1.CapabilityStatus_UNSUPPORTED_OS, v1.CapabilityStatus_UNSUPPORTED_KERNEL:
		return capability(id, CapabilityUnavailable, CapabilityUnsupported), true
	case v1.CapabilityStatus_CAP_PERMISSION_DENIED:
		return capability(id, CapabilityUnavailable, CapabilityPermissionDenied), true
	case v1.CapabilityStatus_CAP_API_MISSING:
		return capability(id, CapabilityUnavailable, CapabilityAPIMissing), true
	case v1.CapabilityStatus_RESOURCE_LIMIT:
		return capability(id, CapabilityUnavailable, CapabilityResourceLimit), true
	case v1.CapabilityStatus_FAILED:
		return capability(id, CapabilityUnavailable, CapabilityFailed), true
	}
	// Declaration errors and legacy peers cannot establish native availability.
	return capability(id, CapabilityUnknown, CapabilityNotAssessed), err == nil
}

func (s *Sampler) selectedDeclarations(ctx context.Context, yield func(OperationCapability)) {
	appendProbe := func(probe string, ids ...CapabilityID) {
		entries, valid := declareCapabilities(ctx, s.broker, probe, ids...)
		if valid || s.processCapabilities == nil {
			for _, entry := range entries {
				yield(entry)
			}
		}
	}
	if s.options.ProcessDetail {
		appendProbe("process-detail", CapabilityProcessOverview, CapabilityProcessGroupCounters)
	}
	if s.options.ProcessInventory {
		appendProbe(processinventory.Probe, CapabilityProcessFiles, CapabilityProcessConnections, CapabilityProcessThreads)
	}
}

func (s *Sampler) capabilitySnapshot(ctx context.Context, demand Demand) *CapabilitySnapshot {
	switch demand {
	case Process:
		if s.processCapabilities != nil {
			return s.processCapabilities
		}
		entries, _ := declareCapabilities(ctx, s.broker, "processes", CapabilityProcessList)
		s.selectedDeclarations(ctx, func(entry OperationCapability) { entries = append(entries, entry) })
		snapshot := s.newCapabilitySnapshot(entries)
		if ctx.Err() == nil {
			s.processCapabilities = snapshot
			for _, entry := range snapshot.Entries {
				s.storeOperationRevision(entry)
			}
		}
		return snapshot
	case Host:
		if s.hostCapabilities != nil {
			return s.hostCapabilities
		}
		entries, _ := declareCapabilities(ctx, s.broker, "host.metrics",
			CapabilityHostCPU, CapabilityHostCPUTopology, CapabilityHostCPUPressure, CapabilityHostMemory,
			CapabilityHostMemoryPressure, CapabilityHostSwapCapacity, CapabilityHostSwapActivity)
		snapshot := s.newCapabilitySnapshot(entries)
		if ctx.Err() == nil {
			s.hostCapabilities = snapshot
		}
		return snapshot
	default:
		return s.ioCapabilitySnapshot(ctx, demand)
	}
}

func (s *Sampler) newCapabilitySnapshot(entries []OperationCapability) *CapabilitySnapshot {
	revision := s.broker.NextObservationRevision()
	for i := range entries {
		entries[i].Revision = revision
	}
	return &CapabilitySnapshot{Version: 1, Epoch: s.broker.ObservationEpoch(), Revision: revision, Entries: entries}
}

func selectedCapabilityIndex(id CapabilityID) int {
	switch id {
	case CapabilityProcessOverview:
		return 0
	case CapabilityProcessGroupCounters:
		return 1
	case CapabilityProcessFiles:
		return 2
	case CapabilityProcessConnections:
		return 3
	case CapabilityProcessThreads:
		return 4
	default:
		return -1
	}
}

func (s *Sampler) storeOperationRevision(entry OperationCapability) {
	if i := selectedCapabilityIndex(entry.ID); i >= 0 {
		s.selectedRevisions[i].Store(entry.Revision)
	}
}

func (s *Sampler) operationRevision(id CapabilityID) uint64 {
	if i := selectedCapabilityIndex(id); i >= 0 {
		return s.selectedRevisions[i].Load()
	}
	return 0
}

// The caller holds the capability gate. Encoding only uses the snapshot until
// the caller releases the gate, so unchanged samples need no new allocation.
func (s *Sampler) updateCapability(snapshot *CapabilitySnapshot, entry OperationCapability) {
	for i, old := range snapshot.Entries {
		if old.ID != entry.ID {
			continue
		}
		entry.Revision = old.Revision
		if old != entry {
			entry.Revision = s.broker.NextObservationRevision()
			snapshot.Entries[i] = entry
			snapshot.Revision = entry.Revision
			s.storeOperationRevision(entry)
		}
		return
	}
}

func (s *Sampler) enterCapability(ctx context.Context) (func(), error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.life.Done():
		return nil, s.life.Err()
	case s.capabilityGate <- struct{}{}:
		return func() { <-s.capabilityGate }, nil
	}
}

// Capabilities returns demand-scoped evidence without scanning at startup.
// Rechecks collect only the demand's native operations, never a selected PID.
func (s *Sampler) Capabilities(ctx context.Context, demand Demand, recheck bool) ([]byte, error) {
	switch demand {
	case Process, Disk, Host, Network:
	default:
		return nil, ErrInvalidRequest
	}
	leave, err := s.enterCapability(ctx)
	if err != nil {
		return nil, err
	}
	defer leave()
	if s.demand != "" && s.demand != demand {
		return nil, ErrInvalidRequest
	}
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	defer context.AfterFunc(s.life, cancel)()
	hadProcessSnapshot := s.processCapabilities != nil
	snapshot := s.capabilitySnapshot(ctx, demand)
	if recheck {
		switch demand {
		case Process:
			var entries []OperationCapability
			if hadProcessSnapshot {
				s.selectedDeclarations(ctx, func(entry OperationCapability) { entries = append(entries, entry) })
			}
			cut, err := processes(ctx, s.broker, 1000, false, true)
			if err != nil && ctx.Err() == nil && !recoverableObservationError(err) {
				return nil, err
			}
			if ctx.Err() == nil {
				if err != nil && s.selection != nil {
					s.selection.clear()
				}
				s.updateCapability(snapshot, capabilityOutcome(CapabilityProcessList, cut.partial || cut.truncated, err))
				for _, entry := range entries {
					s.updateCapability(snapshot, entry)
				}
			}
		case Host:
			sampler, sampling := s.collector.(*hostSampler)
			batch, err := s.broker.Call(ctx, &v1.Request{Probe: "host.metrics", RequireFresh: true})
			if err == nil {
				route, host := observedHost(s.broker.InstanceID(), batch)
				// Preserve the stream's source identity across explicit rechecks.
				if host == nil || sampling && sampler.source != (hostSource{}) && sampler.source != route {
					return nil, errCut
				}
			} else if ctx.Err() == nil && !recoverableObservationError(err) {
				return nil, err
			}
			if ctx.Err() == nil {
				if sampling {
					if err != nil {
						batch = nil
					}
					sampler.invalidateRecheck(batch)
				}
				for _, entry := range hostCapabilities(batch, err) {
					s.updateCapability(snapshot, entry)
				}
			}
		case Disk, Network:
			if err := s.recheckIOCapabilities(ctx, demand, snapshot); err != nil {
				return nil, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(snapshot)
	if err == nil && demand == Process && s.selection != nil {
		s.selection.needsStamp.Store(true)
	}
	return data, err
}

func recoverableObservationError(err error) bool {
	status, ok := errors.AsType[*client.Error](err)
	if !ok {
		return false
	}
	switch status.Code {
	case v1.Code_UNSUPPORTED, v1.Code_POLICY_DENIED, v1.Code_PERMISSION_DENIED,
		v1.Code_RESOURCE_EXHAUSTED, v1.Code_DEADLINE_EXCEEDED, v1.Code_INTERNAL, v1.Code_NOT_FOUND:
		return true
	default:
		return false
	}
}

