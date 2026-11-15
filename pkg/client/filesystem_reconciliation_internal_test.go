package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type filesystemReconciliationTestFeed struct {
	directory *FilesystemReconciledDirectory
	batches   chan *v1.Batch
	closed    chan struct{}
	onWait    func()
}

func filesystemReconciliationTestRequest() *v1.FilesystemObserveRequest {
	return &v1.FilesystemObserveRequest{
		Target: filesystemObservationTestTarget(), ContractVersion: 2,
		Reconciliation: &v1.FilesystemReconciliationOptions{
			Projection: v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES,
		},
	}
}

func filesystemReconciliationTestBatch(sequence uint64) *v1.Batch {
	return &v1.Batch{
		InstanceId: "observation-instance", SourceGeneration: "observation-source", Sequence: sequence,
		FilesystemObservation: &v1.FilesystemObservation{ContractVersion: 2, Target: filesystemObservationTestTarget()},
	}
}

func filesystemReconciliationTestReady() *v1.Batch {
	limits, _ := filesystemReconciliationRequestLimits(filesystemReconciliationTestRequest())
	batch := filesystemReconciliationTestBatch(1)
	batch.FilesystemObservation.Update = &v1.FilesystemObservation_Ready{Ready: &v1.FilesystemObservationReady{
		Backend: "inotify", DirectoryIdentity: []byte{0, 0xff, 1},
		Limitations:     []string{"Native interval observations do not establish freshness."},
		MaxObservations: 2, MaxPathComponents: 32, Reconciliation: limits,
	}}
	return batch
}

func filesystemReconciliationTestEntry(name string, directory bool) *v1.FilesystemEntry {
	kind := v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE
	if directory {
		kind = v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	}
	return &v1.FilesystemEntry{Name: []byte(name), DisplayName: name, AccessibleName: true, Type: kind}
}

func filesystemReconciliationTestAbsence(name string) *v1.FilesystemNameAbsence {
	return &v1.FilesystemNameAbsence{
		NativeName: []byte(
			name,
		),
		Proof:               v1.FilesystemNameAbsenceProof_FILESYSTEM_NAME_ABSENCE_PROOF_HELD_PARENT_NOFOLLOW_ENOENT,
		LookupStartUnixNano: 110,
		LookupEndUnixNano:   120,
	}
}

func filesystemReconciliationTestTransaction(
	sequence, epoch, previous uint64,
	count int,
	entries []*v1.FilesystemEntry,
	removals []*v1.FilesystemNameAbsence,
) []*v1.Batch {
	start, chunk, end := filesystemReconciliationTestBatch(
		sequence,
	), filesystemReconciliationTestBatch(
		sequence+1,
	), filesystemReconciliationTestBatch(
		sequence+2,
	)
	start.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationStart{
		ReconciliationStart: &v1.FilesystemReconciliationStart{
			Epoch: epoch, PreviousEpoch: previous, Baseline: previous == 0, CollectionStartUnixNano: 100,
		},
	}
	chunk.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEntries{
		ReconciliationEntries: &v1.FilesystemReconciliationEntries{
			Epoch: epoch, Entries: entries, Removals: removals,
		},
	}
	end.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEnd{
		ReconciliationEnd: &v1.FilesystemReconciliationEnd{
			Epoch:                 epoch,
			EntryCount:            uint32(count),
			UpsertCount:           uint32(len(entries)),
			RemovalCount:          uint32(len(removals)),
			CollectionEndUnixNano: 200,
			EnumerationComplete:   true,
			RemovalChecksComplete: true,
			Records:               uint32(count),
			Inspections:           uint32(len(removals)),
			NativeCalls:           uint32(5 + len(removals)),
		},
	}
	return []*v1.Batch{start, chunk, end}
}

