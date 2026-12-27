package observation

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	ioDetailsRefresh = 15 * time.Second
	// A detail cut stays usable for two refresh periods before it must be fetched again.
	ioDetailsLifetime     = 2 * ioDetailsRefresh
	maxIORows             = 1000
	ioDetailsTimeout      = 3 * time.Second
	maxIOVolumesPerDevice = 8
	maxIOVolumes          = 512 // Even worst-case escaping of every path fits maxFrameBytes.
	maxIOMountBytes       = 256
)

type ioDeviceDetails struct {
	Kind     string     `json:"kind,omitempty"`
	Location string     `json:"location,omitempty"`
	Medium   string     `json:"medium,omitempty"`
	Volumes  []ioVolume `json:"volumes,omitempty"`
	Virtual  bool       `json:"virtual,omitempty"`
	link     networkLinkMetadata
}

type ioVolume struct {
	Mount          string  `json:"mount"`
	AvailableBytes *uint64 `json:"availableBytes"`
	TotalBytes     *uint64 `json:"totalBytes"`
}

// The stream owns all state except the immutable request and reply of its one
// in-flight metadata RPC. A metadata request never gates a counter credit.
type ioEnrichment struct {
	workers *sync.WaitGroup
	pending <-chan ioDetailCut
	next    time.Time
	fence   int64
	cached  ioDetailCut
}

type ioDetailCut struct {
	source   hostSource
	fence    int64
	expires  time.Time
	byID     map[string]*ioDeviceDetails
	evidence OperationCapability
}

func (s *ioSampler) detailIDs() map[ioKey]string {
	ids := make(map[ioKey]string, len(s.devices))
	for i := range s.devices {
		ids[s.devices[i].key] = s.devices[i].id
	}
	return ids
}

func (e *ioEnrichment) discard(sequence int64) OperationCapability {
	e.fence = sequence
	id := e.cached.evidence.ID
	e.cached = ioDetailCut{}
	if id == "" {
		return OperationCapability{}
	}
	return capability(id, CapabilityUnknown, CapabilityNotAssessed)
}

func (s *ioSampler) clearDetails(snapshot *CapabilitySnapshot, sequence int64) {
	if s.details != nil {
		if evidence := s.details.discard(sequence); evidence.ID != "" && snapshot != nil {
			s.owner.updateCapability(snapshot, &evidence)
		}
	}
}

func (e *ioEnrichment) add(ctx context.Context, s *ioSampler, f *ioFrame, now time.Time) OperationCapability {
	var evidence OperationCapability
	live := s.usable && len(s.devices) != 0
	if !live {
		// An incomplete cut cannot prove continuity, even when the rate
		// sampler keeps the displayed ID.
		evidence = e.discard(f.Sequence)
	}
	e.adoptPending(s)
	if !live {
		return evidence
	}
	evidence = e.attachCached(f, now)
	if e.pending != nil || now.Before(e.next) || ctx.Err() != nil {
		return evidence
	}
	e.startRefresh(ctx, s, now)
	return evidence
}

// adoptPending takes a finished metadata request, unless the stream moved on since it began.
func (e *ioEnrichment) adoptPending(s *ioSampler) {
	select {
	case cut := <-e.pending:
		e.pending = nil
		if cut.fence == e.fence && cut.source == s.source {
			e.cached = cut
		}
	default:
	}
}

// attachCached attaches the unexpired cut's details to the frame and returns its evidence.
// An expired cut is dropped and its operation becomes unassessed.
func (e *ioEnrichment) attachCached(f *ioFrame, now time.Time) OperationCapability {
	if !now.Before(e.cached.expires) {
		id := e.cached.evidence.ID
		if id == "" {
			return OperationCapability{}
		}
		e.cached = ioDetailCut{}
		return capability(id, CapabilityUnknown, CapabilityNotAssessed)
	}
	evidence := e.cached.evidence
	matches := 0
	for i := range f.Devices {
		device := &f.Devices[i]
		if details := e.cached.byID[device.ID]; details != nil {
			matches++
			device.Health = details.link.attach(device.Health)
			if details.Kind != "" {
				device.Details = details
			}
		}
	}
	if evidence.Availability == CapabilityAvailable && matches < len(f.Devices) {
		evidence = capability(evidence.ID, CapabilityDegraded, CapabilityPartial)
	}
	return evidence
}

// startRefresh requests fresh metadata in the background. The result is
// delivered through e.pending and never gates a counter credit.
func (e *ioEnrichment) startRefresh(ctx context.Context, s *ioSampler, now time.Time) {
	e.next = now.Add(ioDetailsRefresh)
	ids := s.detailIDs()
	cut := ioDetailCut{source: s.source, fence: e.fence, expires: now.Add(ioDetailsLifetime)}
	client, demand, after := s.client, s.demand, s.clock.end
	done := make(chan ioDetailCut, 1)
	e.pending = done
	e.workers.Go(func() {
		result := readIODetails(ctx, client, demand, &cut.source, ids, after)
		result.source, result.fence, result.expires = cut.source, cut.fence, cut.expires
		done <- result
	})
}

