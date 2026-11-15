package filesystem

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestReconciliationNormalizesOnlyExplicitBoundedVersionTwo(t *testing.T) {
	t.Parallel()
	request := &v1.FilesystemObserveRequest{
		ContractVersion: reconciliationContractVersion,
		Reconciliation: &v1.FilesystemReconciliationOptions{
			Projection: v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES,
		},
	}
	configuration, err := normalizedReconciliation(request)
	if err != nil {
		t.Fatal(err)
	}
	limits := configuration.limits
	if limits.GetMaxEntries() != observationWorkMaxEntries ||
		limits.GetMaxStateBytes() != observationWorkMaxStateBytes ||
		limits.GetMaxRecords() != observationWorkMaxRecords ||
		limits.GetMaxInspections() != observationWorkMaxInspections ||
		limits.GetMaxNativeCalls() != observationWorkMaxNativeCalls ||
		limits.GetMaxElapsedMs() != observationWorkMaxElapsedMS ||
		limits.GetMaxPasses() != observationWorkMaxPasses {
		t.Fatal("zero options did not select every finite hard default")
	}
	lowered := proto.CloneOf(request)
	loweredOptions := lowered.GetReconciliation()
	loweredOptions.MaxEntries = 1
	loweredOptions.MaxStateBytes = 1
	loweredOptions.MaxRecords = 1
	loweredOptions.MaxInspections = 1
	loweredOptions.MaxNativeCalls = 1
	loweredOptions.MaxElapsedMs = 1
	loweredOptions.MaxPasses = 1
	configuration, err = normalizedReconciliation(lowered)
	limits = configuration.limits
	if err != nil || limits.GetMaxEntries() != 1 || limits.GetMaxStateBytes() != 1 || limits.GetMaxRecords() != 1 ||
		limits.GetMaxInspections() != 1 || limits.GetMaxNativeCalls() != 1 ||
		limits.GetMaxElapsedMs() != 1 || limits.GetMaxPasses() != 1 {
		t.Fatalf("caller-lowered finite options changed: %v", err)
	}
	cases := []struct {
		name string
		edit func(*v1.FilesystemObserveRequest)
		code v1.Code
	}{
		{"v1-options", func(r *v1.FilesystemObserveRequest) { r.ContractVersion = 1 }, v1.Code_INVALID_ARGUMENT},
		{
			"v2-missing-options",
			func(r *v1.FilesystemObserveRequest) { r.Reconciliation = nil },
			v1.Code_INVALID_ARGUMENT,
		},
		{
			"projection",
			func(r *v1.FilesystemObserveRequest) { r.GetReconciliation().Projection = 0 },
			v1.Code_INVALID_ARGUMENT,
		},
		{
			"unknown-projection",
			func(r *v1.FilesystemObserveRequest) { r.GetReconciliation().Projection = 17 },
			v1.Code_INVALID_ARGUMENT,
		},
		{"unknown-options", func(r *v1.FilesystemObserveRequest) {
			r.GetReconciliation().ProtoReflect().SetUnknown([]byte{0x98, 0x06, 0x01})
		}, v1.Code_INVALID_ARGUMENT},
		{
			"entries",
			func(r *v1.FilesystemObserveRequest) { r.GetReconciliation().MaxEntries = observationWorkMaxEntries + 1 },
			v1.Code_INVALID_ARGUMENT,
		},
		{"state", func(r *v1.FilesystemObserveRequest) {
			r.GetReconciliation().MaxStateBytes = observationWorkMaxStateBytes + 1
		}, v1.Code_INVALID_ARGUMENT},
		{
			"records",
			func(r *v1.FilesystemObserveRequest) { r.GetReconciliation().MaxRecords = observationWorkMaxRecords + 1 },
			v1.Code_INVALID_ARGUMENT,
		},
		{"inspections", func(r *v1.FilesystemObserveRequest) {
			r.GetReconciliation().MaxInspections = observationWorkMaxInspections + 1
		}, v1.Code_INVALID_ARGUMENT},
		{"calls", func(r *v1.FilesystemObserveRequest) {
			r.GetReconciliation().MaxNativeCalls = observationWorkMaxNativeCalls + 1
		}, v1.Code_INVALID_ARGUMENT},
		{
			"elapsed",
			func(r *v1.FilesystemObserveRequest) {
				r.GetReconciliation().MaxElapsedMs = observationWorkMaxElapsedMS + 1
			},
			v1.Code_INVALID_ARGUMENT,
		},
		{
			"passes",
			func(r *v1.FilesystemObserveRequest) { r.GetReconciliation().MaxPasses = observationWorkMaxPasses + 1 },
			v1.Code_INVALID_ARGUMENT,
		},
		{"version", func(r *v1.FilesystemObserveRequest) { r.ContractVersion = 3 }, v1.Code_UNSUPPORTED},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			changed := proto.CloneOf(request)
			test.edit(changed)
			_, normalizeErr := normalizedReconciliation(changed)
			schedulerCode(t, normalizeErr, test.code)
		})
	}
	legacy, legacyErr := normalizedReconciliation(&v1.FilesystemObserveRequest{ContractVersion: 1})
	if legacyErr != nil || legacy.limits != nil {
		t.Fatal("version-one invalidations gained reconciliation defaults")
	}
}

