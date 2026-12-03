package observation

import (
	"context"
	"encoding/json"
	"errors"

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
	CapabilityProcessList  CapabilityID = "process.list"
	CapabilityProcessFiles CapabilityID = "process.files"
	CapabilityDiskIO       CapabilityID = "disk.io"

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

// OperationCapability with selected-process scope in a Files reply belongs
// only to that reply's row and process epoch. It never modifies the snapshot.
type OperationCapability struct {
	ID           CapabilityID           `json:"id"`
	Availability CapabilityAvailability `json:"availability"`
	Reason       CapabilityReason       `json:"reason"`
	Scope        CapabilityScope        `json:"scope"`
	Coverage     CapabilityCoverage     `json:"coverage"`
}

func capability(id CapabilityID, state CapabilityAvailability, reason CapabilityReason) OperationCapability {
	scope := CapabilityStream
	if id == CapabilityProcessFiles {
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
			if id != CapabilityProcessFiles {
				reason = CapabilityAPIMissing
			}
		case v1.Code_STALE_IDENTITY, v1.Code_RESOURCE_GONE:
			if id == CapabilityProcessFiles {
				reason = CapabilityStaleSelection
			}
		}
	}
	return capability(id, CapabilityUnavailable, reason)
}

func declareCapability(ctx context.Context, broker *client.Client, id CapabilityID, probe string) (OperationCapability, bool) {
	d, err := broker.CapabilityDeclaration(ctx, probe)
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

func (s *Sampler) capabilitySnapshot(ctx context.Context, demand Demand) *CapabilitySnapshot {
	switch demand {
	case Process:
		if s.processCapabilities == nil {
			list, _ := declareCapability(ctx, s.broker, CapabilityProcessList, "processes")
			entries := []OperationCapability{list}
			if s.options.ProcessInventory {
				files, _ := declareCapability(ctx, s.broker, CapabilityProcessFiles, processinventory.Probe)
				entries = append(entries, files)
			}
			s.processCapabilities = s.newCapabilitySnapshot(entries)
			s.processRevision.Store(s.processCapabilities.Revision)
		}
		return s.processCapabilities
	case Disk:
		if s.diskCapabilities == nil {
			disk, _ := declareCapability(ctx, s.broker, CapabilityDiskIO, diskIOProbe)
			s.diskCapabilities = s.newCapabilitySnapshot([]OperationCapability{disk})
		}
		return s.diskCapabilities
	default:
		if s.emptyCapabilities == nil {
			s.emptyCapabilities = s.newCapabilitySnapshot([]OperationCapability{})
		}
		return s.emptyCapabilities
	}
}

func (s *Sampler) newCapabilitySnapshot(entries []OperationCapability) *CapabilitySnapshot {
	return &CapabilitySnapshot{Version: 1, Epoch: s.broker.ObservationEpoch(),
		Revision: s.broker.NextObservationRevision(), Entries: entries}
}

// The caller holds the capability gate. Encoding only uses the snapshot until
// the caller releases the gate, so unchanged samples need no new allocation.
func (s *Sampler) updateCapability(snapshot *CapabilitySnapshot, entry OperationCapability) {
	for i, old := range snapshot.Entries {
		if old.ID == entry.ID && old != entry {
			snapshot.Entries[i] = entry
			snapshot.Revision = s.broker.NextObservationRevision()
			if snapshot == s.processCapabilities {
				s.processRevision.Store(snapshot.Revision)
			}
			return
		}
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

// Capabilities returns a grant-filtered bounded snapshot. An explicit recheck
// collects only this demand's base operation. Recheck Files by repeating the
// selected ProcessInventory request; never probe a PID from this snapshot.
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
	snapshot := s.capabilitySnapshot(ctx, demand)
	if recheck {
		switch demand {
		case Process:
			if s.options.ProcessInventory {
				if files, assessed := declareCapability(ctx, s.broker, CapabilityProcessFiles, processinventory.Probe); assessed {
					s.updateCapability(snapshot, files)
				}
			}
			cut, err := processes(ctx, s.broker, 1000, false, true)
			if ctx.Err() == nil {
				if err != nil && s.selection != nil {
					s.selection.clear()
				}
				s.updateCapability(snapshot, capabilityOutcome(CapabilityProcessList, cut.partial || cut.truncated, err))
			}
		case Disk:
			batch, err := s.broker.Call(ctx, &v1.Request{Probe: diskIOProbe, Limit: maxIODevices, RequireFresh: true})
			if err == nil && (!sampleSource(batch).valid(s.broker.InstanceID(), batch) ||
				batch.GetKind() != v1.EventKind_SNAPSHOT_START) {
				err = errCut
			}
			if ctx.Err() == nil {
				s.updateCapability(snapshot, diskCapability(batch, err))
				if io, ok := s.collector.(*ioSampler); ok && err != nil {
					io.usable, io.devices = false, io.devices[:0]
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(snapshot)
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

const diskIOProbe = "host.disks"

func diskCapability(batch *v1.Batch, err error) OperationCapability {
	return capabilityOutcome(CapabilityDiskIO, batch.GetMetadata().GetPartial() ||
		batch.GetSyncState() == v1.SyncState_PARTIAL || batch.GetNextCursor() != "", err)
}
