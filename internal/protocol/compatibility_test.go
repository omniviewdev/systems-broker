package protocol //nolint:testpackage // Independent fixtures exercise private handshake limits and malformed peer state.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestNegotiatedLimits(t *testing.T) {
	t.Parallel()
	client := testPair(
		t,
		Options{MaxFrame: 512, InitialWindow: 96},
		Options{MaxFrame: 1024, InitialWindow: 128},
		echoHandler,
		false,
	)
	if client.session.maximum != 512 || client.session.window != 96 {
		t.Fatalf("wrong limits: %d %d", client.session.maximum, client.session.window)
	}
	if _, err := client.Call(testContext(t), &v1.Request{}); err != nil {
		t.Fatal(err)
	}
}

func TestMinimumNegotiatedFrame(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{MaxFrame: frameHeader}, Options{MaxFrame: frameHeader}, echoHandler, false)
	if client.session.maximum != frameHeader {
		t.Fatal(client.session.maximum)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
}

func dialWelcomeFixture(t *testing.T, payload []byte, options Options) (*Client, error) {
	t.Helper()
	left, right := net.Pipe()
	_ = right.SetDeadline(time.Now().Add(5 * time.Second))
	fixtureDone := make(chan struct{})
	go func() {
		defer close(fixtureDone)
		defer right.Close()
		hello, readErr := readFrame(right, handshakeMax)
		if readErr != nil || hello.typ != frameHello {
			return
		}
		if writeErr := writeFrame(right, frame{typ: frameWelcome, payload: payload}, handshakeMax); writeErr != nil {
			return
		}
		for {
			f, frameErr := readFrame(right, HardMaxFrame)
			if frameErr != nil || f.typ == frameGoAway {
				return
			}
			if f.typ == framePing {
				_ = writeFrame(right, frame{typ: framePong, payload: f.payload}, HardMaxFrame)
			}
		}
	}()
	client, dialErr := Dial(testContext(t), left, options)
	t.Cleanup(func() {
		if client != nil {
			_ = client.Close()
		}
		_ = left.Close()
		_ = right.Close()
		await(t, fixtureDone)
	})
	if dialErr != nil {
		return nil, fmt.Errorf("dial WELCOME fixture: %w", dialErr)
	}
	return client, nil
}

func TestIndependentWelcomeFixture(t *testing.T) {
	t.Parallel()
	// This fixture is hand-encoded, not produced by the current generated encoder.
	payload, decodeErr := hex.DecodeString("0801108008188020220766697874757265")
	if decodeErr != nil {
		t.Fatal(decodeErr)
	}
	// An independently added field 100 must not change version 1 compatibility.
	payload = append(payload, 0xa0, 0x06, 0x2a)
	client, err := dialWelcomeFixture(t, payload, Options{MaxFrame: 4096, InitialWindow: 8192})
	if err != nil {
		t.Fatal(err)
	}
	if client.InstanceID() != "fixture" || client.session.maximum != 1024 || client.session.window != 4096 {
		t.Fatalf("fixture negotiation: %s %d %d", client.InstanceID(), client.session.maximum, client.session.window)
	}
}

func TestInvalidWelcomeNegotiation(t *testing.T) {
	t.Parallel()
	for _, w := range []*v1.Welcome{
		{Version: 2, MaxFrame: 1024, InitialWindow: 4096, InstanceId: "fixture"},
		{Version: 1, MaxFrame: 4097, InitialWindow: 4096, InstanceId: "fixture"},
		{Version: 1, MaxFrame: 5, InitialWindow: 4096, InstanceId: "fixture"},
		{Version: 1, MaxFrame: 1024, InitialWindow: 8193, InstanceId: "fixture"},
		{Version: 1, MaxFrame: 1024, InstanceId: "fixture"},
		{Version: 1, MaxFrame: 1024, InitialWindow: 4096},
	} {
		p, marshalErr := proto.Marshal(w)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if _, dialErr := dialWelcomeFixture(t, p, Options{MaxFrame: 4096, InitialWindow: 8192}); dialErr == nil {
			t.Fatalf("accepted WELCOME: %v", w)
		}
	}
	if _, err := dialWelcomeFixture(t, []byte{0xff}, Options{}); err == nil {
		t.Fatal("accepted malformed WELCOME")
	}
}

