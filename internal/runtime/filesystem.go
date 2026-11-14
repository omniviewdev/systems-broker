package runtime

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Reserve the instance ID, protobuf wrapper lengths, and future bounded envelope
// metadata before the filesystem service admits directory entries or file bytes.
const filesystemEnvelopeBytes = 256

func (r *Runtime) handleFilesystem(
	ctx context.Context,
	request *v1.FilesystemRequest,
	emit func(*v1.Batch) error,
) error {
	budget := extension.ResponseBudget(ctx)
	if budget == 0 || budget > maxBatchBytes {
		budget = maxBatchBytes
	}
	if budget <= filesystemEnvelopeBytes {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"connection response budget is too small for filesystem results",
		)
	}
	return r.filesystem.Handle(ctx, request, budget-filesystemEnvelopeBytes, func(result *v1.FilesystemResult) error {
		if result == nil {
			return extension.Status(v1.Code_INTERNAL, "filesystem operation omitted its typed result")
		}
		return emit(&v1.Batch{InstanceId: r.instance, Filesystem: result})
	})
}
