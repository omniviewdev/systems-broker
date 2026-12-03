//nolint:testpackage // Private lifetime, filter, metadata-bound, and allocation invariants require direct fixtures.
package portable

import (
	"context"
	"errors"
	"math"
	"strconv"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestProcessIdentityIncludesEveryLifetimeDimension(t *testing.T) {
	t.Parallel()
	original := &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "native", Pid: 42, StartToken: 123456789}
	identity := resourceid.Process(original)
	if identity != resourceid.Process(proto.Clone(original).(*v1.ProcessRef)) {
		t.Fatal("equal process identities have different record IDs")
	}
	changes := []struct {
		name   string
		change func(*v1.ProcessRef)
	}{
		{name: "host", change: func(ref *v1.ProcessRef) { ref.HostId = "other-host" }},
		{name: "boot", change: func(ref *v1.ProcessRef) { ref.BootId = "other-boot" }},
		{name: "namespace", change: func(ref *v1.ProcessRef) { ref.Namespace = "other-native-namespace" }},
		{name: "pid", change: func(ref *v1.ProcessRef) { ref.Pid++ }},
		{name: "creation", change: func(ref *v1.ProcessRef) { ref.StartToken++ }},
	}
	for _, test := range changes {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ref := proto.Clone(original).(*v1.ProcessRef)
			test.change(ref)
			if identity == resourceid.Process(ref) {
				t.Fatal("identity dimension did not change record ID")
			}
		})
	}
}

func TestResourceIdentitySeparatesComponents(t *testing.T) {
	t.Parallel()
	if resourceid.Hash("test", "a/b", "c") == resourceid.Hash("test", "a", "b/c") {
		t.Fatal("identity separators caused a collision")
	}
}

func TestParentReferenceRejectsReusedParentPID(t *testing.T) {
	t.Parallel()
	identity := nativeIdentity{host: "h", boot: "b", namespace: "n"}
	child := &v1.Process{Ref: processRef(identity, 2, 100), ParentPid: 1}
	newParent := &v1.Process{Ref: processRef(identity, 1, 200)}
	attachParents([]*v1.Record{processRecord(child), processRecord(newParent)})
	if child.GetParent() != nil {
		t.Fatal("newly reused parent PID became an older child's parent")
	}
	oldParent := &v1.Process{Ref: processRef(identity, 1, 50)}
	attachParents([]*v1.Record{processRecord(child), processRecord(oldParent)})
	if !proto.Equal(child.GetParent(), oldParent.GetRef()) {
		t.Fatal("known older parent identity was not attached")
	}
}

func TestSocketFiltersPreserveKnownOwners(t *testing.T) {
	t.Parallel()
	identity := nativeIdentity{host: "h", boot: "b", namespace: "n"}
	socket := &v1.Socket{
		Protocol: "tcp", Family: "ipv4", LocalAddress: "127.0.0.1", LocalPort: 443,
		RemoteAddress: "127.0.0.2", RemotePort: 50000, State: "ESTABLISHED",
		Owners: []*v1.ProcessRef{processRef(identity, 12, 44), processRef(identity, 4, 33)},
	}
	record := socketRecord(identity, socket, "native-cookie")
	if socket.GetOwners()[0].GetPid() != 4 || socket.GetOwnershipComplete() {
		t.Fatal("owners were not ordered or incomplete ownership was overstated")
	}
	if !matches(
		record,
		&v1.Filter{Pid: 12, Port: 443, Protocol: "TCP", State: "established", Address: "127.0.0.2", Namespace: "n"},
		"n",
	) {
		t.Fatal("matching socket was filtered")
	}
	filters := []*v1.Filter{
		{Pid: 99}, {Port: 1}, {Protocol: "udp"}, {Address: "10.0.0.1"}, {State: "LISTEN"}, {Namespace: "other"},
	}
	for _, filter := range filters {
		if matches(record, filter, "n") {
			t.Fatalf("nonmatching socket passed filter: %v", filter)
		}
	}
}

