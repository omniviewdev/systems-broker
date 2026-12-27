package client

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	serviceControlMaxResultBytes = 64 << 10
	serviceControlMaxNameBytes   = 255
	serviceControlMaxOpaqueBytes = 256
	serviceControlMaxLabelBytes  = 64
	serviceControlMaxActions     = 4
)

// ServiceInspect resolves fresh native state and the broker's exact action grants.
// The returned reference binds execution to this broker and native-manager lifetime.
func (c *Client) ServiceInspect(
	ctx context.Context,
	request *v1.ServiceControlInspectRequest,
) (*v1.ServiceControlInspectResult, error) {
	if request == nil || !validServiceControlSelector(request.GetManager(), request.GetScope(), request.GetUnit()) {
		return nil, invalidServiceControlRequest("invalid service inspection request")
	}
	result, err := c.callServiceControl(ctx, &v1.ServiceControlRequest{
		Operation: &v1.ServiceControlRequest_Inspect{Inspect: request},
	})
	if err != nil {
		return nil, err
	}
	typed, ok := result.GetResult().(*v1.ServiceControlResult_Inspect)
	if !ok || typed == nil || !validServiceControlInspection(typed.Inspect) ||
		typed.Inspect.GetReference().GetInstanceId() != c.InstanceID() ||
		typed.Inspect.GetReference().GetManager() != request.GetManager() ||
		typed.Inspect.GetReference().GetScope() != request.GetScope() ||
		typed.Inspect.GetReference().GetUnit() != request.GetUnit() {
		return nil, invalidServiceControlResult("invalid service inspection result")
	}
	return typed.Inspect, nil
}

// ServiceExecute submits one explicitly granted native action and observes its job.
// Submission is not success. UNKNOWN, native failure, and transport errors must not
// trigger automatic retries: cancellation and transport loss do not undo effects.
func (c *Client) ServiceExecute(
	ctx context.Context,
	request *v1.ServiceControlExecuteRequest,
) (*v1.ServiceControlExecuteResult, error) {
	if request == nil || !validServiceControlRef(request.GetTarget()) ||
		!validServiceControlAction(request.GetAction()) {
		return nil, invalidServiceControlRequest("invalid service execution request")
	}
	result, err := c.callServiceControl(ctx, &v1.ServiceControlRequest{
		Operation: &v1.ServiceControlRequest_Execute{Execute: request},
	})
	if err != nil {
		return nil, err
	}
	typed, ok := result.GetResult().(*v1.ServiceControlResult_Execute)
	if !ok || typed == nil || !validServiceControlExecution(typed.Execute, request, c.InstanceID()) {
		return nil, invalidServiceControlResult("invalid service execution result")
	}
	return typed.Execute, nil
}

func (c *Client) callServiceControl(
	ctx context.Context,
	request *v1.ServiceControlRequest,
) (*v1.ServiceControlResult, error) {
	// The dedicated operation makes older brokers reject this request before
	// unknown selectors could be discarded or interpreted as process actions.
	batch, err := c.Call(ctx, &v1.Request{
		Probe: "service.control", Operation: v1.Operation_OPERATION_SERVICE_CONTROL, ServiceControl: request,
	})
	if err != nil {
		var status *Error
		if errors.As(err, &status) && status.Code == v1.Code_INVALID_ARGUMENT &&
			status.Message == unknownOperationMessage {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support service control"}
		}
		return nil, err
	}
	if batch == nil || batch.GetServiceControl() == nil || batch.GetFilesystem() != nil ||
		batch.GetFilesystemObservation() != nil || len(batch.GetRecords()) != 0 || batch.GetNextCursor() != "" {
		return nil, invalidServiceControlResult("broker did not return a dedicated service-control result")
	}
	result := batch.GetServiceControl()
	if result.GetResult() == nil || proto.Size(batch) > serviceControlMaxResultBytes {
		return nil, invalidServiceControlResult("service-control result is missing or exceeds its byte limit")
	}
	return result, nil
}

func invalidServiceControlRequest(message string) error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}

func invalidServiceControlResult(message string) error {
	return &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: message}
}

