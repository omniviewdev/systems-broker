package client_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func sortedFilesystemEntry(name string, directory bool) *v1.FilesystemEntry {
	kind := v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE
	if directory {
		kind = v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	}
	return &v1.FilesystemEntry{Name: []byte(name), DisplayName: name, Type: kind, AccessibleName: true}
}

func newSortedFilesystemDirectory(
	t *testing.T, api client.FilesystemDirectoryClient, bounds client.FilesystemSortBounds,
) *client.FilesystemSortedDirectory {
	t.Helper()
	directory, err := client.NewFilesystemSortedDirectory(t.Context(), api, filesystemDirectoryRequest(), bounds)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := directory.Close(t.Context()); closeErr != nil {
			t.Errorf("sorted directory cleanup = %v", closeErr)
		}
	})
	return directory
}

func TestFilesystemSortedDirectoryGlobalNaturalOrderAcrossNativePages(t *testing.T) {
	t.Parallel()
	pages := [][]*v1.FilesystemEntry{
		{sortedFilesystemEntry("file10", false), sortedFilesystemEntry("Z9", true)},
		{sortedFilesystemEntry("file2", false), sortedFilesystemEntry("a10", true)},
		{sortedFilesystemEntry("A2", true), sortedFilesystemEntry("File02", false)},
		{
			sortedFilesystemEntry("file1", false),
			sortedFilesystemEntry("file00000000000000000000000000000000000020", false),
		},
	}
	var calls int
	api := &filesystemDirectoryScript{
		list: func(_ context.Context, request *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			wantCursor := ""
			if calls > 0 {
				wantCursor = "native-token"
			}
			if request.GetCursor() != wantCursor || request.GetLimit() != 2 {
				t.Errorf("native query changed: %v", request)
			}
			calls++
			if calls > len(pages) {
				return &v1.FilesystemListResult{EndOfDirectory: true}, nil
			}
			return &v1.FilesystemListResult{Entries: pages[calls-1], NextCursor: "native-token"}, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error {
			t.Error("completed native iterator required a token close")
			return nil
		},
	}
	directory := newSortedFilesystemDirectory(t, api, client.FilesystemSortBounds{})
	if calls != 0 {
		t.Fatal("sorted constructor issued an RPC")
	}
	var names []string
	for {
		page, err := directory.Next(t.Context())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		requireCompleteNaturalOrderPage(t, page, len(names), calls, len(pages)+1)
		for _, entry := range page.Entries {
			names = append(names, string(entry.GetName()))
		}
		if page.EndOfIndex != (len(names) == page.Total) {
			t.Fatalf("derived EOF = %+v", page)
		}
	}
	want := []string{
		"A2",
		"a10",
		"Z9",
		"file1",
		"File02",
		"file2",
		"file10",
		"file00000000000000000000000000000000000020",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("global natural order = %q, want %q", names, want)
	}
}

func requireCompleteNaturalOrderPage(t *testing.T, page *client.FilesystemSortedPage, first, calls, totalCalls int) {
	t.Helper()
	if calls != totalCalls {
		t.Fatal("a sorted prefix escaped before the final empty native EOF")
	}
	if page.First != first || page.Total != 8 || len(page.Entries) != 2 ||
		page.IndexBytes <= 0 || page.IndexBytes > client.FilesystemSortMaxBytes {
		t.Fatalf("derived index coverage = %+v", page)
	}
}

func TestFilesystemSortedDirectoryCaseRawAndDisplayCollisions(t *testing.T) {
	t.Parallel()
	entries := []*v1.FilesystemEntry{
		sortedFilesystemEntry("a2", false), sortedFilesystemEntry("a02", false), sortedFilesystemEntry("A2", false),
		{Name: []byte{0xff}, DisplayName: "same", AccessibleName: false},
		{Name: []byte{0xfe}, DisplayName: "same", AccessibleName: false},
		{Name: []byte{0xfe}, DisplayName: "same", AccessibleName: true},
		sortedFilesystemEntry("σ", false), sortedFilesystemEntry("ς", false), sortedFilesystemEntry("Σ", false),
	}
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			return &v1.FilesystemListResult{Entries: entries, EndOfDirectory: true}, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error { return nil },
	}
	directory := newSortedFilesystemDirectory(t, api, client.FilesystemSortBounds{})
	var names [][]byte
	var accessible []bool
	for {
		page, err := directory.Next(t.Context())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range page.Entries {
			names = append(names, bytes.Clone(entry.GetName()))
			accessible = append(accessible, entry.GetAccessibleName())
		}
	}
	want := [][]byte{
		[]byte("A2"),
		[]byte("a02"),
		[]byte("a2"),
		{0xfe},
		{0xfe},
		{0xff},
		[]byte("Σ"),
		[]byte("ς"),
		[]byte("σ"),
	}
	if len(names) != len(want) {
		t.Fatalf("observations = %q", names)
	}
	for index := range want {
		if !bytes.Equal(names[index], want[index]) {
			t.Fatalf("collision order = %q, want %q", names, want)
		}
	}
	if accessible[3] || !accessible[4] {
		t.Fatal("identical native observations lost stable order or accessibility")
	}
}

