package runtime_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/tracing"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	securityWaitTimeout      = 3 * time.Second
	securitySamplingInterval = 50 * time.Millisecond
	securitySamplingMillis   = 50
	securityQueueDepth       = 16
	securityFirstPID         = 42
	securitySecondPID        = 43
	securityNativeLatency    = 10
	securitySlowLatency      = 500
	securitySecondBatchLimit = 2
	securityPartialCaveats   = 2
	securityVisiblePID       = 44
)

type securityCollection struct {
	ctx     context.Context
	request *v1.Request
	reply   chan *v1.Batch
}

type securityProbe struct {
	id    string
	calls chan securityCollection
}

func newSecurityProbe(id string) *securityProbe {
	return &securityProbe{id: id, calls: make(chan securityCollection, securityQueueDepth)}
}

func (p *securityProbe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id: p.id, Mode: "polling",
		Operations: []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH, v1.Operation_HISTORY},
	}
}

func (p *securityProbe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_AVAILABLE}
}

func (p *securityProbe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	call := securityCollection{ctx: ctx, request: proto.CloneOf(request), reply: make(chan *v1.Batch, 1)}
	select {
	case p.calls <- call:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case batch := <-call.reply:
		return batch, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type securityHandler struct {
	cancel  context.CancelFunc
	batches chan *v1.Batch
	done    chan error
}

func newSecurityRuntime(t *testing.T, options brokerruntime.Options, probes ...extension.Probe) *brokerruntime.Runtime {
	t.Helper()
	if options.MinInterval == 0 {
		options.MinInterval = securitySamplingInterval
	}
	runtime, err := brokerruntime.New(t.Context(), options, probes...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := runtime.Close(); closeErr != nil {
			t.Errorf("Close: %v", closeErr)
		}
	})

	return runtime
}

func startSecurityHandler(t *testing.T, runtime *brokerruntime.Runtime, request *v1.Request) *securityHandler {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	handler := &securityHandler{
		cancel: cancel, batches: make(chan *v1.Batch, securityQueueDepth), done: make(chan error, 1),
	}
	t.Cleanup(cancel)
	go func() {
		handler.done <- runtime.Handle(ctx, request, func(batch *v1.Batch) error {
			select {
			case handler.batches <- proto.CloneOf(batch):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()

	return handler
}

func awaitSecurity[T any](t *testing.T, values <-chan T, description string) T {
	t.Helper()
	timer := time.NewTimer(securityWaitTimeout)
	defer timer.Stop()
	select {
	case value := <-values:
		return value
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", description)
		var zero T
		return zero
	}
}

func stopSecurityHandler(t *testing.T, handler *securityHandler) {
	t.Helper()
	handler.cancel()
	if err := awaitSecurity(t, handler.done, "handler cancellation"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled handler returned %v", err)
	}
}

func securityRecord(id string) *v1.Record {
	return &v1.Record{Id: id, Value: &v1.Record_Process{Process: &v1.Process{Name: id}}}
}

func securityBatch(records ...*v1.Record) *v1.Batch {
	return &v1.Batch{Metadata: &v1.Metadata{Source: "security.native"}, Records: records}
}

func completeSecurityUnary(
	t *testing.T,
	runtime *brokerruntime.Runtime,
	probe *securityProbe,
	request *v1.Request,
	records ...*v1.Record,
) *v1.Batch {
	t.Helper()
	handler := startSecurityHandler(t, runtime, request)
	call := awaitSecurity(t, probe.calls, "unary collection")
	if call.request.GetSourceGeneration() != "" {
		t.Fatal("native collection inherited a resume generation")
	}
	call.reply <- securityBatch(records...)
	batch := awaitSecurity(t, handler.batches, "unary result")
	if err := awaitSecurity(t, handler.done, "unary completion"); err != nil {
		t.Fatalf("unary request failed: %v", err)
	}

	return batch
}

func readSecuritySnapshot(t *testing.T, handler *securityHandler) *v1.Batch {
	t.Helper()
	start := awaitSecurity(t, handler.batches, "snapshot start")
	if start.GetKind() != v1.EventKind_SNAPSHOT_START || start.GetSourceGeneration() == "" {
		t.Fatalf("missing snapshot generation or start: %v", start)
	}
	for {
		batch := awaitSecurity(t, handler.batches, "snapshot chunk or end")
		if batch.GetInstanceId() != start.GetInstanceId() ||
			batch.GetSourceGeneration() != start.GetSourceGeneration() || batch.GetSequence() != start.GetSequence() {
			t.Fatalf("unstable snapshot boundary: start=%v next=%v", start, batch)
		}
		if batch.GetKind() == v1.EventKind_SNAPSHOT_END {
			return batch
		}
		if batch.GetKind() != v1.EventKind_SNAPSHOT {
			t.Fatalf("unexpected snapshot event: %v", batch)
		}
	}
}

func rejectSecurityResume(t *testing.T, runtime *brokerruntime.Runtime, request *v1.Request) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), securityWaitTimeout)
	defer cancel()
	var emitted int
	err := runtime.Handle(ctx, request, func(*v1.Batch) error {
		emitted++
		return nil
	})
	if brokerruntime.SafeError(err).GetCode() != v1.Code_RESYNC_REQUIRED || emitted != 0 {
		t.Fatalf("resume must reject before delivery: error=%v emitted=%d request=%v", err, emitted, request)
	}
}

func TestRuntimeSecurityEvictedGenerationCannotResumeRecreatedQuery(t *testing.T) {
	t.Parallel()
	probe := newSecurityProbe("processes")
	runtime := newSecurityRuntime(t, brokerruntime.Options{MaxGroups: 1}, probe)
	query := &v1.Request{Probe: probe.id, Filter: &v1.Filter{Pid: securityFirstPID}}
	first := completeSecurityUnary(t, runtime, probe, query, securityRecord("old"))
	other := completeSecurityUnary(t, runtime, probe, &v1.Request{
		Probe: probe.id, Filter: &v1.Filter{Pid: securitySecondPID},
	}, securityRecord("other"))
	current := completeSecurityUnary(t, runtime, probe, query, securityRecord("new"))
	if first.GetSourceGeneration() == "" || first.GetSourceGeneration() == current.GetSourceGeneration() ||
		other.GetSourceGeneration() == current.GetSourceGeneration() {
		t.Fatalf("group generation reused: first=%v other=%v current=%v", first, other, current)
	}
	if first.GetInstanceId() != current.GetInstanceId() || current.GetInstanceId() != runtime.InstanceID() {
		t.Fatal("source eviction changed the broker instance ID")
	}
	for _, operation := range []v1.Operation{v1.Operation_WATCH, v1.Operation_HISTORY} {
		resume := proto.CloneOf(query)
		resume.Operation = operation
		resume.InstanceId = runtime.InstanceID()
		resume.SourceGeneration = first.GetSourceGeneration()
		resume.AfterSequence = 1
		rejectSecurityResume(t, runtime, resume)
		resume.SourceGeneration = ""
		rejectSecurityResume(t, runtime, resume)
	}

	resume := proto.CloneOf(query)
	resume.Operation = v1.Operation_WATCH
	resume.IntervalMs = securitySamplingMillis
	resume.InstanceId = runtime.InstanceID()
	resume.SourceGeneration = current.GetSourceGeneration()
	resume.AfterSequence = 1
	handler := startSecurityHandler(t, runtime, resume)
	call := awaitSecurity(t, probe.calls, "collection after valid resume")
	call.reply <- securityBatch(securityRecord("replacement"))
	update := awaitSecurity(t, handler.batches, "live event after valid resume")
	if update.GetKind() != v1.EventKind_CREATE || update.GetSequence() != resume.GetAfterSequence()+1 ||
		update.GetSourceGeneration() != current.GetSourceGeneration() || update.GetRecords()[0].GetId() != "replacement" {
		t.Fatalf("valid resume did not continue the current generation: %v", update)
	}
	stopSecurityHandler(t, handler)
}

func TestRuntimeSecurityMissingGenerationCannotStartUnobservedHistory(t *testing.T) {
	t.Parallel()
	probe := newSecurityProbe("processes")
	runtime := newSecurityRuntime(t, brokerruntime.Options{}, probe)
	for _, operation := range []v1.Operation{v1.Operation_WATCH, v1.Operation_HISTORY} {
		rejectSecurityResume(t, runtime, &v1.Request{
			Probe: probe.id, Operation: operation, InstanceId: runtime.InstanceID(), AfterSequence: 1,
		})
		rejectSecurityResume(t, runtime, &v1.Request{
			Probe: probe.id, Operation: operation, InstanceId: runtime.InstanceID(), SourceGeneration: "expired",
		})
	}
	select {
	case call := <-probe.calls:
		t.Fatalf("invalid resume started native collection: %v", call.request)
	default:
	}
}

func assertSecurityCoverageUpdate(t *testing.T, batch, previous *v1.Batch, state v1.SyncState) {
	t.Helper()
	if batch.GetKind() != v1.EventKind_UPDATE || len(batch.GetRecords()) != 0 ||
		batch.GetSequence() != previous.GetSequence()+1 || batch.GetSyncState() != state ||
		batch.GetSourceGeneration() != previous.GetSourceGeneration() {
		t.Fatalf("coverage change was not an ordered empty update: previous=%v batch=%v", previous, batch)
	}
}

func securityHistory(
	t *testing.T,
	runtime *brokerruntime.Runtime,
	probe string,
	boundary *v1.Batch,
	limit uint32,
) []*v1.Batch {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), securityWaitTimeout)
	defer cancel()
	var batches []*v1.Batch
	err := runtime.Handle(ctx, &v1.Request{
		Probe: probe, Operation: v1.Operation_HISTORY, Limit: limit,
		InstanceId: boundary.GetInstanceId(), SourceGeneration: boundary.GetSourceGeneration(),
		AfterSequence: boundary.GetSequence(),
	}, func(batch *v1.Batch) error {
		batches = append(batches, proto.CloneOf(batch))
		return nil
	})
	if err != nil {
		t.Fatalf("history replay: %v", err)
	}

	return batches
}

