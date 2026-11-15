package filesystem

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/filesystemstate"
)

func TestReconciliationUsesWorkAllowanceForVerifiedRemovalMap(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		count int
		limit uint32
	}{
		{name: "caller-lowered-state", count: 5, limit: 4000},
		{name: "full-map-replacement", count: 1024, limit: observationWorkMaxStateBytes},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			first, second := &reconciliationTestDirectory{}, &reconciliationTestDirectory{}
			for index := range test.count {
				first.entries = append(first.entries, reconciliationEntry(fmt.Sprintf("o%04d", index), 1))
				second.entries = append(second.entries, reconciliationEntry(fmt.Sprintf("n%04d", index), 2))
			}
			native := reconciliationNative(first, second)
			service, root, _ := reconciliationService(t, native, true)
			request := reconciliationRequest(root)
			request.GetReconciliation().MaxStateBytes = test.limit
			batches, results, cancel := runReconciliation(t, service, request, nil)
			reconciliationCommit(t, batches)
			observationSend(t, native.observationTestNative, 1, nil)
			diff := reconciliationCommit(t, batches)
			end := diff[len(diff)-1].GetFilesystemObservation().GetReconciliationEnd()
			if end.GetEpoch() != 2 || end.GetEntryCount() != uint32(test.count) ||
				end.GetUpsertCount() != uint32(test.count) || end.GetRemovalCount() != uint32(test.count) ||
				len(second.lookups) != test.count {
				t.Fatal("verified removal map consumed the candidate state budget or lost replacement evidence")
			}
			cancel()
			if err := observationReceive(t, results); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func TestReconciliationRetainsConsumerCommittedMapHighWaterCharge(t *testing.T) {
	t.Parallel()
	first := &reconciliationTestDirectory{}
	for index := range 9 {
		first.entries = append(first.entries, reconciliationEntry(fmt.Sprintf("old-%d", index), 1))
	}
	second := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{first.entries[0]}}
	third := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{first.entries[0]}}
	for index := range 7 {
		name := strings.Repeat("n", 38) + fmt.Sprintf("%02d", index)
		third.entries = append(third.entries, reconciliationEntry(name, 1))
	}
	native := reconciliationNative(first, second, third)
	service, root, _ := reconciliationService(t, native, true)
	request := reconciliationRequest(root)
	request.GetReconciliation().MaxStateBytes = 6000
	batches, results, _ := runReconciliation(t, service, request, nil)
	reconciliationCommit(t, batches)
	observationSend(t, native.observationTestNative, 1, nil)
	diff := reconciliationCommit(t, batches)
	end := diff[len(diff)-1].GetFilesystemObservation().GetReconciliationEnd()
	if end.GetEpoch() != 2 || end.GetEntryCount() != 1 || end.GetUpsertCount() != 0 || end.GetRemovalCount() != 8 {
		t.Fatal("shrink interval did not retain the observed binding and verified removals")
	}
	source := observationSource(t, service)
	observationSend(t, native.observationTestNative, 1, nil)
	schedulerCode(t, observationReceive(t, results), v1.Code_RESOURCE_EXHAUSTED)
	observationReceive(t, source.done)
	retainedBytes := filesystemstate.StateBytes(1, filesystemstate.Capacity(9), source.baseline.entryBytes)
	if source.committedEpoch != 2 || len(source.baseline.order) != 1 ||
		source.baseline.capacity != filesystemstate.Capacity(9) ||
		source.baseline.bytes != retainedBytes {
		t.Fatal("broker forgot retained consumer map capacity after a shrinking commit")
	}
	for len(batches) > 0 {
		if update := observationReceive(t, batches).GetFilesystemObservation(); update.GetDirectoryDirty() == nil {
			t.Fatal("broker admitted a candidate whose reused consumer map exceeded the state bound")
		}
	}
}
