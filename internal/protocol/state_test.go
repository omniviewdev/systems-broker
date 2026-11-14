package protocol //nolint:testpackage // Regression tests construct private scheduler state and inspect reserved queues and handler slots.

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func isolatedSession(t *testing.T, handler Handler) *session {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() { _ = right.Close() })
	o, err := normalize(Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := newSession(testContext(t), left, o, negotiated{maximum: o.MaxFrame, window: o.InitialWindow}, handler)
	t.Cleanup(func() { c.shutdown(ErrClosed) })
	return c
}

func addTestStream(c *session, id uint32) *streamState {
	ctx, cancel := context.WithCancel(c.ctx)
	return c.newStreamLocked(ctx, id, cancel, true)
}

func TestConcurrentEncodingCannotReorderRequests(t *testing.T) {
	t.Parallel()
	c := isolatedSession(t, nil)
	c.mu.Lock()
	defer c.mu.Unlock()
	first, second := addTestStream(c, 1), addTestStream(c, 3)
	first.reserved = 1
	second.out[0] = outbound{frame: frame{stream: 3, typ: frameRequest}}
	second.outCount = 1
	if _, ok := c.takeDataLocked(); ok {
		t.Fatal("later REQUEST overtook an earlier marshal")
	}
	first.reserved = 0
	first.out[0] = outbound{frame: frame{stream: 1, typ: frameRequest}}
	first.outCount = 1
	for _, id := range []uint32{1, 3} {
		work, ok := c.takeDataLocked()
		if !ok || work.frame.stream != id {
			t.Fatalf("request order: %d, want %d", work.frame.stream, id)
		}
	}
}

func fillConnectionControlQueueLocked(t *testing.T, c *session) {
	t.Helper()
	for range maxControlFrames {
		if !c.queueControlLocked(frame{typ: framePong, payload: word(1)}) {
			t.Fatal("connection controls exceeded reserved queue capacity")
		}
	}
}

func TestWriterFairnessAndReservedControl(t *testing.T) {
	t.Parallel()
	c := isolatedSession(t, echoHandler)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range []uint32{1, 3, 5} {
		s := addTestStream(c, id)
		for index := range 2 {
			s.out[index] = outbound{frame: frame{stream: id, typ: frameData, payload: []byte{0x30, 0x01}}}
		}
		s.outCount = 2
		if id == 1 {
			s.sendCredit = 0
		}
	}
	for _, id := range []uint32{3, 5, 3, 5} {
		work, ok := c.takeDataLocked()
		if !ok || work.frame.stream != id {
			t.Fatalf("unfair scheduler: %d, want %d", work.frame.stream, id)
		}
	}
	if _, ok := c.takeDataLocked(); ok {
		t.Fatal("sent data without credit")
	}
	c.pending = maxDataPending
	fillConnectionControlQueueLocked(t, c)
	if c.queueControlLocked(frame{typ: framePong, payload: word(1)}) {
		t.Fatal("unbounded control queue")
	}
	if _, ok := c.takeControlLocked(); !ok {
		t.Fatal("control frame stalled behind data")
	}
}

func TestSmallNegotiatedFramesRetainErrorCode(t *testing.T) {
	t.Parallel()
	client := testPair(
		t,
		Options{MaxFrame: 16},
		Options{MaxFrame: 16},
		func(context.Context, *v1.Request, func(*v1.Batch) error) error {
			return extension.Status(v1.Code_PERMISSION_DENIED, "%s", strings.Repeat("界", 200))
		},
		false,
	)
	_, err := client.Call(testContext(t), &v1.Request{})
	requireCode(t, err, v1.Code_PERMISSION_DENIED)
	if !utf8.ValidString(err.Error()) || len(err.Error()) > 5 {
		t.Fatalf("unbounded or invalid status: %q", err.Error())
	}
}

func TestRequestDeadlineBypassesCreditStall(t *testing.T) {
	t.Parallel()
	batch := &v1.Batch{Sequence: 1}
	peer, _ := startRawServer(
		t,
		Options{InitialWindow: uint64(proto.Size(batch))},
		func(ctx context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			if err := emit(batch); err != nil {
				return err
			}
			if err := emit(batch); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		},
	)
	sendRequest(t, peer, 1, &v1.Request{Operation: v1.Operation_WATCH, TimeoutMs: 100})
	if f := readWire(t, peer); f.typ != frameResponse {
		t.Fatalf("initial frame: %#v", f)
	}
	f := readWire(t, peer)
	if f.typ != frameError {
		t.Fatalf("deadline blocked by credit: %#v", f)
	}
	err, decodeErr := decodeStatus(f.payload, false)
	if decodeErr != nil {
		t.Fatal(decodeErr)
	}
	requireCode(t, err, v1.Code_DEADLINE_EXCEEDED)
}