func TestRuntimeSecurityCoverageOnlyTransitionsAreJournaled(t *testing.T) {
	t.Parallel()
	probe := newSecurityProbe("processes")
	runtime := newSecurityRuntime(t, brokerruntime.Options{}, probe)
	handler := startSecurityHandler(t, runtime, &v1.Request{
		Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: securitySamplingMillis,
	})
	firstCall := awaitSecurity(t, probe.calls, "initial collection")
	firstCall.reply <- securityBatch(securityRecord("visible"), securityRecord("hidden"))
	initial := readSecuritySnapshot(t, handler)
	partial := securityBatch(securityRecord("visible"))
	partial.GetMetadata().Partial = true
	partial.GetMetadata().Limitations = []string{"one process could not be observed"}
	partialCall := awaitSecurity(t, probe.calls, "partial collection")
	partialCall.reply <- partial
	degraded := awaitSecurity(t, handler.batches, "coverage degradation")
	assertSecurityCoverageUpdate(t, degraded, initial, v1.SyncState_PARTIAL)
	if !degraded.GetMetadata().GetPartial() ||
		len(degraded.GetMetadata().GetLimitations()) < securityPartialCaveats {
		t.Fatalf("retained partial coverage was not reported: %v", degraded)
	}
	replay := securityHistory(t, runtime, probe.id, initial, 1)
	if len(replay) != 1 || !proto.Equal(replay[0], degraded) {
		t.Fatalf("coverage transition missing from exact journal replay: %v", replay)
	}

	repeated := proto.CloneOf(partial)
	repeated.GetMetadata().ObservedUnixNano = time.Now().UnixNano()
	repeated.CollectionStartUnixNano = time.Now().UnixNano()
	repeatedCall := awaitSecurity(t, probe.calls, "unchanged partial collection")
	repeatedCall.reply <- repeated
	// A new invocation proves that the preceding collection completed and published.
	recoveryCall := awaitSecurity(t, probe.calls, "collection after timestamp-only refresh")
	select {
	case batch := <-handler.batches:
		t.Fatalf("timestamp-only refresh manufactured a heartbeat: %v", batch)
	default:
	}
	recoveryCall.reply <- securityBatch(securityRecord("visible"), securityRecord("hidden"))
	recovered := awaitSecurity(t, handler.batches, "coverage recovery")
	assertSecurityCoverageUpdate(t, recovered, degraded, v1.SyncState_SYNCHRONIZED)
	if recovered.GetMetadata().GetPartial() || len(recovered.GetMetadata().GetLimitations()) != 0 {
		t.Fatalf("recovered coverage retained partial caveats: %v", recovered)
	}
	stopSecurityHandler(t, handler)
}

