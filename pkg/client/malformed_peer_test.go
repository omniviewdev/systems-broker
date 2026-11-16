package client_test

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// malformedPeerClient deliberately does not use protocol.Serve: that server must
// reject invalid handler responses before they reach the SDK. This independent
// framed peer can transmit malformed protobuf/domain payloads to test the client
// boundary instead of accidentally testing the server's INTERNAL rejection.
func malformedPeerClient(t *testing.T, handler protocol.Handler) (*client.Client, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	local, remote := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveMalformedPeer(ctx, remote, handler) }()
	sdk, err := client.Dial(ctx, local, client.Options{})
	if err != nil {
		cancel()
		_ = local.Close()
		_ = remote.Close()
		t.Fatalf("dial malformed framed peer: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = sdk.Close()
		_ = local.Close()
		_ = remote.Close()
		select {
		case peerFailure := <-done:
			if peerFailure != nil &&
				!errors.Is(peerFailure, io.EOF) && !errors.Is(peerFailure, io.ErrUnexpectedEOF) &&
				!errors.Is(peerFailure, io.ErrClosedPipe) && !errors.Is(peerFailure, net.ErrClosed) {
				t.Errorf("malformed framed peer: %v", peerFailure)
			}
		case <-time.After(2 * time.Second):
			t.Error("malformed framed peer did not stop after transport close")
		}
	})
	return sdk, ctx
}

const (
	peerFrameHello        byte = 1
	peerFrameWelcome      byte = 2
	peerFrameRequest      byte = 3
	peerFrameResponse     byte = 4
	peerFrameData         byte = 5
	peerFrameEnd          byte = 6
	peerFrameCancel       byte = 7
	peerFrameWindowUpdate byte = 8
	peerFramePing         byte = 9
	peerFramePong         byte = 10
	peerFrameGoAway       byte = 12
)

type malformedPeerFrame struct {
	stream  uint32
	kind    byte
	payload []byte
}

type malformedPeer struct {
	connection net.Conn
	writeMu    sync.Mutex
	handlers   sync.WaitGroup
}

func serveMalformedPeer(ctx context.Context, connection net.Conn, handler protocol.Handler) error {
	peer := &malformedPeer{connection: connection}
	defer peer.handlers.Wait()
	defer connection.Close()
	frame, err := readMalformedPeerFrame(connection)
	if err != nil {
		return err
	}
	if frame.kind != peerFrameHello || frame.stream != 0 {
		return errors.New("expected client HELLO")
	}
	var hello v1.Hello
	if err = proto.Unmarshal(frame.payload, &hello); err != nil {
		return err
	}
	welcome, err := proto.Marshal(&v1.Welcome{
		Version: 1, MaxFrame: min(hello.GetMaxFrame(), protocol.DefaultMaxFrame),
		InitialWindow: hello.GetInitialWindow(), InstanceId: testInstance,
	})
	if err != nil {
		return err
	}
	if err = peer.write(0, peerFrameWelcome, welcome); err != nil {
		return err
	}
	requests := 0
	for {
		frame, err = readMalformedPeerFrame(connection)
		if err != nil {
			return err
		}
		switch frame.kind {
		case peerFrameRequest:
			requests++
			if requests > 32 {
				return errors.New("malformed-peer fixture request bound exceeded")
			}
			request := new(v1.Request)
			if err = proto.Unmarshal(frame.payload, request); err != nil {
				return err
			}
			peer.handlers.Add(1)
			go peer.respond(ctx, frame.stream, request, handler)
		case peerFramePing:
			if err = peer.write(0, peerFramePong, frame.payload); err != nil {
				return err
			}
		case peerFrameGoAway:
			return nil
		case peerFrameCancel, peerFrameWindowUpdate:
			// A malformed response may end the client stream or connection. The
			// reader stays live while a handler writes, so credit cannot deadlock it.
		default:
			return fmt.Errorf("unexpected client frame kind %d", frame.kind)
		}
	}
}

func (peer *malformedPeer) respond(ctx context.Context, stream uint32, request *v1.Request, handler protocol.Handler) {
	defer peer.handlers.Done()
	first := true
	err := handler(ctx, request, func(batch *v1.Batch) error {
		payload, err := proto.Marshal(batch)
		if err != nil {
			return err
		}
		kind := peerFrameData
		if first {
			kind, first = peerFrameResponse, false
		}
		return peer.write(stream, kind, payload)
	})
	var terminal []byte
	if err != nil {
		status := &v1.Error{Code: v1.Code_INTERNAL, Message: "malformed-peer handler failed"}
		if structured, ok := errors.AsType[*protocol.Error](err); ok {
			status.Code, status.Message = structured.Code, structured.Message
		}
		terminal, _ = proto.Marshal(status)
	}
	_ = peer.write(stream, peerFrameEnd, terminal)
}

