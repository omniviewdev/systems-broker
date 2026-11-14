package runtime_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/history"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const (
	publicationRecords            = 257
	publicationRecordBytes        = 3 << 10
	publicationFrameRecords       = 128
	publicationFrameBytes         = 512 << 10
	publicationHistoryBytes       = 512 << 10
	publicationSmallHistory       = 64 << 10
	publicationDeferredMillis     = 500
	publicationConcurrentBudget   = 2 << 20
	publicationInsufficientBudget = 1 << 20
	publicationSlowPolls          = 3
	publicationSelectiveBudget    = 7 << 18 // 1.75 MiB fits after only the oldest prefix is reclaimed.
	publicationAheadFrame         = 2
	publicationPressureUpdates    = 2
)

func publicationRows(enriched bool, revision uint64) []*v1.Record {
	rows := make([]*v1.Record, publicationRecords)
	payload := strings.Repeat("p", publicationRecordBytes)
	for index := range publicationRecords {
		rows[index] = securityRecord("resource-" + strconv.Itoa(index))
		rows[index].GetProcess().RssBytes = &revision
		if enriched {
			rows[index].GetProcess().Name = payload
		}
	}

	return rows
}

type publicationSession struct {
	runtime *brokerruntime.Runtime
	handler *securityHandler
	view    *client.View
	initial *v1.Batch
}

func startPublicationSession(
	t *testing.T,
	probe *securityProbe,
	options *brokerruntime.Options,
	interval uint32,
) publicationSession {
	t.Helper()
	runtime := newSecurityRuntime(t, options, probe)
	handler := startSecurityHandler(t, runtime, &v1.Request{
		Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: interval,
	})
	call := awaitSecurity(t, probe.calls, "publication baseline")
	call.reply <- securityBatch(publicationRows(false, 0)...)
	view := &client.View{}
	initial := consumeSecuritySnapshot(t, handler, view)

	return publicationSession{runtime: runtime, handler: handler, view: view, initial: initial}
}

func nextPublicationBatch(t *testing.T, handler *securityHandler) *v1.Batch {
	t.Helper()
	timer := time.NewTimer(securityWaitTimeout)
	defer timer.Stop()
	select {
	case batch := <-handler.batches:
		return batch
	case err := <-handler.done:
		t.Fatalf("actively draining subscriber terminated: %v", err)
		return nil
	case <-timer.C:
		t.Fatal("timed out waiting for active publication frame")
		return nil
	}
}

func drainPublication(t *testing.T, session publicationSession, previous uint64, publications int) *v1.Batch {
	t.Helper()
	frames := (publicationRecords + publicationFrameRecords - 1) / publicationFrameRecords
	var last *v1.Batch
	for range frames * publications {
		last = nextPublicationBatch(t, session.handler)
		previous++
		if last.GetKind() != v1.EventKind_UPDATE || last.GetSequence() != previous ||
			last.GetSourceGeneration() != session.initial.GetSourceGeneration() ||
			len(last.GetRecords()) > publicationFrameRecords || proto.Size(last) > publicationFrameBytes {
			t.Fatalf("active publication lost ordering or bounds: %v", last)
		}
		applySecurityConsumerBatch(t, session.view, last)
	}

	return last
}

func assertPublicationView(t *testing.T, view *client.View, revision uint64) {
	t.Helper()
	rows, _, _, state := view.Snapshot()
	if len(rows) != publicationRecords || state != v1.SyncState_SYNCHRONIZED {
		t.Fatalf("publication did not commit a complete consumer view: rows=%d state=%v", len(rows), state)
	}
	for _, row := range rows {
		if row.GetProcess().GetRssBytes() != revision || len(row.GetProcess().GetName()) != publicationRecordBytes {
			t.Fatalf("consumer missed a publication row: %v", row)
		}
	}
}

