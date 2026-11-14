package runtime

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Reserve the instance ID, protobuf wrapper lengths, and future bounded envelope
// metadata before the service admits native control work or builds its result.
const serviceControlEnvelopeBytes = 256

func (r *Runtime) handleServiceControl(
	ctx context.Context,
	request *v1.ServiceControlRequest,
	emit func(*v1.Batch) error,
) error {
	budget := extension.ResponseBudget(ctx)
	if budget == 0 || budget > maxBatchBytes {
		budget = maxBatchBytes
	}
	if budget <= serviceControlEnvelopeBytes {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"connection response budget is too small for service control results",
		)
	}
	return r.serviceControl.Handle(
		ctx,
		request,
		budget-serviceControlEnvelopeBytes,
		func(result *v1.ServiceControlResult) error {
			if result == nil {
				return extension.Status(v1.Code_INTERNAL, "service control operation omitted its typed result")
			}
			return emit(&v1.Batch{InstanceId: r.instance, ServiceControl: result})
		},
	)
}
