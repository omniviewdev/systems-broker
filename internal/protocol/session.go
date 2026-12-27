package protocol

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
)

const (
	maxConsecutiveControls = 8
	closeGracePeriod       = 250 * time.Millisecond
)

type outbound struct {
	frame  frame
	charge int
}
type received struct {
	batch  *v1.Batch
	charge int
}

type streamState struct {
	id          uint32
	ctx         context.Context
	cancel      context.CancelFunc
	stopContext func() bool
	streaming   bool
	domain      responseDomain
	sendGate    chan struct{}
	recvGate    chan struct{}

	out          [maxQueuedFrames]outbound
	outHead      int
	outCount     int
	reserved     int
	in           [maxQueuedFrames]received
	inHead       int
	inCount      int
	inBytes      int
	requestBytes int

	// A WINDOW_UPDATE acknowledges payload bytes, including partial frames.
	sent      [maxQueuedFrames]uint64
	sentHead  int
	sentCount int

	// A mutation holds one future output slot and its complete response budget.
	responseReservation int

	// The client reserves the complete receive window before sending its request.
	receiveReservation int

	sendCredit     uint64
	recvCredit     uint64
	pendingWindow  uint64
	responseSeen   bool
	responseQueued bool
	requestSent    bool
	cancelled      bool
	cancelPending  bool
	peerEnded      bool
	stopped        bool
	handlerDone    bool
	wireEnded      bool
	terminal       *frame
	err            error
}

type session struct {
	mu                  sync.Mutex
	cond                *sync.Cond
	rw                  io.ReadWriteCloser
	options             Options
	maximum             uint32
	window              uint64
	instance            string
	handler             Handler
	ctx                 context.Context
	cancel              context.CancelFunc
	stopParent          func() bool
	done                chan struct{}
	closed              bool
	closing             bool
	err                 error
	closeErr            error
	streams             map[uint32]*streamState
	order               []uint32
	nextID              uint32
	lastRequest         uint32
	pending             int
	requestPending      int
	dataCursor          int
	controlCursor       int
	preferStreamControl bool
	controls            [maxControlFrames]frame
	controlHead         int
	controlCount        int
	controlBytes        int
	lastRead            time.Time
	pingOutstanding     bool
	pingStarted         time.Time
	pingToken           uint64
}

func newSession(parent context.Context, rw io.ReadWriteCloser, o Options, n negotiated, h Handler) *session {
	ctx, cancel := context.WithCancel(parent)
	c := &session{rw: rw, options: o, maximum: n.maximum, window: n.window, instance: n.instance,
		handler: h, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		streams: make(map[uint32]*streamState, o.MaxStreams), order: make([]uint32, 0, o.MaxStreams),
		nextID: 1, lastRead: time.Now()}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *session) start() {
	c.mu.Lock()
	c.stopParent = context.AfterFunc(c.ctx, func() { c.closeGracefully(c.ctx.Err()) })
	c.mu.Unlock()
	go c.writeLoop()
	go c.readLoop()
	go c.heartbeatLoop()
}

func (c *session) newStreamLocked(
	ctx context.Context,
	id uint32,
	cancel context.CancelFunc,
	streaming bool,
) *streamState {
	s := &streamState{id: id, ctx: ctx, cancel: cancel, streaming: streaming,
		sendCredit: c.window, recvCredit: c.window}
	if c.handler == nil {
		s.recvGate = make(chan struct{}, 1)
	} else {
		s.sendGate = make(chan struct{}, 1)
	}
	c.streams[id] = s
	c.order = append(c.order, id)
	return s
}

func (c *session) removeLocked(s *streamState) {
	if c.streams[s.id] != s {
		return
	}
	delete(c.streams, s.id)
	if !c.closed {
		c.pending -= s.receiveReservation
	}
	s.receiveReservation = 0
	for i, id := range c.order {
		if id == s.id {
			copy(c.order[i:], c.order[i+1:])
			c.order = c.order[:len(c.order)-1]
			break
		}
	}
	if s.stopContext != nil {
		s.stopContext()
	}
	s.cancel()
	c.cond.Broadcast()
}

