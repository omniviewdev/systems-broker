package client_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

type filesystemDirectoryScript struct {
	list  func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error)
	close func(context.Context, *v1.FilesystemCloseRequest) error
}

func (script *filesystemDirectoryScript) FilesystemList(
	ctx context.Context, request *v1.FilesystemListRequest,
) (*v1.FilesystemListResult, error) {
	return script.list(ctx, request)
}

func (script *filesystemDirectoryScript) FilesystemClose(
	ctx context.Context, request *v1.FilesystemCloseRequest,
) error {
	return script.close(ctx, request)
}

type filesystemDirectoryPage struct {
	page *v1.FilesystemListResult
	err  error
}

func filesystemDirectoryReceive[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("filesystem directory work did not complete")
		var zero T
		return zero
	}
}

func filesystemDirectoryRequest() *v1.FilesystemListRequest {
	return &v1.FilesystemListRequest{Target: filesystemTestTarget(), Limit: 2}
}

func newTestFilesystemDirectory(
	ctx context.Context,
	t *testing.T,
	api client.FilesystemDirectoryClient,
	request *v1.FilesystemListRequest,
) *client.FilesystemDirectory {
	t.Helper()
	directory, err := client.NewFilesystemDirectory(ctx, api, request)
	if err != nil {
		t.Fatal(err)
	}
	return directory
}

func requireFilesystemDirectoryEOF(t *testing.T, directory *client.FilesystemDirectory) {
	t.Helper()
	for range 3 {
		if page, err := directory.Next(t.Context()); page != nil || !errors.Is(err, io.EOF) {
			t.Fatalf("post-EOF result = %v, %v", page, err)
		}
	}
}

