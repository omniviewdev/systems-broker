package observation_test

import (
	"errors"
	"math"
	"net"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/observation"
)

const statusOK = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK

type groupCounters struct {
	id                         uint64
	usage, throttled, periods  uint64
	throttledPeriods, oomKills uint64
	pgfault, stall, readBytes  uint64
}

func testGroup(c groupCounters) *v1.ResourceGroup {
	line := func(total uint64) *v1.PressureLine { return &v1.PressureLine{TotalUs: total} }
	return &v1.ResourceGroup{
		Ref: &v1.ResourceGroupRef{HostId: "host", BootId: "boot", Namespace: "cgroup:[1]", Path: "qemu.slice/100.scope",
			ObjectId: c.id},
		Cpu: &v1.ResourceGroupCPU{
			StatStatus: statusOK, UsageUsec: new(c.usage), UserUsec: new(c.usage), SystemUsec: new(uint64(0)),
			ThrottlingStatus: statusOK, NrPeriods: new(c.periods), NrThrottled: new(c.throttledPeriods),
			ThrottledUsec: new(c.throttled),
		},
		Memory: &v1.ResourceGroupMemory{
			StatStatus: statusOK, Stat: &v1.ResourceGroupMemoryStat{Pgfault: new(c.pgfault)},
			EventsStatus: statusOK, Events: &v1.ResourceGroupMemoryEvents{OomKill: new(c.oomKills)},
		},
		Pressure: &v1.ResourceGroupPressure{CpuStatus: statusOK, Cpu: &v1.Pressure{Some: line(c.stall)}},
		Io: &v1.ResourceGroupIO{Status: statusOK, Devices: []*v1.ResourceGroupIODevice{
			{Major: 8, Minor: 0, ReadBytes: new(c.readBytes)},
			{Major: 253, Minor: 0, ReadBytes: new(c.readBytes * 2)},
		}},
	}
}

func testSample(start time.Duration, groups ...*v1.ResourceGroup) *observation.ResourceGroupSample {
	for _, group := range groups {
		if group.ReadStartMonotonicNs == nil {
			readWindow(group, start, time.Millisecond)
		}
	}
	return &observation.ResourceGroupSample{
		Instance: "instance", HostID: "host", BootID: "boot", Namespace: "cgroup:[1]",
		CaptureStartNs: uint64(start), CaptureEndNs: uint64(start + time.Millisecond), Complete: true, Groups: groups,
	}
}

// readWindow sets the times directly before and after a group's counter reads.
func readWindow(group *v1.ResourceGroup, start, length time.Duration) *v1.ResourceGroup {
	group.ReadStartMonotonicNs, group.ReadEndMonotonicNs = new(uint64(start)), new(uint64(start+length))
	return group
}

func near(value *float64, want float64) bool {
	return value != nil && math.Abs(*value-want) < 1e-9
}

func TestResourceGroupRatesUseOnlyOneLifetime(t *testing.T) {
	t.Parallel()
	before := testSample(time.Second,
		testGroup(groupCounters{id: 10, usage: 1_000_000, periods: 10, pgfault: 100, readBytes: 1000}),
		testGroup(groupCounters{id: 12, usage: 9_000_000}),
		testGroup(groupCounters{id: 13, usage: 5_000_000, readBytes: 500}))
	replacement := testGroup(groupCounters{id: 11, usage: 1})
	reset := testGroup(groupCounters{id: 13, usage: 10, readBytes: 900})
	reset.GetIo().Devices = append(
		reset.GetIo().GetDevices(),
		&v1.ResourceGroupIODevice{Major: 259, ReadBytes: new(uint64(5))},
	)
	after := testSample(2*time.Second,
		// Throttled time is summed over CPUs: 3.7 s in 1 s is valid with several CPUs.
		testGroup(groupCounters{id: 10, usage: 1_500_000, throttled: 3_700_000, periods: 20, throttledPeriods: 5,
			oomKills: 1, pgfault: 300, stall: 250_000, readBytes: 3000}),
		replacement, reset)
	rates := observation.ResourceGroupRates(before, after, time.Second)
	if len(rates) != 3 {
		t.Fatalf("one rate entry per current group: %v", rates)
	}
	steady := rates[0]
	if steady.ObjectID != 10 || steady.Elapsed != time.Second || !near(steady.CPUCores, 0.5) ||
		!near(steady.ThrottledRunQueueSeconds, 3.7) || !near(steady.ThrottledPeriodRatio, 0.5) ||
		!near(steady.PageFaultsPerSecond, 200) || steady.OOMKills == nil || *steady.OOMKills != 1 ||
		!near(steady.CPUSomeStall, 0.25) || steady.CPUFullStall != nil || len(steady.IO) != 2 ||
		!near(steady.IO[0].ReadBytesPerSecond, 2000) || !near(steady.IO[1].ReadBytesPerSecond, 4000) ||
		steady.IO[0].WriteBytesPerSecond != nil {
		t.Fatalf("steady group: %+v", steady)
	}
	if fresh := rates[1]; fresh.ObjectID != 11 || fresh.Elapsed != 0 || fresh.CPUCores != nil {
		t.Fatalf("a replaced group with a new object ID has no baseline: %+v", fresh)
	}
	if restarted := rates[2]; restarted.CPUCores != nil || !near(restarted.ThrottledRunQueueSeconds, 0) ||
		len(restarted.IO) != 2 || !near(restarted.IO[0].ReadBytesPerSecond, 400) {
		t.Fatalf("a decreased counter has no rate; unchanged counters stay a known zero: %+v", restarted)
	}
}

