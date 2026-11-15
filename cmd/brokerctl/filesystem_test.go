package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

type filesystemTestClient struct {
	roots    *v1.FilesystemRootsResult
	rootsErr error
	stat     func(context.Context, *v1.FilesystemTarget) (*v1.FilesystemEntry, error)
	list     func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error)
	read     func(context.Context, *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error)
	close    func(context.Context, *v1.FilesystemCloseRequest) error
}

func (connection *filesystemTestClient) FilesystemRoots(context.Context) (*v1.FilesystemRootsResult, error) {
	return connection.roots, connection.rootsErr
}

func (connection *filesystemTestClient) FilesystemStat(
	ctx context.Context,
	target *v1.FilesystemTarget,
) (*v1.FilesystemEntry, error) {
	if connection.stat == nil {
		return nil, errors.New("unexpected filesystem stat")
	}
	return connection.stat(ctx, target)
}

func (connection *filesystemTestClient) FilesystemList(
	ctx context.Context,
	request *v1.FilesystemListRequest,
) (*v1.FilesystemListResult, error) {
	if connection.list == nil {
		return nil, errors.New("unexpected filesystem list")
	}
	return connection.list(ctx, request)
}

func (connection *filesystemTestClient) FilesystemRead(
	ctx context.Context,
	request *v1.FilesystemReadRequest,
) (*v1.FilesystemReadResult, error) {
	if connection.read == nil {
		return nil, errors.New("unexpected filesystem read")
	}
	return connection.read(ctx, request)
}

func (connection *filesystemTestClient) FilesystemClose(ctx context.Context, request *v1.FilesystemCloseRequest) error {
	if connection.close == nil {
		return errors.New("unexpected filesystem close")
	}
	return connection.close(ctx, request)
}

func filesystemTestRoots(encoding v1.FilesystemNameEncoding) *v1.FilesystemRootsResult {
	return &v1.FilesystemRootsResult{
		Roots: []*v1.FilesystemRoot{{
			Reference:            &v1.FilesystemRootRef{Id: "workspace", Generation: "root-session-1"},
			NameEncoding:         encoding,
			ContentReadAllowed:   true,
			ContentReadSupported: true,
		}},
		MaxPageEntries: filesystemMaxLimit,
		MaxReadBytes:   filesystemMaxLength,
	}
}