func TestRuntimeSecurityCoveragePresenceAndLimitationsAdvanceSequence(t *testing.T) {
	t.Parallel()
	probe := newSecurityProbe("processes")
	runtime := newSecurityRuntime(t, brokerruntime.Options{}, probe)
	handler := startSecurityHandler(t, runtime, &v1.Request{
		Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: securitySamplingMillis,
	})
	baseline := securityBatch(securityRecord("stable"))
	baseline.GetMetadata().Partial = true
	baseline.GetMetadata().Limitations = []string{"field unavailable"}
	initialCall := awaitSecurity(t, probe.calls, "partial baseline")
	initialCall.reply <- baseline
	previous := readSecuritySnapshot(t, handler)
	complete := false
	for _, limitation := range []string{"field unavailable", "different field unavailable"} {
		changed := proto.CloneOf(baseline)
		changed.GetMetadata().EnumerationComplete = &complete
		changed.GetMetadata().Limitations = []string{limitation}
		call := awaitSecurity(t, probe.calls, "coverage metadata change")
		call.reply <- changed
		update := awaitSecurity(t, handler.batches, "coverage metadata update")
		assertSecurityCoverageUpdate(t, update, previous, v1.SyncState_PARTIAL)
		if update.GetMetadata().EnumerationComplete == nil || update.GetMetadata().GetEnumerationComplete() {
			t.Fatalf("explicit false enumeration completeness lost presence: %v", update)
		}
		previous = update
	}
	stopSecurityHandler(t, handler)
}

