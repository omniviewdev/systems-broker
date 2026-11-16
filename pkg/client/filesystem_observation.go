package client

import (
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"sync"
	"unicode"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	filesystemObservationVersion          = 1
	filesystemObservationMaxStreams       = 2
	filesystemObservationMaxComponents    = 32
	filesystemObservationMaxBackendBytes  = 64
	filesystemObservationMaxIdentityBytes = 64
	filesystemObservationMaxLimitations   = 8
	filesystemObservationMaxLimitBytes    = 256
)

type filesystemObservationStream interface {
	Recv(context.Context) (*v1.Batch, error)
	Close() error
}

// FilesystemObservationSubscription owns one exact native directory observation.
// It must not be copied. Recv serializes receivers without preventing Close from
// canceling a blocked receive. No collector, retry, or reattachment runs behind it.
// Native hints invalidate listings; even a live subscription does not prove freshness.
type FilesystemObservationSubscription struct {
	stream   filesystemObservationStream
	ctx      context.Context
	target   *v1.FilesystemTarget
	instance string
	recvGate chan struct{}
	mu       sync.Mutex
	source   string
	sequence uint64
	ready    bool
	terminal error
}

// FilesystemObservationCheckpoint is opaque evidence from one live subscription.
// Its zero value is invalid. It does not establish an atomic or fresh listing.
type FilesystemObservationCheckpoint struct {
	owner    *FilesystemObservationSubscription
	source   string
	sequence uint64
}

// FilesystemObserve clones one version-1 exact native query before opening its
// dedicated stream. Only a successfully validated first Ready establishes it.
// Canceling ctx or any Recv context cancels the subscription without reattachment.
func (c *Client) FilesystemObserve(
	ctx context.Context,
	request *v1.FilesystemObserveRequest,
) (*FilesystemObservationSubscription, error) {
	if ctx == nil || !validFilesystemObserveRequest(request) {
		return nil, invalidFilesystemRequest("invalid filesystem observation request")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := proto.CloneOf(request)
	stream, err := c.wire.Watch(ctx, &v1.Request{
		Probe: "filesystem.observe", Operation: v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
		FilesystemObserve: query,
	})
	if err != nil {
		return nil, classifyResponseError(err)
	}
	return &FilesystemObservationSubscription{
		stream: stream, ctx: ctx, target: query.GetTarget(), instance: c.InstanceID(),
		recvGate: make(chan struct{}, 1),
	}, nil
}

// Recv returns an owned, domain-validated batch in native source publication order.
// It updates checkpoint evidence before returning, independently of when a caller
// handles the returned batch. EOF is attachment loss, not successful completion.
func (subscription *FilesystemObservationSubscription) Recv(ctx context.Context) (*v1.Batch, error) {
	select {
	case subscription.recvGate <- struct{}{}:
		defer func() { <-subscription.recvGate }()
	case <-ctx.Done():
		return nil, subscription.terminate(ctx.Err())
	}

	subscription.mu.Lock()
	err := subscription.liveErrorLocked()
	subscription.mu.Unlock()
	if err != nil {
		return nil, subscription.terminate(err)
	}

	batch, err := subscription.stream.Recv(ctx)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = &Error{
				Code: v1.Code_RESYNC_REQUIRED, Message: "filesystem observation ended without a native terminal status",
			}
		}
		return nil, subscription.terminate(classifyResponseError(err))
	}

	subscription.mu.Lock()
	err = subscription.liveErrorLocked()
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = subscription.acceptLocked(batch)
	}
	if err != nil && subscription.terminal == nil {
		subscription.terminal = err
	}
	subscription.mu.Unlock()
	if err != nil {
		return nil, subscription.terminate(err)
	}
	return batch, nil
}

// Close cancels this stream and invalidates all its checkpoints. It is idempotent.
// It does not promise that remote native teardown has completed synchronously.
func (subscription *FilesystemObservationSubscription) Close() error {
	subscription.mu.Lock()
	if subscription.terminal == nil {
		subscription.terminal = context.Canceled
	}
	subscription.mu.Unlock()
	return subscription.stream.Close()
}

// Checkpoint captures only an accepted Ready or hint while this source is live.
func (subscription *FilesystemObservationSubscription) Checkpoint() (FilesystemObservationCheckpoint, bool) {
	subscription.mu.Lock()
	defer subscription.mu.Unlock()
	if !subscription.ready || subscription.liveErrorLocked() != nil {
		return FilesystemObservationCheckpoint{}, false
	}
	return FilesystemObservationCheckpoint{
		owner: subscription, source: subscription.source, sequence: subscription.sequence,
	}, true
}

// UnchangedSince means this same live source has accepted no later hint or
// termination. Native notifications may coalesce or arrive late; true is never a
// guarantee that no native change occurred or that a listing is currently fresh.
func (subscription *FilesystemObservationSubscription) UnchangedSince(checkpoint FilesystemObservationCheckpoint) bool {
	subscription.mu.Lock()
	defer subscription.mu.Unlock()
	return subscription.ready && subscription.liveErrorLocked() == nil &&
		checkpoint.owner == subscription && checkpoint.source == subscription.source &&
		checkpoint.sequence == subscription.sequence
}

func (subscription *FilesystemObservationSubscription) liveErrorLocked() error {
	if subscription.terminal != nil {
		return subscription.terminal
	}
	return subscription.ctx.Err()
}

func (subscription *FilesystemObservationSubscription) terminate(err error) error {
	subscription.mu.Lock()
	if subscription.terminal == nil {
		subscription.terminal = err
	}
	err = subscription.terminal
	subscription.mu.Unlock()
	_ = subscription.stream.Close()
	return err
}