func filesystemTestInvocation(t *testing.T, arguments ...string) invocation {
	t.Helper()
	parsed, err := parseInvocation(append([]string{"filesystem"}, arguments...))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestFilesystemStartupGrantsStaySeparateFromSelectors(t *testing.T) {
	t.Parallel()
	parsed := filesystemTestInvocation(t, "stat", "--root", "workspace", "--path", "project/資料😀",
		"--fs-read-content", "workspace", "--fs-root", "workspace=/srv/path with spaces='literal'",
		"--fs-root", "archive=/srv/archive", "--fs-read-content", "workspace")
	want := []filesystem.RootGrant{
		{ID: "workspace", Path: "/srv/path with spaces='literal'", ReadContent: true},
		{ID: "archive", Path: "/srv/archive"},
	}
	if parsed.request != nil || parsed.filesystem == nil || parsed.filesystem.root != "workspace" ||
		parsed.filesystem.path != "project/資料😀" || !slices.Equal(parsed.options.filesystemRoots, want) {
		t.Fatalf("filesystem command or independent startup grants lost: %+v", parsed)
	}
	withoutGrants := filesystemTestInvocation(t, "list", "--root", "workspace")
	if len(withoutGrants.options.filesystemRoots) != 0 {
		t.Fatal("request selector created startup authority")
	}
	telemetry, err := parseInvocation([]string{"capabilities", "--fs-root", "workspace=/srv/data"})
	if err != nil || len(telemetry.options.filesystemRoots) != 1 || telemetry.request.GetProbe() != "capabilities" {
		t.Fatalf("startup grants depend on request domain: invocation=%+v err=%v", telemetry, err)
	}
}

func TestFilesystemObservationGrantsRemainExplicit(t *testing.T) {
	t.Parallel()
	parsed := filesystemTestInvocation(t, "roots",
		"--fs-observe-metadata", "workspace", "--fs-root", "workspace=/srv/data",
		"--fs-root", "content=/srv/content", "--fs-root", "plain=/srv/plain",
		"--fs-read-content", "content", "--fs-observe-metadata", "workspace")
	want := []filesystem.RootGrant{
		{ID: "workspace", Path: "/srv/data", ObserveMetadata: true},
		{ID: "content", Path: "/srv/content", ReadContent: true},
		{ID: "plain", Path: "/srv/plain"},
	}
	if !slices.Equal(parsed.options.filesystemRoots, want) {
		t.Fatalf("metadata observation changed independent root rights: %+v", parsed.options.filesystemRoots)
	}
	encoded, err := filesystem.EncodePolicy(parsed.options.filesystemRoots)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := filesystem.DecodePolicy(encoded)
	if err != nil || !slices.Equal(grants, want) {
		t.Fatalf("CLI launch policy lost root rights: grants=%+v error=%v", grants, err)
	}
	telemetry, err := parseInvocation([]string{
		"capabilities", "--fs-root", "workspace=/srv/data", "--fs-observe-metadata", "workspace",
	})
	if err != nil || !slices.Equal(telemetry.options.filesystemRoots, want[:1]) {
		t.Fatalf("observation grant depends on request domain: invocation=%+v error=%v", telemetry, err)
	}
}

func TestFilesystemRejectsTelemetryAndResumeSelectors(t *testing.T) {
	t.Parallel()
	for _, selector := range []string{
		"--watch", "--watch=false", "--id=", "--fields=size", "--source=processes", "--after=0",
		"--instance=session", "--generation=root-session", "--pid=0", "--port=0", "--protocol=tcp",
		"--address=127.0.0.1", "--state=ready", "--namespace=current", "--interval=1s",
		"--action=write", "--filter=x", "--cursor=token", "--resume=token",
	} {
		t.Run(selector, func(t *testing.T) {
			t.Parallel()
			if _, err := parseInvocation([]string{"filesystem", "list", "--root", "workspace", selector}); err == nil {
				t.Fatal("filesystem command accepted an unrelated selector")
			}
		})
	}
}

func TestFilesystemRejectsInvalidFlagsAndGrants(t *testing.T) {
	t.Parallel()
	for _, arguments := range []string{
		"filesystem", "filesystem watch", "filesystem stat", "filesystem roots --root workspace",
		"filesystem stat --root workspace --metadata", "filesystem list --root workspace --raw",
		"filesystem list --root workspace --limit 0", "filesystem list --root workspace --limit 1025",
		"filesystem list --root workspace --limit 4294967296", "filesystem roots --duration -1s",
		"filesystem read --root workspace --length 0", "filesystem read --root workspace --length 65537",
		"filesystem read --root workspace --length 4294967296", "filesystem read --root workspace --offset -1",
		"filesystem read --root workspace --offset 18446744073709551616",
		"filesystem read --root workspace --offset 9223372036854775807 --length 1",
		"filesystem read --root workspace --offset 18446744073709551615 --length 1",
		"filesystem read --root workspace --json --raw", "filesystem roots --fs-root workspace",
		"filesystem roots --fs-root workspace=", "filesystem roots --fs-root =/srv/data",
		"filesystem roots --fs-root ../workspace=/srv/data", "filesystem roots --fs-read-content workspace",
		"filesystem roots --fs-root workspace=/srv/a --fs-root workspace=/srv/b",
		"filesystem roots --fs-observe-metadata workspace",
		"filesystem roots --fs-root workspace=/srv/data --fs-observe-metadata archive",
		"filesystem roots --fs-root workspace=/srv/data --fs-observe-metadata /srv/data",
		"filesystem roots --fs-root workspace=/srv/data --fs-observe-metadata=",
		"filesystem stat --root workspace --path item --components-json []",
		"filesystem stat --root workspace --components-json null",
	} {
		t.Run(arguments, func(t *testing.T) {
			t.Parallel()
			if _, err := parseInvocation(strings.Fields(arguments)); err == nil {
				t.Fatal("invalid filesystem arguments accepted")
			}
		})
	}
}

func TestFilesystemTargetsUseDiscoveredGenerationAndEncoding(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		encoding   v1.FilesystemNameEncoding
		components [][]byte
	}{
		{
			name: "posix", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			components: [][]byte{[]byte("dir"), []byte("資料😀")},
		},
		{
			name: "windows", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE,
			components: [][]byte{{'d', 0, 'i', 0, 'r', 0}, {0xc7, 0x8c, 0x99, 0x65, 0x3d, 0xd8, 0, 0xde}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			roots := filesystemTestRoots(test.encoding)
			target, err := filesystemTarget(roots, &filesystemCommand{root: "workspace", path: "dir/資料😀"})
			want := &v1.FilesystemTarget{
				Root: roots.GetRoots()[0].GetReference(),
				Path: &v1.FilesystemPath{Encoding: test.encoding, Components: test.components},
			}
			if err != nil || !proto.Equal(target, want) {
				t.Fatalf("native target mismatch: target=%v err=%v", target, err)
			}
			rootTarget, err := filesystemTarget(roots, &filesystemCommand{root: "workspace"})
			if err != nil || len(rootTarget.GetPath().GetComponents()) != 0 ||
				rootTarget.GetPath().GetEncoding() != test.encoding {
				t.Fatalf("empty relative path does not select root: target=%v err=%v", rootTarget, err)
			}
		})
	}
	if _, err := filesystemTarget(filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES),
		&filesystemCommand{root: "missing"}); err == nil {
		t.Fatal("selector created undiscovered root authority")
	}
}