type securityEmission struct {
	batch  *v1.Batch
	result chan error
}

type securityEventRun struct {
	request *v1.Request
	events  chan securityEmission
}

type securityEventProbe struct {
	*securityProbe

	runs chan *securityEventRun
}

func newSecurityEventProbe() *securityEventProbe {
	return &securityEventProbe{
		securityProbe: newSecurityProbe("process.lifecycle"), runs: make(chan *securityEventRun, securityQueueDepth),
	}
}

func (p *securityEventProbe) Descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id: p.id, Mode: "event", Operations: []v1.Operation{v1.Operation_WATCH, v1.Operation_HISTORY},
	}
}

func (p *securityEventProbe) Run(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
	run := &securityEventRun{request: proto.CloneOf(request), events: make(chan securityEmission)}
	select {
	case p.runs <- run:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event := <-run.events:
			err := emit(event.batch)
			event.result <- err
			if err != nil {
				return err
			}
		}
	}
}

func emitSecurityEvent(t *testing.T, run *securityEventRun, records ...*v1.Record) {
	t.Helper()
	batch := securityBatch(records...)
	batch.Kind = v1.EventKind_CREATE
	event := securityEmission{batch: batch, result: make(chan error, 1)}
	timer := time.NewTimer(securityWaitTimeout)
	defer timer.Stop()
	select {
	case run.events <- event:
	case <-timer.C:
		t.Fatal("timed out sending native event")
	}
	if err := awaitSecurity(t, event.result, "native event publication"); err != nil {
		t.Fatalf("native event publication: %v", err)
	}
}

