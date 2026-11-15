package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	// FilesystemSortMaxEntries bounds observations in one immediate directory.
	FilesystemSortMaxEntries = 65536
	// FilesystemSortMaxBytes bounds the conservatively charged retained index.
	FilesystemSortMaxBytes = 8 << 20
	// FilesystemSortMaxElapsed bounds index construction, including native calls.
	// An admitted native call must drain before cancellation can release ownership.
	FilesystemSortMaxElapsed = 10 * time.Second

	filesystemSortRecordBytes   = 64
	filesystemSortEntryBytes    = 512
	filesystemSortStorageCopies = 2
	filesystemHeapChildren      = 2
	filesystemUTF16PairBytes    = 2 * filesystemUTF16UnitBytes
)

// FilesystemSortBounds may lower, but never raise, the hard index bounds. Zero
// fields select their hard defaults. The byte charge includes reserved records,
// cloned entry storage, and precomputed comparison keys, not caller-owned pages
// or the existing SDK's separately bounded in-flight native page.
type FilesystemSortBounds struct {
	MaxEntries int
	MaxBytes   int
	MaxElapsed time.Duration
}

// FilesystemSortedPage is a derived page of a completed name index, not a native
// broker page or an atomic directory snapshot. First is a zero-based index offset.
// Entries are independent copies with at most one native page's encoded entry
// budget. No broker continuation is exposed or invented.
type FilesystemSortedPage struct {
	Entries    []*v1.FilesystemEntry
	First      int
	Total      int
	IndexBytes int
	EndOfIndex bool
}

type filesystemSortedEntry struct {
	entry     *v1.FilesystemEntry
	key       string
	ordinal   int
	wireBytes int
}

// FilesystemSortedDirectory owns a bounded, globally name-sorted observation of
// one immediate directory. The first Next consumes the entire native iterator
// through FilesystemDirectory before exposing any names. Known directories sort
// first, then natural Unicode-simple-folded names, then exact raw name bytes.
// Repeated identical observations retain native observation order. It must not
// be copied. Abandon and Close have the same live-session cleanup requirements
// as FilesystemDirectory; neither index construction nor sorting adds authority.
type FilesystemSortedDirectory struct {
	native      *FilesystemDirectory
	sessionCtx  context.Context
	bounds      FilesystemSortBounds
	encoding    v1.FilesystemNameEncoding
	limit       int
	entries     []filesystemSortedEntry
	indexBytes  int
	offset      int
	closeErr    error
	done        chan struct{}
	buildCancel context.CancelFunc
	mu          sync.Mutex
	running     bool
	abandoned   bool
	built       bool
	eof         bool
	finished    bool
}

// NewFilesystemSortedDirectory validates and clones the initial query without an
// RPC. Native query and derived page sizes both use request.Limit (zero means
// 128). IncludeMetadata remains explicit; sorting never issues per-entry stats.
// Bound exhaustion returns RESOURCE_EXHAUSTED, never an incomplete sorted page
// or an implicit native-order fallback. NewFilesystemDirectory remains available
// for bounded native streaming without this index.
func NewFilesystemSortedDirectory(
	sessionCtx context.Context,
	api FilesystemDirectoryClient,
	request *v1.FilesystemListRequest,
	bounds FilesystemSortBounds,
) (*FilesystemSortedDirectory, error) {
	var err error
	bounds, err = normalizeFilesystemSortBounds(bounds)
	if err != nil {
		return nil, err
	}
	native, err := NewFilesystemDirectory(sessionCtx, api, request)
	if err != nil {
		return nil, err
	}
	limit := int(request.GetLimit())
	if limit == 0 {
		limit = filesystemDefaultPageEntries
	}
	return &FilesystemSortedDirectory{
		native: native, sessionCtx: sessionCtx, bounds: bounds,
		encoding: request.GetTarget().GetPath().GetEncoding(), limit: limit,
		done: make(chan struct{}),
	}, nil
}

