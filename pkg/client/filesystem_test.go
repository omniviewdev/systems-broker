package client_test

import (
	"bytes"
	"context"
	"errors"
	"math"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func filesystemTestTarget() *v1.FilesystemTarget {
	return &v1.FilesystemTarget{
		Root: &v1.FilesystemRootRef{Id: "selected", Generation: "session-generation"},
		Path: &v1.FilesystemPath{
			Encoding:   v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			Components: [][]byte{{0xff, 'n'}},
		},
	}
}

func filesystemTestMetadata() *v1.FilesystemMetadata {
	return &v1.FilesystemMetadata{
		Identity: []byte{0, 0xff, 1},
		Revision: bytes.Repeat([]byte{1}, 32),
		Modified: &v1.FilesystemTimestamp{Seconds: -1, Nanos: 999_999_999},
	}
}

func filesystemTestEntry(metadata bool) *v1.FilesystemEntry {
	entry := &v1.FilesystemEntry{
		Name: []byte{0xff, 'n'}, DisplayName: `\xffn`,
		Type: v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE, AccessibleName: true,
	}
	if metadata {
		entry.Metadata = filesystemTestMetadata()
		entry.MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE
	}
	return entry
}

func filesystemTestRoots() *v1.FilesystemRootsResult {
	return &v1.FilesystemRootsResult{
		Roots: []*v1.FilesystemRoot{{
			Reference:          filesystemTestTarget().GetRoot(),
			NameEncoding:       v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			ContentReadAllowed: true, ContentReadSupported: true, Source: "native-test",
		}},
		MaxPageEntries: 1024, MaxReadBytes: 60 << 10, MaxCursors: 32, CursorIdleMs: 30_000,
	}
}

func filesystemTestRead() *v1.FilesystemReadResult {
	return &v1.FilesystemReadResult{
		Offset: 7, RequestedLength: 4, Data: []byte{0, 0xff, '\n', 'a'},
		Before: filesystemTestMetadata(), After: filesystemTestMetadata(),
	}
}

func requireFilesystemCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *client.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("filesystem status = %v, want %v", err, code)
	}
}

func requireFilesystemEnvelope(t *testing.T, request *v1.Request) {
	t.Helper()
	want := &v1.Request{
		Probe: "filesystem", Operation: v1.Operation_OPERATION_FILESYSTEM,
		Filesystem: request.GetFilesystem(), TimeoutMs: request.GetTimeoutMs(),
	}
	if !proto.Equal(request, want) || request.GetFilesystem().GetOperation() == nil {
		t.Errorf("filesystem request mixed telemetry selectors or omitted typed operation: %v", request)
	}
}

