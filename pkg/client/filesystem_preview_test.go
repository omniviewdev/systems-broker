package client_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

type filesystemPreviewScript struct {
	read func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error)
}

func (script *filesystemPreviewScript) FilesystemRead(
	ctx context.Context, request *v1.FilesystemReadRequest,
) (*v1.FilesystemReadResult, error) {
	return script.read(ctx, request)
}

func filesystemPreviewRequest() *v1.FilesystemReadRequest {
	return &v1.FilesystemReadRequest{
		Target: filesystemTestTarget(), Offset: 7, Length: 4,
		ExpectedRevision: bytes.Repeat([]byte{1}, 32),
	}
}

func newTestFilesystemPreview(
	t *testing.T, api client.FilesystemPreviewClient, request *v1.FilesystemReadRequest,
) *client.FilesystemPreview {
	t.Helper()
	preview, err := client.NewFilesystemPreview(t.Context(), api, request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := preview.Close(t.Context()); closeErr != nil {
			t.Errorf("preview cleanup: %v", closeErr)
		}
	})
	return preview
}

func TestFilesystemPreviewValidatesBoundedSelectionBeforeRPC(t *testing.T) {
	t.Parallel()
	api := &filesystemPreviewScript{
		read: func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			t.Error("invalid selection issued a read RPC")
			return nil, errors.New("unexpected read")
		},
	}
	cases := map[string]func(*v1.FilesystemReadRequest){
		"root generation": func(request *v1.FilesystemReadRequest) { request.Target.Root.Generation = "" },
		"path traversal": func(request *v1.FilesystemReadRequest) {
			request.Target.Path.Components[0] = []byte("..")
		},
		"component bytes": func(request *v1.FilesystemReadRequest) {
			request.Target.Path.Components[0] = bytes.Repeat([]byte{'x'}, 1025)
		},
		"component count": func(request *v1.FilesystemReadRequest) {
			request.Target.Path.Components = make([][]byte, 65)
			for index := range request.GetTarget().GetPath().GetComponents() {
				request.Target.Path.Components[index] = []byte{'x'}
			}
		},
		"path bytes": func(request *v1.FilesystemReadRequest) {
			request.Target.Path.Components = make([][]byte, 17)
			for index := range request.GetTarget().GetPath().GetComponents() {
				request.Target.Path.Components[index] = bytes.Repeat([]byte{'x'}, 1024)
			}
		},
		"empty range":    func(request *v1.FilesystemReadRequest) { request.Length = 0 },
		"byte bound":     func(request *v1.FilesystemReadRequest) { request.Length = 64<<10 + 1 },
		"offset bound":   func(request *v1.FilesystemReadRequest) { request.Offset = math.MaxInt64 + 1 },
		"range overflow": func(request *v1.FilesystemReadRequest) { request.Offset = math.MaxInt64 - 3 },
		"revision bound": func(request *v1.FilesystemReadRequest) { request.ExpectedRevision = []byte("short") },
		"unknown field bound": func(request *v1.FilesystemReadRequest) {
			unknown := protowire.AppendTag(nil, 99, protowire.BytesType)
			request.ProtoReflect().SetUnknown(protowire.AppendString(unknown, strings.Repeat("x", 64<<10)))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := filesystemPreviewRequest()
			change(request)
			preview, err := client.NewFilesystemPreview(t.Context(), api, request)
			if preview != nil {
				t.Fatal("invalid selection returned an owner")
			}
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestFilesystemPreviewRequiresLiveContextClientAndRequest(t *testing.T) {
	t.Parallel()
	api := &filesystemPreviewScript{}
	for name, construct := range map[string]func() (*client.FilesystemPreview, error){
		"nil client": func() (*client.FilesystemPreview, error) {
			return client.NewFilesystemPreview(t.Context(), nil, filesystemPreviewRequest())
		},
		"nil request": func() (*client.FilesystemPreview, error) {
			return client.NewFilesystemPreview(t.Context(), api, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			preview, err := construct()
			if preview != nil {
				t.Fatal("invalid constructor returned an owner")
			}
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if preview, err := client.NewFilesystemPreview(
		ctx,
		api,
		filesystemPreviewRequest(),
	); preview != nil ||
		!errors.Is(err, context.Canceled) {
		t.Fatalf("terminated session constructor = %v, %v", preview, err)
	}
}

func TestFilesystemPreviewClonesExactQueryAndTransfersWithoutResultClones(t *testing.T) {
	t.Parallel()
	request := filesystemPreviewRequest()
	unknown := protowire.AppendTag(nil, 99, protowire.BytesType)
	request.ProtoReflect().SetUnknown(protowire.AppendString(unknown, "exact-selection"))
	want := proto.CloneOf(request)
	result := filesystemTestRead()
	result.SourceChanged = true
	result.After.Revision[0]++
	payload := result.GetData()
	calls := 0
	api := &filesystemPreviewScript{
		read: func(ctx context.Context, query *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			calls++
			if ctx != t.Context() || !proto.Equal(query, want) {
				t.Error("read lost live session or exact native query")
			}
			query.Target.Root.Id = "api-mutated"
			query.Target.Path.Components[0][0] = 'x'
			query.ExpectedRevision[0]++
			query.Offset++
			query.Length++
			query.ProtoReflect().SetUnknown(nil)
			return result, nil
		},
	}
	preview := newTestFilesystemPreview(t, api, request)
	if calls != 0 || preview.Take() != nil {
		t.Fatal("constructor performed native work or exposed content")
	}
	request.Target.Root.Generation = "caller-mutated"
	request.Target.Path.Components[0][0] = 'y'
	request.ExpectedRevision[0]++
	request.Offset++
	request.Length++
	request.ProtoReflect().SetUnknown(nil)
	if err := preview.Fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	content := preview.Take()
	if content == nil {
		t.Fatal("successful read did not transfer content")
	}
	defer content.Close()
	for range 3 {
		if content.Result() != result || &content.Result().GetData()[0] != &payload[0] {
			t.Fatal("result access cloned native content")
		}
	}
	if preview.Take() != nil {
		t.Fatal("same pending content transferred twice")
	}
	if err := preview.Fetch(t.Context()); !errors.Is(err, io.EOF) || calls != 1 {
		t.Fatalf("completed preview read again: %v, calls=%d", err, calls)
	}
	if err := preview.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.GetData(), []byte{0, 0xff, '\n', 'a'}) || !result.GetSourceChanged() {
		t.Fatal("owner close invalidated transferred bytes or change evidence")
	}
	content.Close()
	if content.Result() != nil || result.GetData() != nil || !bytes.Equal(payload, make([]byte, len(payload))) {
		t.Fatal("content close retained a borrowed native payload")
	}
}

func TestFilesystemPreviewPendingContentWipesOnAbandonOrClose(t *testing.T) {
	t.Parallel()
	for _, closeOwner := range []bool{false, true} {
		t.Run(map[bool]string{false: "abandon", true: "close"}[closeOwner], func(t *testing.T) {
			t.Parallel()
			result := filesystemTestRead()
			payload := result.GetData()
			preview := newTestFilesystemPreview(t, &filesystemPreviewScript{
				read: func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
					return result, nil
				},
			}, filesystemPreviewRequest())
			if err := preview.Fetch(t.Context()); err != nil {
				t.Fatal(err)
			}
			if closeOwner {
				if err := preview.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				preview.Abandon()
			}
			if preview.Take() != nil || result.GetData() != nil || !bytes.Equal(payload, make([]byte, len(payload))) {
				t.Fatal("undelivered content survived owner disposal")
			}
			if err := preview.Fetch(t.Context()); !errors.Is(err, context.Canceled) {
				t.Fatalf("disposed selection admitted a read: %v", err)
			}
		})
	}
}

func TestFilesystemPreviewCanceledBeforeAdmissionCanRetry(t *testing.T) {
	t.Parallel()
	calls := 0
	preview := newTestFilesystemPreview(t, &filesystemPreviewScript{
		read: func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			calls++
			return filesystemTestRead(), nil
		},
	}, filesystemPreviewRequest())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := preview.Fetch(ctx); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("pre-admission cancellation = %v, calls=%d", err, calls)
	}
	if err := preview.Fetch(t.Context()); err != nil || calls != 1 {
		t.Fatalf("retry after unadmitted cancellation = %v, calls=%d", err, calls)
	}
}

func TestFilesystemPreviewConcurrentCancellationAndCloseJoinNativeDrain(t *testing.T) {
	t.Parallel()
	for _, cancelCaller := range []bool{false, true} {
		t.Run(map[bool]string{false: "abandon", true: "caller-cancel"}[cancelCaller], func(t *testing.T) {
			t.Parallel()
			checkFilesystemPreviewNativeDrain(t, cancelCaller)
		})
	}
}

func checkFilesystemPreviewNativeDrain(t *testing.T, cancelCaller bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, terminal := make(chan context.Context, 1), make(chan struct{})
	var terminalOnce sync.Once
	finish := func() { terminalOnce.Do(func() { close(terminal) }) }
	result := filesystemTestRead()
	payload := result.GetData()
	preview := newTestFilesystemPreview(t, &filesystemPreviewScript{
		read: func(rpcCtx context.Context, _ *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			started <- rpcCtx
			<-terminal
			return result, nil
		},
	}, filesystemPreviewRequest())
	t.Cleanup(finish)
	fetched := make(chan error, 1)
	go func() { fetched <- preview.Fetch(ctx) }()
	rpcCtx := filesystemDirectoryReceive(t, started)
	requireFilesystemCode(t, preview.Fetch(t.Context()), v1.Code_RESOURCE_EXHAUSTED)
	if preview.Take() != nil {
		t.Fatal("in-flight content transferred before native completion")
	}
	if cancelCaller {
		cancel()
	} else {
		preview.Abandon()
	}
	canceled, stopWait := context.WithCancel(t.Context())
	stopWait()
	if err := preview.Close(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted close waiter = %v", err)
	}
	joined := make(chan error, 1)
	go func() { joined <- preview.Close(t.Context()) }()
	select {
	case err := <-joined:
		t.Fatalf("close released admitted native ownership early: %v", err)
	default:
	}
	if rpcCtx != t.Context() || rpcCtx.Err() != nil {
		t.Fatal("caller cancellation or close canceled the admitted session RPC")
	}
	finish()
	if err := filesystemDirectoryReceive(t, fetched); !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned native response = %v", err)
	}
	if err := filesystemDirectoryReceive(t, joined); err != nil {
		t.Fatalf("close failed to join drained call: %v", err)
	}
	if preview.Take() != nil || result.GetData() != nil || !bytes.Equal(payload, make([]byte, len(payload))) {
		t.Fatal("late native result retained or transferred abandoned bytes")
	}
	if err := preview.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFilesystemPreviewIdleClosePreventsReadEvenWithCanceledWaiter(t *testing.T) {
	t.Parallel()
	preview := newTestFilesystemPreview(t, &filesystemPreviewScript{
		read: func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			t.Error("closed idle selection issued a read RPC")
			return nil, errors.New("unexpected read")
		},
	}, filesystemPreviewRequest())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := preview.Close(ctx); err != nil {
		t.Fatalf("idle close did not finish synchronously: %v", err)
	}
	if err := preview.Fetch(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed selection admitted native work: %v", err)
	}
}

