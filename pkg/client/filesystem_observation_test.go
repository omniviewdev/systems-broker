package client_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func filesystemObservationRequest() *v1.FilesystemObserveRequest {
	return &v1.FilesystemObserveRequest{Target: filesystemTestTarget(), ContractVersion: 1}
}

func filesystemObservationReady(target *v1.FilesystemTarget) *v1.Batch {
	return &v1.Batch{
		InstanceId: testInstance, SourceGeneration: "native-observation-source", Sequence: 1,
		FilesystemObservation: &v1.FilesystemObservation{
			ContractVersion: 1, Target: proto.CloneOf(target), ObservedAtUnixNano: 10,
			Update: &v1.FilesystemObservation_Ready{Ready: &v1.FilesystemObservationReady{
				Backend:           "inotify",
				DirectoryIdentity: []byte{0, 0xff, 1},
				Limitations: []string{
					"Immediate-directory invalidation only; native hints can coalesce or arrive late.",
				},
				MaxObservations:   2,
				MaxPathComponents: 32,
			}},
		},
	}
}

func filesystemObservationDirty(target *v1.FilesystemTarget, sequence uint64) *v1.Batch {
	batch := filesystemObservationReady(target)
	batch.Sequence = sequence
	batch.FilesystemObservation.ObservedAtUnixNano = -1
	batch.FilesystemObservation.Update = &v1.FilesystemObservation_DirectoryDirty{
		DirectoryDirty: &v1.FilesystemDirectoryDirty{},
	}
	return batch
}

func openFilesystemObservation(
	ctx context.Context, t *testing.T, sdk *client.Client, request *v1.FilesystemObserveRequest,
) *client.FilesystemObservationSubscription {
	t.Helper()
	subscription, err := sdk.FilesystemObserve(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subscription.Close() })
	return subscription
}

func requireFilesystemObservationInactive(t *testing.T, subscription *client.FilesystemObservationSubscription) {
	t.Helper()
	if _, ok := subscription.Checkpoint(); ok {
		t.Fatal("inactive observation supplied a checkpoint")
	}
	if subscription.UnchangedSince(client.FilesystemObservationCheckpoint{}) {
		t.Fatal("zero checkpoint established unchanged evidence")
	}
}

func filesystemObservationUnknown(message proto.Message) {
	message.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
}

func TestFilesystemObserveValidatesExactQueryBeforeOpeningWire(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*v1.FilesystemObserveRequest){
		"missing target":     func(request *v1.FilesystemObserveRequest) { request.Target = nil },
		"missing root":       func(request *v1.FilesystemObserveRequest) { request.Target.Root = nil },
		"missing generation": func(request *v1.FilesystemObserveRequest) { request.Target.Root.Generation = "" },
		"missing path":       func(request *v1.FilesystemObserveRequest) { request.Target.Path = nil },
		"missing encoding":   func(request *v1.FilesystemObserveRequest) { request.Target.Path.Encoding = 0 },
		"unknown encoding":   func(request *v1.FilesystemObserveRequest) { request.Target.Path.Encoding = 99 },
		"missing version":    func(request *v1.FilesystemObserveRequest) { request.ContractVersion = 0 },
		"unknown version":    func(request *v1.FilesystemObserveRequest) { request.ContractVersion = 2 },
		"unknown request":    func(request *v1.FilesystemObserveRequest) { filesystemObservationUnknown(request) },
		"unknown target":     func(request *v1.FilesystemObserveRequest) { filesystemObservationUnknown(request.GetTarget()) },
		"unknown root": func(request *v1.FilesystemObserveRequest) {
			filesystemObservationUnknown(request.GetTarget().GetRoot())
		},
		"unknown path": func(request *v1.FilesystemObserveRequest) {
			filesystemObservationUnknown(request.GetTarget().GetPath())
		},
		"traversal": func(request *v1.FilesystemObserveRequest) { request.Target.Path.Components[0] = []byte("..") },
		"separator": func(request *v1.FilesystemObserveRequest) { request.Target.Path.Components[0] = []byte("a/b") },
		"component bytes": func(request *v1.FilesystemObserveRequest) {
			request.Target.Path.Components[0] = bytes.Repeat([]byte{'x'}, 1025)
		},
		"observation depth": func(request *v1.FilesystemObserveRequest) {
			request.Target.Path.Components = make([][]byte, 33)
			for index := range request.GetTarget().GetPath().GetComponents() {
				request.Target.Path.Components[index] = []byte{'x'}
			}
		},
		"path bytes": func(request *v1.FilesystemObserveRequest) {
			request.Target.Path.Components = make([][]byte, 17)
			for index := range request.GetTarget().GetPath().GetComponents() {
				request.Target.Path.Components[index] = bytes.Repeat([]byte{'x'}, 1024)
			}
		},
	}
	var sdk client.Client
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := filesystemObservationRequest()
			mutate(request)
			subscription, err := sdk.FilesystemObserve(t.Context(), request)
			if subscription != nil {
				t.Fatal("invalid query opened an observation")
			}
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
	_, err := sdk.FilesystemObserve(t.Context(), nil)
	requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if subscription, canceledErr := sdk.FilesystemObserve(
		ctx,
		filesystemObservationRequest(),
	); subscription != nil ||
		!errors.Is(canceledErr, context.Canceled) {
		t.Fatalf("canceled query reached wire: %v, %v", subscription, canceledErr)
	}
}

