//nolint:testpackage // Deterministic tests inspect private collector ownership, queue overflow, and frame boundaries.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/history"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	runtimeTestWaitLimit       = 3 * time.Second
	runtimeTestTimeout         = 10 * time.Second
	runtimeTestMinInterval     = 50 * time.Millisecond
	runtimeTestCollectionQueue = 32
	runtimeTestBatchQueue      = 256
	runtimeTestProcessPID      = 42
	runtimeTestStartToken      = 7
)

type runtimeTestResult struct {
	batch *v1.Batch
	err   error
}

type runtimeTestCollection struct {
	ctx     context.Context
	request *v1.Request
	reply   chan runtimeTestResult
}

type runtimeTestProbe struct {
	id          string
	mode        string
	calls       chan *runtimeTestCollection
	collections atomic.Int32
}

func runtimeTestClone[T proto.Message](message T) T {
	cloned, ok := proto.Clone(message).(T)
	if !ok {
		panic("protobuf clone changed fixture type")
	}
	return cloned
}

func newRuntimeTestProbe(id string) *runtimeTestProbe {
	return &runtimeTestProbe{
		id:    id,
		mode:  "polling",
		calls: make(chan *runtimeTestCollection, runtimeTestCollectionQueue),
	}
}

func (p *runtimeTestProbe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:         p.id,
		Version:    "1",
		Mode:       p.mode,
		Operations: []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH, v1.Operation_HISTORY},
	}
}

func (p *runtimeTestProbe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_AVAILABLE}
}

func (p *runtimeTestProbe) Collect(ctx context.Context, q *v1.Request) (*v1.Batch, error) {
	p.collections.Add(1)
	call := &runtimeTestCollection{
		ctx:     ctx,
		request: runtimeTestClone(q),
		reply:   make(chan runtimeTestResult, 1),
	}
	select {
	case p.calls <- call:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case result := <-call.reply:
		return result.batch, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func runtimeTestNew(t *testing.T, options *Options, probes ...extension.Probe) *Runtime {
	t.Helper()
	var owned Options
	if options != nil {
		owned = *options
	}
	if owned.MinInterval == 0 {
		owned.MinInterval = runtimeTestMinInterval
	}
	if owned.CollectionTimeout == 0 {
		owned.CollectionTimeout = runtimeTestTimeout
	}
	r, err := New(t.Context(), &owned, probes...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := r.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})
	return r
}

func runtimeTestAwait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	timer := time.NewTimer(runtimeTestWaitLimit)
	defer timer.Stop()
	select {
	case value := <-ch:
		return value
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func runtimeTestState(t *testing.T, r *Runtime, what string, ready func() bool) {
	t.Helper()
	timer := time.NewTimer(runtimeTestWaitLimit)
	defer timer.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		r.mu.Lock()
		ok := ready()
		r.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

type runtimeTestHandler struct {
	ctx     context.Context
	cancel  context.CancelFunc
	batches chan *v1.Batch
	done    chan error
}

func runtimeTestStart(t *testing.T, r *Runtime, q *v1.Request) *runtimeTestHandler {
	t.Helper()
	return runtimeTestStartEmitter(t, r, q, nil)
}

func runtimeTestStartEmitter(
	t *testing.T,
	r *Runtime,
	q *v1.Request,
	emit func(context.Context, *v1.Batch) error,
) *runtimeTestHandler {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), runtimeTestTimeout)
	h := &runtimeTestHandler{
		ctx: ctx, cancel: cancel,
		batches: make(chan *v1.Batch, runtimeTestBatchQueue), done: make(chan error, 1),
	}
	t.Cleanup(cancel)
	go func() {
		h.done <- r.Handle(ctx, q, func(batch *v1.Batch) error {
			owned := runtimeTestClone(batch)
			if emit != nil {
				return emit(ctx, owned)
			}
			select {
			case h.batches <- owned:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	return h
}

func runtimeTestCode(t *testing.T, err error, want v1.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", want)
	}
	if got := SafeError(err).GetCode(); got != want {
		t.Fatalf("error code = %s (%v), want %s", got, err, want)
	}
}

func runtimeTestStop(t *testing.T, h *runtimeTestHandler) {
	t.Helper()
	h.cancel()
	if err := runtimeTestAwait(t, h.done, "cancelled handler"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled handler: %v", err)
	}
}

func runtimeTestRecord(id string, version uint64) *v1.Record {
	return &v1.Record{Id: id, Value: &v1.Record_Process{Process: &v1.Process{
		Ref: &v1.ProcessRef{
			HostId:     "host",
			BootId:     "boot",
			Pid:        runtimeTestProcessPID,
			StartToken: runtimeTestStartToken,
		},
		Name:     id,
		State:    "running",
		RssBytes: &version,
	}}}
}

func TestRuntimeDiffPublishesMetricAvailabilityChanges(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		measure func(*v1.Process)
	}{
		{"user CPU", func(process *v1.Process) { process.CpuUserNs = proto.Uint64(0) }},
		{"system CPU", func(process *v1.Process) { process.CpuSystemNs = proto.Uint64(0) }},
		{"RSS", func(process *v1.Process) { process.RssBytes = proto.Uint64(0) }},
		{"virtual memory", func(process *v1.Process) { process.VirtualBytes = proto.Uint64(0) }},
		{"threads", func(process *v1.Process) { process.Threads = proto.Uint32(0) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unknown := runtimeTestRecord("process", 0)
			unknown.GetProcess().RssBytes = nil
			measured := runtimeTestClone(unknown)
			tc.measure(measured.GetProcess())
			before := unknown
			for _, after := range []*v1.Record{measured, unknown} {
				deltas := diff(
					map[string]*v1.Record{before.GetId(): before},
					map[string]*v1.Record{after.GetId(): after},
					runtimeTestBatch(),
				)
				if len(deltas) != 1 || deltas[0].GetKind() != v1.EventKind_UPDATE ||
					len(deltas[0].GetRecords()) != 1 || !proto.Equal(deltas[0].GetRecords()[0], after) {
					t.Fatalf("metric availability transition lost full-record update: %v", deltas)
				}
				before = after
			}
		})
	}
}

func TestRuntimeSelfUsagePreservesMetricAvailability(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		process *v1.Process
		want    *v1.Diagnostics
	}{
		{"unknown", &v1.Process{}, &v1.Diagnostics{}},
		{"RSS zero", &v1.Process{RssBytes: proto.Uint64(0)}, &v1.Diagnostics{RssBytes: proto.Uint64(0)}},
		{"missing system CPU", &v1.Process{CpuUserNs: proto.Uint64(5)}, &v1.Diagnostics{}},
		{"missing user CPU", &v1.Process{CpuSystemNs: proto.Uint64(7)}, &v1.Diagnostics{}},
		{
			"CPU zero",
			&v1.Process{CpuUserNs: proto.Uint64(0), CpuSystemNs: proto.Uint64(0)},
			&v1.Diagnostics{CpuNs: proto.Uint64(0)},
		},
		{
			"measured",
			&v1.Process{RssBytes: proto.Uint64(1024), CpuUserNs: proto.Uint64(5), CpuSystemNs: proto.Uint64(7)},
			&v1.Diagnostics{RssBytes: proto.Uint64(1024), CpuNs: proto.Uint64(12)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := newRuntimeTestProbe(processesProbeID)
			r := runtimeTestNew(t, nil, probe)
			diagnostics := &v1.Diagnostics{}
			done := make(chan struct{})
			go func() {
				r.collectSelfUsage(t.Context(), diagnostics)
				close(done)
			}()
			call := runtimeTestAwait(t, probe.calls, "self usage collection")
			tc.process.Ref = &v1.ProcessRef{Pid: call.request.GetFilter().GetPid()}
			runtimeTestReply(call, &v1.Record{Id: "self", Value: &v1.Record_Process{Process: tc.process}})
			runtimeTestAwait(t, done, "self usage derivation")
			if !proto.Equal(diagnostics, tc.want) {
				t.Fatalf("self usage = %v, want %v", diagnostics, tc.want)
			}
			for _, slot := range []**uint64{&tc.process.RssBytes, &tc.process.CpuUserNs, &tc.process.CpuSystemNs} {
				if *slot != nil {
					**slot = 999
				}
			}
			if !proto.Equal(diagnostics, tc.want) {
				t.Fatalf("self usage retained mutable source metrics: %v", diagnostics)
			}
		})
	}
}

func runtimeTestBatch(records ...*v1.Record) *v1.Batch {
	return &v1.Batch{Metadata: &v1.Metadata{Source: "test.native"}, Records: records}
}

func runtimeTestReply(call *runtimeTestCollection, records ...*v1.Record) {
	call.reply <- runtimeTestResult{batch: runtimeTestBatch(records...)}
}

func runtimeTestSnapshot(t *testing.T, h *runtimeTestHandler) (*v1.Batch, []*v1.Record) {
	t.Helper()
	start := runtimeTestAwait(t, h.batches, "snapshot start")
	if start.GetKind() != v1.EventKind_SNAPSHOT_START || start.GetSequence() == 0 ||
		start.GetInstanceId() == "" || start.GetSourceGeneration() == "" {
		t.Fatalf("invalid snapshot start: %v", start)
	}
	var records []*v1.Record
	for {
		batch := runtimeTestAwait(t, h.batches, "snapshot chunk or end")
		if batch.GetSequence() != start.GetSequence() || batch.GetInstanceId() != start.GetInstanceId() ||
			batch.GetSourceGeneration() != start.GetSourceGeneration() {
			t.Fatalf("snapshot boundary changed: start=%v batch=%v", start, batch)
		}
		switch batch.GetKind() {
		case v1.EventKind_SNAPSHOT:
			records = append(records, batch.GetRecords()...)
		case v1.EventKind_SNAPSHOT_END:
			return batch, records
		case v1.EventKind_SNAPSHOT_START, v1.EventKind_CREATE, v1.EventKind_UPDATE, v1.EventKind_DELETE,
			v1.EventKind_RESET, v1.EventKind_GAP, v1.EventKind_PROGRESS:
			t.Fatalf("unexpected snapshot kind: %s", batch.GetKind())
		default:
			t.Fatalf("unknown snapshot kind: %s", batch.GetKind())
		}
	}
}

func runtimeTestUnary(t *testing.T, h *runtimeTestHandler) *v1.Batch {
	t.Helper()
	batch := runtimeTestAwait(t, h.batches, "unary result")
	if err := runtimeTestAwait(t, h.done, "unary completion"); err != nil {
		t.Fatalf("unary result: %v", err)
	}
	select {
	case extra := <-h.batches:
		t.Fatalf("extra unary result: %v", extra)
	default:
	}
	return batch
}

func runtimeTestSingleGroupReferencesLocked(r *Runtime, references int) bool {
	if len(r.groups) != 1 {
		return false
	}
	for _, g := range r.groups {
		return g.refs == references
	}
	return false
}

func runtimeTestIdleGroupsLocked(r *Runtime) bool {
	if r.subscriptions != 0 {
		return false
	}
	for _, g := range r.groups {
		if g.running || g.refs != 0 || len(g.subscribers) != 0 {
			return false
		}
	}
	return true
}

func runtimeTestSharedSnapshots(t *testing.T, watchers []*runtimeTestHandler) {
	t.Helper()
	const expectedRecords = 2
	var sequence uint64
	for _, watcher := range watchers {
		end, records := runtimeTestSnapshot(t, watcher)
		if len(records) != expectedRecords || end.GetSourceType() != "polling" ||
			end.GetCollectionEndUnixNano() < end.GetCollectionStartUnixNano() {
			t.Fatalf("wrong shared watch result: %v records=%v", end, records)
		}
		if sequence != 0 && sequence != end.GetSequence() {
			t.Fatalf("watchers received different source sequences: %d, %d", sequence, end.GetSequence())
		}
		sequence = end.GetSequence()
	}
}

func TestRuntimeSharesCollectionAcrossConcurrentUnaryAndWatchCallers(t *testing.T) {
	t.Parallel()
	const (
		unaryCallers = 4
		watchCallers = 2
	)
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	handlers := make([]*runtimeTestHandler, 0, unaryCallers+watchCallers)
	for i := range unaryCallers {
		q := &v1.Request{Probe: probe.id, Operation: v1.Operation_LIST, Limit: 1, Fields: []string{"rss", "cpu"}}
		if i%2 != 0 {
			q.Operation, q.Id = v1.Operation_GET, "item"
			q.Fields = []string{"cpu", "rss"}
		}
		handlers = append(handlers, runtimeTestStart(t, r, q))
	}
	for range watchCallers {
		handlers = append(handlers, runtimeTestStart(t, r, &v1.Request{
			Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 60000, Fields: []string{"rss", "cpu"},
		}))
	}
	runtimeTestState(t, r, "six callers sharing one collector", func() bool {
		return runtimeTestSingleGroupReferencesLocked(r, len(handlers))
	})
	call := runtimeTestAwait(t, probe.calls, "shared native collection")
	if probe.collections.Load() != 1 {
		t.Fatalf("native collections = %d, want 1", probe.collections.Load())
	}
	if call.request.GetOperation() != v1.Operation_LIST || call.request.GetId() != "" || call.request.GetLimit() != 0 ||
		call.request.GetIntervalMs() != 0 ||
		strings.Join(call.request.GetFields(), ",") != "cpu,rss" {
		t.Fatalf("noncanonical collector request: %v", call.request)
	}
	runtimeTestReply(call, runtimeTestRecord("item", 1), runtimeTestRecord("spare", 1))
	for _, h := range handlers[:unaryCallers] {
		batch := runtimeTestUnary(t, h)
		if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetId() != "item" ||
			batch.GetInstanceId() != r.InstanceID() {
			t.Fatalf("wrong shared unary result: %v", batch)
		}
	}
	runtimeTestSharedSnapshots(t, handlers[unaryCallers:])
	for _, h := range handlers[unaryCallers:] {
		runtimeTestStop(t, h)
	}
	runtimeTestState(t, r, "all shared references released", func() bool {
		return runtimeTestIdleGroupsLocked(r)
	})
}

func TestRuntimeFilterAndEnrichmentIsolation(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	requests := []*v1.Request{
		{Probe: probe.id, Filter: &v1.Filter{Pid: 11}, Fields: []string{"rss", "cpu"}},
		{Probe: probe.id, Filter: &v1.Filter{Pid: 22}, Fields: []string{"rss", "cpu"}},
		{Probe: probe.id, Filter: &v1.Filter{Pid: 11}, Fields: []string{"rss"}},
	}
	handlers := make([]*runtimeTestHandler, len(requests))
	for i, q := range requests {
		handlers[i] = runtimeTestStart(t, r, q)
	}
	seen := make(map[string]bool)
	for range requests {
		call := runtimeTestAwait(t, probe.calls, "isolated filtered collection")
		key := fmt.Sprintf("%d/%s", call.request.GetFilter().GetPid(), strings.Join(call.request.GetFields(), ","))
		if seen[key] {
			t.Fatalf("duplicate collector for %q", key)
		}
		seen[key] = true
		runtimeTestReply(call, runtimeTestRecord(key, uint64(call.request.GetFilter().GetPid())))
	}
	for i, h := range handlers {
		batch := runtimeTestUnary(t, h)
		want := fmt.Sprintf("%d/%s", requests[i].GetFilter().GetPid(), strings.Join([]string{"cpu", "rss"}, ","))
		if i == 2 {
			want = "11/rss"
		}
		if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetId() != want {
			t.Fatalf("filter/enrichment leaked: got=%v want=%q", batch.GetRecords(), want)
		}
	}
	if strings.Join(requests[0].GetFields(), ",") != "rss,cpu" {
		t.Fatalf("canonicalization mutated caller fields: %v", requests[0].GetFields())
	}
}

func TestRuntimeSchedulerKeepsSubscriberIntervalsIndependent(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	fast := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 50})
	slow := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 60000})
	runtimeTestState(t, r, "two pending watches", func() bool {
		for _, g := range r.groups {
			return g.refs == 2
		}
		return false
	})
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "initial shared collection"), runtimeTestRecord("item", 1))
	first, _ := runtimeTestSnapshot(t, fast)
	runtimeTestSnapshot(t, slow)
	scheduled := runtimeTestAwait(t, probe.calls, "fastest scheduled collection")
	if probe.collections.Load() != 2 {
		t.Fatalf("native collections = %d, want shared count 2", probe.collections.Load())
	}
	runtimeTestReply(scheduled, runtimeTestRecord("item", 2))
	update := runtimeTestAwait(t, fast.batches, "fast subscriber update")
	if update.GetKind() != v1.EventKind_UPDATE || update.GetSequence() != first.GetSequence()+1 ||
		update.GetRecords()[0].GetProcess().GetRssBytes() != 2 {
		t.Fatalf("wrong fast subscriber update: %v", update)
	}
	select {
	case batch := <-slow.batches:
		t.Fatalf("fast interval advanced slow subscriber: %v", batch)
	default:
	}
	runtimeTestStop(t, fast)
	runtimeTestStop(t, slow)
}

