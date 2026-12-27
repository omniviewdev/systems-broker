package protocol

import (
	"context"
	"io"
	"math"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Stream is a bounded server-streaming response. Close it when abandoning unread batches.
// Concurrent Recv calls are serialized. Cancelling a Recv context cancels the stream.
type Stream struct {
	session *session
	state   *streamState
}

func (c *session) open(ctx context.Context, request *v1.Request) (*Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateRequestUnknownFields(request); err != nil {
		return nil, err
	}
	request, err := requestWithDeadline(ctx, request)
	if err != nil {
		return nil, err
	}
	n := proto.Size(request)
	if err = validateRequestDomain(request, n); err != nil {
		return nil, err
	}
	if n < 0 || n > int(c.maximum)-int(frameHeader) || n > maxDataPending {
		return nil, status(v1.Code_RESOURCE_EXHAUSTED, "request exceeds connection frame or pending-byte limit")
	}
	s, err := c.reserveRequest(ctx, request, n)
	if err != nil {
		return nil, err
	}
	p, err := (proto.MarshalOptions{}).MarshalAppend(make([]byte, 0, n), request)
	return c.queueRequest(s, p, n, err)
}

func validateRequestUnknownFields(request *v1.Request) error {
	message := request.ProtoReflect()
	raw := message.GetUnknown()
	if len(raw) == 0 {
		return nil
	}
	fields := message.Descriptor().Fields()
	// Genuine unknown fields stay forward-compatible. Known fields hidden in
	// raw unknown bytes would otherwise shadow validated values when encoded.
	for len(raw) != 0 {
		number, _, consumed := protowire.ConsumeField(raw)
		if consumed < 0 {
			return status(v1.Code_INVALID_ARGUMENT, "malformed opaque request fields")
		}
		if fields.ByNumber(number) != nil {
			return status(v1.Code_INVALID_ARGUMENT, "opaque request fields shadow a known field")
		}
		raw = raw[consumed:]
	}
	return nil
}

// MaxRequestTimeoutMs is the longest timeout a request may carry. A caller's
// longer deadline is cut to it: the broker ends the request then.
const MaxRequestTimeoutMs = 300000

func requestWithDeadline(ctx context.Context, request *v1.Request) (*v1.Request, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return request, nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return nil, context.DeadlineExceeded
	}
	milliseconds := uint64(remaining / time.Millisecond)
	if remaining%time.Millisecond != 0 {
		milliseconds++
	}
	milliseconds = min(milliseconds, MaxRequestTimeoutMs)
	if request.GetTimeoutMs() == 0 || milliseconds < uint64(request.GetTimeoutMs()) {
		request = proto.CloneOf(request)
		request.TimeoutMs = uint32(milliseconds)
	}
	return request, nil
}

func (c *session) reserveRequest(ctx context.Context, request *v1.Request, n int) (*streamState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.closing {
		err := c.err
		if err == nil {
			err = ErrClosed
		}
		return nil, err
	}
	window := c.window
	if window > uint64(maxDataPending) {
		return nil, status(v1.Code_RESOURCE_EXHAUSTED, "receive window exceeds connection capacity")
	}
	receiveReservation := int(window)
	if len(c.streams) >= c.options.MaxStreams || n > maxDataPending-c.pending ||
		receiveReservation > maxDataPending-c.pending-n {
		return nil, status(
			v1.Code_RESOURCE_EXHAUSTED,
			"connection stream, request, or receive-window capacity exhausted",
		)
	}
	if c.nextID == 0 {
		return nil, status(v1.Code_RESOURCE_EXHAUSTED, "stream identifiers exhausted; reconnect")
	}
	id := c.nextID
	if id == math.MaxUint32 {
		c.nextID = 0
	} else {
		c.nextID += 2
	}
	streamCtx, cancel := context.WithCancel(c.ctx)
	s := c.newStreamLocked(
		streamCtx,
		id,
		cancel,
		streamingRequest(request),
	)
	s.domain = responseDomainForRequest(request)
	s.reserved = 1
	s.receiveReservation = receiveReservation
	c.pending += n + s.receiveReservation
	s.stopContext = context.AfterFunc(ctx, func() {
		c.mu.Lock()
		c.cancelClientLocked(s, ctx.Err())
		c.mu.Unlock()
	})
	return s, nil
}