func TestReconciliationDiscoveryDoesNotGrantAuthority(t *testing.T) {
	t.Parallel()
	native := reconciliationNative()
	service, root, backend := reconciliationService(t, native, false)
	result, err := service.discoverRoots(observationBufferBytes)
	if err != nil {
		t.Fatal(err)
	}
	roots := result.GetRoots()
	if !roots.GetRoots()[0].GetReconciliationSupported() || roots.GetRoots()[0].GetObserveMetadataAllowed() ||
		roots.GetMaxReconciliationEntries() != observationWorkMaxEntries ||
		roots.GetMaxReconciliationStateBytes() != observationWorkMaxStateBytes {
		t.Fatal("discovery merged backend reconciliation support with observation authority")
	}
	schedulerCode(t, service.Observe(t.Context(), reconciliationRequest(root), observationBufferBytes,
		func(*v1.Batch) error { t.Error("denied reconciliation emitted"); return nil }), v1.Code_POLICY_DENIED)
	root.observeMetadata = true
	backend.supported = false
	schedulerCode(t, service.Observe(t.Context(), reconciliationRequest(root), observationBufferBytes,
		func(*v1.Batch) error { t.Error("unsupported reconciliation emitted"); return nil }), v1.Code_UNSUPPORTED)
	if backend.calls.Load() != 0 || backend.scans.Load() != 0 {
		t.Fatal("discovery or rejection opened a native attachment or enumerated a directory")
	}
}

func TestReconciliationBaselineAndVerifiedDiffKeepHeldBindings(t *testing.T) {
	t.Parallel()
	first := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{
		reconciliationEntry("a", v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE),
		reconciliationEntry("b", v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY),
		reconciliationEntry("c", v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK),
	}}
	first.entries[0].Metadata = &v1.FilesystemMetadata{}
	first.entries[0].MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE
	second := &reconciliationTestDirectory{
		entries: []*v1.FilesystemEntry{
			reconciliationEntry("a", v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY),
			reconciliationEntry("d", v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER),
		},
		bindings: map[string]*v1.FilesystemEntry{
			"b": reconciliationEntry("b", v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK),
		},
	}
	native := reconciliationNative(first, second)
	service, root, _ := reconciliationService(t, native, true)
	batches, results, cancel := runReconciliation(t, service, reconciliationRequest(root), nil)
	baseline := reconciliationCommit(t, batches)
	checkReconciliationBaselineProjection(t, baseline)
	observationSend(t, native.observationTestNative, 1, nil)
	diff := reconciliationCommit(t, batches)
	checkReconciliationHeldBindingsDiff(t, diff)
	if len(second.lookups) != 2 || first.closed.Load() != 1 || second.closed.Load() != 1 {
		t.Fatal("EOF became deletion, DTO mutation changed baseline, or an iterator remained open")
	}
	cancel()
	if err := observationReceive(t, results); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func checkReconciliationBaselineProjection(t *testing.T, baseline []*v1.Batch) {
	t.Helper()
	ready := baseline[0].GetFilesystemObservation().GetReady()
	start := baseline[1].GetFilesystemObservation().GetReconciliationStart()
	end := baseline[len(baseline)-1].GetFilesystemObservation().GetReconciliationEnd()
	if ready.GetReconciliation().GetMaxEntries() != observationWorkMaxEntries || start.GetEpoch() != 1 ||
		!start.GetBaseline() || start.GetPreviousEpoch() != 0 || end.GetEntryCount() != 3 ||
		end.GetUpsertCount() != 3 || end.GetRemovalCount() != 0 || end.GetRecords() != 3 ||
		end.GetInspections() != 0 || end.GetNativeCalls() != 6 {
		t.Fatal("baseline omitted explicit effective bounds or complete cycle evidence")
	}
	for _, batch := range baseline {
		for _, entry := range batch.GetFilesystemObservation().GetReconciliationEntries().GetEntries() {
			if entry.GetMetadata() != nil || entry.GetMetadataStatus() != 0 || !entry.GetAccessibleName() ||
				entry.GetDisplayName() == "" {
				t.Fatal("names/types projection leaked metadata or unsafe presentation")
			}
			entry.GetName()[0] = 'x' // Delivered DTO mutation cannot change the broker baseline.
		}
	}
}

