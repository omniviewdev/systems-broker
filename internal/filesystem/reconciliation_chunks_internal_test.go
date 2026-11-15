package filesystem

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/filesystemstate"
)

func TestReconciliationChunksBoundWireAndOwnedRecordCopies(t *testing.T) {
	t.Parallel()
	directory := &reconciliationTestDirectory{}
	const entryCount = 128
	const controlPrefixBytes = 196
	for index := range entryCount {
		name := strings.Repeat("\x01", controlPrefixBytes) + fmt.Sprintf("%04d", index)
		directory.entries = append(directory.entries, reconciliationEntry(name, 1))
	}
	native := reconciliationNative(directory)
	service, root, _ := reconciliationService(t, native, true)
	batches, results, cancel := runReconciliation(t, service, reconciliationRequest(root), nil)
	transaction := reconciliationCommit(t, batches)
	chunks, entries, encodedEntries := 0, 0, 0
	for _, batch := range transaction {
		if proto.Size(batch) > observationBufferBytes ||
			proto.Size(batch)+proto.Size(batch.GetFilesystemObservation().GetTarget()) > observationBufferBytes {
			t.Fatal("reconciliation exceeded its complete encoded batch budget")
		}
		if chunk := batch.GetFilesystemObservation().GetReconciliationEntries(); chunk != nil {
			chunks++
			entries += len(chunk.GetEntries())
			for _, entry := range chunk.GetEntries() {
				encodedEntries += proto.Size(entry)
			}
			if len(chunk.GetEntries())+len(chunk.GetRemovals()) > reconciliationChunkRecordLimit ||
				len(chunk.GetEntries()) == 0 {
				t.Fatal("reconciliation undercounted owned protobuf copies or emitted an empty chunk")
			}
		}
	}
	end := transaction[len(transaction)-1].GetFilesystemObservation().GetReconciliationEnd()
	if chunks < 2 || entries != entryCount || encodedEntries <= observationBufferBytes ||
		end.GetEntryCount() != entryCount || end.GetRecords() != entryCount || directory.closed.Load() != 1 {
		t.Fatal("chunking lost membership, double-charged records, or retained a native iterator while emitting")
	}
	cancel()
	if err := observationReceive(t, results); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestReconciliationCallerCanLowerTotalPassesToOne(t *testing.T) {
	t.Parallel()
	directory := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("observed", 1)}}
	native := reconciliationNative(directory)
	directory.onNext = func() { observationSend(t, native.observationTestNative, 1, nil) }
	service, root, _ := reconciliationService(t, native, true)
	request := reconciliationRequest(root)
	request.Reconciliation.MaxPasses = 1
	batches, results, _ := runReconciliation(t, service, request, nil)
	schedulerCode(t, observationReceive(t, results), v1.Code_RESYNC_REQUIRED)
	service.observers.Wait()
	if native.opens.Load() != 1 || directory.closed.Load() != 1 {
		t.Fatal("caller-lowered pass limit was treated as a retry count")
	}
	for len(batches) > 0 {
		update := observationReceive(t, batches).GetFilesystemObservation()
		if update.GetReconciliationStart() != nil || update.GetReconciliationEnd() != nil {
			t.Fatal("overlapped one-pass cycle committed")
		}
	}
}

func TestReconciliationLoweredMemoryReservationWaitsForActualClose(t *testing.T) {
	t.Parallel()
	directory := &reconciliationTestDirectory{entries: []*v1.FilesystemEntry{reconciliationEntry("a", 1)}}
	native := reconciliationNative(directory)
	service, root, _ := reconciliationService(t, native, true)
	closeWait, releaseClose := observationGate(t)
	native.closeResume = closeWait
	request := reconciliationRequest(root)
	request.Reconciliation.MaxStateBytes = 4096
	batches, results, cancel := runReconciliation(t, service, request, nil)
	reconciliationCommit(t, batches)
	source := observationSource(t, service)
	reservation := 2*4096 + filesystemstate.WorkBytes
	reconciliationResources(t, service, reservation, 0)
	cancel()
	if err := observationReceive(t, results); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	observationReceive(t, native.closeEntered)
	reconciliationResources(t, service, reservation, 0)
	releaseClose()
	observationReceive(t, source.done)
	reconciliationResources(t, service, 0, 0)
}
