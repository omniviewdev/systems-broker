package client_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func serviceControlTestRef() *v1.ServiceControlRef {
	return &v1.ServiceControlRef{
		InstanceId:        testInstance,
		Manager:           "systemd",
		Scope:             "system",
		Unit:              "example.service",
		ManagerGeneration: ":1.42",
	}
}

func serviceControlTestInspectRequest() *v1.ServiceControlInspectRequest {
	return &v1.ServiceControlInspectRequest{Manager: "systemd", Scope: "system", Unit: "example.service"}
}

func serviceControlTestExecuteRequest() *v1.ServiceControlExecuteRequest {
	return &v1.ServiceControlExecuteRequest{
		Target: serviceControlTestRef(), Action: v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART,
	}
}

func serviceControlTestInspection() *v1.ServiceControlInspectResult {
	return &v1.ServiceControlInspectResult{
		Reference:      serviceControlTestRef(),
		LoadState:      new("loaded"),
		ActiveState:    new("inactive"),
		MainPid:        new(uint32(0)),
		AllowedActions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART},
		Limitations:    []string{"sub-state unavailable"},
	}
}

func serviceControlTestExecution() *v1.ServiceControlExecuteResult {
	return &v1.ServiceControlExecuteResult{
		Target: serviceControlTestRef(), Action: v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART,
		Submission: v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED,
		Outcome:    v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
		Job:        "/org/freedesktop/systemd1/job/7", After: serviceControlTestInspection(),
		Limitations: []string{"manager completion not observed"},
	}
}

func requireManagementCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *client.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("management status = %v, want %v", err, code)
	}
}

func TestServiceControlKeepsPresenceAndNativeOutcomesWithoutRetries(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		submission v1.ServiceControlSubmission
		outcome    v1.ServiceControlOutcome
		native     string
	}{
		{
			"done",
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_SUCCEEDED,
			"done",
		},
		{
			"failed",
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED,
			"dependency",
		},
		{
			"canceled",
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_CANCELED,
			"canceled",
		},
		{
			"timed-out",
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_TIMED_OUT,
			"timeout",
		},
		{
			"unknown-outcome",
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
			"",
		},
		{
			"unknown-submission",
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
			"",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requests := make(chan *v1.Request, 8)
			want := serviceControlTestExecution()
			want.Submission, want.Outcome, want.NativeResult = test.submission, test.outcome, test.native
			if test.submission == v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN {
				want.Job = ""
			}
			sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
				requests <- request
				result := &v1.ServiceControlResult{Result: &v1.ServiceControlResult_Execute{Execute: want}}
				if request.GetServiceControl().GetInspect() != nil {
					result.Result = &v1.ServiceControlResult_Inspect{Inspect: serviceControlTestInspection()}
				}
				return emit(&v1.Batch{ServiceControl: result})
			})
			checkServiceControlNativeExchange(ctx, t, sdk, want, requests)
		})
	}
}

func checkServiceControlNativeExchange(
	ctx context.Context,
	t *testing.T,
	sdk *client.Client,
	want *v1.ServiceControlExecuteResult,
	requests <-chan *v1.Request,
) {
	t.Helper()
	inspection, err := sdk.ServiceInspect(ctx, serviceControlTestInspectRequest())
	if err != nil || !proto.Equal(inspection, serviceControlTestInspection()) || inspection.MainPid == nil ||
		inspection.SubState != nil {
		t.Fatalf("inspection changed presence or authority: %v, %v", inspection, err)
	}
	result, err := sdk.ServiceExecute(ctx, serviceControlTestExecuteRequest())
	if err != nil || !proto.Equal(result, want) {
		t.Fatalf("execution changed native outcome: %v, %v", result, err)
	}
	if len(requests) != 2 {
		t.Fatalf("inspect and execute made %d requests", len(requests))
	}
	for range 2 {
		request := <-requests
		wantRequest := &v1.Request{
			Probe: "service.control", Operation: v1.Operation_OPERATION_SERVICE_CONTROL,
			ServiceControl: request.GetServiceControl(), TimeoutMs: request.GetTimeoutMs(),
		}
		if !proto.Equal(request, wantRequest) || request.GetServiceControl().GetOperation() == nil {
			t.Fatalf("mixed service-control selectors: %v", request)
		}
	}
}