func TestFilesystemPreviewRejectsAndWipesInvalidNativeRanges(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*v1.FilesystemReadResult){
		"offset":                  func(result *v1.FilesystemReadResult) { result.Offset++ },
		"requested length":        func(result *v1.FilesystemReadResult) { result.RequestedLength++ },
		"oversized content":       func(result *v1.FilesystemReadResult) { result.Data = append(result.GetData(), 'x') },
		"short non-EOF":           func(result *v1.FilesystemReadResult) { result.Data = result.GetData()[:1] },
		"missing metadata":        func(result *v1.FilesystemReadResult) { result.Before = nil },
		"expected revision":       func(result *v1.FilesystemReadResult) { result.Before.Revision[0]++ },
		"missing change evidence": func(result *v1.FilesystemReadResult) { result.After.Revision[0]++ },
		"encoded result bound": func(result *v1.FilesystemReadResult) {
			unknown := protowire.AppendTag(nil, 99, protowire.BytesType)
			result.ProtoReflect().SetUnknown(protowire.AppendString(unknown, strings.Repeat("x", 64<<10)))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := filesystemTestRead()
			change(result)
			payload := result.GetData()
			preview := newTestFilesystemPreview(t, &filesystemPreviewScript{
				read: func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
					return result, nil
				},
			}, filesystemPreviewRequest())
			requireFilesystemCode(t, preview.Fetch(t.Context()), v1.Code_INCOMPATIBLE_VERSION)
			if preview.Take() != nil || result.GetData() != nil || !bytes.Equal(payload, make([]byte, len(payload))) {
				t.Fatal("invalid native range retained owned file bytes")
			}
		})
	}
}

