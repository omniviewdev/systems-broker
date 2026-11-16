package protocol //nolint:testpackage // Regression tests construct private scheduler state and inspect reserved queues and handler slots.

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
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

func mutationCapacityRequest(t *testing.T, id uint32, operation v1.Operation, paddedBytes int) frame {
	t.Helper()
	payload, err := (proto.MarshalOptions{}).MarshalAppend(
		make([]byte, 0, paddedBytes), &v1.Request{Probe: "capacity", Operation: operation},
	)
	if err != nil {
		t.Fatal(err)
	}
	if paddedBytes != 0 {
		const paddingField = 127
		padding := paddedBytes - len(payload) - protowire.SizeTag(paddingField) -
			protowire.SizeVarint(uint64(paddedBytes))
		payload = protowire.AppendTag(payload, paddingField, protowire.BytesType)
		payload = protowire.AppendVarint(payload, uint64(padding))
		payload = payload[:len(payload)+padding]
		if len(payload) != paddedBytes {
			t.Fatalf("padded request size=%d; want %d", len(payload), paddedBytes)
		}
	}
	return frame{stream: id, typ: frameRequest, payload: payload}
}

func requireMutationCapacityRejection(
	t *testing.T,
	c *session,
	id uint32,
	retained int,
	mutated <-chan struct{},
) {
	t.Helper()
	c.mu.Lock()
	admitted := c.streams[id] != nil
	pending, requestPending, controls := c.pending, c.requestPending, c.controlCount
	rejection := c.controls[c.controlHead]
	c.mu.Unlock()
	if admitted || len(mutated) != 0 {
		t.Fatal("side-effect handler ran without reserved evidence capacity")
	}
	if pending != retained || requestPending != retained || controls != 1 ||
		rejection.stream != id || rejection.typ != frameError {
		t.Fatalf(
			"failed admission retained resources or lost status: pending=%d requests=%d",
			pending, requestPending,
		)
	}
	err, decodeErr := decodeStatus(rejection.payload, false)
	if decodeErr != nil {
		t.Fatal(decodeErr)
	}
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
}

func checkMutationCapacityAdmission(t *testing.T, operation v1.Operation, pressure string) {
	t.Helper()
	entered, mutated := make(chan struct{}), make(chan struct{}, 1)
	c := isolatedSession(t, func(ctx context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
		if q.GetOperation() == v1.Operation_WATCH {
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}
		mutated <- struct{}{}
		return emit(&v1.Batch{Sequence: 1})
	})
	c.maximum = HardMaxFrame
	id, paddedBytes, retained := uint32(1), maxDataPending, 0
	if pressure == "retained watch" {
		watch := mutationCapacityRequest(t, id, v1.Operation_WATCH, maxDataPending-int(DefaultMaxFrame)/2)
		if err := c.handleRequest(watch); err != nil {
			t.Fatal(err)
		}
		await(t, entered)
		id, paddedBytes, retained = 3, 0, len(watch.payload)
	}
	if err := c.handleRequest(mutationCapacityRequest(t, id, operation, paddedBytes)); err != nil {
		t.Fatal(err)
	}
	requireMutationCapacityRejection(t, c, id, retained, mutated)
}

func TestMutationAdmissionRequiresEvidenceCapacity(t *testing.T) {
	t.Parallel()
	for _, operation := range []v1.Operation{v1.Operation_EXECUTE, v1.Operation_OPERATION_SERVICE_CONTROL} {
		for _, pressure := range []string{"retained watch", "zero budget"} {
			t.Run(operation.String()+"/"+pressure, func(t *testing.T) {
				t.Parallel()
				checkMutationCapacityAdmission(t, operation, pressure)
			})
		}
	}
}