func TestRuntimeDefaultWatchIntervalHonorsServerMinimum(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, &Options{MinInterval: 2 * time.Second}, probe)
	h := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH})
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "initial collection"), runtimeTestRecord("item", 1))
	runtimeTestSnapshot(t, h)
	r.mu.Lock()
	var tooFast time.Duration
	for _, g := range r.groups {
		for sub := range g.subscribers {
			if sub.interval < r.opts.MinInterval {
				tooFast = sub.interval
			}
		}
	}
	r.mu.Unlock()
	if tooFast != 0 {
		t.Fatalf("default subscriber interval = %v, server minimum = %v", tooFast, r.opts.MinInterval)
	}
	runtimeTestStop(t, h)
}

func TestRuntimeCancellationKeepsSharedCollectionUntilLastCallerLeaves(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	first := runtimeTestStart(t, r, &v1.Request{Probe: probe.id})
	second := runtimeTestStart(t, r, &v1.Request{Probe: probe.id})
	runtimeTestState(t, r, "two references to blocked collection", func() bool {
		for _, g := range r.groups {
			return g.refs == 2
		}
		return false
	})
	call := runtimeTestAwait(t, probe.calls, "blocked native collection")
	runtimeTestStop(t, first)
	if err := call.ctx.Err(); err != nil {
		t.Fatalf("one caller cancelled shared native work: %v", err)
	}
	runtimeTestStop(t, second)
	runtimeTestAwait(t, call.ctx.Done(), "last caller cancelling native collection")
	runtimeTestState(t, r, "cancelled collection cleanup", func() bool {
		for _, g := range r.groups {
			if g.refs != 0 || g.running || len(g.subscribers) != 0 {
				return false
			}
		}
		return r.subscriptions == 0
	})
	retry := runtimeTestStart(t, r, &v1.Request{Probe: probe.id})
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "collection after cancellation"), runtimeTestRecord("item", 2))
	if got := runtimeTestUnary(t, retry).GetRecords()[0].GetProcess().GetRssBytes(); got != 2 {
		t.Fatalf("collection after cancellation returned version %d", got)
	}
}

func TestRuntimeLastWatchCancellationStopsInFlightNativeCollection(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	h := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 50})
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "first collection"), runtimeTestRecord("item", 1))
	runtimeTestSnapshot(t, h)
	inFlight := runtimeTestAwait(t, probe.calls, "in-flight scheduled collection")
	runtimeTestStop(t, h)
	runtimeTestAwait(t, inFlight.ctx.Done(), "last subscription cancelling native collection")
	runtimeTestState(t, r, "last watch released", func() bool {
		for _, g := range r.groups {
			if g.refs != 0 || g.running || len(g.subscribers) != 0 {
				return false
			}
		}
		return r.subscriptions == 0
	})
}

