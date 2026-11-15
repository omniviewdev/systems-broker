package client

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/filesystemstate"
)

func TestFilesystemReconcileRejectsInvalidQueryBeforeOpeningWire(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*v1.FilesystemObserveRequest){
		"version one":     func(request *v1.FilesystemObserveRequest) { request.ContractVersion = 1 },
		"unknown version": func(request *v1.FilesystemObserveRequest) { request.ContractVersion = 3 },
		"missing target":  func(request *v1.FilesystemObserveRequest) { request.Target = nil },
		"unknown target": func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"unknown root": func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().GetRoot().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"unknown path": func(request *v1.FilesystemObserveRequest) {
			request.GetTarget().GetPath().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"unsafe target":   func(request *v1.FilesystemObserveRequest) { request.Target.Path.Components[0] = []byte("..") },
		"unknown request": func(request *v1.FilesystemObserveRequest) { request.ProtoReflect().SetUnknown([]byte{0x78, 1}) },
		"missing options": func(request *v1.FilesystemObserveRequest) { request.Reconciliation = nil },
		"unknown options": func(request *v1.FilesystemObserveRequest) {
			request.GetReconciliation().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"missing projection": func(request *v1.FilesystemObserveRequest) { request.Reconciliation.Projection = 0 },
		"unknown projection": func(request *v1.FilesystemObserveRequest) { request.Reconciliation.Projection = 99 },
		"entry bound":        func(request *v1.FilesystemObserveRequest) { request.Reconciliation.MaxEntries = 2049 },
		"state bound":        func(request *v1.FilesystemObserveRequest) { request.Reconciliation.MaxStateBytes = 512<<10 + 1 },
		"record bound":       func(request *v1.FilesystemObserveRequest) { request.Reconciliation.MaxRecords = 8193 },
		"inspection bound":   func(request *v1.FilesystemObserveRequest) { request.Reconciliation.MaxInspections = 4097 },
		"native bound":       func(request *v1.FilesystemObserveRequest) { request.Reconciliation.MaxNativeCalls = 16385 },
		"elapsed bound":      func(request *v1.FilesystemObserveRequest) { request.Reconciliation.MaxElapsedMs = 2001 },
		"pass bound":         func(request *v1.FilesystemObserveRequest) { request.Reconciliation.MaxPasses = 3 },
	}
	var sdk Client
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := filesystemReconciliationTestRequest()
			mutate(request)
			directory, err := sdk.FilesystemReconcile(t.Context(), request)
			if directory != nil {
				t.Fatal("invalid request opened reconciliation")
			}
			requireFilesystemReconciliationCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
	for _, request := range []*v1.FilesystemObserveRequest{nil, {}} {
		_, err := sdk.FilesystemReconcile(t.Context(), request)
		requireFilesystemReconciliationCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if directory, err := sdk.FilesystemReconcile(
		ctx,
		filesystemReconciliationTestRequest(),
	); directory != nil ||
		!errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request reached wire: %+v, %v", directory, err)
	}
}

func TestFilesystemReconciliationReadyCannotRaiseOrOmitNegotiatedLimits(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*v1.Batch){
		"missing limits": func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation = nil },
		"unknown limits": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReady().GetReconciliation().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"unknown ready": func(batch *v1.Batch) {
			batch.GetFilesystemObservation().GetReady().ProtoReflect().SetUnknown([]byte{0x78, 1})
		},
		"missing backend":    func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Backend = "" },
		"unsafe limitations": func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Limitations[0] = "bad\x1b" },
		"zero entries":       func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxEntries = 0 },
		"zero bytes":         func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxStateBytes = 0 },
		"zero records":       func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxRecords = 0 },
		"zero inspections":   func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxInspections = 0 },
		"zero native calls":  func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxNativeCalls = 0 },
		"zero elapsed":       func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxElapsedMs = 0 },
		"zero passes":        func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxPasses = 0 },
		"entry ceiling":      func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxEntries++ },
		"byte ceiling":       func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxStateBytes++ },
		"record ceiling":     func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxRecords++ },
		"inspection ceiling": func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxInspections++ },
		"native ceiling":     func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxNativeCalls++ },
		"elapsed ceiling":    func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxElapsedMs++ },
		"pass ceiling":       func(batch *v1.Batch) { batch.GetFilesystemObservation().GetReady().Reconciliation.MaxPasses++ },
		"version downgrade":  func(batch *v1.Batch) { batch.FilesystemObservation.ContractVersion = 1 },
		"first entries": func(batch *v1.Batch) {
			batch.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEntries{
				ReconciliationEntries: &v1.FilesystemReconciliationEntries{Epoch: 1},
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			feed := newFilesystemReconciliationTestFeed(t)
			ready := filesystemReconciliationTestReady()
			mutate(ready)
			feed.send(ready)
			update, err := feed.directory.Recv(t.Context())
			if update != nil {
				t.Fatalf("invalid Ready returned update: %+v", update)
			}
			requireFilesystemReconciliationCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			page, err := feed.directory.Page(0, 0, 0)
			if err != nil || !page.Stale || page.Total != 0 {
				t.Fatalf("invalid Ready established membership: %+v, %v", page, err)
			}
		})
	}
	feed := newFilesystemReconciliationTestFeed(t)
	feed.directory.limits.MaxEntries = 1
	feed.send(filesystemReconciliationTestReady())
	_, err := feed.directory.Recv(t.Context())
	requireFilesystemReconciliationCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
}

