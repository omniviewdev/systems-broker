package observation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// recheckIntervalMs is the sampling interval of an explicit process-list capability recheck.
const recheckIntervalMs = 1000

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
	CapabilityDriveTopology        CapabilityID = devicedetails.CapabilityDriveTopology
	CapabilityEnclosureStatus      CapabilityID = devicedetails.CapabilityEnclosureStatus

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

// OperationCapability is one operation's availability evidence. Selected outcomes belong only to
// their row and process epoch. Revisions identify operation evidence in a stream snapshot.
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
		reason = failureReason(id, e.Code)
	}
	return capability(id, CapabilityUnavailable, reason)
}

// failureReason maps a broker status to the capability reason for id.
func failureReason(id CapabilityID, code v1.Code) CapabilityReason {
	selected := selectedCapabilityIndex(id) >= 0
	if code == v1.Code_UNSUPPORTED {
		return CapabilityUnsupported
	}
	if code == v1.Code_POLICY_DENIED {
		return CapabilityPolicyDenied
	}
	if code == v1.Code_PERMISSION_DENIED {
		return CapabilityPermissionDenied
	}
	if code == v1.Code_RESOURCE_EXHAUSTED {
		return CapabilityResourceLimit
	}
	if code == v1.Code_NOT_FOUND && !selected {
		return CapabilityAPIMissing
	}
	if (code == v1.Code_STALE_IDENTITY || code == v1.Code_RESOURCE_GONE) && selected {
		return CapabilityStaleSelection
	}
	return CapabilityFailed
}

