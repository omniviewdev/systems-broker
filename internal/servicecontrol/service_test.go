package servicecontrol_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/servicecontrol"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicservicecontrol "github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const testInstance = "broker-instance"

func TestNewRejectsInvalidAuthority(t *testing.T) {
	t.Parallel()
	for _, instance := range []string{"", "bad\x00instance", strings.Repeat("x", 129)} {
		t.Run("instance-"+strings.TrimSpace(instance), func(t *testing.T) {
			t.Parallel()
			_, err := servicecontrol.New(t.Context(), servicecontrol.Options{InstanceID: instance})
			assertCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
	_, err := servicecontrol.New(t.Context(), servicecontrol.Options{
		InstanceID: testInstance,
		Grants:     []publicservicecontrol.Grant{{Manager: "systemd", Scope: "system", Units: []string{"*.service"}}},
	})
	assertCode(t, err, v1.Code_INVALID_ARGUMENT)
}

func TestHandleRejectsInvalidAndCrossInstanceRequestsBeforeNativeWork(t *testing.T) {
	t.Parallel()
	service := newService(t, nil)
	foreign := executeRequest("alpha.service", v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START)
	foreign.GetExecute().GetTarget().InstanceId = "another-broker"
	badOwner := executeRequest("alpha.service", v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START)
	badOwner.GetExecute().GetTarget().ManagerGeneration = "org.freedesktop.systemd1"
	cases := []struct {
		name    string
		request *v1.ServiceControlRequest
		code    v1.Code
	}{
		{"nil", nil, v1.Code_INVALID_ARGUMENT},
		{"empty", &v1.ServiceControlRequest{}, v1.Code_INVALID_ARGUMENT},
		{
			"nil-inspect",
			&v1.ServiceControlRequest{Operation: &v1.ServiceControlRequest_Inspect{}},
			v1.Code_INVALID_ARGUMENT,
		},
		{
			"nil-execute",
			&v1.ServiceControlRequest{Operation: &v1.ServiceControlRequest_Execute{}},
			v1.Code_INVALID_ARGUMENT,
		},
		{"foreign-instance", foreign, v1.Code_STALE_IDENTITY},
		{"non-unique-owner", badOwner, v1.Code_INVALID_ARGUMENT},
		{"unknown-action", executeRequest("alpha.service", v1.ServiceControlAction(91)), v1.Code_INVALID_ARGUMENT},
		{"unspecified-action", executeRequest("alpha.service", 0), v1.Code_INVALID_ARGUMENT},
		{
			"no-grant",
			executeRequest("alpha.service", v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START),
			v1.Code_POLICY_DENIED,
		},
		{"wildcard", inspectRequest("*.service"), v1.Code_INVALID_ARGUMENT},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assertNoResult(t.Context(), t, service, test.request, 8192, test.code)
		})
	}
}

func TestPolicySnapshotDoesNotBroadenWhenCallerMutatesSlices(t *testing.T) {
	t.Parallel()
	start := v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START
	stop := v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP
	cases := []struct {
		name   string
		mutate func([]publicservicecontrol.Grant)
		unit   string
		action v1.ServiceControlAction
	}{
		{
			"units",
			func(grants []publicservicecontrol.Grant) { grants[0].Units[0] = "beta.service" },
			"beta.service",
			start,
		},
		{"actions", func(grants []publicservicecontrol.Grant) { grants[0].Actions[0] = stop }, "alpha.service", stop},
		{"grant", func(grants []publicservicecontrol.Grant) {
			grants[0] = publicservicecontrol.Grant{
				Manager: "systemd",
				Scope:   "system",
				Units:   []string{"beta.service"},
				Actions: []v1.ServiceControlAction{start},
			}
		}, "beta.service", start},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			grants := []publicservicecontrol.Grant{
				{
					Manager: "systemd",
					Scope:   "system",
					Units:   []string{"alpha.service"},
					Actions: []v1.ServiceControlAction{start},
				},
			}
			service := newService(t, grants)
			test.mutate(grants)
			assertNoResult(t.Context(), t, service, executeRequest(test.unit, test.action), 8192, v1.Code_POLICY_DENIED)
		})
	}
}

