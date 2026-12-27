package protocol //nolint:testpackage // Regression tests inspect private queue bounds, stream state, and raw wire control frames.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func testPair(t *testing.T, clientOptions, serverOptions Options, handler Handler, partial bool) *Client {
	t.Helper()
	left, right := net.Pipe()
	var clientIO, serverIO io.ReadWriteCloser = left, right
	if partial {
		clientIO, serverIO = limitedIO{left, 3}, limitedIO{right, 2}
	}
	ctx, cancel := context.WithCancel(testContext(t))
	serverDone := make(chan error, 1)
	go func() { serverDone <- Serve(ctx, serverIO, serverOptions, handler) }()
	client, err := Dial(ctx, clientIO, clientOptions)
	if err != nil {
		cancel()
		_ = left.Close()
		_ = right.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		cancel()
		_ = left.Close()
		_ = right.Close()
		select {
		case <-serverDone:
		case <-time.After(time.Second):
			t.Error("Serve did not stop after close")
		}
	})
	return client
}

func waitState(t *testing.T, c *session, predicate func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { c.mu.Lock(); c.cond.Broadcast(); c.mu.Unlock() })
	defer stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	for !predicate() && ctx.Err() == nil {
		c.cond.Wait()
	}
	if ctx.Err() != nil {
		t.Fatal("protocol state did not converge")
	}
}

func await(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("operation did not stop")
	}
}

func requireCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("status %v, want %s", err, code)
	}
}

func echoHandler(_ context.Context, r *v1.Request, emit func(*v1.Batch) error) error {
	return emit(
		&v1.Batch{
			Records: []*v1.Record{{Id: r.GetId(), Value: &v1.Record_Host{Host: &v1.Host{Hostname: "wire-fixture"}}}},
		},
	)
}

func TestConcurrentUnaryPartialIO(t *testing.T) {
	t.Parallel()
	// Sixteen callers share the connection's bounded receive-window budget.
	client := testPair(
		t,
		Options{InitialWindow: 128 << 10},
		Options{InstanceID: "fixture-instance"},
		echoHandler,
		true,
	)
	if client.InstanceID() != "fixture-instance" {
		t.Fatal(client.InstanceID())
	}
	var wg sync.WaitGroup
	errorsCh := make(chan error, 16)
	ctx := testContext(t)
	for worker := range 16 {
		wg.Go(func() {
			for iteration := range 8 {
				id := fmt.Sprintf("%d/%d", worker, iteration)
				b, err := client.Call(ctx, &v1.Request{Probe: "fixture", Id: id, Operation: v1.Operation_GET})
				if err != nil {
					errorsCh <- err
					return
				}
				records := b.GetRecords()
				if len(records) != 1 || records[0].GetId() != id ||
					records[0].GetHost().GetHostname() != "wire-fixture" {
					errorsCh <- fmt.Errorf("wrong batch for %s", id)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Error(err)
	}
}

func requireStreamSequences(t *testing.T, stream *Stream, want []uint64) {
	t.Helper()
	for _, sequence := range want {
		batch, recvErr := stream.Recv(testContext(t))
		if recvErr != nil || batch.GetSequence() != sequence || batch.GetKind() != v1.EventKind_UPDATE {
			t.Fatalf("sequence %d: %v %v", sequence, batch, recvErr)
		}
	}
	if _, recvErr := stream.Recv(testContext(t)); !errors.Is(recvErr, io.EOF) {
		t.Fatalf("terminal: %v", recvErr)
	}
}

func TestWatchAndHistoryPreserveSequence(t *testing.T) {
	t.Parallel()
	for _, operation := range []v1.Operation{v1.Operation_WATCH, v1.Operation_HISTORY} {
		t.Run(operation.String(), func(t *testing.T) {
			t.Parallel()
			want := []uint64{3, 4, 9}
			client := testPair(
				t,
				Options{},
				Options{},
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					for _, sequence := range want {
						if err := emit(
							&v1.Batch{Sequence: sequence, Kind: v1.EventKind_UPDATE, InstanceId: "history-instance"},
						); err != nil {
							return err
						}
					}
					return nil
				},
				false,
			)
			stream, watchErr := client.Watch(testContext(t), &v1.Request{Operation: operation})
			if watchErr != nil {
				t.Fatal(watchErr)
			}
			defer stream.Close()
			requireStreamSequences(t, stream, want)
		})
	}
}

func TestHandlerStatusesAndUnaryValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		handler Handler
		code    v1.Code
		message string
	}{
		{"safe-extension", func(context.Context, *v1.Request, func(*v1.Batch) error) error {
			return extension.Status(v1.Code_PERMISSION_DENIED, "access denied")
		}, v1.Code_PERMISSION_DENIED, "access denied"},
		{"safe-protocol", func(context.Context, *v1.Request, func(*v1.Batch) error) error {
			return &Error{Code: v1.Code_NOT_FOUND, Message: "missing"}
		}, v1.Code_NOT_FOUND, "missing"},
		{"private-error", func(context.Context, *v1.Request, func(*v1.Batch) error) error {
			return errors.New("secret credential")
		}, v1.Code_INTERNAL, "handler failed"},
		{
			"panic",
			func(context.Context, *v1.Request, func(*v1.Batch) error) error { panic("private panic") },
			v1.Code_INTERNAL,
			"handler panicked",
		},
		{
			"no-batch",
			func(context.Context, *v1.Request, func(*v1.Batch) error) error { return nil },
			v1.Code_INTERNAL,
			"unary response contained no batch",
		},
		{
			"nil-batch",
			func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error { return emit(nil) },
			v1.Code_INTERNAL,
			"handler emitted a nil batch",
		},
		{"multiple-batches", func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			if err := emit(&v1.Batch{Sequence: 1}); err != nil {
				return err
			}
			return emit(&v1.Batch{Sequence: 2})
		}, v1.Code_INTERNAL, "handler emitted multiple unary batches"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := testPair(t, Options{}, Options{}, tc.handler, false)
			_, err := client.Call(testContext(t), &v1.Request{})
			requireCode(t, err, tc.code)
			if err.Error() != tc.message {
				t.Fatalf("unsafe or wrong message: %q", err.Error())
			}
		})
	}
}