func TestFilesystemObserveClonesRequestAndReturnsOwnedBatches(t *testing.T) {
	t.Parallel()
	requests := make(chan *v1.Request, 1)
	release := make(chan struct{})
	sdk, ctx := pipeClient(t, func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		requests <- request
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := emit(filesystemObservationReady(request.GetFilesystemObserve().GetTarget())); err != nil {
			return err
		}
		if err := emit(filesystemObservationDirty(request.GetFilesystemObserve().GetTarget(), 2)); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})
	request := filesystemObservationRequest()
	original := proto.CloneOf(request)
	subscription := openFilesystemObservation(ctx, t, sdk, request)
	requireFilesystemObservationInactive(t, subscription)
	request.Target.Root.Id = "different-root"
	request.Target.Root.Generation = "different-generation"
	request.Target.Path.Components[0][0] = 'x'
	request.ContractVersion = 2
	close(release)
	select {
	case query := <-requests:
		want := &v1.Request{
			Probe: "filesystem.observe", Operation: v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
			FilesystemObserve: original, TimeoutMs: query.GetTimeoutMs(),
		}
		if !proto.Equal(query, want) {
			t.Fatalf("observation mixed selectors or retained caller request: %v", query)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ready, err := subscription.Recv(ctx)
	if err != nil || !proto.Equal(ready.GetFilesystemObservation().GetTarget(), original.GetTarget()) {
		t.Fatalf("cloned Ready target: %v, %v", ready, err)
	}
	checkpoint, ok := subscription.Checkpoint()
	if !ok || !subscription.UnchangedSince(checkpoint) {
		t.Fatal("accepted Ready did not establish source evidence")
	}
	ready.InstanceId = "caller-owned-instance"
	ready.SourceGeneration = "caller-owned-source"
	ready.Sequence = 100
	ready.FilesystemObservation.Target.Root.Generation = "caller-owned-root"
	ready.FilesystemObservation.Target.Path.Components[0][0] = 'z'
	ready.FilesystemObservation.GetReady().DirectoryIdentity[0] = 9
	dirty, err := subscription.Recv(ctx)
	if err != nil || dirty.GetSequence() != 2 || dirty.GetFilesystemObservation().GetDirectoryDirty() == nil ||
		!proto.Equal(dirty.GetFilesystemObservation().GetTarget(), original.GetTarget()) {
		t.Fatalf("returned batch mutation changed stream validation: %v, %v", dirty, err)
	}
	if subscription.UnchangedSince(checkpoint) {
		t.Fatal("accepted hint did not invalidate earlier checkpoint before consumer handling")
	}
}

func filesystemObservationBadEnvelopes() map[string]func(*v1.Batch) {
	return map[string]func(*v1.Batch){
		"missing observation": func(batch *v1.Batch) { batch.FilesystemObservation = nil },
		"metadata":            func(batch *v1.Batch) { batch.Metadata = &v1.Metadata{} },
		"records":             func(batch *v1.Batch) { batch.Records = []*v1.Record{{Id: "telemetry"}} },
		"cursor":              func(batch *v1.Batch) { batch.NextCursor = "history-cursor" },
		"kind":                func(batch *v1.Batch) { batch.Kind = v1.EventKind_SNAPSHOT },
		"sync state":          func(batch *v1.Batch) { batch.SyncState = v1.SyncState_PARTIAL },
		"lost":                func(batch *v1.Batch) { batch.Lost = 1 },
		"collection start":    func(batch *v1.Batch) { batch.CollectionStartUnixNano = 1 },
		"collection end":      func(batch *v1.Batch) { batch.CollectionEndUnixNano = 1 },
		"interval":            func(batch *v1.Batch) { batch.IntervalMs = 1 },
		"source type":         func(batch *v1.Batch) { batch.SourceType = "native" },
		"filesystem":          func(batch *v1.Batch) { batch.Filesystem = &v1.FilesystemResult{} },
		"service control":     func(batch *v1.Batch) { batch.ServiceControl = &v1.ServiceControlResult{} },
		"missing instance":    func(batch *v1.Batch) { batch.InstanceId = "" },
		"wrong instance":      func(batch *v1.Batch) { batch.InstanceId = "other-instance" },
		"unbounded instance":  func(batch *v1.Batch) { batch.InstanceId = strings.Repeat("x", 4097) },
		"missing source":      func(batch *v1.Batch) { batch.SourceGeneration = "" },
		"unbounded source":    func(batch *v1.Batch) { batch.SourceGeneration = strings.Repeat("x", 4097) },
		"unknown batch":       func(batch *v1.Batch) { filesystemObservationUnknown(batch) },
		"unknown observation": func(batch *v1.Batch) { filesystemObservationUnknown(batch.GetFilesystemObservation()) },
		"missing version":     func(batch *v1.Batch) { batch.FilesystemObservation.ContractVersion = 0 },
		"unknown version":     func(batch *v1.Batch) { batch.FilesystemObservation.ContractVersion = 2 },
		"missing target":      func(batch *v1.Batch) { batch.FilesystemObservation.Target = nil },
		"unknown target":      func(batch *v1.Batch) { filesystemObservationUnknown(batch.GetFilesystemObservation().GetTarget()) },
		"unknown root": func(batch *v1.Batch) {
			filesystemObservationUnknown(batch.GetFilesystemObservation().GetTarget().GetRoot())
		},
		"unknown path": func(batch *v1.Batch) {
			filesystemObservationUnknown(batch.GetFilesystemObservation().GetTarget().GetPath())
		},
		"different root":          func(batch *v1.Batch) { batch.FilesystemObservation.Target.Root.Id = "other" },
		"different root lifetime": func(batch *v1.Batch) { batch.FilesystemObservation.Target.Root.Generation = "other" },
		"different native path":   func(batch *v1.Batch) { batch.FilesystemObservation.Target.Path.Components[0] = []byte("other") },
		"missing update":          func(batch *v1.Batch) { batch.FilesystemObservation.Update = nil },
		"first Dirty": func(batch *v1.Batch) {
			batch.FilesystemObservation.Update = &v1.FilesystemObservation_DirectoryDirty{
				DirectoryDirty: &v1.FilesystemDirectoryDirty{},
			}
		},
		"sequence zero": func(batch *v1.Batch) { batch.Sequence = 0 },
		"sequence two":  func(batch *v1.Batch) { batch.Sequence = 2 },
	}
}

func TestFilesystemObserveRejectsMalformedFirstEnvelope(t *testing.T) {
	t.Parallel()
	for name, mutate := range filesystemObservationBadEnvelopes() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			batch := filesystemObservationReady(filesystemTestTarget())
			mutate(batch)
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(batch)
				},
			)
			subscription := openFilesystemObservation(ctx, t, sdk, filesystemObservationRequest())
			if received, err := subscription.Recv(ctx); received != nil {
				t.Fatalf("malformed first envelope escaped: %v", received)
			} else {
				requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			}
			requireFilesystemObservationInactive(t, subscription)
		})
	}
}