func TestFilesystemReconciliationReadyEvidenceIsOwned(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	ready := filesystemReconciliationTestReady()
	ready.GetFilesystemObservation().GetReady().Reconciliation.MaxEntries = 2
	feed.send(ready)
	update := filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateReady)
	update.Ready.Reconciliation.MaxEntries = 99
	update.Ready.DirectoryIdentity[0] = 9
	update.Ready.Limitations[0] = "caller mutation"
	ready.GetFilesystemObservation().GetReady().Reconciliation.MaxEntries = 99
	if feed.directory.limits.GetMaxEntries() != 2 {
		t.Fatal("caller or wire protobuf mutation raised effective SDK limits")
	}
	feed.send(
		filesystemReconciliationTestTransaction(
			2,
			1,
			0,
			1,
			[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("one", false)},
			nil,
		)...)
	filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)
}

func TestFilesystemReconciliationNegotiatedEntryAndMemoryBoundsRetainOldState(t *testing.T) {
	t.Parallel()
	for _, bound := range []string{"entry", "state bytes"} {
		t.Run(bound, func(t *testing.T) {
			t.Parallel()
			feed := newFilesystemReconciliationTestFeed(t)
			ready := filesystemReconciliationTestReady()
			if bound == "entry" {
				ready.GetFilesystemObservation().GetReady().Reconciliation.MaxEntries = 1
			} else {
				ready.GetFilesystemObservation().GetReady().Reconciliation.MaxStateBytes = 4096
			}
			feed.send(ready)
			filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateReady)
			feed.send(
				filesystemReconciliationTestTransaction(
					2,
					1,
					0,
					1,
					[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("old", false)},
					nil,
				)...)
			filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)
			entry := filesystemReconciliationTestEntry("new", false)
			if bound == "state bytes" {
				entry.DisplayName = strings.Repeat("large", 1000)
			}
			feed.send(filesystemReconciliationTestTransaction(5, 2, 1, 2, []*v1.FilesystemEntry{entry}, nil)...)
			update, err := feed.directory.Recv(t.Context())
			if update != nil {
				t.Fatalf("bounded candidate returned update: %+v", update)
			}
			requireFilesystemReconciliationCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
			page, err := feed.directory.Page(1, 0, 1)
			if err != nil || !page.Stale || page.Total != 1 || string(page.Entries[0].GetName()) != "old" {
				t.Fatalf("budget failure changed membership: %+v, %v", page, err)
			}
		})
	}
}