func TestFilesystemSortedDirectoryWindowsNamesUseNativeUTF16(t *testing.T) {
	t.Parallel()
	request := filesystemDirectoryRequest()
	request.Target.Path.Encoding = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
	request.Target.Path.Components = nil
	entries := []*v1.FilesystemEntry{
		{Name: []byte{'f', 0, '1', 0, '0', 0}, DisplayName: "same"},
		{Name: []byte{'F', 0, '2', 0}, DisplayName: "same"},
		{Name: []byte{0, 0xd8}, DisplayName: "z-unpaired"},
	}
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			return &v1.FilesystemListResult{Entries: entries, EndOfDirectory: true}, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error { return nil },
	}
	directory, err := client.NewFilesystemSortedDirectory(t.Context(), api, request, client.FilesystemSortBounds{})
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close(t.Context())
	page, err := directory.Next(t.Context())
	if err != nil || len(page.Entries) != 2 || !bytes.Equal(page.Entries[0].GetName(), entries[1].GetName()) ||
		!bytes.Equal(page.Entries[1].GetName(), entries[0].GetName()) {
		t.Fatalf("Windows native natural page = %+v, %v", page, err)
	}
	last, err := directory.Next(t.Context())
	if err != nil || !last.EndOfIndex || len(last.Entries) != 1 ||
		!bytes.Equal(last.Entries[0].GetName(), entries[2].GetName()) {
		t.Fatalf("unpaired UTF16 observation = %+v, %v", last, err)
	}
}

func TestFilesystemSortedDirectoryBoundsRejectIncompleteOrderAndCloseLatest(t *testing.T) {
	t.Parallel()
	for name, bounds := range map[string]client.FilesystemSortBounds{
		"entry": {MaxEntries: 1},
		"byte":  {MaxBytes: 1200},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testSortedFilesystemBound(t, name, bounds)
		})
	}
}

func testSortedFilesystemBound(t *testing.T, name string, bounds client.FilesystemSortBounds) {
	t.Helper()
	closeFailure := errors.New("scripted close failure")
	var closed int
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			return &v1.FilesystemListResult{
				Entries: []*v1.FilesystemEntry{
					sortedFilesystemEntry("z-last", false), sortedFilesystemEntry("a-first", false),
				}, NextCursor: "latest-owned-token",
			}, nil
		},
		close: func(ctx context.Context, request *v1.FilesystemCloseRequest) error {
			closed++
			if ctx != t.Context() || request.GetCursor() != "latest-owned-token" ||
				request.GetRoot().GetGeneration() != "session-generation" {
				t.Errorf("bound cleanup lost exact token/session: %v", request)
			}
			return closeFailure
		},
	}
	directory, err := client.NewFilesystemSortedDirectory(
		t.Context(), api, filesystemDirectoryRequest(), bounds,
	)
	if err != nil {
		t.Fatal(err)
	}
	page, err := directory.Next(t.Context())
	if page != nil || !errors.Is(err, closeFailure) || !strings.Contains(err.Error(), name+" limit") {
		t.Fatalf("incomplete sorted success or lost cleanup error: %+v, %v", page, err)
	}
	requireFilesystemCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if closed != 1 {
		t.Fatalf("bound closes = %d", closed)
	}
	if err = directory.Close(t.Context()); !errors.Is(err, closeFailure) || closed != 1 {
		t.Fatalf("repeat close = %v, calls=%d", err, closed)
	}
	if page, err = directory.Next(t.Context()); page != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("limited owner restarted silently: %+v, %v", page, err)
	}
}