func TestFilesystemDirectoryValidatesBeforeCloningOrRPC(t *testing.T) {
	t.Parallel()
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			t.Error("invalid constructor issued list RPC")
			return nil, errors.New("unexpected list")
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error {
			t.Error("invalid constructor issued close RPC")
			return errors.New("unexpected close")
		},
	}
	cases := map[string]func(*v1.FilesystemListRequest){
		"initial cursor":  func(request *v1.FilesystemListRequest) { request.Cursor = "already-owned" },
		"root generation": func(request *v1.FilesystemListRequest) { request.Target.Root.Generation = "" },
		"path traversal":  func(request *v1.FilesystemListRequest) { request.Target.Path.Components[0] = []byte("..") },
		"page bound":      func(request *v1.FilesystemListRequest) { request.Limit = 1025 },
		"unknown field bound": func(request *v1.FilesystemListRequest) {
			unknown := protowire.AppendTag(nil, 99, protowire.BytesType)
			request.ProtoReflect().SetUnknown(protowire.AppendString(unknown, strings.Repeat("x", 64<<10)))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := filesystemDirectoryRequest()
			change(request)
			directory, err := client.NewFilesystemDirectory(t.Context(), api, request)
			if directory != nil {
				t.Fatal("invalid constructor returned an owner")
			}
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
	for name, construct := range map[string]func() (*client.FilesystemDirectory, error){
		"nil request": func() (*client.FilesystemDirectory, error) {
			return client.NewFilesystemDirectory(t.Context(), api, nil)
		},
		"nil client": func() (*client.FilesystemDirectory, error) {
			return client.NewFilesystemDirectory(t.Context(), nil, filesystemDirectoryRequest())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			directory, err := construct()
			if directory != nil {
				t.Fatal("invalid constructor returned an owner")
			}
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestFilesystemDirectoryClonesExactQueryAndReturnsEmptyEOFOnce(t *testing.T) {
	t.Parallel()
	request := filesystemDirectoryRequest()
	request.IncludeMetadata = true
	unknown := protowire.AppendTag(nil, 99, protowire.BytesType)
	request.ProtoReflect().SetUnknown(protowire.AppendString(unknown, "exact-query"))
	want := proto.CloneOf(request)
	var calls int
	api := &filesystemDirectoryScript{
		list: func(ctx context.Context, query *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			if ctx != t.Context() {
				t.Error("list did not use session context")
			}
			want.Cursor = ""
			if calls > 0 {
				want.Cursor = "current-token"
			}
			if !proto.Equal(query, want) {
				t.Errorf("directory query changed: got %v, want %v", query, want)
			}
			calls++
			if calls == 1 {
				query.Target.Root.Id = "api-mutated"
				query.Target.Path.Components[0][0] = 'x'
				query.ProtoReflect().SetUnknown(nil)
				return &v1.FilesystemListResult{NextCursor: "current-token"}, nil
			}
			return &v1.FilesystemListResult{EndOfDirectory: true}, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error {
			t.Error("EOF or never-started owner issued close RPC")
			return nil
		},
	}
	directory := newTestFilesystemDirectory(t.Context(), t, api, request)
	if calls != 0 {
		t.Fatal("constructor eagerly listed directory")
	}
	request.Target.Root.Generation = "caller-mutated"
	request.Target.Path.Components[0][0] = 'y'
	request.Limit = 1
	request.IncludeMetadata = false
	request.ProtoReflect().SetUnknown(nil)
	first, err := directory.Next(t.Context())
	if err != nil || first.GetNextCursor() != "current-token" {
		t.Fatalf("first page = %v, %v", first, err)
	}
	first.NextCursor = "caller-mutated"
	last, err := directory.Next(t.Context())
	if err != nil || last == nil || !last.GetEndOfDirectory() || len(last.GetEntries()) != 0 {
		t.Fatalf("last actual empty page = %v, %v", last, err)
	}
	requireFilesystemDirectoryEOF(t, directory)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if page, nextErr := directory.Next(canceled); page != nil || !errors.Is(nextErr, io.EOF) {
		t.Fatalf("cancellation changed accepted EOF: %v, %v", page, nextErr)
	}
	if calls != 2 {
		t.Fatalf("EOF caused extra RPCs: %d", calls)
	}
	if err = directory.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	unused := newTestFilesystemDirectory(t.Context(), t, api, filesystemDirectoryRequest())
	unused.Abandon()
	if err = unused.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("closing never-started owner issued list RPC")
	}
}

func TestFilesystemDirectoryCanceledAdmissionAndBusyDoNotPoisonOwner(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	finished := make(chan filesystemDirectoryPage, 1)
	var calls atomic.Int32
	api := &filesystemDirectoryScript{
		list: func(ctx context.Context, request *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			if ctx != t.Context() {
				t.Error("admitted list used caller context")
			}
			if calls.Add(1) != 1 {
				if request.GetCursor() != "kept-token" {
					t.Error("rejected admission lost current token")
				}
				return &v1.FilesystemListResult{EndOfDirectory: true}, nil
			}
			started <- struct{}{}
			select {
			case <-release:
				return &v1.FilesystemListResult{NextCursor: "kept-token"}, nil
			case <-t.Context().Done():
				return nil, t.Context().Err()
			}
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error {
			t.Error("rejected admission abandoned successful owner")
			return nil
		},
	}
	directory := newTestFilesystemDirectory(t.Context(), t, api, filesystemDirectoryRequest())
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := directory.Next(canceled); page != nil || !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatalf("canceled first admission = %v, %v, calls=%d", page, err, calls.Load())
	}
	go func() {
		page, err := directory.Next(t.Context())
		finished <- filesystemDirectoryPage{page: page, err: err}
	}()
	filesystemDirectoryReceive(t, started)
	requireFilesystemDirectoryRejectedAdmissions(canceled, t, directory, &calls)
	close(release)
	first := filesystemDirectoryReceive(t, finished)
	if first.err != nil || first.page.GetNextCursor() != "kept-token" {
		t.Fatalf("rejected admission changed active result: %v, %v", first.page, first.err)
	}
	if page, err := directory.Next(t.Context()); err != nil || !page.GetEndOfDirectory() {
		t.Fatalf("owner did not survive rejected admission: %v, %v", page, err)
	}
	if err := directory.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func requireFilesystemDirectoryRejectedAdmissions(
	canceled context.Context,
	t *testing.T,
	directory *client.FilesystemDirectory,
	calls *atomic.Int32,
) {
	t.Helper()
	if _, err := directory.Next(t.Context()); err == nil {
		t.Fatal("overlapping Next was admitted")
	} else {
		requireFilesystemCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
	if page, err := directory.Next(canceled); page != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled overlapping admission = %v, %v", page, err)
	}
	if calls.Load() != 1 {
		t.Fatal("rejected admission issued list RPC")
	}
}

func TestFilesystemDirectoryAbandonedRotationDisposesLatestBeforeRelease(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		abandon bool
	}{
		{name: "caller cancellation"},
		{name: "explicit abandonment", abandon: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			testFilesystemDirectoryAbandonedRotation(t, test.abandon)
		})
	}
}

type filesystemDirectoryRotation struct {
	directory      *client.FilesystemDirectory
	started        chan struct{}
	releaseList    chan struct{}
	cleanupStarted chan *v1.FilesystemCloseRequest
	releaseCleanup chan struct{}
	nextDone       chan filesystemDirectoryPage
	closeDone      chan error
	cleanupErr     error
	calls          atomic.Int32
	closes         atomic.Int32
}

func newFilesystemDirectoryRotation(t *testing.T) *filesystemDirectoryRotation {
	t.Helper()
	rotation := &filesystemDirectoryRotation{
		started:        make(chan struct{}, 1),
		releaseList:    make(chan struct{}),
		cleanupStarted: make(chan *v1.FilesystemCloseRequest, 1),
		releaseCleanup: make(chan struct{}),
		nextDone:       make(chan filesystemDirectoryPage, 1),
		closeDone:      make(chan error, 2),
		cleanupErr:     errors.New("late cleanup failed"),
	}
	api := &filesystemDirectoryScript{
		list: func(ctx context.Context, request *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			if ctx != t.Context() || ctx.Err() != nil {
				t.Error("rotation did not retain live session context")
			}
			if rotation.calls.Add(1) == 1 {
				return &v1.FilesystemListResult{NextCursor: "consumed-token"}, nil
			}
			if request.GetCursor() != "consumed-token" {
				t.Error("rotation did not consume previous token")
			}
			rotation.started <- struct{}{}
			select {
			case <-rotation.releaseList:
				return &v1.FilesystemListResult{NextCursor: "late-token"}, nil
			case <-t.Context().Done():
				return nil, t.Context().Err()
			}
		},
		close: func(ctx context.Context, request *v1.FilesystemCloseRequest) error {
			if ctx != t.Context() || ctx.Err() != nil {
				t.Error("cleanup did not retain live session context")
			}
			rotation.closes.Add(1)
			rotation.cleanupStarted <- request
			select {
			case <-rotation.releaseCleanup:
				return rotation.cleanupErr
			case <-t.Context().Done():
				return t.Context().Err()
			}
		},
	}
	rotation.directory = newTestFilesystemDirectory(t.Context(), t, api, filesystemDirectoryRequest())
	if _, err := rotation.directory.Next(t.Context()); err != nil {
		t.Fatal(err)
	}
	return rotation
}

func testFilesystemDirectoryAbandonedRotation(t *testing.T, abandon bool) {
	t.Helper()
	rotation := newFilesystemDirectoryRotation(t)
	view, cancelView := context.WithCancel(t.Context())
	defer cancelView()
	go func() {
		page, err := rotation.directory.Next(view)
		rotation.nextDone <- filesystemDirectoryPage{page: page, err: err}
	}()
	filesystemDirectoryReceive(t, rotation.started)
	if abandon {
		rotation.directory.Abandon()
	} else {
		cancelView()
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := rotation.directory.Close(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled close join = %v", err)
	}
	select {
	case request := <-rotation.cleanupStarted:
		t.Fatalf("closed consumed token before rotation returned: %v", request)
	default:
	}
	for range 2 {
		go func() { rotation.closeDone <- rotation.directory.Close(t.Context()) }()
	}
	close(rotation.releaseList)
	closed := filesystemDirectoryReceive(t, rotation.cleanupStarted)
	if closed.GetCursor() != "late-token" || !proto.Equal(closed.GetRoot(), filesystemTestTarget().GetRoot()) {
		t.Fatalf("cleanup used wrong rotating identity: %v", closed)
	}
	requireFilesystemDirectoryRotationPending(canceled, t, rotation)
	close(rotation.releaseCleanup)
	requireFilesystemDirectoryRotationComplete(canceled, t, rotation)
}

func requireFilesystemDirectoryRotationPending(
	canceled context.Context, t *testing.T, rotation *filesystemDirectoryRotation,
) {
	t.Helper()
	select {
	case result := <-rotation.nextDone:
		t.Fatalf("Next returned before cleanup: %v", result.err)
	case err := <-rotation.closeDone:
		t.Fatalf("Close returned before cleanup: %v", err)
	default:
	}
	if err := rotation.directory.Close(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled cleanup join = %v", err)
	}
	if _, err := rotation.directory.Next(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned owner admitted Next: %v", err)
	}
}

func requireFilesystemDirectoryRotationComplete(
	canceled context.Context, t *testing.T, rotation *filesystemDirectoryRotation,
) {
	t.Helper()
	result := filesystemDirectoryReceive(t, rotation.nextDone)
	if result.page != nil || !errors.Is(result.err, context.Canceled) || !errors.Is(result.err, rotation.cleanupErr) {
		t.Fatalf("late result lost abandonment or cleanup error: %v, %v", result.page, result.err)
	}
	for range 2 {
		if err := filesystemDirectoryReceive(t, rotation.closeDone); !errors.Is(err, rotation.cleanupErr) {
			t.Fatalf("concurrent Close changed cleanup result: %v", err)
		}
	}
	if err := rotation.directory.Close(canceled); !errors.Is(err, rotation.cleanupErr) ||
		rotation.closes.Load() != 1 || rotation.calls.Load() != 2 {
		t.Fatalf("repeat Close = %v, close RPCs=%d, list RPCs=%d",
			err, rotation.closes.Load(), rotation.calls.Load())
	}
}

func TestFilesystemDirectoryInitiatingCloseRetainsOwnershipDespiteCancellation(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	initiated := make(chan error, 1)
	joined := make(chan error, 1)
	cleanupErr := errors.New("idle cleanup failed")
	var closes atomic.Int32
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			return &v1.FilesystemListResult{NextCursor: "idle-token"}, nil
		},
		close: func(ctx context.Context, request *v1.FilesystemCloseRequest) error {
			if ctx != t.Context() || ctx.Err() != nil || request.GetCursor() != "idle-token" {
				t.Error("idle cleanup changed session context or token")
			}
			closes.Add(1)
			started <- struct{}{}
			select {
			case <-release:
				return cleanupErr
			case <-t.Context().Done():
				return t.Context().Err()
			}
		},
	}
	directory := newTestFilesystemDirectory(t.Context(), t, api, filesystemDirectoryRequest())
	if _, err := directory.Next(t.Context()); err != nil {
		t.Fatal(err)
	}
	directory.Abandon()
	if closes.Load() != 0 {
		t.Fatal("Abandon issued cleanup RPC")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	go func() { initiated <- directory.Close(canceled) }()
	filesystemDirectoryReceive(t, started)
	if err := directory.Close(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled joining Close = %v", err)
	}
	go func() { joined <- directory.Close(t.Context()) }()
	select {
	case err := <-initiated:
		t.Fatalf("initiating Close released ownership on wait cancellation: %v", err)
	case err := <-joined:
		t.Fatalf("joining Close completed before actual cleanup: %v", err)
	default:
	}
	close(release)
	if err := filesystemDirectoryReceive(t, initiated); !errors.Is(err, cleanupErr) {
		t.Fatalf("initiating Close = %v", err)
	}
	if err := filesystemDirectoryReceive(t, joined); !errors.Is(err, cleanupErr) {
		t.Fatalf("joining Close = %v", err)
	}
	if err := directory.Close(t.Context()); !errors.Is(err, cleanupErr) || closes.Load() != 1 {
		t.Fatalf("repeated cleanup = %v, calls=%d", err, closes.Load())
	}
}

type filesystemDirectoryListFailureCase struct {
	name       string
	page       *v1.FilesystemListResult
	err        error
	closeToken string
}

func TestFilesystemDirectoryListFailureDisposesOnlyRecoverableToken(t *testing.T) {
	t.Parallel()
	listErr := errors.New("list failed")
	cases := []filesystemDirectoryListFailureCase{
		{name: "no returned page", err: listErr, closeToken: "previous-token"},
		{name: "returned rotating token", page: &v1.FilesystemListResult{NextCursor: "new-token"},
			err: listErr, closeToken: "new-token"},
		{name: "missing page without error", closeToken: "previous-token"},
		{name: "returned EOF consumed previous", page: &v1.FilesystemListResult{EndOfDirectory: true}, err: listErr},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			testFilesystemDirectoryListFailure(t, test)
		})
	}
}

func testFilesystemDirectoryListFailure(t *testing.T, test filesystemDirectoryListFailureCase) {
	t.Helper()
	cleanupErr := errors.New("cleanup failed")
	var calls, closes int
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			calls++
			if calls == 1 {
				return &v1.FilesystemListResult{NextCursor: "previous-token"}, nil
			}
			return test.page, test.err
		},
		close: func(_ context.Context, request *v1.FilesystemCloseRequest) error {
			closes++
			if request.GetCursor() != test.closeToken || test.closeToken == "" {
				t.Errorf("closed consumed or wrong token: %q, want %q", request.GetCursor(), test.closeToken)
			}
			return cleanupErr
		},
	}
	directory := newTestFilesystemDirectory(t.Context(), t, api, filesystemDirectoryRequest())
	if _, err := directory.Next(t.Context()); err != nil {
		t.Fatal(err)
	}
	page, err := directory.Next(t.Context())
	if page != nil || err == nil {
		t.Fatalf("failed list returned success: %v, %v", page, err)
	}
	if test.err != nil && !errors.Is(err, test.err) {
		t.Fatalf("lost list error: %v", err)
	}
	if test.err == nil {
		requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
	}
	wantCloseErr := cleanupErr
	wantCloses := 1
	if test.closeToken == "" {
		wantCloseErr = nil
		wantCloses = 0
	}
	if wantCloseErr != nil && !errors.Is(err, wantCloseErr) {
		t.Fatalf("lost cleanup error: %v", err)
	}
	if closeErr := directory.Close(t.Context()); !errors.Is(closeErr, wantCloseErr) || closes != wantCloses {
		t.Fatalf("terminal cleanup = %v, calls=%d", closeErr, closes)
	}
	if _, nextErr := directory.Next(t.Context()); !errors.Is(nextErr, context.Canceled) || calls != 2 {
		t.Fatalf("failed owner restarted: %v, calls=%d", nextErr, calls)
	}
}