func TestFilesystemRawNamesRangesAndExplicitOperations(t *testing.T) {
	t.Parallel()
	requests := make(chan *v1.Request, 4)
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		requests <- request
		var result *v1.FilesystemResult
		switch request.GetFilesystem().GetOperation().(type) {
		case *v1.FilesystemRequest_Roots:
			result = &v1.FilesystemResult{Result: &v1.FilesystemResult_Roots{Roots: filesystemTestRoots()}}
		case *v1.FilesystemRequest_Stat:
			result = &v1.FilesystemResult{
				Result: &v1.FilesystemResult_Stat{Stat: &v1.FilesystemStatResult{Entry: filesystemTestEntry(true)}},
			}
		case *v1.FilesystemRequest_Read:
			result = &v1.FilesystemResult{Result: &v1.FilesystemResult_Read{Read: filesystemTestRead()}}
		case *v1.FilesystemRequest_Close:
			result = &v1.FilesystemResult{Result: &v1.FilesystemResult_Close{Close: &v1.FilesystemCloseResult{}}}
		default:
			return &protocol.Error{Code: v1.Code_INVALID_ARGUMENT, Message: "unexpected filesystem operation"}
		}
		return emit(&v1.Batch{Filesystem: result})
	})
	roots, err := sdk.FilesystemRoots(ctx)
	if err != nil || !proto.Equal(roots, filesystemTestRoots()) {
		t.Fatalf("roots = %v, %v", roots, err)
	}
	entry, err := sdk.FilesystemStat(ctx, filesystemTestTarget())
	if err != nil || !proto.Equal(entry, filesystemTestEntry(true)) {
		t.Fatalf("stat changed raw native name or metadata: %v, %v", entry, err)
	}
	request := &v1.FilesystemReadRequest{
		Target: filesystemTestTarget(), Offset: 7, Length: 4, ExpectedRevision: filesystemTestMetadata().GetRevision(),
	}
	result, err := sdk.FilesystemRead(ctx, request)
	if err != nil || !proto.Equal(result, filesystemTestRead()) {
		t.Fatalf("read changed binary range or metadata: %v, %v", result, err)
	}
	if closeErr := sdk.FilesystemClose(
		ctx,
		&v1.FilesystemCloseRequest{Root: filesystemTestTarget().GetRoot(), Cursor: "abandoned-page"},
	); closeErr != nil {
		t.Fatal(closeErr)
	}
	if len(requests) != 4 {
		t.Fatalf(
			"filesystem calls made %d requests, want four explicit requests without capability probes",
			len(requests),
		)
	}
	for range 4 {
		got := <-requests
		requireFilesystemEnvelope(t, got)
		if read := got.GetFilesystem().GetRead(); read != nil && !proto.Equal(read, request) {
			t.Fatalf("binary lookup or range changed in transit: %v", read)
		}
	}
}

func TestFilesystemListStaysLazyAndKeepsInaccessibleNames(t *testing.T) {
	t.Parallel()
	requests := make(chan *v1.FilesystemListRequest, 2)
	inaccessible := &v1.FilesystemEntry{Name: []byte("blocked"), DisplayName: "blocked"}
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		page := request.GetFilesystem().GetList()
		if page == nil {
			return &protocol.Error{Code: v1.Code_INVALID_ARGUMENT, Message: "only explicit directory pages expected"}
		}
		requests <- page
		result := &v1.FilesystemListResult{EndOfDirectory: true}
		if page.GetCursor() == "" {
			result = &v1.FilesystemListResult{
				Entries:    []*v1.FilesystemEntry{filesystemTestEntry(false), inaccessible},
				NextCursor: "next-page",
			}
		}
		return emit(&v1.Batch{Filesystem: &v1.FilesystemResult{Result: &v1.FilesystemResult_List{List: result}}})
	})
	request := &v1.FilesystemListRequest{Target: filesystemTestTarget(), Limit: 2}
	first, err := sdk.FilesystemList(ctx, request)
	if err != nil || first.GetNextCursor() != "next-page" || first.GetEndOfDirectory() || len(first.GetEntries()) != 2 {
		t.Fatalf("first live page = %v, %v", first, err)
	}
	if !proto.Equal(first.GetEntries()[1], inaccessible) || len(requests) != 1 {
		t.Fatalf("SDK hid inaccessible name or fetched another page: result=%v requests=%d", first, len(requests))
	}
	request.Cursor = first.GetNextCursor()
	last, err := sdk.FilesystemList(ctx, request)
	if err != nil || !last.GetEndOfDirectory() || last.GetNextCursor() != "" || len(last.GetEntries()) != 0 {
		t.Fatalf("native EOF empty page = %v, %v", last, err)
	}
	if len(requests) != 2 {
		t.Fatalf("two requested pages made %d requests", len(requests))
	}
	if (<-requests).GetCursor() != "" || (<-requests).GetCursor() != "next-page" {
		t.Fatal("directory continuation changed")
	}
}

type filesystemSDKCall struct {
	name string
	call func(context.Context, *client.Client) error
}

