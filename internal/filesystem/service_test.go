package filesystem_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	nativefs "github.com/omniviewdev/systems-broker/internal/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicfilesystem "github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const consumerResultBudget = 64 << 10

func TestFilesystemNoDefaultAuthority(t *testing.T) {
	t.Parallel()
	service := newConsumerService(t, nativefs.Options{})
	roots := consumerRoots(t, service, consumerResultBudget)
	if len(roots.GetRoots()) != 0 || service.Capability().GetStatus() != v1.CapabilityStatus_CAP_POLICY_DENIED {
		t.Fatal("empty startup grants acquired authority")
	}
	request := &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_Stat{Stat: &v1.FilesystemStatRequest{
		Target: &v1.FilesystemTarget{
			Root: &v1.FilesystemRootRef{Id: "home", Generation: "invented"},
			Path: &v1.FilesystemPath{Encoding: v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES},
		},
	}}}
	consumerRequireCode(t, consumerCallError(t, service, request, consumerResultBudget), v1.Code_POLICY_DENIED)
}

func TestFilesystemOwnsGrantsAndHidesPaths(t *testing.T) {
	t.Parallel()
	directory := consumerDirectory(t, 2)
	grants := []publicfilesystem.RootGrant{{ID: "chosen", Path: directory}}
	service := newConsumerService(t, nativefs.Options{Roots: grants})
	grants[0] = publicfilesystem.RootGrant{ID: "replacement", Path: t.TempDir(), ReadContent: true}
	roots := consumerRoots(t, service, consumerResultBudget)
	if len(roots.GetRoots()) != 1 || roots.GetRoots()[0].GetReference().GetId() != "chosen" ||
		roots.GetRoots()[0].GetContentReadAllowed() {
		t.Fatal("caller mutation changed held authority")
	}
	encoded, err := proto.Marshal(roots)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(directory)) {
		t.Fatal("root discovery disclosed native path")
	}
	target := consumerTarget(roots.GetRoots()[0], "file-000")
	consumerRequireCode(t, consumerCallError(t, service, consumerRead(target, 0, 1, nil), consumerResultBudget),
		v1.Code_POLICY_DENIED)
	stale := proto.CloneOf(target)
	stale.Root.Generation = "old-session"
	consumerRequireCode(t, consumerCallError(t, service, consumerStat(stale), consumerResultBudget),
		v1.Code_STALE_IDENTITY)
	freshService := newConsumerService(t, nativefs.Options{
		Roots: []publicfilesystem.RootGrant{{ID: "chosen", Path: directory}},
	})
	consumerRequireCode(t, consumerCallError(t, freshService, consumerStat(target), consumerResultBudget),
		v1.Code_STALE_IDENTITY)
}

func TestFilesystemCursorBindingRotationAndClose(t *testing.T) {
	t.Parallel()
	directory := consumerDirectory(t, 5)
	service := newConsumerService(t, nativefs.Options{
		Roots:      []publicfilesystem.RootGrant{{ID: "first", Path: directory}, {ID: "second", Path: directory}},
		MaxCursors: 1,
	})
	roots := consumerRoots(t, service, consumerResultBudget)
	target := consumerTarget(roots.GetRoots()[0])
	page := consumerList(t, service, target, "", 1, false)
	if len(page.GetEntries()) != 1 || page.GetNextCursor() == "" || page.GetEndOfDirectory() {
		t.Fatal("first page did not retain live iterator")
	}
	original := page.GetNextCursor()
	consumerRequireCode(t, consumerCallError(t, service,
		consumerListRequest(target, original, 2, false), consumerResultBudget), v1.Code_RESYNC_REQUIRED)
	consumerRequireCode(t, consumerCallError(t, service,
		consumerListRequest(target, original, 1, true), consumerResultBudget), v1.Code_RESYNC_REQUIRED)
	consumerRequireCode(t, consumerCallError(t, service,
		consumerListRequest(consumerTarget(roots.GetRoots()[1]), original, 1, false), consumerResultBudget),
		v1.Code_RESYNC_REQUIRED)
	consumerRequireCode(t, consumerCallError(t, service,
		consumerListRequest(consumerTarget(roots.GetRoots()[0], "file-000"), original, 1, false),
		consumerResultBudget), v1.Code_RESYNC_REQUIRED)
	consumerRequireCode(t, consumerCallError(t, service,
		consumerListRequest(target, "", 1, false), consumerResultBudget), v1.Code_RESOURCE_EXHAUSTED)
	page = consumerList(t, service, target, original, 1, false)
	if page.GetNextCursor() == "" || page.GetNextCursor() == original {
		t.Fatal("continuation token did not rotate")
	}
	consumerRequireCode(t, consumerCallError(t, service,
		consumerListRequest(target, original, 1, false), consumerResultBudget), v1.Code_RESYNC_REQUIRED)
	consumerRequireCode(t, consumerCallError(t, service, &v1.FilesystemRequest{
		Operation: &v1.FilesystemRequest_Close{Close: &v1.FilesystemCloseRequest{
			Root: consumerTarget(roots.GetRoots()[1]).GetRoot(), Cursor: page.GetNextCursor(),
		}},
	}, consumerResultBudget), v1.Code_RESYNC_REQUIRED)
	closeRequest := &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_Close{Close: &v1.FilesystemCloseRequest{
		Root: target.GetRoot(), Cursor: page.GetNextCursor(),
	}}}
	if result := consumerCall(t, service, closeRequest, consumerResultBudget); result.GetClose() == nil {
		t.Fatal("close omitted typed acknowledgement")
	}
	if result := consumerCall(t, service, closeRequest, consumerResultBudget); result.GetClose() == nil {
		t.Fatal("repeated close omitted its idempotent acknowledgement")
	}
	consumerList(t, service, target, "", 1, false)
}