func newFilesystemReconciliationTestFeed(t *testing.T) *filesystemReconciliationTestFeed {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	feed := &filesystemReconciliationTestFeed{batches: make(chan *v1.Batch, 32), closed: make(chan struct{})}
	var once sync.Once
	stream := &filesystemObservationTestStream{
		recv: func(ctx context.Context) (*v1.Batch, error) {
			select {
			case batch, ok := <-feed.batches:
				if !ok {
					return nil, io.EOF
				}
				return batch, nil
			default:
			}
			if feed.onWait != nil {
				feed.onWait()
			}
			select {
			case batch, ok := <-feed.batches:
				if !ok {
					return nil, io.EOF
				}
				return batch, nil
			case <-feed.closed:
				return nil, context.Canceled
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		close: func() error { once.Do(func() { close(feed.closed) }); return nil },
	}
	limits, err := filesystemReconciliationRequestLimits(filesystemReconciliationTestRequest())
	if err != nil {
		t.Fatal(err)
	}
	feed.directory = &FilesystemReconciledDirectory{
		stream:   stream,
		ctx:      ctx,
		cancel:   cancel,
		target:   filesystemObservationTestTarget(),
		instance: "observation-instance",
		recvGate: make(chan struct{}, 1),
		limits:   limits,
		stale:    true,
	}
	t.Cleanup(func() { _ = feed.directory.Close() })
	return feed
}

func (feed *filesystemReconciliationTestFeed) send(batches ...*v1.Batch) {
	for _, batch := range batches {
		feed.batches <- batch
	}
}

func filesystemReconciliationTestRecv(
	t *testing.T,
	directory *FilesystemReconciledDirectory,
	kind FilesystemDirectoryUpdateKind,
) *FilesystemDirectoryUpdate {
	t.Helper()
	update, err := directory.Recv(t.Context())
	if err != nil || update == nil || update.Kind != kind {
		t.Fatalf("semantic update = %+v, %v; want kind %v", update, err, kind)
	}
	return update
}

func filesystemReconciliationTestBaseline(
	t *testing.T,
	feed *filesystemReconciliationTestFeed,
	entries ...*v1.FilesystemEntry,
) *FilesystemDirectoryUpdate {
	t.Helper()
	feed.send(filesystemReconciliationTestReady())
	filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateReady)
	feed.send(filesystemReconciliationTestTransaction(2, 1, 0, len(entries), entries, nil)...)
	return filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)
}

func requireFilesystemReconciliationCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("reconciliation status = %v, want %v", err, code)
	}
}

func TestFilesystemReconciliationBaselineDiffAndOwnedNaturalViewport(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	entries := []*v1.FilesystemEntry{
		filesystemReconciliationTestEntry("file10", false), filesystemReconciliationTestEntry("folder10", true),
		filesystemReconciliationTestEntry("file2", false), filesystemReconciliationTestEntry("folder2", true),
	}
	baseline := filesystemReconciliationTestBaseline(t, feed, entries...)
	if baseline.Epoch != 1 || baseline.PreviousEpoch != 0 || baseline.Added != 0 || baseline.Updated != 0 ||
		baseline.Removed != 0 {
		t.Fatalf("baseline misrepresented observations as changes: %+v", baseline)
	}
	page, err := feed.directory.Page(1, 0, 512)
	if err != nil || page.Stale || page.Total != 4 ||
		!slices.Equal(page.Changes, []FilesystemDirectoryChangeKind{0, 0, 0, 0}) {
		t.Fatalf("baseline viewport = %+v, %v", page, err)
	}
	want := []string{"folder2", "folder10", "file2", "file10"}
	for index, entry := range page.Entries {
		if string(entry.GetName()) != want[index] {
			t.Fatalf("natural directory-first order = %+v", page.Entries)
		}
	}
	retained := feed.directory.members["folder2"].sorted.entry
	entries[0].Name[0] = 'X'
	page.Entries[0].Name[0] = 'X'
	page.Entries[1].DisplayName = "caller mutation"
	baseline.Evidence.EntryCount = 99
	again, err := feed.directory.Page(1, 0, 512)
	if err != nil || string(again.Entries[0].GetName()) != "folder2" ||
		again.Entries[1].GetDisplayName() != "folder10" ||
		string(again.Entries[3].GetName()) != "file10" {
		t.Fatalf("viewport or source protobuf mutation escaped ownership: %+v, %v", again, err)
	}
	feed.send(filesystemReconciliationTestTransaction(
		5,
		3,
		1,
		4,
		[]*v1.FilesystemEntry{
			filesystemReconciliationTestEntry("file2", true),
			filesystemReconciliationTestEntry("file1", false),
		},
		[]*v1.FilesystemNameAbsence{filesystemReconciliationTestAbsence("file10")},
	)...)
	commit := filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)
	if commit.Epoch != 3 || commit.PreviousEpoch != 1 || commit.Added != 1 || commit.Updated != 1 ||
		commit.Removed != 1 {
		t.Fatalf("diff counts = %+v", commit)
	}
	if _, err = feed.directory.Page(1, 0, 1); err == nil {
		t.Fatal("old epoch displayed a new generation")
	}
	page, err = feed.directory.Page(3, 0, 512)
	if err != nil || page.Stale || page.Total != 4 ||
		!slices.Equal(
			page.Changes,
			[]FilesystemDirectoryChangeKind{FilesystemDirectoryUpdated, 0, 0, FilesystemDirectoryAdded},
		) ||
		feed.directory.members["folder2"].sorted.entry != retained {
		t.Fatalf("diff viewport or unchanged-entry reuse = %+v, %v", page, err)
	}
	if string(page.Entries[0].GetName()) != "file2" || string(page.Entries[3].GetName()) != "file1" {
		t.Fatalf("changed directory type did not re-sort: %+v", page.Entries)
	}
}