func TestCancellationDoesNotStopOtherStreams(t *testing.T) {
	t.Parallel()
	started, stopped := make(chan struct{}), make(chan struct{})
	client := testPair(
		t,
		Options{},
		Options{},
		func(ctx context.Context, r *v1.Request, emit func(*v1.Batch) error) error {
			if r.GetOperation() != v1.Operation_WATCH {
				return echoHandler(ctx, r, emit)
			}
			close(started)
			<-ctx.Done()
			close(stopped)
			return ctx.Err()
		},
		false,
	)
	stream, watchErr := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if watchErr != nil {
		t.Fatal(watchErr)
	}
	await(t, started)
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	await(t, stopped)
	if _, err := stream.Recv(testContext(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := client.Call(testContext(t), &v1.Request{Id: "still-live"}); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRequestAndRecvDeadlines(t *testing.T) {
	t.Parallel()
	for _, remoteDeadline := range []bool{false, true} {
		t.Run(strconv.FormatBool(remoteDeadline), func(t *testing.T) {
			t.Parallel()
			started, stopped := make(chan struct{}), make(chan struct{})
			client := testPair(
				t,
				Options{},
				Options{},
				func(ctx context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
					close(started)
					<-ctx.Done()
					close(stopped)
					return ctx.Err()
				},
				false,
			)
			request := &v1.Request{Operation: v1.Operation_WATCH}
			if remoteDeadline {
				request.TimeoutMs = 20
			}
			stream, watchErr := client.Watch(testContext(t), request)
			if watchErr != nil {
				t.Fatal(watchErr)
			}
			recvCtx := testContext(t)
			if !remoteDeadline {
				await(t, started)
				var cancel context.CancelFunc
				recvCtx, cancel = context.WithTimeout(recvCtx, 20*time.Millisecond)
				defer cancel()
			}
			if _, err := stream.Recv(recvCtx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("deadline: %v", err)
			}
			if !remoteDeadline {
				await(t, stopped)
				return
			}
			// The server skips a handler whose deadline expired before it started,
			// so a remote deadline only proves a stop when the handler ran.
			select {
			case <-started:
				await(t, stopped)
			default:
			}
		})
	}
}

func TestStreamQuotas(t *testing.T) {
	t.Parallel()
	client := testPair(
		t,
		Options{MaxStreams: 2},
		Options{},
		func(ctx context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
			<-ctx.Done()
			return ctx.Err()
		},
		false,
	)
	first, firstErr := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	second, secondErr := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if secondErr != nil {
		t.Fatal(secondErr)
	}
	if _, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH}); err == nil {
		t.Fatal("unbounded client streams")
	} else {
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
	_ = first.Close()
	waitState(t, client.session, func() bool { return len(client.session.streams) == 1 })
	third, thirdErr := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if thirdErr != nil {
		t.Fatal(thirdErr)
	}
	_ = second.Close()
	_ = third.Close()
}

func TestServerStreamQuota(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	client := testPair(
		t,
		Options{MaxStreams: 3},
		Options{MaxStreams: 1},
		func(ctx context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
			entered <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		},
		false,
	)
	first, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first handler not started")
	}
	second, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = second.Recv(testContext(t)); err == nil {
		t.Fatal("unbounded server streams")
	} else {
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
}

func TestSlowConsumerIsBackpressuredAndBounded(t *testing.T) {
	t.Parallel()
	client := testPair(
		t,
		Options{InitialWindow: 4096},
		Options{InitialWindow: 4096},
		func(ctx context.Context, r *v1.Request, emit func(*v1.Batch) error) error {
			if r.GetOperation() != v1.Operation_WATCH {
				return echoHandler(ctx, r, emit)
			}
			for sequence := range 1000 {
				if err := emit(&v1.Batch{Sequence: uint64(sequence + 1)}); err != nil {
					return err
				}
			}
			return nil
		},
		false,
	)
	stream, watchErr := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if watchErr != nil {
		t.Fatal(watchErr)
	}
	waitState(t, client.session, func() bool {
		return stream.state.cancelled || stream.state.inCount == maxQueuedFrames
	})
	client.session.mu.Lock()
	cancelled := stream.state.cancelled
	bounded := stream.state.inCount <= maxQueuedFrames &&
		stream.state.inBytes <= stream.state.receiveReservation && client.session.pending <= maxDataPending
	client.session.mu.Unlock()
	if cancelled || !bounded {
		t.Fatalf("slow receiver lost its bounded stream: cancelled=%t bounded=%t", cancelled, bounded)
	}
	if _, err := client.Call(testContext(t), &v1.Request{Id: "other-stream"}); err != nil {
		t.Fatal(err)
	}
	for sequence := uint64(1); sequence <= 1000; sequence++ {
		batch, err := stream.Recv(testContext(t))
		if err != nil || batch.GetSequence() != sequence {
			t.Fatalf("ordered batch %d: got %v, error %v", sequence, batch, err)
		}
	}
	if _, err := stream.Recv(testContext(t)); !errors.Is(err, io.EOF) {
		t.Fatalf("finite slow stream did not end: %v", err)
	}
}

func startRawServer(t *testing.T, options Options, h Handler) (net.Conn, *session) {
	t.Helper()
	o, normalizeErr := normalize(options)
	if normalizeErr != nil {
		t.Fatal(normalizeErr)
	}
	left, right := net.Pipe()
	if deadlineErr := left.SetDeadline(time.Now().Add(5 * time.Second)); deadlineErr != nil {
		t.Fatal(deadlineErr)
	}
	c := newSession(
		testContext(t),
		right,
		o,
		negotiated{maximum: o.MaxFrame, window: o.InitialWindow, instance: "raw-server"},
		h,
	)
	c.start()
	t.Cleanup(func() { c.shutdown(ErrClosed); _ = left.Close() })
	return left, c
}

func sendRequest(t *testing.T, w io.Writer, id uint32, r *v1.Request) {
	t.Helper()
	p, marshalErr := proto.Marshal(r)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if err := writeFrame(w, frame{stream: id, typ: frameRequest, payload: p}, HardMaxFrame); err != nil {
		t.Fatal(err)
	}
}

func readWire(t *testing.T, r io.Reader) frame {
	t.Helper()
	f, err := readFrame(r, HardMaxFrame)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func word(n uint64) []byte {
	p := make([]byte, 8)
	binary.BigEndian.PutUint64(p, n)
	return p
}

func TestCreditAndControlProgressWhileDataStalls(t *testing.T) {
	t.Parallel()
	batch := &v1.Batch{Sequence: 1, NextCursor: strings.Repeat("x", 48)}
	size := uint64(proto.Size(batch))
	queued := make(chan struct{})
	peer, server := startRawServer(
		t,
		Options{InitialWindow: size},
		func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			if err := emit(batch); err != nil {
				return err
			}
			if err := emit(batch); err != nil {
				return err
			}
			close(queued)
			return nil
		},
	)
	sendRequest(t, peer, 1, &v1.Request{Operation: v1.Operation_WATCH})
	await(t, queued)
	if f := readWire(t, peer); f.typ != frameResponse || uint64(len(f.payload)) != size {
		t.Fatalf("first: %#v", f)
	}
	waitState(
		t,
		server,
		func() bool { s := server.streams[1]; return s != nil && s.sendCredit == 0 && s.outCount == 1 },
	)
	if err := writeFrame(peer, frame{typ: framePing, payload: word(91)}, DefaultMaxFrame); err != nil {
		t.Fatal(err)
	}
	if f := readWire(t, peer); f.typ != framePong || binary.BigEndian.Uint64(f.payload) != 91 {
		t.Fatalf("control blocked behind exhausted data credit: %#v", f)
	}
	if err := writeFrame(
		peer,
		frame{stream: 1, typ: frameWindowUpdate, payload: word(size)},
		DefaultMaxFrame,
	); err != nil {
		t.Fatal(err)
	}
	if f := readWire(t, peer); f.typ != frameData {
		t.Fatalf("second: %#v", f)
	}
	if f := readWire(t, peer); f.typ != frameEnd {
		t.Fatalf("terminal: %#v", f)
	}
}

func TestCreditOverflowAndInvalidState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		f       frame
		initial bool
	}{
		{"overflow-credit", frame{stream: 1, typ: frameWindowUpdate, payload: word(math.MaxUint64)}, true},
		{"zero-credit", frame{stream: 1, typ: frameWindowUpdate, payload: word(0)}, true},
		{"unopened-credit", frame{stream: 3, typ: frameWindowUpdate, payload: word(1)}, true},
		{"unopened-cancel", frame{stream: 3, typ: frameCancel}, true},
		{"duplicate-request", frame{stream: 1, typ: frameRequest}, true},
		{"server-only-frame", frame{stream: 1, typ: frameResponse}, false},
		{"second-hello", frame{typ: frameHello}, false},
		{"unsolicited-pong", frame{typ: framePong, payload: word(1)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			peer, server := startRawServer(
				t,
				Options{InitialWindow: 64},
				func(ctx context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
					<-ctx.Done()
					return ctx.Err()
				},
			)
			if tc.initial {
				sendRequest(t, peer, 1, &v1.Request{Operation: v1.Operation_WATCH})
			}
			if err := writeFrame(peer, tc.f, DefaultMaxFrame); err != nil {
				t.Fatal(err)
			}
			if f := readWire(t, peer); f.typ != frameGoAway {
				t.Fatalf("invalid state did not terminate connection: %#v", f)
			}
			await(t, server.done)
		})
	}
}