func TestFilesystemBytePagesKeepPendingNames(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	const count = 40
	for index := range count {
		name := strings.Repeat("n", 160) + "-" + strconv.Itoa(index)
		if err := os.WriteFile(filepath.Join(directory, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	service := newConsumerService(t, nativefs.Options{
		Roots: []publicfilesystem.RootGrant{{ID: "root", Path: directory}}, MaxCursors: 1,
	})
	target := consumerTarget(consumerRoots(t, service, consumerResultBudget).GetRoots()[0])
	seen := make(map[string]struct{}, count)
	cursor := ""
	const budget = 1024
	for pageNumber := 0; pageNumber <= count; pageNumber++ {
		result := consumerCall(t, service, consumerListRequest(target, cursor, 1024, true), budget)
		if proto.Size(result) > budget {
			t.Fatal("page exceeded encoded result budget")
		}
		page := result.GetList()
		consumerRecordMetadataEntries(t, seen, page.GetEntries())
		if page.GetEndOfDirectory() {
			if page.GetNextCursor() != "" || len(seen) != count {
				t.Fatalf("EOF lost pending names: got %d, want %d", len(seen), count)
			}
			consumerList(t, service, target, "", 1, false)
			return
		}
		if page.GetNextCursor() == "" || page.GetNextCursor() == cursor {
			t.Fatal("nonterminal page lacks rotated continuation")
		}
		cursor = page.GetNextCursor()
	}
	t.Fatal("pagination did not terminate within entry bound")
}

func consumerRecordMetadataEntries(t *testing.T, seen map[string]struct{}, entries []*v1.FilesystemEntry) {
	t.Helper()
	for _, entry := range entries {
		if _, duplicate := seen[string(entry.GetName())]; duplicate {
			t.Fatal("pagination repeated native name")
		}
		if entry.GetMetadataStatus() != v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE ||
			entry.GetMetadata() == nil {
			t.Fatal("requested metadata missing without explicit failure")
		}
		seen[string(entry.GetName())] = struct{}{}
	}
}

func TestFilesystemReadRangeAndWeakRevision(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	path := filepath.Join(directory, "content")
	if err := os.WriteFile(path, []byte("abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := newConsumerService(t, nativefs.Options{
		Roots: []publicfilesystem.RootGrant{{ID: "root", Path: directory, ReadContent: true}},
	})
	root := consumerRoots(t, service, consumerResultBudget).GetRoots()[0]
	if !root.GetContentReadSupported() {
		t.Skip("native backend explicitly reports content reads unsupported")
	}
	target := consumerTarget(root, "content")
	full := consumerCall(t, service, consumerRead(target, 0, 6, nil), consumerResultBudget).GetRead()
	if string(full.GetData()) != "abcdef" || full.GetEof() || full.GetOffset() != 0 ||
		full.GetRequestedLength() != 6 || full.GetBefore() == nil || full.GetAfter() == nil ||
		len(full.GetBefore().GetRevision()) != 32 || full.GetSourceChanged() {
		t.Fatal("full-sized read fabricated EOF or omitted range evidence")
	}
	partial := consumerCall(t, service, consumerRead(target, 4, 4, nil), consumerResultBudget).GetRead()
	if string(partial.GetData()) != "ef" || !partial.GetEof() || partial.GetOffset() != 4 ||
		partial.GetRequestedLength() != 4 {
		t.Fatal("partial read did not report actual ReadAt EOF")
	}
	past := consumerCall(t, service, consumerRead(target, 6, 2, nil), consumerResultBudget).GetRead()
	if len(past.GetData()) != 0 || !past.GetEof() {
		t.Fatal("read at EOF did not return empty observed range")
	}
	consumerCall(t, service, consumerRead(target, 0, 1, full.GetBefore().GetRevision()), consumerResultBudget)
	if err := os.WriteFile(path, []byte("changed length"), 0o600); err != nil {
		t.Fatal(err)
	}
	consumerRequireCode(t, consumerCallError(t, service,
		consumerRead(target, 0, 1, full.GetBefore().GetRevision()), consumerResultBudget), v1.Code_STALE_IDENTITY)
	consumerRequireCode(t, consumerCallError(t, service,
		consumerRead(target, math.MaxUint64, 1, nil), consumerResultBudget), v1.Code_INVALID_ARGUMENT)
	consumerRequireCode(t, consumerCallError(t, service,
		consumerRead(target, math.MaxInt64, 1, nil), consumerResultBudget), v1.Code_INVALID_ARGUMENT)
	consumerRequireCode(t, consumerCallError(t, service,
		consumerRead(target, 0, 0, nil), consumerResultBudget), v1.Code_INVALID_ARGUMENT)
	const budget = 2048
	limit := consumerRoots(t, service, budget).GetMaxReadBytes()
	consumerRequireCode(t, consumerCallError(t, service,
		consumerRead(target, 0, limit+1, nil), budget), v1.Code_RESOURCE_EXHAUSTED)
}

func TestFilesystemCursorIdleExpiry(t *testing.T) {
	t.Parallel()
	service := newConsumerService(t, nativefs.Options{
		Roots:      []publicfilesystem.RootGrant{{ID: "root", Path: consumerDirectory(t, 2)}},
		MaxCursors: 1, CursorIdleTimeout: time.Millisecond,
	})
	target := consumerTarget(consumerRoots(t, service, consumerResultBudget).GetRoots()[0])
	page := consumerList(t, service, target, "", 1, false)
	time.Sleep(5 * time.Millisecond)
	consumerRequireCode(t, consumerCallError(t, service,
		consumerListRequest(target, page.GetNextCursor(), 1, false), consumerResultBudget), v1.Code_RESYNC_REQUIRED)
	closeRequest := &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_Close{Close: &v1.FilesystemCloseRequest{
		Root: target.GetRoot(), Cursor: page.GetNextCursor(),
	}}}
	if result := consumerCall(t, service, closeRequest, consumerResultBudget); result.GetClose() == nil {
		t.Fatal("expired continuation could not acknowledge its completed cleanup")
	}
	consumerList(t, service, target, "", 1, false)
}

func TestFilesystemDepthLimitKeepsUnreachableNamesVisible(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	current := directory
	const depth = 64
	names := make([]string, depth)
	for index := range depth {
		names[index] = "d"
		current = filepath.Join(current, names[index])
		if err := os.Mkdir(current, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(current, "visible"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	service := newConsumerService(t, nativefs.Options{
		Roots: []publicfilesystem.RootGrant{{ID: "root", Path: directory}},
	})
	root := consumerRoots(t, service, consumerResultBudget).GetRoots()[0]
	target := consumerTarget(root, names...)
	page := consumerList(t, service, target, "", 128, true)
	if len(page.GetEntries()) != 1 {
		t.Fatal("path limit hid native enumeration name")
	}
	entry := page.GetEntries()[0]
	if len(entry.GetName()) == 0 || entry.GetAccessibleName() || entry.GetMetadata() != nil ||
		entry.GetMetadataStatus() != v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_UNSUPPORTED {
		t.Fatal("child beyond path limit became accessible or lost explicit metadata status")
	}
}

func TestFilesystemConcurrentCursorAdvanceHasOneWinner(t *testing.T) {
	t.Parallel()
	service := newConsumerService(t, nativefs.Options{
		Roots:      []publicfilesystem.RootGrant{{ID: "root", Path: consumerDirectory(t, 5)}},
		MaxCursors: 1,
	})
	target := consumerTarget(consumerRoots(t, service, consumerResultBudget).GetRoots()[0])
	first := consumerList(t, service, target, "", 1, false)
	request := consumerListRequest(target, first.GetNextCursor(), 1, false)
	type advance struct {
		result *v1.FilesystemResult
		err    error
	}
	results := make(chan advance, 2)
	for range 2 {
		go func() {
			var result *v1.FilesystemResult
			err := service.Handle(t.Context(), request, consumerResultBudget,
				func(value *v1.FilesystemResult) error { result = value; return nil })
			results <- advance{result: result, err: err}
		}()
	}
	successes := 0
	for range 2 {
		select {
		case outcome := <-results:
			if outcome.err != nil {
				consumerRequireCode(t, outcome.err, v1.Code_RESYNC_REQUIRED)
				continue
			}
			successes++
			page := outcome.result.GetList()
			if len(page.GetEntries()) != 1 || page.GetNextCursor() == "" ||
				page.GetNextCursor() == first.GetNextCursor() {
				t.Fatal("winning continuation omitted page or token rotation")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent cursor advance did not finish")
		}
	}
	if successes != 1 {
		t.Fatalf("got %d successful advances from one token", successes)
	}
}

func newConsumerService(t *testing.T, options nativefs.Options) *nativefs.Service {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("native filesystem backend unavailable on this OS")
	}
	service, err := nativefs.New(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := service.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return service
}

func consumerDirectory(t *testing.T, count int) string {
	t.Helper()
	directory := t.TempDir()
	for index := range count {
		name := "file-00" + string(rune('0'+index))
		if err := os.WriteFile(filepath.Join(directory, name), []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

func consumerRoots(t *testing.T, service *nativefs.Service, budget int) *v1.FilesystemRootsResult {
	t.Helper()
	return consumerCall(t, service, &v1.FilesystemRequest{
		Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}},
	}, budget).GetRoots()
}

func consumerTarget(root *v1.FilesystemRoot, names ...string) *v1.FilesystemTarget {
	components := make([][]byte, len(names))
	for index, name := range names {
		if root.GetNameEncoding() == v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE {
			units := utf16.Encode([]rune(name))
			components[index] = make([]byte, len(units)*2)
			for unitIndex, unit := range units {
				binary.LittleEndian.PutUint16(components[index][unitIndex*2:], unit)
			}
		} else {
			components[index] = []byte(name)
		}
	}
	return &v1.FilesystemTarget{
		Root: proto.CloneOf(root.GetReference()),
		Path: &v1.FilesystemPath{Encoding: root.GetNameEncoding(), Components: components},
	}
}

func consumerStat(target *v1.FilesystemTarget) *v1.FilesystemRequest {
	return &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_Stat{Stat: &v1.FilesystemStatRequest{Target: target}}}
}

func consumerRead(target *v1.FilesystemTarget, offset uint64, length uint32, revision []byte) *v1.FilesystemRequest {
	return &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_Read{Read: &v1.FilesystemReadRequest{
		Target: target, Offset: offset, Length: length, ExpectedRevision: revision,
	}}}
}

func consumerListRequest(
	target *v1.FilesystemTarget,
	cursor string,
	limit uint32,
	metadata bool,
) *v1.FilesystemRequest {
	return &v1.FilesystemRequest{Operation: &v1.FilesystemRequest_List{List: &v1.FilesystemListRequest{
		Target: target, Cursor: cursor, Limit: limit, IncludeMetadata: metadata,
	}}}
}

func consumerList(
	t *testing.T,
	service *nativefs.Service,
	target *v1.FilesystemTarget,
	cursor string,
	limit uint32,
	metadata bool,
) *v1.FilesystemListResult {
	t.Helper()
	return consumerCall(
		t,
		service,
		consumerListRequest(target, cursor, limit, metadata),
		consumerResultBudget,
	).GetList()
}

func consumerCall(
	t *testing.T,
	service *nativefs.Service,
	request *v1.FilesystemRequest,
	budget int,
) *v1.FilesystemResult {
	t.Helper()
	var result *v1.FilesystemResult
	err := service.Handle(t.Context(), request, budget, func(value *v1.FilesystemResult) error {
		if result != nil {
			t.Fatal("filesystem emitted more than one unary result")
		}
		result = value
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatal("filesystem returned success without typed result")
	}
	return result
}

func consumerCallError(
	t *testing.T,
	service *nativefs.Service,
	request *v1.FilesystemRequest,
	budget int,
) error {
	t.Helper()
	return service.Handle(t.Context(), request, budget, func(*v1.FilesystemResult) error {
		t.Error("failed operation emitted a successful result")
		return nil
	})
}

func consumerRequireCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("got %v, want status %s", err, code)
	}
}