func filesystemSDKCalls() []filesystemSDKCall {
	return []filesystemSDKCall{
		{
			"roots",
			func(ctx context.Context, sdk *client.Client) error { _, err := sdk.FilesystemRoots(ctx); return err },
		},
		{"stat", func(ctx context.Context, sdk *client.Client) error {
			_, err := sdk.FilesystemStat(ctx, filesystemTestTarget())
			return err
		}},
		{"list", func(ctx context.Context, sdk *client.Client) error {
			_, err := sdk.FilesystemList(ctx, &v1.FilesystemListRequest{Target: filesystemTestTarget(), Limit: 1})
			return err
		}},
		{"read", func(ctx context.Context, sdk *client.Client) error {
			_, err := sdk.FilesystemRead(
				ctx,
				&v1.FilesystemReadRequest{Target: filesystemTestTarget(), Offset: 7, Length: 4},
			)
			return err
		}},
		{"close", func(ctx context.Context, sdk *client.Client) error {
			return sdk.FilesystemClose(
				ctx,
				&v1.FilesystemCloseRequest{Root: filesystemTestTarget().GetRoot(), Cursor: "cursor"},
			)
		}},
	}
}

func TestFilesystemRejectsTelemetryAndWrongResultAlternatives(t *testing.T) {
	t.Parallel()
	for _, call := range filesystemSDKCalls() {
		for _, mode := range []string{"empty telemetry", "unrelated telemetry", "missing oneof", "wrong oneof"} {
			t.Run(call.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					batch := &v1.Batch{}
					switch mode {
					case "unrelated telemetry":
						batch.Records = []*v1.Record{{Id: "unrelated"}}
					case "missing oneof":
						batch.Filesystem = &v1.FilesystemResult{}
					case "wrong oneof":
						batch.Filesystem = &v1.FilesystemResult{
							Result: &v1.FilesystemResult_Roots{Roots: filesystemTestRoots()},
						}
						if call.name == "roots" {
							batch.Filesystem.Result = &v1.FilesystemResult_Close{Close: &v1.FilesystemCloseResult{}}
						}
					}
					return emit(batch)
				})
				requireFilesystemCode(t, call.call(ctx, sdk), v1.Code_INCOMPATIBLE_VERSION)
			})
		}
	}
}

func TestFilesystemOldBrokerUnknownOperationFailsClosed(t *testing.T) {
	t.Parallel()
	for _, code := range []v1.Code{v1.Code_INVALID_ARGUMENT, v1.Code_UNSUPPORTED} {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()
			requests := make(chan *v1.Request, 1)
			sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, _ func(*v1.Batch) error) error {
				requests <- request
				return &protocol.Error{Code: code, Message: "unknown operation"}
			})
			_, err := sdk.FilesystemRoots(ctx)
			requireFilesystemCode(t, err, v1.Code_UNSUPPORTED)
			if len(requests) != 1 {
				t.Fatalf("old broker rejection triggered %d requests", len(requests))
			}
			requireFilesystemEnvelope(t, <-requests)
		})
	}
}

func TestFilesystemPreservesOperationErrors(t *testing.T) {
	t.Parallel()
	for _, code := range []v1.Code{v1.Code_INVALID_ARGUMENT, v1.Code_POLICY_DENIED, v1.Code_STALE_IDENTITY, v1.Code_RESYNC_REQUIRED} {
		t.Run(code.String(), func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
				return &protocol.Error{Code: code, Message: "operation rejected"}
			})
			_, err := sdk.FilesystemRoots(ctx)
			requireFilesystemCode(t, err, code)
		})
	}
}

