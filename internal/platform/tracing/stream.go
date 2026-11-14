package tracing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sync"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	maxMetadataLimitations = 7
	ringPressureThreshold  = ringBytes * 3 / 4
	counterSamplingMask    = 31
)

// resources closes links before the reader, then maps/programs. Partial opens use
// the same rollback path. Add is called only by the single owning opener.
type resources struct {
	closers []io.Closer
	once    sync.Once
	err     error
}

func (r *resources) add(c io.Closer) { r.closers = append(r.closers, c) }
func (r *resources) Close() error {
	r.once.Do(func() {
		for _, closer := range slices.Backward(r.closers) {
			r.err = errors.Join(r.err, closer.Close())
		}
	})
	return r.err
}

type closeOnce struct {
	fn   func() error
	once sync.Once
	err  error
}

func (c *closeOnce) Close() error {
	c.once.Do(func() { c.err = c.fn() })
	return c.err
}

func (p *probe) streamMetadata(now time.Time, detail string) *v1.Metadata {
	limitations := make([]string, 0, maxMetadataLimitations)
	limitations = append(
		limitations,
		"Event-only stream: no baseline, replay, or continuity before activation; hook activation is not atomic",
		"PIDs and filters use the initial kernel PID namespace; tracing rejects other PID namespaces; names contain comm only",
	)
	if p.id == networkID {
		limitations = append(limitations,
			"Only outbound TCP sockets admitted after activation; inbound and preexisting sockets are excluded",
			"Failures before tcp_v4_connect/tcp_v6_connect are outside this source",
			"Socket network namespaces are not encoded; hooks can observe every namespace on this kernel",
			"Connect-return and state events can race; ring order is observation order, not causal reconstruction")
	} else {
		limitations = append(
			limitations,
			"Exit means last thread exited; result is that task's raw wait status, not a normalized exit code",
			"Fork records use child TGID and creating parent TGID; a PID filter matches either fork participant, not future descendant events",
		)
	}
	if detail != "" {
		limitations = append(limitations, detail)
	}
	return &v1.Metadata{
		Source:           tracingSource,
		Namespace:        "pid:initial",
		ObservedUnixNano: now.UnixNano(),
		Partial:          true,
		Limitations:      limitations,
	}
}

type eventStream struct {
	probe            *probe
	session          eventSession
	config           runConfig
	emit             func(*v1.Batch) error
	records          []*v1.Record
	batchStart       int64
	intervalMillis   uint32
	previous         nativeCounters
	serial           uint64
	gapSeen          bool
	pressureReported bool
}

func (p *probe) run(
	ctx context.Context,
	config runConfig,
	emit func(*v1.Batch) error,
	open sessionOpener,
) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	intervalMillis := config.interval.Milliseconds()
	if intervalMillis < 0 || intervalMillis > math.MaxUint32 {
		return sourceError("configuration", errors.New("batch interval does not fit protocol milliseconds"))
	}
	session, err := open(ctx, p.id, config.filter)
	if err != nil {
		return sourceError("open", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = session.Interrupt() })
	defer func() {
		stop()
		if closeErr := session.Close(); closeErr != nil {
			retErr = errors.Join(retErr, sourceError("cleanup", closeErr))
		}
	}()
	stream := eventStream{
		probe: p, session: session, config: config, emit: emit, intervalMillis: uint32(intervalMillis),
	}
	if sendErr := stream.send(
		v1.EventKind_PROGRESS,
		0,
		"Native links attached; earlier and attachment-window events cannot be counted",
	); sendErr != nil {
		return sendErr
	}
	return stream.consume(ctx)
}

func (s *eventStream) send(kind v1.EventKind, lost uint64, detail string) error {
	now := time.Now()
	state := v1.SyncState_PARTIAL
	if s.gapSeen {
		state = v1.SyncState_GAP_DETECTED
	}
	batch := &v1.Batch{
		Metadata: s.probe.streamMetadata(now, detail), Kind: kind, SyncState: state,
		Lost: lost, SourceType: "native-event", IntervalMs: s.intervalMillis,
		CollectionStartUnixNano: now.UnixNano(), CollectionEndUnixNano: now.UnixNano(),
	}
	if kind == v1.EventKind_CREATE {
		batch.Records = s.records
		batch.CollectionStartUnixNano = s.batchStart
		// Never reuse a slice or protobuf message handed to the caller.
		s.records = nil
	}
	return s.emit(batch)
}