func TestFilesystemReconciliationStagingIsAtomicAndDirtyPrecedesReturn(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	feed := newFilesystemReconciliationTestFeed(t)
	filesystemReconciliationTestBaseline(t, feed, filesystemReconciliationTestEntry("old", false))
	dirty := filesystemReconciliationTestBatch(5)
	dirty.FilesystemObservation.Update = &v1.FilesystemObservation_DirectoryDirty{
		DirectoryDirty: &v1.FilesystemDirectoryDirty{},
	}
	feed.send(dirty)
	update := filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateDirty)
	page, err := feed.directory.Page(update.Epoch, 0, 0)
	if err != nil || !page.Stale || page.Total != 1 || len(page.Entries) != 0 {
		t.Fatalf("Dirty returned before stale metadata: %+v, %v", page, err)
	}
	transaction := filesystemReconciliationTestTransaction(6, 2, 1, 1,
		[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("new", false)},
		[]*v1.FilesystemNameAbsence{filesystemReconciliationTestAbsence("old")})
	waiting := make(chan struct{})
	var once sync.Once
	feed.onWait = func() { once.Do(func() { close(waiting) }) }
	feed.send(transaction[:2]...)
	results := make(chan *FilesystemDirectoryUpdate, 1)
	errors := make(chan error, 1)
	go func() { result, recvErr := feed.directory.Recv(ctx); results <- result; errors <- recvErr }()
	awaitFilesystemObservationSignal(ctx, t, waiting)
	page, err = feed.directory.Page(1, 0, 512)
	if err != nil || !page.Stale || page.Total != 1 || string(page.Entries[0].GetName()) != "old" {
		t.Fatalf("uncommitted membership escaped: %+v, %v", page, err)
	}
	feed.send(transaction[2])
	select {
	case result := <-results:
		if recvErr := <-errors; recvErr != nil || result == nil || result.Kind != FilesystemDirectoryUpdateCommitted {
			t.Fatalf("staged commit = %+v, %v", result, recvErr)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	page, err = feed.directory.Page(2, 0, 512)
	if err != nil || page.Stale || string(page.Entries[0].GetName()) != "new" {
		t.Fatalf("commit did not precede update return: %+v, %v", page, err)
	}
}

func TestFilesystemReconciliationPageEpochBoundsAndEncodedFragments(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	metadata, err := feed.directory.Page(0, 0, 0)
	if err != nil || metadata.Epoch != 0 || !metadata.Stale || metadata.Total != 0 {
		t.Fatalf("pre-baseline metadata = %+v, %v", metadata, err)
	}
	if _, err = feed.directory.Page(0, 0, 1); err == nil {
		t.Fatal("positive viewport escaped before baseline")
	}
	entries := make([]*v1.FilesystemEntry, 128)
	for index := range entries {
		entries[index] = filesystemReconciliationTestEntry(fmt.Sprintf("file%d", index), false)
		entries[index].DisplayName = strings.Repeat("escaped", 100)
	}
	// Each native chunk remains bounded even when the requested SDK viewport is not.
	feed.send(filesystemReconciliationTestReady())
	filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateReady)
	transaction := filesystemReconciliationTestTransaction(2, 1, 0, len(entries), entries[:64], nil)
	transaction[2].Sequence = 5
	transaction[2].GetFilesystemObservation().GetReconciliationEnd().UpsertCount = uint32(len(entries))
	second := filesystemReconciliationTestBatch(4)
	second.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEntries{
		ReconciliationEntries: &v1.FilesystemReconciliationEntries{Epoch: 1, Entries: entries[64:]},
	}
	feed.send(transaction[0], transaction[1], second, transaction[2])
	filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)
	seen := 0
	for seen < len(entries) {
		page, pageErr := feed.directory.Page(1, seen, 128)
		if pageErr != nil || len(page.Entries) == 0 || page.Total != len(entries) {
			t.Fatalf("fragment = %+v, %v", page, pageErr)
		}
		encoded := &v1.FilesystemListResult{Entries: page.Entries}
		if proto.Size(encoded) > filesystemMaxResultBytes || seen == 0 && len(page.Entries) >= 128 {
			t.Fatalf("viewport exceeded encoded budget: count %d bytes %d", len(page.Entries), proto.Size(encoded))
		}
		seen += len(page.Entries)
	}
	for _, bounds := range [][2]int{{-1, 1}, {0, -1}, {0, 513}, {129, 0}} {
		if _, err = feed.directory.Page(1, bounds[0], bounds[1]); err == nil {
			t.Fatalf("invalid viewport admitted: %v", bounds)
		}
	}
}