func filesystemObservationBadCoverage() map[string]func(*v1.FilesystemObservationReady) {
	return map[string]func(*v1.FilesystemObservationReady){
		"missing backend":     func(ready *v1.FilesystemObservationReady) { ready.Backend = "" },
		"backend bytes":       func(ready *v1.FilesystemObservationReady) { ready.Backend = strings.Repeat("x", 65) },
		"backend control":     func(ready *v1.FilesystemObservationReady) { ready.Backend = "inotify\n" },
		"missing identity":    func(ready *v1.FilesystemObservationReady) { ready.DirectoryIdentity = nil },
		"identity bytes":      func(ready *v1.FilesystemObservationReady) { ready.DirectoryIdentity = bytes.Repeat([]byte{1}, 65) },
		"missing limitations": func(ready *v1.FilesystemObservationReady) { ready.Limitations = nil },
		"limitation count": func(ready *v1.FilesystemObservationReady) {
			ready.Limitations = make([]string, 9)
			for index := range ready.GetLimitations() {
				ready.Limitations[index] = "bounded immediate-directory coverage"
			}
		},
		"empty limitation":     func(ready *v1.FilesystemObservationReady) { ready.Limitations = []string{""} },
		"limitation bytes":     func(ready *v1.FilesystemObservationReady) { ready.Limitations = []string{strings.Repeat("x", 257)} },
		"limitation control":   func(ready *v1.FilesystemObservationReady) { ready.Limitations = []string{"native\x00coverage"} },
		"missing stream limit": func(ready *v1.FilesystemObservationReady) { ready.MaxObservations = 0 },
		"stream limit":         func(ready *v1.FilesystemObservationReady) { ready.MaxObservations = 3 },
		"missing depth limit":  func(ready *v1.FilesystemObservationReady) { ready.MaxPathComponents = 0 },
		"depth limit":          func(ready *v1.FilesystemObservationReady) { ready.MaxPathComponents = 33 },
		"unknown Ready":        func(ready *v1.FilesystemObservationReady) { filesystemObservationUnknown(ready) },
	}
}