func normalizeFilesystemSortBounds(bounds FilesystemSortBounds) (FilesystemSortBounds, error) {
	if bounds.MaxEntries < 0 || bounds.MaxEntries > FilesystemSortMaxEntries ||
		bounds.MaxBytes < 0 || bounds.MaxBytes > FilesystemSortMaxBytes ||
		bounds.MaxElapsed < 0 || bounds.MaxElapsed > FilesystemSortMaxElapsed {
		return bounds, invalidFilesystemRequest("filesystem name index bounds exceed hard limits")
	}
	if bounds.MaxEntries == 0 {
		bounds.MaxEntries = FilesystemSortMaxEntries
	}
	if bounds.MaxBytes == 0 {
		bounds.MaxBytes = FilesystemSortMaxBytes
	}
	if bounds.MaxElapsed == 0 {
		bounds.MaxElapsed = FilesystemSortMaxElapsed
	}
	return bounds, nil
}

// Next returns only globally ordered derived pages, including one empty final
// page for an empty directory. Subsequent calls return [io.EOF] without an RPC.
// Overlapping calls are rejected, not queued. Cancellation before admission
// leaves the owner usable. An admitted failure abandons the owner, drops its
// index, and joins cleanup of the latest rotating native token before returning.
func (directory *FilesystemSortedDirectory) Next(ctx context.Context) (*FilesystemSortedPage, error) {
	directory.mu.Lock()
	if err := directory.admissionError(ctx); err != nil {
		directory.mu.Unlock()
		return nil, err
	}
	directory.running = true
	directory.mu.Unlock()

	if !directory.built {
		entries, size, err := directory.build(ctx)
		if err != nil {
			return nil, directory.terminate(err)
		}
		directory.entries, directory.indexBytes, directory.built = entries, size, true
	}
	end, pageBytes := directory.offset, 0
	for end < len(directory.entries) && end-directory.offset < directory.limit {
		cost := directory.entries[end].wireBytes
		if cost > filesystemMaxResultBytes-pageBytes {
			break
		}
		pageBytes += cost
		end++
	}
	if end == directory.offset && end < len(directory.entries) {
		return nil, directory.terminate(
			invalidFilesystemResult("filesystem name index entry exceeds the page byte limit"),
		)
	}
	page := &FilesystemSortedPage{
		First: directory.offset, Total: len(directory.entries), IndexBytes: directory.indexBytes,
		EndOfIndex: end == len(directory.entries),
		Entries:    make([]*v1.FilesystemEntry, end-directory.offset),
	}
	for index := range page.Entries {
		page.Entries[index] = proto.CloneOf(directory.entries[directory.offset+index].entry)
	}
	directory.mu.Lock()
	err := errors.Join(ctx.Err(), directory.sessionCtx.Err())
	if directory.abandoned && err == nil {
		err = context.Canceled
	}
	if err != nil {
		directory.mu.Unlock()
		return nil, directory.terminate(err)
	}
	directory.offset, directory.eof, directory.running = end, page.EndOfIndex, false
	directory.mu.Unlock()
	return page, nil
}

func (directory *FilesystemSortedDirectory) admissionError(ctx context.Context) error {
	if ctx == nil {
		return invalidFilesystemRequest("filesystem sorted directory caller context is required")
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
		return &Error{Code: v1.Code_RESOURCE_EXHAUSTED, Message: "filesystem name index already has an admitted call"}
	}
	return directory.sessionCtx.Err()
}

func (directory *FilesystemSortedDirectory) build(ctx context.Context) ([]filesystemSortedEntry, int, error) {
	budgetCtx, cancel := context.WithTimeout(ctx, directory.bounds.MaxElapsed)
	directory.mu.Lock()
	directory.buildCancel = cancel
	if directory.abandoned {
		cancel()
	}
	directory.mu.Unlock()
	defer func() {
		directory.mu.Lock()
		directory.buildCancel = nil
		directory.mu.Unlock()
		cancel()
	}()
	var entries []filesystemSortedEntry
	size := 0
	for {
		if err := directory.budgetError(ctx, budgetCtx); err != nil {
			return nil, 0, err
		}
		page, err := directory.native.Next(budgetCtx)
		if err != nil {
			return nil, 0, errors.Join(directory.budgetError(ctx, budgetCtx), err)
		}
		entries, size, err = directory.appendPage(ctx, budgetCtx, entries, size, page)
		if err != nil {
			return nil, 0, err
		}
		if page.GetEndOfDirectory() {
			break
		}
	}
	if err := filesystemSortEntries(budgetCtx, entries); err != nil {
		return nil, 0, errors.Join(directory.budgetError(ctx, budgetCtx), err)
	}
	if err := directory.budgetError(ctx, budgetCtx); err != nil {
		return nil, 0, err
	}
	return entries, size, nil
}