func runtimeTestBlockedUpdate(
	ctx context.Context,
	batch *v1.Batch,
	snapshotDone, blocked chan<- struct{},
	release <-chan struct{},
) error {
	switch batch.GetKind() {
	case v1.EventKind_SNAPSHOT_END:
		snapshotDone <- struct{}{}
	case v1.EventKind_UPDATE:
		select {
		case blocked <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
	case v1.EventKind_SNAPSHOT_START, v1.EventKind_SNAPSHOT, v1.EventKind_CREATE, v1.EventKind_DELETE,
		v1.EventKind_RESET, v1.EventKind_GAP, v1.EventKind_PROGRESS:
	default:
	}
	return nil
}

func runtimeTestHasFailedSubscriberLocked(r *Runtime) bool {
	for _, g := range r.groups {
		for sub := range g.subscribers {
			select {
			case <-sub.failed:
				return true
			default:
			}
		}
	}
	return false
}

func TestRuntimeSlowSubscriberRequiresResyncWithoutBlockingIndependentSubscriber(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	blocked := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	snapshotDone := make(chan struct{}, 1)
	slow := runtimeTestStartEmitter(
		t,
		r,
		&v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 50},
		func(ctx context.Context, batch *v1.Batch) error {
			return runtimeTestBlockedUpdate(ctx, batch, snapshotDone, blocked, release)
		},
	)
	fast := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 50})
	runtimeTestState(t, r, "two subscribers awaiting initial snapshot", func() bool {
		for _, g := range r.groups {
			return g.refs == 2
		}
		return false
	})
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "initial snapshot collection"), runtimeTestRecord("item", 1))
	initial, _ := runtimeTestSnapshot(t, fast)
	runtimeTestAwait(t, snapshotDone, "slow subscriber initial snapshot")
	for version := uint64(2); version <= 4; version++ {
		runtimeTestReply(
			runtimeTestAwait(t, probe.calls, "shared update collection"),
			runtimeTestRecord("item", version),
		)
		batch := runtimeTestAwait(t, fast.batches, "independent subscriber update")
		if batch.GetKind() != v1.EventKind_UPDATE || batch.GetSequence() != initial.GetSequence()+version-1 ||
			batch.GetRecords()[0].GetProcess().GetRssBytes() != version {
			t.Fatalf("independent subscriber lost continuity at version %d: %v", version, batch)
		}
		if version == 2 {
			runtimeTestAwait(t, blocked, "slow subscriber blocked inside emit")
		}
	}
	runtimeTestState(t, r, "explicit slow subscriber failure", func() bool {
		return runtimeTestHasFailedSubscriberLocked(r)
	})
	releaseOnce.Do(func() { close(release) })
	runtimeTestCode(t, runtimeTestAwait(t, slow.done, "slow subscriber resync error"), v1.Code_RESYNC_REQUIRED)
	runtimeTestState(t, r, "only healthy subscriber remains", func() bool { return r.subscriptions == 1 })
	runtimeTestReply(
		runtimeTestAwait(t, probe.calls, "healthy subscriber continuing collection"),
		runtimeTestRecord("item", 5),
	)
	last := runtimeTestAwait(t, fast.batches, "healthy subscriber after peer overflow")
	if last.GetSequence() != initial.GetSequence()+4 || last.GetRecords()[0].GetProcess().GetRssBytes() != 5 ||
		r.pressure.Load() == 0 {
		t.Fatalf("overflow affected healthy subscriber or omitted pressure: %v pressure=%d", last, r.pressure.Load())
	}
	runtimeTestStop(t, fast)
}

func runtimeTestGeneration(t *testing.T, r *Runtime, q *v1.Request) string {
	t.Helper()
	baseKey, _ := canonical(q)
	var generation string
	var matches int
	r.mu.Lock()
	for _, g := range r.groups {
		groupKey, _ := canonical(g.request)
		if groupKey == baseKey {
			generation = g.generation
			matches++
		}
	}
	r.mu.Unlock()
	if matches != 1 || generation == "" {
		t.Fatalf(
			"history fixture must select one existing canonical source: matches=%d generation=%q",
			matches,
			generation,
		)
	}
	return generation
}

func runtimeTestHistory(t *testing.T, r *Runtime, probe string, after uint64, limit uint32) ([]*v1.Batch, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), runtimeTestWaitLimit)
	defer cancel()
	q := &v1.Request{
		Probe: probe, Operation: v1.Operation_HISTORY,
		InstanceId: r.InstanceID(), AfterSequence: after, Limit: limit,
	}
	q.SourceGeneration = runtimeTestGeneration(t, r, q)
	var batches []*v1.Batch
	err := r.Handle(
		ctx,
		q,
		func(batch *v1.Batch) error {
			batches = append(batches, runtimeTestClone(batch))
			return nil
		},
	)
	return batches, err
}

func runtimeTestAwaitReplay(t *testing.T, probe *runtimeTestProbe, resumed *runtimeTestHandler) *v1.Batch {
	t.Helper()
	timer := time.NewTimer(runtimeTestWaitLimit)
	defer timer.Stop()
	for {
		select {
		case call := <-probe.calls:
			// A stale cache refresh must not manufacture another delta.
			runtimeTestReply(call, runtimeTestRecord("c", 1))
		case batch := <-resumed.batches:
			return batch
		case <-timer.C:
			t.Fatal("timed out waiting for resumed source history")
		}
	}
}

func TestRuntimeSourceJournalAndResumeKeepSequenceContinuity(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	watch := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 50})
	runtimeTestReply(
		runtimeTestAwait(t, probe.calls, "initial collection"),
		runtimeTestRecord("a", 1),
		runtimeTestRecord("b", 1),
	)
	initial, _ := runtimeTestSnapshot(t, watch)
	runtimeTestReply(
		runtimeTestAwait(t, probe.calls, "create and update collection"),
		runtimeTestRecord("a", 2),
		runtimeTestRecord("b", 1),
		runtimeTestRecord("c", 1),
	)
	created := runtimeTestAwait(t, watch.batches, "source create")
	updated := runtimeTestAwait(t, watch.batches, "source update")
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "delete collection"), runtimeTestRecord("c", 1))
	deleted := runtimeTestAwait(t, watch.batches, "source delete")
	runtimeTestSourceSequences(t, initial, r.InstanceID(), created, updated, deleted)
	if created.GetKind() != v1.EventKind_CREATE || created.GetRecords()[0].GetId() != "c" ||
		updated.GetKind() != v1.EventKind_UPDATE ||
		updated.GetRecords()[0].GetId() != "a" ||
		updated.GetRecords()[0].GetProcess().GetRssBytes() != 2 {
		t.Fatalf("wrong create/update: %v / %v", created, updated)
	}
	if deleted.GetKind() != v1.EventKind_DELETE || len(deleted.GetRecords()) != 2 ||
		deleted.GetRecords()[0].GetId() != "a" ||
		deleted.GetRecords()[1].GetId() != "b" ||
		deleted.GetRecords()[0].GetValue() != nil ||
		deleted.GetRecords()[1].GetValue() != nil {
		t.Fatalf("deletes must contain only stable identities: %v", deleted)
	}
	runtimeTestStop(t, watch)
	collections := probe.collections.Load()
	firstPage, err := runtimeTestHistory(t, r, probe.id, initial.GetSequence(), 2)
	if err != nil || len(firstPage) != 2 || !proto.Equal(firstPage[0], created) || !proto.Equal(firstPage[1], updated) {
		t.Fatalf("bounded source history: %v error=%v", firstPage, err)
	}
	lastPage, err := runtimeTestHistory(t, r, probe.id, updated.GetSequence(), 2)
	if err != nil || len(lastPage) != 1 || !proto.Equal(lastPage[0], deleted) {
		t.Fatalf("history continuation: %v error=%v", lastPage, err)
	}
	if probe.collections.Load() != collections {
		t.Fatal("history read triggered native collection")
	}
	_, err = runtimeTestHistory(t, r, probe.id, deleted.GetSequence()+1, 1)
	runtimeTestCode(t, err, v1.Code_RESYNC_REQUIRED)

	resumed := runtimeTestStart(
		t,
		r,
		&v1.Request{
			Probe:            probe.id,
			Operation:        v1.Operation_WATCH,
			IntervalMs:       50,
			InstanceId:       r.InstanceID(),
			AfterSequence:    initial.GetSequence(),
			SourceGeneration: initial.GetSourceGeneration(),
		},
	)
	for _, want := range []*v1.Batch{created, updated, deleted} {
		got := runtimeTestAwaitReplay(t, probe, resumed)
		if !proto.Equal(got, want) {
			t.Fatalf("resume changed journal batch: got=%v want=%v", got, want)
		}
	}
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "live collection after replay"), runtimeTestRecord("c", 2))
	live := runtimeTestAwait(t, resumed.batches, "live delta after replay")
	if live.GetKind() != v1.EventKind_UPDATE || live.GetSequence() != deleted.GetSequence()+1 ||
		live.GetRecords()[0].GetId() != "c" || live.GetSourceGeneration() != initial.GetSourceGeneration() {
		t.Fatalf("resume/live boundary skipped or duplicated sequence: %v", live)
	}
	runtimeTestStop(t, resumed)
}

func TestRuntimePartialCoverageRetainsUnseenRecordsUntilCompleteCollection(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	watch := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 50})
	runtimeTestReply(
		runtimeTestAwait(t, probe.calls, "complete initial collection"),
		runtimeTestRecord("a", 1),
		runtimeTestRecord("b", 1),
	)
	initial, _ := runtimeTestSnapshot(t, watch)
	partial := runtimeTestBatch(runtimeTestRecord("a", 2))
	partial.GetMetadata().Partial = true
	partial.GetMetadata().Limitations = []string{"Native visibility denied for one process"}
	call := runtimeTestAwait(t, probe.calls, "partial collection")
	call.reply <- runtimeTestResult{batch: partial}
	update := runtimeTestAwait(t, watch.batches, "partial update without false deletion")
	if update.GetKind() != v1.EventKind_UPDATE || update.GetSequence() != initial.GetSequence()+1 ||
		len(update.GetRecords()) != 1 ||
		update.GetRecords()[0].GetId() != "a" {
		t.Fatalf("partial collection deleted or reset unseen records: %v", update)
	}
	if update.GetSyncState() != v1.SyncState_PARTIAL || !update.GetMetadata().GetPartial() ||
		len(update.GetMetadata().GetLimitations()) < 2 {
		t.Fatalf("partial update omitted coverage and retention limitations: %v", update)
	}
	retained, err := runtimeTestHistory(t, r, probe.id, initial.GetSequence(), 8)
	if err != nil || len(retained) != 1 || retained[0].GetKind() != v1.EventKind_UPDATE {
		t.Fatalf("partial source journal contains false deletion: %v error=%v", retained, err)
	}
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "restored complete collection"), runtimeTestRecord("a", 2))
	deleted := runtimeTestAwait(t, watch.batches, "confirmed deletion after complete coverage")
	if deleted.GetKind() != v1.EventKind_DELETE || deleted.GetSequence() != update.GetSequence()+1 ||
		len(deleted.GetRecords()) != 1 ||
		deleted.GetRecords()[0].GetId() != "b" {
		t.Fatalf("complete coverage failed to delete retained record: %v", deleted)
	}
	if deleted.GetMetadata().GetPartial() || deleted.GetSyncState() == v1.SyncState_PARTIAL {
		t.Fatalf("complete coverage retained stale partial status: %v", deleted)
	}
	runtimeTestStop(t, watch)
}