func TestMutationReservationProtectsResponseFromLaterRequests(t *testing.T) {
	t.Parallel()
	entered, release, emitted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	var budget int
	c := isolatedSession(t, func(ctx context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		budget = extension.ResponseBudget(ctx)
		close(entered)
		<-release
		result := &v1.Batch{NextCursor: strings.Repeat("x", budget-
			protowire.SizeTag(3)-protowire.SizeVarint(uint64(budget)))}
		err := emit(result)
		close(emitted)
		return err
	})
	c.maximum = HardMaxFrame
	request := mutationCapacityRequest(t, 1, v1.Operation_OPERATION_SERVICE_CONTROL, 0)
	if err := c.handleRequest(request); err != nil {
		t.Fatal(err)
	}
	await(t, entered)
	c.mu.Lock()
	s := c.streams[1]
	reserved, pending := s.responseReservation, c.pending
	c.mu.Unlock()
	if budget != int(DefaultMaxFrame) || reserved != budget || pending != len(request.payload)+budget {
		t.Fatal("mutation did not own its full negotiated response budget before execution")
	}
	watch := mutationCapacityRequest(t, 3, v1.Operation_WATCH, maxDataPending-int(DefaultMaxFrame)/2)
	if err := c.handleRequest(watch); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	stolen := c.streams[3] != nil
	c.mu.Unlock()
	if stolen {
		t.Fatal("later padded request stole the mutation's response reservation")
	}
	releaseOnce.Do(func() { close(release) })
	await(t, emitted)
	waitState(t, c, func() bool {
		return s.handlerDone && s.outCount == 1 && s.responseReservation == 0 && s.reserved == 0
	})
	c.mu.Lock()
	resultBytes := s.out[s.outHead].charge
	pending, requestPending := c.pending, c.requestPending
	c.mu.Unlock()
	if resultBytes != budget || pending != budget || requestPending != 0 {
		t.Fatalf(
			"reservation did not transfer to exactly one encoded result: result=%d pending=%d",
			resultBytes,
			pending,
		)
	}
	if err := c.handleCancel(s.id); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, func() bool { return c.pending == 0 && s.reserved == 0 })
}

func releaseMutationForCapacityTest(t *testing.T, c *session, s *streamState, path string, finish func()) {
	t.Helper()
	switch path {
	case "finish":
		finish()
		waitState(t, c, func() bool { return s.handlerDone })
	case "abort":
		c.abortServerStream(s, status(v1.Code_INTERNAL, "test abort"))
	case "cancel":
		if err := c.handleCancel(s.id); err != nil {
			t.Fatal(err)
		}
	case "shutdown":
		c.shutdown(ErrClosed)
	case "graceful close":
		c.closeGracefully(ErrClosed)
	}
}

func requireMutationReservationReleased(t *testing.T, c *session, s *streamState) {
	t.Helper()
	c.mu.Lock()
	wantPending := s.requestBytes
	if c.closed {
		wantPending = 0
	}
	correct := s.responseReservation == 0 && s.reserved == 0 && c.pending == wantPending &&
		c.requestPending == wantPending
	c.mu.Unlock()
	if !correct {
		t.Fatal("release lost the active request charge or retained a future response charge")
	}
}

func TestMutationReservationReleasePaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"finish", "abort", "cancel", "shutdown", "graceful close"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
			c := isolatedSession(t, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
				close(entered)
				<-release
				return nil
			})
			request := mutationCapacityRequest(t, 1, v1.Operation_EXECUTE, 0)
			if err := c.handleRequest(request); err != nil {
				t.Fatal(err)
			}
			await(t, entered)
			c.mu.Lock()
			s := c.streams[1]
			reserved := s.responseReservation
			c.mu.Unlock()
			if reserved == 0 {
				t.Fatal("mutation began without its response reservation")
			}
			releaseMutationForCapacityTest(t, c, s, path, func() {
				releaseOnce.Do(func() { close(release) })
			})
			requireMutationReservationReleased(t, c, s)
			releaseOnce.Do(func() { close(release) })
			waitState(t, c, func() bool {
				return (c.closed || s.handlerDone) && c.pending == 0 && c.requestPending == 0 && s.reserved == 0
			})
		})
	}
}