func (c *session) discardOutboundLocked(s *streamState) {
	c.releaseResponseReservationLocked(s)
	for s.outCount > 0 {
		o := &s.out[s.outHead]
		if !c.closed {
			c.pending -= o.charge
		}
		*o = outbound{}
		s.outHead = (s.outHead + 1) % maxQueuedFrames
		s.outCount--
	}
}

func (c *session) discardInboundLocked(s *streamState) {
	for s.inCount > 0 {
		r := &s.in[s.inHead]
		*r = received{}
		s.inHead = (s.inHead + 1) % maxQueuedFrames
		s.inCount--
	}
	s.inBytes = 0
	s.pendingWindow = 0
}

func (c *session) shutdown(err error) {
	if err == nil {
		err = ErrClosed
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	if c.closing && c.closeErr != nil {
		err = c.closeErr
	}
	c.closed, c.err = true, err
	close(c.done)
	if c.stopParent != nil {
		c.stopParent()
	}
	c.cancel()
	for _, s := range c.streams {
		c.releaseResponseReservationLocked(s)
		if s.err == nil && !s.peerEnded {
			s.err = err
		}
		s.stopped = true
		s.receiveReservation = 0
		if s.stopContext != nil {
			s.stopContext()
		}
		s.cancel()
		for i := range s.out {
			s.out[i] = outbound{}
		}
		s.outCount, s.pendingWindow = 0, 0
	}
	for i := range c.controls {
		c.controls[i] = frame{}
	}
	c.streams, c.order, c.pending, c.controlCount, c.controlBytes = nil, nil, 0, 0, 0
	c.requestPending = 0
	c.cond.Broadcast()
	c.mu.Unlock()
	_ = c.rw.Close()
}

func (c *session) queueControlLocked(f frame) bool {
	if c.controlCount == maxControlFrames || len(f.payload) > controlReserve-c.controlBytes ||
		len(f.payload) > int(c.maximum)-int(frameHeader) {
		return false
	}
	i := (c.controlHead + c.controlCount) % maxControlFrames
	c.controls[i] = f
	c.controlCount++
	c.controlBytes += len(f.payload)
	c.cond.Broadcast()
	return true
}

// A bounded grace period lets a writable peer observe GOAWAY. Closing the transport
// interrupts a writer even when its current data frame cannot make progress.
func (c *session) closeGracefully(err error) {
	c.mu.Lock()
	if c.closed || c.closing {
		c.mu.Unlock()
		return
	}
	c.closing, c.closeErr = true, err
	for i := range c.controls {
		c.controls[i] = frame{}
	}
	c.controlHead, c.controlCount, c.controlBytes = 0, 0, 0
	for _, s := range c.streams {
		if s.err == nil {
			s.err = err
		}
		s.stopped = true
		s.cancel()
		c.discardOutboundLocked(s)
		c.discardInboundLocked(s)
		s.terminal = nil
		s.cancelPending = false
	}
	var payload []byte
	if !errors.Is(err, ErrClosed) {
		if _, ok := errors.AsType[*FrameError](err); ok {
			payload = c.statusPayload(status(v1.Code_TRANSPORT, "invalid protocol state"))
		} else {
			payload = c.statusPayload(err)
		}
	}
	if len(payload) > int(c.maximum)-int(frameHeader) {
		payload = nil
	}
	c.queueControlLocked(frame{typ: frameGoAway, payload: payload})
	c.cond.Broadcast()
	c.mu.Unlock()
	time.AfterFunc(closeGracePeriod, func() { c.shutdown(err) })
}

type writeWork struct {
	frame    frame
	charge   int
	stream   *streamState
	terminal bool
	close    bool
}

func (c *session) takeControlLocked() (writeWork, bool) {
	// Shutdown is urgent. Other connection controls alternate with stream controls.
	if c.controlCount > 0 && c.controls[c.controlHead].typ == frameGoAway {
		return c.takeConnectionControlLocked()
	}
	if c.preferStreamControl {
		if work, ok := c.takeStreamControlLocked(); ok {
			c.preferStreamControl = false
			return work, true
		}
	}
	if work, ok := c.takeConnectionControlLocked(); ok {
		c.preferStreamControl = true
		return work, true
	}
	return c.takeStreamControlLocked()
}

func (c *session) takeConnectionControlLocked() (writeWork, bool) {
	if c.controlCount > 0 {
		f := c.controls[c.controlHead]
		c.controls[c.controlHead] = frame{}
		c.controlHead = (c.controlHead + 1) % maxControlFrames
		c.controlCount--
		c.controlBytes -= len(f.payload)
		return writeWork{frame: f, close: f.typ == frameGoAway}, true
	}
	return writeWork{}, false
}

func (c *session) takeStreamControlLocked() (writeWork, bool) {
	for range len(c.order) {
		if c.controlCursor >= len(c.order) {
			c.controlCursor = 0
		}
		s := c.streams[c.order[c.controlCursor]]
		c.controlCursor++
		if s.cancelPending {
			s.cancelPending = false
			return writeWork{frame: frame{stream: s.id, typ: frameCancel}, stream: s}, true
		}
		if s.pendingWindow != 0 && !s.cancelled && !s.peerEnded {
			delta := s.pendingWindow
			s.pendingWindow = 0
			s.recvCredit += delta
			var p [controlWordSize]byte
			binary.BigEndian.PutUint64(p[:], delta)
			return writeWork{frame: frame{stream: s.id, typ: frameWindowUpdate, payload: p[:]}, stream: s}, true
		}
		if s.terminal != nil && s.outCount == 0 && s.reserved == 0 {
			f := *s.terminal
			s.terminal, s.wireEnded = nil, true
			return writeWork{frame: f, stream: s, terminal: true}, true
		}
	}
	return writeWork{}, false
}

func (c *session) takeDataLocked() (writeWork, bool) {
	// REQUEST order must follow ID allocation, even when concurrent marshals finish out of order.
	if c.handler == nil {
		for _, id := range c.order {
			s := c.streams[id]
			if s.stopped || s.requestSent {
				continue
			}
			if s.outCount == 0 {
				return writeWork{}, false
			}
			return c.popDataLocked(s), true
		}
		return writeWork{}, false
	}
	for range len(c.order) {
		if c.dataCursor >= len(c.order) {
			c.dataCursor = 0
		}
		s := c.streams[c.order[c.dataCursor]]
		c.dataCursor++
		if s.stopped || s.outCount == 0 {
			continue
		}
		o := s.out[s.outHead]
		if s.sentCount == maxQueuedFrames || uint64(len(o.frame.payload)) > s.sendCredit {
			continue
		}
		return c.popDataLocked(s), true
	}
	return writeWork{}, false
}

func (c *session) popDataLocked(s *streamState) writeWork {
	o := s.out[s.outHead]
	if o.frame.typ == frameRequest {
		s.requestSent = true
	} else {
		s.sendCredit -= uint64(len(o.frame.payload))
		i := (s.sentHead + s.sentCount) % maxQueuedFrames
		s.sent[i] = uint64(len(o.frame.payload))
		s.sentCount++
	}
	s.out[s.outHead] = outbound{}
	s.outHead = (s.outHead + 1) % maxQueuedFrames
	s.outCount--
	return writeWork{frame: o.frame, charge: o.charge, stream: s}
}

func (c *session) writeLoop() {
	burst := 0
	for {
		w, ok := c.nextWrite(&burst)
		if !ok {
			return
		}
		err := writeFrame(c.rw, w.frame, c.maximum)
		c.mu.Lock()
		if !c.closed {
			c.pending -= w.charge
			if w.terminal && w.stream.handlerDone {
				c.removeLocked(w.stream)
			}
			c.cond.Broadcast()
		}
		closeErr := c.closeErr
		c.mu.Unlock()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			c.shutdown(fmt.Errorf("broker transport write: %w", err))
			return
		}
		if w.close {
			c.shutdown(closeErr)
			return
		}
	}
}

