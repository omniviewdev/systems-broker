package protocol

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	wireVersion              uint32 = 1
	implementation                  = "systems-broker/wire-1"
	defaultHeartbeatInterval        = 15 * time.Second
	heartbeatTimeoutRatio           = 3
	maxInstanceIDBytes              = 256
	maxStatusMessageBytes           = 512
	statusEnvelopeBytes             = 5
	instanceIDEntropyBytes          = 16
)

var ErrClosed = errors.New("broker protocol connection closed")

// Options bounds one connection. Zero values select documented defaults.
// Client operations reserve their complete InitialWindow until terminal delivery and drain.
// The connection byte budget can therefore admit fewer operations than MaxStreams.
type Options struct {
	MaxFrame          uint32
	MaxStreams        int
	InitialWindow     uint64
	HeartbeatInterval time.Duration
	HeartbeatTimeout  time.Duration
	InstanceID        string
}

// Error is a safe, structured remote or local operation status.
type Error struct {
	Code    v1.Code
	Message string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Code.String()
}

func (e *Error) Unwrap() error {
	switch e.Code {
	case v1.Code_CANCELLED:
		return context.Canceled
	case v1.Code_DEADLINE_EXCEEDED:
		return context.DeadlineExceeded
	case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_UNSUPPORTED, v1.Code_PERMISSION_DENIED,
		v1.Code_POLICY_DENIED, v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY,
		v1.Code_RESOURCE_EXHAUSTED, v1.Code_INTERNAL, v1.Code_TRANSPORT, v1.Code_DATA_GAP,
		v1.Code_RESYNC_REQUIRED, v1.Code_INCOMPATIBLE_VERSION:
		return nil
	}
	return nil
}

func status(code v1.Code, message string) error { return &Error{Code: code, Message: message} }

func normalize(o Options) (Options, error) {
	if o.MaxFrame == 0 {
		o.MaxFrame = DefaultMaxFrame
	}
	if o.MaxFrame < frameHeader || o.MaxFrame > HardMaxFrame {
		return o, status(v1.Code_INVALID_ARGUMENT, "MaxFrame must be between 6 and 8388608")
	}
	if o.MaxStreams == 0 {
		o.MaxStreams = maxStreams
	}
	if o.MaxStreams < 1 || o.MaxStreams > maxStreams {
		return o, status(v1.Code_INVALID_ARGUMENT, "MaxStreams must be between 1 and 32")
	}
	if o.InitialWindow == 0 {
		o.InitialWindow = uint64(DefaultMaxFrame)
	}
	if o.InitialWindow > uint64(maxPendingBytes) {
		return o, status(v1.Code_INVALID_ARGUMENT, "InitialWindow exceeds 8388608 payload bytes")
	}
	if o.HeartbeatInterval == 0 {
		o.HeartbeatInterval = defaultHeartbeatInterval
		if o.HeartbeatTimeout > 0 {
			o.HeartbeatInterval = o.HeartbeatTimeout / heartbeatTimeoutRatio
		}
	}
	if o.HeartbeatTimeout == 0 {
		if o.HeartbeatInterval > time.Duration(math.MaxInt64/heartbeatTimeoutRatio) {
			return o, status(v1.Code_INVALID_ARGUMENT, "HeartbeatInterval is too large")
		}
		o.HeartbeatTimeout = heartbeatTimeoutRatio * o.HeartbeatInterval
	}
	if o.HeartbeatInterval <= 0 || o.HeartbeatTimeout <= o.HeartbeatInterval {
		return o, status(v1.Code_INVALID_ARGUMENT, "heartbeat timeout must exceed a positive interval")
	}
	if len(o.InstanceID) > maxInstanceIDBytes || !utf8.ValidString(o.InstanceID) {
		return o, status(v1.Code_INVALID_ARGUMENT, "InstanceID must be valid UTF-8 and at most 256 bytes")
	}
	return o, nil
}

func wireStatus(err error) *v1.Error {
	p := &v1.Error{Code: v1.Code_INTERNAL, Message: "handler failed"}
	var remote *Error
	var ext *extension.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		p.Code, p.Message = v1.Code_DEADLINE_EXCEEDED, "request deadline exceeded"
	case errors.Is(err, context.Canceled):
		p.Code, p.Message = v1.Code_CANCELLED, "request cancelled"
	case errors.As(err, &remote):
		p.Code, p.Message = remote.Code, remote.Message
	case errors.As(err, &ext):
		p.Code, p.Message = ext.Code, ext.Message
	}
	if p.GetCode() <= v1.Code_OK || p.GetCode() > v1.Code_INCOMPATIBLE_VERSION {
		p.Code, p.Message = v1.Code_INTERNAL, "handler returned an invalid status"
	}
	if len(p.GetMessage()) > maxStatusMessageBytes {
		p.Message = p.GetMessage()[:maxStatusMessageBytes]
	}
	p.Message = strings.ToValidUTF8(p.GetMessage(), "")
	return p
}

