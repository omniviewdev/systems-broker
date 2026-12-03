package runtime

import (
	"context"
	"math"
	goruntime "runtime"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	processDetailRequestField protowire.Number = 19
	processDetailBatchField   protowire.Number = 18
	processDetailSource                        = "darwin.libproc"
	processDetailWorkers                       = 4
)

func validateProcessDetailDomain(request *v1.Request) error {
	detail := request.GetProcessDetail()
	if request.GetProbe() != processDetailID || detail == nil || request.GetFilesystem() != nil ||
		request.GetServiceControl() != nil || request.GetFilesystemObserve() != nil ||
		request.GetPackageManagement() != nil || hasTelemetrySelectors(request) ||
		len(request.ProtoReflect().GetUnknown()) != 0 || len(detail.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "process detail requires a dedicated unary request")
	}
	ref := detail.GetRef()
	if ref.GetHostId() == "" || ref.GetBootId() == "" || ref.GetNamespace() == "" || ref.GetPid() == 0 ||
		ref.GetPid() > math.MaxInt32 || ref.GetStartToken() == 0 || !validProcessRef(ref) ||
		len(ref.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "complete process lifetime reference required")
	}
	return nil
}

func hasProcessDetailBatch(batch *v1.Batch) bool {
	return batch != nil && (batch.GetProcessDetail() != nil ||
		opaqueDomainField(batch.ProtoReflect().GetUnknown(), processDetailBatchField))
}

// Process detail has no polling group and never enters a snapshot or journal.
func (r *Runtime) handleProcessDetail(
	ctx context.Context, ref *v1.ProcessRef, emit func(*v1.Batch) error,
) error {
	if !r.opts.AllowProcessDetail {
		return extension.Status(v1.Code_POLICY_DENIED, "process detail disabled by server policy")
	}
	if err := r.acquireNativeWork(r.detailWorkers, "process detail concurrency limit"); err != nil {
		return err
	}
	defer func() {
		<-r.detailWorkers
		r.wg.Done()
	}()

	readCtx, cancel := context.WithTimeout(ctx, r.opts.CollectionTimeout)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	start := time.Now().UnixNano()
	detail, err := portable.ProcessDetail(readCtx, ref)
	if err != nil {
		return err
	}
	if err = readCtx.Err(); err != nil {
		return err
	}
	end := time.Now().UnixNano()
	identity := detail.GetRef()
	return emit(&v1.Batch{
		InstanceId: r.instance, ProcessDetail: detail,
		CollectionStartUnixNano: start, CollectionEndUnixNano: end,
		Metadata: &v1.Metadata{
			HostId: identity.GetHostId(), BootId: identity.GetBootId(), Namespace: identity.GetNamespace(),
			Source: processDetailSource, ObservedUnixNano: end,
			Partial: detail.GetExecutableStatus() != v1.Code_OK || detail.GetVirtualStatus() != v1.Code_OK ||
				detail.GetRusageStatus() != v1.Code_OK || detail.GetCpuStatus() != v1.Code_OK,
		},
	})
}

func processDetailCapability(allowed bool) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id: processDetailID, Version: builtinProbeVersion, Domain: "process",
			Description: "Native detail for one verified process lifetime", Mode: "unary",
			Operations: []v1.Operation{v1.Operation_OPERATION_PROCESS_DETAIL}, Platforms: []string{"darwin"},
			Sensitivity: "native executable path and cumulative process measurements",
		},
		Status:      v1.CapabilityStatus_CAP_POLICY_DENIED,
		Reason:      "Process detail disabled by server policy",
		Remediation: "Start broker with --allow-process-detail after explicit authorization",
	}
	if allowed {
		capability.Remediation = ""
		if goruntime.GOOS == "darwin" {
			capability.Status = v1.CapabilityStatus_AVAILABLE
			capability.Reason = "Native process identity and permissions are still checked"
		} else {
			capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
			capability.Reason = "Native process details require Darwin"
		}
	}
	return capability
}