func runtimeTestEnumerationMetadata(t *testing.T, batch *v1.Batch, complete *bool) {
	t.Helper()
	if batch.GetSyncState() != v1.SyncState_PARTIAL || !batch.GetMetadata().GetPartial() ||
		len(batch.GetMetadata().GetLimitations()) == 0 {
		t.Fatalf("field caveat or partial status lost: %v", batch)
	}
	wire, err := proto.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	var decoded v1.Batch
	if err = proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	metadata := decoded.GetMetadata()
	reflected := metadata.ProtoReflect()
	field := reflected.Descriptor().Fields().ByName("enumeration_complete")
	if reflected.Has(field) != (complete != nil) {
		t.Fatalf("enumeration completeness presence changed: got=%v want=%v", reflected.Has(field), complete != nil)
	}
	if complete != nil && metadata.GetEnumerationComplete() != *complete {
		t.Fatalf("enumeration completeness value changed: got=%v want=%v", metadata.GetEnumerationComplete(), *complete)
	}
}

func runtimeTestEnumerationCase(t *testing.T, enumerationComplete *bool, wantDelete bool) {
	t.Helper()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	watch := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 50})
	runtimeTestReply(
		runtimeTestAwait(t, probe.calls, "initial enumeration"),
		runtimeTestRecord("a", 1),
		runtimeTestRecord("b", 1),
	)
	initial, _ := runtimeTestSnapshot(t, watch)
	partial := runtimeTestBatch(runtimeTestRecord("a", 2))
	partial.GetMetadata().Partial = true
	partial.GetMetadata().Limitations = []string{"Optional process field unavailable"}
	partial.GetMetadata().EnumerationComplete = enumerationComplete
	call := runtimeTestAwait(t, probe.calls, "enumeration with field caveat")
	call.reply <- runtimeTestResult{batch: partial}
	update := runtimeTestAwait(t, watch.batches, "partial-field update")
	if update.GetKind() != v1.EventKind_UPDATE || update.GetSequence() != initial.GetSequence()+1 ||
		len(update.GetRecords()) != 1 || update.GetRecords()[0].GetId() != "a" {
		t.Fatalf("unexpected partial-field update: %v", update)
	}
	emitted := []*v1.Batch{update}
	if wantDelete {
		deleted := runtimeTestAwait(t, watch.batches, "deletion from complete enumeration")
		if deleted.GetKind() != v1.EventKind_DELETE || deleted.GetSequence() != update.GetSequence()+1 ||
			len(deleted.GetRecords()) != 1 || deleted.GetRecords()[0].GetId() != "b" {
			t.Fatalf("complete enumeration retained unseen identity: %v", deleted)
		}
		emitted = append(emitted, deleted)
	}
	journal, err := runtimeTestHistory(t, r, probe.id, initial.GetSequence(), 8)
	if err != nil || len(journal) != len(emitted) {
		t.Fatalf("enumeration journal: count=%d want=%d error=%v", len(journal), len(emitted), err)
	}
	for i, batch := range journal {
		if !proto.Equal(batch, emitted[i]) {
			t.Fatalf("watch and journal disagree: watch=%v journal=%v", emitted[i], batch)
		}
		runtimeTestEnumerationMetadata(t, batch, enumerationComplete)
	}
	runtimeTestStop(t, watch)
}

func TestRuntimePartialFieldCaveatsRespectEnumerationCompleteness(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                string
		enumerationComplete *bool
		wantDelete          bool
	}{
		{name: "unknown enumeration"},
		{name: "incomplete enumeration", enumerationComplete: new(false)},
		{name: "complete enumeration", enumerationComplete: new(true), wantDelete: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			runtimeTestEnumerationCase(t, test.enumerationComplete, test.wantDelete)
		})
	}
}

func runtimeTestCapabilities(t *testing.T, r *Runtime) map[string]*v1.Capability {
	t.Helper()
	r.mu.Lock()
	for _, g := range r.groups {
		if g.request.GetProbe() == "capabilities" && g.latest != nil && g.latest.err == nil {
			g.latest.batch.CollectionEndUnixNano = time.Now().Add(-2 * r.opts.MinInterval).UnixNano()
		}
	}
	r.mu.Unlock()
	batch := runtimeTestUnary(t, runtimeTestStart(t, r, &v1.Request{Probe: "capabilities"}))
	out := make(map[string]*v1.Capability, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		out[record.GetId()] = record.GetCapability()
	}
	return out
}

func TestRuntimeCapabilitiesDegradeOnCollectionFailureAndRecover(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	failed := runtimeTestStart(t, r, &v1.Request{Probe: probe.id})
	call := runtimeTestAwait(t, probe.calls, "failing native collection")
	call.reply <- runtimeTestResult{err: extension.Status(v1.Code_PERMISSION_DENIED, "native detail must not enter inventory")}
	runtimeTestCode(t, runtimeTestAwait(t, failed.done, "native collection failure"), v1.Code_PERMISSION_DENIED)
	capabilities := runtimeTestCapabilities(t, r)
	degraded := capabilities[probe.id]
	if degraded == nil || degraded.GetStatus() != v1.CapabilityStatus_DEGRADED ||
		!strings.Contains(degraded.GetReason(), "PERMISSION_DENIED") ||
		strings.Contains(degraded.GetReason(), "native detail") {
		t.Fatalf("collection failure missing safe capability degradation: %v", degraded)
	}
	policy := capabilities["process.control"]
	if policy == nil || policy.GetStatus() != v1.CapabilityStatus_CAP_POLICY_DENIED || policy.GetRemediation() == "" {
		t.Fatalf("default action policy absent from capability inventory: %v", policy)
	}
	recovered := runtimeTestStart(t, r, &v1.Request{Probe: probe.id})
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "native collection recovery"), runtimeTestRecord("item", 1))
	runtimeTestUnary(t, recovered)
	available := runtimeTestCapabilities(t, r)[probe.id]
	if available == nil || available.GetStatus() != v1.CapabilityStatus_AVAILABLE || available.GetReason() != "" {
		t.Fatalf("successful collection retained degraded capability: %v", available)
	}
}

func TestRuntimeRejectsInstanceMismatchBeforeStartingCollection(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	for _, q := range []*v1.Request{
		{Probe: probe.id, Operation: v1.Operation_WATCH, AfterSequence: 1, InstanceId: "previous-instance"},
		{Probe: probe.id, Operation: v1.Operation_HISTORY, InstanceId: "previous-instance"},
		{Probe: probe.id, Operation: v1.Operation_WATCH, AfterSequence: 1},
	} {
		h := runtimeTestStart(t, r, q)
		runtimeTestCode(t, runtimeTestAwait(t, h.done, "instance mismatch"), v1.Code_RESYNC_REQUIRED)
	}
	if probe.collections.Load() != 0 {
		t.Fatal("instance mismatch started native collection")
	}
	r.mu.Lock()
	groups := len(r.groups)
	r.mu.Unlock()
	if groups != 0 {
		t.Fatalf("instance mismatch allocated %d collector groups", groups)
	}
}

func TestRuntimeIdleUnaryReadRefreshesStaleSnapshot(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	first := runtimeTestStart(t, r, &v1.Request{Probe: probe.id})
	runtimeTestReply(runtimeTestAwait(t, probe.calls, "first unary collection"), runtimeTestRecord("item", 1))
	runtimeTestUnary(t, first)
	r.mu.Lock()
	for _, g := range r.groups {
		// Age only the completed snapshot; no wall-clock sleep or scheduler race.
		g.latest.batch.CollectionEndUnixNano = time.Now().Add(-2 * r.opts.MinInterval).UnixNano()
		g.next = time.Now().Add(time.Hour)
	}
	r.mu.Unlock()
	second := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_GET, Id: "item"})
	refresh := runtimeTestAwait(t, probe.calls, "stale idle snapshot refresh")
	runtimeTestReply(refresh, runtimeTestRecord("item", 2))
	batch := runtimeTestUnary(t, second)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetProcess().GetRssBytes() != 2 ||
		probe.collections.Load() != 2 {
		t.Fatalf("idle read returned stale snapshot: %v collections=%d", batch, probe.collections.Load())
	}
}

