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
	processInventoryRequestField protowire.Number = 20
	processInventoryBatchField   protowire.Number = 19
	processInventoryWorkers                       = 2
)

func validateProcessInventoryDomain(q *v1.Request) error {
	inventory := q.GetProcessInventory()
	if q.GetProbe() != processinventory.Probe || inventory == nil ||
		!processinventory.ValidSection(inventory.GetSection()) ||
		q.GetFilesystem() != nil ||
		q.GetServiceControl() != nil ||
		q.GetFilesystemObserve() != nil ||
		q.GetPackageManagement() != nil ||
		q.GetProcessDetail() != nil ||
		hasTelemetrySelectors(q) ||
		len(q.ProtoReflect().GetUnknown()) != 0 ||
		len(inventory.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "process inventory requires one dedicated unary section")
	}
	if !processinventory.ValidRef(inventory.GetRef()) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "complete process lifetime reference required")
	}
	return nil
}

func hasProcessInventoryBatch(batch *v1.Batch) bool {
	return batch != nil && (batch.GetProcessInventory() != nil ||
		opaqueDomainField(batch.ProtoReflect().GetUnknown(), processInventoryBatchField))
}

func (r *Runtime) handleProcessInventory(
	ctx context.Context, request *v1.ProcessInventoryRequest, emit func(*v1.Batch) error,
) error {
	if !r.opts.AllowProcessInventory {
		return extension.Status(v1.Code_POLICY_DENIED, "process inventory disabled by server policy")
	}
	if err := r.acquireNativeWork(r.inventoryWorkers, "process inventory concurrency limit"); err != nil {
		return err
	}
	defer func() {
		<-r.inventoryWorkers
		r.wg.Done()
	}()

	readCtx, cancel := context.WithTimeout(ctx, r.opts.CollectionTimeout)
	defer cancel()
	defer context.AfterFunc(r.ctx, cancel)()
	start := time.Now().UnixNano()
	ref, section := request.GetRef(), request.GetSection()
	inventory, err := portable.ProcessInventory(readCtx, ref, section, processinventory.MaxRows)
	if err != nil {
		return err
	}
	if !proto.Equal(inventory.GetRef(), ref) || !processinventory.MatchesSection(inventory, section) {
		return extension.Status(v1.Code_INTERNAL, "invalid native process inventory result")
	}
	end := time.Now().UnixNano()
	batch := &v1.Batch{
		InstanceId: r.instance, ProcessInventory: inventory,
		CollectionStartUnixNano: start, CollectionEndUnixNano: end,
		Metadata: &v1.Metadata{
			HostId: ref.GetHostId(), BootId: ref.GetBootId(), Namespace: ref.GetNamespace(),
			Source: processinventory.SourceForNamespace(ref.GetNamespace()), ObservedUnixNano: end,
			Partial: inventory.GetTruncated() || inventory.GetSkipped() != 0,
		},
	}
	budget := processinventory.MaxResponseBytes
	if transport := extension.ResponseBudget(ctx); transport > 0 {
		budget = min(budget, transport)
	}
	if !fitProcessInventory(batch, budget) {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "process inventory envelope exceeds frame budget")
	}
	if errErr := readCtx.Err(); errErr != nil {
		return errErr
	}
	return emit(batch)
}

// Keep a native-order prefix without dropping rows solely because a negotiated
// frame is smaller than the domain ceiling. Count the nested length prefix too.
func fitProcessInventory(batch *v1.Batch, budget int) bool {
	if proto.Size(batch) <= budget {
		return true
	}
	inventory := batch.GetProcessInventory()
	batch.Metadata.Partial, inventory.Truncated = true, true
	files, connections, threads := inventory.GetFiles(), inventory.GetConnections(), inventory.GetThreads()
	inventory.Files, inventory.Connections, inventory.Threads = nil, nil, nil
	body := proto.Size(inventory)
	rest := proto.Size(batch) - protowire.SizeBytes(body)
	if rest+protowire.SizeBytes(body) > budget {
		return false
	}
	room := budget - rest
	switch inventory.GetSection() {
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES:
		inventory.Files = inventoryPrefix(files, body, room)
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS:
		inventory.Connections = inventoryPrefix(connections, body, room)
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS:
		inventory.Threads = inventoryPrefix(threads, body, room)
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED:
	}
	return true
}

func inventoryPrefix[T proto.Message](rows []T, body, room int) []T {
	const rowTagSize = 1 // The three row lists use tags 3, 4 and 5.
	for i, row := range rows {
		body += rowTagSize + protowire.SizeBytes(proto.Size(row))
		if protowire.SizeBytes(body) > room {
			return rows[:i:i]
		}
	}
	return rows
}

func processInventoryCapability(allowed bool) *v1.Capability {
	files := v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
	connections := v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS
	operations := []*v1.OperationCapabilityDeclaration{
		processInventoryDeclaration("process.files", files),
		processInventoryDeclaration("process.connections", connections),
		processInventoryDeclaration("process.threads", v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS),
	}
	if goruntime.GOOS == osLinux {
		// Device numbers, anonymous inode classes and TUN interfaces of open files.
		operations = append(operations, processInventoryDeclaration("process.fd-devices", files))
	}
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id:          processinventory.Probe,
			Version:     builtinProbeVersion,
			Domain:      domainProcess,
			Description: "Open files, connections or threads of one verified process lifetime",
			Mode:        modeUnary,
			Operations: []v1.Operation{
				v1.Operation_OPERATION_PROCESS_INVENTORY,
			},
			Platforms:             []string{osDarwin, osLinux},
			Sensitivity:           "open file paths, socket endpoints and native thread information",
			OperationCapabilities: operations,
		},
		Status:      v1.CapabilityStatus_CAP_POLICY_DENIED,
		Reason:      "Process inventory disabled by server policy",
		Remediation: "Start broker with --allow-process-inventory after explicit authorization",
	}
	if allowed {
		capability.Remediation = ""
		if goruntime.GOOS == osDarwin || goruntime.GOOS == osLinux {
			capability.Status = v1.CapabilityStatus_AVAILABLE
			capability.Reason = "Native process identity and permissions are still checked"
		} else {
			capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
			capability.Reason = "Native process inventory requires Darwin or Linux"
		}
	}
	return capability
}

func processInventoryDeclaration(id string, section v1.ProcessInventorySection) *v1.OperationCapabilityDeclaration {
	return &v1.OperationCapabilityDeclaration{
		Id: id, Operation: v1.Operation_OPERATION_PROCESS_INVENTORY, ProcessInventorySection: section,
		Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_SELECTED_PROCESS,
		Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
	}
}