func TestPortableLazyFieldSelection(t *testing.T) {
	t.Parallel()
	if wants(&v1.Request{}, "arguments") || wants(&v1.Request{}, "executable") {
		t.Fatal("sensitive enrichment enabled by default")
	}
	if !wants(&v1.Request{Fields: []string{"arguments"}}, "arguments") {
		t.Fatal("explicit arguments selection ignored")
	}
	if !wants(&v1.Request{Fields: []string{"process.executable"}}, "executable") {
		t.Fatal("qualified executable selection ignored")
	}
}

func TestPortableLimitationsAreBoundedAndReportOverflow(t *testing.T) {
	t.Parallel()
	const (
		metadataLimit    = 32
		extraLimitations = 8
	)
	var notes limitations
	for index := range metadataLimit + extraLimitations {
		notes.add("limitation " + strconv.Itoa(index))
	}
	if len(notes.values) != metadataLimit {
		t.Fatalf("unbounded metadata: %d limitations", len(notes.values))
	}
	if notes.values[metadataLimit-1] != "additional native limitation details omitted by the metadata bound" {
		t.Fatal("metadata overflow went unreported")
	}
	before := len(notes.values)
	notes.add(notes.values[0])
	if len(notes.values) != before {
		t.Fatal("duplicate limitation consumed metadata space")
	}
}

func TestProcessEnrichmentBudgetCountsEmptyArgumentSlots(t *testing.T) {
	t.Parallel()
	const (
		argumentSlots   = 2048
		stringSlotBytes = 16
	)
	entry := &v1.Process{Arguments: make([]string, argumentSlots)}
	if size := processEnrichmentBytes(entry); size < argumentSlots*stringSlotBytes {
		t.Fatalf("empty argument allocation escaped memory accounting: %d", size)
	}
}

func TestNativeCapabilityPreservesPermissionAndBounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		code v1.Code
		want v1.CapabilityStatus
	}{
		{v1.Code_PERMISSION_DENIED, v1.CapabilityStatus_CAP_PERMISSION_DENIED},
		{v1.Code_UNSUPPORTED, v1.CapabilityStatus_UNSUPPORTED_KERNEL},
		{v1.Code_RESOURCE_EXHAUSTED, v1.CapabilityStatus_RESOURCE_LIMIT},
	} {
		t.Run(test.code.String(), func(t *testing.T) {
			t.Parallel()
			if got := capabilityErrorStatus(extension.Status(test.code, "native failure")); got != test.want {
				t.Fatalf("status %v: got %v, want %v", test.code, got, test.want)
			}
		})
	}
}

func TestNativeMetadataSeparatesEnumerationFromFieldVisibility(t *testing.T) {
	t.Parallel()
	complete, incomplete := true, false
	for _, test := range []struct {
		name       string
		complete   *bool
		limitation string
	}{
		{name: "unknown"},
		{name: "unknown with field caveat", limitation: "native CPU fields unavailable"},
		{name: "complete", complete: &complete},
		{name: "complete with field caveat", complete: &complete, limitation: "native CPU fields unavailable"},
		{name: "incomplete", complete: &incomplete, limitation: "native process identity unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const observedUnixNano = 123456789
			identity := nativeIdentity{host: "h", boot: "b", namespace: "n"}
			notes := limitations{enumerationComplete: test.complete}
			if test.limitation != "" {
				notes.add(test.limitation)
			}
			metadata := notes.metadata(identity, "native-fixture", observedUnixNano)
			if metadata.GetHostId() != identity.host || metadata.GetBootId() != identity.boot ||
				metadata.GetNamespace() != identity.namespace || metadata.GetSource() != "native-fixture" ||
				metadata.GetObservedUnixNano() != observedUnixNano {
				t.Fatalf("native metadata identity changed: %v", metadata)
			}
			if metadata.GetPartial() != (test.limitation != "") {
				t.Fatalf("field visibility caveat lost: %v", metadata)
			}
			assertNativeEnumerationComplete(t, metadata, test.complete)
		})
	}
}

func assertNativeEnumerationComplete(t *testing.T, metadata *v1.Metadata, want *bool) {
	t.Helper()
	if want == nil {
		if metadata.EnumerationComplete != nil {
			t.Fatal("unknown enumeration completeness became a claim")
		}
		return
	}
	if metadata.EnumerationComplete == nil || metadata.GetEnumerationComplete() != *want {
		t.Fatalf("enumeration completeness changed with field caveats: %v", metadata)
	}
}