func TestFilesystemSortedDirectoryCannotRaiseHardBounds(t *testing.T) {
	t.Parallel()
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			t.Error("invalid sort bounds issued an RPC")
			return nil, context.Canceled
		},
	}
	for _, bounds := range []client.FilesystemSortBounds{
		{MaxEntries: client.FilesystemSortMaxEntries + 1}, {MaxBytes: client.FilesystemSortMaxBytes + 1},
		{MaxElapsed: client.FilesystemSortMaxElapsed + 1}, {MaxEntries: -1}, {MaxBytes: -1}, {MaxElapsed: -1},
	} {
		directory, err := client.NewFilesystemSortedDirectory(t.Context(), api, filesystemDirectoryRequest(), bounds)
		if directory != nil {
			t.Fatal("invalid sort bounds returned an owner")
		}
		requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
}

func TestFilesystemSortedDirectoryElapsedBudgetNeverReturnsPrefix(t *testing.T) {
	t.Parallel()
	var listed, closed atomic.Int32
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			listed.Add(1)
			timer := time.NewTimer(time.Millisecond)
			defer timer.Stop()
			<-timer.C
			return &v1.FilesystemListResult{NextCursor: "over-budget"}, nil
		},
		close: func(ctx context.Context, request *v1.FilesystemCloseRequest) error {
			closed.Add(1)
			if ctx.Err() != nil || request.GetCursor() != "over-budget" {
				t.Error("elapsed cleanup lost live session or returned cursor")
			}
			return nil
		},
	}
	directory := newSortedFilesystemDirectory(t, api, client.FilesystemSortBounds{MaxElapsed: time.Nanosecond})
	page, err := directory.Next(t.Context())
	if page != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("elapsed bound = %+v, %v", page, err)
	}
	requireFilesystemCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	// The deadline is observed only after its timer fires: before the first
	// list, or after more than one on a coarse clock. Each list consumes the
	// previous cursor, so exactly the one remaining cursor, if any, is closed.
	if closed.Load() != min(listed.Load(), 1) {
		t.Fatalf("elapsed bound left native ownership: lists=%d closes=%d", listed.Load(), closed.Load())
	}
}

