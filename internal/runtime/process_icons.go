package runtime

import (
	"context"
	goruntime "runtime"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func hasProcessIconsBatch(batch *v1.Batch) bool {
	return batch != nil && (batch.GetProcessIcons() != nil ||
		opaqueDomainField(batch.ProtoReflect().GetUnknown(), processicon.BatchField))
}

func (r *Runtime) handleProcessIcons(
	ctx context.Context,
	request *v1.ProcessIconsRequest,
	emit func(*v1.Batch) error,
) error {
	budget := processicon.MaxResponseBytes
	if transport := extension.ResponseBudget(ctx); transport > 0 {
		budget = min(budget, transport)
	}
	result := &v1.ProcessIconsResult{}
	batch := &v1.Batch{InstanceId: r.instance, ProcessIcons: result}
	if proto.Size(batch) > budget {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "process icon envelope exceeds frame budget")
	}
	now := time.Now()
	var total int
	for _, key := range request.GetKeys() {
		png := r.processIcons.Asset(now, key)
		if len(png) == 0 || total+len(png) > processicon.MaxBatchBytes {
			continue
		}
		result.Icons = append(result.Icons, &v1.ProcessIcon{Key: key, Png: png})
		if proto.Size(batch) > budget {
			last := len(result.GetIcons()) - 1
			result.Icons[last] = nil
			result.Icons = result.GetIcons()[:last]
			continue
		}
		total += len(png)
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	return emit(batch)
}

func processIconsCapability(allowed bool) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id: processicon.Probe, Version: builtinProbeVersion, Domain: domainProcess, Mode: modeUnary,
			Description: "Bounded native application artwork keyed by an observed process watch",
			Operations:  []v1.Operation{v1.Operation_OPERATION_PROCESS_ICONS}, Platforms: []string{osDarwin},
			Sensitivity: "native application art; no executable or icon paths",
		},
		Status:      v1.CapabilityStatus_CAP_POLICY_DENIED,
		Reason:      "Process icons disabled by server policy",
		Remediation: "Start broker with --allow-process-icons after explicit authorization",
	}
	if allowed {
		capability.Remediation = ""
		if goruntime.GOOS == osDarwin {
			capability.Status = v1.CapabilityStatus_AVAILABLE
			capability.Reason = "Native image and user identity are still checked"
		} else {
			capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
			capability.Reason = "Native process icons require Darwin"
		}
	}
	return capability
}