func checkReconciliationHeldBindingsDiff(t *testing.T, diff []*v1.Batch) {
	t.Helper()
	if diff[0].GetFilesystemObservation().GetDirectoryDirty() == nil {
		t.Fatal("native hint did not publish DirectoryDirty before reconciliation")
	}
	start := diff[1].GetFilesystemObservation().GetReconciliationStart()
	end := diff[len(diff)-1].GetFilesystemObservation().GetReconciliationEnd()
	if start.GetBaseline() || start.GetPreviousEpoch() != 1 || start.GetEpoch() != 2 ||
		end.GetEntryCount() != 3 || end.GetUpsertCount() != 3 || end.GetRemovalCount() != 1 ||
		end.GetRecords() != 2 || end.GetInspections() != 2 || end.GetNativeCalls() != 8 ||
		!end.GetEnumerationComplete() || !end.GetRemovalChecksComplete() || end.GetNotificationsObservedDuringScan() {
		t.Fatal("diff lost held binding recovery, verified removal, or cumulative work evidence")
	}
	upserts := make(map[string]bool)
	removals := 0
	for _, batch := range diff {
		chunk := batch.GetFilesystemObservation().GetReconciliationEntries()
		for _, entry := range chunk.GetEntries() {
			upserts[string(entry.GetName())] = true
		}
		for _, proof := range chunk.GetRemovals() {
			removals++
			checkReconciliationAbsenceInterval(t, proof, start, end)
		}
	}
	if len(upserts) != 3 || !upserts["a"] || !upserts["b"] || !upserts["d"] || removals != 1 {
		t.Fatal("diff lost a held binding or removed a name without its exact proof")
	}
}

func checkReconciliationAbsenceInterval(
	t *testing.T,
	proof *v1.FilesystemNameAbsence,
	start *v1.FilesystemReconciliationStart,
	end *v1.FilesystemReconciliationEnd,
) {
	t.Helper()
	if string(proof.GetNativeName()) != "c" ||
		proof.GetProof() != v1.FilesystemNameAbsenceProof_FILESYSTEM_NAME_ABSENCE_PROOF_HELD_PARENT_NOFOLLOW_ENOENT ||
		proof.GetLookupStartUnixNano() < start.GetCollectionStartUnixNano() ||
		proof.GetLookupEndUnixNano() < proof.GetLookupStartUnixNano() ||
		proof.GetLookupEndUnixNano() > end.GetCollectionEndUnixNano() {
		t.Fatal("removal lacked held-parent no-follow absence interval evidence")
	}
}