func TestFilesystemSortedDirectoryCancellationDrainsRotatingToken(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, release, closing, closed := make(
		chan struct{},
	), make(
		chan struct{},
	), make(
		chan struct{},
	), make(
		chan struct{},
	)
	var releaseOnce, closedOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	finishClose := func() { closedOnce.Do(func() { close(closed) }) }
	defer unblock()
	defer finishClose()
	var calls int
	api := &filesystemDirectoryScript{
		list: func(rpcCtx context.Context, request *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			calls++
			if rpcCtx != t.Context() {
				t.Error("sorted enumeration replaced live session context")
			}
			if calls == 1 {
				return &v1.FilesystemListResult{
					Entries:    []*v1.FilesystemEntry{sortedFilesystemEntry("z", false)},
					NextCursor: "old",
				}, nil
			}
			if request.GetCursor() != "old" {
				t.Errorf("rotating native cursor = %q", request.GetCursor())
			}
			close(started)
			<-release
			return &v1.FilesystemListResult{NextCursor: "rotated"}, nil
		},
		close: func(rpcCtx context.Context, request *v1.FilesystemCloseRequest) error {
			if rpcCtx != t.Context() || rpcCtx.Err() != nil || request.GetCursor() != "rotated" {
				t.Errorf("cancellation cleanup = %v, %v", request, rpcCtx.Err())
			}
			close(closing)
			<-closed
			return nil
		},
	}
	directory := newSortedFilesystemDirectory(t, api, client.FilesystemSortBounds{})
	result := make(chan error, 1)
	go func() {
		page, err := directory.Next(ctx)
		if page != nil {
			t.Error("canceled index exposed incomplete names")
		}
		result <- err
	}()
	filesystemDirectoryReceive(t, started)
	if page, err := directory.Next(t.Context()); page != nil {
		t.Fatal("overlapping sorted call returned a page")
	} else {
		requireFilesystemCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
	cancel()
	directory.Abandon()
	unblock()
	filesystemDirectoryReceive(t, closing)
	joiningCtx, joiningCancel := context.WithCancel(t.Context())
	joiningCancel()
	if err := directory.Close(joiningCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled joining Close = %v", err)
	}
	select {
	case err := <-result:
		t.Fatalf("Next returned before cleanup completed: %v", err)
	default:
	}
	finishClose()
	if err := filesystemDirectoryReceive(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled index = %v", err)
	}
	if err := directory.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFilesystemSortedDirectoryEmptyEOFAndCanceledAdmission(t *testing.T) {
	t.Parallel()
	calls := 0
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			calls++
			return &v1.FilesystemListResult{EndOfDirectory: true}, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error {
			t.Error("empty iterator created a cursor to close")
			return nil
		},
	}
	directory := newSortedFilesystemDirectory(t, api, client.FilesystemSortBounds{})
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := directory.Next(canceled); page != nil || !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("canceled admission = %+v, %v, calls=%d", page, err, calls)
	}
	page, err := directory.Next(t.Context())
	if err != nil || page == nil || !page.EndOfIndex || len(page.Entries) != 0 || page.First != 0 || page.Total != 0 ||
		page.IndexBytes != 0 {
		t.Fatalf("empty derived EOF = %+v, %v", page, err)
	}
	for range 2 {
		if page, err = directory.Next(canceled); page != nil || !errors.Is(err, io.EOF) || calls != 1 {
			t.Fatalf("repeated empty EOF = %+v, %v, calls=%d", page, err, calls)
		}
	}
}

func TestFilesystemSortedDirectoryClonesExactQueryAndReturnedEntries(t *testing.T) {
	t.Parallel()
	request := filesystemDirectoryRequest()
	request.IncludeMetadata = true
	want := proto.CloneOf(request)
	source := []*v1.FilesystemEntry{
		sortedFilesystemEntry("c", false), sortedFilesystemEntry("b", false), sortedFilesystemEntry("a", false),
	}
	api := &filesystemDirectoryScript{
		list: func(_ context.Context, query *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			if !proto.Equal(query, want) {
				t.Errorf("exact sorted native query changed: got %v, want %v", query, want)
			}
			return &v1.FilesystemListResult{Entries: source, EndOfDirectory: true}, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error { return nil },
	}
	directory, err := client.NewFilesystemSortedDirectory(t.Context(), api, request, client.FilesystemSortBounds{})
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close(t.Context())
	request.Target.Root.Generation = "caller-changed"
	request.Target.Path.Components[0][0] = 'x'
	request.IncludeMetadata = false
	page, err := directory.Next(t.Context())
	if err != nil || len(page.Entries) != 2 {
		t.Fatalf("first derived page = %+v, %v", page, err)
	}
	page.Entries[0].Name[0] = 'x'
	source[0].Name[0] = 'z'
	source[0].DisplayName = "changed"
	last, err := directory.Next(t.Context())
	if err != nil || len(last.Entries) != 1 || string(last.Entries[0].GetName()) != "c" ||
		last.Entries[0].GetDisplayName() != "c" {
		t.Fatalf("native result or returned page mutated retained index: %+v, %v", last, err)
	}
}

func TestFilesystemSortedDirectoryDerivedPagesKeepEncodedEntryBudget(t *testing.T) {
	t.Parallel()
	entries := make([]*v1.FilesystemEntry, 64)
	for index := range entries {
		name := strings.Repeat("x", 1000) + strconv.Itoa(index)
		entries[index] = sortedFilesystemEntry(name, false)
		entries[index].DisplayName = strings.Repeat("d", 2000)
	}
	calls := 0
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			first := calls * 16
			calls++
			page := &v1.FilesystemListResult{Entries: entries[first : first+16], EndOfDirectory: calls == 4}
			if !page.GetEndOfDirectory() {
				page.NextCursor = "native-next"
			}
			return page, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error { return nil },
	}
	request := filesystemDirectoryRequest()
	request.Limit = 128
	directory, err := client.NewFilesystemSortedDirectory(t.Context(), api, request, client.FilesystemSortBounds{})
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close(t.Context())
	total, pages := 0, 0
	for {
		page, nextErr := directory.Next(t.Context())
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			t.Fatal(nextErr)
		}
		if len(page.Entries) == 0 || proto.Size(&v1.FilesystemListResult{Entries: page.Entries}) > 64<<10 {
			t.Fatal("derived page exceeded the native encoded-entry budget")
		}
		total += len(page.Entries)
		pages++
	}
	if total != len(entries) || pages < 2 || calls != 4 {
		t.Fatalf("derived page coverage = total %d, pages %d, native calls %d", total, pages, calls)
	}
}