func TestFiniteHistoryDeadlineBypassesCreditStall(t *testing.T) {
	t.Parallel()
	batch := &v1.Batch{Sequence: 1}
	peer, server := startRawServer(
		t,
		Options{InitialWindow: uint64(proto.Size(batch))},
		func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			if err := emit(batch); err != nil {
				return err
			}
			return emit(batch)
		},
	)
	sendRequest(t, peer, 1, &v1.Request{Operation: v1.Operation_HISTORY, TimeoutMs: 500})
	if f := readWire(t, peer); f.typ != frameResponse {
		t.Fatalf("initial frame: %#v", f)
	}
	waitState(t, server, func() bool {
		s := server.streams[1]
		return s != nil && s.handlerDone && !s.wireEnded && s.outCount == 1
	})
	f := readWire(t, peer)
	if f.typ != frameError {
		t.Fatalf("completed handler lost its request deadline: %#v", f)
	}
	err, decodeErr := decodeStatus(f.payload, false)
	if decodeErr != nil {
		t.Fatal(decodeErr)
	}
	requireCode(t, err, v1.Code_DEADLINE_EXCEEDED)
	waitState(t, server, func() bool {
		return len(server.streams) == 0 && server.pending == 0
	})
}

func TestCancellationCannotLeakHandlerSlots(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	peer, server := startRawServer(
		t,
		Options{MaxStreams: 1},
		func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			if request.GetOperation() != v1.Operation_WATCH {
				return echoHandler(ctx, request, emit)
			}
			close(entered)
			<-release
			return nil
		},
	)
	o, normalizeErr := normalize(Options{MaxStreams: 3})
	if normalizeErr != nil {
		t.Fatal(normalizeErr)
	}
	clientSession := newSession(
		testContext(t),
		peer,
		o,
		negotiated{maximum: server.maximum, window: server.window},
		nil,
	)
	clientSession.start()
	client := &Client{session: clientSession}
	t.Cleanup(func() { _ = client.Close() })
	stream, watchErr := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if watchErr != nil {
		t.Fatal(watchErr)
	}
	await(t, entered)
	_ = stream.Close()
	waitState(t, server, func() bool { s := server.streams[1]; return s != nil && s.wireEnded && !s.handlerDone })
	waitState(t, clientSession, func() bool { return len(clientSession.streams) == 0 })
	if _, err := client.Call(testContext(t), &v1.Request{}); err == nil {
		t.Fatal("cancelled handler slot was reused while handler still ran")
	} else {
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
	releaseOnce.Do(func() { close(release) })
	waitState(t, server, func() bool { return len(server.streams) == 0 })
	if _, err := client.Call(testContext(t), &v1.Request{}); err != nil {
		t.Fatal(err)
	}
}

func TestConnectionControlsCannotStarveStreamControls(t *testing.T) {
	t.Parallel()
	cases := []struct {
		typ     frameType
		prepare func(*streamState)
	}{
		{frameCancel, func(s *streamState) { s.cancelPending = true }},
		{frameWindowUpdate, func(s *streamState) {
			s.recvCredit--
			s.pendingWindow = 1
		}},
		{frameEnd, func(s *streamState) { s.terminal = &frame{stream: 1, typ: frameEnd} }},
	}
	for _, tc := range cases {
		t.Run(string(rune('A'+tc.typ)), func(t *testing.T) {
			t.Parallel()
			c := isolatedSession(t, echoHandler)
			c.mu.Lock()
			defer c.mu.Unlock()
			tc.prepare(addTestStream(c, 1))
			fillConnectionControlQueueLocked(t, c)
			first, ok := c.takeControlLocked()
			if !ok || first.frame.typ != framePong {
				t.Fatal("connection control was not scheduled")
			}
			if !c.queueControlLocked(frame{typ: framePong, payload: word(2)}) {
				t.Fatal("could not maintain connection control pressure")
			}
			next, ok := c.takeControlLocked()
			if !ok || next.frame.typ != tc.typ {
				t.Fatalf("stream control starved: got %d, want %d", next.frame.typ, tc.typ)
			}
		})
	}
}

func TestCancellationBypassesCreditStall(t *testing.T) {
	t.Parallel()
	batch := &v1.Batch{Sequence: 1}
	stopped := make(chan struct{})
	peer, _ := startRawServer(
		t,
		Options{InitialWindow: uint64(proto.Size(batch))},
		func(ctx context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			defer close(stopped)
			if err := emit(batch); err != nil {
				return err
			}
			if err := emit(batch); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		},
	)
	sendRequest(t, peer, 1, &v1.Request{Operation: v1.Operation_WATCH})
	if f := readWire(t, peer); f.typ != frameResponse {
		t.Fatalf("initial frame: %#v", f)
	}
	if err := writeFrame(peer, frame{stream: 1, typ: frameCancel}, DefaultMaxFrame); err != nil {
		t.Fatal(err)
	}
	if f := readWire(t, peer); f.typ != frameEnd {
		t.Fatalf("cancellation blocked by credit: %#v", f)
	}
	await(t, stopped)
}
