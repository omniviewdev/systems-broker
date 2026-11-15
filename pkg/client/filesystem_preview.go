package client

import (
	"context"
	"io"
	"sync"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// FilesystemPreviewClient supplies the bounded unary read used by a preview.
// [Client] implements this interface.
type FilesystemPreviewClient interface {
	FilesystemRead(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error)
}

// FilesystemPreview owns one exact unary range, including bytes awaiting consumer
// delivery. It must not be copied. Fetch retains a successful result until Take
// transfers it or Abandon or Close wipes it. There is no native persistent file
// handle: separate previews do not share a held-file or immutable snapshot.
type FilesystemPreview struct {
	api        FilesystemPreviewClient
	sessionCtx context.Context
	request    *v1.FilesystemReadRequest
	content    *FilesystemPreviewContent
	done       chan struct{}
	mu         sync.Mutex
	running    bool
	finished   bool
	abandoned  bool
}

// FilesystemPreviewContent owns a transferred native result without cloning its
// bytes. It must not be copied. The consumer must call Close and serialize access
// to Result with Close; the preview that transferred it can no longer wipe it.
type FilesystemPreviewContent struct {
	result *v1.FilesystemReadResult
	data   []byte
}

// NewFilesystemPreview validates and clones the complete request before any
// native work. It adds no grant or implicit stat. sessionCtx must stay live while
// admitted work drains; only session termination should cancel that context.
func NewFilesystemPreview(
	sessionCtx context.Context,
	api FilesystemPreviewClient,
	request *v1.FilesystemReadRequest,
) (*FilesystemPreview, error) {
	if sessionCtx == nil || api == nil {
		return nil, invalidFilesystemRequest("filesystem preview context and client are required")
	}
	if !validFilesystemReadRequest(request) || proto.Size(request) > filesystemMaxResultBytes {
		return nil, invalidFilesystemRequest("invalid filesystem preview request")
	}
	if err := sessionCtx.Err(); err != nil {
		return nil, err
	}
	return &FilesystemPreview{
		api: api, sessionCtx: sessionCtx, request: proto.CloneOf(request), done: make(chan struct{}),
	}, nil
}

// Fetch admits at most one native call. Concurrent calls return
// RESOURCE_EXHAUSTED, and calls after completion return [io.EOF]. Cancellation
// before admission does no work and permits a later attempt.
//
// Once admitted, Fetch uses the live session context and waits for the actual
// terminal response. Caller cancellation or Abandon discards and wipes the
// eventual bytes before Fetch returns. A successful Fetch retains bytes even
// before the consumer receives its completion message: call Take, Abandon, or
// Close to end that ownership. Canceling ctx after Fetch returns is not disposal.
func (preview *FilesystemPreview) Fetch(ctx context.Context) error {
	preview.mu.Lock()
	if err := preview.admissionError(ctx); err != nil {
		preview.mu.Unlock()
		return err
	}
	preview.running = true
	preview.mu.Unlock()

	// Keep the immutable selection separate from a request handed to the API.
	request := proto.CloneOf(preview.request)
	result, err := preview.api.FilesystemRead(preview.sessionCtx, request)
	if err == nil && (!validFilesystemRead(result, preview.request) || proto.Size(result) > filesystemMaxResultBytes) {
		err = invalidFilesystemResult("invalid filesystem preview result")
	}

	preview.mu.Lock()
	defer preview.mu.Unlock()
	if callerErr := ctx.Err(); callerErr != nil {
		err = callerErr
	} else if sessionErr := preview.sessionCtx.Err(); sessionErr != nil {
		err = sessionErr
	} else if preview.abandoned {
		err = context.Canceled
	}
	if err != nil {
		wipeFilesystemPreviewResult(result)
		preview.abandoned = true
	} else {
		preview.content = &FilesystemPreviewContent{result: result, data: result.GetData()}
	}
	preview.finishLocked()
	return err
}

// Take transfers successful retained content exactly once, without a result or
// data clone. Before completion, after abandonment, or after transfer it returns
// nil. The recipient must close the content; closing this preview after transfer
// does not invalidate the recipient's bytes.
func (preview *FilesystemPreview) Take() *FilesystemPreviewContent {
	preview.mu.Lock()
	defer preview.mu.Unlock()
	if preview.abandoned || !preview.finished {
		return nil
	}
	content := preview.content
	preview.content = nil
	return content
}

// Abandon immediately prevents admission or transfer and wipes pending content.
// It does not cancel an admitted session RPC, wait, or start a goroutine. Fetch
// owns disposal of an eventual native result; Close can join that work.
func (preview *FilesystemPreview) Abandon() {
	preview.mu.Lock()
	defer preview.mu.Unlock()
	preview.abandonLocked()
}

// Close abandons the preview and joins any admitted Fetch. A canceled joining
// context may stop waiting, but cannot release native ownership; a later Close
// with a live context joins the same work. Fetch reports the native/caller error;
// Close only reports an interrupted wait. No cleanup goroutine is detached.
func (preview *FilesystemPreview) Close(ctx context.Context) error {
	if ctx == nil {
		return invalidFilesystemRequest("filesystem preview close context is required")
	}
	preview.mu.Lock()
	preview.abandonLocked()
	done := preview.done
	preview.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		select {
		case <-done:
			return nil
		default:
			return ctx.Err()
		}
	}
}

// Result returns the same owned native result on every call, or nil after Close.
// Treat the result and its nested fields as read-only, and do not use them after
// Close. Revisions and SourceChanged remain weak evidence, not immutable content.
func (content *FilesystemPreviewContent) Result() *v1.FilesystemReadResult {
	if content == nil {
		return nil
	}
	return content.result
}

// Close wipes retained file bytes and invalidates the result view. It is
// idempotent. Previously borrowed result pointers also have their Data cleared.
func (content *FilesystemPreviewContent) Close() {
	if content == nil {
		return
	}
	clear(content.data)
	content.data = nil
	if content.result != nil {
		content.result.Data = nil
	}
	content.result = nil
}

func (preview *FilesystemPreview) admissionError(ctx context.Context) error {
	if ctx == nil {
		return invalidFilesystemRequest("filesystem preview caller context is required")
	}
	if preview.abandoned {
		return context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if preview.running {
		return &Error{Code: v1.Code_RESOURCE_EXHAUSTED, Message: "filesystem preview already has an admitted call"}
	}
	if preview.finished {
		return io.EOF
	}
	return preview.sessionCtx.Err()
}

func (preview *FilesystemPreview) abandonLocked() {
	preview.abandoned = true
	preview.content.Close()
	preview.content = nil
	if !preview.running && !preview.finished {
		preview.finishLocked()
	}
}

func (preview *FilesystemPreview) finishLocked() {
	preview.request = nil
	preview.running = false
	preview.finished = true
	close(preview.done)
}

func wipeFilesystemPreviewResult(result *v1.FilesystemReadResult) {
	if result != nil {
		clear(result.GetData())
		result.Data = nil
	}
}