func TestRuntimePagesAreSortedBoundedAndQueryScoped(t *testing.T) {
	t.Parallel()
	batch := runtimeTestBatch(
		runtimeTestRecord("e", 1),
		runtimeTestRecord("b", 1),
		runtimeTestRecord("a", 1),
		runtimeTestRecord("d", 1),
		runtimeTestRecord("c", 1),
	)
	q := &v1.Request{Probe: "processes", Limit: 2}
	key, _ := canonical(q)
	ids := make([]string, 0, len(batch.GetRecords()))
	for pageIndex := range 3 {
		out, err := page(batch, q, key)
		if err != nil || len(out.GetRecords()) > 2 || proto.Size(out) > 512<<10 {
			t.Fatalf("bounded page: %v error=%v", out, err)
		}
		for _, record := range out.GetRecords() {
			ids = append(ids, record.GetId())
		}
		if pageIndex < 2 && out.GetNextCursor() == "" {
			t.Fatal("missing continuation cursor")
		}
		if pageIndex == 2 && out.GetNextCursor() != "" {
			t.Fatal("final page retained continuation cursor")
		}
		q.Cursor = out.GetNextCursor()
	}
	if strings.Join(ids, ",") != "a,b,c,d,e" || batch.GetRecords()[0].GetId() != "e" {
		t.Fatalf("page skipped, duplicated, or mutated snapshot: ids=%v source=%v", ids, batch.GetRecords())
	}
	first, err := page(batch, &v1.Request{Probe: q.GetProbe(), Limit: 1}, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, cursor := range []string{"!not-base64!", "YQ", first.GetNextCursor()} {
		cursorKey := key
		if cursor == first.GetNextCursor() {
			cursorKey, _ = canonical(&v1.Request{Probe: q.GetProbe(), Filter: &v1.Filter{Pid: 99}})
		}
		_, err = page(batch, &v1.Request{Probe: q.GetProbe(), Cursor: cursor}, cursorKey)
		runtimeTestCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
	got, err := page(batch, &v1.Request{Operation: v1.Operation_GET, Id: "d"}, key)
	if err != nil || len(got.GetRecords()) != 1 || got.GetRecords()[0].GetId() != "d" {
		t.Fatalf("get by stable identity: %v error=%v", got, err)
	}
	_, err = page(batch, &v1.Request{Operation: v1.Operation_GET, Id: "missing"}, key)
	runtimeTestCode(t, err, v1.Code_NOT_FOUND)
}

func runtimeTestSizedRecord(id string, wireBytes int) *v1.Record {
	record := runtimeTestRecord(id, 1)
	process := record.GetProcess()
	process.Name = strings.Repeat("x", wireBytes-128)
	for proto.Size(record) != wireBytes {
		delta := wireBytes - proto.Size(record)
		if delta > 0 {
			process.Name += strings.Repeat("x", delta)
		} else {
			process.Name = process.GetName()[:len(process.GetName())+delta]
		}
	}
	return record
}

func TestRuntimePageAndSnapshotBoundsIncludeEncodedEnvelope(t *testing.T) {
	t.Parallel()
	const budget = 512 << 10
	envelope := &v1.Batch{
		Metadata: &v1.Metadata{Source: strings.Repeat("source", 32)}, InstanceId: strings.Repeat("i", 32),
		CollectionStartUnixNano: 100, CollectionEndUnixNano: 200, SourceType: "polling",
		Records: []*v1.Record{runtimeTestSizedRecord("large", budget-8)},
	}
	out, err := page(envelope, &v1.Request{Limit: 1}, "key")
	switch {
	case err != nil:
		runtimeTestCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	case proto.Size(out) > budget:
		t.Errorf("page encoded %d bytes, budget %d", proto.Size(out), budget)
	}
	var oversized int
	err = sendSnapshot(&snapshot{batch: envelope, sequence: 1}, func(batch *v1.Batch) error {
		if proto.Size(batch) > budget {
			oversized = proto.Size(batch)
		}
		return nil
	})
	if oversized != 0 {
		t.Errorf("snapshot encoded %d bytes, budget %d", oversized, budget)
	}
	if err != nil {
		runtimeTestCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}

	left := runtimeTestSizedRecord("a", budget/2-16)
	right := runtimeTestSizedRecord("b", budget/2-16)
	current := map[string]*v1.Record{left.GetId(): left, right.GetId(): right}
	var count int
	for _, delta := range diff(nil, current, envelope) {
		if proto.Size(delta) > budget {
			t.Errorf("delta encoded %d bytes, budget %d", proto.Size(delta), budget)
		}
		count += len(delta.GetRecords())
	}
	if count != len(current) {
		t.Fatalf("bounded diff lost records: got=%d want=%d", count, len(current))
	}
}

func TestRuntimeRejectsMetadataOnlyOversizedFrames(t *testing.T) {
	t.Parallel()
	const budget = 512 << 10
	batch := &v1.Batch{
		Metadata:   &v1.Metadata{Source: strings.Repeat("x", budget)},
		InstanceId: "metadata-only-instance",
		SourceType: "polling",
	}
	t.Run("page", func(t *testing.T) {
		t.Parallel()
		_, err := page(batch, &v1.Request{}, "key")
		runtimeTestCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	})
	t.Run("snapshot", func(t *testing.T) {
		t.Parallel()
		var emitted int
		err := sendSnapshot(&snapshot{batch: batch, sequence: 1}, func(frame *v1.Batch) error {
			emitted++
			if proto.Size(frame) > budget {
				t.Errorf("metadata-only snapshot emitted %d bytes, budget %d", proto.Size(frame), budget)
			}
			return nil
		})
		runtimeTestCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
		if emitted != 0 {
			t.Errorf("metadata-only oversized snapshot emitted %d frames before rejection", emitted)
		}
	})
}

func TestRuntimeSnapshotChunksAndDefaultPagesHaveRecordLimits(t *testing.T) {
	t.Parallel()
	batch := runtimeTestBatch()
	for i := 299; i >= 0; i-- {
		batch.Records = append(batch.GetRecords(), runtimeTestRecord(fmt.Sprintf("%03d", i), 1))
	}
	out, err := page(batch, &v1.Request{}, "key")
	if err != nil || len(out.GetRecords()) != 256 || out.GetNextCursor() == "" {
		t.Fatalf("default page limit: count=%d error=%v", len(out.GetRecords()), err)
	}
	var kinds []v1.EventKind
	var records int
	err = sendSnapshot(&snapshot{batch: batch, sequence: 19}, func(chunk *v1.Batch) error {
		kinds = append(kinds, chunk.GetKind())
		if len(chunk.GetRecords()) > 128 || chunk.GetSequence() != 19 || proto.Size(chunk) > 512<<10 {
			t.Fatalf("unbounded or discontinuous snapshot chunk: %v", chunk)
		}
		records += len(chunk.GetRecords())
		return nil
	})
	if err != nil || records != 300 || len(kinds) != 5 || kinds[0] != v1.EventKind_SNAPSHOT_START ||
		kinds[4] != v1.EventKind_SNAPSHOT_END {
		t.Fatalf("snapshot framing: records=%d kinds=%v error=%v", records, kinds, err)
	}
}

func TestRuntimeRejectsOversizedAndTooFrequentRequests(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestProbe("processes")
	r := runtimeTestNew(t, nil, probe)
	tests := []struct {
		name   string
		change func(*v1.Request)
	}{
		{"page", func(q *v1.Request) { q.Limit = 4097 }},
		{"cursor", func(q *v1.Request) { q.Cursor = strings.Repeat("x", 2049) }},
		{"identity", func(q *v1.Request) { q.Id = strings.Repeat("x", 1025) }},
		{"enrichment count", func(q *v1.Request) { q.Fields = make([]string, 17) }},
		{"enrichment size", func(q *v1.Request) { q.Fields = []string{strings.Repeat("x", 65)} }},
		{"filter", func(q *v1.Request) { q.Filter = &v1.Filter{Port: 65536} }},
		{"timeout", func(q *v1.Request) { q.TimeoutMs = 300001 }},
		{"interval", func(q *v1.Request) { q.Operation = v1.Operation_WATCH; q.IntervalMs = 49 }},
		{"operation", func(q *v1.Request) { q.Operation = v1.Operation(99) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			q := &v1.Request{Probe: probe.id}
			test.change(q)
			h := runtimeTestStart(t, r, q)
			runtimeTestCode(t, runtimeTestAwait(t, h.done, "request rejection"), v1.Code_INVALID_ARGUMENT)
		})
	}
	if probe.collections.Load() != 0 {
		t.Fatal("invalid requests reached native collection")
	}
}

func TestRuntimeCollectorAndSubscriptionLimits(t *testing.T) {
	t.Parallel()
	t.Run("collector groups", func(t *testing.T) {
		t.Parallel()
		probe := newRuntimeTestProbe("processes")
		r := runtimeTestNew(t, &Options{MaxGroups: 1}, probe)
		first := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Filter: &v1.Filter{Pid: 1}})
		call := runtimeTestAwait(t, probe.calls, "first bounded collector")
		second := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Filter: &v1.Filter{Pid: 2}})
		runtimeTestCode(t, runtimeTestAwait(t, second.done, "collector limit"), v1.Code_RESOURCE_EXHAUSTED)
		runtimeTestReply(call, runtimeTestRecord("one", 1))
		runtimeTestUnary(t, first)
		retry := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Filter: &v1.Filter{Pid: 2}})
		runtimeTestReply(runtimeTestAwait(t, probe.calls, "eviction of idle collector"), runtimeTestRecord("two", 2))
		if got := runtimeTestUnary(t, retry).GetRecords()[0].GetId(); got != "two" {
			t.Fatalf("idle collector eviction returned %q", got)
		}
	})
	t.Run("subscriptions", func(t *testing.T) {
		t.Parallel()
		probe := newRuntimeTestProbe("processes")
		r := runtimeTestNew(t, &Options{MaxSubscriptions: 1}, probe)
		first := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 60000})
		runtimeTestReply(
			runtimeTestAwait(t, probe.calls, "first subscription collection"),
			runtimeTestRecord("item", 1),
		)
		runtimeTestSnapshot(t, first)
		second := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: 60000})
		// Keep the shared cache fresh independently of wall-clock scheduling.
		for {
			select {
			case call := <-probe.calls:
				runtimeTestReply(call, runtimeTestRecord("item", 1))
			case err := <-second.done:
				runtimeTestCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
				runtimeTestStop(t, first)
				return
			case <-second.ctx.Done():
				t.Fatal("subscription rejection did not complete")
			}
		}
	})
	t.Run("snapshot bytes", func(t *testing.T) {
		t.Parallel()
		probe := newRuntimeTestProbe("processes")
		r := runtimeTestNew(t, &Options{MaxSnapshotBytes: 1024}, probe)
		h := runtimeTestStart(t, r, &v1.Request{Probe: probe.id})
		record := runtimeTestRecord("large", 1)
		record.GetProcess().Name = strings.Repeat("x", 2048)
		runtimeTestReply(runtimeTestAwait(t, probe.calls, "bounded snapshot collection"), record)
		runtimeTestCode(t, runtimeTestAwait(t, h.done, "snapshot byte limit"), v1.Code_RESOURCE_EXHAUSTED)
	})
}

type runtimeTestActionProbe struct {
	*runtimeTestProbe

	execute    func(context.Context, *v1.Request) (*v1.Batch, error)
	executions atomic.Int32
}

func (p *runtimeTestActionProbe) Execute(ctx context.Context, q *v1.Request) (*v1.Batch, error) {
	p.executions.Add(1)
	return p.execute(ctx, q)
}

func runtimeTestActionRequest(probe string) *v1.Request {
	return &v1.Request{Probe: probe, Operation: v1.Operation_EXECUTE, Action: &v1.Action{
		Process: &v1.ProcessRef{HostId: "host", BootId: "boot", Pid: 42, StartToken: 7}, Signal: 15,
	}}
}