func declareCapabilities(
	ctx context.Context,
	broker *client.Client,
	probe string,
	ids ...CapabilityID,
) ([]OperationCapability, bool) {
	d, err := broker.CapabilityDeclaration(ctx, probe)
	if errors.Is(err, client.ErrCapabilityDeclarationUnsupported) {
		// A legacy peer cannot establish native availability, but that is not a failure.
		d, err = nil, nil
	}
	entries := make([]OperationCapability, 0, len(ids))
	for _, id := range ids {
		declared := slices.ContainsFunc(d.GetDescriptor_().GetOperationCapabilities(),
			func(op *v1.OperationCapabilityDeclaration) bool { return op.GetId() == string(id) })
		if id == CapabilityProcessGroupCounters && !declared {
			continue
		}
		if id == CapabilityEnclosureStatus && !declared && err == nil &&
			d.GetStatus() == v1.CapabilityStatus_AVAILABLE {
			// Drive topology without the enclosure query grant: no SES status by policy.
			entries = append(entries, capability(id, CapabilityUnavailable, CapabilityPolicyDenied))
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
	case v1.CapabilityStatus_AVAILABLE, v1.CapabilityStatus_DEGRADED, v1.CapabilityStatus_CAP_NOT_ASSESSED:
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
		appendProbe(
			processinventory.Probe,
			CapabilityProcessFiles,
			CapabilityProcessConnections,
			CapabilityProcessThreads,
		)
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
			for i := range snapshot.Entries {
				s.storeOperationRevision(&snapshot.Entries[i])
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
	case Disk, Network:
		return s.ioCapabilitySnapshot(ctx, demand)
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
	return slices.Index([]CapabilityID{
		CapabilityProcessOverview, CapabilityProcessGroupCounters, CapabilityProcessFiles,
		CapabilityProcessConnections, CapabilityProcessThreads,
	}, id)
}

func (s *Sampler) storeOperationRevision(entry *OperationCapability) {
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
func (s *Sampler) updateCapability(snapshot *CapabilitySnapshot, entry *OperationCapability) {
	for i := range snapshot.Entries {
		old := &snapshot.Entries[i]
		if old.ID != entry.ID {
			continue
		}
		updated := *entry
		updated.Revision = old.Revision
		if *old != updated {
			updated.Revision = s.broker.NextObservationRevision()
			snapshot.Entries[i] = updated
			snapshot.Revision = updated.Revision
			s.storeOperationRevision(&updated)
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
		if recheckErr := s.recheckCapabilities(ctx, demand, snapshot, hadProcessSnapshot); recheckErr != nil {
			return nil, recheckErr
		}
	}
	if errErr := ctx.Err(); errErr != nil {
		return nil, errErr
	}
	data, err := json.Marshal(snapshot)
	if err == nil && demand == Process && s.selection != nil {
		s.selection.needsStamp.Store(true)
	}
	return data, err
}

// recheckCapabilities collects the demand's native operations again and publishes what they show.
func (s *Sampler) recheckCapabilities(
	ctx context.Context, demand Demand, snapshot *CapabilitySnapshot, hadProcessSnapshot bool,
) error {
	switch demand {
	case Process:
		return s.recheckProcessCapabilities(ctx, snapshot, hadProcessSnapshot)
	case Host:
		return s.recheckHostCapabilities(ctx, snapshot)
	case Disk, Network:
		return s.recheckIOCapabilities(ctx, demand, snapshot)
	}
	return nil
}

func (s *Sampler) recheckProcessCapabilities(
	ctx context.Context, snapshot *CapabilitySnapshot, hadProcessSnapshot bool,
) error {
	var entries []OperationCapability
	if hadProcessSnapshot {
		s.selectedDeclarations(ctx, func(entry OperationCapability) { entries = append(entries, entry) })
	}
	cut, processesErr := processes(ctx, s.broker, recheckIntervalMs, false, true)
	if processesErr != nil && ctx.Err() == nil && !recoverableObservationError(processesErr) {
		return processesErr
	}
	if ctx.Err() == nil {
		if processesErr != nil && s.selection != nil {
			s.selection.clear()
		}
		listing := capabilityOutcome(CapabilityProcessList, cut.partial || cut.truncated, processesErr)
		s.updateCapability(snapshot, &listing)
		for i := range entries {
			s.updateCapability(snapshot, &entries[i])
		}
	}
	return nil
}

func (s *Sampler) recheckHostCapabilities(ctx context.Context, snapshot *CapabilitySnapshot) error {
	sampler, sampling := s.collector.(*hostSampler)
	batch, callErr := s.broker.Call(ctx, &v1.Request{Probe: "host.metrics", RequireFresh: true})
	if callErr == nil {
		route, host := observedHost(s.broker.InstanceID(), batch)
		// Preserve the stream's source identity across explicit rechecks.
		if host == nil || sampling && sampler.source != (hostSource{}) && sampler.source != route {
			return errCut
		}
	} else if ctx.Err() == nil && !recoverableObservationError(callErr) {
		return callErr
	}
	if ctx.Err() == nil {
		s.publishHostRecheck(snapshot, sampler, batch, callErr)
	}
	return nil
}

// publishHostRecheck publishes what a host read showed. A sampler on the same
// stream also drops the baselines that the read proved discontinuous.
func (s *Sampler) publishHostRecheck(
	snapshot *CapabilitySnapshot,
	sampler *hostSampler,
	batch *v1.Batch,
	callErr error,
) {
	if sampler != nil {
		if callErr != nil {
			batch = nil
		}
		sampler.invalidateRecheck(batch)
	}
	host := hostCapabilities(batch, callErr)
	for i := range host {
		s.updateCapability(snapshot, &host[i])
	}
}

func recoverableObservationError(err error) bool {
	status, ok := errors.AsType[*client.Error](err)
	if !ok {
		return false
	}
	return slices.Contains([]v1.Code{
		v1.Code_UNSUPPORTED, v1.Code_POLICY_DENIED, v1.Code_PERMISSION_DENIED,
		v1.Code_RESOURCE_EXHAUSTED, v1.Code_DEADLINE_EXCEEDED, v1.Code_INTERNAL, v1.Code_NOT_FOUND,
	}, status.Code)
}