func TestMalformedProtobufRejectsOnlyRequest(t *testing.T) {
	t.Parallel()
	peer, _ := startRawServer(t, Options{}, echoHandler)
	if err := writeFrame(
		peer,
		frame{stream: 1, typ: frameRequest, payload: []byte{0xff}},
		DefaultMaxFrame,
	); err != nil {
		t.Fatal(err)
	}
	f := readWire(t, peer)
	if f.typ != frameError || f.stream != 1 {
		t.Fatalf("malformed request: %#v", f)
	}
	e, err := decodeStatus(f.payload, false)
	if err != nil || e.Code != v1.Code_INVALID_ARGUMENT {
		t.Fatalf("status: %v %v", e, err)
	}
	sendRequest(t, peer, 3, &v1.Request{Id: "valid"})
	if f = readWire(t, peer); f.typ != frameResponse {
		t.Fatal(f.typ)
	}
	if f = readWire(t, peer); f.typ != frameEnd {
		t.Fatal(f.typ)
	}
}

func TestOversizedBatchReportsResourceExhausted(t *testing.T) {
	t.Parallel()
	client := testPair(
		t,
		Options{InitialWindow: 8},
		Options{InitialWindow: 8},
		func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			return emit(&v1.Batch{NextCursor: strings.Repeat("x", 9)})
		},
		false,
	)
	if _, err := client.Call(testContext(t), &v1.Request{}); err == nil {
		t.Fatal("oversized batch accepted")
	} else {
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
}