func TestRuntimeActionPolicyDeniesByDefaultAndCannotBeClientGranted(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		id    string
		allow bool
	}{
		{"default deny", "processes", false},
		{"nonprocess action", "other", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			probe := &runtimeTestActionProbe{
				runtimeTestProbe: newRuntimeTestProbe(test.id),
				execute: func(context.Context, *v1.Request) (*v1.Batch, error) {
					return runtimeTestBatch(), nil
				},
			}
			r := runtimeTestNew(t, &Options{AllowProcessControl: test.allow}, probe)
			h := runtimeTestStart(t, r, runtimeTestActionRequest(test.id))
			runtimeTestCode(t, runtimeTestAwait(t, h.done, "server policy denial"), v1.Code_POLICY_DENIED)
			if probe.executions.Load() != 0 {
				t.Fatal("denied action reached native Execute")
			}
		})
	}
}

func TestRuntimeActionConcurrencyLimitReleasesCancelledSlots(t *testing.T) {
	t.Parallel()
	const maxConcurrentActions = 4
	started := make(chan context.Context, 1)
	probe := &runtimeTestActionProbe{
		runtimeTestProbe: newRuntimeTestProbe("processes"),
		execute: func(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
			started <- ctx
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	r := runtimeTestNew(t, &Options{AllowProcessControl: true}, probe)
	handlers := make([]*runtimeTestHandler, 0, maxConcurrentActions)
	for range maxConcurrentActions {
		handlers = append(handlers, runtimeTestStart(t, r, runtimeTestActionRequest(probe.id)))
		runtimeTestAwait(t, started, "authorized concurrent native action")
	}
	rejected := runtimeTestStart(t, r, runtimeTestActionRequest(probe.id))
	runtimeTestCode(t, runtimeTestAwait(t, rejected.done, "action concurrency rejection"), v1.Code_RESOURCE_EXHAUSTED)
	if probe.executions.Load() != maxConcurrentActions {
		t.Fatalf("action limit admitted %d executions", probe.executions.Load())
	}
	runtimeTestStop(t, handlers[0])
	replacement := runtimeTestStart(t, r, runtimeTestActionRequest(probe.id))
	runtimeTestAwait(t, started, "native action reusing cancelled slot")
	for _, h := range handlers[1:] {
		runtimeTestStop(t, h)
	}
	runtimeTestStop(t, replacement)
	if len(r.actions) != 0 {
		t.Fatalf("action slots leaked: %d", len(r.actions))
	}
}

func TestRuntimeActionsRequireIdentityAndHonorBothDeadlineLimits(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		server  time.Duration
		client  uint32
		maximum time.Duration
	}{
		{"client deadline", time.Second, 20, 20 * time.Millisecond},
		{"server deadline", 50 * time.Millisecond, 200, 50 * time.Millisecond},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			deadlines := make(chan time.Duration, 1)
			probe := &runtimeTestActionProbe{
				runtimeTestProbe: newRuntimeTestProbe("processes"),
				execute: func(ctx context.Context, _ *v1.Request) (*v1.Batch, error) {
					deadline, ok := ctx.Deadline()
					if !ok {
						deadlines <- time.Hour
					} else {
						deadlines <- time.Until(deadline)
					}
					<-ctx.Done()
					return nil, ctx.Err()
				},
			}
			r := runtimeTestNew(t, &Options{AllowProcessControl: true, CollectionTimeout: test.server}, probe)
			invalid := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_EXECUTE})
			runtimeTestCode(t, runtimeTestAwait(t, invalid.done, "missing action identity"), v1.Code_INVALID_ARGUMENT)
			q := runtimeTestActionRequest(probe.id)
			q.TimeoutMs = test.client
			h := runtimeTestStart(t, r, q)
			if remaining := runtimeTestAwait(t, deadlines, "effective action deadline"); remaining > test.maximum {
				t.Fatalf("native action deadline = %v, maximum = %v", remaining, test.maximum)
			}
			runtimeTestCode(t, runtimeTestAwait(t, h.done, "bounded native action"), v1.Code_DEADLINE_EXCEEDED)
		})
	}
}

type runtimeTestEventCommand struct {
	batch *v1.Batch
	done  chan error
}

type runtimeTestEventRun struct {
	ctx     context.Context
	request *v1.Request
	events  chan runtimeTestEventCommand
	done    chan struct{}
}

type runtimeTestEventProbe struct {
	*runtimeTestProbe

	runs     chan *runtimeTestEventRun
	runCount atomic.Int32
	holdExit <-chan struct{}
}

func newRuntimeTestEventProbe() *runtimeTestEventProbe {
	base := newRuntimeTestProbe("native.events")
	base.mode = "event"
	return &runtimeTestEventProbe{runtimeTestProbe: base, runs: make(chan *runtimeTestEventRun, 16)}
}

func (p *runtimeTestEventProbe) Run(ctx context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
	p.runCount.Add(1)
	run := &runtimeTestEventRun{
		ctx:     ctx,
		request: runtimeTestClone(q),
		events:  make(chan runtimeTestEventCommand),
		done:    make(chan struct{}),
	}
	defer close(run.done)
	select {
	case p.runs <- run:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		select {
		case <-ctx.Done():
			if p.holdExit != nil {
				<-p.holdExit
			}
			return ctx.Err()
		case command := <-run.events:
			err := emit(command.batch)
			command.done <- err
			if err != nil {
				return err
			}
		}
	}
}

func runtimeTestEmitEvent(t *testing.T, run *runtimeTestEventRun, version uint64) {
	t.Helper()
	batch := runtimeTestBatch(runtimeTestRecord("event", version))
	batch.Kind = v1.EventKind_CREATE
	batch.SourceType = "kernel"
	command := runtimeTestEventCommand{batch: batch, done: make(chan error, 1)}
	timer := time.NewTimer(runtimeTestWaitLimit)
	defer timer.Stop()
	select {
	case run.events <- command:
	case <-run.ctx.Done():
		t.Fatalf("native run cancelled before event: %v", run.ctx.Err())
	case <-timer.C:
		t.Fatal("timed out sending native event")
	}
	if err := runtimeTestAwait(t, command.done, "native event append"); err != nil {
		t.Fatalf("native event append: %v", err)
	}
}

func TestRuntimeNativeEventProbeSharesRunAndCancelsOnlyLastSubscription(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestEventProbe()
	r := runtimeTestNew(t, nil, probe)
	first := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH})
	run := runtimeTestAwait(t, probe.runs, "first native event run")
	second := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH})
	runtimeTestState(t, r, "shared native event subscribers", func() bool { return r.subscriptions == 2 })
	runtimeTestEmitEvent(t, run, 1)
	initial := runtimeTestAwait(t, first.batches, "first shared native event")
	shared := runtimeTestAwait(t, second.batches, "second shared native event")
	if initial.GetSequence() != 1 || initial.GetInstanceId() != r.InstanceID() ||
		initial.GetSourceType() != "kernel" || initial.GetKind() != v1.EventKind_CREATE ||
		initial.GetSourceGeneration() == "" {
		t.Fatalf("native event envelope: %v", initial)
	}
	if !proto.Equal(initial, shared) {
		t.Fatalf("shared native source changed sequence, generation, or payload: first=%v second=%v", initial, shared)
	}
	if probe.runCount.Load() != 1 || probe.collections.Load() != 0 {
		t.Fatalf("native source not shared: runs=%d collects=%d", probe.runCount.Load(), probe.collections.Load())
	}
	runtimeTestStop(t, first)
	if run.ctx.Err() != nil {
		t.Fatal("first subscription cancelled shared native source")
	}
	runtimeTestEmitEvent(t, run, 2)
	if batch := runtimeTestAwait(t, second.batches, "independent native subscriber"); batch.GetSequence() != 2 {
		t.Fatalf("independent native subscriber skipped sequence: %v", batch)
	}
	runtimeTestStop(t, second)
	runtimeTestAwait(t, run.ctx.Done(), "last native subscription cancellation")
	runtimeTestAwait(t, run.done, "native resource cleanup")
	runtimeTestState(t, r, "native source stopped", func() bool {
		return runtimeTestIdleGroupsLocked(r)
	})

	resumed := runtimeTestStart(
		t,
		r,
		&v1.Request{
			Probe: probe.id, Operation: v1.Operation_WATCH, InstanceId: r.InstanceID(), AfterSequence: 1,
			SourceGeneration: initial.GetSourceGeneration(),
		},
	)
	secondRun := runtimeTestAwait(t, probe.runs, "restarted native event run")
	replay := runtimeTestAwait(t, resumed.batches, "native event replay")
	if replay.GetSequence() != 2 || replay.GetKind() != v1.EventKind_CREATE ||
		replay.GetRecords()[0].GetProcess().GetRssBytes() != 2 ||
		replay.GetSourceGeneration() != initial.GetSourceGeneration() {
		t.Fatalf("native replay changed sequence or payload: %v", replay)
	}
	runtimeTestEmitEvent(t, secondRun, 3)
	if live := runtimeTestAwait(
		t,
		resumed.batches,
		"live native event after replay",
	); live.GetSequence() != 3 ||
		live.GetSourceGeneration() != initial.GetSourceGeneration() {
		t.Fatalf("native source restart reset sequence: %v", live)
	}
	page, err := runtimeTestHistory(t, r, probe.id, 1, 1)
	if err != nil || len(page) != 1 || page[0].GetSequence() != 2 {
		t.Fatalf("native history page: %v error=%v", page, err)
	}
	page, err = runtimeTestHistory(t, r, probe.id, 2, 1)
	if err != nil || len(page) != 1 || page[0].GetSequence() != 3 {
		t.Fatalf("native history cursor: %v error=%v", page, err)
	}
	runtimeTestStop(t, resumed)
	runtimeTestAwait(t, secondRun.done, "restarted native source cleanup")
}

func TestRuntimeNativeRejoinDuringCancelledRunTeardownStartsFreshRun(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestEventProbe()
	release := make(chan struct{})
	probe.holdExit = release
	r := runtimeTestNew(t, nil, probe)
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	first := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH})
	oldRun := runtimeTestAwait(t, probe.runs, "native run before teardown")
	runtimeTestStop(t, first)
	runtimeTestAwait(t, oldRun.ctx.Done(), "native teardown cancellation")
	rejoined := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH})
	runtimeTestState(t, r, "new caller waiting during native teardown", func() bool {
		for _, g := range r.groups {
			return g.refs == 1
		}
		return false
	})
	releaseOnce.Do(func() { close(release) })
	runtimeTestAwait(t, oldRun.done, "old native run teardown")
	newRun := runtimeTestAwait(t, probe.runs, "fresh native run after rejoin")
	runtimeTestEmitEvent(t, newRun, 1)
	batch := runtimeTestAwait(t, rejoined.batches, "event after teardown rejoin")
	if batch.GetSequence() != 1 || batch.GetRecords()[0].GetProcess().GetRssBytes() != 1 {
		t.Fatalf("rejoined source inherited cancelled run: %v", batch)
	}
	runtimeTestStop(t, rejoined)
	runtimeTestAwait(t, newRun.done, "rejoined native cleanup")
}