func TestResourceGroupRatesRefuseGapsAndOtherSources(t *testing.T) {
	t.Parallel()
	group := func(usage uint64) *v1.ResourceGroup { return testGroup(groupCounters{id: 10, usage: usage}) }
	before := testSample(time.Second, group(0))
	for name, after := range map[string]*observation.ResourceGroupSample{
		"gap":          testSample(7*time.Second, group(1000)),
		"same capture": testSample(time.Second, group(1000)),
		"reversed":     testSample(time.Second/2, group(1000)),
	} {
		if rates := observation.ResourceGroupRates(before, after, time.Second); rates[0].CPUCores != nil {
			t.Fatalf("%s produced a rate: %+v", name, rates[0])
		}
	}
	other := testSample(2*time.Second, group(1000))
	other.Instance = "restarted"
	if rates := observation.ResourceGroupRates(before, other, time.Second); rates[0].CPUCores != nil {
		t.Fatalf("a new broker instance produced a rate: %+v", rates[0])
	}
	unavailable := testSample(2*time.Second, group(1000))
	unavailable.Groups[0].GetCpu().StatStatus = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_PERMISSION_DENIED
	if rates := observation.ResourceGroupRates(before, unavailable, time.Second); rates[0].CPUCores != nil {
		t.Fatalf("a denied counter produced a rate: %+v", rates[0])
	}
	if observation.ResourceGroupRates(nil, nil, time.Second) != nil {
		t.Fatal("no current sample has no rates")
	}
	if rates := observation.ResourceGroupRates(nil, before, time.Second); rates[0].Elapsed != 0 {
		t.Fatal("first sample has no rates")
	}
}

func TestResourceGroupRatesUseEachGroupsReadWindow(t *testing.T) {
	t.Parallel()
	group := func(id, usage uint64) *v1.ResourceGroup { return testGroup(groupCounters{id: id, usage: usage}) }
	// Both captures take 800 ms of a 2 s cadence (40%). Each group is read in 1 ms
	// at its own offset, so its own interval stays exactly 2 s.
	early, late := time.Second, 1800*time.Millisecond
	before := testSample(time.Second,
		readWindow(group(1, 0), early, time.Millisecond), readWindow(group(2, 0), late, time.Millisecond),
		readWindow(group(3, 0), late, time.Millisecond))
	before.CaptureEndNs = before.CaptureStartNs + uint64(800*time.Millisecond)
	after := testSample(3*time.Second,
		readWindow(group(1, 1_000_000), early+2*time.Second, time.Millisecond),
		readWindow(group(2, 3_000_000), late+2*time.Second, time.Millisecond),
		// This group's own reads took 500 ms: its timing error bound is 250 ms, above 10% of 2 s.
		readWindow(group(3, 1_000_000), late+2*time.Second-500*time.Millisecond, 500*time.Millisecond))
	after.CaptureEndNs = after.CaptureStartNs + uint64(800*time.Millisecond)
	rates := observation.ResourceGroupRates(before, after, 2*time.Second)
	if !near(rates[0].CPUCores, 0.5) || !near(rates[1].CPUCores, 1.5) || rates[0].Elapsed != 2*time.Second ||
		rates[0].ElapsedError != time.Millisecond {
		t.Fatalf("a long capture with short group reads must give exact rates: %+v %+v", rates[0], rates[1])
	}
	if rates[2].CPUCores != nil || rates[2].Elapsed != 0 {
		t.Fatalf("a slowly read group must lose only its own rate: %+v", rates[2])
	}
	withoutTimes := testSample(5*time.Second, group(1, 2_000_000))
	withoutTimes.Groups[0].ReadStartMonotonicNs = nil
	if rates = observation.ResourceGroupRates(after, withoutTimes, 2*time.Second); rates[0].CPUCores != nil {
		t.Fatalf("a group without a read window has no rate: %+v", rates[0])
	}
}

func TestReadResourceGroupsFromBrokerWithoutTheProbe(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// A broker that predates resource groups registers no such probe.
	engine, err := brokerruntime.New(ctx, &brokerruntime.Options{})
	if err != nil {
		t.Fatal(err)
	}
	server, conn := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = protocol.Serve(ctx, server, protocol.Options{InstanceID: engine.InstanceID()}, engine.Handle)
	}()
	broker, err := client.Dial(ctx, conn, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = broker.Close()
		_ = server.Close()
		<-done
		_ = engine.Close()
	})
	selection := &v1.ResourceGroupSelection{Roots: []string{"lxc"}, Depth: 1, MaxGroups: 16}
	_, err = observation.ReadResourceGroups(ctx, broker, selection, observation.ResourceGroupCPU)
	if status, ok := errors.AsType[*client.Error](err); !ok || status.Code != v1.Code_UNSUPPORTED {
		t.Fatalf("an old broker must report resource groups as unsupported: %v", err)
	}
}