func TestFilesystemObserveRejectsMalformedNativeCoverage(t *testing.T) {
	t.Parallel()
	for name, mutate := range filesystemObservationBadCoverage() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			batch := filesystemObservationReady(filesystemTestTarget())
			mutate(batch.GetFilesystemObservation().GetReady())
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				return emit(batch)
			})
			subscription := openFilesystemObservation(ctx, t, sdk, filesystemObservationRequest())
			_, err := subscription.Recv(ctx)
			requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			requireFilesystemObservationInactive(t, subscription)
		})
	}
}

func TestFilesystemObserveRejectsChangedSourceOrderingAndDuplicateReady(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*v1.Batch){
		"duplicate sequence": func(batch *v1.Batch) { batch.Sequence = 1 },
		"sequence gap":       func(batch *v1.Batch) { batch.Sequence = 3 },
		"wrapped sequence":   func(batch *v1.Batch) { batch.Sequence = 0 },
		"new instance":       func(batch *v1.Batch) { batch.InstanceId = "replacement" },
		"new source":         func(batch *v1.Batch) { batch.SourceGeneration = "replacement" },
		"new root lifetime":  func(batch *v1.Batch) { batch.FilesystemObservation.Target.Root.Generation = "replacement" },
		"new target":         func(batch *v1.Batch) { batch.FilesystemObservation.Target.Path.Components[0] = []byte("replacement") },
		"new contract":       func(batch *v1.Batch) { batch.FilesystemObservation.ContractVersion = 2 },
		"unknown Dirty": func(batch *v1.Batch) {
			filesystemObservationUnknown(batch.GetFilesystemObservation().GetDirectoryDirty())
		},
		"duplicate Ready": func(batch *v1.Batch) {
			batch.FilesystemObservation.Update = filesystemObservationReady(
				filesystemTestTarget(),
			).GetFilesystemObservation().
				GetUpdate()
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := filesystemObservationDirty(filesystemTestTarget(), 2)
			mutate(bad)
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				if err := emit(filesystemObservationReady(filesystemTestTarget())); err != nil {
					return err
				}
				return emit(bad)
			})
			subscription := openFilesystemObservation(ctx, t, sdk, filesystemObservationRequest())
			if _, err := subscription.Recv(ctx); err != nil {
				t.Fatal(err)
			}
			checkpoint, ok := subscription.Checkpoint()
			if !ok {
				t.Fatal("Ready did not establish checkpoint")
			}
			_, err := subscription.Recv(ctx)
			requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			if subscription.UnchangedSince(checkpoint) {
				t.Fatal("source violation retained checkpoint")
			}
			if batch, repeated := subscription.Recv(ctx); batch != nil || !errors.Is(repeated, err) {
				t.Fatalf("terminal observation silently resumed: %v, %v", batch, repeated)
			}
		})
	}
}

