package runtime_test

import (
	"context"
	"errors"
	"net"
	"reflect"
	goruntime "runtime"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const managedTestUnit = "broker-managed.service"

func managementSession(t *testing.T, options *brokerruntime.Options, wire protocol.Options) *client.Client {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	engine, err := brokerruntime.New(ctx, options)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	server, local := net.Pipe()
	finished := make(chan error, 1)
	wire.InstanceID = engine.InstanceID()
	go func() { finished <- protocol.Serve(ctx, server, wire, engine.Handle) }()
	connection, err := client.Dial(ctx, local, wire)
	if err != nil {
		cancel()
		_ = server.Close()
		_ = engine.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = connection.Close()
		cancel()
		_ = server.Close()
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Error("management protocol session did not stop")
		}
		if closeErr := engine.Close(); closeErr != nil {
			t.Errorf("management runtime cleanup: %v", closeErr)
		}
	})
	return connection
}

func managementGrants() []servicecontrol.Grant {
	return []servicecontrol.Grant{{
		Manager: "systemd", Scope: "system", Units: []string{managedTestUnit},
		Actions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START},
	}}
}

func managementInspect() *v1.Request {
	return &v1.Request{
		Probe: "service.control", Operation: v1.Operation_OPERATION_SERVICE_CONTROL,
		ServiceControl: &v1.ServiceControlRequest{
			Operation: &v1.ServiceControlRequest_Inspect{Inspect: &v1.ServiceControlInspectRequest{
				Manager: "systemd", Scope: "system", Unit: managedTestUnit,
			}},
		},
	}
}

func managementExecute(instance, unit string, action v1.ServiceControlAction) *v1.Request {
	return &v1.Request{
		Probe: "service.control", Operation: v1.Operation_OPERATION_SERVICE_CONTROL,
		ServiceControl: &v1.ServiceControlRequest{
			Operation: &v1.ServiceControlRequest_Execute{Execute: &v1.ServiceControlExecuteRequest{
				Target: &v1.ServiceControlRef{
					InstanceId: instance, Manager: "systemd", Scope: "system", Unit: unit, ManagerGeneration: ":1.1",
				},
				Action: action,
			}},
		},
	}
}

func managementRequestError(t *testing.T, connection *client.Client, request *v1.Request) error {
	t.Helper()
	if request.GetOperation() != v1.Operation_WATCH && request.GetOperation() != v1.Operation_HISTORY {
		_, err := connection.Call(t.Context(), request)
		return err
	}
	stream, err := connection.Watch(t.Context(), request)
	if err != nil {
		return err
	}
	defer stream.Close()
	_, err = stream.Recv(t.Context())
	return err
}

func requireManagementCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *client.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("status=%v; want %s", err, code)
	}
}