func TestRuntimeNativeHistoryExpiryRequiresExplicitResync(t *testing.T) {
	t.Parallel()
	probe := newRuntimeTestEventProbe()
	r := runtimeTestNew(t, &Options{History: history.Limits{MaxRecords: 2}}, probe)
	watch := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH})
	run := runtimeTestAwait(t, probe.runs, "bounded native source")
	for sequence := uint64(1); sequence <= 4; sequence++ {
		runtimeTestEmitEvent(t, run, sequence)
		batch := runtimeTestAwait(t, watch.batches, "bounded native event")
		if batch.GetSequence() != sequence {
			t.Fatalf("native sequence = %d, want %d", batch.GetSequence(), sequence)
		}
	}
	_, err := runtimeTestHistory(t, r, probe.id, 1, 1)
	runtimeTestCode(t, err, v1.Code_RESYNC_REQUIRED)
	replay, err := runtimeTestHistory(t, r, probe.id, 2, 1)
	if err != nil || len(replay) != 1 || replay[0].GetSequence() != 3 {
		t.Fatalf("retained native suffix: %v error=%v", replay, err)
	}
	resumed := runtimeTestStart(
		t,
		r,
		&v1.Request{
			Probe: probe.id, Operation: v1.Operation_WATCH, InstanceId: r.InstanceID(), AfterSequence: 1,
			SourceGeneration: replay[0].GetSourceGeneration(),
		},
	)
	runtimeTestCode(t, runtimeTestAwait(t, resumed.done, "expired native resume"), v1.Code_RESYNC_REQUIRED)
	if run.ctx.Err() != nil {
		t.Fatal("expired resume cancelled independent native subscription")
	}
	runtimeTestStop(t, watch)
	runtimeTestAwait(t, run.done, "bounded native source cleanup")
}

func TestRuntimeNativeFrameBoundIncludesBrokerInstance(t *testing.T) {
	t.Parallel()
	const budget = 512 << 10
	probe := newRuntimeTestEventProbe()
	r := runtimeTestNew(t, &Options{History: history.Limits{MaxBytes: 1 << 20}}, probe)
	watch := runtimeTestStart(t, r, &v1.Request{Probe: probe.id, Operation: v1.Operation_WATCH})
	run := runtimeTestAwait(t, probe.runs, "native frame boundary source")
	batch := runtimeTestBatch(runtimeTestSizedRecord("event", budget-32))
	batch.Kind = v1.EventKind_CREATE
	batch.SourceType = "kernel"
	if proto.Size(batch) > budget {
		t.Fatalf("native fixture already exceeds frame budget: %d", proto.Size(batch))
	}
	command := runtimeTestEventCommand{batch: batch, done: make(chan error, 1)}
	timer := time.NewTimer(runtimeTestWaitLimit)
	defer timer.Stop()
	select {
	case run.events <- command:
	case <-timer.C:
		t.Fatal("timed out sending native boundary event")
	}
	err := runtimeTestAwait(t, command.done, "bounded native event append")
	if err != nil {
		runtimeTestCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
		runtimeTestCode(t, runtimeTestAwait(t, watch.done, "native frame rejection"), v1.Code_RESOURCE_EXHAUSTED)
		return
	}
	received := runtimeTestAwait(t, watch.batches, "bounded native event")
	if proto.Size(received) > budget {
		t.Errorf("native event encoded %d bytes after adding instance, budget %d", proto.Size(received), budget)
	}
	runtimeTestStop(t, watch)
}

func benchmarkRuntimeStates(records int) (map[string]*v1.Record, map[string]*v1.Record, *v1.Batch) {
	old := make(map[string]*v1.Record, records)
	current := make(map[string]*v1.Record, records)
	for i := range records {
		record := runtimeTestRecord(fmt.Sprintf("process-%06d", i), 1<<20)
		process := record.GetProcess()
		executable := "/usr/local/bin/native-worker"
		process.Executable = &executable
		process.Arguments = []string{
			"native-worker",
			"--config=/etc/native-worker.conf",
			strings.Repeat("stable-argument", 16),
		}
		process.Cgroup = "/workloads/worker.slice/service.scope"
		metrics := struct {
			threads   uint32
			cpuUserNs uint64
		}{threads: 8, cpuUserNs: 123456}
		process.Threads = &metrics.threads
		process.CpuUserNs = &metrics.cpuUserNs
		old[record.GetId()] = record
		changed := runtimeTestClone(record)
		*changed.GetProcess().RssBytes += 4096
		*changed.GetProcess().CpuUserNs += 100
		current[record.GetId()] = changed
	}
	return old, current, &v1.Batch{
		Metadata:         &v1.Metadata{Source: "processes"},
		InstanceId:       "benchmark-instance",
		SourceGeneration: "benchmark-source",
		SourceType:       "polling",
	}
}

// This benchmark compares the existing complete-record deltas with a candidate
// changed-fields representation. Both payloads use real generated protobuf
// encoders. The candidate additionally encodes one FieldMask per changed record;
// it is not a new runtime wire format or a claim of merge-safe production deltas.
func BenchmarkRuntimeDiffRepresentation(b *testing.B) {
	const (
		chunkRecords         = 128
		largeSnapshotRecords = 1024
	)
	for _, records := range []int{1, chunkRecords, largeSnapshotRecords} {
		old, current, envelope := benchmarkRuntimeStates(records)
		for _, changedFields := range []bool{false, true} {
			name := "full_records"
			if changedFields {
				name = "changed_fields"
			}
			b.Run(fmt.Sprintf("records=%d/%s", records, name), func(b *testing.B) {
				b.ReportAllocs()
				var encodedBytes int
				for range b.N {
					var err error
					encodedBytes, err = benchmarkRuntimeEncodeDeltas(old, current, envelope, changedFields)
					if err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(encodedBytes), "wire-B/op")
			})
		}
	}
}

func benchmarkRuntimeEncodeDeltas(
	old, current map[string]*v1.Record,
	envelope *v1.Batch,
	changedFields bool,
) (int, error) {
	var encodedBytes int
	for _, delta := range diff(old, current, envelope) {
		if changedFields {
			var maskBytes int
			var err error
			delta, maskBytes, err = benchmarkRuntimeChangedFields(old, delta)
			if err != nil {
				return 0, err
			}
			encodedBytes += maskBytes
		}
		wire, err := proto.Marshal(delta)
		if err != nil {
			return 0, err
		}
		encodedBytes += len(wire)
	}
	return encodedBytes, nil
}

func benchmarkRuntimeChangedFields(old map[string]*v1.Record, delta *v1.Batch) (*v1.Batch, int, error) {
	partial := copyEnvelope(delta)
	partial.Kind = delta.GetKind()
	partial.Records = make([]*v1.Record, 0, len(delta.GetRecords()))
	var maskBytes int
	for _, record := range delta.GetRecords() {
		before, after := old[record.GetId()].GetProcess(), record.GetProcess()
		value, mask := benchmarkRuntimeProcessChanges(before, after)
		partial.Records = append(partial.GetRecords(), &v1.Record{
			Id: record.GetId(), Value: &v1.Record_Process{Process: value},
		})
		wire, err := proto.Marshal(mask)
		if err != nil {
			return nil, 0, err
		}
		maskBytes += len(wire)
	}
	return partial, maskBytes, nil
}

func benchmarkRuntimeProcessChanges(before, after *v1.Process) (*v1.Process, *fieldmaskpb.FieldMask) {
	const changedFieldCount = 2
	value := &v1.Process{}
	mask := &fieldmaskpb.FieldMask{Paths: make([]string, 0, changedFieldCount)}
	metrics := struct{ rssBytes, cpuUserNs uint64 }{
		rssBytes: after.GetRssBytes(), cpuUserNs: after.GetCpuUserNs(),
	}
	beforeRSS, afterRSS := before != nil && before.RssBytes != nil, after != nil && after.RssBytes != nil
	beforeCPU, afterCPU := before != nil && before.CpuUserNs != nil, after != nil && after.CpuUserNs != nil
	if beforeRSS != afterRSS || before.GetRssBytes() != after.GetRssBytes() {
		if afterRSS {
			value.RssBytes = &metrics.rssBytes
		}
		mask.Paths = append(mask.GetPaths(), "process.rss_bytes")
	}
	if beforeCPU != afterCPU || before.GetCpuUserNs() != after.GetCpuUserNs() {
		if afterCPU {
			value.CpuUserNs = &metrics.cpuUserNs
		}
		mask.Paths = append(mask.GetPaths(), "process.cpu_user_ns")
	}
	return value, mask
}

func runtimeTestSourceSequences(t *testing.T, initial *v1.Batch, instance string, batches ...*v1.Batch) {
	t.Helper()
	for i, batch := range batches {
		if batch.GetSequence() != initial.GetSequence()+uint64(i)+1 || batch.GetInstanceId() != instance ||
			batch.GetSourceType() != "polling" || batch.GetSourceGeneration() != initial.GetSourceGeneration() {
			t.Fatalf("invalid source sequence/envelope: %v", batch)
		}
	}
}

func runtimeObservationRequest() *v1.Request {
	return &v1.Request{
		Probe: filesystemObserveID, Operation: v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
		FilesystemObserve: &v1.FilesystemObserveRequest{
			ContractVersion: 1,
			Target: &v1.FilesystemTarget{
				Root: &v1.FilesystemRootRef{Id: "fixture", Generation: "root-generation"},
				Path: &v1.FilesystemPath{Encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES},
			},
		},
	}
}