func TestFilesystemDirectorySessionTerminationDoesNotStartDisposalRPC(t *testing.T) {
	t.Parallel()
	session, terminate := context.WithCancel(t.Context())
	defer terminate()
	var calls int
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			calls++
			return &v1.FilesystemListResult{NextCursor: "session-token"}, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error {
			t.Error("terminated session started disposal RPC")
			return nil
		},
	}
	directory := newTestFilesystemDirectory(session, t, api, filesystemDirectoryRequest())
	if _, err := directory.Next(t.Context()); err != nil {
		t.Fatal(err)
	}
	terminate()
	if _, err := directory.Next(t.Context()); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("terminated session admitted list: %v, calls=%d", err, calls)
	}
	for range 2 {
		if err := directory.Close(t.Context()); !errors.Is(err, context.Canceled) {
			t.Fatalf("terminated session concealed failed disposal: %v", err)
		}
	}
	if owner, err := client.NewFilesystemDirectory(
		session,
		api,
		filesystemDirectoryRequest(),
	); owner != nil ||
		!errors.Is(err, context.Canceled) {
		t.Fatalf("terminated session constructed owner: %v, %v", owner, err)
	}
}

func TestFilesystemDirectoryCallerCancellationDisposesWithoutClose(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	finished := make(chan filesystemDirectoryPage, 1)
	var closes atomic.Int32
	api := &filesystemDirectoryScript{
		list: func(ctx context.Context, _ *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			if ctx != t.Context() {
				t.Error("view cancellation can discard rotating token")
			}
			started <- struct{}{}
			select {
			case <-release:
				return &v1.FilesystemListResult{NextCursor: "undelivered-token"}, nil
			case <-t.Context().Done():
				return nil, t.Context().Err()
			}
		},
		close: func(ctx context.Context, request *v1.FilesystemCloseRequest) error {
			if ctx != t.Context() || ctx.Err() != nil || request.GetCursor() != "undelivered-token" {
				t.Error("undelivered page cleanup changed session context or token")
			}
			closes.Add(1)
			return nil
		},
	}
	directory := newTestFilesystemDirectory(t.Context(), t, api, filesystemDirectoryRequest())
	view, cancelView := context.WithCancel(t.Context())
	defer cancelView()
	go func() {
		page, err := directory.Next(view)
		finished <- filesystemDirectoryPage{page: page, err: err}
	}()
	filesystemDirectoryReceive(t, started)
	cancelView()
	close(release)
	result := filesystemDirectoryReceive(t, finished)
	if result.page != nil || !errors.Is(result.err, context.Canceled) || closes.Load() != 1 {
		t.Fatalf("caller-only cancellation lost cursor: %v, %v, close RPCs=%d",
			result.page, result.err, closes.Load())
	}
	// No Close or frontend callback ran before the abandoned token was disposed.
	if err := directory.Close(t.Context()); err != nil || closes.Load() != 1 {
		t.Fatalf("joining completed cancellation cleanup: %v, close RPCs=%d", err, closes.Load())
	}
}