func TestMutationReservationAccountsForConcurrentEncodings(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	c := isolatedSession(t, func(ctx context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		close(entered)
		<-release
		budget := extension.ResponseBudget(ctx)
		return emit(&v1.Batch{NextCursor: strings.Repeat("x", budget-
			protowire.SizeTag(3)-protowire.SizeVarint(uint64(budget)))})
	})
	c.maximum = HardMaxFrame
	if err := c.handleRequest(mutationCapacityRequest(t, 1, v1.Operation_EXECUTE, 0)); err != nil {
		t.Fatal(err)
	}
	await(t, entered)
	// Six maximum-window encodings fit alongside the mutation's reserved result.
	// A seventh must wait, rather than consume the mutation's evidence capacity.
	const fittingEncodings = 6
	encodingBytes := int(DefaultMaxFrame)
	encodings := make([]*streamState, 0, fittingEncodings+1)
	for i := range fittingEncodings + 1 {
		c.mu.Lock()
		s := addTestStream(c, uint32(i+1)*2+1)
		c.mu.Unlock()
		encodings = append(encodings, s)
		if i != fittingEncodings {
			if err := c.reserveBatch(s, encodingBytes); err != nil {
				t.Fatal(err)
			}
		}
	}
	c.mu.Lock()
	mutation := c.streams[1]
	correct := c.pending == mutation.requestBytes+mutation.responseReservation+fittingEncodings*encodingBytes &&
		c.pending <= maxDataPending && mutation.responseReservation == encodingBytes
	c.mu.Unlock()
	if !correct {
		t.Fatal("concurrent encodings did not account for the mutation's reserved bytes")
	}
	started, completed := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		completed <- c.reserveBatch(encodings[fittingEncodings], encodingBytes)
	}()
	await(t, started)
	releaseOnce.Do(func() { close(release) })
	waitState(t, c, func() bool {
		return mutation.handlerDone && mutation.outCount == 1 && mutation.responseReservation == 0
	})
	select {
	case err := <-completed:
		t.Fatalf("encoding consumed reserved response capacity before release: %v", err)
	default:
	}
	if err := c.handleCancel(mutation.id); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	case <-testContext(t).Done():
		t.Fatal("discarding the result did not release blocked encoding capacity")
	}
	for _, s := range encodings {
		_ = c.queueBatch(s, nil, encodingBytes, context.Canceled)
	}
	waitState(t, c, func() bool { return c.pending == 0 && c.requestPending == 0 })
}

func TestPartialAndCoalescedAcknowledgmentsRetainFrameSlots(t *testing.T) {
	t.Parallel()
	c := isolatedSession(t, echoHandler)
	c.mu.Lock()
	s := addTestStream(c, 1)
	s.sentCount = maxQueuedFrames
	s.sendCredit -= 4 * maxQueuedFrames
	for index := range s.sent {
		s.sent[index] = 4
	}
	for index := range 3 {
		s.out[index] = outbound{frame: frame{
			stream: s.id, typ: frameData, payload: []byte{0x28, byte(index + 1)},
		}}
	}
	s.outCount = 3
	_, sentWithoutSlot := c.takeDataLocked()
	c.mu.Unlock()
	if sentWithoutSlot {
		t.Fatal("sender exceeded eight outstanding response frames")
	}
	if err := c.handleWindow(frame{stream: s.id, typ: frameWindowUpdate, payload: word(1)}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, sentAfterPartial := c.takeDataLocked()
	slots := s.sentCount
	controlQueued := c.queueControlLocked(frame{typ: framePong, payload: word(7)})
	control, controlProgress := c.takeControlLocked()
	c.mu.Unlock()
	if sentAfterPartial || slots != maxQueuedFrames {
		t.Fatal("partial byte acknowledgment freed an entire frame slot")
	}
	if !controlQueued || !controlProgress || control.frame.typ != framePong {
		t.Fatal("frame admission stall blocked connection controls")
	}
	// Finish the first frame, acknowledge the second, and partly acknowledge the third.
	if err := c.handleWindow(frame{stream: s.id, typ: frameWindowUpdate, payload: word(8)}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	first, firstOK := c.takeDataLocked()
	second, secondOK := c.takeDataLocked()
	_, thirdOK := c.takeDataLocked()
	correct := s.sentCount == maxQueuedFrames && s.sent[s.sentHead] == 3 &&
		s.sendCredit == c.window-27
	c.mu.Unlock()
	if !firstOK || !secondOK || thirdOK || !correct ||
		first.frame.payload[1] != 1 || second.frame.payload[1] != 2 {
		t.Fatal("coalesced byte acknowledgment changed frame admission or FIFO order")
	}
}

func TestReceiveReservationSurvivesCancelUntilTerminal(t *testing.T) {
	t.Parallel()
	peer, client := startRawClient(t, Options{})
	stream, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if err != nil {
		t.Fatal(err)
	}
	if f := readWire(t, peer); f.typ != frameRequest {
		t.Fatal(f.typ)
	}
	if err = writeFrame(peer, frame{stream: 1, typ: frameResponse, payload: []byte{0x28, 1}},
		DefaultMaxFrame); err != nil {
		t.Fatal(err)
	}
	waitState(t, client.session, func() bool { return stream.state.inCount == 1 })
	if err = stream.Close(); err != nil {
		t.Fatal(err)
	}
	if f := readWire(t, peer); f.typ != frameCancel {
		t.Fatalf("cancel did not bypass unread data: %v", f.typ)
	}
	client.session.mu.Lock()
	reserved := stream.state.receiveReservation
	retained := client.session.pending
	client.session.mu.Unlock()
	if reserved != int(DefaultMaxFrame) || retained != reserved {
		t.Fatal("cancel released capacity before in-flight peer data ended")
	}
	// A frame already in flight may arrive after CANCEL and before END.
	if err = writeFrame(peer, frame{stream: 1, typ: frameData, payload: []byte{0x28, 2}},
		DefaultMaxFrame); err != nil {
		t.Fatal(err)
	}
	if err = writeFrame(peer, frame{stream: 1, typ: frameEnd}, DefaultMaxFrame); err != nil {
		t.Fatal(err)
	}
	waitState(t, client.session, func() bool {
		return client.session.pending == 0 && len(client.session.streams) == 0 &&
			stream.state.receiveReservation == 0 && stream.state.inBytes == 0
	})
}

func TestTerminalKeepsReceiveReservationUntilDrain(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{}, Options{}, echoHandler, false)
	stream, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, client.session, func() bool {
		return stream.state.peerEnded && client.session.pending == int(client.session.window)
	})
	client.session.mu.Lock()
	retained := client.session.pending
	client.session.mu.Unlock()
	if retained != int(DefaultMaxFrame) {
		t.Fatalf("unread terminal stream retained %d bytes, want its receive window", retained)
	}
	if batches, recvErr := stream.RecvBatch(testContext(t)); recvErr != nil || len(batches) != 1 {
		t.Fatalf("terminal drain: count=%d error=%v", len(batches), recvErr)
	}
	waitState(t, client.session, func() bool {
		return client.session.pending == 0 && stream.state.receiveReservation == 0
	})
}

