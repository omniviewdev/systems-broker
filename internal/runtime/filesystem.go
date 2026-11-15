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

func (r *Runtime) handleFilesystemObserve(
	ctx context.Context,
	request *v1.FilesystemObserveRequest,
	emit func(*v1.Batch) error,
) error {
	budget := extension.ResponseBudget(ctx)
	if budget == 0 || budget > maxBatchBytes {
		budget = maxBatchBytes
	}
	if budget <= filesystemEnvelopeBytes {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"connection response budget is too small for filesystem observations",
		)
	}
	return r.filesystem.Observe(ctx, request, budget-filesystemEnvelopeBytes, func(batch *v1.Batch) error {
		return r.emitFilesystemObservation(batch, emit)
	})
}

func (r *Runtime) emitFilesystemObservation(batch *v1.Batch, emit func(*v1.Batch) error) error {
	if batch.GetFilesystemObservation() == nil || batch.GetSourceGeneration() == "" || batch.GetSequence() == 0 ||
		batch.GetInstanceId() != "" || batch.GetMetadata() != nil || len(batch.GetRecords()) != 0 ||
		batch.GetNextCursor() != "" || batch.GetKind() != v1.EventKind_SNAPSHOT_START ||
		batch.GetSyncState() != v1.SyncState_SYNCHRONIZED || batch.GetLost() != 0 ||
		batch.GetCollectionStartUnixNano() != 0 || batch.GetCollectionEndUnixNano() != 0 ||
		batch.GetIntervalMs() != 0 || batch.GetSourceType() != "" || batch.GetFilesystem() != nil ||
		batch.GetServiceControl() != nil || len(batch.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(v1.Code_INTERNAL, "filesystem observation emitted an incompatible envelope")
	}
	return emit(&v1.Batch{
		InstanceId: r.instance, SourceGeneration: batch.GetSourceGeneration(), Sequence: batch.GetSequence(),
		FilesystemObservation: batch.GetFilesystemObservation(),
	})
}