func TestPendingByteQuota(t *testing.T) {
	t.Parallel()
	o, normalizeErr := normalize(Options{MaxFrame: HardMaxFrame})
	if normalizeErr != nil {
		t.Fatal(normalizeErr)
	}
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	c := newSession(
		testContext(t),
		left,
		o,
		negotiated{maximum: HardMaxFrame, window: o.InitialWindow, instance: "pending"},
		nil,
	)
	defer c.shutdown(ErrClosed)
	request := &v1.Request{Probe: strings.Repeat("x", int(DefaultMaxFrame)), Operation: v1.Operation_WATCH}
	capacity := maxDataPending / (proto.Size(request) + int(o.InitialWindow))
	for range capacity {
		if _, err := c.open(testContext(t), request); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.open(testContext(t), request); err == nil {
		t.Fatal("pending quota not enforced")
	} else {
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending > maxDataPending || len(c.streams) != capacity {
		t.Fatalf("pending=%d streams=%d", c.pending, len(c.streams))
	}
}

func TestRequestMemoryCannotDeadlockEmission(t *testing.T) {
	t.Parallel()
	o, _ := normalize(Options{})
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	c := newSession(testContext(t), left, o, negotiated{maximum: o.MaxFrame, window: o.InitialWindow}, echoHandler)
	defer c.shutdown(ErrClosed)
	ctx, cancel := context.WithCancel(c.ctx)
	c.mu.Lock()
	s := c.newStreamLocked(ctx, 1, cancel, true)
	c.requestPending, c.pending = maxDataPending-1, maxDataPending-1
	c.mu.Unlock()
	if err := c.emit(s, &v1.Batch{Sequence: 1}); err == nil {
		t.Fatal("emission deadlocked or accepted impossible capacity")
	} else {
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
}

func disconnectedBatchStream(t *testing.T, complete bool) *Stream {
	t.Helper()
	client := testPair(
		t,
		Options{},
		Options{},
		func(ctx context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			if err := emit(&v1.Batch{Sequence: 77}); err != nil {
				return err
			}
			if !complete {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
		false,
	)
	stream, watchErr := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if watchErr != nil {
		t.Fatal(watchErr)
	}
	waitState(
		t,
		client.session,
		func() bool { return stream.state.inCount == 1 && (!complete || stream.state.peerEnded) },
	)
	_ = client.session.rw.Close()
	await(t, client.session.done)
	return stream
}

func TestDisconnectPreservesReceivedBatches(t *testing.T) {
	t.Parallel()
	for _, complete := range []bool{false, true} {
		t.Run(strconv.FormatBool(complete), func(t *testing.T) {
			t.Parallel()
			stream := disconnectedBatchStream(t, complete)
			batch, err := stream.Recv(testContext(t))
			if err != nil || batch.GetSequence() != 77 {
				t.Fatalf("lost decoded batch: %v %v", batch, err)
			}
			_, err = stream.Recv(testContext(t))
			if complete && !errors.Is(err, io.EOF) {
				t.Fatalf("completed stream: %v", err)
			}
			if !complete && (err == nil || errors.Is(err, io.EOF)) {
				t.Fatalf("unexpected disconnect hidden: %v", err)
			}
		})
	}
}

func TestCloseAndGoAway(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{}, Options{}, echoHandler, false)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	await(t, client.session.done)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Call(testContext(t), &v1.Request{}); err == nil {
		t.Fatal("request accepted after GOAWAY")
	}
}

func TestOptionValidation(t *testing.T) {
	t.Parallel()
	for _, o := range []Options{
		{MaxFrame: 5}, {MaxFrame: HardMaxFrame + 1}, {MaxStreams: -1}, {MaxStreams: 33},
		{InitialWindow: uint64(maxPendingBytes) + 1}, {HeartbeatInterval: -1},
		{HeartbeatInterval: time.Second, HeartbeatTimeout: time.Second}, {InstanceID: strings.Repeat("x", 257)},
	} {
		if _, err := normalize(o); err == nil {
			t.Fatalf("accepted options: %#v", o)
		}
	}
	for _, n := range []uint32{6, DefaultMaxFrame, HardMaxFrame} {
		if _, err := normalize(Options{MaxFrame: n}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEmptyBatchesAcknowledgeAndDrain(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{InitialWindow: 64}, Options{InitialWindow: 64},
		func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			for range 40 {
				if err := emit(&v1.Batch{}); err != nil {
					return err
				}
			}
			return nil
		}, false)
	stream, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, client.session, func() bool { return stream.state.inCount == maxQueuedFrames })
	received := 0
	for {
		batches, recvErr := stream.RecvBatch(testContext(t))
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil || len(batches) == 0 || len(batches) > maxQueuedFrames {
			t.Fatalf("empty batch drain: count=%d error=%v", len(batches), recvErr)
		}
		for _, batch := range batches {
			if !proto.Equal(batch, &v1.Batch{}) {
				t.Fatalf("empty batch normalization changed its typed value: %v", batch)
			}
		}
		received += len(batches)
	}
	if received != 40 {
		t.Fatalf("received %d empty batches, want 40", received)
	}
}

func TestRecvBatchPreservesQueuedDataBeforeError(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{}, Options{},
		func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			for sequence := uint64(1); sequence <= 4; sequence++ {
				if err := emit(&v1.Batch{Sequence: sequence}); err != nil {
					return err
				}
			}
			return status(v1.Code_PERMISSION_DENIED, "denied after data")
		}, false)
	stream, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, client.session, func() bool { return stream.state.peerEnded })
	batches, err := stream.RecvBatch(testContext(t))
	if err != nil || len(batches) != 4 {
		t.Fatalf("queued batches lost before error: count=%d error=%v", len(batches), err)
	}
	for index, batch := range batches {
		if batch.GetSequence() != uint64(index+1) {
			t.Fatalf("drain changed order at %d: %v", index, batch)
		}
	}
	if _, err = stream.RecvBatch(testContext(t)); err == nil {
		t.Fatal("drain concealed terminal status")
	} else {
		requireCode(t, err, v1.Code_PERMISSION_DENIED)
	}
}

func TestRecvBatchWaitsOnlyForFirstBatch(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{}, Options{},
		func(ctx context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			if err := emit(&v1.Batch{Sequence: 1}); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}, false)
	stream, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	batches, err := stream.RecvBatch(testContext(t))
	if err != nil || len(batches) != 1 || batches[0].GetSequence() != 1 {
		t.Fatalf("drain waited beyond its first batch: count=%d error=%v", len(batches), err)
	}
}

func filesystemObservationRequest() *v1.Request {
	return &v1.Request{
		Probe: "filesystem.observe", Operation: v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
		FilesystemObserve: &v1.FilesystemObserveRequest{
			ContractVersion: 1,
			Target: &v1.FilesystemTarget{
				Root: &v1.FilesystemRootRef{Id: "fixture", Generation: "root-generation"},
				Path: &v1.FilesystemPath{Encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES},
			},
		},
	}
}