func TestReconciliationNeverRemovesOnUnresolvedEOF(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		err     error
		binding *v1.FilesystemEntry
	}{
		{"permission", os.ErrPermission, nil},
		{"io", syscall.EIO, nil},
		{"unsupported", extension.Status(v1.Code_UNSUPPORTED, "unavailable"), nil},
		{"nil-binding", nil, nil},
		{"wrong-binding", nil, reconciliationEntry("different", v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			first := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{
				reconciliationEntry("retained", v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE),
			}}
			second := &reconciliationTestDirectory{
				bindings:   map[string]*v1.FilesystemEntry{"retained": test.binding},
				lookupErrs: map[string]error{"retained": test.err},
			}
			native := reconciliationNative(first, second)
			service, root, _ := reconciliationService(t, native, true)
			batches, results, _ := runReconciliation(t, service, reconciliationRequest(root), nil)
			reconciliationCommit(t, batches)
			source := observationSource(t, service)
			observationSend(t, native.observationTestNative, 1, nil)
			schedulerCode(t, observationReceive(t, results), v1.Code_RESYNC_REQUIRED)
			observationReceive(t, source.done)
			if source.committedEpoch != 1 || len(source.baseline.order) != 1 ||
				string(source.baseline.order[0].GetName()) != "retained" || second.closed.Load() != 1 {
				t.Fatal("unresolved proof changed the retained committed membership")
			}
			for len(batches) > 0 {
				update := observationReceive(t, batches).GetFilesystemObservation()
				if update.GetReconciliationStart() != nil || update.GetReconciliationEntries() != nil ||
					update.GetReconciliationEnd() != nil {
					t.Fatal("unresolved candidate published a transaction")
				}
			}
			reconciliationResources(t, service, 0, 0)
		})
	}
}

func TestReconciliationSharesBudgetAndStopsAfterTwoDirtyPasses(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		recordLimit uint32
		code        v1.Code
	}{
		{"two-dirty-passes", 0, v1.Code_RESYNC_REQUIRED},
		{"shared-record-budget", 1, v1.Code_RESOURCE_EXHAUSTED},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			first := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1)}}
			second := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1)}}
			native := reconciliationNative(first, second)
			for _, directory := range native.directories {
				directory.onNext = func() { observationSend(t, native.observationTestNative, 1, nil) }
			}
			service, root, _ := reconciliationService(t, native, true)
			request := reconciliationRequest(root)
			request.GetReconciliation().MaxRecords = test.recordLimit
			batches, results, _ := runReconciliation(t, service, request, nil)
			schedulerCode(t, observationReceive(t, results), test.code)
			service.observers.Wait()
			if native.opens.Load() != 2 || first.work != second.work ||
				first.work.records != min(uint32(2), first.work.limits.GetMaxRecords()) ||
				first.closed.Load() != 1 ||
				second.closed.Load() != 1 {
				t.Fatal("dirty retry reset its work budget, leaked an iterator, or exceeded two passes")
			}
			for len(batches) > 0 {
				update := observationReceive(t, batches).GetFilesystemObservation()
				if update.GetReconciliationStart() != nil || update.GetReconciliationEnd() != nil {
					t.Fatal("dirty or budget-exhausted candidate committed")
				}
			}
			reconciliationResources(t, service, 0, 0)
		})
	}
}

func TestReconciliationDirtyRetryCanCommitSkippedEpoch(t *testing.T) {
	t.Parallel()
	first := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("old", 1)}}
	second := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("observed", 2)}}
	native := reconciliationNative(first, second)
	first.onNext = func() { observationSend(t, native.observationTestNative, 1, nil) }
	service, root, _ := reconciliationService(t, native, true)
	batches, results, cancel := runReconciliation(t, service, reconciliationRequest(root), nil)
	transaction := reconciliationCommit(t, batches)
	starts := 0
	for _, batch := range transaction {
		if start := batch.GetFilesystemObservation().GetReconciliationStart(); start != nil {
			starts++
			if start.GetEpoch() != 2 || start.GetPreviousEpoch() != 0 || !start.GetBaseline() {
				t.Fatal("failed scan reused its epoch or became a committed baseline")
			}
		}
	}
	end := transaction[len(transaction)-1].GetFilesystemObservation().GetReconciliationEnd()
	if starts != 1 || end.GetRecords() != 2 || end.GetEntryCount() != 1 || first.work != second.work {
		t.Fatal("follow-up pass failed to share the complete cycle budget")
	}
	cancel()
	observationReceive(t, results)
}