func readIODetails(
	ctx context.Context,
	c ioMetricsClient,
	demand Demand,
	route *hostSource,
	ids map[ioKey]string,
	after uint64,
) ioDetailCut {
	_, operation := ioOperations(demand)
	ctx, cancel := context.WithTimeout(ctx, ioDetailsTimeout)
	defer cancel()
	b, err := c.Call(ctx, &v1.Request{Probe: operation.probe})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return ioDetailCut{evidence: capabilityOutcome(operation.id, false, err)}
	}
	m := b.GetMetadata()
	window := capture(b)
	if b.GetKind() != v1.EventKind_SNAPSHOT_START || b.GetInstanceId() != route.instance || source(m) != route.target ||
		m.GetSource() != operation.probe || b.GetLost() != 0 || b.GetNextCursor() != "" || len(b.GetRecords()) > maxIODevices ||
		(b.GetSyncState() != v1.SyncState_SYNCHRONIZED && b.GetSyncState() != v1.SyncState_PARTIAL) ||
		m.GetObservedUnixNano() <= 0 || window.start == 0 || window.start < after {
		return ioDetailCut{evidence: capabilityOutcome(operation.id, false, errCut)}
	}
	byID, partial, err := projectIODetails(b.GetRecords(), demand, ids)
	partial = partial || m.GetPartial() || b.GetSyncState() == v1.SyncState_PARTIAL ||
		(m.EnumerationComplete != nil && !m.GetEnumerationComplete())
	return ioDetailCut{byID: byID, evidence: capabilityOutcome(operation.id, partial, err)}
}

func projectIODetails(
	records []*v1.Record,
	demand Demand,
	ids map[ioKey]string,
) (map[string]*ioDeviceDetails, bool, error) {
	var out map[string]*ioDeviceDetails
	var partial bool
	remaining := maxIOVolumes
	for _, row := range records {
		var key ioKey
		var details *ioDeviceDetails
		if demand == Disk {
			disk := row.GetDiskDetails()
			key.name = disk.GetName()
			if ids[key] == "" || row.GetId() != key.name {
				continue
			}
			details = projectDiskDetails(disk, remaining)
			partial = partial || len(details.Volumes) != len(disk.GetVolumes())
			remaining -= len(details.Volumes)
		} else {
			link := row.GetInterfaceDetails()
			key = ioKey{index: link.GetIndex(), name: link.GetName()}
			if ids[key] == "" || row.GetId() != strconv.FormatUint(uint64(key.index), 10) {
				continue
			}
			// An unclassified link can still carry verified link attributes.
			details = &ioDeviceDetails{Kind: ioInterfaceKind(link.GetKind()), link: readNetworkLinkMetadata(link)}
			partial = partial || details.Kind == ""
		}
		id := ids[key]
		if out[id] != nil {
			return nil, false, errCut // A duplicated match does not prove the observation.
		}
		if out == nil {
			out = make(map[string]*ioDeviceDetails)
		}
		out[id] = details
	}
	return out, partial || len(out) != len(ids), nil
}

func projectDiskDetails(disk *v1.DiskDetails, remaining int) *ioDeviceDetails {
	out := &ioDeviceDetails{Kind: "disk", Virtual: disk.GetVirtualDevice()}
	if !out.Virtual {
		switch disk.GetLocation() {
		case v1.DiskLocation_DISK_LOCATION_INTERNAL:
			out.Location = "internal"
		case v1.DiskLocation_DISK_LOCATION_EXTERNAL:
			out.Location = "external"
		case v1.DiskLocation_DISK_LOCATION_UNSPECIFIED:
		}
		switch disk.GetMedium() {
		case v1.DiskMedium_DISK_MEDIUM_SSD:
			out.Medium = "ssd"
		case v1.DiskMedium_DISK_MEDIUM_HDD:
			out.Medium = "hdd"
		case v1.DiskMedium_DISK_MEDIUM_UNSPECIFIED:
		}
	}
	limit := min(remaining, maxIOVolumesPerDevice)
	for _, volume := range disk.GetVolumes()[:min(len(disk.GetVolumes()), maxIOVolumesPerDevice)] {
		if len(out.Volumes) == limit {
			break
		}
		mount := volume.GetMount()
		if !validIOMount(mount) || duplicateIOMount(out.Volumes, mount) {
			continue
		}
		available, total := volume.AvailableBytes, volume.TotalBytes
		if available != nil && total != nil && *available > *total {
			available, total = nil, nil
		}
		out.Volumes = append(out.Volumes, ioVolume{mount, safeIOCapacity(available), safeIOCapacity(total)})
	}
	return out
}

func duplicateIOMount(volumes []ioVolume, mount string) bool {
	for _, volume := range volumes {
		if volume.Mount == mount {
			return true
		}
	}
	return false
}

func validIOMount(mount string) bool {
	return len(mount) <= maxIOMountBytes && strings.HasPrefix(mount, "/") && utf8.ValidString(mount) &&
		strings.IndexFunc(
			mount,
			func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) },
		) < 0
}

func safeIOCapacity(bytes *uint64) *uint64 {
	if bytes != nil && *bytes > maxSafeInt {
		return nil
	}
	return bytes
}

func ioInterfaceKind(kind v1.InterfaceKind) string {
	switch kind {
	case v1.InterfaceKind_INTERFACE_KIND_WIFI:
		return "wifi"
	case v1.InterfaceKind_INTERFACE_KIND_ETHERNET:
		return "ethernet"
	case v1.InterfaceKind_INTERFACE_KIND_LOOPBACK:
		return "loopback"
	case v1.InterfaceKind_INTERFACE_KIND_BRIDGE:
		return "bridge"
	case v1.InterfaceKind_INTERFACE_KIND_TUNNEL:
		return "tunnel"
	case v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED:
	}
	return ""
}
