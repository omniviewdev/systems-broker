package filesystem

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type observationFailure struct {
	err error
}

// directoryObservation owns one controller, one pump, and their complete teardown.
// The pump touches only the bounded invalidation flag and terminal latch.
// Revalidation and ordinary delivery run serially on the charged controller.
type directoryObservation struct {
	ctx         context.Context
	cancel      context.CancelFunc
	stopService func() bool
	target      *v1.FilesystemTarget
	targetBytes int
	budget      int
	emit        func(*v1.Batch) error
	generation  string
	sequence    uint64
	native      nativeObservation
	pumpDone    chan struct{}
	wake        chan struct{}
	result      chan error
	done        chan struct{}
	dirty       atomic.Bool
	terminal    atomic.Pointer[observationFailure]
}

func (s *Service) controlObservation(source *directoryObservation, backend nativeObservationRoot) {
	defer s.releaseObservation(source)
	err := source.ctx.Err()
	if err == nil {
		source.generation, err = newOpaqueToken()
	}
	if err == nil {
		source.native, err = backend.OpenObservation(source.target.GetPath().GetComponents())
	}
	// Native setup alone occupies a unary worker. Source ownership remains charged
	// while Run, Revalidate, an emitter, or native Close still owns the attachment.
	s.releaseWorker()
	if err == nil && source.native == nil {
		err = extension.Status(v1.Code_INTERNAL, "native filesystem omitted directory observation")
	}
	if err == nil {
		err = source.observe()
	} else if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		err = safeNativeError(err, "attach observation")
	}
	source.result <- source.outcome(err)
	source.cancel()
	if source.pumpDone != nil {
		<-source.pumpDone
	}
	if source.native != nil {
		s.rememberCloseError(safeNativeError(source.native.Close(), "close observation"))
	}
}

func (source *directoryObservation) observe() error {
	if err := source.ctx.Err(); err != nil {
		return err
	}
	source.pumpDone = make(chan struct{})
	go source.pump()
	evidence := source.native.Evidence()
	if !validObservationEvidence(evidence) {
		return extension.Status(v1.Code_INTERNAL, "native filesystem supplied invalid observation evidence")
	}
	ready := &v1.FilesystemObservationReady{
		Backend: evidence.backend, DirectoryIdentity: evidence.directoryIdentity, Limitations: evidence.limitations,
		MaxObservations: observationStreamLimit, MaxPathComponents: observationPathLimit,
	}
	if err := source.publish(ready); err != nil {
		return err
	}
	for {
		select {
		case <-source.ctx.Done():
			return source.outcome(source.ctx.Err())
		case <-source.wake:
		}
		if err := source.currentError(); err != nil {
			return err
		}
		if source.dirty.Swap(false) {
			if err := source.publish(nil); err != nil {
				return err
			}
		}
	}
}

func (source *directoryObservation) pump() {
	defer close(source.pumpDone)
	err := source.native.Run(source.ctx, source.markDirty)
	if source.ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)) {
		return
	}
	if err == nil {
		err = extension.Status(v1.Code_RESYNC_REQUIRED, "filesystem observation ended without native continuity")
	} else {
		err = safeNativeError(err, "observe directory")
	}
	source.fail(err)
}

func (source *directoryObservation) markDirty() {
	if source.terminal.Load() != nil {
		return
	}
	source.dirty.Store(true)
	if source.terminal.Load() != nil {
		source.dirty.Store(false)
		return
	}
	select {
	case source.wake <- struct{}{}:
	default:
	}
}

func (source *directoryObservation) fail(err error) {
	if !source.terminal.CompareAndSwap(nil, &observationFailure{err: err}) {
		return
	}
	source.dirty.Store(false)
	// Abort bypasses ordinary stream credit and discards unsent hints. It must
	// never wait for the controller's emitter or a stalled Revalidate call.
	extension.AbortResponse(source.ctx, err)
	source.cancel()
}

func (source *directoryObservation) publish(ready *v1.FilesystemObservationReady) error {
	if err := source.currentError(); err != nil {
		return err
	}
	if source.sequence == math.MaxUint64 {
		err := extension.Status(v1.Code_RESYNC_REQUIRED, "filesystem observation sequence exhausted")
		source.fail(err)
		return err
	}
	if err := source.native.Revalidate(); err != nil {
		err = safeNativeError(err, "revalidate observation")
		source.fail(err)
		return err
	}
	if err := source.currentError(); err != nil {
		return err
	}
	observation := &v1.FilesystemObservation{
		ContractVersion: observationContractVersion, Target: source.target,
		ObservedAtUnixNano: time.Now().UnixNano(),
	}
	if ready != nil {
		observation.Update = &v1.FilesystemObservation_Ready{Ready: ready}
	} else {
		observation.Update = &v1.FilesystemObservation_DirectoryDirty{DirectoryDirty: &v1.FilesystemDirectoryDirty{}}
	}
	batch := &v1.Batch{
		FilesystemObservation: observation, SourceGeneration: source.generation, Sequence: source.sequence + 1,
	}
	size := proto.Size(batch)
	if size > source.budget || size+source.targetBytes > observationBufferBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem observation exceeds encoded byte budget")
	}
	// Neither caller mutation of the request nor emitter mutation of an owned
	// batch can change later rooted revalidation or the exact selection.
	if err := source.emit(proto.CloneOf(batch)); err != nil {
		return source.outcome(err)
	}
	source.sequence++
	return source.currentError()
}

func (source *directoryObservation) currentError() error {
	if failure := source.terminal.Load(); failure != nil {
		return failure.err
	}
	return source.ctx.Err()
}

func (source *directoryObservation) outcome(err error) error {
	if failure := source.terminal.Load(); failure != nil {
		return failure.err
	}
	return err
}