func (c *session) nextWrite(burst *int) (writeWork, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for !c.closed {
		if w, ok := c.takeWriteLocked(burst); ok {
			c.cond.Broadcast()
			return w, true
		}
		c.cond.Wait()
	}
	return writeWork{}, false
}

func (c *session) takeWriteLocked(burst *int) (writeWork, bool) {
	if *burst < maxConsecutiveControls {
		if w, ok := c.takeControlLocked(); ok {
			*burst++
			return w, true
		}
	}
	if w, ok := c.takeDataLocked(); ok {
		*burst = 0
		return w, true
	}
	if w, ok := c.takeControlLocked(); ok {
		*burst = 1
		return w, true
	}
	return writeWork{}, false
}

func (c *session) readLoop() {
	for {
		f, err := readFrame(c.rw, c.maximum)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			if _, ok := errors.AsType[*FrameError](err); ok {
				c.closeGracefully(err)
			} else {
				c.shutdown(fmt.Errorf("broker transport read: %w", err))
			}
			return
		}
		c.mu.Lock()
		c.lastRead = time.Now()
		closed := c.closed || c.closing
		c.mu.Unlock()
		if closed {
			return
		}
		if err = c.handleFrame(f); err != nil {
			c.closeGracefully(err)
			return
		}
		select {
		case <-c.done:
			return
		default:
		}
	}
}

