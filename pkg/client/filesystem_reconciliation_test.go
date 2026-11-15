package client_test

import (
	"context"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func TestFilesystemReconcileClonesExactVersionTwoQueryAndOwnsViewport(t *testing.T) {
	t.Parallel()
	requests := make(chan *v1.Request, 1)
	release, stopped := make(chan struct{}), make(chan struct{})
	sdk, ctx := pipeClient(t, func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		defer close(stopped)
		requests <- request
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		target := request.GetFilesystemObserve().GetTarget()
		ready := filesystemObservationReady(target)
		ready.FilesystemObservation.ContractVersion = 2
		ready.FilesystemObservation.GetReady().Reconciliation = &v1.FilesystemReconciliationLimits{
			MaxEntries: 2, MaxStateBytes: 512 << 10, MaxRecords: 8192, MaxInspections: 4096,
			MaxNativeCalls: 16384, MaxElapsedMs: 2000, MaxPasses: 2,
		}
		start, entries, end := proto.CloneOf(ready), proto.CloneOf(ready), proto.CloneOf(ready)
		start.Sequence = 2
		start.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationStart{
			ReconciliationStart: &v1.FilesystemReconciliationStart{
				Epoch: 1, Baseline: true, CollectionStartUnixNano: 100,
			},
		}
		entries.Sequence = 3
		entries.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEntries{
			ReconciliationEntries: &v1.FilesystemReconciliationEntries{
				Epoch: 1,
				Entries: []*v1.FilesystemEntry{{Name: []byte("entry2"), DisplayName: "entry2", AccessibleName: true,
					Type: v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE}},
			},
		}
		end.Sequence = 4
		end.FilesystemObservation.Update = &v1.FilesystemObservation_ReconciliationEnd{
			ReconciliationEnd: &v1.FilesystemReconciliationEnd{
				Epoch: 1, EntryCount: 1, UpsertCount: 1, CollectionEndUnixNano: 200,
				EnumerationComplete: true, RemovalChecksComplete: true, Records: 1, NativeCalls: 5,
			},
		}
		for _, batch := range []*v1.Batch{ready, start, entries, end} {
			if err := emit(batch); err != nil {
				return err
			}
		}
		<-ctx.Done()
		return ctx.Err()
	})
	request := &v1.FilesystemObserveRequest{
		Target: filesystemTestTarget(), ContractVersion: 2,
		Reconciliation: &v1.FilesystemReconciliationOptions{
			Projection: v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES,
			MaxEntries: 2,
		},
	}
	original := proto.CloneOf(request)
	directory, err := sdk.FilesystemReconcile(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = directory.Close() })
	request.Target.Root.Generation = "caller mutation"
	request.Target.Path.Components[0][0] = 'x'
	request.Reconciliation.MaxEntries = 99
	request.Reconciliation.Projection = 0
	request.ContractVersion = 1
	close(release)
	select {
	case query := <-requests:
		want := &v1.Request{Probe: "filesystem.observe", Operation: v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
			FilesystemObserve: original, TimeoutMs: query.GetTimeoutMs()}
		if !proto.Equal(query, want) {
			t.Fatalf("reconciliation mixed selectors or borrowed request: %v", query)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	requireOwnedReconciledBaseline(ctx, t, directory)
	if err = directory.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("Close did not cancel source")
	}
	metadata, err := directory.Page(1, 0, 0)
	if err != nil || !metadata.Stale || metadata.Total != 1 {
		t.Fatalf("Close discarded retained stale membership: %+v, %v", metadata, err)
	}
}

func requireOwnedReconciledBaseline(
	ctx context.Context,
	t *testing.T,
	directory *client.FilesystemReconciledDirectory,
) {
	t.Helper()
	metadata, err := directory.Page(0, 0, 0)
	if err != nil || !metadata.Stale || metadata.Total != 0 {
		t.Fatalf("stream open invented a baseline: %+v, %v", metadata, err)
	}
	ready, err := directory.Recv(ctx)
	if err != nil || ready.Kind != client.FilesystemDirectoryUpdateReady || ready.Epoch != 0 {
		t.Fatalf("version-2 Ready = %+v, %v", ready, err)
	}
	ready.Ready.Reconciliation.MaxEntries = 0
	ready.Ready.DirectoryIdentity[0] = 99
	committed, err := directory.Recv(ctx)
	if err != nil || committed.Kind != client.FilesystemDirectoryUpdateCommitted || committed.Epoch != 1 ||
		committed.Added != 0 {
		t.Fatalf("atomic baseline = %+v, %v", committed, err)
	}
	page, err := directory.Page(committed.Epoch, 0, 512)
	if err != nil || page.Stale || page.Total != 1 || len(page.Entries) != 1 ||
		page.Changes[0] != client.FilesystemDirectoryUnchanged {
		t.Fatalf("committed viewport = %+v, %v", page, err)
	}
	page.Entries[0].Name[0] = 'X'
	page.Entries[0].DisplayName = "caller mutation"
	again, err := directory.Page(1, 0, 1)
	if err != nil || string(again.Entries[0].GetName()) != "entry2" || again.Entries[0].GetDisplayName() != "entry2" {
		t.Fatalf("owned viewport mutation changed membership: %+v, %v", again, err)
	}
}