func statusPayload(err error) []byte {
	return encodeStatus(err, int(handshakeMax-frameHeader))
}

func (c *session) statusPayload(err error) []byte {
	return encodeStatus(err, int(c.maximum-frameHeader))
}

func encodeStatus(err error, maximum int) []byte {
	p := wireStatus(err)
	if proto.Size(p) > maximum {
		// Reserve the code, message tag, and two-byte message length.
		messageLimit := max(0, maximum-statusEnvelopeBytes)
		p.Message = strings.ToValidUTF8(p.GetMessage()[:min(len(p.GetMessage()), messageLimit)], "")
	}
	payload, _ := proto.Marshal(p)
	return payload
}

func decodeStatus(p []byte, allowOK bool) (*Error, error) {
	var e v1.Error
	if err := proto.Unmarshal(p, &e); err != nil {
		return nil, invalid("malformed error status")
	}
	if e.GetCode() < v1.Code_OK || e.GetCode() > v1.Code_INCOMPATIBLE_VERSION ||
		(!allowOK && e.GetCode() == v1.Code_OK) {
		return nil, invalid("invalid error code")
	}
	return &Error{Code: e.GetCode(), Message: e.GetMessage()}, nil
}

type negotiated struct {
	maximum  uint32
	window   uint64
	instance string
}

func handshake(ctx context.Context, rw io.ReadWriteCloser, o Options, server bool) (_ negotiated, err error) {
	hctx, cancel := context.WithTimeout(ctx, o.HeartbeatTimeout)
	stop := context.AfterFunc(hctx, func() { _ = rw.Close() })
	defer func() {
		stop()
		if hctx.Err() != nil {
			err = hctx.Err()
		}
		cancel()
		if err != nil {
			_ = rw.Close()
		}
	}()
	if server {
		return serverHandshake(rw, &o)
	}
	return clientHandshake(rw, &o)
}

func clientHandshake(rw io.ReadWriter, o *Options) (negotiated, error) {
	p, err := proto.Marshal(&v1.Hello{MinVersion: wireVersion, MaxVersion: wireVersion,
		MaxFrame: o.MaxFrame, InitialWindow: o.InitialWindow, Implementation: implementation})
	if err != nil {
		return negotiated{}, err
	}
	if err = writeFrame(rw, frame{typ: frameHello, payload: p}, handshakeMax); err != nil {
		return negotiated{}, err
	}
	f, err := readFrame(rw, handshakeMax)
	if err != nil {
		return negotiated{}, err
	}
	if f.typ == frameError && f.stream == 0 {
		remote, decodeErr := decodeStatus(f.payload, false)
		if decodeErr != nil {
			return negotiated{}, decodeErr
		}
		return negotiated{}, remote
	}
	if f.typ != frameWelcome {
		return negotiated{}, invalid("expected WELCOME")
	}
	var w v1.Welcome
	if err = proto.Unmarshal(f.payload, &w); err != nil {
		return negotiated{}, invalid("malformed WELCOME")
	}
	if w.GetVersion() != wireVersion || w.GetMaxFrame() < frameHeader || w.GetMaxFrame() > o.MaxFrame ||
		w.GetInitialWindow() == 0 || w.GetInitialWindow() > o.InitialWindow ||
		len(w.GetInstanceId()) > maxInstanceIDBytes || w.GetInstanceId() == "" {
		return negotiated{}, invalid("invalid negotiated parameters")
	}
	return negotiated{maximum: w.GetMaxFrame(), window: w.GetInitialWindow(), instance: w.GetInstanceId()}, nil
}
func serverHandshake(rw io.ReadWriter, o *Options) (negotiated, error) {
	var n negotiated
	f, err := readFrame(rw, handshakeMax)
	if err != nil {
		return n, err
	}
	if f.typ != frameHello {
		return n, invalid("expected HELLO")
	}
	var h v1.Hello
	if err = proto.Unmarshal(f.payload, &h); err != nil {
		return n, invalid("malformed HELLO")
	}
	if h.GetMinVersion() == 0 || h.GetMinVersion() > wireVersion ||
		h.GetMaxVersion() < wireVersion || h.GetMinVersion() > h.GetMaxVersion() {
		err = status(v1.Code_INCOMPATIBLE_VERSION, "wire version 1 is required")
		_ = writeFrame(rw, frame{typ: frameError, payload: statusPayload(err)}, handshakeMax)
		return n, err
	}
	if h.GetMaxFrame() < frameHeader || h.GetMaxFrame() > HardMaxFrame || h.GetInitialWindow() == 0 ||
		h.GetInitialWindow() > uint64(maxPendingBytes) {
		err = invalid("invalid HELLO limits")
		_ = writeFrame(
			rw,
			frame{typ: frameError, payload: statusPayload(status(v1.Code_INVALID_ARGUMENT, "invalid HELLO limits"))},
			handshakeMax,
		)
		return n, err
	}
	n.maximum, n.window, n.instance = min(
		o.MaxFrame,
		h.GetMaxFrame(),
	), min(
		o.InitialWindow,
		h.GetInitialWindow(),
	), o.InstanceID
	if n.instance == "" {
		var id [instanceIDEntropyBytes]byte
		if _, err = rand.Read(id[:]); err != nil {
			return n, fmt.Errorf("create broker instance ID: %w", err)
		}
		n.instance = hex.EncodeToString(id[:])
	}
	p, marshalErr := proto.Marshal(&v1.Welcome{Version: wireVersion, MaxFrame: n.maximum,
		InitialWindow: n.window, InstanceId: n.instance, Implementation: implementation})
	if marshalErr != nil {
		return n, marshalErr
	}
	if err = writeFrame(rw, frame{typ: frameWelcome, payload: p}, handshakeMax); err != nil {
		return n, err
	}
	return n, nil
}