func TestFilesystemReconciliationEmptyAndUnchangedIntervalsCommitWithoutChunks(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	feed.send(filesystemReconciliationTestReady())
	filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateReady)
	for cycle := range uint64(2) {
		transaction := filesystemReconciliationTestTransaction(2+cycle*2, 1+cycle, cycle, 0, nil, nil)
		transaction[2].Sequence--
		feed.send(transaction[0], transaction[2])
		update := filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)
		page, err := feed.directory.Page(update.Epoch, 0, 512)
		if err != nil || page.Stale || page.Total != 0 || len(page.Entries) != 0 || update.Added != 0 ||
			update.Updated != 0 ||
			update.Removed != 0 {
			t.Fatalf("empty complete interval = %+v, %+v, %v", update, page, err)
		}
	}
	feed = newFilesystemReconciliationTestFeed(t)
	filesystemReconciliationTestBaseline(t, feed, filesystemReconciliationTestEntry("kept", false))
	transaction := filesystemReconciliationTestTransaction(5, 2, 1, 1, nil, nil)
	transaction[2].Sequence--
	feed.send(transaction[0], transaction[2])
	update := filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)
	page, err := feed.directory.Page(update.Epoch, 0, 1)
	if err != nil || page.Stale || string(page.Entries[0].GetName()) != "kept" ||
		page.Changes[0] != FilesystemDirectoryUnchanged {
		t.Fatalf("unchanged interval = %+v, %v", page, err)
	}
}

func TestFilesystemReconciliationDuplicatesAcrossChunksCannotCommit(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	feed.send(filesystemReconciliationTestReady())
	filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateReady)
	transaction := filesystemReconciliationTestTransaction(
		2,
		1,
		0,
		1,
		[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("same", false)},
		nil,
	)
	duplicate := proto.CloneOf(transaction[1])
	duplicate.Sequence++
	transaction[2].Sequence++
	feed.send(transaction[0], transaction[1], duplicate, transaction[2])
	_, err := feed.directory.Recv(t.Context())
	requireFilesystemReconciliationCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
	page, err := feed.directory.Page(0, 0, 0)
	if err != nil || !page.Stale || page.Total != 0 {
		t.Fatalf("duplicate baseline partly committed: %+v, %v", page, err)
	}
}

func TestFilesystemObservationVersionOneRejectsKnownReconciliationFields(t *testing.T) {
	t.Parallel()
	request := filesystemReconciliationTestRequest()
	request.ContractVersion = 1
	var sdk Client
	_, err := sdk.FilesystemObserve(t.Context(), request)
	requireFilesystemReconciliationCode(t, err, v1.Code_INVALID_ARGUMENT)
	batch := filesystemReconciliationTestReady()
	batch.FilesystemObservation.ContractVersion = 1
	if validFilesystemObservationBatch(batch) ||
		validFilesystemObservationReady(
			batch.GetFilesystemObservation().GetReady(),
			batch.GetFilesystemObservation().GetTarget(),
		) {
		t.Fatal("version-1 Ready accepted reconciliation limits")
	}
	transaction := filesystemReconciliationTestTransaction(
		2,
		1,
		0,
		1,
		[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("one", false)},
		nil,
	)
	for _, batch := range transaction {
		batch.FilesystemObservation.ContractVersion = 1
		if validFilesystemObservationBatch(batch) {
			t.Fatal("version-1 observation accepted reconciliation union arm")
		}
	}
}

