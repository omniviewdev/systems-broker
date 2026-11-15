package filesystem

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicfilesystem "github.com/omniviewdev/systems-broker/pkg/filesystem"
)

func TestObservationRejectsInvalidSelectionBeforeNativeLookup(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(*v1.FilesystemObserveRequest)
		code   v1.Code
	}{
		{
			"missing-version",
			func(request *v1.FilesystemObserveRequest) { request.ContractVersion = 0 },
			v1.Code_UNSUPPORTED,
		},
		{
			"unknown-version",
			func(request *v1.FilesystemObserveRequest) {
				request.ContractVersion = reconciliationContractVersion + 1
			},
			v1.Code_UNSUPPORTED,
		},
		{
			"missing-target",
			func(request *v1.FilesystemObserveRequest) { request.Target = nil },
			v1.Code_INVALID_ARGUMENT,
		},
		{
			"missing-root",
			func(request *v1.FilesystemObserveRequest) { request.GetTarget().Root = nil },
			v1.Code_INVALID_ARGUMENT,
		},
		{
			"missing-path",
			func(request *v1.FilesystemObserveRequest) { request.GetTarget().Path = nil },
			v1.Code_INVALID_ARGUMENT,
		},
		{
			"unknown-root",
			func(request *v1.FilesystemObserveRequest) { request.GetTarget().GetRoot().Id = "other" },
			v1.Code_POLICY_DENIED,
		},
		{
			"root-generation",
			func(request *v1.FilesystemObserveRequest) { request.GetTarget().GetRoot().Generation = "old" },
			v1.Code_STALE_IDENTITY,
		},
		{"encoding", func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().GetPath().Encoding = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED
		}, v1.Code_INVALID_ARGUMENT},
		{"parent-component", func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().GetPath().Components = [][]byte{[]byte("..")}
		}, v1.Code_INVALID_ARGUMENT},
		{"path-not-components", func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().GetPath().Components = [][]byte{[]byte("child/nested")}
		}, v1.Code_INVALID_ARGUMENT},
		{"depth", func(request *v1.FilesystemObserveRequest) {
			for range observationPathLimit + 1 {
				request.GetTarget().GetPath().Components = append(
					request.GetTarget().GetPath().GetComponents(),
					[]byte("child"),
				)
			}
		}, v1.Code_INVALID_ARGUMENT},
		{"request-projection", func(request *v1.FilesystemObserveRequest) {
			request.ProtoReflect().SetUnknown([]byte{0x98, 0x06, 0x01})
		}, v1.Code_INVALID_ARGUMENT},
		{"target-projection", func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().ProtoReflect().SetUnknown([]byte{0x98, 0x06, 0x01})
		}, v1.Code_INVALID_ARGUMENT},
		{"root-projection", func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().GetRoot().ProtoReflect().SetUnknown([]byte{0x98, 0x06, 0x01})
		}, v1.Code_INVALID_ARGUMENT},
		{"path-projection", func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().GetPath().ProtoReflect().SetUnknown([]byte{0x98, 0x06, 0x01})
		}, v1.Code_INVALID_ARGUMENT},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			native := observationRoot(observationNative())
			service, root := observationService(t, native, true)
			request := observationRequest(root)
			test.change(request)
			err := service.Observe(t.Context(), request, observationBufferBytes,
				func(*v1.Batch) error { t.Error("invalid request emitted observation"); return nil })
			schedulerCode(t, err, test.code)
			if native.calls.Load() != 0 || native.scans.Load() != 0 {
				t.Fatal("invalid selection reached native lookup")
			}
			observationCharges(t, service, 0, 0, nativeRootDescriptors)
		})
	}
}

