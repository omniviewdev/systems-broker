package observation

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	ioDetailsRefresh      = 15 * time.Second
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
	source  hostSource
	fence   int64
	expires time.Time
	byID    map[string]*ioDeviceDetails
}

func (e *ioEnrichment) add(ctx context.Context, s *ioSampler, f *ioFrame, now time.Time) {
	if !s.usable {
		// A stale or incomplete rate cut cannot prove continuity. Do not carry
		// details over it even if the rate sampler preserves a displayed ID.
		e.fence = f.Sequence
		e.cached = ioDetailCut{}
	}
	select {
	case cut := <-e.pending:
		e.pending = nil
		if cut.fence == e.fence && cut.source == s.source {
			e.cached = cut
		}
	default:
	}
	if !s.usable || len(s.devices) == 0 {
		return
	}
	if now.Before(e.cached.expires) {
		for i := range f.Devices {
			f.Devices[i].Details = e.cached.byID[f.Devices[i].ID]
		}
	} else {
		e.cached = ioDetailCut{}
	}
	if e.pending != nil || now.Before(e.next) || ctx.Err() != nil {
		return
	}
	e.next = now.Add(ioDetailsRefresh)
	ids := make(map[ioKey]string, len(s.devices))
	for _, device := range s.devices {
		ids[device.key] = device.id
	}
	cut := ioDetailCut{source: s.source, fence: e.fence, expires: now.Add(2 * ioDetailsRefresh)}
	client, demand, after := s.client, s.demand, s.clock.end
	done := make(chan ioDetailCut, 1)
	e.pending = done
	e.workers.Go(func() {
		cut.byID = readIODetails(ctx, client, demand, cut.source, ids, after)
		done <- cut
	})
}

func readIODetails(ctx context.Context, c ioMetricsClient, demand Demand, route hostSource, ids map[ioKey]string, after uint64) map[string]*ioDeviceDetails {
	probe := "host.disk-details"
	if demand == Network {
		probe = "network.interface-details"
	}
	ctx, cancel := context.WithTimeout(ctx, ioDetailsTimeout)
	defer cancel()
	b, err := c.Call(ctx, &v1.Request{Probe: probe})
	if err != nil || ctx.Err() != nil {
		return nil
	}
	m := b.GetMetadata()
	window := capture(b)
	if b.GetKind() != v1.EventKind_SNAPSHOT_START || b.GetInstanceId() != route.instance || source(m) != route.target ||
		m.GetSource() != probe || b.GetLost() != 0 || b.GetNextCursor() != "" || len(b.GetRecords()) > maxIODevices ||
		(b.GetSyncState() != v1.SyncState_SYNCHRONIZED && b.GetSyncState() != v1.SyncState_PARTIAL) ||
		m.GetObservedUnixNano() <= 0 || window.start == 0 || window.start < after {
		return nil
	}
	return projectIODetails(b.GetRecords(), demand, ids)
}

func projectIODetails(records []*v1.Record, demand Demand, ids map[ioKey]string) map[string]*ioDeviceDetails {
	var out map[string]*ioDeviceDetails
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
			remaining -= len(details.Volumes)
		} else {
			link := row.GetInterfaceDetails()
			key = ioKey{index: link.GetIndex(), name: link.GetName()}
			if ids[key] == "" {
				continue
			}
			kind := ioInterfaceKind(link.GetKind())
			if kind == "" {
				continue
			}
			details = &ioDeviceDetails{Kind: kind}
		}
		id := ids[key]
		if out[id] != nil {
			return nil // A duplicated match does not prove which observation to display.
		}
		if out == nil {
			out = make(map[string]*ioDeviceDetails)
		}
		out[id] = details
	}
	return out
}

func projectDiskDetails(disk *v1.DiskDetails, remaining int) *ioDeviceDetails {
	out := &ioDeviceDetails{Kind: "disk", Virtual: disk.GetVirtualDevice()}
	if !out.Virtual {
		switch disk.GetLocation() {
		case v1.DiskLocation_DISK_LOCATION_INTERNAL:
			out.Location = "internal"
		case v1.DiskLocation_DISK_LOCATION_EXTERNAL:
			out.Location = "external"
		}
		switch disk.GetMedium() {
		case v1.DiskMedium_DISK_MEDIUM_SSD:
			out.Medium = "ssd"
		case v1.DiskMedium_DISK_MEDIUM_HDD:
			out.Medium = "hdd"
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
		strings.IndexFunc(mount, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) }) < 0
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
	default:
		return ""
	}
}