func TestFailedRequestEncodingReleasesReceiveReservation(t *testing.T) {
	t.Parallel()
	c := isolatedSession(t, nil)
	request := &v1.Request{Operation: v1.Operation_WATCH}
	n := proto.Size(request)
	s, err := c.reserveRequest(testContext(t), request, n)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.queueRequest(s, nil, n, context.Canceled); err == nil {
		t.Fatal("encoding failure was accepted")
	}
	c.mu.Lock()
	released := c.pending == 0 && len(c.streams) == 0 && s.receiveReservation == 0
	c.mu.Unlock()
	if !released {
		t.Fatal("failed request encoding leaked its future receive capacity")
	}
}

func TestUnknownObservationOperationRejectsBeforeHandler(t *testing.T) {
	t.Parallel()
	admitted := make(chan struct{}, 1)
	peer, server := startRawServer(t, Options{},
		func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			admitted <- struct{}{}
			return echoHandler(ctx, request, emit)
		})
	request := filesystemObservationRequest()
	request.Operation = v1.Operation_OPERATION_PACKAGE_MANAGEMENT + 1
	sendRequest(t, peer, 1, request)
	f := readWire(t, peer)
	if f.typ != frameError || f.stream != 1 {
		t.Fatalf("unknown operation did not fail before handler admission: %#v", f)
	}
	remote, err := decodeStatus(f.payload, false)
	if err != nil {
		t.Fatal(err)
	}
	requireCode(t, remote, v1.Code_INVALID_ARGUMENT)
	select {
	case <-admitted:
		t.Fatal("unknown operation reached handler")
	default:
	}
	sendRequest(t, peer, 3, &v1.Request{Probe: "fixture"})
	if f = readWire(t, peer); f.typ != frameResponse || f.stream != 3 {
		t.Fatalf("unknown operation poisoned unrelated unary: %#v", f)
	}
	if f = readWire(t, peer); f.typ != frameEnd || f.stream != 3 {
		t.Fatalf("unrelated unary terminal: %#v", f)
	}
	waitState(t, server, func() bool {
		return len(server.streams) == 0 && server.pending == 0 && server.requestPending == 0 &&
			server.controlCount == 0 && server.controlBytes == 0
	})
}

