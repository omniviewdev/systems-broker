package observation

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const testSelectionBirth = uint64(1<<53) + 1

func testSelectionRequest() processSelectionRequest {
	return processSelectionRequest{Epoch: "instance", RowID: "opaque"}
}

func testSelectionSource() *hostSource {
	source := &hostSource{
		instance:   "instance",
		generation: "cut",
		collector:  "darwin/native/processes",
	}
	source.host, source.boot, source.namespace = "machine", "boot", "host"
	return source
}

type detailClientFunc func(context.Context, *v1.ProcessRef) (*v1.Batch, error)

func (c detailClientFunc) ProcessDetail(ctx context.Context, ref *v1.ProcessRef) (*v1.Batch, error) {
	return c(ctx, ref)
}

func testDetailBatch() *v1.Batch {
	t := testSelectionSource().target
	at := int64(time.Second)
	return &v1.Batch{
		InstanceId:              testSelectionSource().instance,
		CollectionStartUnixNano: at + 1,
		CollectionEndUnixNano:   at,
		Metadata: &v1.Metadata{
			Source:           "darwin.libproc",
			HostId:           t.host,
			BootId:           t.boot,
			Namespace:        t.namespace,
			ObservedUnixNano: at,
		},
		ProcessDetail: &v1.ProcessDetail{
			Ref: &v1.ProcessRef{
				HostId:     t.host,
				BootId:     t.boot,
				Namespace:  t.namespace,
				Pid:        37,
				StartToken: testSelectionBirth,
			},
			ExecutableStatus:       v1.Code_PERMISSION_DENIED,
			VirtualStatus:          v1.Code_UNSUPPORTED,
			CpuStatus:              v1.Code_INTERNAL,
			RusageStatus:           v1.Code_OK,
			RssBytes:               new(uint64(0)),
			PhysicalFootprintBytes: new(uint64(maxSafeInt + 1)),
			DiskReadBytes:          new(uint64(0)),
			DiskWriteBytes:         new(uint64(2048)),
			PageIns:                new(uint64(0)),
			IdleWakeups:            new(uint64(42)),
			InterruptWakeups:       new(uint64(maxSafeInt + 1)),
		},
	}
}

func testReadSelection(t *testing.T, s *processSelection, in processSelectionRequest) processSelectionReply {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	data, err := s.reply(t.Context(), body, false)
	var out processSelectionReply
	if err != nil || json.Unmarshal(data, &out) != nil {
		t.Fatal("invalid process selection reply", err)
	}
	return out
}

func TestSelectedProcessRequiresAdmittedLifetime(t *testing.T) {
	t.Parallel()
	calls := 0
	batch := testDetailBatch()
	broker := detailClientFunc(func(_ context.Context, ref *v1.ProcessRef) (*v1.Batch, error) {
		calls++
		if key, ok := testSelectionSource().key(ref); !ok || key.pid != 37 || key.birth != testSelectionBirth {
			t.Fatal("native request did not carry the admitted complete ref")
		}
		return batch, nil
	})
	s := &processSelection{life: t.Context(), slot: make(chan struct{}, 1)}
	s.accept(broker, testSelectionSource(), []row{{ID: "opaque", birth: testSelectionBirth, PID: 37}})
	for _, in := range []processSelectionRequest{{Epoch: "stale", RowID: "opaque"}, {Epoch: "instance", RowID: "37"}, {Epoch: "instance", RowID: "excluded"}} {
		out := testReadSelection(t, s, in)
		if out.State != "unavailable" || out.Sample != nil {
			t.Fatal("an unadmitted selector returned content or claimed a process ended")
		}
	}
	if calls != 0 {
		t.Fatal("an unadmitted selector reached the broker")
	}
	out := testReadSelection(t, s, testSelectionRequest())
	if calls != 1 || out.State != "available" {
		t.Fatal("projection dropped a measured zero, conflated facility states, or exposed unsafe data")
	}
	requireDarwinFixtureProjection(t, out.Sample)
}

// requireDarwinFixtureProjection checks the Darwin detail fixture: denied, unsupported and unsafe values stay absent, measured zeros stay.
func requireDarwinFixtureProjection(t *testing.T, d *processSelectionSample) {
	t.Helper()
	if d == nil || d.SampledAtMS != 1000 ||
		d.ExecutableState != "denied" || d.Executable != nil || d.VirtualState != "unsupported" || d.VirtualBytes != nil ||
		d.CPUState != "unavailable" || d.CPUUserNS != nil || d.CPUSystemNS != nil || d.FootprintBytes != nil ||
		d.RSSBytes == nil || *d.RSSBytes != 0 || d.ReadBytes == nil || *d.ReadBytes != 0 || d.WriteBytes == nil || *d.WriteBytes != 2048 ||
		d.IOKind == nil || *d.IOKind != "disk" || d.PageFaults != nil || d.PageIns == nil || *d.PageIns != 0 ||
		d.IdleWakeups == nil || *d.IdleWakeups != 42 || d.InterruptWakeups != nil {
		t.Fatal("projection dropped a measured zero, conflated facility states, or exposed unsafe data")
	}
}

