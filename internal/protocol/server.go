package protocol

import (
	"context"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Batch.sequence is protobuf field 5 with the varint wire type.
const batchSequenceFieldTag byte = 5 << 3

func (c *session) rejectRequestLocked(id uint32, err error) error {
	if !c.queueControlLocked(frame{stream: id, typ: frameError, payload: c.statusPayload(err)}) {
		return invalid("cannot queue request rejection")
	}
	return nil
}

func (c *session) handleRequest(f frame) error {
	var request v1.Request
	decodeErr := proto.Unmarshal(f.payload, &request)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.closing {
		return nil
	}
	if f.stream <= c.lastRequest {
		return invalid("reused or unordered request stream identifier")
	}
	c.lastRequest = f.stream
	if decodeErr != nil {
		return c.rejectRequestLocked(f.stream, status(v1.Code_INVALID_ARGUMENT, "malformed request protobuf"))
	}
	if err := validateRequestDomain(&request, len(f.payload)); err != nil {
		return c.rejectRequestLocked(f.stream, err)
	}
	if err := strictRequestWire(&request, f.payload); err != nil {
		return c.rejectRequestLocked(f.stream, err)
	}
	budget, err := c.requestBudget(&request, len(f.payload))
	if err != nil {
		return c.rejectRequestLocked(f.stream, err)
	}
	reservation := 0
	if request.GetOperation() == v1.Operation_EXECUTE ||
		request.GetOperation() == v1.Operation_OPERATION_SERVICE_CONTROL ||
		request.GetOperation() == v1.Operation_OPERATION_PACKAGE_MANAGEMENT {
		if budget <= 0 {
			return c.rejectRequestLocked(
				f.stream,
				status(v1.Code_RESOURCE_EXHAUSTED, "no capacity for mutation response"),
			)
		}
		reservation = budget
	}
	if len(c.streams) >= c.options.MaxStreams || c.pending+len(f.payload)+reservation > maxDataPending {
		return c.rejectRequestLocked(
			f.stream,
			status(v1.Code_RESOURCE_EXHAUSTED, "server stream or pending-byte limit reached"),
		)
	}
	var streamCtx context.Context
	var cancel context.CancelFunc
	if timeout := requestTimeout(&request); timeout != 0 {
		streamCtx, cancel = context.WithTimeout(c.ctx, timeout)
	} else {
		streamCtx, cancel = context.WithCancel(c.ctx)
	}
	s := c.newStreamLocked(
		streamCtx,
		f.stream,
		cancel,
		streamingRequest(&request),
	)
	s.domain = responseDomainForRequest(&request)
	s.requestBytes = len(f.payload)
	s.responseReservation = reservation
	if reservation != 0 {
		s.reserved = 1
	}
	c.pending += s.requestBytes + reservation
	c.requestPending += s.requestBytes
	c.cond.Broadcast()
	s.stopContext = context.AfterFunc(streamCtx, func() { c.abortServerStream(s, streamCtx.Err()) })
	go c.runHandler(s, &request, budget)
	return nil
}

// strictRequestWire rejects duplicate or mixed wire fields in domain requests.
func strictRequestWire(request *v1.Request, payload []byte) error {
	if request.GetPackageManagement() != nil &&
		!strictDomainWire(payload, request.ProtoReflect().Descriptor()) {
		return status(v1.Code_INVALID_ARGUMENT, "package management contains duplicate or mixed wire fields")
	}
	if request.GetProcessIcons() != nil && !strictDomainWire(payload, request.ProtoReflect().Descriptor()) {
		return status(v1.Code_INVALID_ARGUMENT, "process icon request contains duplicate wire fields")
	}
	if request.GetServiceProcesses() != nil && !strictDomainWire(payload, request.ProtoReflect().Descriptor()) {
		return status(v1.Code_INVALID_ARGUMENT, "service process request contains duplicate wire fields")
	}
	if request.GetLogs() != nil && !strictDomainWire(payload, request.ProtoReflect().Descriptor()) {
		return status(v1.Code_INVALID_ARGUMENT, "native log request contains duplicate or mixed wire fields")
	}
	return nil
}

// requestBudget returns the response bytes the stream may use, capped per domain.
func (c *session) requestBudget(request *v1.Request, requestBytes int) (int, error) {
	budget := c.responseBudget(requestBytes)
	if request.GetLogs() != nil && budget < nativelog.MinResponseBytes {
		return 0, status(v1.Code_RESOURCE_EXHAUSTED, "connection response budget is too small for native logs")
	}
	if request.GetOperation() == v1.Operation_OPERATION_PACKAGE_MANAGEMENT {
		budget = min(budget, managementMaxResponseBytes)
	}
	if request.GetProcessInventory() != nil {
		budget = min(budget, processinventory.MaxResponseBytes)
		if budget <= 0 {
			return 0, status(v1.Code_RESOURCE_EXHAUSTED, "no capacity for process inventory response")
		}
	}
	if request.GetProcessIcons() != nil {
		budget = min(budget, processicon.MaxResponseBytes)
		if budget <= 0 {
			return 0, status(v1.Code_RESOURCE_EXHAUSTED, "no capacity for process icons response")
		}
	}
	if request.GetServiceProcesses() != nil {
		budget = min(budget, serviceprocesses.MaxResponseBytes)
		if budget <= 0 {
			return 0, status(v1.Code_RESOURCE_EXHAUSTED, "no capacity for service process response")
		}
	}
	return budget, nil
}

// requestTimeout is the request deadline, shortened to the log subscription lease.
func requestTimeout(request *v1.Request) time.Duration {
	timeout := time.Duration(request.GetTimeoutMs()) * time.Millisecond
	if subscribe := request.GetLogs().GetSubscribe(); subscribe != nil {
		if lease := nativelog.Lease(subscribe); timeout == 0 || lease < timeout {
			timeout = lease
		}
	}
	return timeout
}

func (c *session) responseBudget(requestBytes int) int {
	budget := min(maxDataPending-requestBytes, int(c.maximum)-int(frameHeader))
	if c.window < uint64(maxDataPending) {
		budget = min(budget, int(c.window))
	}
	return budget
}

func (c *session) runHandler(s *streamState, request *v1.Request, budget int) {
	var err error
	defer func() {
		if recover() != nil {
			err = status(v1.Code_INTERNAL, "handler panicked")
		}
		c.finishHandler(s, err)
	}()
	if err = s.ctx.Err(); err != nil {
		return
	}
	ctx := extension.WithResponseBudget(s.ctx, budget)
	ctx = extension.WithResponseAbort(ctx, func(err error) { c.abortServerStream(s, err) })
	err = c.handler(ctx, request, func(batch *v1.Batch) error { return c.emit(s, batch) })
}

func (c *session) finishHandler(s *streamState, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	contextErr := s.ctx.Err()
	s.handlerDone = true
	c.releaseResponseReservationLocked(s)
	if c.closed {
		return
	}
	c.pending -= s.requestBytes
	c.requestPending -= s.requestBytes
	s.requestBytes = 0
	if !s.stopped && !s.wireEnded {
		if contextErr != nil {
			c.discardOutboundLocked(s)
			s.stopped, err = true, contextErr
		}
		if err != nil {
			s.terminal = &frame{stream: s.id, typ: frameError, payload: c.statusPayload(err)}
		} else {
			s.terminal = &frame{stream: s.id, typ: frameEnd}
		}
	}
	if s.wireEnded {
		c.removeLocked(s)
	}
	c.cond.Broadcast()
}

func (c *session) abortServerStream(s *streamState, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.streams[s.id] != s || s.stopped || s.wireEnded {
		return
	}
	s.stopped = true
	s.err = err
	c.discardOutboundLocked(s)
	s.terminal = &frame{stream: s.id, typ: frameError, payload: c.statusPayload(err)}
	s.cancel()
	c.cond.Broadcast()
}

func (c *session) emit(s *streamState, batch *v1.Batch) error {
	select {
	case s.sendGate <- struct{}{}:
		defer func() { <-s.sendGate }()
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
	if batch == nil {
		err := status(v1.Code_INTERNAL, "handler emitted a nil batch")
		c.abortServerStream(s, err)
		return err
	}
	n := proto.Size(batch)
	if err := validateResponseDomain(s.domain, batch, n); err != nil {
		err = status(v1.Code_INTERNAL, "handler emitted an invalid domain response")
		c.abortServerStream(s, err)
		return err
	}
	empty := n == 0
	if empty {
		// An explicit default for Batch.sequence preserves the typed value while
		// making even an empty batch acknowledgeable by byte-based flow control.
		n = 2
	}
	if !c.batchFits(n) {
		err := status(
			v1.Code_RESOURCE_EXHAUSTED,
			"batch exceeds negotiated frame, window, or pending-byte limit; use bounded pagination",
		)
		c.abortServerStream(s, err)
		return err
	}
	if err := c.reserveBatch(s, n); err != nil {
		if !errors.Is(err, ErrClosed) && s.ctx.Err() == nil {
			c.abortServerStream(s, err)
		}
		return err
	}
	p, err := (proto.MarshalOptions{}).MarshalAppend(make([]byte, 0, n), batch)
	if err == nil && empty {
		p = append(p, batchSequenceFieldTag, 0)
	}
	return c.queueBatch(s, p, n, err)
}

func (c *session) batchFits(n int) bool {
	if n < 0 || n > maxDataPending || n > int(c.maximum)-int(frameHeader) {
		return false
	}
	return uint64(n) <= c.window
}

func (c *session) batchStateErrorLocked(s *streamState) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if c.closed || c.closing || s.stopped || s.handlerDone {
		return ErrClosed
	}
	return nil
}

func (c *session) reserveBatch(s *streamState, n int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if err := c.batchStateErrorLocked(s); err != nil {
			return err
		}
		if !s.streaming && s.responseQueued {
			return status(v1.Code_INTERNAL, "handler emitted multiple unary batches")
		}
		if s.responseReservation != 0 {
			if n > s.responseReservation {
				return status(v1.Code_RESOURCE_EXHAUSTED, "batch exceeds reserved mutation response capacity")
			}
			// The pre-admitted slot now belongs to this encoding. Keep its
			// actual byte charge until queueing fails or the writer releases it.
			c.pending -= s.responseReservation - n
			s.responseReservation = 0
			return nil
		}
		if n > maxDataPending-c.requestPending {
			return status(v1.Code_RESOURCE_EXHAUSTED, "active requests leave insufficient response capacity")
		}
		if s.outCount+s.reserved < maxQueuedFrames && c.pending+n <= maxDataPending {
			break
		}
		c.cond.Wait()
	}
	s.reserved++
	c.pending += n
	return nil
}