func TestRuntimeSecurityNativeBatchingOptionsReachDistinctSharedSources(t *testing.T) {
	t.Parallel()
	probe := newSecurityEventProbe()
	runtime := newSecurityRuntime(t, brokerruntime.Options{MinInterval: time.Second}, probe)
	options := []struct {
		limit    uint32
		interval uint32
	}{
		{limit: 1, interval: securityNativeLatency},
		{limit: securitySecondBatchLimit, interval: securityNativeLatency},
		{limit: 1, interval: securitySlowLatency},
	}
	generations := make(map[string]struct{}, len(options))
	for _, option := range options {
		handler := startSecurityHandler(t, runtime, &v1.Request{
			Probe: probe.id, Operation: v1.Operation_WATCH, Limit: option.limit, IntervalMs: option.interval,
		})
		run := awaitSecurity(t, probe.runs, "native source with requested batching options")
		if run.request.GetLimit() != option.limit || run.request.GetIntervalMs() != option.interval ||
			run.request.GetOperation() != v1.Operation_WATCH || run.request.GetSourceGeneration() != "" {
			t.Fatalf("native batching options were changed: %v", run.request)
		}
		emitSecurityEvent(t, run, securityRecord("event"))
		batch := awaitSecurity(t, handler.batches, "native event batch")
		generation := batch.GetSourceGeneration()
		if _, reused := generations[generation]; reused || generation == "" {
			t.Fatalf("incompatible native batch options shared a source generation: %v", batch)
		}
		generations[generation] = struct{}{}
		boundary := &v1.Batch{InstanceId: batch.GetInstanceId(), SourceGeneration: generation}
		replay := securityHistory(t, runtime, probe.id, boundary, 1)
		if len(replay) != 1 || !proto.Equal(replay[0], batch) {
			t.Fatalf("history page size confused with native batch options: %v", replay)
		}
	}
}

func TestRuntimeSecurityNativeBatchingValidationCannotBeCanonicalizedAway(t *testing.T) {
	t.Parallel()
	const (
		tooManyNativeRecords = 513
		tooShortNativeDelay  = 9
		tooLongNativeDelay   = 1001
	)
	tests := []struct {
		name     string
		limit    uint32
		interval uint32
	}{
		{name: "record limit", limit: tooManyNativeRecords, interval: securityNativeLatency},
		{name: "short latency", limit: 1, interval: tooShortNativeDelay},
		{name: "long latency", limit: 1, interval: tooLongNativeDelay},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			runtime := newSecurityRuntime(t, brokerruntime.Options{}, tracing.New(true)...)
			ctx, cancel := context.WithTimeout(t.Context(), securityWaitTimeout)
			defer cancel()
			var emitted int
			err := runtime.Handle(ctx, &v1.Request{
				Probe: "process.lifecycle", Operation: v1.Operation_WATCH, Limit: test.limit, IntervalMs: test.interval,
			}, func(*v1.Batch) error {
				emitted++
				return nil
			})
			if brokerruntime.SafeError(err).GetCode() != v1.Code_INVALID_ARGUMENT || emitted != 0 {
				t.Fatalf("native batching request was not rejected: error=%v emitted=%d", err, emitted)
			}
		})
	}
}

type securityMembershipResult struct {
	ids []string
	err error
}

type securityMembershipCall struct {
	ctx        context.Context
	request    *v1.Request
	candidates []*v1.Record
	reply      chan securityMembershipResult
}

type securityMembershipProbe struct {
	*securityProbe

	proofs chan securityMembershipCall
}

func newSecurityMembershipProbe() *securityMembershipProbe {
	return &securityMembershipProbe{
		securityProbe: newSecurityProbe("processes"),
		proofs:        make(chan securityMembershipCall, securityQueueDepth),
	}
}