func TestFilesystemObserveCheckpointsBindOwnerAndAcceptedHintBoundary(t *testing.T) {
	t.Parallel()
	hints := make(chan struct{}, 2)
	sdk, ctx := pipeClient(t, filesystemObservationHintHandler(hints))
	first := openFilesystemObservation(ctx, t, sdk, filesystemObservationRequest())
	second := openFilesystemObservation(ctx, t, sdk, filesystemObservationRequest())
	for _, subscription := range []*client.FilesystemObservationSubscription{first, second} {
		if _, err := subscription.Recv(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkpoint, ok := first.Checkpoint()
	if !ok || !first.UnchangedSince(checkpoint) || second.UnchangedSince(checkpoint) {
		t.Fatal("checkpoint did not bind exact subscription owner")
	}
	hints <- struct{}{}
	hints <- struct{}{}
	lateMessage, err := first.Recv(ctx)
	if err != nil || lateMessage.GetFilesystemObservation().GetDirectoryDirty() == nil {
		t.Fatalf("late hint: %v, %v", lateMessage, err)
	}
	if first.UnchangedSince(checkpoint) {
		t.Fatal("unhandled consumer message cleared accepted dirty evidence")
	}
	afterHint, ok := first.Checkpoint()
	if !ok || !first.UnchangedSince(afterHint) {
		t.Fatal("live source could not start a new explicit listing interval")
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	if first.UnchangedSince(afterHint) || !second.UnchangedSince(mustFilesystemObservationCheckpoint(t, second)) {
		t.Fatal("Close retained own evidence or invalidated unrelated observation")
	}
	requireFilesystemObservationInactive(t, first)
}

func filesystemObservationHintHandler(hints <-chan struct{}) protocol.Handler {
	return func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if err := emit(filesystemObservationReady(request.GetFilesystemObserve().GetTarget())); err != nil {
			return err
		}
		select {
		case <-hints:
			if err := emit(filesystemObservationDirty(request.GetFilesystemObserve().GetTarget(), 2)); err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		<-ctx.Done()
		return ctx.Err()
	}
}

func mustFilesystemObservationCheckpoint(
	t *testing.T, subscription *client.FilesystemObservationSubscription,
) client.FilesystemObservationCheckpoint {
	t.Helper()
	checkpoint, ok := subscription.Checkpoint()
	if !ok {
		t.Fatal("live observation has no checkpoint")
	}
	return checkpoint
}

func TestFilesystemObserveTerminalAndEOFNeverEstablishOrRetainEvidence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		ready    bool
		terminal bool
	}{
		{name: "before Ready/EOF"},
		{name: "before Ready/native status", terminal: true},
		{name: "after Ready/EOF", ready: true},
		{name: "after Ready/native status", ready: true, terminal: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, filesystemObservationTerminalHandler(test.ready, test.terminal))
			subscription := openFilesystemObservation(ctx, t, sdk, filesystemObservationRequest())
			var checkpoint client.FilesystemObservationCheckpoint
			if test.ready {
				if _, err := subscription.Recv(ctx); err != nil {
					t.Fatal(err)
				}
				checkpoint = mustFilesystemObservationCheckpoint(t, subscription)
			}
			batch, err := subscription.Recv(ctx)
			if batch != nil {
				t.Fatalf("terminal observation returned a batch: %v", batch)
			}
			requireFilesystemCode(t, err, v1.Code_RESYNC_REQUIRED)
			var status *client.Error
			if test.terminal && (!errors.As(err, &status) || status.Message != "native attachment lost") {
				t.Fatalf("native typed status changed: %v", err)
			}
			if subscription.UnchangedSince(checkpoint) {
				t.Fatal("terminal source retained evidence")
			}
			requireFilesystemObservationInactive(t, subscription)
		})
	}
}