func TestServiceControlRejectsWrongUnaryResults(t *testing.T) {
	t.Parallel()
	calls := []struct {
		name string
		call func(context.Context, *client.Client) (bool, error)
	}{
		{"inspect", func(ctx context.Context, sdk *client.Client) (bool, error) {
			result, err := sdk.ServiceInspect(ctx, serviceControlTestInspectRequest())
			return result != nil, err
		}},
		{"execute", func(ctx context.Context, sdk *client.Client) (bool, error) {
			result, err := sdk.ServiceExecute(ctx, serviceControlTestExecuteRequest())
			return result != nil, err
		}},
	}
	for _, call := range calls {
		for _, mode := range []string{"missing", "wrong variant", "telemetry", "filesystem", "cursor", "foreign lifetime", "wrong unit", "oversized", "multiple"} {
			t.Run(call.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				requests := make(chan *v1.Request, 8)
				sdk, ctx := serviceControlRejectionClient(
					t, mode,
					func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
						requests <- request
						batch := serviceControlWrongBatch(call.name, mode)
						if mode == "multiple" {
							if err := emit(batch); err != nil {
								return err
							}
						}
						return emit(batch)
					},
				)
				present, err := call.call(ctx, sdk)
				requireServiceControlRejection(t, mode, present, err)
				if len(requests) != 1 {
					t.Fatalf("invalid unary operation triggered %d requests", len(requests))
				}
			})
		}
	}
}

func serviceControlRejectionClient(
	t *testing.T, mode string, handler protocol.Handler,
) (*client.Client, context.Context) {
	t.Helper()
	if mode == "multiple" {
		return pipeClient(t, handler)
	}
	return malformedPeerClient(t, handler)
}

func serviceControlWrongBatch(call, mode string) *v1.Batch {
	inspection := serviceControlTestInspection()
	execution := serviceControlTestExecution()
	switch mode {
	case "foreign lifetime":
		inspection.Reference.InstanceId = "another-broker"
		execution.Target.ManagerGeneration = ":1.99"
	case "wrong unit":
		inspection.Reference.Unit = "another.service"
		execution.Target.Unit = "another.service"
	case "oversized":
		inspection.Limitations = []string{strings.Repeat("x", 64<<10)}
		execution.Limitations = inspection.GetLimitations()
	}
	result := &v1.ServiceControlResult{Result: &v1.ServiceControlResult_Inspect{Inspect: inspection}}
	if (call == "execute") != (mode == "wrong variant") {
		result.Result = &v1.ServiceControlResult_Execute{Execute: execution}
	}
	batch := &v1.Batch{ServiceControl: result}
	switch mode {
	case "missing":
		batch.ServiceControl = &v1.ServiceControlResult{}
	case "telemetry":
		batch.Records = []*v1.Record{{Id: "unrelated"}}
	case "filesystem":
		batch.Filesystem = &v1.FilesystemResult{}
	case "cursor":
		batch.NextCursor = "unexpected-page"
	}
	return batch
}

func requireServiceControlRejection(t *testing.T, mode string, present bool, err error) {
	t.Helper()
	if present {
		t.Fatal("invalid unary operation published a typed result")
	}
	if mode != "multiple" {
		requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		return
	}
	// Serve rejects the second emission before it reaches the wire. Preserve its
	// terminal INTERNAL status rather than relabeling a server failure as bad payload.
	requireManagementCode(t, err, v1.Code_INTERNAL)
	var status *client.Error
	if !errors.As(err, &status) || status.Message != "handler emitted multiple unary batches" {
		t.Fatalf("unary server rejection changed: %v", err)
	}
}

func TestServiceControlRejectsRecoveryWithoutMatchingNativeObservation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing", "old state", "different manager"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					execution := serviceControlTestExecution()
					execution.Recovery = v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_RUNNING
					switch mode {
					case "missing":
						execution.After = nil
					case "different manager":
						execution.After.Reference.ManagerGeneration = ":1.99"
						execution.After.ActiveState, execution.After.SubState = new("active"), new("running")
					}
					return emit(&v1.Batch{ServiceControl: &v1.ServiceControlResult{
						Result: &v1.ServiceControlResult_Execute{Execute: execution},
					}})
				},
			)
			result, err := sdk.ServiceExecute(ctx, serviceControlTestExecuteRequest())
			requireServiceControlRejection(t, mode, result != nil, err)
		})
	}
}

func TestServiceControlOldPeerAndNativeErrorsDoNotFallback(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code    v1.Code
		message string
		want    v1.Code
	}{
		{v1.Code_INVALID_ARGUMENT, "unknown operation", v1.Code_UNSUPPORTED},
		{v1.Code_UNSUPPORTED, "native manager unavailable", v1.Code_UNSUPPORTED},
		{v1.Code_POLICY_DENIED, "action not granted", v1.Code_POLICY_DENIED},
		{v1.Code_TRANSPORT, "native submission status unknown", v1.Code_TRANSPORT},
	}
	for _, test := range cases {
		t.Run(test.code.String(), func(t *testing.T) {
			t.Parallel()
			requests := make(chan *v1.Request, 8)
			sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, _ func(*v1.Batch) error) error {
				requests <- request
				return &protocol.Error{Code: test.code, Message: test.message}
			})
			_, err := sdk.ServiceExecute(ctx, serviceControlTestExecuteRequest())
			requireManagementCode(t, err, test.want)
			if len(requests) != 1 || (<-requests).GetOperation() != v1.Operation_OPERATION_SERVICE_CONTROL {
				t.Fatal("service error triggered a probe, fallback, or retry")
			}
		})
	}
}