func (p *securityMembershipProbe) ConfirmAbsent(
	ctx context.Context,
	request *v1.Request,
	candidates []*v1.Record,
) ([]string, error) {
	call := securityMembershipCall{
		ctx: ctx, request: proto.CloneOf(request), candidates: candidates,
		reply: make(chan securityMembershipResult, 1),
	}
	select {
	case p.proofs <- call:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case result := <-call.reply:
		return result.ids, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func securityMembershipRecord(id string, pid uint32) *v1.Record {
	record := securityRecord(id)
	record.GetProcess().Ref = &v1.ProcessRef{HostId: "host", BootId: "boot", Pid: pid, StartToken: 1}

	return record
}

func securityMembershipBaseline() *v1.Batch {
	return securityBatch(
		securityMembershipRecord("visible", securityVisiblePID),
		securityMembershipRecord("exited", securityFirstPID),
		securityMembershipRecord("unknown", securitySecondPID),
	)
}

func securityMembershipPartial() *v1.Batch {
	visible := securityMembershipRecord("visible", securityVisiblePID)
	visible.GetProcess().Name = "updated"
	batch := securityBatch(visible)
	batch.GetMetadata().Partial = true
	batch.GetMetadata().Limitations = []string{"another namespace could not be read"}
	complete := false
	batch.GetMetadata().EnumerationComplete = &complete

	return batch
}

func applySecurityConsumerBatch(t *testing.T, view *client.View, batch *v1.Batch) {
	t.Helper()
	if err := view.Apply(batch); err != nil {
		t.Fatalf("consumer rejected runtime batch %v: %v", batch, err)
	}
}

func consumeSecuritySnapshot(t *testing.T, handler *securityHandler, view *client.View) *v1.Batch {
	t.Helper()
	for {
		batch := awaitSecurity(t, handler.batches, "consumer snapshot")
		applySecurityConsumerBatch(t, view, batch)
		if batch.GetKind() == v1.EventKind_SNAPSHOT_END {
			return batch
		}
	}
}

type securityMembershipSession struct {
	runtime *brokerruntime.Runtime
	handler *securityHandler
	view    *client.View
	initial *v1.Batch
}

func startSecurityMembershipSession(t *testing.T, probe *securityMembershipProbe) securityMembershipSession {
	t.Helper()
	runtime := newSecurityRuntime(t, brokerruntime.Options{}, probe)
	handler := startSecurityHandler(t, runtime, &v1.Request{
		Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: securitySamplingMillis,
	})
	first := awaitSecurity(t, probe.calls, "membership baseline")
	first.reply <- securityMembershipBaseline()
	view := &client.View{}
	initial := consumeSecuritySnapshot(t, handler, view)
	select {
	case proof := <-probe.proofs:
		t.Fatalf("initial collection requested absence proof without prior candidates: %v", proof.request)
	default:
	}

	return securityMembershipSession{runtime: runtime, handler: handler, view: view, initial: initial}
}

func assertSecurityMembershipCandidates(t *testing.T, collection securityCollection, proof securityMembershipCall) {
	t.Helper()
	if _, bounded := proof.ctx.Deadline(); !bounded || proof.ctx.Done() != collection.ctx.Done() {
		t.Fatal("membership proof did not share the native collection context and deadline")
	}
	if !proto.Equal(proof.request, collection.request) {
		t.Fatalf(
			"membership proof changed its collection query: collection=%v proof=%v",
			collection.request,
			proof.request,
		)
	}
	expected := []*v1.Record{
		securityMembershipRecord("exited", securityFirstPID),
		securityMembershipRecord("unknown", securitySecondPID),
	}
	equal := slices.EqualFunc(proof.candidates, expected, func(left, right *v1.Record) bool {
		return proto.Equal(left, right)
	})
	if !equal {
		t.Fatalf("proof candidates were not exactly immutable missing prior lifetimes: %v", proof.candidates)
	}
}

func assertSecurityMembershipView(t *testing.T, view *client.View, expectedIDs []string) {
	t.Helper()
	records, _, _, state := view.Snapshot()
	if state != v1.SyncState_PARTIAL || len(records) != len(expectedIDs) {
		t.Fatalf("consumer lost partial membership: state=%v records=%v", state, records)
	}
	byID := make(map[string]*v1.Record, len(records))
	for _, record := range records {
		byID[record.GetId()] = record
	}
	for _, id := range expectedIDs {
		if byID[id] == nil {
			t.Fatalf("consumer lost uncertain or observed record %q: %v", id, records)
		}
	}
	if byID["visible"].GetProcess().GetName() != "updated" {
		t.Fatalf("membership reconciliation discarded a positive update: %v", byID["visible"])
	}
}

func TestRuntimeMembershipProofDeletesKnownLifetimeAndRetainsUnrelatedUnknown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
	}{
		{name: "proven subset"},
		{name: "proven subset with unrelated failure", err: errors.New("secret native path")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			testSecurityMembershipConfirmedAbsence(t, test.err)
		})
	}
}