func TestObservationAuthorityAndSupportStaySeparate(t *testing.T) {
	t.Parallel()
	native := observationRoot(observationNative())
	service, root := observationService(t, native, false)
	root.readContent = true
	err := service.Observe(t.Context(), observationRequest(root), observationBufferBytes, func(*v1.Batch) error {
		t.Error("content grant enabled metadata observation")
		return nil
	})
	schedulerCode(t, err, v1.Code_POLICY_DENIED)
	if native.calls.Load() != 0 || native.scans.Load() != 0 {
		t.Fatal("denied observation looked up native target")
	}
	result, err := service.discoverRoots(observationBufferBytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := result.GetRoots()
	discovered := roots.GetRoots()[0]
	if discovered.GetObserveMetadataAllowed() || !discovered.GetObserveMetadataSupported() ||
		discovered.GetObserveMetadataReason() != "" || roots.GetMaxObservations() != observationStreamLimit ||
		roots.GetMaxObservationPathComponents() != observationPathLimit {
		t.Fatal("root discovery merged observation support and authority or omitted effective limits")
	}
	if service.ObservationCapability().GetStatus() != v1.CapabilityStatus_CAP_POLICY_DENIED {
		t.Fatal("probe inferred observation authority from content grant")
	}
	unsupported := &observationReadRoot{}
	other, otherRoot := observationService(t, unsupported, true)
	schedulerCode(t, other.Observe(t.Context(), observationRequest(otherRoot), observationBufferBytes,
		func(*v1.Batch) error { t.Error("unsupported backend emitted"); return nil }), v1.Code_UNSUPPORTED)
	result, err = other.discoverRoots(observationBufferBytes)
	if err != nil {
		t.Fatal(err)
	}
	discovered = result.GetRoots().GetRoots()[0]
	if !discovered.GetObserveMetadataAllowed() || discovered.GetObserveMetadataSupported() ||
		discovered.GetObserveMetadataReason() == "" || unsupported.scans.Load() != 0 ||
		other.ObservationCapability().GetStatus() != v1.CapabilityStatus_UNSUPPORTED_OS {
		t.Fatal("read backend became an observation stub or hid independent authority")
	}
}

func TestObservationStoresExplicitStartupAuthority(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("native filesystem root backend unavailable on this OS")
	}
	grants := []publicfilesystem.RootGrant{{ID: "owned", Path: t.TempDir(), ObserveMetadata: true}}
	service, err := New(t.Context(), Options{Roots: grants})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := service.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	grants[0].ObserveMetadata = false
	if !service.rootOrder[0].observeMetadata || service.rootOrder[0].readContent {
		t.Fatal("held observation authority changed with caller grant or enabled file content")
	}
}

func TestObservationReadyAndDirtyOwnExactTargetWithoutScanning(t *testing.T) {
	t.Parallel()
	native := observationNative()
	backend := observationRoot(native)
	service, root := observationService(t, backend, true)
	resume, release := observationGate(t)
	request := observationRequest(root)
	request.GetTarget().GetPath().Components = [][]byte{{0xff, 'x'}}
	original := proto.CloneOf(request.GetTarget())
	batches := make(chan *v1.Batch, observationStreamLimit)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	result := make(chan error, 1)
	go func() {
		result <- service.Observe(ctx, request, observationBufferBytes, func(batch *v1.Batch) error {
			batches <- batch
			if batch.GetSequence() == 1 {
				<-resume
			}
			return nil
		})
	}()
	ready := observationReceive(t, batches)
	source := observationSource(t, service)
	generation := ready.GetSourceGeneration()
	observationOnlyEnvelope(t, ready, 1, generation)
	attachment := ready.GetFilesystemObservation().GetReady()
	if attachment.GetBackend() != native.evidence.backend ||
		!bytes.Equal(attachment.GetDirectoryIdentity(), native.evidence.directoryIdentity) ||
		attachment.GetMaxObservations() != observationStreamLimit ||
		attachment.GetMaxPathComponents() != observationPathLimit || len(attachment.GetLimitations()) == 0 {
		t.Fatal("Ready omitted native identity or enforced limits")
	}
	request.GetTarget().GetPath().GetComponents()[0][0] = 'r'
	ready.GetFilesystemObservation().GetTarget().GetPath().GetComponents()[0][0] = 'e'
	attachment.GetDirectoryIdentity()[0] = 'e'
	attachment.Limitations[0] = "emitter changed evidence"
	observationReceive(t, native.runEntered)
	observationSend(t, native, maxPageLimit, nil)
	if !source.dirty.Load() || len(source.wake) != 1 {
		t.Fatal("blocked Ready did not coalesce native dirtiness into one bounded flag")
	}
	release()
	dirty := observationReceive(t, batches)
	observationOnlyEnvelope(t, dirty, 2, generation)
	if dirty.GetFilesystemObservation().GetDirectoryDirty() == nil ||
		!proto.Equal(dirty.GetFilesystemObservation().GetTarget(), original) ||
		!bytes.Equal(native.evidence.directoryIdentity, []byte("held-directory")) {
		t.Fatal("emitter or request mutation changed immutable native selection or evidence")
	}
	cancel()
	if err := observationReceive(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled observation returned %v", err)
	}
	observationReceive(t, source.done)
	if native.validations.Load() != 2 || backend.scans.Load() != 0 || native.closeOrderWrong.Load() {
		t.Fatal("observation scanned, skipped rooted revalidation, or closed before native completion")
	}
	observationCharges(t, service, 0, 0, nativeRootDescriptors)
}

