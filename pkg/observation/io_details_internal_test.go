package observation

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type detailFixtureClient func(context.Context, *v1.Request) (*v1.Batch, error)

func (c detailFixtureClient) InstanceID() string { return ioTestInstance }
func (c detailFixtureClient) Call(ctx context.Context, req *v1.Request) (*v1.Batch, error) {
	return c(ctx, req)
}

func detailFixtureBatch(records ...*v1.Record) *v1.Batch {
	observed := time.Now().UnixNano()
	return &v1.Batch{
		InstanceId:              ioTestInstance,
		Kind:                    v1.EventKind_SNAPSHOT_START,
		CollectionStartUnixNano: observed,
		CollectionEndUnixNano:   observed,
		CollectionStartMonotonicNs: uint64(
			time.Minute,
		),
		CollectionEndMonotonicNs: uint64(time.Minute + time.Millisecond),
		Metadata: &v1.Metadata{HostId: "private-machine", BootId: "private-boot", Namespace: "host",
			Source: "network.interface-details", ObservedUnixNano: observed},
		Records: records,
	}
}

func interfaceDetailFixture(index uint32, name string, kind v1.InterfaceKind) *v1.Record {
	return &v1.Record{Id: strconv.FormatUint(uint64(index), 10), Value: &v1.Record_InterfaceDetails{
		InterfaceDetails: &v1.InterfaceDetails{Index: index, Name: name, Kind: kind},
	}}
}

func diskDetailFixture(d *v1.DiskDetails) *v1.Record {
	return &v1.Record{Id: d.GetName(), Value: &v1.Record_DiskDetails{DiskDetails: d}}
}

func TestIODetailsDoNotBlockRatesOrCrossDeviceLifetime(t *testing.T) {
	t.Parallel()
	var workers sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); workers.Wait() })
	started := make(chan *v1.Request, 1)
	release := make(chan struct{})
	s := &ioSampler{
		demand: Network,
		client: detailFixtureClient(func(ctx context.Context, req *v1.Request) (*v1.Batch, error) {
			select {
			case started <- req:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
			}
			wifi := interfaceDetailFixture(2, "en0", v1.InterfaceKind_INTERFACE_KIND_WIFI)
			wifi.GetInterfaceDetails().LinkSpeedBitsPerSecond = new(uint64(250_000_000))
			ethernet := interfaceDetailFixture(3, "en1", v1.InterfaceKind_INTERFACE_KIND_ETHERNET)
			ethernet.GetInterfaceDetails().LinkSpeedBitsPerSecond = new(uint64(1_000_000_000))
			return detailFixtureBatch(
				wifi, ethernet,
				interfaceDetailFixture(2, "en9", v1.InterfaceKind_INTERFACE_KIND_BRIDGE),
			), nil
		}),
	}
	cache := ioEnrichment{workers: &workers}
	now := time.Now()
	step := func(offset time.Duration, a, b uint64) ioFrame {
		t.Helper()
		f := projectTestIO(t, s, offset, testInterface(2, "en0", a, a), testInterface(3, "en1", b, b))
		cache.add(ctx, s, &f, now.Add(offset))
		return f
	}
	first := step(0, 100, 100)
	select {
	case req := <-started:
		if req.GetProbe() != "network.interface-details" || req.GetOperation() != v1.Operation_LIST ||
			req.GetLimit() != 0 {
			t.Fatal("metadata did not use the selected broker's separate unary probe")
		}
	case <-time.After(time.Second):
		t.Fatal("initial cut did not request metadata")
	}
	second := step(time.Second, 120, 130)
	requireIORate(t, &second.Devices[0], 20, 20)
	if second.Devices[0].Details != nil || second.Devices[1].Details != nil {
		t.Fatal("unavailable metadata entered the rate frame")
	}
	reset := step(2*time.Second, 1, 140)
	requireIOGap(t, &reset.Devices[0])
	if reset.Devices[0].ID == first.Devices[0].ID {
		t.Fatal("counter reset did not invalidate the old device identity")
	}
	close(release)
	workers.Wait()
	next := step(3*time.Second, 2, 140)
	requireIORate(t, &next.Devices[0], 1, 1)
	requireIORate(t, &next.Devices[1], 0, 0)
	if next.Devices[0].Details != nil || next.Devices[0].Health != nil ||
		next.Devices[1].Details == nil || next.Devices[1].Details.Kind != "ethernet" ||
		next.Devices[1].Health == nil || next.Devices[1].Health.LinkSpeedBitsPerSecond == nil ||
		*next.Devices[1].Health.LinkSpeedBitsPerSecond != 1_000_000_000 {
		t.Fatal("late metadata was lost for the stable device or attached to the replacement")
	}

	const gapAt = 4 * time.Second
	partition := testIOBatch(Network, gapAt,
		testInterface(2, "en0", 2, 2), testInterface(3, "en1", 140, 140))
	partition.SyncState, partition.Metadata.Partial = v1.SyncState_PARTIAL, true
	gap := requireIOFrame(t, s, partition)
	cache.add(ctx, s, &gap, now.Add(gapAt))
	if gap.Devices[1].Details != nil {
		t.Fatal("untrusted cut reused the previous device details")
	}
	after := step(5*time.Second, 3, 140)
	if after.Devices[1].Details != nil {
		t.Fatal("details crossed an untrusted cut with a stable presentation ID")
	}
	select {
	case <-started:
		t.Fatal("metadata refreshed before its interval elapsed")
	default:
	}
	step(ioDetailsRefresh, 4, 140)
	workers.Wait()
	select {
	case <-started:
	default:
		t.Fatal("active credit after the refresh interval did not refresh metadata")
	}
}

