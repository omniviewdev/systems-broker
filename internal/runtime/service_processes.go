package runtime

import (
	"context"
	goruntime "runtime"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/services"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	serviceProcessesWorkers = 2
	serviceProcessesTimeout = 3 * time.Second
)

func hasServiceProcessesBatch(batch *v1.Batch) bool {
	return batch != nil && (batch.GetServiceProcesses() != nil ||
		opaqueDomainField(batch.ProtoReflect().GetUnknown(), serviceprocesses.BatchField))
}

func (r *Runtime) handleServiceProcesses(
	ctx context.Context, req *v1.ServiceProcessesRequest, emit func(*v1.Batch) error,
) error {
	if !r.opts.AllowServiceProcesses {
		return extension.Status(v1.Code_POLICY_DENIED, "service process membership disabled by server policy")
	}
	if err := r.acquireNativeWork(
		r.serviceProcessesWorkers,
		"service process membership concurrency limit",
	); err != nil {
		return err
	}
	defer func() {
		<-r.serviceProcessesWorkers
		r.wg.Done()
	}()

	readCtx, cancel := context.WithTimeout(ctx, min(r.opts.CollectionTimeout, serviceProcessesTimeout))
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	out, err := services.ServiceProcesses(readCtx, req)
	if err != nil {
		return err
	}
	if err = readCtx.Err(); err != nil {
		return err
	}
	batch := &v1.Batch{InstanceId: r.instance, ServiceProcesses: out}
	if proto.Size(batch) > serviceprocesses.MaxResponseBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "service process snapshot exceeds byte limit")
	}
	return emit(batch)
}

func serviceProcessesCapability(allowed bool) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id:          serviceprocesses.Probe,
			Version:     builtinProbeVersion,
			Domain:      "service",
			Description: "Native process membership for one selected service",
			Mode:        modeUnary,
			Operations: []v1.Operation{
				v1.Operation_OPERATION_SERVICE_PROCESSES,
			},
			Platforms:   []string{osDarwin, osLinux},
			Sensitivity: "selected service's process lifetimes and resource measurements",
		},
		Status:      v1.CapabilityStatus_CAP_POLICY_DENIED,
		Reason:      "Service process membership disabled by server policy",
		Remediation: "Start broker with --allow-service-processes after explicit authorization",
	}
	if allowed {
		capability.Remediation = ""
		if goruntime.GOOS == osDarwin || goruntime.GOOS == osLinux {
			capability.Status = v1.CapabilityStatus_CAP_NOT_ASSESSED
			capability.Reason = "Native identity and visibility are checked for the selected service"
		} else {
			capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
			capability.Reason = "Service process membership requires systemd with cgroup v2 or launchd"
		}
	}
	return capability
}
