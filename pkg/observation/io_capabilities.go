package observation

import (
	"context"
	"sort"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
)

const (
	diskIOProbe    = "host.disks"
	networkIOProbe = "network.interfaces"
)

type ioOperation struct {
	probe string
	id    CapabilityID
}

// ioOperations returns the counter operation and its device-details operation for demand.
func ioOperations(demand Demand) (ioOperation, ioOperation) {
	if demand == Network {
		return ioOperation{
			networkIOProbe,
			CapabilityNetworkIO,
		}, ioOperation{
			devicedetails.NetworkProbe,
			CapabilityNetworkMetadata,
		}
	}
	return ioOperation{diskIOProbe, CapabilityDiskIO}, ioOperation{devicedetails.DiskProbe, CapabilityDiskMetadata}
}

func (o ioOperation) counterRequest(fresh bool) *v1.Request {
	request := &v1.Request{Probe: o.probe, Limit: maxIODevices, RequireFresh: fresh}
	if o.id == CapabilityNetworkIO {
		request.Fields = []string{devicedetails.NetworkCountersField}
	}
	return request
}

func (s *Sampler) ioCapabilitySnapshot(ctx context.Context, demand Demand) *CapabilitySnapshot {
	slot := &s.diskCapabilities
	if demand == Network {
		slot = &s.networkCapabilities
	}
	if *slot != nil {
		return *slot
	}
	base, details := ioOperations(demand)
	entries, _ := declareCapabilities(ctx, s.broker, base.probe, base.id)
	if s.options.DeviceDetails {
		metadata, _ := declareCapabilities(ctx, s.broker, details.probe, details.id)
		entries = append(entries, metadata...)
	}
	snapshot := s.newCapabilitySnapshot(entries)
	if ctx.Err() == nil {
		*slot = snapshot
	}
	return snapshot
}

func (s *Sampler) recheckIOCapabilities(ctx context.Context, demand Demand, snapshot *CapabilitySnapshot) error {
	base, details := ioOperations(demand)
	active, _ := s.collector.(*ioSampler)
	read := ioSampler{demand: demand}
	if err := s.recheckIOCounters(ctx, snapshot, base, active, &read); err != nil {
		return err
	}
	if !read.usable || len(read.devices) == 0 {
		// No device lifetime remains to bind details to. Preserve independent
		// non-availability evidence, such as policy denial.
		s.unassessIODetails(snapshot, details.id)
		return nil
	}
	if !s.options.DeviceDetails {
		return nil
	}
	return s.recheckIODetails(ctx, demand, snapshot, active, &read)
}

// recheckIOCounters reads one fresh counter cut into read and publishes its evidence.
// It reuses only the identity chain of the active sampler, never its rate baseline.
func (s *Sampler) recheckIOCounters(
	ctx context.Context, snapshot *CapabilitySnapshot, base ioOperation, active, read *ioSampler,
) error {
	if active != nil {
		// Reuse only the identity chain; do not advance the live rate baseline.
		read.source, read.clock, read.devices, read.sequence = active.source, active.clock, active.devices, active.sequence
	}
	batch, err := s.broker.Call(ctx, base.counterRequest(true))
	var frame ioFrame
	if err == nil {
		frame, err = read.project(s.broker.InstanceID(), batch, maxIORows)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && !recoverableObservationError(err) {
		return err
	}
	counters := capabilityOutcome(base.id, frame.counterPartial, err)
	s.updateCapability(snapshot, &counters)
	if active != nil {
		active.retainRecheckedDevices(read, snapshot)
	}
	return nil
}

// unassessIODetails withdraws available or degraded detail evidence that no device lifetime can back.
func (s *Sampler) unassessIODetails(snapshot *CapabilitySnapshot, id CapabilityID) {
	for _, entry := range snapshot.Entries {
		if entry.ID == id &&
			(entry.Availability == CapabilityAvailable || entry.Availability == CapabilityDegraded) {
			unassessed := capability(id, CapabilityUnknown, CapabilityNotAssessed)
			s.updateCapability(snapshot, &unassessed)
			return
		}
	}
}

// recheckIODetails reads fresh device details for the rechecked devices and publishes their evidence.
func (s *Sampler) recheckIODetails(
	ctx context.Context, demand Demand, snapshot *CapabilitySnapshot, active, read *ioSampler,
) error {
	var enrichment *ioEnrichment
	if active != nil {
		enrichment = active.details
		// The previous request may still hold the native slot. Drain it before
		// issuing this refresh, and never publish its superseded payload.
		if err := enrichment.drain(ctx); err != nil {
			return err
		}
	}
	now := time.Now()
	cut := readIODetails(ctx, s.broker, demand, &read.source, read.detailIDs(), read.clock.end)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.refreshIOMetadata(snapshot, &cut.evidence)
	if enrichment != nil {
		enrichment.adoptRechecked(active, read, &cut, now)
	}
	return nil
}

// drain waits for an in-flight metadata request and discards its payload.
func (e *ioEnrichment) drain(ctx context.Context) error {
	if e.pending == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-e.pending:
		e.pending = nil
		return nil
	}
}

// adoptRechecked caches a rechecked details cut. Recheck can assess newly
// observed devices, but it cannot attach their payload to a lifetime before
// the next sampled credit.
func (e *ioEnrichment) adoptRechecked(active, read *ioSampler, cut *ioDetailCut, now time.Time) {
	for i := range read.devices {
		if _, kept := searchIOPoints(active.devices, read.devices[i].key); !kept {
			delete(cut.byID, read.devices[i].id)
		}
	}
	cut.source, cut.fence, cut.expires = read.source, e.fence, now.Add(ioDetailsLifetime)
	e.cached, e.next = *cut, now.Add(ioDetailsRefresh)
}

// A fresh explicit read supersedes old detail payload even if its verdict did
// not change. Normal credits still advance only when evidence changes.
func (s *Sampler) refreshIOMetadata(snapshot *CapabilitySnapshot, evidence *OperationCapability) {
	for i := range snapshot.Entries {
		if snapshot.Entries[i].ID == evidence.ID {
			refreshed := *evidence
			refreshed.Revision = s.broker.NextObservationRevision()
			snapshot.Entries[i], snapshot.Revision = refreshed, refreshed.Revision
			return
		}
	}
}

// searchIOPoints finds key in points, which are ordered by key.
func searchIOPoints(points []ioPoint, key ioKey) (int, bool) {
	i := sort.Search(len(points), func(i int) bool { return points[i].key.compare(key) >= 0 })
	return i, i < len(points) && points[i].key.compare(key) == 0
}

func (s *ioSampler) retainRecheckedDevices(read *ioSampler, snapshot *CapabilitySnapshot) {
	prior := s.devices
	s.devices = prior[:0]
	if read.usable {
		checked := read.devices
		for i := range prior {
			old := &prior[i]
			for len(checked) > 0 && checked[0].key.compare(old.key) < 0 {
				checked = checked[1:]
			}
			if len(checked) > 0 && checked[0].key == old.key && checked[0].id == old.id {
				old.known = old.known && checked[0].known
				s.devices = append(s.devices, *old)
			}
		}
	}
	if len(s.devices) == 0 {
		s.usable = false
		s.clearDetails(snapshot, s.sequence+1)
		if s.details != nil {
			s.details.next = time.Time{}
		}
	}
}