func filesystemObservationBatch(sequence uint64) *v1.Batch {
	observation := &v1.FilesystemObservation{
		ContractVersion: 1, Target: filesystemObservationRequest().GetFilesystemObserve().GetTarget(),
		ObservedAtUnixNano: int64(sequence),
	}
	if sequence == 1 {
		observation.Update = &v1.FilesystemObservation_Ready{Ready: &v1.FilesystemObservationReady{
			Backend: "fixture", DirectoryIdentity: []byte("held-directory"),
			Limitations: []string{"Invalidation only"}, MaxObservations: 2, MaxPathComponents: 32,
		}}
	} else {
		observation.Update = &v1.FilesystemObservation_DirectoryDirty{DirectoryDirty: &v1.FilesystemDirectoryDirty{}}
	}
	return &v1.Batch{
		InstanceId: "observation-instance", SourceGeneration: "observation-source", Sequence: sequence,
		FilesystemObservation: observation,
	}
}

func TestFilesystemObservationUsesDedicatedTypedStream(t *testing.T) {
	t.Parallel()
	admitted := make(chan struct{}, 1)
	client := testPair(t, Options{}, Options{},
		func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			admitted <- struct{}{}
			want := filesystemObservationRequest()
			want.TimeoutMs = request.GetTimeoutMs()
			if !proto.Equal(request, want) {
				return extension.Status(v1.Code_INVALID_ARGUMENT, "observation request changed")
			}
			for sequence := uint64(1); sequence <= 3; sequence++ {
				if err := emit(filesystemObservationBatch(sequence)); err != nil {
					return err
				}
			}
			return nil
		}, true)
	if _, err := client.Call(testContext(t), filesystemObservationRequest()); err == nil {
		t.Fatal("unary Call accepted an observation stream")
	} else {
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
	select {
	case <-admitted:
		t.Fatal("unary rejection reached the handler")
	default:
	}
	stream, err := client.Watch(testContext(t), filesystemObservationRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for sequence := uint64(1); sequence <= 3; sequence++ {
		batch, recvErr := stream.Recv(testContext(t))
		if recvErr != nil || !proto.Equal(batch, filesystemObservationBatch(sequence)) {
			t.Fatalf("typed observation %d changed: batch=%v error=%v", sequence, batch, recvErr)
		}
	}
	if _, err = stream.Recv(testContext(t)); !errors.Is(err, io.EOF) {
		t.Fatalf("observation terminal: %v", err)
	}
	waitState(t, client.session, func() bool {
		return len(client.session.streams) == 0 && client.session.pending == 0
	})
}

func TestFilesystemObservationOldPeerRejectsBeforeReady(t *testing.T) {
	t.Parallel()
	peer, client := startRawClient(t, Options{})
	stream, err := client.Watch(testContext(t), filesystemObservationRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	requestFrame := readWire(t, peer)
	var request v1.Request
	if err = proto.Unmarshal(requestFrame.payload, &request); err != nil {
		t.Fatal(err)
	}
	if requestFrame.typ != frameRequest || request.GetOperation() != v1.Operation_OPERATION_FILESYSTEM_OBSERVE ||
		request.GetFilesystemObserve().GetContractVersion() != 1 {
		t.Fatalf("dedicated request lost fail-closed negotiation: %v", &request)
	}
	if err = writeFrame(peer, frame{
		stream: requestFrame.stream, typ: frameError,
		payload: statusPayload(status(v1.Code_INVALID_ARGUMENT, "unknown operation")),
	}, DefaultMaxFrame); err != nil {
		t.Fatal(err)
	}
	batch, err := stream.Recv(testContext(t))
	if batch != nil {
		t.Fatal("old peer established observation without Ready")
	}
	requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	waitState(t, client.session, func() bool { return client.session.pending == 0 })
}

func TestFilesystemObservationAbortPreservesDeliveredHints(t *testing.T) {
	t.Parallel()
	hooks := make(chan func(error) bool, 1)
	client := testPair(t, Options{}, Options{},
		func(ctx context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			hooks <- func(err error) bool { return extension.AbortResponse(ctx, err) }
			for sequence := uint64(1); sequence <= 2; sequence++ {
				if err := emit(filesystemObservationBatch(sequence)); err != nil {
					return err
				}
			}
			<-ctx.Done()
			return ctx.Err()
		}, false)
	stream, err := client.Watch(testContext(t), filesystemObservationRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	waitState(t, client.session, func() bool { return stream.state.inCount == 2 })
	select {
	case abort := <-hooks:
		if !abort(extension.Status(v1.Code_RESYNC_REQUIRED, "native attachment lost")) {
			t.Fatal("handler context omitted response-abort hook")
		}
	case <-testContext(t).Done():
		t.Fatal("handler did not expose its owned hook")
	}
	waitState(t, client.session, func() bool {
		return stream.state.peerEnded && stream.state.inCount == 2
	})
	client.session.mu.Lock()
	retained := stream.state.receiveReservation != 0 && client.session.pending == stream.state.receiveReservation
	client.session.mu.Unlock()
	if !retained {
		t.Fatal("terminal released capacity before delivered hints were drained")
	}
	for sequence := uint64(1); sequence <= 2; sequence++ {
		batch, recvErr := stream.Recv(testContext(t))
		if recvErr != nil || !proto.Equal(batch, filesystemObservationBatch(sequence)) {
			t.Fatalf("abort retracted delivered hint %d: batch=%v error=%v", sequence, batch, recvErr)
		}
	}
	if _, err = stream.Recv(testContext(t)); err == nil {
		t.Fatal("abort silently dropped its terminal loss status")
	} else {
		requireCode(t, err, v1.Code_RESYNC_REQUIRED)
	}
	waitState(t, client.session, func() bool {
		return client.session.pending == 0 && stream.state.receiveReservation == 0
	})
}

func packageManagementRequest() *v1.Request {
	return &v1.Request{
		Probe: managementProbe, Operation: v1.Operation_OPERATION_PACKAGE_MANAGEMENT,
		PackageManagement: &v1.PackageManagementRequest{
			ContractVersion: managementContractVersion,
			Action: &v1.PackageManagementRequest_Discover{
				Discover: &v1.PackageManagementDiscoverRequest{},
			},
		},
	}
}

func packageManagementBatch() *v1.Batch {
	return &v1.Batch{PackageManagement: &v1.PackageManagementResult{
		ContractVersion: managementContractVersion,
		Result: &v1.PackageManagementResult_Discover{
			Discover: &v1.PackageManagementDiscoverResult{},
		},
	}}
}

func TestPackageManagementUsesDedicatedUnaryDomain(t *testing.T) {
	t.Parallel()
	want := packageManagementBatch()
	client := testPair(t, Options{}, Options{},
		func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			if request.GetPackageManagement().GetDiscover() == nil ||
				request.GetPackageManagement().GetContractVersion() != managementContractVersion {
				return extension.Status(v1.Code_INTERNAL, "management request lost its typed domain")
			}
			return emit(want)
		}, true)
	got, err := client.Call(testContext(t), packageManagementRequest())
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("management unary: batch=%v error=%v", got, err)
	}
	_, err = client.Watch(testContext(t), packageManagementRequest())
	requireCode(t, err, v1.Code_INVALID_ARGUMENT)
}

func TestPackageManagementRejectsForeignRequestSelectors(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{}, Options{},
		func(context.Context, *v1.Request, func(*v1.Batch) error) error {
			return extension.Status(v1.Code_INTERNAL, "invalid management request reached handler")
		}, false)
	tests := []struct {
		name   string
		mutate func(*v1.Request)
	}{
		{"missing payload", func(r *v1.Request) { r.PackageManagement = nil }},
		{"wrong operation", func(r *v1.Request) { r.Operation = v1.Operation_LIST }},
		{"history", func(r *v1.Request) { r.Operation = v1.Operation_HISTORY }},
		{"wrong probe", func(r *v1.Request) { r.Probe = "packages" }},
		{"filesystem", func(r *v1.Request) { r.Filesystem = &v1.FilesystemRequest{} }},
		{"service control", func(r *v1.Request) { r.ServiceControl = &v1.ServiceControlRequest{} }},
		{"filesystem observation", func(r *v1.Request) { r.FilesystemObserve = &v1.FilesystemObserveRequest{} }},
		{"id", func(r *v1.Request) { r.Id = "foreign" }},
		{"limit", func(r *v1.Request) { r.Limit = 1 }},
		{"cursor", func(r *v1.Request) { r.Cursor = "foreign" }},
		{"interval", func(r *v1.Request) { r.IntervalMs = 1 }},
		{"replay", func(r *v1.Request) { r.AfterSequence = 1 }},
		{"instance", func(r *v1.Request) { r.InstanceId = "foreign" }},
		{"fields", func(r *v1.Request) { r.Fields = []string{"foreign"} }},
		{"filter", func(r *v1.Request) { r.Filter = &v1.Filter{} }},
		{"process action", func(r *v1.Request) { r.Action = &v1.Action{} }},
		{"source", func(r *v1.Request) { r.SourceGeneration = "foreign" }},
		{"zero version", func(r *v1.Request) { r.PackageManagement.ContractVersion = 0 }},
		{"unknown version", func(r *v1.Request) { r.PackageManagement.ContractVersion++ }},
		{"missing action", func(r *v1.Request) { r.PackageManagement.Action = nil }},
		{"unknown top field", func(r *v1.Request) { r.ProtoReflect().SetUnknown(managementUnknownWire()) }},
		{"unknown domain field", func(r *v1.Request) {
			r.GetPackageManagement().ProtoReflect().SetUnknown(managementUnknownWire())
		}},
		{"unknown leaf field", func(r *v1.Request) {
			r.GetPackageManagement().GetDiscover().ProtoReflect().SetUnknown(managementUnknownWire())
		}},
		{"unknown enum", func(r *v1.Request) {
			r.PackageManagement.Action = &v1.PackageManagementRequest_RefreshCatalogue{
				RefreshCatalogue: &v1.PackageCatalogueRefreshRequest{Source: -1},
			}
		}},
		{"missing lookup", func(r *v1.Request) {
			r.PackageManagement.Action = &v1.PackageManagementRequest_GetJob{GetJob: &v1.PackageJobGetRequest{}}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			request := packageManagementRequest()
			test.mutate(request)
			_, err := client.Call(testContext(t), request)
			requireCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
}

func managementUnknownWire() []byte {
	const unknownField protowire.Number = 127
	return protowire.AppendVarint(protowire.AppendTag(nil, unknownField, protowire.VarintType), 1)
}

func managementMarshal(t *testing.T, message proto.Message) []byte {
	t.Helper()
	raw, err := proto.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func managementWireMessage(raw []byte, number protowire.Number, payload []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(raw, number, protowire.BytesType), payload)
}

func managementRequestWire(t *testing.T, action []byte) []byte {
	t.Helper()
	request := packageManagementRequest()
	request.PackageManagement = nil
	return managementWireMessage(managementMarshal(t, request), requestManagementField, action)
}

func managementResultWire(result []byte) []byte {
	return managementWireMessage(nil, batchManagementField, result)
}

func TestPackageManagementRejectsMixedRawRequestUnions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		build func(*testing.T) []byte
	}{
		{"mixed action last valid", func(t *testing.T) []byte {
			t.Helper()
			action := &v1.PackageManagementRequest{ContractVersion: managementContractVersion}
			fields := action.ProtoReflect().Descriptor().Fields()
			raw := managementWireMessage(managementMarshal(t, action), fields.ByName("search_catalogue").Number(), nil)
			raw = managementWireMessage(raw, fields.ByName("discover").Number(), nil)
			return managementRequestWire(t, raw)
		}},
		{"duplicate action", func(t *testing.T) []byte {
			t.Helper()
			action := packageManagementRequest().GetPackageManagement()
			field := action.ProtoReflect().Descriptor().Fields().ByName("discover")
			raw := managementWireMessage(managementMarshal(t, action), field.Number(), nil)
			return managementRequestWire(t, raw)
		}},
		{"duplicate version", func(t *testing.T) []byte {
			t.Helper()
			action := packageManagementRequest().GetPackageManagement()
			field := action.ProtoReflect().Descriptor().Fields().ByName("contract_version")
			raw := protowire.AppendTag(managementMarshal(t, action), field.Number(), protowire.VarintType)
			raw = protowire.AppendVarint(raw, uint64(managementContractVersion))
			return managementRequestWire(t, raw)
		}},
		{"duplicate domain", func(t *testing.T) []byte {
			t.Helper()
			action := managementMarshal(t, packageManagementRequest().GetPackageManagement())
			return managementWireMessage(managementRequestWire(t, action), requestManagementField, action)
		}},
		{"mixed nested lookup last valid", func(t *testing.T) []byte {
			t.Helper()
			lookup := &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Ref{
				Ref: &v1.PackageJobRef{OwnerId: "owner", StoreEpoch: "epoch", JobId: "job"},
			}}
			keyField := lookup.ProtoReflect().Descriptor().Fields().ByName("key")
			key := &v1.PackageJobKey{AttemptToken: "authenticated-attempt", IntentDigest: "intent"}
			raw := managementWireMessage(managementMarshal(t, lookup), keyField.Number(), managementMarshal(t, key))
			action := &v1.PackageManagementRequest{ContractVersion: managementContractVersion}
			jobField := action.ProtoReflect().Descriptor().Fields().ByName("get_job")
			return managementRequestWire(t, managementWireMessage(managementMarshal(t, action), jobField.Number(), raw))
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			peer, _ := startRawServer(t, Options{},
				func(context.Context, *v1.Request, func(*v1.Batch) error) error {
					return extension.Status(v1.Code_INTERNAL, "mixed wire request reached handler")
				})
			if err := writeFrame(
				peer,
				frame{stream: 1, typ: frameRequest, payload: test.build(t)},
				HardMaxFrame,
			); err != nil {
				t.Fatal(err)
			}
			response := readWire(t, peer)
			if response.typ != frameError || response.stream != 1 {
				t.Fatalf("mixed wire request did not fail closed: %#v", response)
			}
			remote, err := decodeStatus(response.payload, false)
			if err != nil {
				t.Fatal(err)
			}
			requireCode(t, remote, v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestPackageManagementHandlerRejectsMixedResultDomains(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(*v1.Batch)
	}{
		{"missing result", func(b *v1.Batch) { b.PackageManagement = nil }},
		{"telemetry records", func(b *v1.Batch) { b.Records = []*v1.Record{{Id: "foreign"}} }},
		{"telemetry metadata", func(b *v1.Batch) { b.Metadata = &v1.Metadata{} }},
		{"telemetry sequence", func(b *v1.Batch) { b.Sequence = 1 }},
		{"filesystem", func(b *v1.Batch) { b.Filesystem = &v1.FilesystemResult{} }},
		{"service control", func(b *v1.Batch) { b.ServiceControl = &v1.ServiceControlResult{} }},
		{"filesystem observation", func(b *v1.Batch) { b.FilesystemObservation = &v1.FilesystemObservation{} }},
		{"wrong version", func(b *v1.Batch) { b.PackageManagement.ContractVersion++ }},
		{"missing result union", func(b *v1.Batch) { b.PackageManagement.Result = nil }},
		{
			"nil result payload",
			func(b *v1.Batch) { b.PackageManagement.Result = &v1.PackageManagementResult_Discover{} },
		},
		{"wrong result branch", func(b *v1.Batch) {
			b.PackageManagement.Result = &v1.PackageManagementResult_SubmitUpgrade{
				SubmitUpgrade: &v1.PackageJobReceipt{},
			}
		}},
		{"unknown nested field", func(b *v1.Batch) {
			b.GetPackageManagement().GetDiscover().ProtoReflect().SetUnknown(managementUnknownWire())
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := testPair(t, Options{}, Options{},
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					batch := packageManagementBatch()
					test.mutate(batch)
					return emit(batch)
				}, false)
			_, err := client.Call(testContext(t), packageManagementRequest())
			requireCode(t, err, v1.Code_INTERNAL)
		})
	}
}

func TestPackageManagementRejectsMixedRawResultUnions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		build func(*testing.T) []byte
	}{
		{"mixed result last matching", func(t *testing.T) []byte {
			t.Helper()
			result := &v1.PackageManagementResult{ContractVersion: managementContractVersion}
			fields := result.ProtoReflect().Descriptor().Fields()
			raw := managementWireMessage(managementMarshal(t, result), fields.ByName("search_catalogue").Number(), nil)
			raw = managementWireMessage(raw, fields.ByName("discover").Number(), nil)
			return managementResultWire(raw)
		}},
		{"duplicate result", func(t *testing.T) []byte {
			t.Helper()
			result := packageManagementBatch().GetPackageManagement()
			field := result.ProtoReflect().Descriptor().Fields().ByName("discover")
			return managementResultWire(managementWireMessage(managementMarshal(t, result), field.Number(), nil))
		}},
		{"duplicate domain", func(t *testing.T) []byte {
			t.Helper()
			result := managementMarshal(t, packageManagementBatch().GetPackageManagement())
			return managementWireMessage(managementResultWire(result), batchManagementField, result)
		}},
		{"unknown field", func(t *testing.T) []byte {
			t.Helper()
			batch := packageManagementBatch()
			batch.ProtoReflect().SetUnknown(managementUnknownWire())
			return managementMarshal(t, batch)
		}},
		{"unknown enum", func(t *testing.T) []byte {
			t.Helper()
			batch := packageManagementBatch()
			batch.PackageManagement.GetDiscover().Providers = []*v1.PackageManagedProvider{
				{NativeKinds: []v1.PackageNativeKind{-1}},
			}
			return managementMarshal(t, batch)
		}},
		{"telemetry mixed", func(t *testing.T) []byte {
			t.Helper()
			batch := packageManagementBatch()
			batch.Sequence = 1
			return managementMarshal(t, batch)
		}},
		{"wrong result branch", func(t *testing.T) []byte {
			t.Helper()
			batch := packageManagementBatch()
			batch.PackageManagement.Result = &v1.PackageManagementResult_GetJob{GetJob: &v1.PackageJobReceipt{}}
			return managementMarshal(t, batch)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			peer, client := startRawClient(t, Options{})
			done := make(chan error, 1)
			go func() {
				_, err := client.Call(testContext(t), packageManagementRequest())
				done <- err
			}()
			if request := readWire(t, peer); request.typ != frameRequest {
				t.Fatalf("management request missing: %#v", request)
			}
			if err := writeFrame(
				peer,
				frame{stream: 1, typ: frameResponse, payload: test.build(t)},
				HardMaxFrame,
			); err != nil {
				t.Fatal(err)
			}
			var wireError *FrameError
			if err := <-done; !errors.As(err, &wireError) {
				t.Fatalf("mixed result was not rejected as a wire error: %v", err)
			}
		})
	}
}

func TestPackageManagementCannotEnterOtherDomains(t *testing.T) {
	t.Parallel()
	for _, operation := range []v1.Operation{
		v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH, v1.Operation_EXECUTE,
		v1.Operation_HISTORY, v1.Operation_OPERATION_FILESYSTEM, v1.Operation_OPERATION_SERVICE_CONTROL,
		v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
	} {
		t.Run(operation.String(), func(t *testing.T) {
			t.Parallel()
			client := testPair(t, Options{}, Options{},
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(packageManagementBatch())
				}, false)
			request := &v1.Request{Probe: "fixture", Operation: operation}
			if streamingRequest(request) {
				stream, err := client.Watch(testContext(t), request)
				if err != nil {
					t.Fatal(err)
				}
				defer stream.Close()
				_, err = stream.Recv(testContext(t))
				requireCode(t, err, v1.Code_INTERNAL)
			} else {
				_, err := client.Call(testContext(t), request)
				requireCode(t, err, v1.Code_INTERNAL)
			}
		})
	}
}