func (directory *FilesystemSortedDirectory) appendPage(
	ctx, budgetCtx context.Context, entries []filesystemSortedEntry, size int, page *v1.FilesystemListResult,
) ([]filesystemSortedEntry, int, error) {
	if len(page.GetEntries()) > filesystemMaxPageEntries || proto.Size(page) > filesystemMaxResultBytes {
		return nil, 0, invalidFilesystemResult("filesystem name index received an oversized native page")
	}
	for _, entry := range page.GetEntries() {
		if err := directory.budgetError(ctx, budgetCtx); err != nil {
			return nil, 0, err
		}
		if len(entries) >= directory.bounds.MaxEntries {
			return nil, 0, filesystemSortLimit("entry", directory.bounds.MaxEntries)
		}
		if entry == nil {
			return nil, 0, invalidFilesystemResult("filesystem name index received a nil entry")
		}
		if entries == nil {
			capacity := min(directory.bounds.MaxEntries,
				directory.bounds.MaxBytes/(filesystemSortRecordBytes+filesystemSortEntryBytes))
			entries = make([]filesystemSortedEntry, 0, capacity)
			size = capacity * filesystemSortRecordBytes
		}
		key := filesystemSortKey(entry, directory.encoding)
		entryBytes := proto.Size(entry)
		cost := filesystemSortEntryBytes + filesystemSortStorageCopies*(entryBytes+len(key))
		if len(entries) == cap(entries) || cost > directory.bounds.MaxBytes-size {
			return nil, 0, filesystemSortLimit("byte", directory.bounds.MaxBytes)
		}
		size += cost
		entries = append(entries, filesystemSortedEntry{
			entry: proto.CloneOf(entry), key: key, ordinal: len(entries),
			wireBytes: 1 + protowire.SizeBytes(entryBytes),
		})
	}
	return entries, size, nil
}

func (directory *FilesystemSortedDirectory) budgetError(ctx, budgetCtx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := budgetCtx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		return errors.Join(&Error{
			Code: v1.Code_RESOURCE_EXHAUSTED,
			Message: fmt.Sprintf(
				"filesystem name index elapsed limit reached (%s); select native order",
				directory.bounds.MaxElapsed,
			),
		}, err)
	}
	return nil
}

func filesystemSortLimit(bound string, limit int) error {
	return &Error{
		Code:    v1.Code_RESOURCE_EXHAUSTED,
		Message: fmt.Sprintf("filesystem name index %s limit reached (%d); select native order", bound, limit),
	}
}

// Abandon prevents admission without an RPC or a detached goroutine. Idle name
// storage is released immediately; an admitted Next drops it after draining.
func (directory *FilesystemSortedDirectory) Abandon() {
	directory.mu.Lock()
	directory.abandoned = true
	if directory.buildCancel != nil {
		directory.buildCancel()
	}
	if !directory.running {
		directory.entries = nil
	}
	directory.native.Abandon()
	directory.mu.Unlock()
}

// Close abandons the index and joins repeatable native cleanup with the live
// session context. An initiating Close always drains; a concurrent joining Close
// may stop waiting on its caller context without canceling resource cleanup.
func (directory *FilesystemSortedDirectory) Close(ctx context.Context) error {
	if ctx == nil {
		return invalidFilesystemRequest("filesystem sorted directory close context is required")
	}
	directory.mu.Lock()
	directory.abandoned = true
	if directory.buildCancel != nil {
		directory.buildCancel()
	}
	directory.native.Abandon()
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
	directory.mu.Unlock()
	return directory.finishClose(directory.native.Close(directory.sessionCtx))
}

func (directory *FilesystemSortedDirectory) terminate(operationErr error) error {
	directory.mu.Lock()
	directory.abandoned = true
	directory.mu.Unlock()
	return errors.Join(operationErr, directory.finishClose(directory.native.Close(directory.sessionCtx)))
}

func (directory *FilesystemSortedDirectory) finishClose(err error) error {
	directory.mu.Lock()
	defer directory.mu.Unlock()
	directory.entries = nil
	directory.closeErr, directory.running, directory.finished = err, false, true
	close(directory.done)
	return err
}