func (c *session) queueRequest(s *streamState, p []byte, n int, err error) (*Stream, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s.reserved--
	if err != nil || len(p) != n || c.closed || c.closing || s.cancelled {
		if !c.closed {
			c.pending -= n
		}
		if err == nil {
			switch {
			case s.err != nil:
				err = s.err
			case c.err != nil:
				err = c.err
			case c.closed || c.closing:
				err = ErrClosed
			default:
				err = status(v1.Code_INVALID_ARGUMENT, "request changed during encoding")
			}
		}
		c.removeLocked(s)
		c.cond.Broadcast()
		return nil, err
	}
	s.out[0] = outbound{frame: frame{stream: s.id, typ: frameRequest, payload: p}, charge: n}
	s.outCount = 1
	c.cond.Broadcast()
	return &Stream{session: c, state: s}, nil
}

func (c *session) cancelClientLocked(s *streamState, err error) {
	if s.cancelled {
		return
	}
	if s.peerEnded {
		if s.inCount > 0 {
			c.discardInboundLocked(s)
			s.err, s.cancelled = err, true
		}
		c.removeLocked(s)
		return
	}
	s.cancelled, s.stopped, s.err = true, true, err
	c.discardInboundLocked(s)
	c.discardOutboundLocked(s)
	if s.stopContext != nil {
		s.stopContext()
	}
	s.cancel()
	if !s.requestSent || c.closed {
		c.removeLocked(s)
	} else {
		s.cancelPending = true
	}
	c.cond.Broadcast()
}

// Close cancels this stream without closing other operations. It is idempotent.
func (s *Stream) Close() error {
	s.session.mu.Lock()
	s.session.cancelClientLocked(s.state, context.Canceled)
	s.session.mu.Unlock()
	return nil
}

// Recv returns one immutable typed batch, a terminal remote status, or [io.EOF].
// Successfully received batches precede a later remote error or transport disconnect.
func (s *Stream) Recv(ctx context.Context) (*v1.Batch, error) {
	var slot [1]*v1.Batch
	batches, err := s.recv(ctx, slot[:0], false)
	if err != nil {
		return nil, err
	}
	return batches[0], nil
}

// RecvBatch waits for one batch, then drains at most eight already queued batches.
// It preserves every batch in wire order and never waits to fill the returned slice.
// A later terminal status is returned only after all received batches have been drained.
func (s *Stream) RecvBatch(ctx context.Context) ([]*v1.Batch, error) {
	return s.recv(ctx, nil, true)
}

func (s *Stream) recv(ctx context.Context, batches []*v1.Batch, drain bool) ([]*v1.Batch, error) {
	select {
	case s.state.recvGate <- struct{}{}:
		defer func() { <-s.state.recvGate }()
	case <-ctx.Done():
		s.session.mu.Lock()
		s.session.cancelClientLocked(s.state, ctx.Err())
		s.session.mu.Unlock()
		return nil, ctx.Err()
	}
	c, state := s.session, s.state
	stop := context.AfterFunc(ctx, func() { c.mu.Lock(); c.cond.Broadcast(); c.mu.Unlock() })
	defer stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.recvLocked(ctx, state, batches, drain)
}

func (c *session) recvLocked(
	ctx context.Context,
	state *streamState,
	batches []*v1.Batch,
	drain bool,
) ([]*v1.Batch, error) {
	for {
		if err := ctx.Err(); err != nil {
			c.cancelClientLocked(state, err)
			return nil, err
		}
		if state.inCount > 0 {
			return c.drainReceivedLocked(state, batches, drain)
		}
		if state.err != nil {
			return nil, state.err
		}
		if state.peerEnded {
			return nil, io.EOF
		}
		if c.closed {
			return nil, c.err
		}
		c.cond.Wait()
	}
}

func (c *session) drainReceivedLocked(
	state *streamState,
	batches []*v1.Batch,
	drain bool,
) ([]*v1.Batch, error) {
	count := 1
	if drain {
		count = state.inCount
	}
	if cap(batches) < count {
		batches = make([]*v1.Batch, 0, count)
	}
	for range count {
		batch, err := c.popReceivedLocked(state)
		if err != nil {
			return nil, err
		}
		batches = append(batches, batch)
	}
	return batches, nil
}

func (c *session) popReceivedLocked(state *streamState) (*v1.Batch, error) {
	r := state.in[state.inHead]
	charge := r.charge
	if charge < 0 {
		return nil, invalid("negative received payload charge")
	}
	state.in[state.inHead] = received{}
	state.inHead = (state.inHead + 1) % maxQueuedFrames
	state.inCount--
	state.inBytes -= charge
	if !state.cancelled && !state.peerEnded && !c.closed {
		state.pendingWindow += uint64(charge)
	}
	if state.peerEnded && state.inCount == 0 {
		c.removeLocked(state)
	}
	c.cond.Broadcast()
	return r.batch, nil
}