// requireRecheckedDisksKeepOnlyVerifiedLifetimes checks the credit after a recheck that did, or did not, still see the second disk.
func requireRecheckedDisksKeepOnlyVerifiedLifetimes(t *testing.T, keepSecond bool, before, after *ioFrame) {
	t.Helper()
	reappeared, second := after.Devices[0], after.Devices[1]
	requireIOGap(t, &reappeared)
	if reappeared.ID == before.Devices[0].ID || !reappeared.Warming || reappeared.Details != nil {
		t.Fatal("a missing disk reused its previous identity or mounts")
	}
	if !keepSecond {
		requireIOGap(t, &second)
		if second.ID == before.Devices[1].ID || second.Details != nil {
			t.Fatal("an empty recheck reused retired disk evidence")
		}
		return
	}
	requireIORate(t, &second, 15, 15)
	if second.ID != before.Devices[1].ID || second.Details == nil || second.Details.Volumes[0].Mount != "/same" {
		t.Fatal("the stable disk lost its mounts or rate baseline")
	}
}

func TestIORecheckRetiresMissingDeviceLifetimes(t *testing.T) {
	t.Parallel()
	for _, keepSecond := range []bool{false, true} {
		t.Run(strconv.FormatBool(keepSecond), func(t *testing.T) {
			t.Parallel()
			active := &ioSampler{demand: Disk}
			before := projectTestIO(t, active, 0, testDisk("disk0", 100, 100), testDisk("disk1", 200, 200))
			now := time.Now()
			old := ioDetailCut{source: active.source, expires: now.Add(ioDetailsRefresh),
				byID: map[string]*ioDeviceDetails{
					before.Devices[0].ID: {Kind: "disk", Volumes: []ioVolume{{Mount: "/retired"}}},
					before.Devices[1].ID: {Kind: "disk", Volumes: []ioVolume{{Mount: "/same"}}},
				},
				evidence: capabilityOutcome(CapabilityDiskMetadata, false, nil)}
			pending := make(chan ioDetailCut, 1)
			pending <- old
			active.details = &ioEnrichment{pending: pending, cached: old, next: now.Add(ioDetailsRefresh)}

			var present []*v1.Record
			if keepSecond {
				present = append(present, testDisk("disk1", 210, 210))
			}
			recheck := &ioSampler{
				demand:   Disk,
				source:   active.source,
				clock:    active.clock,
				devices:  active.devices,
				sequence: active.sequence,
			}
			projectTestIO(t, recheck, time.Second, present...)
			active.retainRecheckedDevices(recheck, nil)

			after := projectTestIO(t, active, 2*time.Second, testDisk("disk0", 130, 130), testDisk("disk1", 230, 230))
			ctx, cancel := context.WithCancel(t.Context())
			cancel() // Deliver the in-flight cut without scheduling another collection.
			active.details.add(ctx, active, &after, now.Add(time.Second))
			requireRecheckedDisksKeepOnlyVerifiedLifetimes(t, keepSecond, &before, &after)
		})
	}
}

func TestIODetailResultRequiresMatchingFreshProvenance(t *testing.T) {
	t.Parallel()
	route := hostSource{
		target:     target{"private-machine", "private-boot", "host"},
		instance:   ioTestInstance,
		generation: "current",
	}
	ids := map[ioKey]string{{index: 2, name: "en0"}: "id"}
	for _, test := range []struct {
		name   string
		change func(*v1.Batch)
		want   bool
	}{
		{"complete", func(*v1.Batch) {}, true},
		{"partial details", func(b *v1.Batch) { b.SyncState, b.Metadata.Partial = v1.SyncState_PARTIAL, true }, true},
		{"wrong instance", func(b *v1.Batch) { b.InstanceId = "another" }, false},
		{"wrong boot", func(b *v1.Batch) { b.Metadata.BootId = "another" }, false},
		{"wrong probe", func(b *v1.Batch) { b.Metadata.Source = "host.disk-details" }, false},
		{"old cut", func(b *v1.Batch) { b.CollectionStartMonotonicNs -= uint64(time.Second) }, false},
		{"paged cut", func(b *v1.Batch) { b.NextCursor = "continuation" }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c := detailFixtureClient(func(context.Context, *v1.Request) (*v1.Batch, error) {
				b := detailFixtureBatch(interfaceDetailFixture(2, "en0", v1.InterfaceKind_INTERFACE_KIND_WIFI))
				test.change(b)
				return b, nil
			})
			cut := readIODetails(t.Context(), c, Network, &route, ids, uint64(time.Minute))
			details := cut.byID["id"]
			if (details != nil) != test.want || (details != nil && details.Kind != "wifi") ||
				(cut.evidence.Availability == CapabilityUnavailable) == test.want {
				t.Fatal("unexpected network details provenance")
			}
		})
	}
}