func rejectExpiredPublicationWatch(t *testing.T, session publicationSession, probe *securityProbe, rows []*v1.Record) {
	t.Helper()
	stale := startSecurityHandler(t, session.runtime, &v1.Request{
		Probe: probe.id, Operation: v1.Operation_WATCH, IntervalMs: securitySamplingMillis,
		InstanceId: session.initial.GetInstanceId(), SourceGeneration: session.initial.GetSourceGeneration(),
		AfterSequence: session.initial.GetSequence(),
	})
	timer := time.NewTimer(securityWaitTimeout)
	defer timer.Stop()
	for {
		select {
		case call := <-probe.calls:
			// A stale cache may refresh before the one resume attempt is checked.
			call.reply <- securityBatch(rows...)
		case batch := <-stale.batches:
			t.Fatalf("expired resume silently delivered replacement state: %v", batch)
		case err := <-stale.done:
			if brokerruntime.SafeError(err).GetCode() != v1.Code_RESYNC_REQUIRED {
				t.Fatalf("expired resume did not report its gap: %v", err)
			}
			return
		case <-timer.C:
			t.Fatal("timed out waiting for expired resume rejection")
		}
	}
}

type publicationCase struct {
	name         string
	historyBytes int
	interval     uint32
	publications int
}

func TestRuntimeActivePublicationOutlivesResumeRing(t *testing.T) {
	t.Parallel()
	tests := []publicationCase{
		{name: "logical publication exceeds ring", historyBytes: publicationHistoryBytes,
			interval: securitySamplingMillis, publications: 1},
		{name: "single frame exceeds ring", historyBytes: publicationSmallHistory,
			interval: securitySamplingMillis, publications: 1},
		{name: "pre-due publication remains available", historyBytes: publicationHistoryBytes,
			interval: publicationDeferredMillis, publications: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			testActivePublication(t, test)
		})
	}
}

func testActivePublication(t *testing.T, test publicationCase) {
	t.Helper()
	probe := newSecurityProbe("bulk.resources")
	session := startPublicationSession(t, probe, &brokerruntime.Options{
		History: history.Limits{MaxBytes: test.historyBytes},
	}, test.interval)
	rows := publicationRows(true, 0)
	if proto.Size(securityBatch(rows...)) <= test.historyBytes {
		t.Fatal("regression fixture does not exceed the resume ring")
	}
	for publication := range test.publications {
		call := awaitSecurity(t, probe.calls, "bounded logical publication")
		if publication != 0 {
			select {
			case batch := <-session.handler.batches:
				t.Fatalf("sampling interval was shortened to deliver a pre-due publication: %v", batch)
			default:
			}
		}
		rows = publicationRows(true, uint64(publication))
		call.reply <- securityBatch(rows...)
	}
	last := drainPublication(t, session, session.initial.GetSequence(), test.publications)
	assertPublicationView(t, session.view, uint64(test.publications-1))
	rejectSecurityResume(t, session.runtime, &v1.Request{
		Probe: probe.id, Operation: v1.Operation_HISTORY,
		InstanceId: session.initial.GetInstanceId(), SourceGeneration: session.initial.GetSourceGeneration(),
		AfterSequence: session.initial.GetSequence(),
	})
	rejectExpiredPublicationWatch(t, session, probe, rows)

	followup := slices.Clone(rows)
	followup[0] = proto.CloneOf(rows[0])
	rss := followup[0].GetProcess().GetRssBytes() + 1
	followup[0].GetProcess().RssBytes = &rss
	call := awaitSecurity(t, probe.calls, "healthy collection after expired peer resume")
	call.reply <- securityBatch(followup...)
	live := awaitPublicationFollowup(t, session, probe, followup)
	if live.GetSequence() != last.GetSequence()+1 || len(live.GetRecords()) != 1 {
		t.Fatalf("expired resume affected the active reader: %v", live)
	}
	applySecurityConsumerBatch(t, session.view, live)
	stopSecurityHandler(t, session.handler)
}

type publicationSlowReader struct {
	cancel  context.CancelFunc
	batches chan *v1.Batch
	done    chan error
	ready   chan struct{}
	blocked chan struct{}
}

