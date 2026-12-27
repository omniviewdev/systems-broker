package runtime

import (
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestNativeLogRuntimePolicyAndIsolation(t *testing.T) {
	t.Parallel()
	engine := runtimeTestNew(t, &Options{AllowProcessControl: true})
	request := &v1.Request{Probe: nativelog.Probe, Operation: v1.Operation_OPERATION_LOGS, Logs: &v1.LogRequest{
		Operation: &v1.LogRequest_Sources{Sources: &v1.LogSourcesRequest{}},
	}}
	unexpected := func(*v1.Batch) error { t.Error("disabled or invalid request emitted data"); return nil }
	runtimeTestCode(t, engine.Handle(t.Context(), request, unexpected), v1.Code_POLICY_DENIED)
	request.Logs.Operation = &v1.LogRequest_Subscribe{Subscribe: &v1.LogSubscribeRequest{}}
	runtimeTestCode(t, engine.Handle(t.Context(), request, unexpected), v1.Code_POLICY_DENIED)
	request.Logs.Operation = &v1.LogRequest_History{History: &v1.LogHistoryRequest{
		SystemdUnit: "example.service", StartUnixNano: 1, EndUnixNano: 2,
	}}
	runtimeTestCode(t, engine.Handle(t.Context(), request, unexpected), v1.Code_POLICY_DENIED)
	request.Operation = v1.Operation_HISTORY
	runtimeTestCode(t, engine.Handle(t.Context(), request, unexpected), v1.Code_INVALID_ARGUMENT)
	request.Operation = v1.Operation_OPERATION_LOGS
	request.Filter = &v1.Filter{Pid: 1}
	runtimeTestCode(t, engine.Handle(t.Context(), request, unexpected), v1.Code_INVALID_ARGUMENT)
	request.Filter = nil
	request.GetLogs().GetHistory().EndUnixNano = int64(nativelog.MaxHistoryWindow) + 2
	runtimeTestCode(t, engine.Handle(t.Context(), request, unexpected), v1.Code_INVALID_ARGUMENT)

	probe := &group{request: &v1.Request{Probe: processesProbeID}}
	typed := &v1.Batch{Logs: &v1.LogBatch{SourceId: "private", Entries: []*v1.LogEntry{{Message: "private"}}}}
	data, err := proto.Marshal(typed.GetLogs())
	if err != nil {
		t.Fatal(err)
	}
	opaque := &v1.Batch{}
	raw := protowire.AppendTag(nil, nativelog.BatchLogField, protowire.BytesType)
	opaque.ProtoReflect().SetUnknown(protowire.AppendBytes(raw, data))
	history := &v1.Batch{
		LogHistory: &v1.LogHistoryResult{Entries: []*v1.LogEntry{{Message: "retained native history"}}},
	}
	opaqueHistory := &v1.Batch{}
	opaqueHistory.ProtoReflect().SetUnknown(protowire.AppendBytes(
		protowire.AppendTag(nil, nativelog.BatchHistoryField, protowire.BytesType), nil,
	))
	for _, batch := range []*v1.Batch{typed, opaque, history, opaqueHistory} {
		snapshot := engine.prepareSnapshot(probe, batch, time.Now())
		runtimeTestCode(t, snapshot.err, v1.Code_INTERNAL)
		if snapshot.batch != nil || snapshot.state != nil {
			t.Fatal("native log content entered retained telemetry")
		}
		runtimeTestCode(t, engine.publishEvent(t.Context(), probe, batch), v1.Code_INTERNAL)
	}
}

func TestNativeLogRuntimeCapabilityDoesNotClaimUnobservedVisibility(t *testing.T) {
	t.Parallel()
	for _, allowed := range []bool{false, true} {
		engine := runtimeTestNew(t, &Options{AllowLogs: allowed})
		ctx := extension.WithResponseBudget(t.Context(), nativelog.MinResponseBytes)
		query := &v1.Request{Probe: capabilitiesProbeID, Operation: v1.Operation_GET, Id: nativelog.Probe,
			CapabilityDeclaration: true}
		var declaration *v1.Capability
		err := engine.Handle(ctx, query, func(batch *v1.Batch) error {
			declaration = batch.GetRecords()[0].GetCapability()
			return nil
		})
		want := v1.CapabilityStatus_CAP_POLICY_DENIED
		if allowed {
			want = v1.CapabilityStatus_UNSUPPORTED_OS
			if goruntime.GOOS == "linux" || goruntime.GOOS == "darwin" {
				want = v1.CapabilityStatus_CAP_NOT_ASSESSED
			}
		}
		if err != nil || declaration.GetStatus() != want {
			t.Fatalf("capability claimed unverified visibility: %v, %v", declaration, err)
		}
		limits := declaration.GetLogLimits()
		if want == v1.CapabilityStatus_CAP_NOT_ASSESSED {
			if limits.GetMaxBatchBytes() != nativelog.MinResponseBytes ||
				limits.GetMaxLeaseMs() != uint32(nativelog.MaxLease/time.Millisecond) ||
				limits.GetMaxHistoryEntries() != nativelog.MaxHistoryEntries ||
				limits.GetMaxHistoryWindowMs() != uint32(nativelog.MaxHistoryWindow/time.Millisecond) {
				t.Fatalf("wrong effective limits: %v", limits)
			}
		} else if limits != nil {
			t.Fatalf("unavailable operation advertised an active log budget: %v", limits)
		}
	}
}

func TestNativeLogRuntimeNegotiatesSmallerResponseWindow(t *testing.T) {
	t.Parallel()
	const budget = nativelog.MinResponseBytes
	logs := &v1.LogBatch{SourceId: "journal", Entries: []*v1.LogEntry{
		{Message: strings.Repeat("a", 320)}, {Message: strings.Repeat("b", 320)},
	}}
	var got []*v1.Batch
	emit := func(batch *v1.Batch) error {
		if size := proto.Size(batch); size > budget {
			t.Fatalf("response used %d bytes in a %d-byte window", size, budget)
		}
		got = append(got, batch)
		return nil
	}
	publisher := logPublisher{ctx: t.Context(), instance: "fixture", budget: budget, emit: emit}
	defer publisher.close()
	start := &v1.LogBatch{SourceId: "journal", Started: true, InitialTailEntries: nativelog.MaxInitialTailEntries}
	if err := publisher.publish(start); err != nil {
		t.Fatal(err)
	}
	if err := publisher.publish(logs); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !proto.Equal(got[0].GetLogs(), start) ||
		!proto.Equal(got[1].GetLogs().GetEntries()[0], logs.GetEntries()[0]) ||
		!proto.Equal(got[2].GetLogs().GetEntries()[0], logs.GetEntries()[1]) {
		t.Fatalf("split changed start evidence, ordering, or content: %v", got)
	}
	oversized := &v1.LogBatch{SourceId: "journal", Entries: []*v1.LogEntry{{Message: strings.Repeat("x", budget)}}}
	runtimeTestCode(t, publisher.publish(oversized), v1.Code_RESOURCE_EXHAUSTED)

	sources := &v1.LogSourcesResult{Sources: []*v1.LogSource{
		{Id: "first", Label: strings.Repeat("a", 400), Kind: v1.LogSourceKind_LOG_SOURCE_KIND_JOURNAL},
		{Id: "second", Label: strings.Repeat("b", 400), Kind: v1.LogSourceKind_LOG_SOURCE_KIND_KERNEL},
	}}
	if err := emitLogSources("fixture", sources, budget, emit); err != nil {
		t.Fatal(err)
	}
	discovery := got[3].GetLogSources()
	if !discovery.GetIncomplete() || len(discovery.GetSources()) != 1 || discovery.GetSources()[0].GetId() != "first" ||
		discovery.GetLimits().GetMaxBatchBytes() != budget {
		t.Fatalf("discovery lost coverage or negotiated bound: %v", discovery)
	}
}