type processCPUFixture struct {
	identity nativeIdentity
	entries  []*v1.Process
	when     time.Duration
	cost     time.Duration
	failure  error
}

func newProcessCPUFixture() (*probe, *processCPUFixture) {
	fixture := &processCPUFixture{
		identity: nativeIdentity{host: "fixture-host", boot: "fixture-boot", namespace: "fixture-namespace"},
		when:     time.Second,
	}
	fixture.entries = []*v1.Process{fixture.process(42), fixture.process(43)}
	p := &probe{id: processProbe, native: fixture.collect}
	p.cpu.sampling.clock = func() time.Duration { return fixture.when }
	return p, fixture
}

func (f *processCPUFixture) process(pid uint32) *v1.Process {
	user, system := uint64(0), uint64(0)
	return &v1.Process{
		Ref: processRef(f.identity, pid, 100), Name: "controlled-native-fixture", State: "sleeping",
		CpuUserNs: &user, CpuSystemNs: &system,
	}
}

func (f *processCPUFixture) collect(
	_ context.Context,
	_ string,
	_ *v1.Request,
	sampling *processSampling,
) (nativeIdentity, []*v1.Record, limitations, error) {
	records := make([]*v1.Record, 0, len(f.entries))
	for _, original := range f.entries {
		entry := proto.Clone(original).(*v1.Process)
		sampling.capture(entry, sampling.now())
		records = append(records, processRecord(entry))
	}
	f.when += f.cost
	return f.identity, records, limitations{}, f.failure
}