func filesystemObservationTerminalHandler(ready, terminal bool) protocol.Handler {
	return func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		if ready {
			if err := emit(filesystemObservationReady(filesystemTestTarget())); err != nil {
				return err
			}
		}
		if terminal {
			return &protocol.Error{Code: v1.Code_RESYNC_REQUIRED, Message: "native attachment lost"}
		}
		return nil
	}
}

func TestFilesystemObserveCancellationInvalidatesEvidenceAndKeepsUnaryAlive(t *testing.T) {
	t.Parallel()
	canceled := make(chan struct{})
	sdk, ctx := pipeClient(t, func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetOperation() != v1.Operation_OPERATION_FILESYSTEM_OBSERVE {
			return emit(event(v1.EventKind_SNAPSHOT, 1, processRecord("other", 42, 1, "other")))
		}
		if err := emit(filesystemObservationReady(request.GetFilesystemObserve().GetTarget())); err != nil {
			return err
		}
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	})
	observationCtx, cancel := context.WithCancel(ctx)
	subscription := openFilesystemObservation(observationCtx, t, sdk, filesystemObservationRequest())
	if _, err := subscription.Recv(ctx); err != nil {
		t.Fatal(err)
	}
	checkpoint := mustFilesystemObservationCheckpoint(t, subscription)
	cancel()
	if subscription.UnchangedSince(checkpoint) {
		t.Fatal("canceled lifetime retained checkpoint without another receive")
	}
	requireFilesystemObservationInactive(t, subscription)
	if batch, err := subscription.Recv(ctx); batch != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled observation: %v, %v", batch, err)
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("stream cancellation did not reach native owner")
	}
	batch, err := sdk.Processes(ctx)
	if err != nil || len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetId() != "other" {
		t.Fatalf("observation cancellation killed another operation: %v, %v", batch, err)
	}
}

func TestFilesystemObserveCannotEnterGenericUnaryOrWatchRequests(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		calls.Add(1)
		return emit(event(v1.EventKind_SNAPSHOT, 1))
	})
	opaqueOperation := &v1.Request{Probe: "filesystem.observe"}
	opaqueOperation.ProtoReflect().SetUnknown([]byte{0x10, 0x07})
	opaqueSelector := &v1.Request{Probe: "processes"}
	opaqueSelector.ProtoReflect().SetUnknown([]byte{0x8a, 0x01, 0x00})
	for _, request := range []*v1.Request{
		{Probe: "filesystem.observe", Operation: v1.Operation_OPERATION_FILESYSTEM_OBSERVE},
		{Probe: "processes", FilesystemObserve: filesystemObservationRequest()},
		{Probe: "processes", Operation: v1.Operation_WATCH, FilesystemObserve: filesystemObservationRequest()},
		opaqueOperation,
		opaqueSelector,
	} {
		if batch, err := sdk.Call(ctx, request); batch != nil {
			t.Fatalf("observation escaped unary admission: %v", batch)
		} else {
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		}
		if stream, err := sdk.Watch(ctx, request); stream != nil {
			t.Fatal("observation escaped typed stream admission")
		} else {
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid SDK requests reached protocol handler")
	}
	if _, err := sdk.Processes(ctx); err != nil || calls.Load() != 1 {
		t.Fatalf("admission rejected unrelated operation: %v", err)
	}
}

