package protocol //nolint:testpackage // These tests exercise raw envelopes and stream credit.

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func logWatchRequest(lease uint32) *v1.Request {
	return &v1.Request{Probe: nativelog.Probe, Operation: v1.Operation_OPERATION_LOGS, Logs: &v1.LogRequest{
		Operation: &v1.LogRequest_Subscribe{Subscribe: &v1.LogSubscribeRequest{LeaseMs: lease}},
	}}
}

func TestNativeLogProtocolRejectsMixedRawOperations(t *testing.T) {
	t.Parallel()
	peer, _ := startRawServer(t, Options{}, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
		return extension.Status(v1.Code_INTERNAL, "mixed log request reached handler")
	})
	request := logWatchRequest(0)
	payload, err := proto.Marshal(request.GetLogs())
	if err != nil {
		t.Fatal(err)
	}
	payload = protowire.AppendBytes(protowire.AppendTag(payload, 1, protowire.BytesType), nil)
	request.Logs = nil
	raw, err := proto.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	field := request.ProtoReflect().Descriptor().Fields().ByName("logs").Number()
	raw = protowire.AppendBytes(protowire.AppendTag(raw, field, protowire.BytesType), payload)
	if writeFrameErr := writeFrame(
		peer,
		frame{stream: 1, typ: frameRequest, payload: raw},
		HardMaxFrame,
	); writeFrameErr != nil {
		t.Fatal(writeFrameErr)
	}
	response := readWire(t, peer)
	if response.typ != frameError || response.stream != 1 {
		t.Fatalf("mixed log request returned %v", response.typ)
	}
	remote, err := decodeStatus(response.payload, false)
	if err != nil {
		t.Fatal(err)
	}
	requireCode(t, remote, v1.Code_INVALID_ARGUMENT)
}

func TestNativeLogProtocolCancellationAtZeroCredit(t *testing.T) {
	t.Parallel()
	const instance, source = "log-test", "unit:example.service"
	const window = 1024
	ready := &v1.Batch{InstanceId: instance, Logs: &v1.LogBatch{SourceId: source, Started: true}}
	entry := &v1.LogEntry{Message: strings.Repeat("x", window)}
	data := &v1.Batch{InstanceId: instance, Logs: &v1.LogBatch{SourceId: source, Entries: []*v1.LogEntry{entry}}}
	for proto.Size(ready)+proto.Size(data) > window {
		entry.Message = entry.GetMessage()[:len(entry.GetMessage())-1]
	}
	if proto.Size(ready)+proto.Size(data) != window {
		t.Fatal("fixture does not fill the receive window")
	}
	blocked, stopped := make(chan struct{}), make(chan struct{})
	client := testPair(t, Options{InitialWindow: window}, Options{InstanceID: instance},
		func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			if request.GetOperation() != v1.Operation_OPERATION_LOGS {
				return echoHandler(ctx, request, emit)
			}
			defer close(stopped)
			if err := emit(ready); err != nil {
				return err
			}
			if err := emit(data); err != nil {
				return err
			}
			close(blocked)
			return emit(data)
		}, false)
	ctx := testContext(t)
	stream, err := client.Watch(ctx, logWatchRequest(0))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	await(t, blocked)
	waitState(t, client.session, func() bool { return stream.state.recvCredit == 0 })

	other, err := client.Call(ctx, &v1.Request{Probe: "fixture", Id: "independent", Operation: v1.Operation_GET})
	if err != nil || len(other.GetRecords()) != 1 || other.GetRecords()[0].GetId() != "independent" {
		t.Fatalf("stalled log stream blocked another operation: %v, %v", other, err)
	}
	if closeErr := stream.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	await(t, stopped)
}

func TestNativeLogProtocolLeaseCancelsReader(t *testing.T) {
	t.Parallel()
	client := testPair(t, Options{}, Options{},
		func(ctx context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
			<-ctx.Done()
			return ctx.Err()
		}, false)
	ctx := testContext(t)
	stream, err := client.Watch(ctx, logWatchRequest(20))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	_, err = stream.Recv(ctx)
	requireCode(t, err, v1.Code_DEADLINE_EXCEEDED)
}

func TestNativeLogProtocolBindsHistoryScopeAndTimeWindow(t *testing.T) {
	t.Parallel()
	const unit = "selected.service"
	query := &v1.LogHistoryRequest{SystemdUnit: unit, StartUnixNano: 10, EndUnixNano: 20, MaxEntries: 1}
	request := &v1.Request{Probe: nativelog.Probe, Operation: v1.Operation_OPERATION_LOGS, Logs: &v1.LogRequest{
		Operation: &v1.LogRequest_History{History: query},
	}}
	client := testPair(t, Options{}, Options{InstanceID: "history-proof"},
		func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
			return emit(&v1.Batch{InstanceId: "history-proof", LogHistory: &v1.LogHistoryResult{
				Source: &v1.LogSource{
					Id: "unit:" + unit, Label: unit, NativeName: unit,
					Kind: v1.LogSourceKind_LOG_SOURCE_KIND_SYSTEMD_UNIT,
				},
				StartUnixNano: 10,
				EndUnixNano:   20,
				Entries: []*v1.LogEntry{
					{TimestampUnixNano: 12, Unit: "different.service", Message: "must not escape its scope"},
				},
			}})
		}, false)
	batch, err := client.Call(testContext(t), request)
	requireCode(t, err, v1.Code_INTERNAL)
	if batch != nil {
		t.Fatalf("invalid history row reached the caller: %v", batch)
	}

	domain := responseDomainForRequest(request)
	response := &v1.Batch{InstanceId: "history-proof", LogHistory: &v1.LogHistoryResult{
		Source: &v1.LogSource{
			Id: "unit:" + unit, Label: unit, NativeName: unit, Kind: v1.LogSourceKind_LOG_SOURCE_KIND_SYSTEMD_UNIT,
		},
		StartUnixNano: 10, EndUnixNano: 20,
		Entries: []*v1.LogEntry{{TimestampUnixNano: 21, Unit: unit}},
	}}
	if validateResponseDomainErr := validateResponseDomain(
		domain,
		response,
		proto.Size(response),
	); validateResponseDomainErr == nil {
		t.Fatal("history accepted a record outside the requested time window")
	}
}