func validServiceControlText(value string, maximum int) bool {
	if len(value) == 0 || len(value) > maximum || !utf8.ValidString(value) {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func validServiceControlSelector(manager, scope, unit string) bool {
	return validServiceControlText(manager, serviceControlMaxLabelBytes) &&
		validServiceControlText(scope, serviceControlMaxLabelBytes) &&
		validServiceControlText(unit, serviceControlMaxNameBytes) && !strings.ContainsAny(unit, "/")
}

func validServiceControlRef(reference *v1.ServiceControlRef) bool {
	return reference != nil && validServiceControlText(reference.GetInstanceId(), serviceControlMaxOpaqueBytes) &&
		validServiceControlText(reference.GetManagerGeneration(), serviceControlMaxOpaqueBytes) &&
		validServiceControlSelector(reference.GetManager(), reference.GetScope(), reference.GetUnit())
}

func validServiceControlAction(action v1.ServiceControlAction) bool {
	return serviceControlActionBit(action) != 0
}

func serviceControlActionBit(action v1.ServiceControlAction) uint8 {
	const (
		startBit uint8 = 1 << iota
		stopBit
		restartBit
		reloadBit
	)
	switch action {
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START:
		return startBit
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP:
		return stopBit
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART:
		return restartBit
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RELOAD:
		return reloadBit
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_UNSPECIFIED:
		return 0
	default:
		return 0
	}
}

func validServiceControlInspection(result *v1.ServiceControlInspectResult) bool {
	if result == nil || !validServiceControlRef(result.GetReference()) ||
		len(result.GetAllowedActions()) > serviceControlMaxActions {
		return false
	}
	if (result.ExecMainCode == nil) != (result.ExecMainStatus == nil) ||
		result.ExecMainCode != nil && result.GetExecMainCode() <= 0 ||
		result.GetMainProcessRowId() != "" && (result.GetMainPid() == 0 ||
			!validServiceControlText(result.GetMainProcessRowId(), serviceControlMaxOpaqueBytes)) {
		return false
	}
	if result.InvocationId != nil {
		id := result.GetInvocationId()
		if len(id) != 32 || id == "00000000000000000000000000000000" ||
			strings.IndexFunc(id, func(ch rune) bool {
				return (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f')
			}) >= 0 {
			return false
		}
	}
	var seen uint8
	for _, action := range result.GetAllowedActions() {
		bit := serviceControlActionBit(action)
		if bit == 0 || seen&bit != 0 {
			return false
		}
		seen |= bit
	}
	return true
}

func validServiceControlExecution(
	result *v1.ServiceControlExecuteResult,
	request *v1.ServiceControlExecuteRequest,
	instance string,
) bool {
	if result == nil || !proto.Equal(result.GetTarget(), request.GetTarget()) ||
		result.GetTarget().GetInstanceId() != instance || result.GetAction() != request.GetAction() ||
		result.GetSubmission() < v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_NOT_SUBMITTED ||
		result.GetSubmission() > v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN ||
		result.GetOutcome() < v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_SUCCEEDED ||
		result.GetOutcome() > v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN {
		return false
	}
	if !validServiceControlEvidence(result) {
		return false
	}
	if after := result.GetAfter(); after != nil {
		if !validServiceControlInspection(after) {
			return false
		}
		reference := after.GetReference()
		target := request.GetTarget()
		if reference.GetInstanceId() != instance || reference.GetManager() != target.GetManager() ||
			reference.GetScope() != target.GetScope() || reference.GetUnit() != target.GetUnit() ||
			reference.GetManagerGeneration() != target.GetManagerGeneration() {
			return false
		}
	}
	return validServiceControlRecovery(result)
}

func validServiceControlRecovery(result *v1.ServiceControlExecuteResult) bool {
	recovery := result.GetRecovery()
	if recovery == v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNSPECIFIED {
		return true
	}
	if result.GetAction() != v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART ||
		result.GetSubmission() != v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED {
		return false
	}
	switch recovery {
	case v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_RUNNING:
		return result.GetAfter().GetActiveState() == "active" && result.GetAfter().GetSubState() == "running"
	case v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_FAILED_AGAIN:
		return result.GetAfter().GetActiveState() == "failed"
	case v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_TIMED_OUT,
		v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNAVAILABLE:
		return true
	case v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNSPECIFIED:
	}
	return false
}

func validServiceControlEvidence(result *v1.ServiceControlExecuteResult) bool {
	switch result.GetSubmission() {
	case v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED:
		return validServiceControlJob(result.GetJob()) && validServiceControlSubmittedOutcome(result)
	case v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_NOT_SUBMITTED:
		return result.GetOutcome() == v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED &&
			result.GetJob() == "" && result.GetNativeResult() == ""
	case v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN:
		return result.GetOutcome() == v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN &&
			result.GetJob() == "" && result.GetNativeResult() == ""
	case v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNSPECIFIED:
		return false
	default:
		return false
	}
}

func validServiceControlSubmittedOutcome(result *v1.ServiceControlExecuteResult) bool {
	native := result.GetNativeResult()
	switch result.GetOutcome() {
	case v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_SUCCEEDED:
		return native == "done"
	case v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_CANCELED:
		return native == "canceled"
	case v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_TIMED_OUT:
		return native == "timeout"
	case v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED:
		return validServiceControlText(native, serviceControlMaxLabelBytes) &&
			native != "done" && native != "canceled" && native != "timeout"
	case v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN:
		return native == ""
	case v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNSPECIFIED:
		return false
	default:
		return false
	}
}

func validServiceControlJob(job string) bool {
	const (
		jobPrefix   = "/org/freedesktop/systemd1/job/"
		maxJobBytes = 64
		jobIDBits   = 32
	)
	if len(job) > maxJobBytes {
		return false
	}
	id, ok := strings.CutPrefix(job, jobPrefix)
	if !ok || id == "" || id[0] == '0' {
		return false
	}
	for _, character := range id {
		if character < '0' || character > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(id, 10, jobIDBits)
	return err == nil
}
