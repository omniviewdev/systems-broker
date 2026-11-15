package client

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func reconciliationBudgetEntries(prefix string, count int) []*v1.FilesystemEntry {
	entries := make([]*v1.FilesystemEntry, count)
	for index := range entries {
		entries[index] = filesystemReconciliationTestEntry(fmt.Sprintf("%s%04d", prefix, index), false)
	}
	return entries
}

func reconciliationBudgetAbsences(entries []*v1.FilesystemEntry) []*v1.FilesystemNameAbsence {
	absences := make([]*v1.FilesystemNameAbsence, len(entries))
	for index, entry := range entries {
		absences[index] = filesystemReconciliationTestAbsence(string(entry.GetName()))
	}
	return absences
}

func TestFilesystemReconciliationCompleteReplacementUsesBoundedProofOverhead(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	previous := reconciliationBudgetEntries("f", 1024)
	filesystemReconciliationTestBaseline(t, feed, previous...)
	next := reconciliationBudgetEntries("g", len(previous))
	feed.send(filesystemReconciliationTestTransaction(5, 2, 1, len(next), next,
		reconciliationBudgetAbsences(previous))...)
	update := filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)
	if update.Epoch != 2 || update.Added != len(next) || update.Removed != len(previous) || update.Updated != 0 {
		t.Fatalf("complete replacement = %+v", update)
	}
	for offset := 0; offset < len(next); {
		page, err := feed.directory.Page(2, offset, 512)
		if err != nil || page.Stale || page.Total != len(next) || len(page.Entries) == 0 {
			t.Fatalf("replacement viewport = %+v, %v", page, err)
		}
		for _, entry := range page.Entries {
			if !strings.HasPrefix(string(entry.GetName()), "g") {
				t.Fatal("a removed binding survived the atomic replacement")
			}
		}
		offset += len(page.Entries)
	}
}

func TestFilesystemReconciliationCapacityGrowthRetainsPreviousInterval(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	previous := reconciliationBudgetEntries("f", 1024)
	filesystemReconciliationTestBaseline(t, feed, previous...)
	feed.send(filesystemReconciliationTestTransaction(5, 2, 1, len(previous)+1,
		[]*v1.FilesystemEntry{filesystemReconciliationTestEntry("f1024", false)}, nil)...)
	_, err := feed.directory.Recv(t.Context())
	requireFilesystemReconciliationCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	page, err := feed.directory.Page(1, 1023, 1)
	if err != nil || !page.Stale || page.Total != len(previous) || len(page.Entries) != 1 ||
		string(page.Entries[0].GetName()) != "f1023" {
		t.Fatalf("inadmissible capacity growth changed committed membership: %+v, %v", page, err)
	}
}

func TestFilesystemReconciliationShrinkRetainsCapacityCharge(t *testing.T) {
	t.Parallel()
	feed := newFilesystemReconciliationTestFeed(t)
	previous := reconciliationBudgetEntries("f", 1024)
	filesystemReconciliationTestBaseline(t, feed, previous...)
	feed.send(filesystemReconciliationTestTransaction(5, 2, 1, 512, nil,
		reconciliationBudgetAbsences(previous[512:]))...)
	filesystemReconciliationTestRecv(t, feed.directory, FilesystemDirectoryUpdateCommitted)

	grown := reconciliationBudgetEntries("f", 512)
	for _, entry := range grown {
		entry.DisplayName = strings.Repeat("x", 240)
	}
	transaction := filesystemReconciliationTestTransaction(8, 3, 2, len(grown), grown[:128], nil)
	end := transaction[2]
	end.Sequence = 13
	end.GetFilesystemObservation().GetReconciliationEnd().UpsertCount = uint32(len(grown))
	feed.send(transaction[:2]...)
	for offset := 128; offset < len(grown); offset += 128 {
		chunk := filesystemReconciliationTestBatch(uint64(9 + offset/128))
		chunk.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEntries{
			ReconciliationEntries: &v1.FilesystemReconciliationEntries{Epoch: 3, Entries: grown[offset : offset+128]},
		}
		feed.send(chunk)
	}
	feed.send(end)
	_, err := feed.directory.Recv(t.Context())
	requireFilesystemReconciliationCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	page, err := feed.directory.Page(2, 0, 1)
	if err != nil || !page.Stale || page.Total != 512 || len(page.Entries) != 1 ||
		page.Entries[0].GetDisplayName() != "f0000" {
		t.Fatalf("shrunk map lost its capacity charge or installed a partial interval: %+v, %v", page, err)
	}
}

func BenchmarkFilesystemReconciliationRejectedDisplay(b *testing.B) {
	limits, err := filesystemReconciliationRequestLimits(filesystemReconciliationTestRequest())
	if err != nil {
		b.Fatal(err)
	}
	limits.MaxStateBytes = 4096
	directory := &FilesystemReconciledDirectory{
		target: filesystemObservationTestTarget(),
		limits: limits,
		stage: &filesystemReconciliationStage{
			epoch:     1,
			baseline:  true,
			mutations: make(map[string]filesystemReconciledMember),
		},
	}
	entries := &v1.FilesystemReconciliationEntries{Epoch: 1, Entries: []*v1.FilesystemEntry{{
		Name: []byte{0xff}, DisplayName: strings.Repeat("1a", 30_000), AccessibleName: true,
		Type: v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
	}}}
	b.ReportAllocs()
	for b.Loop() {
		var status *Error
		if err = directory.entriesLocked(
			entries,
		); !errors.As(err, &status) ||
			status.Code != v1.Code_RESOURCE_EXHAUSTED {
			b.Fatalf("oversized display admission = %v", err)
		}
	}
}
