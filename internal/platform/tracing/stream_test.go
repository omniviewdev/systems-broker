package tracing //nolint:testpackage // Private sessions and resource rollback require fault injection.

import (
	"context"
	"errors"
	"io"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type readStep struct {
	raw        []byte
	err        error
	counters   nativeCounters
	counterErr error
}

type scriptedSession struct {
	steps          chan readStep
	interrupted    chan struct{}
	readStarted    chan struct{}
	interruptOnce  sync.Once
	readOnce       sync.Once
	closeCount     atomic.Int32
	interruptCount atomic.Int32
	current        readStep
	closeErr       error
}

func newScriptedSession(steps ...readStep) *scriptedSession {
	s := &scriptedSession{
		steps:       make(chan readStep, len(steps)),
		interrupted: make(chan struct{}),
		readStarted: make(chan struct{}),
	}
	for _, step := range steps {
		s.steps <- step
	}
	return s
}
func (s *scriptedSession) Read() ([]byte, error) {
	s.readOnce.Do(func() { close(s.readStarted) })
	select {
	case <-s.interrupted:
		return nil, os.ErrClosed
	case step := <-s.steps:
		s.current = step
		return step.raw, step.err
	}
}
func (s *scriptedSession) SetDeadline(time.Time) {}
func (s *scriptedSession) Counters() (nativeCounters, error) {
	return s.current.counters, s.current.counterErr
}
func (s *scriptedSession) Interrupt() error {
	s.interruptOnce.Do(func() { s.interruptCount.Add(1); close(s.interrupted) })
	return nil
}
func (s *scriptedSession) Close() error {
	s.closeCount.Add(1)
	return errors.Join(s.closeErr, s.Interrupt())
}
func (s *scriptedSession) open(context.Context, string, kernelFilter) (eventSession, error) {
	return s, nil
}

func testConfig() runConfig { return runConfig{batchSize: 4, interval: 10 * time.Millisecond} }

func TestStreamReportsMeasuredAndDecoderLoss(t *testing.T) {
	t.Parallel()
	exit := eventFixture(2)
	putResult(exit, 23<<8)
	counters := nativeCounters{RingDropped: 3, TrackingDropped: 2, ReadDropped: 1}
	session := newScriptedSession(
		readStep{raw: eventFixture(1)},
		readStep{raw: []byte{1, 2, 3}},
		readStep{err: os.ErrDeadlineExceeded, counters: counters},
		readStep{raw: exit, counters: counters},
		readStep{err: os.ErrDeadlineExceeded, counters: counters},
	)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var batches []*v1.Batch
	var events int
	err := (&probe{id: processID}).run(ctx, testConfig(), func(b *v1.Batch) error {
		batches = append(batches, b)
		events += len(b.GetRecords())
		if events == 2 {
			cancel()
		}
		return nil
	}, session.open)
	if !errors.Is(err, context.Canceled) || session.closeCount.Load() != 1 {
		t.Fatalf("shutdown: %v, close=%d", err, session.closeCount.Load())
	}
	var losses []uint64
	for _, b := range batches {
		if !b.GetMetadata().GetPartial() || b.GetSyncState() == v1.SyncState_SYNCHRONIZED {
			t.Fatal("event-only source claimed full continuity")
		}
		if b.GetKind() == v1.EventKind_GAP {
			losses = append(losses, b.GetLost())
			if b.GetSyncState() != v1.SyncState_GAP_DETECTED {
				t.Fatal("GAP lacks gap state")
			}
		}
		if len(b.GetRecords()) != 0 && b.GetRecords()[0].GetTrace().GetKind() == "process.exit" &&
			b.GetSyncState() != v1.SyncState_GAP_DETECTED {
			t.Fatal("known gap disappeared from later data")
		}
	}
	if !reflect.DeepEqual(losses, []uint64{1, 6}) {
		t.Fatalf("loss counts: %v", losses)
	}
	if batches[1].GetRecords()[0].GetTrace().GetKind() != "process.exec" {
		t.Fatal("a later batch mutated an earlier immutable batch")
	}
}

func TestCancellationUnblocksReaderAndClosesSession(t *testing.T) {
	t.Parallel()
	session := newScriptedSession()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- (&probe{id: processID}).run(ctx, testConfig(), func(*v1.Batch) error { return nil }, session.open)
	}()
	select {
	case <-session.readStarted:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("reader did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not unblock native reader")
	}
	if session.closeCount.Load() != 1 || session.interruptCount.Load() != 1 {
		t.Fatalf("cleanup: close=%d interrupt=%d", session.closeCount.Load(), session.interruptCount.Load())
	}
}

func TestEmitterFailureClosesNativeSession(t *testing.T) {
	t.Parallel()
	session := newScriptedSession()
	failure := errors.New("consumer disconnected")
	err := (&probe{id: processID}).run(
		context.Background(),
		testConfig(),
		func(*v1.Batch) error { return failure },
		session.open,
	)
	if !errors.Is(err, failure) || session.closeCount.Load() != 1 {
		t.Fatalf("emitter failure: %v, close=%d", err, session.closeCount.Load())
	}
}

