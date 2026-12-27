package client

import (
	"context"
	"errors"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
)

// ServiceProcesses reads one granted native service's current process membership.
// It does not start a process watch or authorize process inspection or control.
func (c *Client) ServiceProcesses(
	ctx context.Context,
	req *v1.ServiceProcessesRequest,
) (*v1.ServiceProcessesSnapshot, error) {
	if !serviceprocesses.ValidSelector(req) {
		return nil, invalidServiceProcessesRequest("service processes require one exact native service")
	}
	batch, err := c.wire.Call(ctx, &v1.Request{
		Probe: serviceprocesses.Probe, Operation: v1.Operation_OPERATION_SERVICE_PROCESSES, ServiceProcesses: req,
	})
	if err != nil {
		if status, ok := errors.AsType[*Error](err); ok && status.Code == v1.Code_INVALID_ARGUMENT &&
			status.Message == unknownOperationMessage {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support service processes"}
		}
		return nil, classifyResponseError(err)
	}
	if batch.GetInstanceId() != c.InstanceID() {
		return nil, &Error{
			Code:    v1.Code_INCOMPATIBLE_VERSION,
			Message: "service process response came from another broker instance",
		}
	}
	return batch.GetServiceProcesses(), nil
}

// ValidServiceProcessesRequest verifies the exact native service selector. It does not grant access.
func ValidServiceProcessesRequest(req *v1.ServiceProcessesRequest) bool {
	return serviceprocesses.ValidSelector(req)
}

// ValidServiceProcessesSnapshot verifies membership shape, row identities, and the
// exact selector for applications that carry the snapshot over a separate trusted transport.
func ValidServiceProcessesSnapshot(req *v1.ServiceProcessesRequest, snapshot *v1.ServiceProcessesSnapshot) bool {
	return serviceprocesses.ValidSnapshot(req, snapshot)
}

func invalidServiceProcessesRequest(message string) error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}