func collectProcessCPUFixture(t *testing.T, p *probe, request *v1.Request) *v1.Batch {
	t.Helper()
	batch, err := p.Collect(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func processCPUFixtureEntry(t *testing.T, batch *v1.Batch, pid uint32) *v1.Process {
	t.Helper()
	for _, record := range batch.GetRecords() {
		if entry := record.GetProcess(); entry.GetRef().GetPid() == pid {
			return entry
		}
	}
	t.Fatalf("missing fixture PID %d", pid)
	return nil
}

func TestPortableProcessCPUUsesMonotonicNativeSampleTimes(t *testing.T) {
	t.Parallel()
	p, fixture := newProcessCPUFixture()
	request := &v1.Request{Fields: []string{"cpu_cores"}}
	fixture.cost = 3 * time.Second
	first := collectProcessCPUFixture(t, p, request)
	if processCPUFixtureEntry(t, first, 42).CpuCores != nil || first.GetMetadata().GetPartial() {
		t.Fatal("first sample must be absent without claiming a native failure")
	}
	// CPU counters were read at 1s, not at collection completion (4s). The
	// second read is at 5s, with a different enrichment cost afterward.
	fixture.when += time.Second
	fixture.cost = time.Second
	*fixture.entries[0].CpuUserNs = uint64(6 * time.Second)
	*fixture.entries[0].CpuSystemNs = uint64(4 * time.Second)
	second := collectProcessCPUFixture(t, p, request)
	busy := processCPUFixtureEntry(t, second, 42)
	idle := processCPUFixtureEntry(t, second, 43)
	if busy.CpuCores == nil || busy.GetCpuCores() != 2.5 {
		t.Fatalf("CPU must use monotonic native read instants, with multicore values: %v", busy)
	}
	if idle.CpuCores == nil || idle.GetCpuCores() != 0 {
		t.Fatal("unchanged measured cumulative counters must produce known idle zero")
	}
	frozen := proto.Clone(second)
	fixture.when += time.Second
	collectProcessCPUFixture(t, p, request)
	if !proto.Equal(second, frozen) || processCPUFixtureEntry(t, first, 42).CpuCores != nil {
		t.Fatal("retained sampling history mutated a returned immutable snapshot")
	}
}

func TestPortableProcessCPURequiresSelectionAndSurvivesFilters(t *testing.T) {
	t.Parallel()
	p, fixture := newProcessCPUFixture()
	first := collectProcessCPUFixture(t, p, &v1.Request{
		Fields: []string{"process.cpu_cores"}, Filter: &v1.Filter{Pid: 42},
	})
	if len(first.GetRecords()) != 1 || processCPUFixtureEntry(t, first, 42).CpuCores != nil {
		t.Fatal("initial filtered request must have one unknown CPU baseline")
	}
	fixture.when += time.Second
	*fixture.entries[1].CpuSystemNs = uint64(time.Second)
	second := collectProcessCPUFixture(t, p, &v1.Request{
		Fields: []string{"cpu_cores"}, Filter: &v1.Filter{Pid: 43},
	})
	other := processCPUFixtureEntry(t, second, 43)
	if len(second.GetRecords()) != 1 || other.CpuCores == nil || other.GetCpuCores() != 1 {
		t.Fatal("request filters must not discard native samples for other visible processes")
	}
	fixture.when += time.Second
	byID := collectProcessCPUFixture(t, p, &v1.Request{
		Fields: []string{"cpu_cores"}, Id: second.GetRecords()[0].GetId(),
		Filter: &v1.Filter{Namespace: fixture.identity.namespace, State: "sleeping"},
	})
	if len(byID.GetRecords()) != 1 || processCPUFixtureEntry(t, byID, 43).CpuCores == nil {
		t.Fatal("GET identity, state, and namespace filters must preserve CPU sampling")
	}
}

func TestPortableProcessCPUInspectionDoesNotResetWatchBaseline(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		t.Run(strconv.FormatBool(failed), func(t *testing.T) {
			t.Parallel()
			testProcessCPUInspectionContinuity(t, failed)
		})
	}
}

func testProcessCPUInspectionContinuity(t *testing.T, failed bool) {
	t.Helper()
	p, fixture := newProcessCPUFixture()
	request := &v1.Request{Fields: []string{"cpu_cores"}}
	collectProcessCPUFixture(t, p, request)
	fixture.when += time.Second
	*fixture.entries[0].CpuUserNs = uint64(time.Second)
	collectProcessCPUFixture(t, p, request)
	fixture.when += time.Second / 4
	*fixture.entries[0].CpuUserNs += uint64(time.Second / 4)
	if failed {
		fixture.failure = errors.New("selected detail unavailable")
	}
	detail, err := p.Collect(t.Context(), &v1.Request{
		Operation: v1.Operation_GET, Filter: &v1.Filter{Pid: 42}, Fields: []string{"arguments"},
	})
	if !errors.Is(err, fixture.failure) {
		t.Fatalf("detail error = %v, want %v", err, fixture.failure)
	}
	if !failed && processCPUFixtureEntry(t, detail, 42).CpuCores != nil {
		t.Fatal("unrequested detail must not emit CPU rates")
	}
	fixture.failure = nil
	fixture.when += 3 * time.Second / 4
	*fixture.entries[0].CpuUserNs += uint64(3 * time.Second / 4)
	resumed := processCPUFixtureEntry(t, collectProcessCPUFixture(t, p, request), 42)
	if resumed.CpuCores == nil || resumed.GetCpuCores() != 1 {
		t.Fatal("selected detail erased the watch's compatible CPU baseline")
	}
}

func TestPortableProcessCPUMissingResetAndReusedPID(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*processCPUFixture)
	}{
		{name: "missing user", change: func(f *processCPUFixture) { f.entries[0].CpuUserNs = nil }},
		{name: "missing system", change: func(f *processCPUFixture) { f.entries[0].CpuSystemNs = nil }},
		{name: "user reset", change: func(f *processCPUFixture) {
			*f.entries[0].CpuUserNs = 0
			*f.entries[0].CpuSystemNs = uint64(4 * time.Second)
		}},
		{name: "system reset", change: func(f *processCPUFixture) {
			*f.entries[0].CpuSystemNs = 0
			*f.entries[0].CpuUserNs = uint64(4 * time.Second)
		}},
		{name: "PID reuse", change: func(f *processCPUFixture) { f.entries[0].Ref.StartToken++ }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p, fixture := newProcessCPUFixture()
			request := &v1.Request{Fields: []string{"cpu_cores"}}
			*fixture.entries[0].CpuUserNs = uint64(time.Second)
			*fixture.entries[0].CpuSystemNs = uint64(time.Second)
			collectProcessCPUFixture(t, p, request)
			fixture.when += time.Second
			test.change(fixture)
			gap := collectProcessCPUFixture(t, p, request)
			if processCPUFixtureEntry(t, gap, 42).CpuCores != nil {
				t.Fatal("missing, reset, or reused lifetime produced a false CPU rate")
			}
			missing := fixture.entries[0].CpuUserNs == nil || fixture.entries[0].CpuSystemNs == nil
			if missing {
				user, system := uint64(4*time.Second), uint64(4*time.Second)
				fixture.entries[0].CpuUserNs, fixture.entries[0].CpuSystemNs = &user, &system
			}
			fixture.when += time.Second
			resumed := collectProcessCPUFixture(t, p, request)
			if (processCPUFixtureEntry(t, resumed, 42).CpuCores == nil) != missing {
				t.Fatal(
					"missing counters must establish a fresh baseline; reset counters may resume on the next sample",
				)
			}
			fixture.when += time.Second
			known := collectProcessCPUFixture(t, p, request)
			if processCPUFixtureEntry(t, known, 42).CpuCores == nil {
				t.Fatal("continuous native counters failed to resume after a fresh baseline")
			}
		})
	}
}