func TestWideGrantAllowsExactServiceRestartButNotOtherActionsOrKinds(t *testing.T) {
	t.Parallel()
	restart := v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART
	grants := []publicservicecontrol.Grant{{
		Manager: "systemd", Scope: "system", AllSystemServices: true, Actions: []v1.ServiceControlAction{restart},
	}}
	broker := newService(t, grants)
	grants[0].AllSystemServices = false
	// Exercise admission without reaching any native manager.
	assertNoResult(
		t.Context(),
		t,
		broker,
		executeRequest("new@blue.service", restart),
		2047,
		v1.Code_RESOURCE_EXHAUSTED,
	)
	assertNoResult(t.Context(), t, broker, executeRequest("worker.timer", restart), 2047, v1.Code_POLICY_DENIED)
	assertNoResult(t.Context(), t, broker, executeRequest("new@.service", restart), 2047, v1.Code_INVALID_ARGUMENT)
	for _, action := range []v1.ServiceControlAction{
		v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
		v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP,
		v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RELOAD,
	} {
		assertNoResult(t.Context(), t, broker, executeRequest("new@blue.service", action), 2047, v1.Code_POLICY_DENIED)
	}
}

func TestExecuteReservesEvidenceBudgetBeforeNativeWork(t *testing.T) {
	t.Parallel()
	start := v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START
	service := newService(t, []publicservicecontrol.Grant{
		{
			Manager: "systemd",
			Scope:   "system",
			Units:   []string{"alpha.service"},
			Actions: []v1.ServiceControlAction{start},
		},
	})
	assertNoResult(t.Context(), t, service, executeRequest("alpha.service", start), 2047, v1.Code_RESOURCE_EXHAUSTED)
}

func TestCloseAndDeadlinesRejectBeforeNativeWork(t *testing.T) {
	t.Parallel()
	service := newService(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assertNoResult(ctx, t, service, inspectRequest("alpha.service"), 8192, v1.Code_CANCELLED)
	deadline, cancelDeadline := context.WithTimeout(t.Context(), -1)
	defer cancelDeadline()
	assertNoResult(deadline, t, service, inspectRequest("alpha.service"), 8192, v1.Code_DEADLINE_EXCEEDED)
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	assertNoResult(t.Context(), t, service, inspectRequest("alpha.service"), 8192, v1.Code_CANCELLED)
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
}

func newService(t *testing.T, grants []publicservicecontrol.Grant) *servicecontrol.Service {
	t.Helper()
	service, err := servicecontrol.New(t.Context(), servicecontrol.Options{Grants: grants, InstanceID: testInstance})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := service.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return service
}

func inspectRequest(unit string) *v1.ServiceControlRequest {
	return &v1.ServiceControlRequest{
		Operation: &v1.ServiceControlRequest_Inspect{Inspect: &v1.ServiceControlInspectRequest{
			Manager: "systemd", Scope: "system", Unit: unit,
		}},
	}
}

func executeRequest(unit string, action v1.ServiceControlAction) *v1.ServiceControlRequest {
	return &v1.ServiceControlRequest{
		Operation: &v1.ServiceControlRequest_Execute{Execute: &v1.ServiceControlExecuteRequest{
			Target: &v1.ServiceControlRef{
				InstanceId: testInstance, Manager: "systemd", Scope: "system", Unit: unit, ManagerGeneration: ":1.1",
			},
			Action: action,
		}},
	}
}

func assertNoResult(
	ctx context.Context,
	t *testing.T,
	service *servicecontrol.Service,
	request *v1.ServiceControlRequest,
	budget int,
	code v1.Code,
) {
	t.Helper()
	emitted := false
	err := service.Handle(ctx, request, budget, func(*v1.ServiceControlResult) error {
		emitted = true
		return nil
	})
	assertCode(t, err, code)
	if emitted {
		t.Fatal("rejected request emitted a result")
	}
}

func assertCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}