func TestServiceControlRejectsIncompleteRequestsBeforeSending(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
		t.Error("invalid service-control request reached broker")
		return nil
	})
	_, err := sdk.ServiceInspect(ctx, nil)
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
	_, err = sdk.ServiceInspect(
		ctx,
		&v1.ServiceControlInspectRequest{Manager: "systemd", Scope: "system", Unit: "bad/name.service"},
	)
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
	_, err = sdk.ServiceExecute(ctx, nil)
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
	request := serviceControlTestExecuteRequest()
	request.Target.ManagerGeneration = ""
	_, err = sdk.ServiceExecute(ctx, request)
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
	request = serviceControlTestExecuteRequest()
	request.Action = v1.ServiceControlAction(99)
	_, err = sdk.ServiceExecute(ctx, request)
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
}

func TestServiceControlRejectsContradictoryCompletionEvidence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*v1.ServiceControlExecuteResult)
	}{
		{"unknown submission claimed success", func(result *v1.ServiceControlExecuteResult) {
			result.Submission = v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN
			result.Job, result.NativeResult = "", ""
		}},
		{"rejected submission claimed success", func(result *v1.ServiceControlExecuteResult) {
			result.Submission = v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_NOT_SUBMITTED
			result.Job, result.NativeResult = "", ""
		}},
		{"missing job", func(result *v1.ServiceControlExecuteResult) { result.Job = "" }},
		{"invalid job", func(result *v1.ServiceControlExecuteResult) { result.Job = "not-a-native-job" }},
		{"zero job", func(result *v1.ServiceControlExecuteResult) { result.Job = "/org/freedesktop/systemd1/job/0" }},
		{"noncanonical job", func(result *v1.ServiceControlExecuteResult) { result.Job = "/org/freedesktop/systemd1/job/07" }},
		{"overflowed job", func(result *v1.ServiceControlExecuteResult) { result.Job = "/org/freedesktop/systemd1/job/4294967296" }},
		{"wrong completion label", func(result *v1.ServiceControlExecuteResult) { result.NativeResult = "failed" }},
		{"missing completion label", func(result *v1.ServiceControlExecuteResult) { result.NativeResult = "" }},
		{"done claimed failure", func(result *v1.ServiceControlExecuteResult) {
			result.Outcome = v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED
		}},
		{"done claimed cancellation", func(result *v1.ServiceControlExecuteResult) {
			result.Outcome = v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_CANCELED
		}},
		{"done claimed timeout", func(result *v1.ServiceControlExecuteResult) {
			result.Outcome = v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_TIMED_OUT
		}},
		{"done claimed uncertainty", func(result *v1.ServiceControlExecuteResult) {
			result.Outcome = v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN
		}},
		{"unknown submission carried job", func(result *v1.ServiceControlExecuteResult) {
			result.Submission = v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN
			result.Outcome = v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN
			result.NativeResult = ""
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			result := serviceControlTestExecution()
			result.Outcome = v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_SUCCEEDED
			result.NativeResult = "done"
			test.change(result)
			requests := make(chan *v1.Request, 8)
			sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
				requests <- request
				return emit(
					&v1.Batch{
						ServiceControl: &v1.ServiceControlResult{
							Result: &v1.ServiceControlResult_Execute{Execute: result},
						},
					},
				)
			})
			got, err := sdk.ServiceExecute(ctx, serviceControlTestExecuteRequest())
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			if got != nil || len(requests) != 1 {
				t.Fatalf("contradictory evidence returned a result or retried: %v, requests=%d", got, len(requests))
			}
		})
	}
}

func TestServiceControlKeepsRejectedSubmissionAndNativeFailureLabels(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		submission v1.ServiceControlSubmission
		job        string
		native     string
	}{
		{"not submitted", v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_NOT_SUBMITTED, "", ""},
		{"unknown native failure label", v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED, "/org/freedesktop/systemd1/job/7", "future-native-failure"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			want := serviceControlTestExecution()
			want.Submission, want.Job, want.NativeResult = test.submission, test.job, test.native
			want.Outcome = v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED
			requests := make(chan *v1.Request, 8)
			sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
				requests <- request
				return emit(
					&v1.Batch{
						ServiceControl: &v1.ServiceControlResult{
							Result: &v1.ServiceControlResult_Execute{Execute: want},
						},
					},
				)
			})
			got, err := sdk.ServiceExecute(ctx, serviceControlTestExecuteRequest())
			if err != nil || !proto.Equal(got, want) || len(requests) != 1 {
				t.Fatalf("native rejection/failure changed or retried: %v, %v, requests=%d", got, err, len(requests))
			}
		})
	}
}