func TestFilesystemPathsRejectTraversalWithoutNormalization(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/etc", ".", "..", "a/../b", "a/./b", "a//b", "a/", "a\x00b", string([]byte{0xff})} {
		t.Run(strconv.QuoteToASCII(path), func(t *testing.T) {
			t.Parallel()
			if _, err := filesystemPath(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
				&filesystemCommand{path: path}); err == nil {
				t.Fatal("unsafe or lossy path accepted")
			}
		})
	}
	for _, path := range []string{"C:/file", `dir\file`} {
		if _, err := filesystemPath(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE,
			&filesystemCommand{path: path}); err == nil {
			t.Fatalf("native Windows separator/drive accepted: %q", path)
		}
	}
	path, err := filesystemPath(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
		&filesystemCommand{path: "~/literal"})
	if err != nil || !bytes.Equal(path.GetComponents()[0], []byte("~")) {
		t.Fatalf("literal tilde was expanded or rejected: path=%v err=%v", path, err)
	}
}

func TestFilesystemRawComponentsPreserveNonUnicodeNames(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		encoding  v1.FilesystemNameEncoding
		component []byte
	}{
		{name: "posix bytes", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES, component: []byte{0xff, 0xfe}},
		{name: "unpaired surrogate", encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE, component: []byte{0, 0xd8}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal([][]byte{test.component})
			if err != nil {
				t.Fatal(err)
			}
			path, err := filesystemPath(test.encoding, &filesystemCommand{componentsJSON: string(encoded)})
			if err != nil || len(path.GetComponents()) != 1 || !bytes.Equal(path.GetComponents()[0], test.component) {
				t.Fatalf("raw native name lost: path=%v err=%v", path, err)
			}
		})
	}
	for _, component := range [][]byte{nil, []byte(".."), []byte("/etc"), {'a', 0}, bytes.Repeat([]byte{'x'}, filesystemMaxComponentBytes+1)} {
		encoded, err := json.Marshal([][]byte{component})
		if err != nil {
			t.Fatal(err)
		}
		if _, pathErr := filesystemPath(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
			&filesystemCommand{componentsJSON: string(encoded)}); pathErr == nil {
			t.Fatalf("invalid raw component accepted: %x", component)
		}
	}
}

func TestFilesystemListStreamsNativeOrderUntilExplicitEOF(t *testing.T) {
	t.Parallel()
	parsed := filesystemTestInvocation(t, "list", "--root", "workspace", "--limit", "2", "--metadata")
	roots := filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES)
	var out bytes.Buffer
	calls := 0
	connection := &filesystemTestClient{roots: roots}
	connection.list = func(_ context.Context, request *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
		if request.GetLimit() != 2 || !request.GetIncludeMetadata() ||
			!proto.Equal(request.GetTarget().GetRoot(), roots.GetRoots()[0].GetReference()) {
			t.Fatalf("list query changed: %v", request)
		}
		calls++
		switch calls {
		case 1:
			if request.GetCursor() != "" {
				t.Fatal("first list resumed unexpectedly")
			}
			return &v1.FilesystemListResult{
				Entries: []*v1.FilesystemEntry{{Name: []byte("z"), DisplayName: "z"}}, NextCursor: "next-1",
			}, nil
		case 2:
			if request.GetCursor() != "next-1" || !strings.Contains(out.String(), `"z"`) {
				t.Fatal("first page was not printed before next request")
			}
			return &v1.FilesystemListResult{NextCursor: "next-2"}, nil
		case 3:
			if request.GetCursor() != "next-2" || strings.Contains(out.String(), "END_OF_DIRECTORY") {
				t.Fatal("empty live page was treated as EOF")
			}
			return &v1.FilesystemListResult{
				Entries: []*v1.FilesystemEntry{{Name: []byte("a"), DisplayName: "a"}}, EndOfDirectory: true,
			}, nil
		default:
			t.Fatal("list continued after native EOF")
			return nil, io.EOF
		}
	}
	if err := consumeFilesystem(context.Background(), connection, &parsed, &out); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || strings.Index(out.String(), `"z"`) > strings.Index(out.String(), `"a"`) ||
		!strings.HasSuffix(out.String(), "END_OF_DIRECTORY (native EOF; not a snapshot)\n") {
		t.Fatalf("native-order live list lost: %q", out.String())
	}
}