func (subscription *FilesystemObservationSubscription) acceptLocked(batch *v1.Batch) error {
	if !validFilesystemObservationBatch(batch) || batch.GetInstanceId() != subscription.instance ||
		!proto.Equal(batch.GetFilesystemObservation().GetTarget(), subscription.target) {
		return invalidFilesystemResult("invalid filesystem observation envelope or target")
	}
	observation := batch.GetFilesystemObservation()
	if !subscription.ready {
		if batch.GetSequence() != 1 || !validFilesystemObservationReady(observation.GetReady(), subscription.target) {
			return invalidFilesystemResult("filesystem observation requires an initial version-1 Ready")
		}
		subscription.ready = true
		subscription.source = batch.GetSourceGeneration()
	} else if observation.GetDirectoryDirty() == nil || batch.GetSourceGeneration() != subscription.source ||
		subscription.sequence == math.MaxUint64 || batch.GetSequence() != subscription.sequence+1 {
		return invalidFilesystemResult("filesystem observation source or sequence changed")
	}
	subscription.sequence = batch.GetSequence()
	return nil
}

func validFilesystemObserveRequest(request *v1.FilesystemObserveRequest) bool {
	return request != nil && request.GetContractVersion() == filesystemObservationVersion &&
		request.GetReconciliation() == nil && len(request.ProtoReflect().GetUnknown()) == 0 &&
		validFilesystemObservationTarget(request.GetTarget()) && proto.Size(request) <= filesystemMaxResultBytes
}

func validFilesystemObservationTarget(target *v1.FilesystemTarget) bool {
	return validFilesystemTarget(target) &&
		len(target.GetPath().GetComponents()) <= filesystemObservationMaxComponents &&
		len(target.ProtoReflect().GetUnknown()) == 0 &&
		len(target.GetRoot().ProtoReflect().GetUnknown()) == 0 &&
		len(target.GetPath().ProtoReflect().GetUnknown()) == 0
}

func validFilesystemObservationBatch(batch *v1.Batch) bool {
	if !validFilesystemObservationEnvelope(batch, filesystemObservationVersion) {
		return false
	}
	observation := batch.GetFilesystemObservation()
	switch update := observation.GetUpdate().(type) {
	case *v1.FilesystemObservation_Ready:
		return update != nil && update.Ready != nil && update.Ready.GetReconciliation() == nil &&
			len(update.Ready.ProtoReflect().GetUnknown()) == 0
	case *v1.FilesystemObservation_DirectoryDirty:
		return update != nil && update.DirectoryDirty != nil &&
			len(update.DirectoryDirty.ProtoReflect().GetUnknown()) == 0
	default:
		return false
	}
}

func validFilesystemObservationEnvelope(batch *v1.Batch, version uint32) bool {
	if batch == nil || batch.GetFilesystemObservation() == nil || batch.GetMetadata() != nil ||
		len(batch.GetRecords()) != 0 || batch.GetNextCursor() != "" || batch.GetFilesystem() != nil ||
		batch.GetServiceControl() != nil || batch.GetPackageManagement() != nil || batch.GetKind() != v1.EventKind_SNAPSHOT_START ||
		batch.GetSyncState() != v1.SyncState_SYNCHRONIZED || batch.GetLost() != 0 ||
		batch.GetCollectionStartUnixNano() != 0 || batch.GetCollectionEndUnixNano() != 0 ||
		batch.GetIntervalMs() != 0 || batch.GetSourceType() != "" ||
		!validFilesystemOpaque(batch.GetInstanceId(), false) ||
		!validFilesystemOpaque(batch.GetSourceGeneration(), false) ||
		len(batch.ProtoReflect().GetUnknown()) != 0 || proto.Size(batch) > filesystemMaxResultBytes {
		return false
	}
	observation := batch.GetFilesystemObservation()
	if observation.GetContractVersion() != version ||
		!validFilesystemObservationTarget(observation.GetTarget()) ||
		len(observation.ProtoReflect().GetUnknown()) != 0 {
		return false
	}
	return true
}

func validFilesystemObservationReady(ready *v1.FilesystemObservationReady, target *v1.FilesystemTarget) bool {
	return ready != nil && ready.GetReconciliation() == nil && validFilesystemObservationCoverage(ready, target)
}

func validFilesystemObservationCoverage(ready *v1.FilesystemObservationReady, target *v1.FilesystemTarget) bool {
	if ready == nil || !validFilesystemObservationText(ready.GetBackend(), filesystemObservationMaxBackendBytes) ||
		len(ready.GetDirectoryIdentity()) == 0 ||
		len(ready.GetDirectoryIdentity()) > filesystemObservationMaxIdentityBytes ||
		len(ready.GetLimitations()) == 0 || len(ready.GetLimitations()) > filesystemObservationMaxLimitations ||
		ready.GetMaxObservations() == 0 || ready.GetMaxObservations() > filesystemObservationMaxStreams ||
		ready.GetMaxPathComponents() == 0 || ready.GetMaxPathComponents() > filesystemObservationMaxComponents ||
		int(ready.GetMaxPathComponents()) < len(target.GetPath().GetComponents()) ||
		len(ready.ProtoReflect().GetUnknown()) != 0 {
		return false
	}
	for _, limitation := range ready.GetLimitations() {
		if !validFilesystemObservationText(limitation, filesystemObservationMaxLimitBytes) {
			return false
		}
	}
	return true
}

func validFilesystemObservationText(value string, maximum int) bool {
	return len(value) <= maximum && validFilesystemOpaque(value, false) &&
		!strings.ContainsFunc(value, unicode.IsControl)
}
