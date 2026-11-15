package runtime

import (
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func runtimeReconciliationRequest() *v1.Request {
	request := runtimeObservationRequest()
	request.FilesystemObserve.ContractVersion = 2
	request.FilesystemObserve.Reconciliation = &v1.FilesystemReconciliationOptions{
		Projection: v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES,
	}
	return request
}

func runtimeReconciliationLimits() *v1.FilesystemReconciliationLimits {
	return &v1.FilesystemReconciliationLimits{
		MaxEntries: 2048, MaxStateBytes: 512 * 1024, MaxRecords: 8192,
		MaxInspections: 4096, MaxNativeCalls: 16384, MaxElapsedMs: 2000, MaxPasses: 2,
	}
}

func TestFilesystemObservationAcceptsExplicitVersionSelection(t *testing.T) {
	t.Parallel()
	requests := map[string]*v1.Request{
		"version 1 invalidation":   runtimeObservationRequest(),
		"version 2 default bounds": runtimeReconciliationRequest(),
		"version 2 lowered bounds": runtimeReconciliationRequest(),
	}
	requests["version 2 lowered bounds"].FilesystemObserve.Reconciliation = &v1.FilesystemReconciliationOptions{
		Projection: v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES,
		MaxEntries: 1, MaxStateBytes: 1024, MaxRecords: 2, MaxInspections: 1,
		MaxNativeCalls: 4, MaxElapsedMs: 100, MaxPasses: 1,
	}
	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := validate(request); err != nil {
				t.Fatalf("explicit version envelope rejected: %v", err)
			}
		})
	}
}

func TestFilesystemObservationRejectsImplicitReconciliationBeforeDispatch(t *testing.T) {
	t.Parallel()
	mutations := map[string]func(*v1.Request){
		"version 1 empty options": func(request *v1.Request) {
			request.FilesystemObserve.ContractVersion = 1
			request.FilesystemObserve.Reconciliation = &v1.FilesystemReconciliationOptions{}
		},
		"version 1 selected projection": func(request *v1.Request) {
			request.FilesystemObserve.ContractVersion = 1
		},
		"version 2 missing options": func(request *v1.Request) {
			request.FilesystemObserve.Reconciliation = nil
		},
		"unspecified projection": func(request *v1.Request) {
			request.FilesystemObserve.Reconciliation.Projection =
				v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_UNSPECIFIED
		},
		"unknown projection": func(request *v1.Request) {
			request.FilesystemObserve.Reconciliation.Projection = v1.FilesystemReconciliationProjection(2)
		},
		"unknown options": func(request *v1.Request) {
			request.GetFilesystemObserve().GetReconciliation().ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"telemetry selector": func(request *v1.Request) { request.Id = "telemetry-record" },
		"unary payload": func(request *v1.Request) {
			request.Filesystem = &v1.FilesystemRequest{}
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := runtimeReconciliationRequest()
			mutate(request)
			runtimeRejectObservationBeforeDispatch(t, request)
		})
	}
}