func TestFilesystemObservationTransportRetainsUnknownFields(t *testing.T) {
	t.Parallel()
	unknown := protowire.AppendTag(nil, 127, protowire.VarintType)
	unknown = protowire.AppendVarint(unknown, 1)
	request := filesystemObservationRequest()
	request.ProtoReflect().SetUnknown(unknown)
	request.GetFilesystemObserve().GetTarget().ProtoReflect().SetUnknown(unknown)
	batch := filesystemObservationBatch(1)
	batch.ProtoReflect().SetUnknown(unknown)
	batch.GetFilesystemObservation().GetReady().ProtoReflect().SetUnknown(unknown)
	client := testPair(t, Options{}, Options{},
		func(_ context.Context, received *v1.Request, emit func(*v1.Batch) error) error {
			want := proto.CloneOf(request)
			want.TimeoutMs = received.GetTimeoutMs()
			if !proto.Equal(received, want) {
				return extension.Status(v1.Code_INTERNAL, "transport erased unknown required selectors")
			}
			return emit(batch)
		}, false)
	stream, err := client.Watch(testContext(t), request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	received, err := stream.Recv(testContext(t))
	if err != nil || !proto.Equal(received, batch) {
		t.Fatalf("transport erased fields before domain validation: batch=%v error=%v", received, err)
	}
}

func TestFilesystemObservationLossBypassesSaturatedUnsentQueue(t *testing.T) {
	t.Parallel()
	hooks := make(chan func(error) bool, 1)
	emissionStopped := make(chan error, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	ready := filesystemObservationBatch(1)
	peer, server := startRawServer(t, Options{
		MaxStreams: 2, MaxFrame: 512, InitialWindow: uint64(proto.Size(ready)),
	}, saturatedFilesystemObservationHandler(ready, hooks, emissionStopped, release))
	request := filesystemObservationRequest()
	sendRequest(t, peer, 1, request)
	first := readWire(t, peer)
	if first.typ != frameResponse || first.stream != 1 {
		t.Fatalf("observation omitted its delivered Ready: %#v", first)
	}
	var delivered v1.Batch
	if err := proto.Unmarshal(first.payload, &delivered); err != nil || !proto.Equal(&delivered, ready) {
		t.Fatalf("Ready changed before loss: %v %v", &delivered, err)
	}
	waitState(t, server, func() bool {
		s := server.streams[1]
		return s != nil && s.sendCredit == 0 && s.outCount == maxQueuedFrames && !s.handlerDone
	})
	var abort func(error) bool
	select {
	case abort = <-hooks:
	case <-testContext(t).Done():
		t.Fatal("observation handler did not expose abort hook")
	}
	if !abort(extension.Status(v1.Code_RESYNC_REQUIRED, "%s", strings.Repeat("attachment lost ", 128))) {
		t.Fatal("handler context omitted terminal loss hook")
	}
	if !abort(extension.Status(v1.Code_INTERNAL, "later error must not replace native loss")) {
		t.Fatal("owned hook disappeared before native teardown")
	}
	requireObservationEmissionStopped(t, emissionStopped)
	terminal := readWire(t, peer)
	if terminal.typ != frameError || terminal.stream != 1 || len(terminal.payload) > 512-int(frameHeader) {
		t.Fatalf("loss did not replace unsent success with bounded terminal ERROR: %#v", terminal)
	}
	remote, err := decodeStatus(terminal.payload, false)
	if err != nil {
		t.Fatal(err)
	}
	requireCode(t, remote, v1.Code_RESYNC_REQUIRED)
	waitState(t, server, func() bool {
		s := server.streams[1]
		return s != nil && s.wireEnded && !s.handlerDone && s.outCount == 0 && s.reserved == 0
	})
	requireObservationAbortReservations(t, server, request)
	sendRequest(t, peer, 3, &v1.Request{Probe: "fixture"})
	if f := readWire(t, peer); f.typ != frameResponse || f.stream != 3 {
		t.Fatalf("native loss stalled unrelated unary: %#v", f)
	}
	if f := readWire(t, peer); f.typ != frameEnd || f.stream != 3 {
		t.Fatalf("native loss damaged unrelated unary terminal: %#v", f)
	}
	releaseOnce.Do(func() { close(release) })
	waitState(t, server, func() bool {
		return len(server.streams) == 0 && server.pending == 0 && server.requestPending == 0 &&
			server.controlCount == 0 && server.controlBytes == 0
	})
}

func requireObservationAbortReservations(t *testing.T, server *session, request *v1.Request) {
	t.Helper()
	server.mu.Lock()
	retained := server.pending == proto.Size(request) && server.requestPending == proto.Size(request) &&
		server.controlCount == 0 && server.controlBytes == 0
	server.mu.Unlock()
	if !retained {
		t.Fatal("abort leaked output charges or released a still-running handler reservation")
	}
}

func saturatedFilesystemObservationHandler(
	ready *v1.Batch, hooks chan<- func(error) bool, stopped chan<- error, release <-chan struct{},
) Handler {
	return func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetOperation() != v1.Operation_OPERATION_FILESYSTEM_OBSERVE {
			return echoHandler(ctx, request, emit)
		}
		hooks <- func(err error) bool { return extension.AbortResponse(ctx, err) }
		err := emit(ready)
		for sequence := uint64(2); err == nil && sequence <= maxQueuedFrames+2; sequence++ {
			err = emit(filesystemObservationBatch(sequence))
		}
		stopped <- err
		<-release
		return err
	}
}

func requireObservationEmissionStopped(t *testing.T, stopped <-chan error) {
	t.Helper()
	select {
	case err := <-stopped:
		if err == nil {
			t.Fatal("abort did not cancel blocked emission")
		}
	case <-testContext(t).Done():
		t.Fatal("abort left emission blocked behind unsent output")
	}
}

func TestOpaqueRequestFieldsCannotShadowKnownFields(t *testing.T) {
	t.Parallel()
	fields := (&v1.Request{}).ProtoReflect().Descriptor().Fields()
	operation := protowire.AppendTag(nil, fields.ByName("operation").Number(), protowire.VarintType)
	operation = protowire.AppendVarint(operation, uint64(v1.Operation_OPERATION_FILESYSTEM_OBSERVE))
	observePayload, err := proto.Marshal(&v1.FilesystemObserveRequest{ContractVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	observe := protowire.AppendTag(nil, fields.ByName("filesystem_observe").Number(), protowire.BytesType)
	observe = protowire.AppendBytes(observe, observePayload)
	probe := protowire.AppendTag(nil, fields.ByName("probe").Number(), protowire.BytesType)
	probe = protowire.AppendString(probe, "filesystem.observe")
	cases := map[string][]byte{
		"operation override":   operation,
		"observation selector": observe,
		"probe override":       probe,
		"malformed field":      {0x80},
	}
	for name, raw := range cases {
		for _, streaming := range []bool{false, true} {
			mode := "Call"
			if streaming {
				mode = "Watch"
			}
			t.Run(name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				c := isolatedSession(t, nil)
				client := &Client{session: c}
				request := &v1.Request{Probe: "fixture", Operation: v1.Operation_LIST}
				request.ProtoReflect().SetUnknown(raw)
				var operationErr error
				if streaming {
					request.Operation = v1.Operation_WATCH
					_, operationErr = client.Watch(testContext(t), request)
				} else {
					_, operationErr = client.Call(testContext(t), request)
				}
				requireCode(t, operationErr, v1.Code_INVALID_ARGUMENT)
				c.mu.Lock()
				retained := c.pending != 0 || len(c.streams) != 0 || c.nextID != 1
				c.mu.Unlock()
				if retained {
					t.Fatal("opaque known-field shadow reserved a request or receive window")
				}
			})
		}
	}
}

func TestPackageManagementAdmissionReservesBoundedReceipt(t *testing.T) {
	t.Parallel()
	entered := make(chan int, 1)
	c := isolatedSession(t, func(ctx context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
		entered <- extension.ResponseBudget(ctx)
		<-ctx.Done()
		return ctx.Err()
	})
	raw := managementMarshal(t, packageManagementRequest())
	if err := c.handleRequest(frame{stream: 1, typ: frameRequest, payload: raw}); err != nil {
		t.Fatal(err)
	}
	budget := <-entered
	c.mu.Lock()
	stream := c.streams[1]
	reserved, pending := stream.responseReservation, c.pending
	c.mu.Unlock()
	if budget != managementMaxResponseBytes || reserved != budget || pending != len(raw)+budget {
		t.Fatal("management handler did not reserve its bounded receipt capacity before admission")
	}
	if err := c.handleCancel(1); err != nil {
		t.Fatal(err)
	}
	waitState(t, c, func() bool {
		return stream.handlerDone && stream.responseReservation == 0 && c.pending == 0
	})
}

func TestPackageManagementRejectsAdmissionWithoutReceiptCapacity(t *testing.T) {
	t.Parallel()
	mutated := make(chan struct{}, 1)
	c := isolatedSession(t, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
		mutated <- struct{}{}
		return nil
	})
	c.pending, c.requestPending = maxDataPending, maxDataPending
	raw := managementMarshal(t, packageManagementRequest())
	if err := c.handleRequest(frame{stream: 1, typ: frameRequest, payload: raw}); err != nil {
		t.Fatal(err)
	}
	requireMutationCapacityRejection(t, c, 1, maxDataPending, mutated)
}