func testSecurityMembershipConfirmedAbsence(t *testing.T, proofErr error) {
	t.Helper()
	probe := newSecurityMembershipProbe()
	session := startSecurityMembershipSession(t, probe)
	collection := awaitSecurity(t, probe.calls, "incomplete membership scan")
	collection.reply <- securityMembershipPartial()
	proof := awaitSecurity(t, probe.proofs, "individual membership proof")
	assertSecurityMembershipCandidates(t, collection, proof)
	proof.reply <- securityMembershipResult{ids: []string{"exited"}, err: proofErr}

	updated := awaitSecurity(t, session.handler.batches, "positive update with partial membership")
	applySecurityConsumerBatch(t, session.view, updated)
	deleted := awaitSecurity(t, session.handler.batches, "proven lifetime removal")
	applySecurityConsumerBatch(t, session.view, deleted)
	if updated.GetKind() != v1.EventKind_UPDATE || deleted.GetKind() != v1.EventKind_DELETE ||
		len(deleted.GetRecords()) != 1 || !proto.Equal(deleted.GetRecords()[0], &v1.Record{Id: "exited"}) {
		t.Fatalf("authoritative one-row absence was not published: update=%v deletion=%v", updated, deleted)
	}
	if !deleted.GetMetadata().GetPartial() || deleted.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("one proven removal claimed global coverage completeness: %v", deleted)
	}
	if proofErr != nil {
		limitations := strings.Join(deleted.GetMetadata().GetLimitations(), "\n")
		if !strings.Contains(limitations, "confirmation") || strings.Contains(limitations, "secret native path") {
			t.Fatalf("partial membership failure was hidden or leaked native detail: %v", deleted.GetMetadata())
		}
	}
	assertSecurityMembershipView(t, session.view, []string{"unknown", "visible"})
	replayed := securityHistory(t, session.runtime, probe.id, session.initial, securitySecondBatchLimit)
	if len(replayed) != securitySecondBatchLimit ||
		!proto.Equal(replayed[0], updated) || !proto.Equal(replayed[1], deleted) {
		t.Fatalf("membership reconciliation changed journal ordering or source generation: %v", replayed)
	}
	stopSecurityHandler(t, session.handler)
}