func TestFilesystemPreviewNativeErrorDisposesReturnedPartialContent(t *testing.T) {
	t.Parallel()
	result := filesystemTestRead()
	payload := result.GetData()
	readErr := errors.New("native range failed")
	preview := newTestFilesystemPreview(t, &filesystemPreviewScript{
		read: func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			return result, readErr
		},
	}, filesystemPreviewRequest())
	if err := preview.Fetch(t.Context()); !errors.Is(err, readErr) {
		t.Fatalf("native error changed: %v", err)
	}
	if preview.Take() != nil || result.GetData() != nil || !bytes.Equal(payload, make([]byte, len(payload))) {
		t.Fatal("native error retained a partial payload")
	}
}

func TestFilesystemPreviewTransferredContentWipesOriginalEvenAfterViewMutation(t *testing.T) {
	t.Parallel()
	result := filesystemTestRead()
	original := result.GetData()
	preview := newTestFilesystemPreview(t, &filesystemPreviewScript{
		read: func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			return result, nil
		},
	}, filesystemPreviewRequest())
	if err := preview.Fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	content := preview.Take()
	if content == nil {
		t.Fatal("missing native content")
	}
	replacement := []byte("consumer-replaced")
	content.Result().Data = replacement
	content.Close()
	content.Close()
	if !bytes.Equal(original, make([]byte, len(original))) || result.GetData() != nil ||
		!bytes.Equal(replacement, []byte("consumer-replaced")) {
		t.Fatal("content disposal lost original bytes or wiped unrelated consumer storage")
	}
}

func TestFilesystemPreviewSessionTerminationDisposesDecodedContent(t *testing.T) {
	t.Parallel()
	sessionCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := filesystemTestRead()
	payload := result.GetData()
	api := &filesystemPreviewScript{
		read: func(ctx context.Context, _ *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
			if ctx != sessionCtx {
				t.Error("read replaced its session context")
			}
			cancel()
			return result, nil
		},
	}
	preview, err := client.NewFilesystemPreview(sessionCtx, api, filesystemPreviewRequest())
	if err != nil {
		t.Fatal(err)
	}
	defer preview.Abandon()
	if err = preview.Fetch(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("terminated session returned content: %v", err)
	}
	if preview.Take() != nil || result.GetData() != nil || !bytes.Equal(payload, make([]byte, len(payload))) {
		t.Fatal("decoded bytes survived native session termination")
	}
	if err = preview.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