func (s *eventStream) flush() error {
	if len(s.records) == 0 {
		return nil
	}
	return s.send(v1.EventKind_CREATE, 0, "")
}

func (s *eventStream) gap(lost uint64, reason string) error {
	if err := s.flush(); err != nil {
		return err
	}
	s.gapSeen = true
	return s.send(v1.EventKind_GAP, lost, reason)
}

func (s *eventStream) sampleCounters() error {
	current, counterErr := s.session.Counters()
	if counterErr != nil {
		if gapErr := s.gap(0, "Loss-counter read failed; event loss is unknown, not zero"); gapErr != nil {
			return gapErr
		}
		return sourceError("loss counter read", counterErr)
	}
	if current.RingDropped < s.previous.RingDropped || current.TrackingDropped < s.previous.TrackingDropped ||
		current.ReadDropped < s.previous.ReadDropped {
		s.previous = current
		return s.gap(0, "Loss counters regressed; continuity and lost-event count are unknown")
	}
	ring := current.RingDropped - s.previous.RingDropped
	tracking := current.TrackingDropped - s.previous.TrackingDropped
	read := current.ReadDropped - s.previous.ReadDropped
	s.previous = current
	if ring != 0 || tracking != 0 || read != 0 {
		lost := saturatingAdd(saturatingAdd(ring, tracking), read)
		detail := fmt.Sprintf(
			"Measured loss since prior sample: ring records=%d; tracking admissions=%d; "+
				"kernel-read events=%d; ring high-water=%d/%d bytes. Tracking/kernel-read admission loss "+
				"can omit an unknown number of later lifecycle events; no estimate is added",
			ring, tracking, read, current.HighWater, ringBytes,
		)
		if err := s.gap(lost, detail); err != nil {
			return err
		}
	}
	if !s.pressureReported && current.HighWater >= ringPressureThreshold {
		s.pressureReported = true
		return s.send(
			v1.EventKind_PROGRESS,
			0,
			fmt.Sprintf("Observed ring-buffer pressure: high-water=%d/%d bytes", current.HighWater, ringBytes),
		)
	}
	return nil
}

func (s *eventStream) consume(ctx context.Context) error {
	next := time.Now().Add(s.config.interval)
	s.session.SetDeadline(next)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		timedOut, readErr := s.readRecord(ctx)
		if readErr != nil {
			return readErr
		}
		// A continuously busy ring must not postpone loss reports indefinitely.
		if timedOut || s.serial&counterSamplingMask == 0 && !time.Now().Before(next) {
			if err := s.sampleCounters(); err != nil {
				return err
			}
			if err := s.flush(); err != nil {
				return err
			}
			next = time.Now().Add(s.config.interval)
			s.session.SetDeadline(next)
		}
	}
}

func (s *eventStream) readRecord(ctx context.Context) (bool, error) {
	raw, err := s.session.Read()
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true, nil
	}
	if err != nil {
		return false, s.readerFailure(ctx, err)
	}
	return false, s.consumeRecord(raw)
}

func (s *eventStream) readerFailure(ctx context.Context, readErr error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.gap(
		0,
		"Native reader stopped unexpectedly; unconsumed tail and continuity are unknown",
	); err != nil {
		return err
	}
	return sourceError("read", readErr)
}

func (s *eventStream) consumeRecord(raw []byte) error {
	s.serial++
	record, err := decodeEvent(raw, s.probe.id, s.serial)
	if err != nil {
		return s.gap(1, "One malformed native ring record was discarded by the bounded decoder")
	}
	if len(s.records) == 0 {
		s.batchStart = time.Now().UnixNano()
		s.records = make([]*v1.Record, 0, s.config.batchSize)
	}
	s.records = append(s.records, record)
	if len(s.records) >= s.config.batchSize {
		return s.flush()
	}
	return nil
}

func saturatingAdd(a, b uint64) uint64 {
	if ^uint64(0)-a < b {
		return ^uint64(0)
	}
	return a + b
}