func TestRuntimeMembershipProofFailureRetainsUnknownsWithoutLosingPositiveUpdates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		result securityMembershipResult
	}{
		{name: "unrelated identity", result: securityMembershipResult{ids: []string{"exited", "unrelated"}}},
		{name: "observed identity", result: securityMembershipResult{ids: []string{"exited", "visible"}}},
		{name: "oversized proof", result: securityMembershipResult{ids: []string{"exited", "unknown", "unrelated"}}},
		{name: "whole pass failure", result: securityMembershipResult{
			err: errors.New("secret native path"),
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			probe := newSecurityMembershipProbe()
			session := startSecurityMembershipSession(t, probe)
			collection := awaitSecurity(t, probe.calls, "incomplete membership scan")
			collection.reply <- securityMembershipPartial()
			proof := awaitSecurity(t, probe.proofs, "membership proof")
			assertSecurityMembershipCandidates(t, collection, proof)
			proof.reply <- test.result
			updated := awaitSecurity(t, session.handler.batches, "positive update despite unavailable proof")
			applySecurityConsumerBatch(t, session.view, updated)
			assertSecurityMembershipView(t, session.view, []string{"exited", "unknown", "visible"})
			limitations := strings.Join(updated.GetMetadata().GetLimitations(), "\n")
			if !strings.Contains(limitations, "confirmation") || strings.Contains(limitations, "secret native path") {
				t.Fatalf("membership failure was hidden or leaked native detail: %v", updated.GetMetadata())
			}
			replayed := securityHistory(t, session.runtime, probe.id, session.initial, securitySecondBatchLimit)
			if len(replayed) != 1 || !proto.Equal(replayed[0], updated) {
				t.Fatalf("untrusted membership proof published a false deletion: %v", replayed)
			}
			stopSecurityHandler(t, session.handler)
		})
	}
}

func TestRuntimeMembershipProofSkipsCompleteOrUnchangedMembership(t *testing.T) {
	t.Parallel()
	t.Run("complete enumeration", func(t *testing.T) {
		t.Parallel()
		probe := newSecurityMembershipProbe()
		session := startSecurityMembershipSession(t, probe)
		collection := awaitSecurity(t, probe.calls, "field-partial complete enumeration")
		batch := securityMembershipPartial()
		complete := true
		batch.GetMetadata().EnumerationComplete = &complete
		collection.reply <- batch
		for _, kind := range []v1.EventKind{v1.EventKind_UPDATE, v1.EventKind_DELETE} {
			change := awaitSecurity(t, session.handler.batches, "complete enumeration update")
			if change.GetKind() != kind {
				t.Fatalf("unexpected complete-enumeration change: %v", change)
			}
			applySecurityConsumerBatch(t, session.view, change)
		}
		assertSecurityMembershipView(t, session.view, []string{"visible"})
		select {
		case proof := <-probe.proofs:
			t.Fatalf("complete enumeration unnecessarily requested proof: %v", proof.request)
		default:
		}
		stopSecurityHandler(t, session.handler)
	})
	t.Run("no missing records", func(t *testing.T) {
		t.Parallel()
		probe := newSecurityMembershipProbe()
		session := startSecurityMembershipSession(t, probe)
		collection := awaitSecurity(t, probe.calls, "partial scan with unchanged membership")
		batch := securityMembershipPartial()
		batch.Records = append(batch.GetRecords(),
			securityMembershipRecord("exited", securityFirstPID),
			securityMembershipRecord("unknown", securitySecondPID),
		)
		collection.reply <- batch
		updated := awaitSecurity(t, session.handler.batches, "positive update without missing candidates")
		applySecurityConsumerBatch(t, session.view, updated)
		assertSecurityMembershipView(t, session.view, []string{"exited", "unknown", "visible"})
		select {
		case proof := <-probe.proofs:
			t.Fatalf("unchanged membership unnecessarily requested proof: %v", proof.request)
		default:
		}
		stopSecurityHandler(t, session.handler)
	})
}

func TestRuntimeMembershipProofUsesLastReferenceCancellation(t *testing.T) {
	t.Parallel()
	probe := newSecurityMembershipProbe()
	session := startSecurityMembershipSession(t, probe)
	collection := awaitSecurity(t, probe.calls, "incomplete membership scan")
	collection.reply <- securityMembershipPartial()
	proof := awaitSecurity(t, probe.proofs, "pending membership confirmation")
	assertSecurityMembershipCandidates(t, collection, proof)
	stopSecurityHandler(t, session.handler)
	awaitSecurity(t, proof.ctx.Done(), "last reference cancelling membership confirmation")
}