func TestFilesystemListClosesRotatedCursorOnOutputFailure(t *testing.T) {
	t.Parallel()
	parsed := filesystemTestInvocation(t, "list", "--root", "workspace", "--json")
	failure := errors.New("output unavailable")
	closeFailure := errors.New("close rejected")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closed := false
	connection := &filesystemTestClient{
		roots: filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES),
	}
	connection.list = func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
		cancel()
		return &v1.FilesystemListResult{NextCursor: "rotated-cursor"}, nil
	}
	connection.close = func(closeContext context.Context, request *v1.FilesystemCloseRequest) error {
		closed = true
		if closeContext.Err() != nil || request.GetCursor() != "rotated-cursor" ||
			request.GetRoot().GetGeneration() != "root-session-1" {
			t.Fatalf("cursor cleanup used canceled context or wrong authority: %v, %v", closeContext.Err(), request)
		}
		if _, bounded := closeContext.Deadline(); !bounded {
			t.Fatal("cleanup context is unbounded")
		}
		return closeFailure
	}
	err := consumeFilesystem(ctx, connection, &parsed, errorWriter{err: failure})
	if !closed || !errors.Is(err, failure) || !errors.Is(err, closeFailure) {
		t.Fatalf("output error or continuation cleanup lost: closed=%t err=%v", closed, err)
	}
}

func TestFilesystemListCancellationIsIncompleteAndClosesCursor(t *testing.T) {
	t.Parallel()
	parsed := filesystemTestInvocation(t, "list", "--root", "workspace")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	closed := false
	connection := &filesystemTestClient{
		roots: filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES),
	}
	connection.list = func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
		calls++
		if calls == 1 {
			return &v1.FilesystemListResult{NextCursor: "next"}, nil
		}
		cancel()
		return nil, ctx.Err()
	}
	connection.close = func(closeContext context.Context, request *v1.FilesystemCloseRequest) error {
		closed = true
		if closeContext.Err() != nil || request.GetCursor() != "next" {
			t.Fatalf("abandoned continuation was not closed correctly: %v", request)
		}
		return nil
	}
	var out bytes.Buffer
	err := consumeFilesystem(ctx, connection, &parsed, &out)
	if !errors.Is(err, context.Canceled) || !closed || strings.Contains(out.String(), "END_OF_DIRECTORY") {
		t.Fatalf("canceled listing reported success: closed=%t err=%v output=%q", closed, err, out.String())
	}
}

func TestFilesystemListRejectsFalseEOFAndLostContinuation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		page *v1.FilesystemListResult
	}{
		{name: "missing result"},
		{name: "lost continuation", page: &v1.FilesystemListResult{}},
		{name: "false EOF", page: &v1.FilesystemListResult{EndOfDirectory: true, NextCursor: "unexpected"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			parsed := filesystemTestInvocation(t, "list", "--root", "workspace")
			closed := false
			connection := &filesystemTestClient{
				roots: filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES),
			}
			connection.list = func(context.Context, *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
				return test.page, nil
			}
			connection.close = func(_ context.Context, request *v1.FilesystemCloseRequest) error {
				closed = true
				if request.GetCursor() != test.page.GetNextCursor() {
					t.Fatal("cleanup used wrong continuation")
				}
				return nil
			}
			var out bytes.Buffer
			err := consumeFilesystem(context.Background(), connection, &parsed, &out)
			if err == nil || strings.Contains(out.String(), "END_OF_DIRECTORY") ||
				closed != (test.page.GetNextCursor() != "") {
				t.Fatalf("invalid continuation reported success: closed=%t err=%v output=%q", closed, err, out.String())
			}
		})
	}
}