func TestFilesystemObservationRejectsUnknownSelectionFieldsForBothVersions(t *testing.T) {
	t.Parallel()
	mutations := map[string]func(*v1.Request){
		"unknown envelope": func(request *v1.Request) {
			request.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"unknown request": func(request *v1.Request) {
			request.GetFilesystemObserve().ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"unknown target": func(request *v1.Request) {
			request.GetFilesystemObserve().GetTarget().ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"unknown root": func(request *v1.Request) {
			request.GetFilesystemObserve().GetTarget().GetRoot().ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"unknown path": func(request *v1.Request) {
			request.GetFilesystemObserve().GetTarget().GetPath().ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"missing target": func(request *v1.Request) { request.FilesystemObserve.Target = nil },
		"missing root":   func(request *v1.Request) { request.FilesystemObserve.Target.Root = nil },
		"missing path":   func(request *v1.Request) { request.FilesystemObserve.Target.Path = nil },
	}
	for _, version := range []uint32{1, 2} {
		for name, mutate := range mutations {
			t.Run(fmt.Sprintf("version %d/%s", version, name), func(t *testing.T) {
				t.Parallel()
				request := runtimeReconciliationRequest()
				request.FilesystemObserve.ContractVersion = version
				if version == 1 {
					request.FilesystemObserve.Reconciliation = nil
				}
				mutate(request)
				runtimeRejectObservationBeforeDispatch(t, request)
			})
		}
	}
}

func runtimeRejectObservationBeforeDispatch(t *testing.T, request *v1.Request) {
	t.Helper()
	engine := &Runtime{ctx: t.Context()}
	emitted := false
	err := engine.Handle(t.Context(), request, func(*v1.Batch) error {
		emitted = true
		return nil
	})
	runtimeTestCode(t, err, v1.Code_INVALID_ARGUMENT)
	if emitted || engine.active.Load() != 0 || len(engine.groups) != 0 || engine.collections.Load() != 0 {
		t.Fatal("invalid observation request admitted native or telemetry work")
	}
}

func runtimeReconciliationBatches() map[string]*v1.Batch {
	ready := runtimeObservationBatch()
	ready.FilesystemObservation.ContractVersion = 2
	ready.GetFilesystemObservation().GetReady().Reconciliation = runtimeReconciliationLimits()
	dirty := proto.CloneOf(ready)
	dirty.Sequence = 2
	dirty.FilesystemObservation.Update = &v1.FilesystemObservation_DirectoryDirty{
		DirectoryDirty: &v1.FilesystemDirectoryDirty{},
	}
	start := proto.CloneOf(ready)
	start.Sequence = 3
	start.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationStart{
		ReconciliationStart: &v1.FilesystemReconciliationStart{
			Epoch: 2, PreviousEpoch: 1, CollectionStartUnixNano: 10,
		},
	}
	entries := proto.CloneOf(ready)
	entries.Sequence = 4
	entries.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEntries{
		ReconciliationEntries: &v1.FilesystemReconciliationEntries{
			Epoch: 2,
			Entries: []*v1.FilesystemEntry{{
				Name: []byte("observed"), DisplayName: "observed", AccessibleName: true,
				Type: v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
			}},
			Removals: []*v1.FilesystemNameAbsence{
				{
					NativeName:          []byte("absent"),
					Proof:               v1.FilesystemNameAbsenceProof_FILESYSTEM_NAME_ABSENCE_PROOF_HELD_PARENT_NOFOLLOW_ENOENT,
					LookupStartUnixNano: 20,
					LookupEndUnixNano:   21,
				},
			},
		},
	}
	end := proto.CloneOf(ready)
	end.Sequence = 5
	end.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEnd{
		ReconciliationEnd: &v1.FilesystemReconciliationEnd{
			Epoch: 2, EntryCount: 1, UpsertCount: 1, RemovalCount: 1, CollectionEndUnixNano: 30,
			EnumerationComplete: true, RemovalChecksComplete: true, Records: 2, Inspections: 1, NativeCalls: 5,
		},
	}
	return map[string]*v1.Batch{"ready": ready, "dirty": dirty, "start": start, "entries": entries, "end": end}
}

func TestFilesystemReconciliationForwardingAddsOnlyInstance(t *testing.T) {
	t.Parallel()
	for name, native := range runtimeReconciliationBatches() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			engine := &Runtime{instance: "runtime-instance"}
			before := proto.CloneOf(native)
			want := proto.CloneOf(native)
			want.InstanceId = engine.instance
			var forwarded *v1.Batch
			err := engine.emitFilesystemObservation(native, func(batch *v1.Batch) error {
				forwarded = batch
				return nil
			})
			if err != nil || !proto.Equal(forwarded, want) || !proto.Equal(native, before) {
				t.Fatalf(
					"runtime changed reconciliation facts: forwarded=%v native=%v error=%v",
					forwarded,
					native,
					err,
				)
			}
			if len(engine.groups) != 0 || engine.snapshotBytes != 0 || engine.publicationBytes != 0 ||
				engine.collections.Load() != 0 {
				t.Fatal("reconciliation entered telemetry publication or retained history")
			}
		})
	}
}

func TestFilesystemObservationVersionOneRejectsKnownReconciliationFields(t *testing.T) {
	t.Parallel()
	batches := runtimeReconciliationBatches()
	delete(batches, "dirty")
	for name, batch := range batches {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			batch.FilesystemObservation.ContractVersion = 1
			runtimeRejectObservationOutput(t, batch)
		})
	}
}

