package runtime_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

func filesystemSession(t *testing.T, grants []filesystem.RootGrant, wire protocol.Options) *client.Client {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	engine, err := brokerruntime.New(ctx, &brokerruntime.Options{FilesystemRoots: grants})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	server, local := net.Pipe()
	finished := make(chan error, 1)
	wire.InstanceID = engine.InstanceID()
	go func() {
		finished <- protocol.Serve(ctx, server, wire, engine.Handle)
	}()
	connection, err := client.Dial(ctx, local, wire)
	if err != nil {
		cancel()
		_ = server.Close()
		_ = engine.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = connection.Close()
		cancel()
		_ = server.Close()
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Error("filesystem protocol session did not stop")
		}
		if closeErr := engine.Close(); closeErr != nil {
			t.Errorf("filesystem runtime cleanup: %v", closeErr)
		}
	})
	return connection
}

func requireFilesystemCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *client.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("status=%v; want %s", err, code)
	}
}

func TestFilesystemSessionHasNoImplicitRoot(t *testing.T) {
	t.Parallel()
	connection := filesystemSession(t, nil, protocol.Options{})
	roots, err := connection.FilesystemRoots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(roots.GetRoots()) != 0 {
		t.Fatal("unconfigured session disclosed or authorized a root")
	}
	_, err = connection.FilesystemStat(t.Context(), &v1.FilesystemTarget{
		Root: &v1.FilesystemRootRef{Id: "home", Generation: "forged"},
		Path: &v1.FilesystemPath{Encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES},
	})
	requireFilesystemCode(t, err, v1.Code_POLICY_DENIED)
}

func TestFilesystemSelectorsCannotBroadenTelemetry(t *testing.T) {
	t.Parallel()
	connection := filesystemSession(t, nil, protocol.Options{})
	queries := map[string]*v1.Request{
		"payload on telemetry": {
			Probe:     "host.metrics",
			Operation: v1.Operation_LIST,
			Filesystem: &v1.FilesystemRequest{
				Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}},
			},
		},
		"legacy filter on filesystem": {
			Probe:     "filesystem",
			Operation: v1.Operation_OPERATION_FILESYSTEM,
			Filter:    &v1.Filter{Pid: 1},
			Filesystem: &v1.FilesystemRequest{
				Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}},
			},
		},
		"discarded nested selector": {
			Probe: "filesystem", Operation: v1.Operation_OPERATION_FILESYSTEM, Filesystem: &v1.FilesystemRequest{},
		},
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := connection.Call(t.Context(), query)
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestFilesystemWireBudgetPreservesConnection(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(root, "binary"),
		bytes.Repeat([]byte{0, 0xff, '\n'}, 2048),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	connection := filesystemSession(
		t,
		[]filesystem.RootGrant{{ID: "data", Path: root, ReadContent: true}},
		protocol.Options{
			MaxFrame: 2048, InitialWindow: 2048,
		},
	)
	roots, err := connection.FilesystemRoots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(roots.GetRoots()) != 1 {
		t.Fatal("configured root unavailable")
	}
	descriptor := roots.GetRoots()[0]
	target := &v1.FilesystemTarget{
		Root: descriptor.GetReference(),
		Path: &v1.FilesystemPath{
			Encoding:   descriptor.GetNameEncoding(),
			Components: [][]byte{filesystemWireName(descriptor.GetNameEncoding(), "binary")},
		},
	}
	_, err = connection.FilesystemRead(t.Context(), &v1.FilesystemReadRequest{Target: target, Length: 4096})
	requireFilesystemCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	entry, err := connection.FilesystemStat(t.Context(), target)
	if err != nil {
		t.Fatalf("independent metadata request failed after oversized range: %v", err)
	}
	if entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE ||
		entry.GetMetadata().GetSize() != 6144 {
		t.Fatalf("native metadata lost after range rejection: %v", entry)
	}
}

func filesystemWireName(encoding v1.FilesystemNameEncoding, value string) []byte {
	if encoding != v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE {
		return []byte(value)
	}
	// The fixture name is ASCII; encode its native UTF-16LE units exactly.
	name := make([]byte, len(value)*2)
	for index := range len(value) {
		name[index*2] = value[index]
	}
	return name
}

func TestFilesystemObservationNativeStreamStaysOutsideTelemetry(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	connection := filesystemSession(t, []filesystem.RootGrant{{
		ID: "observed", Path: root, ObserveMetadata: true,
	}}, protocol.Options{})
	roots, err := connection.FilesystemRoots(t.Context())
	if err != nil || len(roots.GetRoots()) != 1 {
		t.Fatalf("explicit observation root unavailable: roots=%v error=%v", roots, err)
	}
	descriptor := roots.GetRoots()[0]
	if !descriptor.GetObserveMetadataSupported() {
		t.Skip("native directory observation is unsupported on this platform")
	}
	if !descriptor.GetObserveMetadataAllowed() {
		t.Fatal("explicit metadata-observation authority did not reach runtime")
	}
	target := &v1.FilesystemTarget{
		Root: descriptor.GetReference(), Path: &v1.FilesystemPath{Encoding: descriptor.GetNameEncoding()},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	subscription, err := connection.FilesystemObserve(ctx, &v1.FilesystemObserveRequest{
		Target: target, ContractVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Close()
	ready, err := subscription.Recv(ctx)
	observation := ready.GetFilesystemObservation()
	if err != nil || observation.GetContractVersion() != 1 || observation.GetReady() == nil ||
		ready.GetSequence() != 1 || ready.GetInstanceId() != connection.InstanceID() ||
		ready.GetSourceGeneration() == "" || !proto.Equal(observation.GetTarget(), target) ||
		observation.GetReady().GetBackend() == "" || len(observation.GetReady().GetDirectoryIdentity()) == 0 ||
		observation.GetReady().GetMaxObservations() != 2 || observation.GetReady().GetMaxPathComponents() != 32 {
		t.Fatalf("runtime did not forward native version1 Ready: batch=%v error=%v", ready, err)
	}
	if err = os.WriteFile(filepath.Join(root, "created-after-ready"), []byte("owned fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirty, err := subscription.Recv(ctx)
	if err != nil || dirty.GetFilesystemObservation().GetDirectoryDirty() == nil ||
		dirty.GetFilesystemObservation().GetContractVersion() != 1 || dirty.GetSequence() != 2 ||
		dirty.GetSourceGeneration() != ready.GetSourceGeneration() ||
		dirty.GetInstanceId() != ready.GetInstanceId() ||
		!proto.Equal(dirty.GetFilesystemObservation().GetTarget(), target) {
		t.Fatalf("dedicated stream lost typed native invalidation: batch=%v error=%v", dirty, err)
	}
	requireObservationOutsideTelemetry(t, ready, dirty)
	if _, err = connection.FilesystemStat(ctx, target); err != nil {
		t.Fatalf("active observation blocked independent native metadata: %v", err)
	}
}

func requireObservationOutsideTelemetry(t *testing.T, batches ...*v1.Batch) {
	t.Helper()
	for _, batch := range batches {
		if batch.GetMetadata() != nil || len(batch.GetRecords()) != 0 || batch.GetNextCursor() != "" ||
			batch.GetFilesystem() != nil || batch.GetServiceControl() != nil || batch.GetSourceType() != "" ||
			batch.GetCollectionStartUnixNano() != 0 || batch.GetCollectionEndUnixNano() != 0 ||
			batch.GetIntervalMs() != 0 || batch.GetLost() != 0 {
			t.Fatalf("observation gained telemetry, unary result, or history envelope fields: %v", batch)
		}
	}
}