func TestFilesystemReadRoutesBounded64BitRangeAndProtobufJSON(t *testing.T) {
	t.Parallel()
	offset := uint64(1)<<40 + 7
	parsed := filesystemTestInvocation(t, "read", "--root", "workspace", "--path", "item",
		"--offset", strconv.FormatUint(offset, decimalBase), "--length", "5", "--json")
	want := &v1.FilesystemReadResult{Offset: offset, RequestedLength: 5, Data: []byte{0, 0xff, '\n'}, Eof: true}
	connection := &filesystemTestClient{
		roots: filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES),
	}
	connection.read = func(_ context.Context, request *v1.FilesystemReadRequest) (*v1.FilesystemReadResult, error) {
		if request.GetOffset() != offset || request.GetLength() != 5 ||
			request.GetTarget().GetRoot().GetGeneration() != "root-session-1" ||
			!bytes.Equal(request.GetTarget().GetPath().GetComponents()[0], []byte("item")) {
			t.Fatalf("bounded read query changed: %v", request)
		}
		return want, nil
	}
	var out bytes.Buffer
	if err := consumeFilesystem(context.Background(), connection, &parsed, &out); err != nil {
		t.Fatal(err)
	}
	var decoded v1.FilesystemReadResult
	if err := protojson.Unmarshal(out.Bytes(), &decoded); err != nil || !proto.Equal(&decoded, want) {
		t.Fatalf("typed JSON lost binary data or 64-bit offset: output=%q err=%v", out.String(), err)
	}
	if !bytes.Contains(out.Bytes(), []byte(`"requested_length"`)) {
		t.Fatal("filesystem JSON does not use protobuf field names")
	}
}

func TestFilesystemDiscoveryFailureAndLimitsDoNotIssueOperations(t *testing.T) {
	t.Parallel()
	failure := errors.New("roots unavailable")
	for _, action := range []string{"roots", "stat", "list", "read"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			arguments := []string{action}
			if action != "roots" {
				arguments = append(arguments, "--root", "workspace")
			}
			parsed := filesystemTestInvocation(t, arguments...)
			err := consumeFilesystem(
				context.Background(),
				&filesystemTestClient{rootsErr: failure},
				&parsed,
				io.Discard,
			)
			if !errors.Is(err, failure) {
				t.Fatalf("discovery error lost: %v", err)
			}
		})
	}
	for _, action := range []string{"list", "read"} {
		parsed := filesystemTestInvocation(t, action, "--root", "workspace")
		roots := filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES)
		roots.MaxPageEntries = 1
		roots.MaxReadBytes = 1
		if err := consumeFilesystem(
			context.Background(),
			&filesystemTestClient{roots: roots},
			&parsed,
			io.Discard,
		); err == nil ||
			strings.Contains(err.Error(), "unexpected filesystem") {
			t.Fatalf("advertised bound ignored or request silently shortened: %v", err)
		}
	}
}

func TestFilesystemHumanOutputEscapesNamesAndBinaryContent(t *testing.T) {
	t.Parallel()
	entry := &v1.FilesystemEntry{
		Name: []byte("file\x1b[31m\n\t\u202e"), DisplayName: "file\x1b[31m\n\t\u202e",
		Type: v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
	}
	var out bytes.Buffer
	if err := printFilesystemStat(&out, entry, false); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out.String(), "\x1b\u202e") || !strings.Contains(out.String(), `file\x1b[31m\n\t\u202e`) {
		t.Fatalf("unsafe filename presentation: %q", out.String())
	}
	data := []byte{0x1b, '[', '3', '1', 'm', '\n', 0, 0xff}
	result := &v1.FilesystemReadResult{Data: data, RequestedLength: 8}
	out.Reset()
	if err := printFilesystemRead(&out, result, false, false); err != nil {
		t.Fatal(err)
	}
	if bytes.ContainsAny(out.Bytes(), "\x1b\x00\xff") || !strings.Contains(out.String(), `\x1b[31m\n\x00\xff`) {
		t.Fatalf("binary content reached terminal without escaping: %q", out.String())
	}
	out.Reset()
	if err := printFilesystemRead(&out, result, false, true); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatalf("explicit raw output changed bytes: output=%x err=%v", out.Bytes(), err)
	}
}

func TestFilesystemOutputPreservesWriterFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("output unavailable")
	for _, raw := range []bool{false, true} {
		err := printFilesystemRead(errorWriter{err: failure}, &v1.FilesystemReadResult{Data: []byte("x")}, false, raw)
		if !errors.Is(err, failure) {
			t.Fatalf("content writer error lost: %v", err)
		}
		if shortErr := printFilesystemRead(
			shortWriter{},
			&v1.FilesystemReadResult{Data: []byte("x")},
			false,
			raw,
		); !errors.Is(
			shortErr,
			io.ErrShortWrite,
		) {
			t.Fatalf("short content write reported success: %v", shortErr)
		}
	}
	if err := printFilesystemStat(
		shortWriter{},
		&v1.FilesystemEntry{Name: []byte("x")},
		true,
	); !errors.Is(
		err,
		io.ErrShortWrite,
	) {
		t.Fatalf("short JSON write reported success: %v", err)
	}
}

func TestFilesystemRootsAndStatUseTypedSDKResults(t *testing.T) {
	t.Parallel()
	roots := filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES)
	parsedRoots := filesystemTestInvocation(t, "roots", "--json")
	var out bytes.Buffer
	if err := consumeFilesystem(
		context.Background(),
		&filesystemTestClient{roots: roots},
		&parsedRoots,
		&out,
	); err != nil {
		t.Fatal(err)
	}
	var decodedRoots v1.FilesystemRootsResult
	if err := protojson.Unmarshal(out.Bytes(), &decodedRoots); err != nil || !proto.Equal(&decodedRoots, roots) {
		t.Fatalf("root discovery lost typed result: output=%q err=%v", out.String(), err)
	}

	parsedStat := filesystemTestInvocation(t, "stat", "--root", "workspace", "--path", "item", "--json")
	size := uint64(0)
	entry := &v1.FilesystemEntry{
		Name: []byte("item"), DisplayName: "item",
		Type:           v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
		Metadata:       &v1.FilesystemMetadata{Size: &size},
		MetadataStatus: v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE,
		AccessibleName: true,
	}
	connection := &filesystemTestClient{roots: roots}
	connection.stat = func(_ context.Context, target *v1.FilesystemTarget) (*v1.FilesystemEntry, error) {
		if !proto.Equal(target.GetRoot(), roots.GetRoots()[0].GetReference()) ||
			!bytes.Equal(target.GetPath().GetComponents()[0], []byte("item")) {
			t.Fatalf("stat did not use discovered root or relative native name: %v", target)
		}
		return entry, nil
	}
	out.Reset()
	if err := consumeFilesystem(context.Background(), connection, &parsedStat, &out); err != nil {
		t.Fatal(err)
	}
	var decodedEntry v1.FilesystemEntry
	if err := protojson.Unmarshal(out.Bytes(), &decodedEntry); err != nil || !proto.Equal(&decodedEntry, entry) {
		t.Fatalf("stat JSON lost zero-size presence: output=%q err=%v", out.String(), err)
	}
}

func TestFilesystemListJSONStreamsLosslessTypedPages(t *testing.T) {
	t.Parallel()
	parsed := filesystemTestInvocation(t, "list", "--root", "workspace", "--json")
	pages := []*v1.FilesystemListResult{
		{
			Entries:    []*v1.FilesystemEntry{{Name: []byte{0xff, 0xfe}, DisplayName: `\xff\xfe`}},
			NextCursor: "next",
		},
		{EndOfDirectory: true},
	}
	calls := 0
	var out bytes.Buffer
	connection := &filesystemTestClient{
		roots: filesystemTestRoots(v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES),
	}
	connection.list = func(_ context.Context, request *v1.FilesystemListRequest) (*v1.FilesystemListResult, error) {
		if calls == 1 && (!bytes.HasSuffix(out.Bytes(), []byte("\n")) || request.GetCursor() != "next") {
			t.Fatal("JSON pages were buffered or continuation was not advanced")
		}
		if calls >= len(pages) {
			t.Fatal("list continued beyond native EOF")
		}
		page := pages[calls]
		calls++
		return page, nil
	}
	if err := consumeFilesystem(context.Background(), connection, &parsed, &out); err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(out.Bytes(), []byte("\n")), []byte("\n"))
	if len(lines) != len(pages) {
		t.Fatalf("expected one typed JSON result per native page: %q", out.String())
	}
	for index, line := range lines {
		var decoded v1.FilesystemListResult
		if err := protojson.Unmarshal(line, &decoded); err != nil || !proto.Equal(&decoded, pages[index]) {
			t.Fatalf("native page %d lost raw name or EOF state: output=%q err=%v", index, line, err)
		}
	}
}