func TestPackageManagementPreservesAuthenticatedAttemptAndIndependentJobFacets(t *testing.T) {
	t.Parallel()
	const attempt, digest, phrase = "owner-authenticated-attempt", "canonical-intent", "UPGRADE exact/formula"
	receipt := &v1.PackageJobReceipt{
		Ref:                &v1.PackageJobRef{OwnerId: "owner", StoreEpoch: "epoch", JobId: "job"},
		IntentDigest:       digest,
		AttemptTokenDigest: "token-digest",
		Sequence:           1,
		Phase:              v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE,
		Submission:         v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED,
		NativeResult: &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE, Started: true,
		},
		Verification: &v1.PackageTargetVerification{
			Status:                  v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED,
			BeforeInstalledVersions: []string{"1_0"}, AfterInstalledVersions: []string{"2_1"},
			ExpectedCurrentVersion: "2_1",
		},
		Output: &v1.PackageJobOutput{
			StdoutBytes:    10,
			StderrBytes:    20,
			RetainedBytes:  5,
			DiscardedBytes: 25,
			Truncated:      true,
		},
		Cancellation:             v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_TOO_LATE,
		EffectEnvelopeQuality:    v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY,
		ContinuingEffectsUnknown: true,
		ActiveBarrier:            true,
	}
	client := testPair(t, Options{}, Options{},
		func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			result := &v1.PackageManagementResult{ContractVersion: managementContractVersion}
			switch action := request.GetPackageManagement().GetAction().(type) {
			case *v1.PackageManagementRequest_SubmitUpgrade:
				submit := action.SubmitUpgrade
				if submit.GetAttemptToken() != attempt || submit.GetIntentDigest() != digest ||
					submit.GetApprovalPhrase() != phrase {
					return extension.Status(v1.Code_INTERNAL, "authenticated approval binding changed in transport")
				}
				result.Result = &v1.PackageManagementResult_SubmitUpgrade{SubmitUpgrade: receipt}
			case *v1.PackageManagementRequest_GetJob:
				key := action.GetJob.GetKey()
				if key.GetAttemptToken() != attempt || key.GetIntentDigest() != digest {
					return extension.Status(v1.Code_INTERNAL, "read-only reconnect lookup binding changed in transport")
				}
				result.Result = &v1.PackageManagementResult_GetJob{GetJob: receipt}
			default:
				return extension.Status(v1.Code_INTERNAL, "unexpected management branch")
			}
			return emit(&v1.Batch{PackageManagement: result})
		}, true)
	request := packageManagementRequest()
	request.PackageManagement.Action = &v1.PackageManagementRequest_SubmitUpgrade{
		SubmitUpgrade: &v1.PackageUpgradeSubmitRequest{
			ProposalId: "proposal", IntentDigest: digest, AttemptToken: attempt, ApprovalPhrase: phrase,
		},
	}
	batch, err := client.Call(testContext(t), request)
	if err != nil || !proto.Equal(batch.GetPackageManagement().GetSubmitUpgrade(), receipt) {
		t.Fatalf("submission facets changed: batch=%v error=%v", batch, err)
	}
	request.PackageManagement.Action = &v1.PackageManagementRequest_GetJob{
		GetJob: &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Key{
			Key: &v1.PackageJobKey{AttemptToken: attempt, IntentDigest: digest},
		}},
	}
	batch, err = client.Call(testContext(t), request)
	if err != nil || !proto.Equal(batch.GetPackageManagement().GetGetJob(), receipt) {
		t.Fatalf("reconnect facets changed: batch=%v error=%v", batch, err)
	}
}

func TestPackageManagementBoundsRequestAndProjectionBytes(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{}, Options{},
		func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			return emit(packageManagementBatch())
		}, false)
	request := packageManagementRequest()
	request.PackageManagement.Action = &v1.PackageManagementRequest_SearchCatalogue{
		SearchCatalogue: &v1.PackageCatalogueSearchRequest{
			Source: v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA,
			Query:  strings.Repeat("x", managementMaxRequestBytes),
		},
	}
	_, err := client.Call(testContext(t), request)
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	batch := packageManagementBatch()
	batch.PackageManagement.GetDiscover().Providers = []*v1.PackageManagedProvider{{
		DisplayScope: strings.Repeat("x", managementMaxResponseBytes),
	}}
	err = validateResponseDomain(responseDomainForRequest(packageManagementRequest()), batch, proto.Size(batch))
	if _, ok := errors.AsType[*FrameError](err); !ok {
		t.Fatalf("unbounded projection accepted: %v", err)
	}
	if _, err = client.Call(testContext(t), packageManagementRequest()); err != nil {
		t.Fatalf("over-budget request poisoned later bounded request: %v", err)
	}
}
