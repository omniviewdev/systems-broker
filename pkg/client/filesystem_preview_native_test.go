package client_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"unicode/utf16"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	nativefs "github.com/omniviewdev/systems-broker/internal/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const filesystemPreviewNativeRange = 32 << 10

type filesystemPreviewNativeSession struct {
	sdk      *client.Client
	ctx      context.Context
	target   *v1.FilesystemTarget
	filePath string
	payload  []byte
}

func newFilesystemPreviewNativeSession(
	t *testing.T, decoded chan<- struct{}, terminal <-chan struct{},
) *filesystemPreviewNativeSession {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("native preview fixture requires a supported filesystem backend")
	}
	root := t.TempDir()
	name := "range-世界.bin"
	if runtime.GOOS == "linux" {
		name = "range-\xff.bin"
	}
	session := &filesystemPreviewNativeSession{
		filePath: filepath.Join(root, name), payload: bytes.Repeat([]byte{0, 0xff, '\x1b', 'x'}, 8197),
	}
	if err := os.WriteFile(session.filePath, session.payload, 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := nativefs.New(t.Context(), nativefs.Options{
		Roots: []filesystem.RootGrant{{ID: "selected", Path: root, ReadContent: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := service.Close(); closeErr != nil {
			t.Errorf("native preview fixture cleanup: %v", closeErr)
		}
	})
	session.sdk, session.ctx = pipeClient(
		t,
		func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
			handleErr := service.Handle(ctx, request.GetFilesystem(), 64<<10, func(result *v1.FilesystemResult) error {
				return emit(&v1.Batch{Filesystem: result})
			})
			if handleErr != nil || request.GetFilesystem().GetRead() == nil || terminal == nil {
				return handleErr
			}
			close(decoded)
			select {
			case <-terminal:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	)
	roots, err := session.sdk.FilesystemRoots(session.ctx)
	if err != nil || len(roots.GetRoots()) != 1 {
		t.Fatalf("native preview root discovery: %v, %v", roots, err)
	}
	selected := roots.GetRoots()[0]
	if !selected.GetContentReadAllowed() || !selected.GetContentReadSupported() {
		t.Fatalf("native fixture did not expose its explicit content grant: %v", selected)
	}
	component := []byte(name)
	if selected.GetNameEncoding() == v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE {
		units := utf16.Encode([]rune(name))
		component = make([]byte, len(units)*2)
		for index, unit := range units {
			binary.LittleEndian.PutUint16(component[index*2:], unit)
		}
	}
	session.target = &v1.FilesystemTarget{
		Root: selected.GetReference(),
		Path: &v1.FilesystemPath{Encoding: selected.GetNameEncoding(), Components: [][]byte{component}},
	}
	return session
}

func TestFilesystemPreviewNativeTransportTransfersExactBoundedBinaryRange(t *testing.T) {
	t.Parallel()
	session := newFilesystemPreviewNativeSession(t, nil, nil)
	entry, err := session.sdk.FilesystemStat(session.ctx, session.target)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := client.NewFilesystemPreview(session.ctx, session.sdk, &v1.FilesystemReadRequest{
		Target: session.target, Length: filesystemPreviewNativeRange,
		ExpectedRevision: entry.GetMetadata().GetRevision(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer preview.Abandon()
	if err = preview.Fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	content := preview.Take()
	if content == nil {
		t.Fatal("native unary result did not transfer")
	}
	defer content.Close()
	result := content.Result()
	if !bytes.Equal(result.GetData(), session.payload[:filesystemPreviewNativeRange]) || result.GetEof() ||
		result.GetRequestedLength() != filesystemPreviewNativeRange || result.GetOffset() != 0 ||
		len(result.GetBefore().GetRevision()) != 32 || len(result.GetAfter().GetRevision()) != 32 {
		t.Fatal("native transfer changed binary bytes, bounds, or weak revision evidence")
	}
	if err = preview.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if content.Result() != result || len(result.GetData()) != filesystemPreviewNativeRange {
		t.Fatal("preview close invalidated consumer-owned native bytes")
	}
	assertFilesystemPreviewNextNativeRangeIsNotSnapshot(t, session)
	borrowed := result.GetData()
	content.Close()
	if result.GetData() != nil || !bytes.Equal(borrowed, make([]byte, len(borrowed))) {
		t.Fatal("native transferred payload survived consumer close")
	}
}

func assertFilesystemPreviewNextNativeRangeIsNotSnapshot(t *testing.T, session *filesystemPreviewNativeSession) {
	t.Helper()
	// Only this fixture changes. A second unary range must reopen the native name,
	// not imply that the first preview established a persistent held-file snapshot.
	replacement := bytes.Repeat([]byte{'z'}, len(session.payload)+1)
	if err := os.WriteFile(session.filePath, replacement, 0o600); err != nil {
		t.Fatal(err)
	}
	preview, err := client.NewFilesystemPreview(session.ctx, session.sdk, &v1.FilesystemReadRequest{
		Target: session.target, Offset: filesystemPreviewNativeRange, Length: filesystemPreviewNativeRange,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer preview.Abandon()
	if err = preview.Fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	content := preview.Take()
	if content == nil {
		t.Fatal("second unary range did not transfer")
	}
	defer content.Close()
	result := content.Result()
	if !result.GetEof() || result.GetOffset() != filesystemPreviewNativeRange ||
		!bytes.Equal(result.GetData(), replacement[filesystemPreviewNativeRange:]) {
		t.Fatal("second preview did not report the current native file's short EOF range")
	}
}

type filesystemPreviewNativeResult struct {
	value   *v1.FilesystemReadResult
	payload []byte
}

func TestFilesystemPreviewNativeTransportCancellationDrainsDecodedResultBeforeWipe(t *testing.T) {
	t.Parallel()
	decoded, terminal := make(chan struct{}), make(chan struct{})
	var terminalOnce sync.Once
	finish := func() { terminalOnce.Do(func() { close(terminal) }) }
	session := newFilesystemPreviewNativeSession(t, decoded, terminal)
	t.Cleanup(finish)
	observed := make(chan filesystemPreviewNativeResult, 1)
	api := &filesystemPreviewScript{
		read: func(ctx context.Context, request *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			result, readErr := session.sdk.FilesystemRead(ctx, request)
			if result != nil {
				observed <- filesystemPreviewNativeResult{value: result, payload: result.GetData()}
			}
			return result, readErr
		},
	}
	preview, err := client.NewFilesystemPreview(session.ctx, api, &v1.FilesystemReadRequest{
		Target: session.target, Length: filesystemPreviewNativeRange,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer preview.Abandon()
	callerCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fetched := make(chan error, 1)
	go func() { fetched <- preview.Fetch(callerCtx) }()
	filesystemDirectoryReceive(t, decoded)
	cancel()
	waitCtx, stopWait := context.WithCancel(t.Context())
	stopWait()
	if err = preview.Close(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("close released native transport before terminal response: %v", err)
	}
	if session.ctx.Err() != nil {
		t.Fatal("caller cancellation terminated the admitted native session")
	}
	select {
	case err = <-fetched:
		t.Fatalf("native transport returned before terminal response: %v", err)
	default:
	}
	finish()
	if err = filesystemDirectoryReceive(t, fetched); !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned native response = %v", err)
	}
	if err = preview.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	actual := filesystemDirectoryReceive(t, observed)
	if len(actual.payload) != filesystemPreviewNativeRange || actual.value.GetData() != nil ||
		!bytes.Equal(actual.payload, make([]byte, len(actual.payload))) || preview.Take() != nil {
		t.Fatal("native decoded bytes were discarded before ownership recovery or escaped wiping")
	}
}