func TestPortableProcessCPUQualifiesFullIdentity(t *testing.T) {
	t.Parallel()
	for _, dimension := range []string{
		"host", "boot", "namespace", "pid", "token",
		"missing host", "missing boot", "missing namespace", "missing pid", "missing token",
		"inconsistent namespace",
	} {
		t.Run(dimension, func(t *testing.T) {
			t.Parallel()
			p, fixture := newProcessCPUFixture()
			request := &v1.Request{Fields: []string{"cpu_cores"}}
			collectProcessCPUFixture(t, p, request)
			fixture.when += time.Second
			entry := fixture.entries[0]
			switch dimension {
			case "host":
				fixture.identity.host, entry.Ref.HostId = "new-host", "new-host"
			case "boot":
				fixture.identity.boot, entry.Ref.BootId = "new-boot", "new-boot"
			case "namespace":
				fixture.identity.namespace, entry.Ref.Namespace = "new-namespace", "new-namespace"
			case "pid":
				entry.Ref.Pid += 100
			case "token":
				entry.Ref.StartToken++
			case "missing host":
				fixture.identity.host, entry.Ref.HostId = "", ""
			case "missing boot":
				fixture.identity.boot, entry.Ref.BootId = "", ""
			case "missing namespace":
				fixture.identity.namespace, entry.Ref.Namespace = "", ""
			case "missing pid":
				entry.Ref.Pid = 0
			case "missing token":
				entry.Ref.StartToken = 0
			case "inconsistent namespace":
				entry.Ref.Namespace = "different-native-namespace"
			}
			batch := collectProcessCPUFixture(t, p, request)
			if processCPUFixtureEntry(t, batch, entry.GetRef().GetPid()).CpuCores != nil {
				t.Fatal("CPU rate crossed or fabricated a lifetime identity dimension")
			}
		})
	}
}

func TestPortableProcessCPUClockOrderAndGap(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		when time.Duration
		cost time.Duration
	}{
		{name: "same instant", when: time.Second},
		{name: "earlier instant", when: time.Second / 2},
		{name: "negative instant", when: -time.Second},
		{name: "collection reversal", when: 2 * time.Second, cost: -time.Second},
		{name: "long gap", when: maxProcessCPUGap + 2*time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p, fixture := newProcessCPUFixture()
			request := &v1.Request{Fields: []string{"cpu_cores"}}
			collectProcessCPUFixture(t, p, request)
			fixture.when, fixture.cost = test.when, test.cost
			*fixture.entries[0].CpuUserNs = uint64(time.Second)
			batch := collectProcessCPUFixture(t, p, request)
			if processCPUFixtureEntry(t, batch, 42).CpuCores != nil || !batch.GetMetadata().GetPartial() {
				t.Fatal("nonmonotonic, repeated, reversed, or stale samples must be unknown with a limitation")
			}
			fixture.when, fixture.cost = 3*maxProcessCPUGap, 0
			rebased := collectProcessCPUFixture(t, p, request)
			if processCPUFixtureEntry(t, rebased, 42).CpuCores != nil {
				t.Fatal("discontinuous sample poisoned a future CPU baseline")
			}
			fixture.when += time.Second
			resumed := collectProcessCPUFixture(t, p, request)
			if processCPUFixtureEntry(t, resumed, 42).CpuCores == nil {
				t.Fatal("CPU rate failed to recover after the new ordered baseline")
			}
		})
	}
}