func managementCapability(t *testing.T, connection *client.Client, id string) *v1.Capability {
	t.Helper()
	batch, err := connection.Call(t.Context(), &v1.Request{Probe: "capabilities", Operation: v1.Operation_GET, Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetCapability() == nil {
		t.Fatalf("capability %q missing: %v", id, batch)
	}
	return batch.GetRecords()[0].GetCapability()
}

func requireManagementDiagnostics(t *testing.T, connection *client.Client) {
	t.Helper()
	batch, err := connection.Call(t.Context(), &v1.Request{Probe: "diagnostics"})
	if err != nil {
		t.Fatalf("independent RPC failed: %v", err)
	}
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetDiagnostics() == nil {
		t.Fatalf("independent RPC lost its native result: %v", batch)
	}
}

func TestServiceControlDoesNotInheritOtherPolicies(t *testing.T) {
	t.Parallel()
	connection := managementSession(t, &brokerruntime.Options{
		AllowProcessControl: true,
		FilesystemRoots:     []filesystem.RootGrant{{ID: "data", Path: t.TempDir(), ReadContent: true}},
	}, protocol.Options{})
	request := managementExecute(
		connection.InstanceID(), managedTestUnit, v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
	)
	requireManagementCode(t, managementRequestError(t, connection, request), v1.Code_POLICY_DENIED)
	roots, err := connection.FilesystemRoots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(roots.GetRoots()) != 1 || !roots.GetRoots()[0].GetContentReadAllowed() {
		t.Fatal("explicit filesystem authority did not survive independent service denial")
	}
	if managementCapability(t, connection, "process.control").GetStatus() != v1.CapabilityStatus_AVAILABLE {
		t.Fatal("explicit process authority did not survive independent service denial")
	}
	requireManagementDiagnostics(t, connection)
}

func TestRuntimeOwnsManagementPolicySnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	options := &brokerruntime.Options{
		FilesystemRoots: []filesystem.RootGrant{{ID: "data", Path: root}}, ServiceGrants: managementGrants(),
	}
	want := &brokerruntime.Options{
		FilesystemRoots: []filesystem.RootGrant{{ID: "data", Path: root}}, ServiceGrants: managementGrants(),
	}
	connection := managementSession(t, options, protocol.Options{})
	if !reflect.DeepEqual(options, want) {
		t.Fatalf("New mutated caller options: got %+v; want %+v", options, want)
	}
	options.AllowProcessControl = true
	options.FilesystemRoots[0].ReadContent = true
	options.ServiceGrants[0].Units[0] = "widened.service"
	options.ServiceGrants[0].Actions[0] = v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP
	for _, unit := range []string{managedTestUnit, "widened.service"} {
		request := managementExecute(connection.InstanceID(), unit, v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP)
		requireManagementCode(t, managementRequestError(t, connection, request), v1.Code_POLICY_DENIED)
	}
	roots, err := connection.FilesystemRoots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(roots.GetRoots()) != 1 || roots.GetRoots()[0].GetContentReadAllowed() {
		t.Fatal("caller mutation widened filesystem authority")
	}
	if managementCapability(t, connection, "process.control").GetStatus() != v1.CapabilityStatus_CAP_POLICY_DENIED {
		t.Fatal("service grant or caller mutation widened process authority")
	}
}

func TestServiceControlRejectsLegacySelectors(t *testing.T) {
	t.Parallel()
	mutations := map[string]func(*v1.Request, string){
		"resource identity":   func(q *v1.Request, _ string) { q.Id = "legacy" },
		"page limit":          func(q *v1.Request, _ string) { q.Limit = 1 },
		"cursor":              func(q *v1.Request, _ string) { q.Cursor = "legacy" },
		"interval":            func(q *v1.Request, _ string) { q.IntervalMs = 1 },
		"replay sequence":     func(q *v1.Request, _ string) { q.AfterSequence = 1 },
		"replay instance":     func(q *v1.Request, instance string) { q.InstanceId = instance },
		"source generation":   func(q *v1.Request, _ string) { q.SourceGeneration = "legacy" },
		"enrichment":          func(q *v1.Request, _ string) { q.Fields = []string{"description"} },
		"empty filter":        func(q *v1.Request, _ string) { q.Filter = &v1.Filter{} },
		"PID filter":          func(q *v1.Request, _ string) { q.Filter = &v1.Filter{Pid: 1} },
		"legacy action":       func(q *v1.Request, _ string) { q.Action = &v1.Action{} },
		"telemetry probe":     func(q *v1.Request, _ string) { q.Probe = "diagnostics" },
		"filesystem probe":    func(q *v1.Request, _ string) { q.Probe = "filesystem" },
		"missing operation":   func(q *v1.Request, _ string) { q.ServiceControl = &v1.ServiceControlRequest{} },
		"missing typed input": func(q *v1.Request, _ string) { q.ServiceControl = nil },
		"filesystem payload": func(q *v1.Request, _ string) {
			q.Filesystem = &v1.FilesystemRequest{
				Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}},
			}
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Each subtest owns its connection: a shared one exceeds its stream capacity.
			connection := managementSession(t, nil, protocol.Options{})
			request := managementInspect()
			mutate(request, connection.InstanceID())
			requireManagementCode(t, managementRequestError(t, connection, request), v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestTypedManagementCannotEnterOtherDomains(t *testing.T) {
	t.Parallel()
	connection := managementSession(t, nil, protocol.Options{})
	operations := []v1.Operation{
		v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH, v1.Operation_EXECUTE,
		v1.Operation_HISTORY, v1.Operation_OPERATION_FILESYSTEM,
	}
	for _, operation := range operations {
		t.Run(operation.String(), func(t *testing.T) {
			t.Parallel()
			request := managementInspect()
			request.Operation = operation
			request.Probe = "diagnostics"
			if operation == v1.Operation_OPERATION_FILESYSTEM {
				request.Probe = "filesystem"
				request.Filesystem = &v1.FilesystemRequest{
					Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}},
				}
			}
			requireManagementCode(t, managementRequestError(t, connection, request), v1.Code_INVALID_ARGUMENT)
			request.Probe = "service.control"
			request.ServiceControl = nil
			request.Filesystem = nil
			requireManagementCode(t, managementRequestError(t, connection, request), v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestServiceControlCapabilityComesFromNativeService(t *testing.T) {
	t.Parallel()
	connection := managementSession(t, nil, protocol.Options{})
	capability := managementCapability(t, connection, "service.control")
	descriptor := capability.GetDescriptor_()
	if descriptor.GetId() != "service.control" || len(descriptor.GetOperations()) != 1 ||
		descriptor.GetOperations()[0] != v1.Operation_OPERATION_SERVICE_CONTROL {
		t.Fatalf("control capability advertises a telemetry or legacy operation: %v", capability)
	}
	if goruntime.GOOS != "linux" && capability.GetStatus() != v1.CapabilityStatus_UNSUPPORTED_OS {
		t.Fatalf("native service provider claimed support on %s: %v", goruntime.GOOS, capability)
	}
}

func TestServiceControlWireFailuresStayLocal(t *testing.T) {
	t.Parallel()
	connection := managementSession(t, nil, protocol.Options{})
	request := managementExecute(
		connection.InstanceID(), managedTestUnit, v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
	)
	requireManagementCode(t, managementRequestError(t, connection, request), v1.Code_POLICY_DENIED)
	requireManagementDiagnostics(t, connection)
	request.Operation = v1.Operation_OPERATION_FILESYSTEM_OBSERVE + 1
	requireManagementCode(t, managementRequestError(t, connection, request), v1.Code_INVALID_ARGUMENT)
	requireManagementDiagnostics(t, connection)
}

func TestServiceControlWireBudgetPreservesConnection(t *testing.T) {
	t.Parallel()
	connection := managementSession(t, nil, protocol.Options{MaxFrame: 512, InitialWindow: 256})
	request := managementExecute(
		connection.InstanceID(), managedTestUnit, v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
	)
	requireManagementCode(t, managementRequestError(t, connection, request), v1.Code_RESOURCE_EXHAUSTED)
	requireManagementDiagnostics(t, connection)
}
