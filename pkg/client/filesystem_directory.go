package client

import (
	"context"
	"errors"
	"io"
	"sync"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// FilesystemDirectoryClient supplies the typed operations needed to own a live
// directory iterator. [Client] implements this interface.
type FilesystemDirectoryClient interface {
	FilesystemList(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error)
	FilesystemClose(context.Context, *v1.FilesystemCloseRequest) error
}

// FilesystemDirectory owns one rotating native directory continuation. It retains
// no pages and must not be copied. Use Next to advance it and Close to join cleanup.
// Returned cursors must not be resumed or closed independently of this owner.
type FilesystemDirectory struct {
	api        FilesystemDirectoryClient
	sessionCtx context.Context
	request    *v1.FilesystemListRequest
	done       chan struct{}
	closeErr   error
	cursor     string
	mu         sync.Mutex
	running    bool
	abandoned  bool
	finished   bool
	eof        bool
}

// NewFilesystemDirectory validates and clones an initial exact native query
// without issuing an RPC. An initial continuation is not accepted. sessionCtx
// must remain live until cleanup completes; canceling it can prevent token
// recovery, leaving broker session teardown or cursor expiry to release resources.
func NewFilesystemDirectory(
	sessionCtx context.Context,
	api FilesystemDirectoryClient,
	request *v1.FilesystemListRequest,
) (*FilesystemDirectory, error) {
	if sessionCtx == nil || api == nil {
		return nil, invalidFilesystemRequest("filesystem directory context and client are required")
	}
	if request == nil || !validFilesystemTarget(request.GetTarget()) || request.GetCursor() != "" ||
		request.GetLimit() > filesystemMaxPageEntries || proto.Size(request) > filesystemMaxResultBytes {
		return nil, invalidFilesystemRequest("invalid initial filesystem directory request")
	}
	if err := sessionCtx.Err(); err != nil {
		return nil, err
	}
	return &FilesystemDirectory{
		api: api, sessionCtx: sessionCtx, request: proto.CloneOf(request), done: make(chan struct{}),
	}, nil
}

// Next returns one actual native-order page, including the final possibly empty
// EOF page once. Later calls return [io.EOF] without an RPC. Concurrent Next calls
// are rejected with RESOURCE_EXHAUSTED rather than queued. Cancellation before
// admission does no work and does not abandon the directory.
//
// Once admitted, the call uses the session context and does not return until the
// RPC and any required cleanup finish. Caller cancellation, Abandon, or a list
// error makes the owner terminal; Next discards the page and joins any cleanup
// error with the operation error. Further calls then return [context.Canceled].
func (directory *FilesystemDirectory) Next(ctx context.Context) (*v1.FilesystemListResult, error) {
	directory.mu.Lock()
	if err := directory.admissionError(ctx); err != nil {
		directory.mu.Unlock()
		return nil, err
	}
	directory.running = true
	previous := directory.cursor
	directory.mu.Unlock()

	// Keep the immutable template separate from requests handed to the API.
	// This bounded clone also preserves unknown protobuf query fields exactly.
	request := proto.CloneOf(directory.request)
	request.Cursor = previous
	page, err := directory.api.FilesystemList(directory.sessionCtx, request)
	return directory.finishNext(ctx, previous, page, err)
}

// Abandon immediately prevents further Next admission. It performs no RPC and
// starts no goroutine. An admitted Next disposes its eventual continuation;
// otherwise Close must be called to dispose an idle continuation.
func (directory *FilesystemDirectory) Abandon() {
	directory.mu.Lock()
	defer directory.mu.Unlock()
	directory.abandonLocked()
}

// Close abandons the directory and returns its repeatable cleanup result. Exactly
// one admitted Next or initiating Close performs cleanup with the session context.
// The initiating call waits for actual completion even if ctx is canceled; no
// cleanup goroutine is detached. A concurrent joining Close may stop waiting on
// ctx cancellation without ending ownership or changing the stored result.
// Calling Close again with a live context joins that same cleanup. Close reports
// cleanup errors; Next separately reports its list or caller-cancellation error.
func (directory *FilesystemDirectory) Close(ctx context.Context) error {
	if ctx == nil {
		return invalidFilesystemRequest("filesystem directory close context is required")
	}
	directory.mu.Lock()
	directory.abandonLocked()
	if directory.finished {
		err := directory.closeErr
		directory.mu.Unlock()
		return err
	}
	if directory.running {
		directory.mu.Unlock()
		return directory.waitClosed(ctx)
	}
	directory.running = true
	cursor := directory.cursor
	directory.mu.Unlock()

	err := directory.closeCursor(cursor)
	directory.mu.Lock()
	directory.finishCloseLocked(err)
	directory.mu.Unlock()
	return err
}

func (directory *FilesystemDirectory) admissionError(ctx context.Context) error {
	if ctx == nil {
		return invalidFilesystemRequest("filesystem directory caller context is required")
	}
	if directory.abandoned {
		return context.Canceled
	}
	if directory.eof {
		return io.EOF
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if directory.running {
		return &Error{Code: v1.Code_RESOURCE_EXHAUSTED, Message: "filesystem directory already has an admitted call"}
	}
	return directory.sessionCtx.Err()
}

func (directory *FilesystemDirectory) finishNext(
	ctx context.Context,
	previous string,
	page *v1.FilesystemListResult,
	listErr error,
) (*v1.FilesystemListResult, error) {
	directory.mu.Lock()
	directory.cursor = previous
	if page != nil {
		// A returned token replaces the consumed token, including on an error.
		directory.cursor = page.GetNextCursor()
	} else if listErr == nil {
		listErr = invalidFilesystemResult("filesystem list returned no page")
	}
	operationErr := errors.Join(listErr, ctx.Err(), directory.sessionCtx.Err())
	if !directory.abandoned && operationErr == nil {
		directory.eof = page.GetEndOfDirectory()
		directory.running = false
		directory.mu.Unlock()
		return page, nil
	}
	directory.abandoned = true
	cursor := directory.cursor
	directory.mu.Unlock()

	closeErr := directory.closeCursor(cursor)
	directory.mu.Lock()
	directory.finishCloseLocked(closeErr)
	directory.mu.Unlock()
	if operationErr == nil {
		operationErr = context.Canceled
	}
	return nil, errors.Join(operationErr, closeErr)
}

func (directory *FilesystemDirectory) abandonLocked() {
	directory.abandoned = true
	if !directory.running && directory.cursor == "" && !directory.finished {
		directory.finishCloseLocked(nil)
	}
}

func (directory *FilesystemDirectory) finishCloseLocked(err error) {
	// Keep the token and running charge until the cleanup RPC actually returns.
	directory.cursor = ""
	directory.running = false
	directory.closeErr = err
	directory.finished = true
	close(directory.done)
}

func (directory *FilesystemDirectory) closeCursor(cursor string) error {
	if cursor == "" {
		return nil
	}
	if err := directory.sessionCtx.Err(); err != nil {
		return err
	}
	return directory.api.FilesystemClose(directory.sessionCtx, &v1.FilesystemCloseRequest{
		Root: directory.request.GetTarget().GetRoot(), Cursor: cursor,
	})
}

func (directory *FilesystemDirectory) waitClosed(ctx context.Context) error {
	select {
	case <-directory.done:
	case <-ctx.Done():
		// Prefer the stored result if cleanup completed concurrently with waiting
		// cancellation. A canceled waiter never changes shared cleanup state.
		select {
		case <-directory.done:
		default:
			return ctx.Err()
		}
	}
	directory.mu.Lock()
	defer directory.mu.Unlock()
	return directory.closeErr
}