func (c *session) heartbeatLoop() {
	ticker := time.NewTicker(c.options.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case now := <-ticker.C:
			c.mu.Lock()
			if c.closed || c.closing {
				c.mu.Unlock()
				continue
			}
			if now.Sub(c.lastRead) >= c.options.HeartbeatTimeout ||
				(c.pingOutstanding && now.Sub(c.pingStarted) >= c.options.HeartbeatTimeout) {
				c.mu.Unlock()
				c.shutdown(status(v1.Code_DEADLINE_EXCEEDED, "peer heartbeat timeout"))
				return
			}
			if !c.pingOutstanding && c.maximum >= frameHeader+controlWordSize {
				c.pingToken++
				var p [controlWordSize]byte
				binary.BigEndian.PutUint64(p[:], c.pingToken)
				c.pingOutstanding = true
				c.pingStarted = now
				if !c.queueControlLocked(frame{typ: framePing, payload: p[:]}) {
					c.mu.Unlock()
					c.closeGracefully(status(v1.Code_RESOURCE_EXHAUSTED, "control queue exhausted"))
					return
				}
			}
			c.mu.Unlock()
		}
	}
}

func (c *session) handleFrame(f frame) error {
	switch f.typ {
	case frameHello, frameWelcome:
		return invalid("handshake frame after negotiation")
	case framePing:
		return c.handlePing(f)
	case framePong:
		return c.handlePong(f)
	case frameGoAway:
		e, err := decodeStatus(f.payload, true)
		if err != nil {
			return err
		}
		if e.Code == v1.Code_OK {
			c.shutdown(ErrClosed)
		} else {
			c.shutdown(e)
		}
		return nil
	case frameError:
		if f.stream == 0 {
			e, err := decodeStatus(f.payload, false)
			if err != nil {
				return err
			}
			c.shutdown(e)
			return nil
		}
	case frameRequest, frameResponse, frameData, frameEnd, frameCancel, frameWindowUpdate:
		// Operation frames are checked against the peer's role below.
	}
	if c.handler != nil {
		switch f.typ {
		case frameRequest:
			return c.handleRequest(f)
		case frameCancel:
			return c.handleCancel(f.stream)
		case frameWindowUpdate:
			return c.handleWindow(f)
		case frameHello, frameWelcome, frameResponse, frameData, frameEnd,
			framePing, framePong, frameError, frameGoAway:
			// Clients cannot send response or connection frames here.
		}
		return invalid("invalid client frame type %d", f.typ)
	}
	switch f.typ {
	case frameResponse, frameData:
		return c.handleBatch(f)
	case frameEnd, frameError:
		return c.handleTerminal(f)
	case frameHello, frameWelcome, frameRequest, frameCancel, frameWindowUpdate,
		framePing, framePong, frameGoAway:
		// Servers cannot send request or connection frames here.
	}
	return invalid("invalid server frame type %d", f.typ)
}

