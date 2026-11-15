package client_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	nativefs "github.com/omniviewdev/systems-broker/internal/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

type filesystemDirectoryNativeSession struct {
	sdk        *client.Client
	ctx        context.Context
	target     *v1.FilesystemTarget
	listCalls  atomic.Int32
	closeCalls atomic.Int32
}

func newFilesystemDirectoryNativeSession(t *testing.T) *filesystemDirectoryNativeSession {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("native directory fixture requires a supported filesystem backend")
	}
	root := t.TempDir()
	for _, name := range []string{"first", "second", "third"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	service, err := nativefs.New(t.Context(), nativefs.Options{
		Roots: []filesystem.RootGrant{{ID: "selected", Path: root}}, MaxCursors: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := service.Close(); closeErr != nil {
			t.Errorf("native filesystem cleanup: %v", closeErr)
		}
	})
	session := &filesystemDirectoryNativeSession{}
	session.sdk, session.ctx = pipeClient(
		t,
		func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			if request.GetFilesystem().GetList() != nil {
				session.listCalls.Add(1)
			}
			if request.GetFilesystem().GetClose() != nil {
				session.closeCalls.Add(1)
			}
			return service.Handle(ctx, request.GetFilesystem(), 64<<10, func(result *v1.FilesystemResult) error {
				return emit(&v1.Batch{Filesystem: result})
			})
		},
	)
	roots, err := session.sdk.FilesystemRoots(session.ctx)
	if err != nil || len(roots.GetRoots()) != 1 {
		t.Fatalf("native explicit root discovery: %v, %v", roots, err)
	}
	rootRef := roots.GetRoots()[0]
	session.target = &v1.FilesystemTarget{
		Root: rootRef.GetReference(), Path: &v1.FilesystemPath{Encoding: rootRef.GetNameEncoding()},
	}
	return session
}

func TestFilesystemDirectoryNativeTransportRotatesReleasesAndStopsAtEOF(t *testing.T) {
	t.Parallel()
	session := newFilesystemDirectoryNativeSession(t)
	request := &v1.FilesystemListRequest{Target: session.target, Limit: 1}
	directory := newTestFilesystemDirectory(session.ctx, t, session.sdk, request)
	if session.listCalls.Load() != 0 {
		t.Fatal("directory construction issued native list")
	}
	first, err := directory.Next(t.Context())
	if err != nil || first.GetNextCursor() == "" || len(first.GetEntries()) != 1 {
		t.Fatalf("first native page: %v, %v", first, err)
	}
	second, err := directory.Next(t.Context())
	if err != nil || second.GetNextCursor() == "" || second.GetNextCursor() == first.GetNextCursor() {
		t.Fatalf("native cursor did not rotate: %v, %v", second, err)
	}
	_, err = session.sdk.FilesystemList(session.ctx, &v1.FilesystemListRequest{
		Target: session.target, Limit: 1, Cursor: first.GetNextCursor(),
	})
	requireFilesystemCode(t, err, v1.Code_RESYNC_REQUIRED)
	directory.Abandon()
	if session.closeCalls.Load() != 0 {
		t.Fatal("Abandon synchronously issued native close")
	}
	if err = directory.Close(t.Context()); err != nil || session.closeCalls.Load() != 1 {
		t.Fatalf("latest native continuation cleanup: %v, calls=%d", err, session.closeCalls.Load())
	}
	// The service allows one cursor. A replacement can start only after cleanup
	// releases the old iterator's actual native resource charge.
	replacement := newTestFilesystemDirectory(session.ctx, t, session.sdk, request)
	requireFilesystemDirectoryNativeEnumeration(t, replacement)
	calls := session.listCalls.Load()
	requireFilesystemDirectoryEOF(t, replacement)
	if err = replacement.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if session.listCalls.Load() != calls || session.closeCalls.Load() != 1 {
		t.Fatalf("EOF caused RPC: list=%d/%d close=%d", session.listCalls.Load(), calls, session.closeCalls.Load())
	}
}

func requireFilesystemDirectoryNativeEnumeration(t *testing.T, directory *client.FilesystemDirectory) {
	t.Helper()
	seen := make(map[string]struct{}, 3)
	eof := false
	for range 8 {
		page, err := directory.Next(t.Context())
		if err != nil || page == nil || len(page.GetEntries()) > 1 {
			t.Fatalf("replacement native page: %v, %v", page, err)
		}
		for _, entry := range page.GetEntries() {
			name := string(entry.GetName())
			if _, exists := seen[name]; exists {
				t.Fatalf("unchanged native fixture repeated name: %q", name)
			}
			seen[name] = struct{}{}
		}
		if page.GetEndOfDirectory() {
			eof = true
			break
		}
	}
	if !eof || len(seen) != 3 {
		t.Fatalf("bounded native enumeration: EOF=%v, names=%d", eof, len(seen))
	}
}