func TestPortableProcessCPUCounterSumDoesNotOverflow(t *testing.T) {
	t.Parallel()
	p, fixture := newProcessCPUFixture()
	request := &v1.Request{Fields: []string{"cpu_cores"}}
	collectProcessCPUFixture(t, p, request)
	fixture.when += time.Second
	*fixture.entries[0].CpuUserNs, *fixture.entries[0].CpuSystemNs = math.MaxUint64, math.MaxUint64
	batch := collectProcessCPUFixture(t, p, request)
	entry := processCPUFixtureEntry(t, batch, 42)
	want := (float64(math.MaxUint64) + float64(math.MaxUint64)) / float64(time.Second)
	if entry.CpuCores == nil || entry.GetCpuCores() != want || math.IsInf(entry.GetCpuCores(), 0) {
		t.Fatalf("cumulative counter addition wrapped or produced an invalid rate: %v", entry)
	}
}

func TestPortableProcessCPUPrunesExitedAndFailedSamples(t *testing.T) {
	t.Parallel()
	p, fixture := newProcessCPUFixture()
	request := &v1.Request{Fields: []string{"cpu_cores"}}
	collectProcessCPUFixture(t, p, request)
	fixture.when += time.Second
	fixture.entries = fixture.entries[:1]
	collectProcessCPUFixture(t, p, request)
	if len(p.cpu.previous) != 1 {
		t.Fatal("exited process baseline retained")
	}
	fixture.when += time.Second
	fixture.entries = append(fixture.entries, fixture.process(43))
	returned := collectProcessCPUFixture(t, p, request)
	if processCPUFixtureEntry(t, returned, 43).CpuCores != nil {
		t.Fatal("reappearing native process crossed a missing sample")
	}
	fixture.when += time.Second
	fixture.failure = errors.New("controlled native snapshot failure")
	if _, err := p.Collect(t.Context(), request); err == nil || len(p.cpu.previous) != 0 {
		t.Fatal("failed native collection retained a CPU baseline")
	}
	fixture.failure = nil
	fixture.when += time.Second
	afterFailure := collectProcessCPUFixture(t, p, request)
	if processCPUFixtureEntry(t, afterFailure, 42).CpuCores != nil {
		t.Fatal("CPU rate crossed a native collection failure")
	}
}

func TestPortableProcessCPUHistoryBoundAndSource(t *testing.T) {
	t.Parallel()
	var history processCPUHistory
	identity := nativeIdentity{host: "host", boot: "boot", namespace: "native"}
	user, system := uint64(0), uint64(0)
	entry := &v1.Process{Ref: processRef(identity, 1, 1), CpuUserNs: &user, CpuSystemNs: &system}
	record := processRecord(entry)
	for index, source := range []string{"first-source", "different-source", "different-source"} {
		sampling := history.begin(true, source)
		when := time.Duration(index+1) * time.Second
		sampling.capture(entry, when)
		var notes limitations
		history.finish(identity, []*v1.Record{record}, when, when, &notes)
		if (entry.CpuCores != nil) != (index == 2) {
			t.Fatal("CPU history crossed a source identity boundary")
		}
	}
	history.reset()
	sampling := history.begin(true, "bounded-source")
	for pid := uint32(1); pid <= maxProcessCPUSamples+1; pid++ {
		entry.Ref.Pid = pid
		sampling.capture(entry, time.Second)
	}
	if len(sampling.current) != maxProcessCPUSamples || !sampling.overflow {
		t.Fatal("native CPU sample map exceeded or silently hit its hard bound")
	}
	var notes limitations
	history.finish(identity, nil, time.Second, time.Second, &notes)
	if len(history.previous) != 0 || len(history.sampling.current) != 0 || len(notes.values) == 0 {
		t.Fatal("overflowed native CPU history was not discarded with an explicit limitation")
	}
}