func TestIODetailsCancelWithStream(t *testing.T) {
	t.Parallel()
	var workers sync.WaitGroup
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	s := &ioSampler{
		demand: Network,
		client: detailFixtureClient(func(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}),
	}
	f := projectTestIO(t, s, 0, testInterface(2, "en0", 10, 10))
	cache := ioEnrichment{workers: &workers}
	cache.add(ctx, s, &f, time.Now())
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("metadata request never started")
	}
	cancel()
	select {
	case cut := <-cache.pending:
		if len(cut.byID) != 0 {
			t.Fatal("canceled metadata request published details")
		}
	case <-time.After(time.Second):
		t.Fatal("metadata request outlived stream cancellation")
	}
	workers.Wait()
}

func TestIODiskDetailsKeepOnlyBoundedMountsAndSafeCapacities(t *testing.T) {
	t.Parallel()
	disk := &v1.DiskDetails{Name: "disk0", Location: v1.DiskLocation_DISK_LOCATION_EXTERNAL,
		Medium: v1.DiskMedium_DISK_MEDIUM_SSD, Volumes: []*v1.DiskVolume{
			{Mount: "/", AvailableBytes: new(uint64(0))},
			{Mount: "/", TotalBytes: new(uint64(300))},
			{Mount: "relative"},
			{Mount: "/bad\u2028name"},
			{Mount: "/format\u200bname"},
			{Mount: "/" + strings.Repeat("é", maxIOMountBytes/2)},
			{Mount: "/unknown", AvailableBytes: new(uint64(10)), TotalBytes: new(uint64(9))},
			{Mount: "/too-large", AvailableBytes: new(uint64(42)), TotalBytes: new(uint64(maxSafeInt + 1))},
		}}
	items, partial, err := projectIODetails(
		[]*v1.Record{diskDetailFixture(disk)},
		Disk,
		map[ioKey]string{{name: "disk0"}: "a"},
	)
	out := items["a"]
	if err != nil || !partial || out == nil || out.Kind != "disk" || out.Location != "external" ||
		out.Medium != "ssd" ||
		len(out.Volumes) != 3 {
		t.Fatal("selected disk did not receive its sanitized metadata")
	}
	data, err := json.Marshal(out)
	if err != nil || !strings.Contains(string(data), `"mount":"/","availableBytes":0,"totalBytes":null`) ||
		!strings.Contains(string(data), `"mount":"/unknown","availableBytes":null,"totalBytes":null`) ||
		!strings.Contains(string(data), `"mount":"/too-large","availableBytes":42,"totalBytes":null`) {
		t.Fatal("unknown or unsafe capacity did not remain distinct from measured zero")
	}
}

func TestIODetailsWorstCasePathsFitFrame(t *testing.T) {
	t.Parallel()
	volumes := make([]*v1.DiskVolume, 0, maxIOVolumesPerDevice)
	for i := range maxIOVolumesPerDevice {
		volumes = append(volumes, &v1.DiskVolume{Mount: "/" + strings.Repeat("&", maxIOMountBytes-2) + strconv.Itoa(i),
			AvailableBytes: new(uint64(maxSafeInt)), TotalBytes: new(uint64(maxSafeInt))})
	}
	ids := make(map[ioKey]string, maxIODevices)
	records := make([]*v1.Record, 0, maxIODevices)
	out := ioFrame{Demand: Disk, Devices: make([]ioDevice, 0, maxIODevices)}
	for i := range maxIODevices {
		name := "disk" + strconv.Itoa(1000000000+i)
		id := (ioKey{name: name}).id(maxSafeInt, i)
		ids[ioKey{name: name}] = id
		records = append(records, diskDetailFixture(&v1.DiskDetails{Name: name, Volumes: volumes}))
		out.Devices = append(out.Devices, ioDevice{ID: id, Name: name})
	}
	byID, partial, err := projectIODetails(records, Disk, ids)
	if err != nil || !partial {
		t.Fatal("mount projection failed to report its output bound")
	}
	total := 0
	for i := range out.Devices {
		details := byID[out.Devices[i].ID]
		if details == nil {
			t.Fatal("mount budget dropped a device's verified kind")
		}
		out.Devices[i].Details = details
		total += len(details.Volumes)
	}
	data, err := json.Marshal(out)
	if err != nil || total != maxIOVolumes || len(data) > maxFrameBytes {
		t.Fatal("worst-case enrichment did not fit the observation frame")
	}
}