func TestOpenFailureRetainsTypedStatus(t *testing.T) {
	t.Parallel()
	want := extension.Status(v1.Code_PERMISSION_DENIED, "BPF denied by native policy")
	err := (&probe{id: processID}).run(context.Background(), testConfig(), func(*v1.Batch) error {
		t.Fatal("failed open emitted events")
		return nil
	}, func(context.Context, string, kernelFilter) (eventSession, error) { return nil, want })
	if !errors.Is(err, want) {
		t.Fatalf("open status replaced: %v", err)
	}
}

func TestReaderAndCounterFailureReportUnknownGap(t *testing.T) {
	t.Parallel()
	for _, counterFailure := range []bool{false, true} {
		name := "reader"
		if counterFailure {
			name = "counters"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			step := readStep{err: io.ErrUnexpectedEOF}
			if counterFailure {
				step = readStep{err: os.ErrDeadlineExceeded, counterErr: io.ErrUnexpectedEOF}
			}
			session := newScriptedSession(step)
			var gaps int
			err := (&probe{id: processID}).run(context.Background(), testConfig(), func(b *v1.Batch) error {
				if b.GetKind() == v1.EventKind_GAP {
					gaps++
					if b.GetLost() != 0 || b.GetSyncState() != v1.SyncState_GAP_DETECTED {
						t.Fatal("unknown loss was guessed")
					}
				}
				return nil
			}, session.open)
			var status *extension.Error
			if !errors.As(err, &status) || status.Code != v1.Code_INTERNAL || gaps != 1 ||
				session.closeCount.Load() != 1 {
				t.Fatalf("failure: %v, gaps=%d close=%d", err, gaps, session.closeCount.Load())
			}
		})
	}
}

func TestCounterRegressionDoesNotInventLoss(t *testing.T) {
	t.Parallel()
	session := newScriptedSession(
		readStep{err: os.ErrDeadlineExceeded, counters: nativeCounters{RingDropped: 3}},
		readStep{err: os.ErrDeadlineExceeded, counters: nativeCounters{RingDropped: 1}},
	)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var losses []uint64
	err := (&probe{id: processID}).run(ctx, testConfig(), func(b *v1.Batch) error {
		if b.GetKind() == v1.EventKind_GAP {
			losses = append(losses, b.GetLost())
			if len(losses) == 2 {
				cancel()
			}
		}
		return nil
	}, session.open)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(losses, []uint64{3, 0}) {
		t.Fatalf("counter regression: %v, loss=%v", err, losses)
	}
}

func TestBatchesRemainBoundedAndImmutable(t *testing.T) {
	t.Parallel()
	const total = 1025
	steps := make([]readStep, 0, total+1)
	for range total {
		steps = append(steps, readStep{raw: eventFixture(1)})
	}
	steps = append(steps, readStep{err: os.ErrDeadlineExceeded})
	session := newScriptedSession(steps...)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	count := 0
	var first *v1.Batch
	config := testConfig()
	config.batchSize = 64
	err := (&probe{id: processID}).run(ctx, config, func(b *v1.Batch) error {
		if len(b.GetRecords()) > config.batchSize {
			t.Fatal("unbounded batch")
		}
		if len(b.GetRecords()) != 0 && first == nil {
			first = b
		}
		count += len(b.GetRecords())
		if count == total {
			cancel()
		}
		return nil
	}, session.open)
	if !errors.Is(err, context.Canceled) || count != total || len(first.GetRecords()) != 64 ||
		first.GetRecords()[0].GetId() != "process/42/1" {
		t.Fatalf("bounded batch: %v count=%d first=%+v", err, count, first)
	}
}

type recordingCloser struct {
	name  string
	calls *[]string
	err   error
}

func (c recordingCloser) Close() error { *c.calls = append(*c.calls, c.name); return c.err }

func TestResourceRollbackClosesAllOnceInReverseOrder(t *testing.T) {
	t.Parallel()
	var calls []string
	failure := errors.New("detach failed")
	owner := &resources{}
	owner.add(recordingCloser{"maps/programs", &calls, nil})
	owner.add(recordingCloser{"reader", &calls, nil})
	owner.add(recordingCloser{"first hook", &calls, failure})
	owner.add(recordingCloser{"last hook", &calls, nil})
	for range 2 {
		if err := owner.Close(); !errors.Is(err, failure) {
			t.Fatalf("close failure omitted: %v", err)
		}
	}
	if !reflect.DeepEqual(calls, []string{"last hook", "first hook", "reader", "maps/programs"}) {
		t.Fatalf("rollback order or duplicate close: %v", calls)
	}
}

func TestCleanupFailurePreservesConsumerError(t *testing.T) {
	t.Parallel()
	session := newScriptedSession()
	session.closeErr = extension.Status(v1.Code_INTERNAL, "native teardown failed")
	consumerErr := errors.New("consumer disconnected")
	err := (&probe{id: processID}).run(
		t.Context(),
		testConfig(),
		func(*v1.Batch) error { return consumerErr },
		session.open,
	)
	if !errors.Is(err, consumerErr) || !errors.Is(err, session.closeErr) || session.closeCount.Load() != 1 {
		t.Fatalf("consumer or cleanup error omitted: %v, close=%d", err, session.closeCount.Load())
	}
}