func TestFilesystemSortedDirectoryNumericRunsDoNotOverflow(t *testing.T) {
	t.Parallel()
	names := []string{
		"p18446744073709551616x", "p10x", "p2x", "p000x", "p0x",
		"p00000000000000000000000000000000000000020x", "p9223372036854775808x", "p02x",
	}
	entries := make([]*v1.FilesystemEntry, len(names))
	for index, name := range names {
		entries[index] = sortedFilesystemEntry(name, false)
	}
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			return &v1.FilesystemListResult{Entries: entries, EndOfDirectory: true}, nil
		},
		close: func(context.Context, *v1.FilesystemCloseRequest) error { return nil },
	}
	directory := newSortedFilesystemDirectory(t, api, client.FilesystemSortBounds{})
	var got []string
	for {
		page, err := directory.Next(t.Context())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range page.Entries {
			got = append(got, string(entry.GetName()))
		}
	}
	want := []string{
		"p000x", "p0x", "p02x", "p2x", "p10x",
		"p00000000000000000000000000000000000000020x", "p9223372036854775808x", "p18446744073709551616x",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("large-number natural order = %q, want %q", got, want)
	}
}

func TestFilesystemSortedDirectoryNativeFailureDiscardsCollectedNames(t *testing.T) {
	t.Parallel()
	nativeFailure, closeFailure := errors.New(
		"scripted native list failure",
	), errors.New(
		"scripted native close failure",
	)
	calls, closes := 0, 0
	api := &filesystemDirectoryScript{
		list: func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
			calls++
			if calls == 1 {
				return &v1.FilesystemListResult{
					Entries: []*v1.FilesystemEntry{sortedFilesystemEntry("z", false)}, NextCursor: "old",
				}, nil
			}
			return &v1.FilesystemListResult{
				Entries: []*v1.FilesystemEntry{sortedFilesystemEntry("a", false)}, NextCursor: "replacement",
			}, nativeFailure
		},
		close: func(ctx context.Context, request *v1.FilesystemCloseRequest) error {
			closes++
			if ctx != t.Context() || request.GetCursor() != "replacement" {
				t.Errorf("failed sorted list disposed wrong ownership: %v", request)
			}
			return closeFailure
		},
	}
	directory, err := client.NewFilesystemSortedDirectory(
		t.Context(),
		api,
		filesystemDirectoryRequest(),
		client.FilesystemSortBounds{},
	)
	if err != nil {
		t.Fatal(err)
	}
	page, err := directory.Next(t.Context())
	if page != nil || !errors.Is(err, nativeFailure) || !errors.Is(err, closeFailure) || calls != 2 || closes != 1 {
		t.Fatalf(
			"native failure exposed a partial index or lost errors: %+v, %v, calls=%d closes=%d",
			page,
			err,
			calls,
			closes,
		)
	}
	if err = directory.Close(t.Context()); !errors.Is(err, closeFailure) || closes != 1 {
		t.Fatalf("failed index repeat cleanup = %v, closes=%d", err, closes)
	}
}
