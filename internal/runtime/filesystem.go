package runtime

import (
	"context"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Reserve the instance ID, protobuf wrapper lengths, and future bounded envelope
// metadata before the filesystem service admits directory entries or file bytes.
const (
	filesystemEnvelopeBytes                    = 256
	filesystemObservationVersionInvalidation   = 1
	filesystemObservationVersionReconciliation = 2
)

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
		observation := batch.GetFilesystemObservation()
		if observation.GetContractVersion() != request.GetContractVersion() ||
			!proto.Equal(observation.GetTarget(), request.GetTarget()) {
			return extension.Status(v1.Code_INTERNAL, "filesystem observation changed its requested selection")
		}
		return r.emitFilesystemObservation(batch, emit)
	})
}

func (r *Runtime) emitFilesystemObservation(batch *v1.Batch, emit func(*v1.Batch) error) error {
	if !validFilesystemObservation(batch.GetFilesystemObservation()) ||
		batch.GetSourceGeneration() == "" || batch.GetSequence() == 0 ||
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

func validFilesystemObservation(observation *v1.FilesystemObservation) bool {
	if observation == nil || len(observation.ProtoReflect().GetUnknown()) != 0 ||
		!validFilesystemObservationTarget(observation.GetTarget()) {
		return false
	}
	version := observation.GetContractVersion()
	if version != filesystemObservationVersionInvalidation && version != filesystemObservationVersionReconciliation {
		return false
	}
	switch update := observation.GetUpdate().(type) {
	case *v1.FilesystemObservation_Ready:
		return update != nil && validFilesystemObservationReadyVersion(update.Ready, version)
	case *v1.FilesystemObservation_DirectoryDirty:
		return update != nil && update.DirectoryDirty != nil &&
			len(update.DirectoryDirty.ProtoReflect().GetUnknown()) == 0
	case *v1.FilesystemObservation_ReconciliationStart:
		return version == filesystemObservationVersionReconciliation && update != nil &&
			update.ReconciliationStart != nil &&
			len(update.ReconciliationStart.ProtoReflect().GetUnknown()) == 0
	case *v1.FilesystemObservation_ReconciliationEntries:
		return version == filesystemObservationVersionReconciliation && update != nil &&
			validFilesystemReconciliationEntries(update.ReconciliationEntries)
	case *v1.FilesystemObservation_ReconciliationEnd:
		return version == filesystemObservationVersionReconciliation && update != nil &&
			update.ReconciliationEnd != nil &&
			len(update.ReconciliationEnd.ProtoReflect().GetUnknown()) == 0
	default:
		return false
	}
}

func validFilesystemObservationReadyVersion(ready *v1.FilesystemObservationReady, version uint32) bool {
	if ready == nil || len(ready.ProtoReflect().GetUnknown()) != 0 {
		return false
	}
	limits := ready.GetReconciliation()
	if version == filesystemObservationVersionInvalidation {
		return limits == nil
	}
	return limits != nil && len(limits.ProtoReflect().GetUnknown()) == 0 &&
		limits.GetMaxEntries() != 0 && limits.GetMaxStateBytes() != 0 &&
		limits.GetMaxRecords() != 0 && limits.GetMaxInspections() != 0 &&
		limits.GetMaxNativeCalls() != 0 && limits.GetMaxElapsedMs() != 0 && limits.GetMaxPasses() != 0
}

func validFilesystemReconciliationEntries(chunk *v1.FilesystemReconciliationEntries) bool {
	if chunk == nil || len(chunk.ProtoReflect().GetUnknown()) != 0 {
		return false
	}
	for _, entry := range chunk.GetEntries() {
		if entry == nil || len(entry.ProtoReflect().GetUnknown()) != 0 || entry.GetMetadata() != nil ||
			entry.GetMetadataStatus() != v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_UNSPECIFIED ||
			entry.GetType() < v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_UNSPECIFIED ||
			entry.GetType() > v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REPARSE_POINT {
			return false
		}
	}
	for _, removal := range chunk.GetRemovals() {
		if removal == nil || len(removal.ProtoReflect().GetUnknown()) != 0 ||
			removal.GetProof() !=
				v1.FilesystemNameAbsenceProof_FILESYSTEM_NAME_ABSENCE_PROOF_HELD_PARENT_NOFOLLOW_ENOENT {
			return false
		}
	}
	return true
}