func TestSelectedLinuxMemoryProjection(t *testing.T) {
	t.Parallel()
	from := testSelectionSource()
	from.collector = linuxProcessSource
	batch := testDetailBatch()
	batch.Metadata.Source = linuxProcessSource
	d := batch.GetProcessDetail()
	d.SmapsStatus, d.PssBytes, d.PrivateResidentBytes = new(v1.Code_OK), new(uint64(8192)), new(uint64(0))
	d.Cgroup = &v1.ProcessCgroupDetail{MemoryVersion: "v1", CpuVersion: "v2", MemoryCurrentBytes: new(uint64(4 << 20)),
		MemoryUnlimited: true, CpuStatus: v1.Code_PERMISSION_DENIED}
	s := &processSelection{life: t.Context(), slot: make(chan struct{}, 1)}
	s.accept(detailClientFunc(func(context.Context, *v1.ProcessRef) (*v1.Batch, error) { return batch, nil }),
		from, []row{{ID: "opaque", birth: testSelectionBirth, PID: 37}})
	out := testReadSelection(t, s, testSelectionRequest()).Sample
	if out == nil || out.SmapsState != "available" || out.PSSBytes == nil || *out.PSSBytes != 8192 ||
		out.PrivateResidentBytes == nil || *out.PrivateResidentBytes != 0 || out.FootprintBytes != nil {
		t.Fatalf("Linux process memory misprojected: %+v", out)
	}
	g := out.Cgroup
	if g == nil || g.MemoryVersion != "v1" || g.CPUVersion != "v2" || g.MemoryCurrentBytes == nil ||
		*g.MemoryCurrentBytes != 4<<20 ||
		!g.MemoryUnlimited ||
		g.MemoryMaxState != "available" ||
		g.MemoryMaxBytes != nil ||
		g.CPUState != "denied" ||
		g.CPUQuotaUS != nil ||
		g.CPUPeriodUS != nil ||
		g.CPUUnlimited {
		t.Fatalf("Linux cgroup state misprojected: %+v", g)
	}
	batch.Metadata.HostId = "different-host"
	if got := testReadSelection(t, s, testSelectionRequest()); got.State != "unavailable" || got.Sample != nil {
		t.Fatalf("wrong host produced memory metrics: %+v", got)
	}
}

func TestSelectedGroupDenialDoesNotCarryValuesOrRevokeOverview(t *testing.T) {
	t.Parallel()
	from := testSelectionSource()
	from.collector = linuxProcessSource
	batch := testDetailBatch()
	batch.Metadata.Source = linuxProcessSource
	d := batch.GetProcessDetail()
	d.SmapsStatus = new(v1.Code_PERMISSION_DENIED)
	d.CpuStatus, d.CpuUserNs = v1.Code_OK, new(uint64(7))
	d.Cgroup = &v1.ProcessCgroupDetail{
		MemoryVersion: "v2", MemoryCurrentBytes: new(uint64(0)),
		MemoryMaxStatus: v1.Code_PERMISSION_DENIED, MemoryMaxBytes: new(uint64(4096)),
		CpuStatus: v1.Code_UNSUPPORTED, CpuPeriodsStatus: v1.Code_UNSUPPORTED,
		MemoryLimitEventsStatus: v1.Code_PERMISSION_DENIED, MemoryLimitEvents: new(uint64(42)),
		TasksCurrentStatus: v1.Code_PERMISSION_DENIED, TasksMaxStatus: v1.Code_PERMISSION_DENIED,
	}
	s := &processSelection{life: t.Context(), slot: make(chan struct{}, 1)}
	s.accept(detailClientFunc(func(context.Context, *v1.ProcessRef) (*v1.Batch, error) { return batch, nil }),
		from, []row{{ID: "opaque", birth: testSelectionBirth, PID: 37}})
	assert := func(want CapabilityAvailability, reason CapabilityReason, present bool) {
		t.Helper()
		out := testReadSelection(t, s, testSelectionRequest())
		if out.State != "available" || out.Capability == nil ||
			*out.Capability != capability(CapabilityProcessOverview, CapabilityDegraded, CapabilityPartial) ||
			out.GroupCapability == nil || *out.GroupCapability != capability(CapabilityProcessGroupCounters, want, reason) ||
			out.Sample == nil || out.Sample.CPUUserNS == nil || (out.Sample.Cgroup != nil) != present {
			t.Fatalf("group outcome crossed into process evidence or exposed old values: %+v", out)
		}
		if g := out.Sample.Cgroup; g != nil && (g.MemoryCurrentBytes == nil || *g.MemoryCurrentBytes != 0 ||
			g.MemoryMaxBytes != nil || g.MemoryLimitEvents != nil) {
			t.Fatal("denied fields leaked next to a measured zero")
		}
	}
	assert(CapabilityDegraded, CapabilityPartial, true)
	d.Cgroup.MemoryCurrentStatus = v1.Code_PERMISSION_DENIED
	assert(CapabilityUnavailable, CapabilityPermissionDenied, false)
	d.Cgroup.MemoryCurrentStatus = v1.Code_OK
	assert(CapabilityDegraded, CapabilityPartial, true)
}

