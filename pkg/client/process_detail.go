package client

import (
	"context"
	"errors"
	"math"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const processDetailExecutableMaxBytes = 4096

// ProcessDetail reads one verified Darwin process lifetime with independent broker opt-in.
// The unary Batch contains ProcessDetail and broker observation clocks, never records or replay state.
func (c *Client) ProcessDetail(ctx context.Context, ref *v1.ProcessRef) (*v1.Batch, error) {
	if ref.GetHostId() == "" || ref.GetBootId() == "" || ref.GetNamespace() == "" || ref.GetPid() == 0 ||
		ref.GetPid() > math.MaxInt32 || ref.GetStartToken() == 0 {
		return nil, invalidProcessDetailRequest("complete process lifetime reference required")
	}
	batch, err := c.wire.Call(ctx, &v1.Request{
		Probe: "process-detail", Operation: v1.Operation_OPERATION_PROCESS_DETAIL,
		ProcessDetail: &v1.ProcessDetailRequest{Ref: ref},
	})
	if err != nil {
		if status, ok := errors.AsType[*Error](err); ok && status.Code == v1.Code_INVALID_ARGUMENT &&
			status.Message == unknownOperationMessage {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support process detail"}
		}
		return nil, classifyResponseError(err)
	}
	if !validProcessDetailResponse(batch, c.InstanceID(), ref) {
		return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid process detail response"}
	}
	return batch, nil
}

func invalidProcessDetailRequest(message string) error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}

func validProcessDetailResponse(batch *v1.Batch, instance string, ref *v1.ProcessRef) bool {
	if !validProcessObservationEnvelope(batch, instance, ref, "darwin.libproc") {
		return false
	}
	detail := batch.GetProcessDetail()
	if !proto.Equal(detail.GetRef(), ref) {
		return false
	}
	if path := detail.GetExecutable(); detail.Executable != nil && (path == "" || len(path) > processDetailExecutableMaxBytes) {
		return false
	}
	if detail.PageFaults != nil && detail.GetVirtualStatus() != v1.Code_OK ||
		(detail.PageIns != nil || detail.IdleWakeups != nil || detail.InterruptWakeups != nil) && detail.GetRusageStatus() != v1.Code_OK {
		return false
	}
	return processDetailPresence(detail.GetExecutableStatus(), detail.Executable != nil) &&
		processDetailPresence(detail.GetVirtualStatus(), detail.VirtualBytes != nil) &&
		processDetailPresence(detail.GetCpuStatus(), detail.CpuUserNs != nil, detail.CpuSystemNs != nil) &&
		processDetailPresence(detail.GetRusageStatus(), detail.RssBytes != nil, detail.PhysicalFootprintBytes != nil,
			detail.DiskReadBytes != nil, detail.DiskWriteBytes != nil)
}

func validProcessObservationEnvelope(batch *v1.Batch, instance string, ref *v1.ProcessRef, source string) bool {
	if batch.GetInstanceId() != instance || batch.GetKind() != v1.EventKind_SNAPSHOT_START ||
		batch.GetSyncState() != v1.SyncState_SYNCHRONIZED || len(batch.GetRecords()) != 0 ||
		batch.GetNextCursor() != "" || batch.GetSequence() != 0 || batch.GetSourceGeneration() != "" ||
		batch.GetSourceType() != "" || batch.GetIntervalMs() != 0 || batch.GetLost() != 0 {
		return false
	}
	metadata := batch.GetMetadata()
	if metadata == nil || metadata.GetHostId() != ref.GetHostId() ||
		metadata.GetBootId() != ref.GetBootId() || metadata.GetNamespace() != ref.GetNamespace() ||
		metadata.GetSource() != source || metadata.EnumerationComplete != nil {
		return false
	}
	start, end := batch.GetCollectionStartUnixNano(), batch.GetCollectionEndUnixNano()
	observed := metadata.GetObservedUnixNano()
	return start > 0 && end > 0 && observed >= min(start, end) && observed <= max(start, end)
}

func processDetailPresence(code v1.Code, present ...bool) bool {
	switch code {
	case v1.Code_OK, v1.Code_PERMISSION_DENIED, v1.Code_UNSUPPORTED, v1.Code_INTERNAL:
		for _, field := range present {
			if field != (code == v1.Code_OK) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