func TestFilesystemReconciliationCloseAndReceiveCancellationRetainStaleMembers(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"close", "receive cancellation", "waiting receiver cancellation"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			feed := newFilesystemReconciliationTestFeed(t)
			filesystemReconciliationTestBaseline(t, feed, filesystemReconciliationTestEntry("retained", false))
			waiting := make(chan struct{})
			var once sync.Once
			feed.onWait = func() { once.Do(func() { close(waiting) }) }
			receiveCtx, cancelReceive := context.WithCancel(ctx)
			defer cancelReceive()
			results := make(chan error, 1)
			go func() { _, err := feed.directory.Recv(receiveCtx); results <- err }()
			awaitFilesystemObservationSignal(ctx, t, waiting)
			stopReconciliationTestReceiver(ctx, t, mode, feed.directory, cancelReceive)
			requireFilesystemObservationCanceled(ctx, t, results)
			page, err := feed.directory.Page(1, 0, 1)
			if err != nil || !page.Stale || page.Total != 1 || string(page.Entries[0].GetName()) != "retained" {
				t.Fatalf("termination lost retained stale state: %+v, %v", page, err)
			}
		})
	}
}

func stopReconciliationTestReceiver(
	ctx context.Context,
	t *testing.T,
	mode string,
	directory *FilesystemReconciledDirectory,
	cancelReceive context.CancelFunc,
) {
	t.Helper()
	switch mode {
	case "close":
		if err := directory.Close(); err != nil {
			t.Fatal(err)
		}
		if err := directory.Close(); err != nil {
			t.Fatal(err)
		}
	case "receive cancellation":
		cancelReceive()
	case "waiting receiver cancellation":
		waitingCtx, cancelWaiting := context.WithCancel(ctx)
		cancelWaiting()
		if update, err := directory.Recv(waitingCtx); update != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting receiver = %+v, %v", update, err)
		}
	}
}

