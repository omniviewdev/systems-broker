package runtime

import (
	"context"
	goruntime "runtime"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	processDetailRequestField protowire.Number = 19
	processDetailBatchField   protowire.Number = 18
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
	if !processinventory.ValidRef(detail.GetRef()) {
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
	start := time.Now()
	detail, err := portable.ProcessDetail(readCtx, ref)
	if err != nil {
		return err
	}
	if !proto.Equal(detail.GetRef(), ref) {
		return extension.Status(v1.Code_INTERNAL, "invalid native process detail result")
	}
	if err = readCtx.Err(); err != nil {
		return err
	}
	end := time.Now()
	identity := detail.GetRef()
	batch := &v1.Batch{
		InstanceId: r.instance, ProcessDetail: detail,
		Metadata: &v1.Metadata{
			HostId: identity.GetHostId(), BootId: identity.GetBootId(), Namespace: identity.GetNamespace(),
			Source: processinventory.SourceForNamespace(identity.GetNamespace()), ObservedUnixNano: end.UnixNano(),
			Partial: processinventory.DetailPartial(detail),
		},
	}
	r.stampCapture(batch, start, end)
	return emit(batch)
}

func processDetailCapability(allowed bool) *v1.Capability {
	operations := []*v1.OperationCapabilityDeclaration{processDetailDeclaration("process.overview")}
	if goruntime.GOOS == osLinux {
		operations = append(operations, processDetailDeclaration("process.group-counters"),
			processDetailDeclaration("process.namespaces"))
	}
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id: processDetailID, Version: builtinProbeVersion, Domain: domainProcess,
			Description: "Native detail for one verified process lifetime", Mode: modeUnary,
			Operations: []v1.Operation{v1.Operation_OPERATION_PROCESS_DETAIL}, Platforms: []string{osDarwin, osLinux},
			Sensitivity:           "native executable path and cumulative process measurements",
			OperationCapabilities: operations,
		},
		Status:      v1.CapabilityStatus_CAP_POLICY_DENIED,
		Reason:      "Process detail disabled by server policy",
		Remediation: "Start broker with --allow-process-detail after explicit authorization",
	}
	if allowed {
		capability.Remediation = ""
		if goruntime.GOOS == osDarwin || goruntime.GOOS == osLinux {
			capability.Status = v1.CapabilityStatus_AVAILABLE
			capability.Reason = "Native process identity and permissions are still checked"
		} else {
			capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
			capability.Reason = "Native process details require Darwin or Linux"
		}
	}
	return capability
}

func processDetailDeclaration(id string) *v1.OperationCapabilityDeclaration {
	return &v1.OperationCapabilityDeclaration{
		Id: id, Operation: v1.Operation_OPERATION_PROCESS_DETAIL,
		Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_SELECTED_PROCESS,
		Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
	}
}