func TestFilesystemRejectsMalformedStatMetadataAndLookupNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*v1.FilesystemEntry)
	}{
		{"missing metadata", func(entry *v1.FilesystemEntry) { entry.Metadata = nil }},
		{"wrong name", func(entry *v1.FilesystemEntry) { entry.Name = []byte("other") }},
		{"invalid nanos", func(entry *v1.FilesystemEntry) { entry.Metadata.Modified.Nanos = 1_000_000_000 }},
		{"missing revision", func(entry *v1.FilesystemEntry) { entry.Metadata.Revision = nil }},
		{"failed stat status", func(entry *v1.FilesystemEntry) {
			entry.MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_FAILED
			entry.Metadata = nil
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			entry := filesystemTestEntry(true)
			test.mutate(entry)
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				return emit(&v1.Batch{Filesystem: &v1.FilesystemResult{Result: &v1.FilesystemResult_Stat{
					Stat: &v1.FilesystemStatResult{Entry: entry},
				}}})
			})
			_, err := sdk.FilesystemStat(ctx, filesystemTestTarget())
			requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestFilesystemRejectsInvalidDirectoryPageBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		result *v1.FilesystemListResult
	}{
		{"missing continuation", &v1.FilesystemListResult{}},
		{"EOF with continuation", &v1.FilesystemListResult{EndOfDirectory: true, NextCursor: "next"}},
		{"replayed continuation", &v1.FilesystemListResult{NextCursor: "current"}},
		{
			"entry count",
			&v1.FilesystemListResult{
				EndOfDirectory: true,
				Entries:        []*v1.FilesystemEntry{filesystemTestEntry(false), filesystemTestEntry(false)},
			},
		},
		{
			"unsolicited metadata",
			&v1.FilesystemListResult{EndOfDirectory: true, Entries: []*v1.FilesystemEntry{filesystemTestEntry(true)}},
		},
		{"missing entry", &v1.FilesystemListResult{EndOfDirectory: true, Entries: []*v1.FilesystemEntry{nil}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				return emit(
					&v1.Batch{Filesystem: &v1.FilesystemResult{Result: &v1.FilesystemResult_List{List: test.result}}},
				)
			})
			_, err := sdk.FilesystemList(
				ctx,
				&v1.FilesystemListRequest{Target: filesystemTestTarget(), Limit: 1, Cursor: "current"},
			)
			requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestFilesystemRejectsMalformedRangeResults(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*v1.FilesystemReadResult)
	}{
		{"offset", func(result *v1.FilesystemReadResult) { result.Offset++ }},
		{"requested length", func(result *v1.FilesystemReadResult) { result.RequestedLength++ }},
		{"excess bytes", func(result *v1.FilesystemReadResult) { result.Data = append(result.Data, 0) }},
		{"short without EOF", func(result *v1.FilesystemReadResult) { result.Data = result.GetData()[:1] }},
		{"missing before", func(result *v1.FilesystemReadResult) { result.Before = nil }},
		{"missing after", func(result *v1.FilesystemReadResult) { result.After = nil }},
		{"unreported revision change", func(result *v1.FilesystemReadResult) { result.After.Revision[0]++ }},
		{
			"ignored expected revision",
			func(result *v1.FilesystemReadResult) { result.Before.Revision[0]++; result.SourceChanged = true },
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			result := filesystemTestRead()
			test.mutate(result)
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				return emit(
					&v1.Batch{Filesystem: &v1.FilesystemResult{Result: &v1.FilesystemResult_Read{Read: result}}},
				)
			})
			_, err := sdk.FilesystemRead(ctx, &v1.FilesystemReadRequest{
				Target:           filesystemTestTarget(),
				Offset:           7,
				Length:           4,
				ExpectedRevision: filesystemTestMetadata().GetRevision(),
			})
			requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestFilesystemAcceptsExplicitShortEOFAndMetadataFailureRows(t *testing.T) {
	t.Parallel()
	read := filesystemTestRead()
	read.Data = read.GetData()[:1]
	read.Eof = true
	failed := filesystemTestEntry(false)
	failed.MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_GONE
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		result := &v1.FilesystemResult{Result: &v1.FilesystemResult_Read{Read: read}}
		if request.GetFilesystem().GetList() != nil {
			result.Result = &v1.FilesystemResult_List{
				List: &v1.FilesystemListResult{Entries: []*v1.FilesystemEntry{failed}, EndOfDirectory: true},
			}
		}
		return emit(&v1.Batch{Filesystem: result})
	})
	got, err := sdk.FilesystemRead(ctx, &v1.FilesystemReadRequest{Target: filesystemTestTarget(), Offset: 7, Length: 4})
	if err != nil || !proto.Equal(got, read) {
		t.Fatalf("explicit short EOF rejected: %v, %v", got, err)
	}
	page, err := sdk.FilesystemList(
		ctx,
		&v1.FilesystemListRequest{Target: filesystemTestTarget(), IncludeMetadata: true},
	)
	if err != nil || len(page.GetEntries()) != 1 || !proto.Equal(page.GetEntries()[0], failed) {
		t.Fatalf("metadata failure row hidden or changed: %v, %v", page, err)
	}
}