func TestPortableProcessCPUConcurrentCancellationKeepsAdmission(t *testing.T) {
	t.Parallel()
	p, fixture := newProcessCPUFixture()
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	p.native = func(
		ctx context.Context, id string, request *v1.Request, sampling *processSampling,
	) (nativeIdentity, []*v1.Record, limitations, error) {
		close(entered)
		<-release
		return fixture.collect(ctx, id, request, sampling)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request := &v1.Request{Fields: []string{"cpu_cores"}}
	done := make(chan error, 1)
	go func() {
		_, err := p.Collect(ctx, request)
		done <- err
	}()
	<-entered
	cancel()
	_, err := p.Collect(t.Context(), request)
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != v1.Code_RESOURCE_EXHAUSTED {
		t.Fatalf("overlapping native snapshot bypassed admission: %v", err)
	}
	unblock()
	err = <-done
	if !errors.As(err, &status) || status.Code != v1.Code_CANCELLED {
		t.Fatalf("cancelled native snapshot did not report cancellation: %v", err)
	}
	p.native = fixture.collect
	fixture.when += time.Second
	resumed := collectProcessCPUFixture(t, p, request)
	if processCPUFixtureEntry(t, resumed, 42).CpuCores != nil {
		t.Fatal("cancelled native sample became a trusted CPU baseline")
	}
}

func TestPortableProcessCPURejectsDuplicateAndOutOfWindowSamples(t *testing.T) {
	t.Parallel()
	for _, duplicate := range []bool{false, true} {
		t.Run(strconv.FormatBool(duplicate), func(t *testing.T) {
			t.Parallel()
			_, fixture := newProcessCPUFixture()
			entry := fixture.entries[0]
			record := processRecord(entry)
			var history processCPUHistory
			first := history.begin(true, "native-source")
			first.capture(entry, time.Second)
			var notes limitations
			history.finish(fixture.identity, []*v1.Record{record}, time.Second, time.Second, &notes)
			sampling := history.begin(true, "native-source")
			when := 2 * time.Second
			if duplicate {
				when = 3 * time.Second
			}
			sampling.capture(entry, when)
			if duplicate {
				sampling.capture(entry, when)
			}
			history.finish(fixture.identity, []*v1.Record{record}, 3*time.Second, 4*time.Second, &notes)
			if entry.CpuCores != nil || len(notes.values) == 0 || len(history.previous) != 0 {
				t.Fatal("duplicate or out-of-window native sample produced or retained a CPU baseline")
			}
			fresh := history.begin(true, "native-source")
			fresh.capture(entry, 5*time.Second)
			history.finish(fixture.identity, []*v1.Record{record}, 5*time.Second, 5*time.Second, &notes)
			if entry.CpuCores != nil {
				t.Fatal("invalid sample contaminated a fresh baseline")
			}
			next := history.begin(true, "native-source")
			next.capture(entry, 6*time.Second)
			history.finish(fixture.identity, []*v1.Record{record}, 6*time.Second, 6*time.Second, &notes)
			if entry.CpuCores == nil || entry.GetCpuCores() != 0 {
				t.Fatal("ordered samples failed to recover after an invalid sample")
			}
		})
	}
}

func TestPortableProcessCPUAcceptsExactGapBoundary(t *testing.T) {
	t.Parallel()
	p, fixture := newProcessCPUFixture()
	request := &v1.Request{Fields: []string{"cpu_cores"}}
	collectProcessCPUFixture(t, p, request)
	fixture.when += maxProcessCPUGap
	*fixture.entries[0].CpuUserNs = uint64(maxProcessCPUGap)
	exact := collectProcessCPUFixture(t, p, request)
	entry := processCPUFixtureEntry(t, exact, 42)
	if entry.CpuCores == nil || entry.GetCpuCores() != 1 {
		t.Fatal("exact maximum CPU sampling interval was incorrectly rejected")
	}
	fixture.when += maxProcessCPUGap + time.Nanosecond
	stale := collectProcessCPUFixture(t, p, request)
	if processCPUFixtureEntry(t, stale, 42).CpuCores != nil {
		t.Fatal("CPU sampling interval beyond the maximum reused a stale baseline")
	}
}