func TestFilesystemReconciliationRejectsMalformedDiffWithoutPartialCommit(t *testing.T) {
	t.Parallel()
	cases := map[string]func([]*v1.Batch){
		"source":              func(tx []*v1.Batch) { tx[1].SourceGeneration = "different" },
		"instance":            func(tx []*v1.Batch) { tx[1].InstanceId = "different" },
		"sequence gap":        func(tx []*v1.Batch) { tx[1].Sequence++ },
		"sequence replay":     func(tx []*v1.Batch) { tx[1].Sequence-- },
		"target":              func(tx []*v1.Batch) { tx[1].FilesystemObservation.Target.Root.Generation = "different" },
		"version":             func(tx []*v1.Batch) { tx[1].FilesystemObservation.ContractVersion = 1 },
		"unknown batch":       func(tx []*v1.Batch) { tx[1].ProtoReflect().SetUnknown([]byte{0x78, 1}) },
		"unknown observation": func(tx []*v1.Batch) { tx[1].GetFilesystemObservation().ProtoReflect().SetUnknown([]byte{0x78, 1}) },
		"mixed records":       func(tx []*v1.Batch) { tx[1].Records = []*v1.Record{{}} },
		"mixed unary":         func(tx []*v1.Batch) { tx[1].Filesystem = &v1.FilesystemResult{} },
		"missing union":       func(tx []*v1.Batch) { tx[1].FilesystemObservation.Update = nil },
		"nil union": func(tx []*v1.Batch) {
			tx[1].FilesystemObservation.Update = (*v1.FilesystemObservation_ReconciliationEntries)(nil)
		},
		"missing start": func(tx []*v1.Batch) {
			tx[0].FilesystemObservation.Update = tx[1].GetFilesystemObservation().GetUpdate()
		},
		"nested start": func(tx []*v1.Batch) {
			tx[1].FilesystemObservation.Update = tx[0].GetFilesystemObservation().GetUpdate()
		},
		"repeated ready": func(tx []*v1.Batch) {
			tx[1].FilesystemObservation.Update = filesystemReconciliationTestReady().GetFilesystemObservation().
				GetUpdate()
		},
		"dirty during interval": func(tx []*v1.Batch) {
			tx[1].FilesystemObservation.Update = &v1.FilesystemObservation_DirectoryDirty{
				DirectoryDirty: &v1.FilesystemDirectoryDirty{},
			}
		},
		"start epoch":     func(tx []*v1.Batch) { tx[0].GetFilesystemObservation().GetReconciliationStart().Epoch = 1 },
		"previous epoch":  func(tx []*v1.Batch) { tx[0].GetFilesystemObservation().GetReconciliationStart().PreviousEpoch = 0 },
		"second baseline": func(tx []*v1.Batch) { tx[0].GetFilesystemObservation().GetReconciliationStart().Baseline = true },
		"start interval": func(tx []*v1.Batch) {
			tx[0].GetFilesystemObservation().GetReconciliationStart().CollectionStartUnixNano = 0
		},
		"unknown start": func(tx []*v1.Batch) {
			tx[0].GetFilesystemObservation().GetReconciliationStart().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"chunk epoch": func(tx []*v1.Batch) { tx[1].GetFilesystemObservation().GetReconciliationEntries().Epoch++ },
		"unknown chunk": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"empty chunk": func(tx []*v1.Batch) {
			chunk := tx[1].GetFilesystemObservation().GetReconciliationEntries()
			chunk.Entries, chunk.Removals = nil, nil
		},
		"nil entry": func(tx []*v1.Batch) { tx[1].GetFilesystemObservation().GetReconciliationEntries().Entries[0] = nil },
		"unknown entry": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().GetEntries()[0].ProtoReflect().
				SetUnknown([]byte{0x78, 1})
		},
		"unsafe display": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Entries[0].DisplayName = "bad\x1b[31m"
		},
		"unsafe native name": func(tx []*v1.Batch) {
			entry := tx[1].GetFilesystemObservation().GetReconciliationEntries().GetEntries()[0]
			entry.Name, entry.AccessibleName = []byte("../x"), false
		},
		"unknown type": func(tx []*v1.Batch) { tx[1].GetFilesystemObservation().GetReconciliationEntries().Entries[0].Type = 99 },
		"metadata projection": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Entries[0].Metadata = &v1.FilesystemMetadata{}
		},
		"metadata status": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Entries[0].MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_GONE
		},
		"unchanged upsert": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Entries[0] = filesystemReconciliationTestEntry(
				"keep",
				false,
			)
		},
		"duplicate upsert": func(tx []*v1.Batch) {
			chunk := tx[1].GetFilesystemObservation().GetReconciliationEntries()
			chunk.Entries = append(chunk.GetEntries(), proto.CloneOf(chunk.GetEntries()[0]))
		},
		"upsert removal collision": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Entries[0].Name = []byte("old")
		},
		"unknown removal name": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Removals[0].NativeName = []byte("unknown")
		},
		"missing proof": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Removals[0].Proof = 0
		},
		"unknown proof": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Removals[0].Proof = 99
		},
		"nil proof": func(tx []*v1.Batch) { tx[1].GetFilesystemObservation().GetReconciliationEntries().Removals[0] = nil },
		"unknown proof field": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().GetRemovals()[0].ProtoReflect().
				SetUnknown([]byte{0x78, 1})
		},
		"proof before collection": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Removals[0].LookupStartUnixNano = 99
		},
		"reversed proof": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Removals[0].LookupEndUnixNano = 109
		},
		"proof after collection": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Removals[0].LookupEndUnixNano = 201
		},
		"duplicate removal": func(tx []*v1.Batch) {
			chunk := tx[1].GetFilesystemObservation().GetReconciliationEntries()
			chunk.Removals = append(chunk.GetRemovals(), proto.CloneOf(chunk.GetRemovals()[0]))
		},
		"unproved disappearance": func(tx []*v1.Batch) {
			tx[1].GetFilesystemObservation().GetReconciliationEntries().Removals = nil
			end := tx[2].GetFilesystemObservation().GetReconciliationEnd()
			end.RemovalCount, end.EntryCount = 0, 2
		},
		"end epoch": func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().Epoch++ },
		"unknown end": func(tx []*v1.Batch) {
			tx[2].GetFilesystemObservation().GetReconciliationEnd().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"entry count":   func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().EntryCount++ },
		"upsert count":  func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().UpsertCount++ },
		"removal count": func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().RemovalCount++ },
		"partial enumeration": func(tx []*v1.Batch) {
			tx[2].GetFilesystemObservation().GetReconciliationEnd().EnumerationComplete = false
		},
		"partial removal checks": func(tx []*v1.Batch) {
			tx[2].GetFilesystemObservation().GetReconciliationEnd().RemovalChecksComplete = false
		},
		"scan overlap": func(tx []*v1.Batch) {
			tx[2].GetFilesystemObservation().GetReconciliationEnd().NotificationsObservedDuringScan = true
		},
		"reversed interval": func(tx []*v1.Batch) {
			tx[2].GetFilesystemObservation().GetReconciliationEnd().CollectionEndUnixNano = 99
		},
		"elapsed budget": func(tx []*v1.Batch) {
			tx[2].GetFilesystemObservation().GetReconciliationEnd().CollectionEndUnixNano = 2_000_000_101
		},
		"record budget":              func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().Records = 8193 },
		"inspection budget":          func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().Inspections = 4097 },
		"native budget":              func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().NativeCalls = 16385 },
		"missing native work":        func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().NativeCalls = 0 },
		"missing removal inspection": func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().Inspections = 0 },
		"unaccounted records":        func(tx []*v1.Batch) { tx[2].GetFilesystemObservation().GetReconciliationEnd().Records = 0 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			feed := newFilesystemReconciliationTestFeed(t)
			filesystemReconciliationTestBaseline(
				t,
				feed,
				filesystemReconciliationTestEntry("old", false),
				filesystemReconciliationTestEntry("keep", false),
			)
			transaction := filesystemReconciliationTestTransaction(5, 2, 1, 2,
				[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("new", false)},
				[]*v1.FilesystemNameAbsence{filesystemReconciliationTestAbsence("old")})
			mutate(transaction)
			feed.send(transaction...)
			update, err := feed.directory.Recv(t.Context())
			if update != nil {
				t.Fatalf("malformed diff returned membership update: %+v", update)
			}
			requireFilesystemReconciliationCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			page, err := feed.directory.Page(1, 0, 512)
			if err != nil || !page.Stale || page.Total != 2 || string(page.Entries[0].GetName()) != "keep" ||
				string(page.Entries[1].GetName()) != "old" {
				t.Fatalf("malformed diff changed prior membership: %+v, %v", page, err)
			}
		})
	}
}