func (c *session) releaseResponseReservationLocked(s *streamState) {
	if s.responseReservation == 0 {
		return
	}
	if !c.closed {
		c.pending -= s.responseReservation
	}
	s.responseReservation = 0
	s.reserved--
}

func (c *session) queueBatch(s *streamState, p []byte, n int, err error) error {
	c.mu.Lock()
	s.reserved--
	if err == nil {
		err = c.batchStateErrorLocked(s)
	}
	if err == nil && len(p) != n {
		err = status(v1.Code_INTERNAL, "batch changed during encoding")
	}
	if err != nil {
		if !c.closed {
			c.pending -= n
		}
		c.cond.Broadcast()
		c.mu.Unlock()
		if !errors.Is(err, ErrClosed) && s.ctx.Err() == nil {
			c.abortServerStream(s, status(v1.Code_INTERNAL, "batch protobuf encoding failed"))
		}
		return err
	}
	typ := frameData
	if !s.responseQueued {
		typ, s.responseQueued = frameResponse, true
	}
	i := (s.outHead + s.outCount) % maxQueuedFrames
	s.out[i] = outbound{frame: frame{stream: s.id, typ: typ, payload: p}, charge: n}
	s.outCount++
	c.cond.Broadcast()
	c.mu.Unlock()
	return nil
}