func TestObservationNativeEvidenceAndEncodedBudgetFailClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(*observationTestNative)
		budget int
		code   v1.Code
	}{
		{"encoded-budget", func(*observationTestNative) {}, 1, v1.Code_RESOURCE_EXHAUSTED},
		{
			"missing-backend",
			func(native *observationTestNative) { native.evidence.backend = "" },
			observationBufferBytes,
			v1.Code_INTERNAL,
		},
		{
			"backend-control",
			func(native *observationTestNative) { native.evidence.backend = "fake\n" },
			observationBufferBytes,
			v1.Code_INTERNAL,
		},
		{
			"backend-utf8",
			func(native *observationTestNative) { native.evidence.backend = string([]byte{0xff}) },
			observationBufferBytes,
			v1.Code_INTERNAL,
		},
		{
			"identity",
			func(native *observationTestNative) { native.evidence.directoryIdentity = make([]byte, 65) },
			observationBufferBytes,
			v1.Code_INTERNAL,
		},
		{
			"limitations",
			func(native *observationTestNative) { native.evidence.limitations = nil },
			observationBufferBytes,
			v1.Code_INTERNAL,
		},
		{
			"limitation-size",
			func(native *observationTestNative) { native.evidence.limitations = []string{strings.Repeat("x", 257)} },
			observationBufferBytes,
			v1.Code_INTERNAL,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			native := observationNative()
			test.change(native)
			service, root := observationService(t, observationRoot(native), true)
			var emitted atomic.Int32
			err := service.Observe(t.Context(), observationRequest(root), test.budget, func(*v1.Batch) error {
				emitted.Add(1)
				return nil
			})
			schedulerCode(t, err, test.code)
			observationReceive(t, native.closeEntered)
			service.observers.Wait()
			if emitted.Load() != 0 || native.closeCalls.Load() != 1 || native.closeOrderWrong.Load() {
				t.Fatal("invalid native evidence or oversize batch escaped fail-closed teardown")
			}
			observationCharges(t, service, 0, 0, nativeRootDescriptors)
		})
	}
}

func observationOnlyEnvelope(t *testing.T, batch *v1.Batch, sequence uint64, generation string) {
	t.Helper()
	if generation == "" || batch.GetSequence() != sequence || batch.GetSourceGeneration() != generation ||
		batch.GetFilesystemObservation().GetContractVersion() != observationContractVersion {
		t.Fatal("observation omitted its sole ordering envelope or required version")
	}
	other := proto.CloneOf(batch)
	other.FilesystemObservation = nil
	other.Sequence = 0
	other.SourceGeneration = ""
	if proto.Size(other) != 0 {
		t.Fatal("observation included telemetry, history, cursor, or another filesystem result")
	}
}

func TestObservationRevalidationAndSequenceLossAbortWithoutPublishing(t *testing.T) {
	t.Parallel()
	for _, exhausted := range []bool{false, true} {
		name := "identity"
		if exhausted {
			name = "sequence"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			native := observationNative()
			if !exhausted {
				native.validate = func(int32) error {
					return extension.Status(v1.Code_RESYNC_REQUIRED, "rooted identity changed")
				}
			}
			aborted := make(chan error, 1)
			ctx := extension.WithResponseAbort(t.Context(), func(err error) { aborted <- err })
			var emitted atomic.Int32
			source := &directoryObservation{
				ctx: ctx, cancel: func() {}, native: native, target: &v1.FilesystemTarget{},
				budget: observationBufferBytes, emit: func(*v1.Batch) error { emitted.Add(1); return nil },
			}
			if exhausted {
				source.sequence = ^uint64(0)
			}
			schedulerCode(t, source.publish(nil), v1.Code_RESYNC_REQUIRED)
			schedulerCode(t, observationReceive(t, aborted), v1.Code_RESYNC_REQUIRED)
			if emitted.Load() != 0 || source.dirty.Load() {
				t.Fatal("identity or sequence loss published a hint or retained dirtiness")
			}
		})
	}
}