func TestFilesystemReconciliationMissingEndAndNativeGapRetainStaleBaseline(t *testing.T) {
	t.Parallel()
	for _, terminal := range []error{io.EOF, &Error{Code: v1.Code_RESYNC_REQUIRED, Message: "native gap"}} {
		t.Run(terminal.Error(), func(t *testing.T) {
			t.Parallel()
			feed := newFilesystemReconciliationTestFeed(t)
			filesystemReconciliationTestBaseline(t, feed, filesystemReconciliationTestEntry("old", false))
			tx := filesystemReconciliationTestTransaction(5, 2, 1, 1,
				[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("new", false)},
				[]*v1.FilesystemNameAbsence{filesystemReconciliationTestAbsence("old")})
			index := 0
			feed.directory.stream = &filesystemObservationTestStream{
				recv: func(context.Context) (*v1.Batch, error) {
					if index < 2 {
						batch := tx[index]
						index++
						return batch, nil
					}
					return nil, terminal
				},
				close: func() error { return nil },
			}
			update, err := feed.directory.Recv(t.Context())
			if update != nil {
				t.Fatalf("incomplete interval escaped: %+v", update)
			}
			requireFilesystemReconciliationCode(t, err, v1.Code_RESYNC_REQUIRED)
			page, err := feed.directory.Page(1, 0, 1)
			if err != nil || !page.Stale || string(page.Entries[0].GetName()) != "old" || feed.directory.stage != nil {
				t.Fatalf("terminal interval lost old state or retained staging: %+v, %v", page, err)
			}
		})
	}
}

