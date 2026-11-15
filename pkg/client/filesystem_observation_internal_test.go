package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type filesystemObservationTestStream struct {
	recv  func(context.Context) (*v1.Batch, error)
	close func() error
}

func (stream *filesystemObservationTestStream) Recv(ctx context.Context) (*v1.Batch, error) {
	return stream.recv(ctx)
}

func (stream *filesystemObservationTestStream) Close() error {
	return stream.close()
}

func filesystemObservationTestTarget() *v1.FilesystemTarget {
	return &v1.FilesystemTarget{
		Root: &v1.FilesystemRootRef{Id: "selected", Generation: "root-generation"},
		Path: &v1.FilesystemPath{
			Encoding:   v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			Components: [][]byte{{0xff, 'x'}},
		},
	}
}

func filesystemObservationTestSubscription(
	ctx context.Context, stream filesystemObservationStream,
) *FilesystemObservationSubscription {
	return &FilesystemObservationSubscription{
		ctx: ctx, stream: stream, recvGate: make(chan struct{}, 1),
		target: filesystemObservationTestTarget(), instance: "observation-instance",
		source: "observation-source", sequence: 1, ready: true,
	}
}

func blockedFilesystemObservationSubscription(
	ctx context.Context,
) (*FilesystemObservationSubscription, <-chan struct{}, <-chan struct{}) {
	entered, closed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	stream := &filesystemObservationTestStream{
		recv: func(ctx context.Context) (*v1.Batch, error) {
			close(entered)
			select {
			case <-closed:
				return nil, context.Canceled
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		close: func() error {
			once.Do(func() { close(closed) })
			return nil
		},
	}
	return filesystemObservationTestSubscription(ctx, stream), entered, closed
}

func awaitFilesystemObservationSignal(ctx context.Context, t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func requireFilesystemObservationCanceled(ctx context.Context, t *testing.T, results <-chan error) {
	t.Helper()
	select {
	case err := <-results:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("receive did not return cancellation: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("blocked receive did not stop")
	}
}

func TestFilesystemObservationCloseDoesNotWaitForReceiverLock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	subscription, entered, closed := blockedFilesystemObservationSubscription(ctx)
	checkpoint, ok := subscription.Checkpoint()
	if !ok {
		t.Fatal("fixture did not establish source")
	}
	received := make(chan error, 1)
	go func() { _, err := subscription.Recv(ctx); received <- err }()
	awaitFilesystemObservationSignal(ctx, t, entered)
	closeResults := make(chan error, 1)
	go func() { closeResults <- subscription.Close() }()
	select {
	case err := <-closeResults:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Close waited for blocked receiver")
	}
	awaitFilesystemObservationSignal(ctx, t, closed)
	requireFilesystemObservationCanceled(ctx, t, received)
	if subscription.UnchangedSince(checkpoint) {
		t.Fatal("Close retained checkpoint")
	}
	if err := subscription.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFilesystemObservationCanceledWaitingReceiverCancelsActiveReceiver(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	subscription, entered, closed := blockedFilesystemObservationSubscription(ctx)
	checkpoint, ok := subscription.Checkpoint()
	if !ok {
		t.Fatal("fixture did not establish source")
	}
	received := make(chan error, 1)
	go func() { _, err := subscription.Recv(ctx); received <- err }()
	awaitFilesystemObservationSignal(ctx, t, entered)
	waitingCtx, cancelWaiting := context.WithCancel(ctx)
	cancelWaiting()
	if batch, err := subscription.Recv(waitingCtx); batch != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled serialized receiver: %v, %v", batch, err)
	}
	awaitFilesystemObservationSignal(ctx, t, closed)
	requireFilesystemObservationCanceled(ctx, t, received)
	if subscription.UnchangedSince(checkpoint) {
		t.Fatal("waiting receive cancellation retained checkpoint")
	}
}

func TestFilesystemObservationReceiveCancellationInvalidatesBeforeReturning(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	subscription, entered, closed := blockedFilesystemObservationSubscription(ctx)
	checkpoint, ok := subscription.Checkpoint()
	if !ok {
		t.Fatal("fixture did not establish source")
	}
	receiveCtx, cancelReceive := context.WithCancel(ctx)
	received := make(chan error, 1)
	go func() { _, err := subscription.Recv(receiveCtx); received <- err }()
	awaitFilesystemObservationSignal(ctx, t, entered)
	cancelReceive()
	requireFilesystemObservationCanceled(ctx, t, received)
	awaitFilesystemObservationSignal(ctx, t, closed)
	if subscription.UnchangedSince(checkpoint) {
		t.Fatal("canceled Recv returned before invalidating checkpoint")
	}
	if _, live := subscription.Checkpoint(); live {
		t.Fatal("canceled Recv retained active observation")
	}
}

func filesystemObservationTestDirty(sequence uint64) *v1.Batch {
	return &v1.Batch{
		InstanceId: "observation-instance", SourceGeneration: "observation-source", Sequence: sequence,
		FilesystemObservation: &v1.FilesystemObservation{
			ContractVersion: 1, Target: filesystemObservationTestTarget(),
			Update: &v1.FilesystemObservation_DirectoryDirty{DirectoryDirty: &v1.FilesystemDirectoryDirty{}},
		},
	}
}

func TestFilesystemObservationSequenceCannotWrapAfterMaximum(t *testing.T) {
	t.Parallel()
	for _, next := range []uint64{0, 1, math.MaxUint64} {
		t.Run(strconv.FormatUint(next, 10), func(t *testing.T) {
			t.Parallel()
			batches := []*v1.Batch{filesystemObservationTestDirty(math.MaxUint64), filesystemObservationTestDirty(next)}
			closed := false
			stream := &filesystemObservationTestStream{
				recv: func(context.Context) (*v1.Batch, error) {
					if len(batches) == 0 {
						return nil, io.EOF
					}
					batch := batches[0]
					batches = batches[1:]
					return batch, nil
				},
				close: func() error { closed = true; return nil },
			}
			subscription := filesystemObservationTestSubscription(t.Context(), stream)
			subscription.sequence = math.MaxUint64 - 1
			if batch, err := subscription.Recv(t.Context()); err != nil || batch.GetSequence() != math.MaxUint64 {
				t.Fatalf("last legal sequence failed: %v, %v", batch, err)
			}
			checkpoint, ok := subscription.Checkpoint()
			if !ok {
				t.Fatal("maximum sequence did not preserve live evidence")
			}
			batch, err := subscription.Recv(t.Context())
			var status *Error
			if batch != nil || !errors.As(err, &status) || status.Code != v1.Code_INCOMPATIBLE_VERSION || !closed {
				t.Fatalf("sequence wrapped or stream remained open: %v, %v, %v", batch, err, closed)
			}
			if subscription.UnchangedSince(checkpoint) {
				t.Fatal("sequence wrap retained checkpoint")
			}
		})
	}
}

func TestFilesystemObservationCoverageBoundsAreOpaqueAndFailClosed(t *testing.T) {
	t.Parallel()
	target := filesystemObservationTestTarget()
	ready := &v1.FilesystemObservationReady{
		Backend: strings.Repeat("x", 64), DirectoryIdentity: bytes.Repeat([]byte{0xff}, 64),
		Limitations: make([]string, 8), MaxObservations: 1, MaxPathComponents: 1,
	}
	for index := range ready.GetLimitations() {
		ready.Limitations[index] = strings.Repeat("x", 256)
	}
	if !validFilesystemObservationReady(ready, target) {
		t.Fatal("bounded opaque native evidence required an invented backend or identity format")
	}
	for name, mutate := range map[string]func(*v1.FilesystemObservationReady){
		"invalid backend UTF-8":      func(ready *v1.FilesystemObservationReady) { ready.Backend = string([]byte{0xff}) },
		"invalid limitation UTF-8":   func(ready *v1.FilesystemObservationReady) { ready.Limitations[0] = string([]byte{0xff}) },
		"Unicode backend control":    func(ready *v1.FilesystemObservationReady) { ready.Backend = "native\u0085" },
		"Unicode limitation control": func(ready *v1.FilesystemObservationReady) { ready.Limitations[0] = "native\u0085" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := proto.CloneOf(ready)
			mutate(bad)
			if validFilesystemObservationReady(bad, target) {
				t.Fatal("malformed native coverage accepted")
			}
		})
	}
	deeper := proto.CloneOf(target)
	deeper.Path.Components = append(deeper.Path.Components, []byte("child"))
	if validFilesystemObservationReady(ready, deeper) {
		t.Fatal("Ready depth limit did not cover exact target")
	}
}

func TestFilesystemObservationLateBatchAfterCloseCannotRestoreEvidence(t *testing.T) {
	t.Parallel()
	for _, established := range []bool{false, true} {
		name := "before Ready"
		if established {
			name = "after Ready"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			entered, release, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var releaseOnce, closeOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			batch := filesystemObservationTestDirty(2)
			if !established {
				batch.Sequence = 1
				batch.FilesystemObservation.Update = &v1.FilesystemObservation_Ready{
					Ready: &v1.FilesystemObservationReady{
						Backend: "native", DirectoryIdentity: []byte{1},
						Limitations:     []string{"Immediate-directory invalidation only."},
						MaxObservations: 2, MaxPathComponents: 32,
					},
				}
			}
			stream := &filesystemObservationTestStream{
				recv: func(ctx context.Context) (*v1.Batch, error) {
					close(entered)
					select {
					case <-release:
						return batch, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				},
				close: func() error {
					closeOnce.Do(func() { close(closed) })
					return nil
				},
			}
			subscription := filesystemObservationTestSubscription(ctx, stream)
			subscription.ready = established
			received := make(chan error, 1)
			go func() { _, err := subscription.Recv(ctx); received <- err }()
			awaitFilesystemObservationSignal(ctx, t, entered)
			if err := subscription.Close(); err != nil {
				t.Fatal(err)
			}
			awaitFilesystemObservationSignal(ctx, t, closed)
			unblock()
			requireFilesystemObservationCanceled(ctx, t, received)
			if _, live := subscription.Checkpoint(); live {
				t.Fatal("late decoded batch restored closed observation")
			}
		})
	}
}