func (directory *FilesystemSortedDirectory) waitClosed(ctx context.Context) error {
	select {
	case <-directory.done:
	case <-ctx.Done():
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

func filesystemSortKey(entry *v1.FilesystemEntry, encoding v1.FilesystemNameEncoding) string {
	name := entry.GetName()
	text := entry.GetDisplayName()
	switch encoding {
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES:
		if utf8.Valid(name) {
			text = string(name)
		}
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE:
		if decoded, valid := filesystemUTF16Text(name); valid {
			text = decoded
		}
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED:
	}
	folded := strings.Map(func(value rune) rune {
		folded := value
		for next := unicode.SimpleFold(value); next != value; next = unicode.SimpleFold(next) {
			folded = min(folded, next)
		}
		return folded
	}, text)
	return filesystemNaturalKey(folded)
}

func filesystemUTF16Text(name []byte) (string, bool) {
	if len(name)%filesystemUTF16UnitBytes != 0 {
		return "", false
	}
	var decoded strings.Builder
	for index := 0; index < len(name); index += filesystemUTF16UnitBytes {
		value := rune(binary.LittleEndian.Uint16(name[index:]))
		if !utf16.IsSurrogate(value) {
			decoded.WriteRune(value)
			continue
		}
		if len(name)-index < filesystemUTF16PairBytes {
			return "", false
		}
		low := rune(binary.LittleEndian.Uint16(name[index+filesystemUTF16UnitBytes:]))
		value = utf16.DecodeRune(value, low)
		if value == utf8.RuneError {
			return "", false
		}
		index += filesystemUTF16UnitBytes
		decoded.WriteRune(value)
	}
	return decoded.String(), true
}

func compareFilesystemSortedEntries(left, right *filesystemSortedEntry) int {
	leftDirectory := left.entry.GetType() == v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	rightDirectory := right.entry.GetType() == v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	if leftDirectory != rightDirectory {
		if leftDirectory {
			return -1
		}
		return 1
	}
	if comparison := strings.Compare(left.key, right.key); comparison != 0 {
		return comparison
	}
	if comparison := bytes.Compare(left.entry.GetName(), right.entry.GetName()); comparison != 0 {
		return comparison
	}
	if left.ordinal < right.ordinal {
		return -1
	}
	if left.ordinal > right.ordinal {
		return 1
	}
	return 0
}

// Numeric runs become a digit marker, big-endian significant length, and digits.
// Leading zeroes disappear, so raw bytes alone resolve equal numeric spellings.
// Non-digit bytes keep their ordering relative to the digit marker. Comparing
// these keys needs no numeric parsing, Unicode work, allocation, or integer math.
func filesystemNaturalKey(folded string) string {
	start := strings.IndexAny(folded, "0123456789")
	if start < 0 {
		return folded
	}
	var key strings.Builder
	key.Grow(len(folded))
	key.WriteString(folded[:start])
	for index := start; index < len(folded); {
		if folded[index] < '0' || folded[index] > '9' {
			key.WriteByte(folded[index])
			index++
			continue
		}
		end := index + 1
		for end < len(folded) && folded[end] >= '0' && folded[end] <= '9' {
			end++
		}
		digits := strings.TrimLeft(folded[index:end], "0")
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(digits)))
		key.WriteByte('0')
		key.Write(length[:])
		key.WriteString(digits)
		index = end
	}
	return key.String()
}

// In-place heapsort needs no second index or comparator allocations and checks
// the work deadline throughout sorting, not just between native pages.
func filesystemSortEntries(ctx context.Context, entries []filesystemSortedEntry) error {
	for root := len(entries)/filesystemHeapChildren - 1; root >= 0; root-- {
		if err := filesystemSortSift(ctx, entries, root, len(entries)); err != nil {
			return err
		}
	}
	for end := len(entries) - 1; end > 0; end-- {
		entries[0], entries[end] = entries[end], entries[0]
		if err := filesystemSortSift(ctx, entries, 0, end); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func filesystemSortSift(ctx context.Context, entries []filesystemSortedEntry, root, end int) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		child := root*filesystemHeapChildren + 1
		if child >= end {
			return nil
		}
		if child+1 < end && compareFilesystemSortedEntries(&entries[child], &entries[child+1]) < 0 {
			child++
		}
		if compareFilesystemSortedEntries(&entries[root], &entries[child]) >= 0 {
			return nil
		}
		entries[root], entries[child] = entries[child], entries[root]
		root = child
	}
}