func TestFilesystemObservationRejectsMixedRequestsBeforeDispatch(t *testing.T) {
	t.Parallel()
	mutations := map[string]func(*v1.Request){
		"wrong probe":       func(q *v1.Request) { q.Probe = diagnosticsProbeID },
		"missing payload":   func(q *v1.Request) { q.FilesystemObserve = nil },
		"missing version":   func(q *v1.Request) { q.FilesystemObserve.ContractVersion = 0 },
		"unknown version":   func(q *v1.Request) { q.FilesystemObserve.ContractVersion = 2 },
		"unary filesystem":  func(q *v1.Request) { q.Filesystem = &v1.FilesystemRequest{} },
		"service control":   func(q *v1.Request) { q.ServiceControl = &v1.ServiceControlRequest{} },
		"record selector":   func(q *v1.Request) { q.Id = "record" },
		"record limit":      func(q *v1.Request) { q.Limit = 1 },
		"cursor":            func(q *v1.Request) { q.Cursor = "cursor" },
		"sampling interval": func(q *v1.Request) { q.IntervalMs = 1 },
		"enrichment":        func(q *v1.Request) { q.Fields = []string{"field"} },
		"filter":            func(q *v1.Request) { q.Filter = &v1.Filter{} },
		"action":            func(q *v1.Request) { q.Action = &v1.Action{} },
		"replay":            func(q *v1.Request) { q.AfterSequence = 1 },
		"instance resume":   func(q *v1.Request) { q.InstanceId = "prior-instance" },
		"source resume":     func(q *v1.Request) { q.SourceGeneration = "prior-source" },
		"unknown operation": func(q *v1.Request) { q.Operation = v1.Operation_OPERATION_FILESYSTEM_OBSERVE + 1 },
		"unknown selectors": func(q *v1.Request) { q.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01}) },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := runtimeObservationRequest()
			mutate(request)
			// No services exist: envelope rejection must precede native dispatch,
			// telemetry lookup, publication, and history admission.
			r := &Runtime{ctx: t.Context()}
			emitted := false
			err := r.Handle(t.Context(), request, func(*v1.Batch) error {
				emitted = true
				return nil
			})
			runtimeTestCode(t, err, v1.Code_INVALID_ARGUMENT)
			if emitted || r.active.Load() != 0 || len(r.groups) != 0 || r.collections.Load() != 0 {
				t.Fatal("invalid observation request admitted work or published output")
			}
		})
	}
	if err := validate(runtimeObservationRequest()); err != nil {
		t.Fatalf("dedicated version1 envelope rejected: %v", err)
	}
}

func TestFilesystemObservationPayloadCannotEnterOtherOperations(t *testing.T) {
	t.Parallel()
	operations := []v1.Operation{
		v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH, v1.Operation_EXECUTE,
		v1.Operation_HISTORY, v1.Operation_OPERATION_FILESYSTEM, v1.Operation_OPERATION_SERVICE_CONTROL,
	}
	for _, operation := range operations {
		for _, keepPayload := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/payload=%t", operation, keepPayload), func(t *testing.T) {
				t.Parallel()
				request := runtimeObservationRequest()
				request.Operation = operation
				if keepPayload {
					request.Probe = diagnosticsProbeID
					if operation == v1.Operation_OPERATION_FILESYSTEM {
						request.Probe = filesystemProbeID
						request.Filesystem = &v1.FilesystemRequest{
							Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}},
						}
					}
					if operation == v1.Operation_OPERATION_SERVICE_CONTROL {
						request.Probe = serviceControlID
						request.ServiceControl = &v1.ServiceControlRequest{}
					}
				} else {
					request.FilesystemObserve = nil
				}
				r := &Runtime{ctx: t.Context()}
				err := r.Handle(t.Context(), request, func(*v1.Batch) error {
					t.Error("cross-domain request emitted output")
					return nil
				})
				runtimeTestCode(t, err, v1.Code_INVALID_ARGUMENT)
			})
		}
	}
}

func TestFilesystemObservationCapabilityIsReservedAndSeparate(t *testing.T) {
	t.Parallel()
	_, err := New(t.Context(), nil, newRuntimeTestProbe(filesystemObserveID))
	runtimeTestCode(t, err, v1.Code_INVALID_ARGUMENT)
	r := runtimeTestNew(t, nil)
	batch, err := (&capabilityProbe{runtime: r}).Collect(t.Context(), &v1.Request{})
	if err != nil {
		t.Fatal(err)
	}
	capabilities := make(map[string]*v1.Capability)
	for _, record := range batch.GetRecords() {
		capabilities[record.GetId()] = record.GetCapability()
	}
	ordinary, observation := capabilities[filesystemProbeID], capabilities[filesystemObserveID]
	if ordinary == nil || !proto.Equal(ordinary, r.filesystem.Capability()) ||
		observation == nil || !proto.Equal(observation, r.filesystem.ObservationCapability()) {
		t.Fatalf("filesystem capability inventory did not come from separate service surfaces: %v", batch)
	}
	if operations := ordinary.GetDescriptor_().GetOperations(); len(operations) != 1 ||
		operations[0] != v1.Operation_OPERATION_FILESYSTEM {
		t.Fatalf("ordinary filesystem capability gained observation authority: %v", ordinary)
	}
	if operations := observation.GetDescriptor_().GetOperations(); len(operations) != 1 ||
		operations[0] != v1.Operation_OPERATION_FILESYSTEM_OBSERVE {
		t.Fatalf("observation capability advertises ordinary telemetry or unary operations: %v", observation)
	}
}

func runtimeObservationBatch() *v1.Batch {
	return &v1.Batch{
		Sequence: 1, SourceGeneration: "native-observation-source",
		FilesystemObservation: &v1.FilesystemObservation{
			ContractVersion: 1, Target: runtimeObservationRequest().GetFilesystemObserve().GetTarget(),
			ObservedAtUnixNano: 1,
			Update: &v1.FilesystemObservation_Ready{Ready: &v1.FilesystemObservationReady{
				Backend: "fixture", DirectoryIdentity: []byte("held-directory"),
				Limitations: []string{"Invalidation only"}, MaxObservations: 2, MaxPathComponents: 32,
			}},
		},
	}
}

func TestFilesystemObservationForwardingAddsOnlyInstance(t *testing.T) {
	t.Parallel()
	r := &Runtime{instance: "runtime-instance"}
	native := runtimeObservationBatch()
	before := proto.CloneOf(native)
	want := proto.CloneOf(native)
	want.InstanceId = r.instance
	var forwarded *v1.Batch
	err := r.emitFilesystemObservation(native, func(batch *v1.Batch) error {
		forwarded = batch
		return nil
	})
	if err != nil || !proto.Equal(forwarded, want) || !proto.Equal(native, before) {
		t.Fatalf("runtime changed native observation truth: forwarded=%v native=%v error=%v", forwarded, native, err)
	}
	if len(r.groups) != 0 || r.snapshotBytes != 0 || r.publicationBytes != 0 {
		t.Fatal("observation entered telemetry publication or retained history")
	}
}

func TestFilesystemObservationRejectsMixedNativeEnvelopes(t *testing.T) {
	t.Parallel()
	mutations := map[string]func(*v1.Batch){
		"missing observation": func(batch *v1.Batch) { batch.FilesystemObservation = nil },
		"missing source":      func(batch *v1.Batch) { batch.SourceGeneration = "" },
		"missing sequence":    func(batch *v1.Batch) { batch.Sequence = 0 },
		"native instance":     func(batch *v1.Batch) { batch.InstanceId = "forged" },
		"metadata":            func(batch *v1.Batch) { batch.Metadata = &v1.Metadata{} },
		"records":             func(batch *v1.Batch) { batch.Records = []*v1.Record{{Id: "record"}} },
		"cursor":              func(batch *v1.Batch) { batch.NextCursor = "cursor" },
		"event kind":          func(batch *v1.Batch) { batch.Kind = v1.EventKind_UPDATE },
		"telemetry sync":      func(batch *v1.Batch) { batch.SyncState = v1.SyncState_PARTIAL },
		"lost events":         func(batch *v1.Batch) { batch.Lost = 1 },
		"collection start":    func(batch *v1.Batch) { batch.CollectionStartUnixNano = 1 },
		"collection end":      func(batch *v1.Batch) { batch.CollectionEndUnixNano = 1 },
		"sampling interval":   func(batch *v1.Batch) { batch.IntervalMs = 1 },
		"telemetry source":    func(batch *v1.Batch) { batch.SourceType = eventSourceMode },
		"unary filesystem":    func(batch *v1.Batch) { batch.Filesystem = &v1.FilesystemResult{} },
		"service control":     func(batch *v1.Batch) { batch.ServiceControl = &v1.ServiceControlResult{} },
		"unknown fields":      func(batch *v1.Batch) { batch.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01}) },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			batch := runtimeObservationBatch()
			mutate(batch)
			r := &Runtime{instance: "runtime-instance"}
			emitted := false
			err := r.emitFilesystemObservation(batch, func(*v1.Batch) error {
				emitted = true
				return nil
			})
			runtimeTestCode(t, err, v1.Code_INTERNAL)
			if emitted {
				t.Fatal("mixed-domain observation reached transport")
			}
		})
	}
	r := &Runtime{instance: "runtime-instance"}
	err := r.emitFilesystemObservation(nil, func(*v1.Batch) error {
		t.Error("nil observation reached transport")
		return nil
	})
	runtimeTestCode(t, err, v1.Code_INTERNAL)
}

func TestFilesystemObservationReservesRuntimeEnvelopeBudget(t *testing.T) {
	t.Parallel()
	for _, budget := range []int{1, filesystemEnvelopeBytes} {
		r := &Runtime{ctx: t.Context()}
		err := r.Handle(extension.WithResponseBudget(t.Context(), budget), runtimeObservationRequest(),
			func(*v1.Batch) error {
				t.Error("undersized response budget admitted an observation")
				return nil
			})
		runtimeTestCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
	r := &Runtime{instance: "runtime-instance"}
	batch := runtimeObservationBatch()
	withInstance := proto.CloneOf(batch)
	withInstance.InstanceId = r.instance
	budget := proto.Size(withInstance) - 1
	output := r.countOutput(extension.WithResponseBudget(t.Context(), budget), func(*v1.Batch) error {
		t.Error("observation exceeded authoritative transport response budget")
		return nil
	})
	runtimeTestCode(t, r.emitFilesystemObservation(batch, output), v1.Code_RESOURCE_EXHAUSTED)
	if r.encoded.Load() != 0 {
		t.Fatal("rejected observation was accounted as delivered")
	}
}
