package client

import (
	"context"
	"errors"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
)

// ProcessInventory reads exactly one section for a verified process lifetime.
// The target must explicitly grant inventory. It is never inferred from process
// detail or control authority. A partial result may omit rows and has no cursor.
func (c *Client) ProcessInventory(
	ctx context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection,
) (*v1.Batch, error) {
	if !processinventory.ValidRef(ref) || !processinventory.ValidSection(section) {
		return nil, invalidProcessInventoryRequest("process inventory requires one section and a complete lifetime")
	}
	batch, err := c.wire.Call(ctx, &v1.Request{
		Probe: processinventory.Probe, Operation: v1.Operation_OPERATION_PROCESS_INVENTORY,
		ProcessInventory: &v1.ProcessInventoryRequest{Ref: ref, Section: section},
	})
	if err != nil {
		if status, ok := errors.AsType[*Error](err); ok && status.Code == v1.Code_INVALID_ARGUMENT &&
			status.Message == unknownOperationMessage {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support process inventory"}
		}
		return nil, classifyResponseError(err)
	}
	if !validProcessObservationEnvelope(batch, c.InstanceID(), ref, processinventory.Source) ||
		!proto.Equal(batch.GetProcessInventory().GetRef(), ref) ||
		batch.GetMetadata().GetPartial() != (batch.GetProcessInventory().GetTruncated() || batch.GetProcessInventory().GetSkipped() != 0) {
		return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid process inventory response"}
	}
	return batch, nil
}

func invalidProcessInventoryRequest(message string) error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}
