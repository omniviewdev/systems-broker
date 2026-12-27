package runtime

import (
	"os"
	goruntime "runtime"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxprocess"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
)

func selectedProcessRequest(ref *v1.ProcessRef) *v1.Request {
	return &v1.Request{
		Probe: processDetailID, Operation: v1.Operation_OPERATION_PROCESS_DETAIL,
		ProcessDetail: &v1.ProcessDetailRequest{Ref: ref},
	}
}

func TestProcessDetailPolicyAndRequestScope(t *testing.T) {
	t.Parallel()
	processes := newRuntimeTestProbe(processesProbeID)
	engine := runtimeTestNew(t, &Options{AllowProcessControl: true}, processes)
	ref := &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "host", Pid: 37, StartToken: 1}
	request := selectedProcessRequest(ref)
	discard := func(*v1.Batch) error {
		t.Error("denied or invalid process detail emitted data")
		return nil
	}
	runtimeTestCode(t, engine.Handle(t.Context(), request, discard), v1.Code_POLICY_DENIED)
	for name, mutate := range map[string]func(*v1.Request){
		"pid-only": func(q *v1.Request) {
			q.ProcessDetail.Ref = &v1.ProcessRef{Pid: ref.GetPid()}
		},
		"watch":      func(q *v1.Request) { q.Operation = v1.Operation_WATCH },
		"history":    func(q *v1.Request) { q.Operation = v1.Operation_HISTORY },
		"pid filter": func(q *v1.Request) { q.Filter = &v1.Filter{Pid: ref.GetPid()} },
		"arguments":  func(q *v1.Request) { q.Fields = []string{"arguments"} },
		"action":     func(q *v1.Request) { q.Action = &v1.Action{Process: ref, Signal: 2} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			invalid := proto.CloneOf(request)
			mutate(invalid)
			err := engine.Handle(t.Context(), invalid, func(*v1.Batch) error {
				t.Error("invalid process detail emitted data")
				return nil
			})
			runtimeTestCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
	if processes.collections.Load() != 0 {
		t.Fatal("blocked detail triggered a process inventory scan")
	}
}

func TestProcessDetailDeclarationsAreGrantFilteredAndUnassessed(t *testing.T) {
	t.Parallel()
	for _, allowed := range []bool{false, true} {
		processes := newRuntimeTestProbe(processesProbeID)
		engine := runtimeTestNew(t, &Options{AllowProcessDetail: allowed}, processes)
		batch := runtimeTestUnary(t, runtimeTestStart(t, engine, &v1.Request{
			Probe: capabilitiesProbeID, Operation: v1.Operation_GET, Id: processDetailID, CapabilityDeclaration: true,
		}))
		declared := batch.GetRecords()[0].GetCapability()
		status := v1.CapabilityStatus_CAP_POLICY_DENIED
		if allowed {
			status = v1.CapabilityStatus_UNSUPPORTED_OS
			if goruntime.GOOS == "linux" || goruntime.GOOS == "darwin" {
				status = v1.CapabilityStatus_CAP_NOT_ASSESSED
			}
		}
		operations := declared.GetDescriptor_().GetOperationCapabilities()
		want := []string{"process.overview"}
		if goruntime.GOOS == "linux" {
			want = append(want, "process.group-counters", "process.namespaces")
		}
		if declared.GetStatus() != status || len(operations) != len(want) || processes.collections.Load() != 0 {
			t.Fatalf("selected declaration assumed native visibility or scanned processes: %v", declared)
		}
		for i, op := range operations {
			if op.GetId() != want[i] || op.GetOperation() != v1.Operation_OPERATION_PROCESS_DETAIL ||
				op.GetScope() != v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_SELECTED_PROCESS {
				t.Fatalf("wrong operation evidence scope: %v", op)
			}
		}
	}
}

func TestProcessDetailCannotEnterTelemetry(t *testing.T) {
	t.Parallel()
	engine := runtimeTestNew(t, nil)
	source := &group{request: &v1.Request{Probe: processesProbeID}}
	detail := &v1.Batch{ProcessDetail: &v1.ProcessDetail{Executable: new("/private/detail")}}
	raw, err := proto.Marshal(detail.GetProcessDetail())
	if err != nil {
		t.Fatal(err)
	}
	opaque := &v1.Batch{}
	tag := protowire.AppendTag(nil, processDetailBatchField, protowire.BytesType)
	opaque.ProtoReflect().SetUnknown(protowire.AppendBytes(tag, raw))
	for _, batch := range []*v1.Batch{detail, opaque} {
		snapshot := engine.prepareSnapshot(source, batch, time.Now())
		runtimeTestCode(t, snapshot.err, v1.Code_INTERNAL)
		if snapshot.batch != nil || snapshot.state != nil {
			t.Fatal("private detail reached retained snapshot state")
		}
		runtimeTestCode(t, engine.publishEvent(t.Context(), source, batch), v1.Code_INTERNAL)
	}
}

func TestNativeRuntimeProcessDetailDoesNotScan(t *testing.T) {
	t.Parallel()
	ref := nativeInspectionProcessRef(t)
	processes := newRuntimeTestProbe(processesProbeID)
	engine := runtimeTestNew(t, &Options{AllowProcessDetail: true}, processes)
	var detail *v1.Batch
	if err := engine.Handle(t.Context(), selectedProcessRequest(ref), func(batch *v1.Batch) error {
		detail = batch
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fields := detail.GetProcessDetail()
	if !proto.Equal(detail.GetProcessDetail().GetRef(), ref) || detail.GetMetadata().GetObservedUnixNano() == 0 ||
		fields.RssBytes == nil || fields.VirtualBytes == nil || fields.CpuUserNs == nil ||
		(fields.PhysicalFootprintBytes != nil) != (goruntime.GOOS == "darwin") || len(detail.GetRecords()) != 0 ||
		detail.GetSequence() != 0 || detail.GetSourceGeneration() != "" {
		t.Fatal("expected only the selected verified process detail, not an inventory result")
	}
	engine.mu.Lock()
	groupCount := len(engine.groups)
	engine.mu.Unlock()
	if processes.collections.Load() != 0 || groupCount != 0 {
		t.Fatal("detail scheduled a process inventory scan or created a replay source")
	}
	stale := proto.CloneOf(ref)
	stale.StartToken++
	err := engine.Handle(t.Context(), selectedProcessRequest(stale), func(*v1.Batch) error {
		t.Error("stale process ref received detail")
		return nil
	})
	runtimeTestCode(t, err, v1.Code_STALE_IDENTITY)
}

func nativeInspectionProcessRef(t *testing.T) *v1.ProcessRef {
	t.Helper()
	if goruntime.GOOS != "linux" && goruntime.GOOS != "darwin" || os.Getenv("BROKER_NATIVE_CONFORMANCE") != "1" {
		t.Skip("set BROKER_NATIVE_CONFORMANCE=1 on the actual Linux or Darwin host")
	}
	processes := portable.Processes()
	if goruntime.GOOS == "linux" {
		processes = linuxprocess.New()
	}
	listing, err := processes.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{Pid: uint32(os.Getpid())}})
	if err != nil || len(listing.GetRecords()) != 1 {
		t.Fatalf("cannot select native test process: %v", err)
	}
	return listing.GetRecords()[0].GetProcess().GetRef()
}