func TestFilesystemRootsValidateOptionalReconciliationDiscoveryWithoutGrant(t *testing.T) {
	t.Parallel()
	roots := &v1.FilesystemRootsResult{
		MaxPageEntries: 128, MaxReadBytes: 4096, MaxCursors: 1, CursorIdleMs: 1000,
		Roots: []*v1.FilesystemRoot{{Reference: filesystemObservationTestTarget().GetRoot(),
			NameEncoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES, Source: "native-test"}},
	}
	if !validFilesystemRoots(roots) {
		t.Fatal("old version-1 roots lost compatibility")
	}
	roots.MaxReconciliationEntries, roots.MaxReconciliationStateBytes = 2048, 512<<10
	roots.Roots[0].ReconciliationSupported = true
	if !validFilesystemRoots(roots) {
		t.Fatal("backend capability was confused with ObserveMetadata authority")
	}
	for _, mutate := range []func(*v1.FilesystemRootsResult){
		func(result *v1.FilesystemRootsResult) { result.MaxReconciliationEntries++ },
		func(result *v1.FilesystemRootsResult) { result.MaxReconciliationStateBytes++ },
		func(result *v1.FilesystemRootsResult) { result.MaxReconciliationEntries = 0 },
		func(result *v1.FilesystemRootsResult) { result.MaxReconciliationStateBytes = 0 },
		func(result *v1.FilesystemRootsResult) {
			result.MaxReconciliationEntries, result.MaxReconciliationStateBytes = 0, 0
		},
	} {
		result := proto.CloneOf(roots)
		mutate(result)
		if validFilesystemRoots(result) {
			t.Fatalf("invalid discovery limits accepted: %+v", result)
		}
	}
}

func TestFilesystemReconciliationBaselineRejectsRemovalAndMalformedInitialEpoch(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"removal", "zero epoch", "previous epoch", "not baseline", "end without start"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			feed := newFilesystemReconciliationTestFeed(t)
			feed.send(filesystemReconciliationTestReady())
			filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateReady)
			transaction := filesystemReconciliationTestTransaction(2, 1, 0, 1,
				[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("one", false)}, nil)
			switch mode {
			case "removal":
				transaction[1].GetFilesystemObservation().GetReconciliationEntries().Removals = []*v1.FilesystemNameAbsence{
					filesystemReconciliationTestAbsence("one"),
				}
			case "zero epoch":
				transaction[0].GetFilesystemObservation().GetReconciliationStart().Epoch = 0
			case "previous epoch":
				transaction[0].GetFilesystemObservation().GetReconciliationStart().PreviousEpoch = 1
			case "not baseline":
				transaction[0].GetFilesystemObservation().GetReconciliationStart().Baseline = false
			case "end without start":
				transaction[0].FilesystemObservation.Update = transaction[2].GetFilesystemObservation().GetUpdate()
			}
			feed.send(transaction...)
			_, err := feed.directory.Recv(t.Context())
			requireFilesystemReconciliationCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			page, err := feed.directory.Page(0, 0, 0)
			if err != nil || !page.Stale || page.Total != 0 {
				t.Fatalf("malformed initial interval established members: %+v, %v", page, err)
			}
		})
	}
}

func TestFilesystemReconciliationSharedChargesCoverOwnedNaturalKeys(t *testing.T) {
	t.Parallel()
	posix := v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES
	windows := v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
	cases := []struct {
		name     []byte
		display  string
		encoding v1.FilesystemNameEncoding
	}{
		{[]byte("a1b2c3d4e5"), "a1b2c3d4e5", posix},
		{[]byte("file000000000001"), "file000000000001", posix},
		{[]byte("Σ10K2é3"), "Σ10K2é3", posix},
		{[]byte{0xff, 'x'}, "escaped1x2x3x4x5", posix},
		{[]byte("short1"), strings.Repeat("escaped", 100), posix},
		{[]byte{'a', 0, '1', 0, 0x2d, 0x4e, '2', 0}, "a1中2", windows},
		{[]byte{0, 0xd8}, "escaped1x2x3", windows},
	}
	for _, test := range cases {
		entry := &v1.FilesystemEntry{Name: test.name, DisplayName: test.display}
		key := filesystemSortKey(entry, test.encoding)
		minimum := 128 + 2*proto.Size(entry) + len(test.name) + len(key)
		if charge := filesystemstate.EntryBytes(entry, test.encoding); charge < minimum {
			t.Fatalf("shared charge %d misses owned sort key %d for %x", charge, minimum, test.name)
		}
	}
}