func TestFilesystemReconciliationSequenceCannotWrap(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	filesystemReconciliationTestBaseline(t, feed, filesystemReconciliationTestEntry("old", false))
	feed.directory.sequence = math.MaxUint64
	dirty := filesystemReconciliationTestBatch(0)
	dirty.FilesystemObservation.Update = &v1.FilesystemObservation_DirectoryDirty{
		DirectoryDirty: &v1.FilesystemDirectoryDirty{},
	}
	feed.send(dirty)
	_, err := feed.directory.Recv(t.Context())
	requireFilesystemReconciliationCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
}

func TestFilesystemReconciliationLateEndAfterCloseCannotRestoreMembership(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	feed := newFilesystemReconciliationTestFeed(t)
	filesystemReconciliationTestBaseline(t, feed, filesystemReconciliationTestEntry("old", false))
	transaction := filesystemReconciliationTestTransaction(5, 2, 1, 1,
		[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("new", false)},
		[]*v1.FilesystemNameAbsence{filesystemReconciliationTestAbsence("old")})
	waiting, release := make(chan struct{}), make(chan struct{})
	index := 0
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	feed.directory.stream = &filesystemObservationTestStream{
		recv: func(context.Context) (*v1.Batch, error) {
			if index < 2 {
				batch := transaction[index]
				index++
				return batch, nil
			}
			close(waiting)
			<-release
			return transaction[2], nil
		},
		close: func() error { return nil },
	}
	results := make(chan error, 1)
	go func() { _, err := feed.directory.Recv(ctx); results <- err }()
	awaitFilesystemObservationSignal(ctx, t, waiting)
	if err := feed.directory.Close(); err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	requireFilesystemObservationCanceled(ctx, t, results)
	page, err := feed.directory.Page(1, 0, 1)
	if err != nil || !page.Stale || page.Total != 1 || string(page.Entries[0].GetName()) != "old" {
		t.Fatalf("late End restored a closed source: %+v, %v", page, err)
	}
}