func startPublicationSlowReader(
	t *testing.T,
	runtime *brokerruntime.Runtime,
	probe string,
	release <-chan struct{},
	blockAt int,
) publicationSlowReader {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	slow := publicationSlowReader{
		cancel: cancel, done: make(chan error, 1), ready: make(chan struct{}, 1), blocked: make(chan struct{}, 1),
		batches: make(chan *v1.Batch, securityQueueDepth),
	}
	t.Cleanup(cancel)
	go func() {
		updates := 0
		slow.done <- runtime.Handle(ctx, &v1.Request{
			Probe: probe, Operation: v1.Operation_WATCH, IntervalMs: securitySamplingMillis,
		}, func(batch *v1.Batch) error {
			if batch.GetKind() == v1.EventKind_SNAPSHOT_END {
				slow.ready <- struct{}{}
			}
			if batch.GetKind() == v1.EventKind_UPDATE {
				updates++
			}
			if batch.GetKind() == v1.EventKind_UPDATE && updates == blockAt {
				slow.blocked <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			select {
			case slow.batches <- proto.CloneOf(batch):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()

	return slow
}

func TestRuntimeSharedPublicationExpiresSlowCursorWithoutBlockingPeer(t *testing.T) {
	t.Parallel()
	probe := newSecurityProbe("bulk.resources")
	session := startPublicationSession(t, probe, &brokerruntime.Options{
		MaxSnapshotBytes: publicationConcurrentBudget,
	}, securitySamplingMillis)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	slow := startPublicationSlowReader(t, session.runtime, probe.id, release, 1)
	waitPublicationSlowReady(t, slow, probe)
	previous := session.initial.GetSequence()
	for publication := range publicationSlowPolls {
		call := awaitSecurity(t, probe.calls, "publication with independent active cursors")
		call.reply <- securityBatch(publicationRows(true, uint64(publication))...)
		last := drainPublication(t, session, previous, 1)
		previous = last.GetSequence()
		if publication == 0 {
			awaitSecurity(t, slow.blocked, "slow reader holding its first bounded frame")
		}
	}
	assertPublicationView(t, session.view, publicationSlowPolls-1)
	releaseOnce.Do(func() { close(release) })
	if err := awaitSecurity(
		t,
		slow.done,
		"slow cursor resynchronization error",
	); brokerruntime.SafeError(err).
		GetCode() !=
		v1.Code_RESYNC_REQUIRED {
		t.Fatalf("slow cursor did not fail explicitly: %v", err)
	}
	slow.cancel()
	stopSecurityHandler(t, session.handler)
}

func TestRuntimePublicationUsesExistingGlobalByteBudget(t *testing.T) {
	t.Parallel()
	probe := newSecurityProbe("bulk.resources")
	session := startPublicationSession(t, probe, &brokerruntime.Options{
		MaxSnapshotBytes: publicationInsufficientBudget,
	}, securitySamplingMillis)
	rows := publicationRows(true, 0)
	if proto.Size(securityBatch(rows...)) >= publicationInsufficientBudget {
		t.Fatal("fixture must fit as a snapshot but not as snapshot plus shared publication")
	}
	call := awaitSecurity(t, probe.calls, "publication subject to global byte accounting")
	call.reply <- securityBatch(rows...)
	if err := awaitSecurity(
		t,
		session.handler.done,
		"snapshot and publication budget rejection",
	); brokerruntime.SafeError(err).
		GetCode() !=
		v1.Code_RESOURCE_EXHAUSTED {
		t.Fatalf("active publication escaped the existing global budget: %v", err)
	}
}

func waitPublicationSlowReady(t *testing.T, slow publicationSlowReader, probe *securityProbe) {
	t.Helper()
	timer := time.NewTimer(securityWaitTimeout)
	defer timer.Stop()
	for {
		select {
		case <-slow.ready:
			return
		case call := <-probe.calls:
			call.reply <- securityBatch(publicationRows(false, 0)...)
		case err := <-slow.done:
			t.Fatalf("slow reader failed before its snapshot: %v", err)
		case <-timer.C:
			t.Fatal("timed out waiting for slow reader snapshot")
		}
	}
}

func awaitPublicationFollowup(
	t *testing.T,
	session publicationSession,
	probe *securityProbe,
	rows []*v1.Record,
) *v1.Batch {
	t.Helper()
	timer := time.NewTimer(securityWaitTimeout)
	defer timer.Stop()
	for {
		select {
		case batch := <-session.handler.batches:
			return batch
		case call := <-probe.calls:
			// Resume admission may advance a poll without advancing this reader's due time.
			// Keep the native fixture responsive until the unchanged sampling deadline.
			call.reply <- securityBatch(rows...)
		case err := <-session.handler.done:
			t.Fatalf("active subscriber ended while awaiting its scheduled follow-up: %v", err)
			return nil
		case <-timer.C:
			t.Fatal("timed out waiting for scheduled active publication follow-up")
			return nil
		}
	}
}

func publicationSessionForSlowReader(
	t *testing.T,
	runtime *brokerruntime.Runtime,
	slow publicationSlowReader,
) publicationSession {
	t.Helper()
	handler := &securityHandler{cancel: slow.cancel, batches: slow.batches, done: slow.done}
	view := &client.View{}
	initial := consumeSecuritySnapshot(t, handler, view)

	return publicationSession{runtime: runtime, handler: handler, view: view, initial: initial}
}

func TestRuntimePublicationPressureExpiresOnlyOldestCursorNeededForAdmission(t *testing.T) {
	t.Parallel()
	probe := newSecurityProbe("bulk.resources")
	fast := startPublicationSession(t, probe, &brokerruntime.Options{
		MaxSnapshotBytes: publicationSelectiveBudget,
	}, securitySamplingMillis)
	oldestRelease, aheadRelease := make(chan struct{}), make(chan struct{})
	var oldestOnce, aheadOnce sync.Once
	t.Cleanup(func() {
		oldestOnce.Do(func() { close(oldestRelease) })
		aheadOnce.Do(func() { close(aheadRelease) })
	})
	oldest := startPublicationSlowReader(t, fast.runtime, probe.id, oldestRelease, 1)
	waitPublicationSlowReady(t, oldest, probe)
	oldestSession := publicationSessionForSlowReader(t, fast.runtime, oldest)
	ahead := startPublicationSlowReader(t, fast.runtime, probe.id, aheadRelease, publicationAheadFrame)
	waitPublicationSlowReady(t, ahead, probe)
	aheadSession := publicationSessionForSlowReader(t, fast.runtime, ahead)

	first := awaitSecurity(t, probe.calls, "publication creating two distinct lagging cursors")
	first.reply <- securityBatch(publicationRows(true, 0)...)
	firstEnd := drainPublication(t, fast, fast.initial.GetSequence(), 1)
	awaitSecurity(t, oldest.blocked, "oldest reader claiming the first frame")
	awaitSecurity(t, ahead.blocked, "ahead reader claiming the second frame")
	second := awaitSecurity(t, probe.calls, "publication requiring only the oldest prefix to be freed")
	second.reply <- securityBatch(publicationRows(true, 1)...)
	secondEnd := drainPublication(t, fast, firstEnd.GetSequence(), 1)

	oldestOnce.Do(func() { close(oldestRelease) })
	if err := awaitSecurity(
		t,
		oldestSession.handler.done,
		"oldest cursor pressure failure",
	); brokerruntime.SafeError(err).
		GetCode() !=
		v1.Code_RESYNC_REQUIRED {
		t.Fatalf("oldest cursor was not explicitly expired under pressure: %v", err)
	}
	aheadOnce.Do(func() { close(aheadRelease) })
	aheadEnd := drainPublication(t, aheadSession, aheadSession.initial.GetSequence(), publicationPressureUpdates)
	if aheadEnd.GetSequence() != secondEnd.GetSequence() {
		t.Fatalf("ahead reader did not finish the contiguous suffix: ahead=%v latest=%v", aheadEnd, secondEnd)
	}
	assertPublicationView(t, aheadSession.view, 1)
	assertPublicationView(t, fast.view, 1)
	stopSecurityHandler(t, aheadSession.handler)
	stopSecurityHandler(t, fast.handler)
}