func TestNegotiatedSelectionRejectsUnstampedNativeRead(t *testing.T) {
	t.Parallel()
	s := &processSelection{life: t.Context(), slot: make(chan struct{}, 1)}
	s.accept(detailClientFunc(func(context.Context, *v1.ProcessRef) (*v1.Batch, error) {
		t.Fatal("unstamped read reached the selected provider after capability negotiation")
		return &v1.Batch{}, nil
	}), testSelectionSource(), []row{{ID: "opaque", birth: testSelectionBirth, PID: 37}})
	s.needsStamp.Store(true)
	out := testReadSelection(t, s, testSelectionRequest())
	if out.State != "unavailable" || out.Sample != nil || out.Capability == nil ||
		out.Capability.Reason != CapabilityStaleSelection {
		t.Fatalf("unstamped selected answer was not fenced: %+v", out)
	}
}

func TestSelectedProcessFencesNativeReply(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"broker instance", "native source", "returned ref", "clock", "generation", "omitted row", "reused PID", "ended", "denied"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			s := &processSelection{life: t.Context(), slot: make(chan struct{}, 1)}
			r := row{ID: "opaque", PID: 37, birth: testSelectionBirth}
			want := "unavailable"
			broker := detailClientFunc(func(_ context.Context, _ *v1.ProcessRef) (*v1.Batch, error) {
				batch := testDetailBatch()
				switch change {
				case "broker instance":
					batch.InstanceId = "replacement"
				case "native source":
					batch.Metadata.Source = "different"
				case "returned ref":
					batch.ProcessDetail.Ref.StartToken++
				case "clock":
					batch.Metadata.ObservedUnixNano--
				case "generation":
					replacement := testSelectionSource()
					replacement.generation = "new-cut"
					s.accept(s.cut.client, replacement, []row{r})
				case "omitted row":
					s.accept(s.cut.client, testSelectionSource(), nil)
				case "reused PID":
					r.birth++
					s.accept(s.cut.client, testSelectionSource(), []row{r})
				case "ended":
					want = "ended"
					return nil, &client.Error{Code: v1.Code_STALE_IDENTITY, Message: "private"}
				case "denied":
					want = "denied"
					return nil, &client.Error{Code: v1.Code_PERMISSION_DENIED, Message: "private"}
				}
				batch.ProcessDetail.Executable = new("/private/must-not-appear")
				batch.ProcessDetail.ExecutableStatus = v1.Code_OK
				return batch, nil
			})
			s.accept(broker, testSelectionSource(), []row{r})
			out := testReadSelection(t, s, testSelectionRequest())
			if out.State != want || out.Sample != nil {
				t.Fatalf("state=%q, want %q without any sample", out.State, want)
			}
		})
	}
}

func TestSelectedProcessRetirementCancelsNativeRead(t *testing.T) {
	t.Parallel()
	life, retire := context.WithCancel(t.Context())
	defer retire()
	monitor := New(life, nil, Options{ProcessDetail: true})
	started := make(chan struct{})
	monitor.selection.accept(detailClientFunc(func(ctx context.Context, _ *v1.ProcessRef) (*v1.Batch, error) {
		close(started)
		<-ctx.Done()
		return testDetailBatch(), nil // Even an uncancellable native answer must not publish.
	}), testSelectionSource(), []row{{ID: "opaque", PID: 37, birth: testSelectionBirth}})
	complete := make(chan error, 1)
	go func() {
		data, err := monitor.SelectProcess(t.Context(), []byte(`{"epoch":"instance","rowId":"opaque"}`))
		if len(data) != 0 {
			err = errors.New("retirement returned native detail")
		}
		complete <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("broker read did not start")
	}
	retire()
	select {
	case err := <-complete:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("retirement returned native detail or did not cancel its read", err)
		}
	case <-time.After(time.Second):
		t.Fatal("retirement did not cancel the native read")
	}
}

func BenchmarkProcessSelectionProjection(b *testing.B) {
	batch := testDetailBatch()
	broker := detailClientFunc(func(context.Context, *v1.ProcessRef) (*v1.Batch, error) { return batch, nil })
	rows := []row{{ID: "opaque", PID: 37, birth: testSelectionBirth}}
	from := testSelectionSource()
	b.Run("unselected-cut", func(b *testing.B) {
		s := &processSelection{life: b.Context(), slot: make(chan struct{}, 1)}
		b.ReportAllocs()
		for b.Loop() {
			s.accept(broker, from, rows)
		}
	})
	b.Run("selected-projection", func(b *testing.B) {
		s := &processSelection{life: b.Context(), slot: make(chan struct{}, 1)}
		s.accept(broker, from, rows)
		request := []byte(`{"epoch":"instance","rowId":"opaque"}`)
		var size int
		b.ReportAllocs()
		for b.Loop() {
			data, err := s.reply(b.Context(), request, false)
			if err != nil {
				b.Fatal("selected projection failed", err)
			}
			size = len(data)
		}
		b.ReportMetric(float64(size), "JSON-B/op")
	})
}
