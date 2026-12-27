package client

import (
	"context"
	"errors"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
)

const processDetailExecutableMaxBytes = 4096

// ProcessDetail reads one verified process lifetime with independent broker opt-in.
// The unary Batch contains ProcessDetail and broker observation clocks, never records or replay state.
func (c *Client) ProcessDetail(ctx context.Context, ref *v1.ProcessRef) (*v1.Batch, error) {
	if !processinventory.ValidRef(ref) {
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
	if !validProcessObservationEnvelope(batch, instance, ref) {
		return false
	}
	detail := batch.GetProcessDetail()
	if !proto.Equal(detail.GetRef(), ref) ||
		batch.GetMetadata().GetPartial() != processinventory.DetailPartial(detail) {
		return false
	}
	if path := detail.GetExecutable(); detail.Executable != nil &&
		(path == "" || len(path) > processDetailExecutableMaxBytes) {
		return false
	}
	virtual := detail.VirtualBytes != nil
	rss := detail.RssBytes != nil
	footprint := detail.PhysicalFootprintBytes != nil
	ioStatus := detail.GetRusageStatus()
	read, write := detail.DiskReadBytes != nil, detail.DiskWriteBytes != nil
	extraUsage := detail.PageIns != nil || detail.IdleWakeups != nil || detail.InterruptWakeups != nil
	if !processDetailPresence(detail.GetExecutableStatus(), detail.Executable != nil) ||
		!processDetailPresence(detail.GetCpuStatus(), detail.CpuUserNs != nil, detail.CpuSystemNs != nil) ||
		detail.PageFaults != nil && detail.GetVirtualStatus() != v1.Code_OK {
		return false
	}
	if processinventory.IsLinuxNamespace(ref.GetNamespace()) {
		// A broker that predates namespace detail omits it entirely.
		namespaces := detail.GetNamespaces() == nil ||
			processinventory.ValidNamespaceDetail(detail.GetNamespaces(), ref.GetPid())
		return !footprint && !extraUsage && namespaces && validLinuxMemoryDetail(detail) &&
			processDetailPresence(detail.GetVirtualStatus(), virtual, rss) &&
			processDetailPresence(ioStatus, read, write)
	}
	return detail.SmapsStatus == nil && detail.PssBytes == nil && detail.PrivateResidentBytes == nil &&
		detail.GetCgroup() == nil && detail.GetNamespaces() == nil &&
		processDetailPresence(detail.GetVirtualStatus(), virtual) &&
		(!extraUsage || ioStatus == v1.Code_OK) && processDetailPresence(ioStatus, rss, footprint, read, write)
}

func validLinuxMemoryDetail(detail *v1.ProcessDetail) bool {
	pss, private := detail.PssBytes != nil, detail.PrivateResidentBytes != nil
	if detail.SmapsStatus == nil && (pss || private) ||
		detail.SmapsStatus != nil && !processDetailPresence(detail.GetSmapsStatus(), pss, private) {
		return false
	}
	group := detail.GetCgroup()
	if group == nil {
		return true
	}
	memory, cpu := group.GetMemoryVersion(), group.GetCpuVersion()
	maximum, quota := group.MemoryMaxBytes != nil, group.CpuQuotaUs != nil
	return validCgroupVersion(memory) && validCgroupVersion(cpu) &&
		(memory != "" || group.GetMemoryCurrentStatus() != v1.Code_OK && group.GetMemoryMaxStatus() != v1.Code_OK) &&
		(cpu != "" || group.GetCpuStatus() != v1.Code_OK) &&
		(!maximum || !group.GetMemoryUnlimited()) && (!quota || !group.GetCpuUnlimited()) &&
		(!quota || group.GetCpuQuotaUs() > 0) && (group.CpuPeriodUs == nil || group.GetCpuPeriodUs() > 0) &&
		processDetailPresence(group.GetMemoryCurrentStatus(), group.MemoryCurrentBytes != nil) &&
		processDetailPresence(group.GetMemoryMaxStatus(), maximum || group.GetMemoryUnlimited()) &&
		processDetailPresence(group.GetCpuStatus(), quota || group.GetCpuUnlimited(), group.CpuPeriodUs != nil)
}

func validCgroupVersion(version string) bool {
	return version == "" || version == "v1" || version == "v2"
}

func validProcessObservationEnvelope(batch *v1.Batch, instance string, ref *v1.ProcessRef) bool {
	if batch.GetInstanceId() != instance || batch.GetKind() != v1.EventKind_SNAPSHOT_START ||
		batch.GetSyncState() != v1.SyncState_SYNCHRONIZED || len(batch.GetRecords()) != 0 ||
		batch.GetNextCursor() != "" || batch.GetSequence() != 0 || batch.GetSourceGeneration() != "" ||
		batch.GetSourceType() != "" || batch.GetIntervalMs() != 0 || batch.GetLost() != 0 {
		return false
	}
	metadata := batch.GetMetadata()
	source := processinventory.SourceForNamespace(ref.GetNamespace())
	if metadata == nil || metadata.GetHostId() != ref.GetHostId() ||
		metadata.GetBootId() != ref.GetBootId() || metadata.GetNamespace() != ref.GetNamespace() ||
		source == "" || metadata.GetSource() != source || metadata.EnumerationComplete != nil {
		return false
	}
	start, end := batch.GetCollectionStartUnixNano(), batch.GetCollectionEndUnixNano()
	observed := metadata.GetObservedUnixNano()
	return start > 0 && end > 0 && observed >= min(start, end) && observed <= max(start, end)
}

func processDetailPresence(code v1.Code, present ...bool) bool {
	if code != v1.Code_OK && code != v1.Code_PERMISSION_DENIED && code != v1.Code_UNSUPPORTED &&
		code != v1.Code_INTERNAL {
		return false
	}
	for _, field := range present {
		if field != (code == v1.Code_OK) {
			return false
		}
	}
	return true
}
