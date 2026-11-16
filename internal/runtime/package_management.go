package runtime

import (
	"context"

	"google.golang.org/protobuf/encoding/protowire"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/packagecontrol"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	packagepolicy "github.com/omniviewdev/systems-broker/pkg/packagecontrol"
)

// Reserve the typed Batch wrapper and future bounded transport envelope before
// catalogue refresh or owner admission. Management never enters runtime history.
const (
	packageManagementEnvelopeBytes                  = 256
	packageManagementRequestField  protowire.Number = 18
	packageManagementBatchField    protowire.Number = 17
)

func validatePackageManagementPolicy(options *Options) error {
	if err := packagepolicy.ValidatePolicy(options.PackageManagement); err != nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid package management launch policy")
	}
	return nil
}

func validatePackageManagementDomain(request *v1.Request) error {
	if request.GetProbe() != packageManagementID || request.GetPackageManagement() == nil ||
		request.GetFilesystem() != nil || request.GetServiceControl() != nil ||
		request.GetFilesystemObserve() != nil || hasTelemetrySelectors(request) ||
		len(request.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package management contains incompatible domains or selectors",
		)
	}
	return packagecontrol.ValidateRequest(request.GetPackageManagement())
}

func (r *Runtime) handlePackageManagement(
	ctx context.Context,
	request *v1.PackageManagementRequest,
	emit func(*v1.Batch) error,
) error {
	budget := extension.ResponseBudget(ctx)
	if budget == 0 || budget > maxBatchBytes {
		budget = maxBatchBytes
	}
	if budget <= packageManagementEnvelopeBytes {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"connection response capacity is too small for package management",
		)
	}
	result, err := r.packageManagement.Handle(ctx, request, budget-packageManagementEnvelopeBytes)
	if err != nil {
		return err
	}
	if result == nil {
		return extension.Status(v1.Code_INTERNAL, "package management omitted its typed result")
	}
	// Durable owner identity, not a transient telemetry instance, binds results.
	return emit(&v1.Batch{PackageManagement: result})
}

func hasPackageManagementBatch(batch *v1.Batch) bool {
	if batch == nil {
		return false
	}
	return batch.GetPackageManagement() != nil ||
		opaqueManagementField(batch.ProtoReflect().GetUnknown(), packageManagementBatchField)
}

// Known management tags cannot hide in opaque protobuf bytes and then enter
// telemetry history when a probe's envelope is copied. Genuine future fields
// remain compatible; malformed opaque wire data fails closed.
func opaqueManagementField(raw []byte, management protowire.Number) bool {
	for len(raw) != 0 {
		number, _, consumed := protowire.ConsumeField(raw)
		if consumed < 0 || number == management {
			return true
		}
		raw = raw[consumed:]
	}
	return false
}
