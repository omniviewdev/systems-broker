package runtime

import (
	"errors"
	goruntime "runtime"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
)

func TestServiceProcessesRequiresIndependentGrantAndExactUnaryScope(t *testing.T) {
	t.Parallel()
	processes := newRuntimeTestProbe(processesProbeID)
	engine := runtimeTestNew(
		t,
		&Options{AllowProcessControl: true, AllowProcessDetail: true, AllowProcessInventory: true},
		processes,
	)
	request := &v1.Request{Probe: serviceprocesses.Probe, Operation: v1.Operation_OPERATION_SERVICE_PROCESSES,
		ServiceProcesses: &v1.ServiceProcessesRequest{Manager: "systemd", Scope: "system", Name: "selected.service"}}
	unexpected := func(*v1.Batch) error {
		t.Error("denied or invalid request emitted data")
		return errors.New("denied or invalid request emitted data")
	}
	runtimeTestCode(t, engine.Handle(t.Context(), request, unexpected), v1.Code_POLICY_DENIED)
	for name, alter := range map[string]func(*v1.Request){
		"watch":                   func(q *v1.Request) { q.Operation = v1.Operation_WATCH },
		"history":                 func(q *v1.Request) { q.Operation = v1.Operation_HISTORY },
		"generic process probe":   func(q *v1.Request) { q.Probe = processesProbeID },
		"native unit pattern":     func(q *v1.Request) { q.ServiceProcesses.Name = "*.service" },
		"wrong unit type":         func(q *v1.Request) { q.ServiceProcesses.Name = "selected.timer" },
		"unscoped process filter": func(q *v1.Request) { q.Filter = &v1.Filter{Pid: 1} },
		"mixed read":              func(q *v1.Request) { q.ProcessDetail = &v1.ProcessDetailRequest{} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := proto.CloneOf(request)
			alter(bad)
			runtimeTestCode(t, engine.Handle(t.Context(), bad, unexpected), v1.Code_INVALID_ARGUMENT)
		})
	}
	if processes.collections.Load() != 0 {
		t.Fatal("selected service query scanned process inventory")
	}
}

func TestServiceProcessesDeclarationAndTelemetryIsolation(t *testing.T) {
	t.Parallel()
	engine := runtimeTestNew(t, &Options{AllowServiceProcesses: true})
	batch := runtimeTestUnary(t, runtimeTestStart(t, engine, &v1.Request{
		Probe:                 capabilitiesProbeID,
		Operation:             v1.Operation_GET,
		Id:                    serviceprocesses.Probe,
		CapabilityDeclaration: true,
	}))
	want := v1.CapabilityStatus_UNSUPPORTED_OS
	if goruntime.GOOS == "linux" || goruntime.GOOS == "darwin" {
		want = v1.CapabilityStatus_CAP_NOT_ASSESSED
	}
	if got := batch.GetRecords()[0].GetCapability(); got.GetStatus() != want {
		t.Fatalf("declaration claimed visibility without selected native evidence: %v", got)
	}
	source := &group{request: &v1.Request{Probe: processesProbeID}}
	typed := &v1.Batch{ServiceProcesses: &v1.ServiceProcessesSnapshot{Name: "private.service"}}
	data, err := proto.Marshal(typed.GetServiceProcesses())
	if err != nil {
		t.Fatal(err)
	}
	opaque := &v1.Batch{}
	wire := protowire.AppendTag(nil, serviceprocesses.BatchField, protowire.BytesType)
	opaque.ProtoReflect().SetUnknown(protowire.AppendBytes(wire, data))
	for _, original := range []*v1.Batch{typed, opaque} {
		cut := engine.prepareSnapshot(source, original, time.Now())
		runtimeTestCode(t, cut.err, v1.Code_INTERNAL)
		if cut.batch != nil || cut.state != nil {
			t.Fatal("selected membership entered retained process telemetry")
		}
		runtimeTestCode(t, engine.publishEvent(t.Context(), source, original), v1.Code_INTERNAL)
	}
}