func (c *session) handlePing(f frame) error {
	c.mu.Lock()
	ok := c.queueControlLocked(frame{typ: framePong, payload: f.payload})
	c.mu.Unlock()
	if !ok {
		return invalid("control queue exhausted")
	}
	return nil
}

func (c *session) handlePong(f frame) error {
	c.mu.Lock()
	valid := c.pingOutstanding && binary.BigEndian.Uint64(f.payload) == c.pingToken
	if valid {
		c.pingOutstanding = false
		c.cond.Broadcast()
	}
	c.mu.Unlock()
	if !valid {
		return invalid("unsolicited or mismatched PONG")
	}
	return nil
}

func (c *session) handleWindow(f frame) error {
	delta := binary.BigEndian.Uint64(f.payload)
	if delta == 0 {
		return invalid("zero WINDOW_UPDATE")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.streams[f.stream]
	if s == nil {
		if f.stream <= c.lastRequest {
			return nil
		}
		return invalid("WINDOW_UPDATE for an unopened stream")
	}
	if s.stopped || s.wireEnded {
		return nil
	}
	if delta > c.window-s.sendCredit {
		return invalid("WINDOW_UPDATE exceeds outstanding payload bytes")
	}
	for remaining := delta; remaining > 0; {
		if s.sentCount == 0 {
			return invalid("WINDOW_UPDATE exceeds outstanding response frames")
		}
		charge := &s.sent[s.sentHead]
		consumed := min(remaining, *charge)
		*charge -= consumed
		remaining -= consumed
		if *charge == 0 {
			s.sentHead = (s.sentHead + 1) % maxQueuedFrames
			s.sentCount--
		}
	}
	s.sendCredit += delta
	c.cond.Broadcast()
	return nil
}

func (c *session) handleCancel(id uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.streams[id]
	if s == nil {
		if id <= c.lastRequest {
			return nil
		}
		return invalid("CANCEL for an unopened stream")
	}
	if s.stopped || s.wireEnded {
		return nil
	}
	s.cancelled, s.stopped = true, true
	c.discardOutboundLocked(s)
	s.terminal = &frame{stream: id, typ: frameEnd}
	s.cancel()
	c.cond.Broadcast()
	return nil
}

func (c *session) handleBatch(f frame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.streams[f.stream]
	if s == nil || s.peerEnded || !s.requestSent {
		return invalid("batch for an inactive stream")
	}
	if err := checkBatchEnvelope(s, f.payload); err != nil {
		return err
	}
	var batch v1.Batch
	if err := proto.Unmarshal(f.payload, &batch); err != nil {
		return invalid("malformed batch protobuf")
	}
	if err := chargeBatchFrame(s, f); err != nil {
		return err
	}
	if s.cancelled {
		return nil
	}
	if err := validateResponseDomain(s.domain, &batch, len(f.payload)); err != nil {
		return err
	}
	if err := c.checkBatchDomainWire(s, &batch, f.payload); err != nil {
		return err
	}
	if s.inCount == maxQueuedFrames || len(f.payload) > s.receiveReservation-s.inBytes {
		c.cancelClientLocked(
			s,
			status(
				v1.Code_RESOURCE_EXHAUSTED,
				"receive queue exhausted; stream cancelled without dropping live data silently",
			),
		)
		return nil
	}
	i := (s.inHead + s.inCount) % maxQueuedFrames
	s.in[i] = received{batch: &batch, charge: len(f.payload)}
	s.inCount++
	s.inBytes += len(f.payload)
	c.cond.Broadcast()
	return nil
}

// checkBatchEnvelope applies the per-domain byte limits and the log wire rules
// that must run before the batch is decoded.
func checkBatchEnvelope(s *streamState, payload []byte) error {
	if s.domain.operation == v1.Operation_OPERATION_PACKAGE_MANAGEMENT &&
		len(payload) > managementMaxResponseBytes {
		return invalid("package management response exceeds byte limit")
	}
	if s.domain.operation == v1.Operation_OPERATION_PROCESS_ICONS && len(payload) > processicon.MaxResponseBytes {
		return invalid("process icons response exceeds byte limit")
	}
	if s.domain.operation == v1.Operation_OPERATION_SERVICE_PROCESSES &&
		len(payload) > serviceprocesses.MaxResponseBytes {
		return invalid("service process response exceeds byte limit")
	}
	if s.domain.operation != v1.Operation_OPERATION_LOGS {
		return nil
	}
	maxBytes, field := nativelog.MaxDiscoveryBytes, protowire.Number(nativelog.BatchSourcesField)
	switch {
	case s.domain.logStream != nil:
		maxBytes, field = nativelog.MaxBatchBytes, nativelog.BatchLogField
	case s.domain.logHistory != nil:
		maxBytes, field = nativelog.MaxHistoryBytes, nativelog.BatchHistoryField
	}
	if len(payload) > maxBytes {
		return invalid("native log response exceeds byte limit")
	}
	if !strictEnvelopeWire(payload, new(v1.Batch).ProtoReflect().Descriptor(), field) {
		return invalid("native log response contains duplicate, mixed, or excessive wire fields")
	}
	return nil
}

// chargeBatchFrame orders RESPONSE and DATA frames and spends receive credit.
func chargeBatchFrame(s *streamState, f frame) error {
	if f.typ == frameResponse {
		if s.responseSeen {
			return invalid("duplicate RESPONSE")
		}
		s.responseSeen = true
	} else if !s.responseSeen || !s.streaming {
		return invalid("DATA before RESPONSE or on a unary stream")
	}
	if uint64(len(f.payload)) > s.recvCredit {
		return invalid("peer exceeded stream payload credit")
	}
	s.recvCredit -= uint64(len(f.payload))
	return nil
}

// checkBatchDomainWire rejects duplicate wire fields in domain results and
// native log results from another broker instance.
func (c *session) checkBatchDomainWire(s *streamState, batch *v1.Batch, payload []byte) error {
	if batch.GetPackageManagement() != nil &&
		!strictDomainWire(payload, batch.ProtoReflect().Descriptor()) {
		return invalid("package management response contains duplicate or mixed wire fields")
	}
	if batch.GetProcessIcons() != nil && !strictDomainWire(payload, batch.ProtoReflect().Descriptor()) {
		return invalid("process icon response contains duplicate wire fields")
	}
	if batch.GetServiceProcesses() != nil && !strictDomainWire(payload, batch.ProtoReflect().Descriptor()) {
		return invalid("service process response contains duplicate wire fields")
	}
	if s.domain.operation == v1.Operation_OPERATION_LOGS && batch.GetInstanceId() != c.instance {
		return invalid("native log response came from another broker instance")
	}
	return nil
}

func (c *session) handleTerminal(f frame) error {
	var terminalErr error
	if f.typ == frameError {
		e, err := decodeStatus(f.payload, false)
		if err != nil {
			return err
		}
		terminalErr = e
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.streams[f.stream]
	if s == nil || s.peerEnded || !s.requestSent {
		return invalid("terminal frame for an inactive stream")
	}
	s.peerEnded = true
	s.pendingWindow = 0
	if !s.cancelled {
		s.err = terminalErr
	}
	if s.stopContext != nil {
		s.stopContext()
	}
	if s.cancelled || s.inCount == 0 {
		c.removeLocked(s)
	}
	c.cond.Broadcast()
	return nil
}