func TestIndependentHelloFixture(t *testing.T) {
	t.Parallel()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	_ = left.SetDeadline(time.Now().Add(5 * time.Second))
	serveDone := make(chan error, 1)
	ctx := testContext(t)
	go func() { serveDone <- Serve(ctx, right, Options{InstanceID: "server-fixture"}, echoHandler) }()
	payload, decodeErr := hex.DecodeString("08011001188008208020")
	if decodeErr != nil {
		t.Fatal(decodeErr)
	}
	payload = append(payload, 0xa0, 0x06, 0x2a)
	if writeErr := writeFrame(left, frame{typ: frameHello, payload: payload}, handshakeMax); writeErr != nil {
		t.Fatal(writeErr)
	}
	f := readWire(t, left)
	if f.typ != frameWelcome {
		t.Fatalf("fixture hello: %#v", f)
	}
	var w v1.Welcome
	if unmarshalErr := proto.Unmarshal(f.payload, &w); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if w.GetVersion() != 1 || w.GetMaxFrame() != 1024 || w.GetInitialWindow() != 4096 ||
		w.GetInstanceId() != "server-fixture" {
		t.Fatal(&w)
	}
	if writeErr := writeFrame(left, frame{typ: frameGoAway}, HardMaxFrame); writeErr != nil {
		t.Fatal(writeErr)
	}
	select {
	case serveErr := <-serveDone:
		if serveErr != nil {
			t.Fatal(serveErr)
		}
	case <-time.After(time.Second):
		t.Fatal("fixture GOAWAY did not stop Serve")
	}
}

func TestIncompatibleHello(t *testing.T) {
	t.Parallel()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	_ = left.SetDeadline(time.Now().Add(5 * time.Second))
	done := make(chan error, 1)
	ctx := testContext(t)
	go func() { done <- Serve(ctx, right, Options{}, echoHandler) }()
	p, _ := proto.Marshal(&v1.Hello{MinVersion: 2, MaxVersion: 7, MaxFrame: DefaultMaxFrame, InitialWindow: 1024})
	if err := writeFrame(left, frame{typ: frameHello, payload: p}, handshakeMax); err != nil {
		t.Fatal(err)
	}
	f := readWire(t, left)
	if f.typ != frameError || f.stream != 0 {
		t.Fatalf("negotiation failure: %#v", f)
	}
	e, decodeErr := decodeStatus(f.payload, false)
	if decodeErr != nil || e.Code != v1.Code_INCOMPATIBLE_VERSION {
		t.Fatalf("wrong version status: %v %v", e, decodeErr)
	}
	select {
	case serveErr := <-done:
		requireCode(t, serveErr, v1.Code_INCOMPATIBLE_VERSION)
	case <-time.After(time.Second):
		t.Fatal("Serve did not reject version")
	}
}

func TestHandshakeDeadlines(t *testing.T) {
	t.Parallel()
	for _, server := range []bool{false, true} {
		t.Run(map[bool]string{false: "Dial", true: "Serve"}[server], func(t *testing.T) {
			t.Parallel()
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			var err error
			if server {
				err = Serve(ctx, left, Options{}, echoHandler)
			} else {
				_, err = Dial(ctx, left, Options{})
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("handshake deadline: %v", err)
			}
		})
	}
}

func TestHeartbeatPongThenTimeout(t *testing.T) {
	t.Parallel()
	peer, server := startRawServer(
		t,
		Options{HeartbeatInterval: 20 * time.Millisecond, HeartbeatTimeout: 600 * time.Millisecond},
		echoHandler,
	)
	ping := readWire(t, peer)
	if ping.typ != framePing {
		t.Fatal(ping.typ)
	}
	if err := writeFrame(peer, frame{typ: framePong, payload: ping.payload}, DefaultMaxFrame); err != nil {
		t.Fatal(err)
	}
	if ping = readWire(t, peer); ping.typ != framePing {
		t.Fatal(ping.typ)
	}
	await(t, server.done)
	server.mu.Lock()
	err := server.err
	server.mu.Unlock()
	requireCode(t, err, v1.Code_DEADLINE_EXCEEDED)
}

func TestTimeoutAndGoAwayInterruptBlockedWrite(t *testing.T) {
	t.Parallel()
	for _, heartbeat := range []bool{false, true} {
		t.Run(map[bool]string{false: "GOAWAY", true: "heartbeat"}[heartbeat], func(t *testing.T) {
			t.Parallel()
			o := Options{}
			if heartbeat {
				o.HeartbeatInterval, o.HeartbeatTimeout = 10*time.Millisecond, 600*time.Millisecond
			}
			peer, server := startRawServer(
				t,
				o,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(&v1.Batch{Sequence: 1})
				},
			)
			sendRequest(t, peer, 1, &v1.Request{})
			waitState(
				t,
				server,
				func() bool {
					s := server.streams[1]
					// The heartbeat ping outranks data, so a blocked ping write
					// stops the response before it spends any credit.
					return s != nil && (heartbeat || s.sendCredit < server.window)
				},
			)
			if !heartbeat {
				server.closeGracefully(ErrClosed)
			}
			await(t, server.done)
		})
	}
}