func TestFilesystemObserveContaminationRejectedByUnaryConsumersAndView(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"telemetry", "filesystem", "service control", "packages", "package providers"} {
		t.Run(operation, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					batch := event(v1.EventKind_SNAPSHOT, 1)
					batch.FilesystemObservation = filesystemObservationReady(
						filesystemTestTarget(),
					).GetFilesystemObservation()
					return emit(batch)
				},
			)
			var err error
			switch operation {
			case "telemetry":
				_, err = sdk.Processes(ctx)
			case "filesystem":
				_, err = sdk.FilesystemRoots(ctx)
			case "service control":
				_, err = sdk.ServiceInspect(
					ctx,
					&v1.ServiceControlInspectRequest{Manager: "systemd", Scope: "system", Unit: "example.service"},
				)
			case "packages":
				_, err = sdk.Packages(ctx)
			case "package providers":
				_, err = sdk.PackageProviders(ctx)
			}
			requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
	var view client.View
	batch := event(v1.EventKind_SNAPSHOT_START, 1)
	batch.FilesystemObservation = filesystemObservationReady(filesystemTestTarget()).GetFilesystemObservation()
	if err := view.Apply(batch); !errors.Is(err, client.ErrResync) {
		t.Fatalf("observation contaminated telemetry View: %v", err)
	}
}

func TestFilesystemObserveContaminationRejectedByGenericReceivers(t *testing.T) {
	t.Parallel()
	for _, drain := range []bool{false, true} {
		name := "Recv"
		if drain {
			name = "RecvBatch"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					batch := event(v1.EventKind_SNAPSHOT_START, 1)
					batch.FilesystemObservation = filesystemObservationReady(
						filesystemTestTarget(),
					).GetFilesystemObservation()
					return emit(batch)
				},
			)
			subscription, err := sdk.Watch(ctx, &v1.Request{Probe: "processes", Operation: v1.Operation_WATCH})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = subscription.Close() })
			if drain {
				var batches []*v1.Batch
				batches, err = subscription.RecvBatch(ctx)
				if batches != nil {
					t.Fatalf("mixed-domain batch escaped generic drain: %v", batches)
				}
			} else {
				var batch *v1.Batch
				batch, err = subscription.Recv(ctx)
				if batch != nil {
					t.Fatalf("mixed-domain batch escaped generic receive: %v", batch)
				}
			}
			requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestFilesystemObservePreservesNativeAdmissionErrors(t *testing.T) {
	t.Parallel()
	for _, code := range []v1.Code{
		v1.Code_PERMISSION_DENIED, v1.Code_POLICY_DENIED, v1.Code_UNSUPPORTED, v1.Code_RESOURCE_EXHAUSTED,
	} {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
				return &protocol.Error{Code: code, Message: "native observation denied"}
			})
			subscription := openFilesystemObservation(ctx, t, sdk, filesystemObservationRequest())
			batch, err := subscription.Recv(ctx)
			if batch != nil {
				t.Fatalf("native admission error returned a batch: %v", batch)
			}
			requireFilesystemCode(t, err, code)
			var status *client.Error
			if !errors.As(err, &status) || status.Message != "native observation denied" {
				t.Fatalf("native admission status changed: %v", err)
			}
			requireFilesystemObservationInactive(t, subscription)
		})
	}
}