func readMalformedPeerFrame(reader io.Reader) (malformedPeerFrame, error) {
	var header [10]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return malformedPeerFrame{}, err
	}
	length := binary.BigEndian.Uint32(header[:4])
	if length < 6 || length > protocol.HardMaxFrame || header[9] != 0 {
		return malformedPeerFrame{}, errors.New("invalid client frame header")
	}
	frame := malformedPeerFrame{stream: binary.BigEndian.Uint32(header[4:8]), kind: header[8]}
	frame.payload = make([]byte, int(length)-6)
	_, err := io.ReadFull(reader, frame.payload)
	return frame, err
}

func (peer *malformedPeer) write(stream uint32, kind byte, payload []byte) error {
	if len(payload) > int(protocol.HardMaxFrame)-6 {
		return errors.New("malformed-peer fixture payload bound exceeded")
	}
	var header [10]byte
	binary.BigEndian.PutUint32(header[:4], uint32(len(payload))+6)
	binary.BigEndian.PutUint32(header[4:8], stream)
	header[8] = kind
	peer.writeMu.Lock()
	defer peer.writeMu.Unlock()
	if err := writeMalformedPeerBytes(peer.connection, header[:]); err != nil {
		return err
	}
	return writeMalformedPeerBytes(peer.connection, payload)
}

func writeMalformedPeerBytes(writer io.Writer, payload []byte) error {
	for len(payload) != 0 {
		written, err := writer.Write(payload)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		payload = payload[written:]
	}
	return nil
}

func TestMalformedResponseClassificationPreservesProtocolCause(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		call func(context.Context, *client.Client) error
	}{
		{"unary", func(ctx context.Context, sdk *client.Client) error {
			_, err := sdk.Processes(ctx)
			return err
		}},
		{"watch receive", func(ctx context.Context, sdk *client.Client) error {
			subscription, err := sdk.Watch(ctx, &v1.Request{Probe: "processes", Operation: v1.Operation_WATCH})
			if err != nil {
				return err
			}
			defer func() { _ = subscription.Close() }()
			_, err = subscription.Recv(ctx)
			return err
		}},
		{"history drain", func(ctx context.Context, sdk *client.Client) error {
			subscription, err := sdk.Watch(ctx, &v1.Request{Probe: "processes", Operation: v1.Operation_HISTORY})
			if err != nil {
				return err
			}
			defer func() { _ = subscription.Close() }()
			_, err = subscription.RecvBatch(ctx)
			return err
		}},
		{"management", func(ctx context.Context, sdk *client.Client) error {
			_, err := sdk.DiscoverPackageManagement(ctx)
			return err
		}},
		{"submit", func(ctx context.Context, sdk *client.Client) error {
			_, err := sdk.SubmitPackageUpgrade(ctx, managementTestSubmit())
			return err
		}},
		{"observation", func(ctx context.Context, sdk *client.Client) error {
			subscription, err := sdk.FilesystemObserve(ctx, filesystemObservationRequest())
			if err != nil {
				return err
			}
			defer func() { _ = subscription.Close() }()
			_, err = subscription.Recv(ctx)
			return err
		}},
		{"reconciliation", func(ctx context.Context, sdk *client.Client) error {
			directory, err := sdk.FilesystemReconcile(ctx, &v1.FilesystemObserveRequest{
				ContractVersion: 2, Target: filesystemTestTarget(),
				Reconciliation: &v1.FilesystemReconciliationOptions{
					Projection: v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES,
					MaxEntries: 2,
				},
			})
			if err != nil {
				return err
			}
			defer func() { _ = directory.Close() }()
			_, err = directory.Recv(ctx)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(
						&v1.Batch{Filesystem: &v1.FilesystemResult{}, PackageManagement: &v1.PackageManagementResult{}},
					)
				},
			)
			err := test.call(ctx, sdk)
			requireMalformedResponseFailure(t, err, test.name == "submit")
		})
	}
}

func requireMalformedResponseFailure(t *testing.T, err error, submit bool) {
	t.Helper()
	requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
	cause, ok := errors.AsType[*protocol.FrameError](err)
	if !ok || cause.Reason == "" || !errors.Is(err, cause) {
		t.Fatalf("typed incompatibility lost original peer validation cause: %v", err)
	}
	if !submit {
		return
	}
	possible, ok := errors.AsType[*client.PackageSubmissionError](err)
	if !ok || !possible.PossibleSubmission ||
		possible.Key.GetAttemptToken() != managementTestSubmit().GetAttemptToken() {
		t.Fatalf("malformed acknowledgement lost submission ambiguity or original key: %v", err)
	}
}

func TestServerStatusesAreNotReclassifiedAsPeerIncompatibility(t *testing.T) {
	t.Parallel()
	for _, code := range []v1.Code{v1.Code_INTERNAL, v1.Code_TRANSPORT} {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
				return &protocol.Error{Code: code, Message: "explicit server operation failure"}
			})
			_, err := sdk.Processes(ctx)
			requireManagementCode(t, err, code)
			if _, malformed := errors.AsType[*protocol.FrameError](err); malformed {
				t.Fatalf("ordinary server failure gained a fabricated protocol violation: %v", err)
			}
		})
	}
}
