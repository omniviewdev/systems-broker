package filesystem

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestReconciliationRevalidationRejectsNonReconciliationNative(t *testing.T) {
	t.Parallel()
	native := observationNative()
	service, _ := observationService(t, observationRoot(native), true)
	source := &directoryObservation{service: service, ctx: t.Context(), native: native}
	schedulerCode(t, source.revalidateReconciliation(t.Context(), newObservationWork(nil)), v1.Code_UNSUPPORTED)
	reconciliationResources(t, service, 0, 0)
	if native.validations.Load() != 0 {
		t.Fatal("unsupported reconciliation invoked version-one native validation")
	}
}

func TestReconciliationWireCountChecksRange(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		count  int64
		want   uint32
		reject bool
	}{
		{name: "negative", count: -1, reject: true},
		{name: "empty"},
		{name: "bounded-membership", count: observationWorkMaxEntries, want: observationWorkMaxEntries},
		{name: "wire-maximum", count: math.MaxUint32, want: math.MaxUint32},
		{name: "wire-overflow", count: math.MaxUint32 + 1, reject: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if test.count < int64(math.MinInt) || test.count > int64(math.MaxInt) {
				t.Skip("count is not representable on this platform")
			}
			got, err := reconciliationWireCount(int(test.count))
			if test.reject {
				schedulerCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
				return
			}
			if err != nil || got != test.want {
				t.Fatalf("wire count = %d, %v; want %d", got, err, test.want)
			}
		})
	}
}

func TestReconciliationMixedChunksShareRecordLimit(t *testing.T) {
	t.Parallel()
	const priorCount = 65
	const nextCount = 64
	first := &reconciliationTestDirectory{}
	second := &reconciliationTestDirectory{}
	for index := range priorCount {
		first.entries = append(first.entries, reconciliationEntry(fmt.Sprintf("old-%03d", index), 1))
	}
	for index := range nextCount {
		second.entries = append(second.entries, reconciliationEntry(fmt.Sprintf("new-%03d", index), 2))
	}
	native := reconciliationNative(first, second)
	service, root, _ := reconciliationService(t, native, true)
	batches, results, cancel := runReconciliation(t, service, reconciliationRequest(root), nil)
	reconciliationCommit(t, batches)
	observationSend(t, native.observationTestNative, 1, nil)
	transaction := reconciliationCommit(t, batches)
	var counts []int
	for _, batch := range transaction {
		if chunk := batch.GetFilesystemObservation().GetReconciliationEntries(); chunk != nil {
			counts = append(counts, len(chunk.GetEntries())+len(chunk.GetRemovals()))
		}
	}
	if !slices.Equal(counts, []int{reconciliationChunkRecordLimit, 1}) {
		t.Fatalf("mixed chunk record counts = %v; want [128 1]", counts)
	}
	end := transaction[len(transaction)-1].GetFilesystemObservation().GetReconciliationEnd()
	if end.GetEntryCount() != nextCount || end.GetUpsertCount() != nextCount || end.GetRemovalCount() != priorCount ||
		end.GetRecords() != nextCount || end.GetInspections() != priorCount ||
		end.GetNativeCalls() != second.work.nativeCalls {
		t.Fatal("mixed publication lost membership, absence, or actual bounded work counts")
	}
	cancel()
	if err := observationReceive(t, results); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