func TestFilesystemReconciliationRejectsUnknownNativeFields(t *testing.T) {
	t.Parallel()
	selectors := map[string]func(map[string]*v1.Batch) proto.Message{
		"observation": func(batches map[string]*v1.Batch) proto.Message {
			return batches["ready"].GetFilesystemObservation()
		},
		"target": func(batches map[string]*v1.Batch) proto.Message {
			return batches["ready"].GetFilesystemObservation().GetTarget()
		},
		"ready": func(batches map[string]*v1.Batch) proto.Message {
			return batches["ready"].GetFilesystemObservation().GetReady()
		},
		"limits": func(batches map[string]*v1.Batch) proto.Message {
			return batches["ready"].GetFilesystemObservation().GetReady().GetReconciliation()
		},
		"dirty": func(batches map[string]*v1.Batch) proto.Message {
			return batches["dirty"].GetFilesystemObservation().GetDirectoryDirty()
		},
		"start": func(batches map[string]*v1.Batch) proto.Message {
			return batches["start"].GetFilesystemObservation().GetReconciliationStart()
		},
		"entries": func(batches map[string]*v1.Batch) proto.Message {
			return batches["entries"].GetFilesystemObservation().GetReconciliationEntries()
		},
		"entry": func(batches map[string]*v1.Batch) proto.Message {
			return batches["entries"].GetFilesystemObservation().GetReconciliationEntries().GetEntries()[0]
		},
		"absence": func(batches map[string]*v1.Batch) proto.Message {
			return batches["entries"].GetFilesystemObservation().GetReconciliationEntries().GetRemovals()[0]
		},
		"end": func(batches map[string]*v1.Batch) proto.Message {
			return batches["end"].GetFilesystemObservation().GetReconciliationEnd()
		},
	}
	for name, selectMessage := range selectors {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			batches := runtimeReconciliationBatches()
			selectMessage(batches).ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
			rejected := 0
			for _, batch := range batches {
				if !validFilesystemObservation(batch.GetFilesystemObservation()) {
					runtimeRejectObservationOutput(t, batch)
					rejected++
				}
			}
			if rejected != 1 {
				t.Fatalf("unknown nested native field rejected %d batches; want 1", rejected)
			}
		})
	}
}

func TestFilesystemReconciliationRejectsInvalidProjectionAndTelemetry(t *testing.T) {
	t.Parallel()
	mutations := map[string]func(*v1.Batch){
		"entry metadata": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReconciliationEntries().Entries[0].Metadata = &v1.FilesystemMetadata{}
		},
		"entry metadata status": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReconciliationEntries().Entries[0].MetadataStatus =
				v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE
		},
		"unknown entry type": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReconciliationEntries().Entries[0].Type = v1.FilesystemEntryType(6)
		},
		"missing absence proof": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReconciliationEntries().Removals[0].Proof =
				v1.FilesystemNameAbsenceProof_FILESYSTEM_NAME_ABSENCE_PROOF_UNSPECIFIED
		},
		"unknown absence proof": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReconciliationEntries().Removals[0].Proof = v1.FilesystemNameAbsenceProof(
				2,
			)
		},
		"nil entry": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReconciliationEntries().Entries[0] = nil
		},
		"nil absence": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReconciliationEntries().Removals[0] = nil
		},
		"telemetry records":  func(batch *v1.Batch) { batch.Records = []*v1.Record{{Id: "record"}} },
		"telemetry metadata": func(batch *v1.Batch) { batch.Metadata = &v1.Metadata{} },
		"telemetry source":   func(batch *v1.Batch) { batch.SourceType = eventSourceMode },
		"unary result":       func(batch *v1.Batch) { batch.Filesystem = &v1.FilesystemResult{} },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			batch := runtimeReconciliationBatches()["entries"]
			mutate(batch)
			runtimeRejectObservationOutput(t, batch)
		})
	}
}

func TestFilesystemReconciliationRequiresEffectiveReadyBounds(t *testing.T) {
	t.Parallel()
	for _, limits := range []*v1.FilesystemReconciliationLimits{nil, {}} {
		t.Run(fmt.Sprintf("%v", limits), func(t *testing.T) {
			t.Parallel()
			batch := runtimeReconciliationBatches()["ready"]
			batch.GetFilesystemObservation().GetReady().Reconciliation = limits
			runtimeRejectObservationOutput(t, batch)
		})
	}
}

func runtimeRejectObservationOutput(t *testing.T, batch *v1.Batch) {
	t.Helper()
	engine := &Runtime{instance: "runtime-instance"}
	err := engine.emitFilesystemObservation(batch, func(*v1.Batch) error {
		t.Error("invalid native observation reached transport")
		return nil
	})
	runtimeTestCode(t, err, v1.Code_INTERNAL)
}