// Handler owns request processing. It must honor ctx and treat emitted batches as immutable until emit returns.
// The emit function is safe for concurrent calls and applies bounded backpressure.
type Handler func(context.Context, *v1.Request, func(*v1.Batch) error) error

// Client multiplexes bounded operations over an owned bidirectional transport.
type Client struct{ session *session }

// Dial negotiates version 1. Dial owns rw, including when negotiation fails.
func Dial(ctx context.Context, rw io.ReadWriteCloser, options Options) (*Client, error) {
	o, err := normalize(options)
	if err != nil {
		return nil, err
	}
	if rw == nil {
		return nil, status(v1.Code_INVALID_ARGUMENT, "nil transport")
	}
	n, err := handshake(ctx, rw, o, false)
	if err != nil {
		return nil, err
	}
	c := newSession(ctx, rw, o, n, nil)
	c.start()
	return &Client{session: c}, nil
}

// Serve negotiates version 1 and serves until cancellation, GOAWAY, or transport failure.
// It owns rw. A handler must return promptly after its context is cancelled.
func Serve(ctx context.Context, rw io.ReadWriteCloser, options Options, handler Handler) error {
	o, err := normalize(options)
	if err != nil {
		return err
	}
	if rw == nil || handler == nil {
		return status(v1.Code_INVALID_ARGUMENT, "transport and handler are required")
	}
	n, err := handshake(ctx, rw, o, true)
	if err != nil {
		return err
	}
	c := newSession(ctx, rw, o, n, handler)
	c.start()
	<-c.done
	c.mu.Lock()
	err = c.err
	c.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, ErrClosed) {
		return nil
	}
	return err
}

func (c *Client) InstanceID() string { return c.session.instance }

// Close sends GOAWAY when the transport is writable and always releases the transport promptly.
func (c *Client) Close() error {
	c.session.closeGracefully(ErrClosed)
	<-c.session.done
	return nil
}

func streamingOperation(operation v1.Operation) bool {
	return operation == v1.Operation_WATCH || operation == v1.Operation_HISTORY ||
		operation == v1.Operation_OPERATION_FILESYSTEM_OBSERVE
}

// Call executes one unary operation and waits for its terminal status.
func (c *Client) Call(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	if request == nil || streamingOperation(request.GetOperation()) {
		return nil, status(v1.Code_INVALID_ARGUMENT, "Call requires a unary request")
	}
	s, err := c.session.open(ctx, request)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	batch, err := s.Recv(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, status(v1.Code_INTERNAL, "unary response contained no batch")
		}
		return nil, err
	}
	if _, err = s.Recv(ctx); !errors.Is(err, io.EOF) {
		if err == nil {
			err = invalid("multiple unary responses")
		}
		return nil, err
	}
	return batch, nil
}

// Watch starts WATCH, HISTORY, or FILESYSTEM_OBSERVE. Recv preserves batch order and sequence values.
func (c *Client) Watch(ctx context.Context, request *v1.Request) (*Stream, error) {
	if request == nil || !streamingOperation(request.GetOperation()) {
		return nil, status(v1.Code_INVALID_ARGUMENT, "Watch requires WATCH, HISTORY, or FILESYSTEM_OBSERVE")
	}
	return c.session.open(ctx, request)
}