func TestFilesystemRejectsUnsafePathsAndUnboundedRequestsBeforeTransport(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*v1.FilesystemTarget)
	}{
		{"missing root", func(target *v1.FilesystemTarget) { target.Root = nil }},
		{"missing generation", func(target *v1.FilesystemTarget) { target.Root.Generation = "" }},
		{"unspecified encoding", func(target *v1.FilesystemTarget) {
			target.Path.Encoding = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED
		}},
		{"traversal", func(target *v1.FilesystemTarget) { target.Path.Components = [][]byte{[]byte("..")} }},
		{"absolute name", func(target *v1.FilesystemTarget) { target.Path.Components = [][]byte{[]byte("/etc")} }},
		{"NUL", func(target *v1.FilesystemTarget) { target.Path.Components = [][]byte{{'a', 0}} }},
		{
			"oversized component",
			func(target *v1.FilesystemTarget) { target.Path.Components = [][]byte{bytes.Repeat([]byte{'a'}, 1025)} },
		},
		{"odd UTF16", func(target *v1.FilesystemTarget) {
			target.Path.Encoding = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
			target.Path.Components = [][]byte{{'a'}}
		}},
		{"alternate stream", func(target *v1.FilesystemTarget) {
			target.Path.Encoding = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
			target.Path.Components = [][]byte{{'a', 0, ':', 0, 'b', 0}}
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			target := filesystemTestTarget()
			test.mutate(target)
			var sdk client.Client
			_, err := sdk.FilesystemStat(t.Context(), target)
			requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestFilesystemRejectsInvalidRangeAndCursorRequestsBeforeTransport(t *testing.T) {
	t.Parallel()
	var sdk client.Client
	for _, request := range []*v1.FilesystemReadRequest{
		nil,
		{Target: filesystemTestTarget()},
		{Target: filesystemTestTarget(), Length: 65_537},
		{Target: filesystemTestTarget(), Offset: math.MaxInt64, Length: 1},
		{Target: filesystemTestTarget(), Offset: math.MaxUint64, Length: 1},
	} {
		_, err := sdk.FilesystemRead(t.Context(), request)
		requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
	_, err := sdk.FilesystemList(t.Context(), &v1.FilesystemListRequest{Target: filesystemTestTarget(), Limit: 1025})
	requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
	err = sdk.FilesystemClose(t.Context(), &v1.FilesystemCloseRequest{Root: filesystemTestTarget().GetRoot()})
	requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
}

func TestFilesystemRejectsInvalidRootDiscoveryBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*v1.FilesystemRootsResult)
	}{
		{"zero page bound", func(result *v1.FilesystemRootsResult) { result.MaxPageEntries = 0 }},
		{"excess read bound", func(result *v1.FilesystemRootsResult) { result.MaxReadBytes = 65_537 }},
		{
			"duplicate root",
			func(result *v1.FilesystemRootsResult) { result.Roots = append(result.GetRoots(), result.GetRoots()[0]) },
		},
		{"missing generation", func(result *v1.FilesystemRootsResult) { result.Roots[0].Reference.Generation = "" }},
		{"unknown encoding", func(result *v1.FilesystemRootsResult) {
			result.Roots[0].NameEncoding = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			result := filesystemTestRoots()
			test.mutate(result)
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				return emit(
					&v1.Batch{Filesystem: &v1.FilesystemResult{Result: &v1.FilesystemResult_Roots{Roots: result}}},
				)
			})
			_, err := sdk.FilesystemRoots(ctx)
			requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestFilesystemRejectsOversizedEncodedResult(t *testing.T) {
	t.Parallel()
	result := filesystemTestRead()
	result.Offset = 0
	result.RequestedLength = 64 << 10
	result.Data = make([]byte, result.GetRequestedLength())
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		return emit(&v1.Batch{Filesystem: &v1.FilesystemResult{Result: &v1.FilesystemResult_Read{Read: result}}})
	})
	_, err := sdk.FilesystemRead(
		ctx,
		&v1.FilesystemReadRequest{Target: filesystemTestTarget(), Length: result.GetRequestedLength()},
	)
	requireFilesystemCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
}

func filesystemTestWindowsASCII(value string) []byte {
	const codeUnitBytes = 2
	name := make([]byte, len(value)*codeUnitBytes)
	for index := range len(value) {
		name[index*codeUnitBytes] = value[index]
	}
	return name
}

func TestFilesystemWindowsPreservesSurrogatesAndForbiddenNames(t *testing.T) {
	t.Parallel()
	target := filesystemTestTarget()
	target.Path.Encoding = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
	target.Path.Components = [][]byte{{0, 0xd8}}
	allowed := filesystemTestEntry(true)
	allowed.Name = []byte{0, 0xd8}
	allowed.DisplayName = `"\ud800"`
	forbidden := &v1.FilesystemEntry{
		Name: filesystemTestWindowsASCII("NUL.txt"), DisplayName: `"NUL.txt"`, AccessibleName: false,
	}
	requests := make(chan *v1.FilesystemTarget, 2)
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		result := &v1.FilesystemResult{}
		if stat := request.GetFilesystem().GetStat(); stat != nil {
			requests <- stat.GetTarget()
			result.Result = &v1.FilesystemResult_Stat{Stat: &v1.FilesystemStatResult{Entry: allowed}}
		} else {
			requests <- request.GetFilesystem().GetList().GetTarget()
			result.Result = &v1.FilesystemResult_List{List: &v1.FilesystemListResult{
				Entries: []*v1.FilesystemEntry{forbidden}, EndOfDirectory: true,
			}}
		}
		return emit(&v1.Batch{Filesystem: result})
	})
	stat, err := sdk.FilesystemStat(ctx, target)
	if err != nil || !proto.Equal(stat, allowed) {
		t.Fatalf("unpaired native surrogate changed: %v, %v", stat, err)
	}
	page, err := sdk.FilesystemList(ctx, &v1.FilesystemListRequest{Target: target})
	if err != nil || len(page.GetEntries()) != 1 || !proto.Equal(page.GetEntries()[0], forbidden) {
		t.Fatalf("forbidden native name hidden or changed: %v, %v", page, err)
	}
	for range 2 {
		if got := <-requests; !proto.Equal(got, target) {
			t.Fatalf("native UTF16 lookup changed: %v", got)
		}
	}
}

func TestFilesystemRejectsAggregatePathBoundsBeforeTransport(t *testing.T) {
	t.Parallel()
	for _, size := range []struct{ components, bytesPerComponent int }{{65, 1}, {17, 1024}} {
		target := filesystemTestTarget()
		target.Path.Components = make([][]byte, size.components)
		for index := range target.GetPath().GetComponents() {
			target.Path.Components[index] = bytes.Repeat([]byte{'a'}, size.bytesPerComponent)
		}
		var sdk client.Client
		_, err := sdk.FilesystemStat(t.Context(), target)
		requireFilesystemCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
}