func startRawClient(t *testing.T, options Options) (net.Conn, *Client) {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() { _ = left.Close(); _ = right.Close() })
	if deadlineErr := right.SetDeadline(time.Now().Add(5 * time.Second)); deadlineErr != nil {
		t.Fatal(deadlineErr)
	}
	o, normalizeErr := normalize(options)
	if normalizeErr != nil {
		t.Fatal(normalizeErr)
	}
	c := newSession(testContext(t), left, o, negotiated{maximum: o.MaxFrame, window: o.InitialWindow}, nil)
	c.start()
	t.Cleanup(func() { c.shutdown(ErrClosed) })
	return right, &Client{session: c}
}

func TestMalformedServerState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		window uint64
		frames []frame
	}{
		{"data-before-response", 64, []frame{{stream: 1, typ: frameData}}},
		{"duplicate-response", 64, []frame{{stream: 1, typ: frameResponse}, {stream: 1, typ: frameResponse}}},
		{"data-after-end", 64, []frame{{stream: 1, typ: frameEnd}, {stream: 1, typ: frameData}}},
		{"overspent-credit", 1, []frame{{stream: 1, typ: frameResponse, payload: []byte{0x30, 0x01}}}},
		{"malformed-batch", 64, []frame{{stream: 1, typ: frameResponse, payload: []byte{0xff}}}},
		{"ok-error", 64, []frame{{stream: 1, typ: frameError}}},
		{"server-credit", 64, []frame{{stream: 1, typ: frameWindowUpdate, payload: word(1)}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			peer, client := startRawClient(t, Options{InitialWindow: tc.window})
			if _, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH}); err != nil {
				t.Fatal(err)
			}
			if f := readWire(t, peer); f.typ != frameRequest {
				t.Fatal(f.typ)
			}
			for _, f := range tc.frames {
				if err := writeFrame(peer, f, DefaultMaxFrame); err != nil {
					t.Fatal(err)
				}
			}
			if f := readWire(t, peer); f.typ != frameGoAway {
				t.Fatalf("malformed peer remained live: %#v", f)
			}
			await(t, client.session.done)
		})
	}
}

func TestUnexpectedTruncatedDisconnect(t *testing.T) {
	t.Parallel()
	peer, server := startRawServer(t, Options{}, echoHandler)
	if _, err := peer.Write([]byte{0, 0, 0, 6, 0}); err != nil {
		t.Fatal(err)
	}
	_ = peer.Close()
	await(t, server.done)
	server.mu.Lock()
	err := server.err
	server.mu.Unlock()
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncation hidden: %v", err)
	}
}

func requireRemoteTermination(t *testing.T, stream *Stream, goAway bool) {
	t.Helper()
	_, recvErr := stream.Recv(testContext(t))
	if recvErr == nil || errors.Is(recvErr, io.EOF) {
		t.Fatalf("session termination became successful stream END: %v", recvErr)
	}
	if goAway && !errors.Is(recvErr, ErrClosed) {
		t.Fatalf("GOAWAY: %v", recvErr)
	}
	if !goAway && !errors.Is(recvErr, io.ErrUnexpectedEOF) {
		t.Fatalf("disconnect: %v", recvErr)
	}
}

func TestRemoteTerminationCannotMasqueradeAsStreamEnd(t *testing.T) {
	t.Parallel()
	for _, goAway := range []bool{false, true} {
		t.Run(map[bool]string{false: "disconnect", true: "GOAWAY"}[goAway], func(t *testing.T) {
			t.Parallel()
			peer, client := startRawClient(t, Options{})
			stream, err := client.Watch(testContext(t), &v1.Request{Operation: v1.Operation_WATCH})
			if err != nil {
				t.Fatal(err)
			}
			if f := readWire(t, peer); f.typ != frameRequest {
				t.Fatal(f.typ)
			}
			if goAway {
				if writeErr := writeFrame(peer, frame{typ: frameGoAway}, DefaultMaxFrame); writeErr != nil {
					t.Fatal(writeErr)
				}
			} else {
				_ = peer.Close()
			}
			requireRemoteTermination(t, stream, goAway)
		})
	}
}
