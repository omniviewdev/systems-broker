package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const (
	filesystemDefaultPageEntries    = 128
	filesystemMaxPageEntries        = 1024
	filesystemMaxReadBytes          = 64 << 10
	filesystemMaxResultBytes        = 64 << 10
	filesystemMaxCursors            = 64
	filesystemMaxCursorIdleMS       = 5 * 60 * 1000
	filesystemMaxPathComponents     = 64
	filesystemMaxComponentBytes     = 1024
	filesystemMaxPathBytes          = 16 << 10
	filesystemMaxOpaqueBytes        = 4096
	filesystemMaxRootIDBytes        = 64
	filesystemMetadataRevisionBytes = 32
	filesystemUTF16UnitBytes        = 2
	filesystemNanosPerSecond        = 1_000_000_000
)

// FilesystemRoots discovers only the explicit grants for this broker session.
// Root references and native name encodings are required for subsequent lookups.
func (c *Client) FilesystemRoots(ctx context.Context) (*v1.FilesystemRootsResult, error) {
	result, err := c.callFilesystem(ctx, &v1.FilesystemRequest{
		Operation: &v1.FilesystemRequest_Roots{Roots: &v1.FilesystemRootsRequest{}},
	})
	if err != nil {
		return nil, err
	}
	typed, ok := result.GetResult().(*v1.FilesystemResult_Roots)
	if !ok || typed == nil || !validFilesystemRoots(typed.Roots) {
		return nil, invalidFilesystemResult("invalid filesystem roots result")
	}
	return typed.Roots, nil
}

// FilesystemStat inspects one exact native name without following a link target.
func (c *Client) FilesystemStat(ctx context.Context, target *v1.FilesystemTarget) (*v1.FilesystemEntry, error) {
	if !validFilesystemTarget(target) {
		return nil, invalidFilesystemRequest("invalid filesystem target")
	}
	result, err := c.callFilesystem(ctx, &v1.FilesystemRequest{
		Operation: &v1.FilesystemRequest_Stat{Stat: &v1.FilesystemStatRequest{Target: target}},
	})
	if err != nil {
		return nil, err
	}
	typed, ok := result.GetResult().(*v1.FilesystemResult_Stat)
	if !ok || typed == nil || typed.Stat == nil || !validFilesystemStat(typed.Stat.GetEntry(), target) {
		return nil, invalidFilesystemResult("invalid filesystem stat result")
	}
	return typed.Stat.GetEntry(), nil
}

// FilesystemList returns one live, native-order page without assembling a directory.
// Continue with NextCursor and the same target, limit, and metadata selection.
// EndOfDirectory reports iterator EOF, not an atomic membership snapshot.
func (c *Client) FilesystemList(
	ctx context.Context,
	request *v1.FilesystemListRequest,
) (*v1.FilesystemListResult, error) {
	if request == nil || !validFilesystemTarget(request.GetTarget()) ||
		request.GetLimit() > filesystemMaxPageEntries || !validFilesystemOpaque(request.GetCursor(), true) {
		return nil, invalidFilesystemRequest("invalid filesystem list request")
	}
	result, err := c.callFilesystem(ctx, &v1.FilesystemRequest{
		Operation: &v1.FilesystemRequest_List{List: request},
	})
	if err != nil {
		return nil, err
	}
	typed, ok := result.GetResult().(*v1.FilesystemResult_List)
	if !ok || typed == nil || !validFilesystemList(typed.List, request) {
		return nil, invalidFilesystemResult("invalid filesystem list result")
	}
	return typed.List, nil
}

// FilesystemRead returns one bounded range as uninterpreted bytes.
// Metadata revisions and SourceChanged do not establish immutable file contents.
func (c *Client) FilesystemRead(
	ctx context.Context,
	request *v1.FilesystemReadRequest,
) (*v1.FilesystemReadResult, error) {
	if !validFilesystemReadRequest(request) {
		return nil, invalidFilesystemRequest("invalid filesystem read request")
	}
	result, err := c.callFilesystem(ctx, &v1.FilesystemRequest{
		Operation: &v1.FilesystemRequest_Read{Read: request},
	})
	if err != nil {
		return nil, err
	}
	typed, ok := result.GetResult().(*v1.FilesystemResult_Read)
	if !ok || typed == nil || !validFilesystemRead(typed.Read, request) {
		return nil, invalidFilesystemResult("invalid filesystem read result")
	}
	return typed.Read, nil
}

// FilesystemClose releases a live directory continuation before idle expiry.
func (c *Client) FilesystemClose(ctx context.Context, request *v1.FilesystemCloseRequest) error {
	if request == nil || !validFilesystemRootRef(request.GetRoot()) ||
		!validFilesystemOpaque(request.GetCursor(), false) {
		return invalidFilesystemRequest("invalid filesystem close request")
	}
	result, err := c.callFilesystem(ctx, &v1.FilesystemRequest{
		Operation: &v1.FilesystemRequest_Close{Close: request},
	})
	if err != nil {
		return err
	}
	typed, ok := result.GetResult().(*v1.FilesystemResult_Close)
	if !ok || typed == nil || typed.Close == nil {
		return invalidFilesystemResult("invalid filesystem close result")
	}
	return nil
}

func (c *Client) callFilesystem(ctx context.Context, request *v1.FilesystemRequest) (*v1.FilesystemResult, error) {
	// An explicit new operation makes old brokers reject the request before they
	// can discard unknown selectors and perform a broader telemetry query.
	batch, err := c.Call(ctx, &v1.Request{
		Probe: "filesystem", Operation: v1.Operation_OPERATION_FILESYSTEM, Filesystem: request,
	})
	if err != nil {
		var status *Error
		if errors.As(err, &status) && status.Code == v1.Code_INVALID_ARGUMENT &&
			status.Message == unknownOperationMessage {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support filesystem operations"}
		}
		return nil, err
	}
	if batch == nil || batch.GetFilesystem() == nil || batch.GetFilesystemObservation() != nil ||
		len(batch.GetRecords()) != 0 || batch.GetNextCursor() != "" {
		return nil, invalidFilesystemResult("broker did not return a dedicated filesystem result")
	}
	result := batch.GetFilesystem()
	if result.GetResult() == nil || proto.Size(result) > filesystemMaxResultBytes {
		return nil, invalidFilesystemResult("filesystem result is missing or exceeds its byte limit")
	}
	return result, nil
}

func invalidFilesystemRequest(message string) error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}

func invalidFilesystemResult(message string) error {
	return &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: message}
}

func validFilesystemRoots(result *v1.FilesystemRootsResult) bool {
	if result == nil || len(result.GetRoots()) > filesystem.MaxRoots ||
		result.GetMaxPageEntries() == 0 || result.GetMaxPageEntries() > filesystemMaxPageEntries ||
		result.GetMaxReadBytes() == 0 || result.GetMaxReadBytes() > filesystemMaxReadBytes ||
		result.GetMaxCursors() == 0 || result.GetMaxCursors() > filesystemMaxCursors ||
		result.GetCursorIdleMs() == 0 || result.GetCursorIdleMs() > filesystemMaxCursorIdleMS ||
		result.GetMaxReconciliationEntries() > filesystemReconciliationMaxEntries ||
		result.GetMaxReconciliationStateBytes() > filesystemReconciliationMaxStateBytes ||
		(result.GetMaxReconciliationEntries() == 0) != (result.GetMaxReconciliationStateBytes() == 0) {
		return false
	}
	for index, root := range result.GetRoots() {
		if root == nil || !validFilesystemRootRef(root.GetReference()) ||
			!validFilesystemEncoding(root.GetNameEncoding()) || root.GetSource() == "" ||
			root.GetReconciliationSupported() && result.GetMaxReconciliationEntries() == 0 {
			return false
		}
		for _, previous := range result.GetRoots()[:index] {
			if previous.GetReference().GetId() == root.GetReference().GetId() {
				return false
			}
		}
	}
	return true
}

func validFilesystemRootRef(root *v1.FilesystemRootRef) bool {
	if root == nil || len(root.GetId()) == 0 || len(root.GetId()) > filesystemMaxRootIDBytes ||
		!validFilesystemOpaque(root.GetGeneration(), false) {
		return false
	}
	for index := range len(root.GetId()) {
		character := root.GetId()[index]
		letterOrDigit := character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9'
		if !letterOrDigit && (index == 0 || character != '.' && character != '_' && character != '-') {
			return false
		}
	}
	return true
}

func validFilesystemOpaque(value string, allowEmpty bool) bool {
	return (allowEmpty || value != "") && len(value) <= filesystemMaxOpaqueBytes &&
		utf8.ValidString(value) && strings.IndexByte(value, 0) < 0
}

func validFilesystemTarget(target *v1.FilesystemTarget) bool {
	if target == nil || !validFilesystemRootRef(target.GetRoot()) || target.GetPath() == nil {
		return false
	}
	path := target.GetPath()
	if !validFilesystemEncoding(path.GetEncoding()) || len(path.GetComponents()) > filesystemMaxPathComponents {
		return false
	}
	total := 0
	for _, component := range path.GetComponents() {
		if !validFilesystemComponent(path.GetEncoding(), component) {
			return false
		}
		total += len(component)
		if total > filesystemMaxPathBytes {
			return false
		}
	}
	return true
}

func validFilesystemEncoding(encoding v1.FilesystemNameEncoding) bool {
	switch encoding {
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES,
		v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE:
		return true
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED:
		return false
	}
	return false
}

func validFilesystemComponent(encoding v1.FilesystemNameEncoding, component []byte) bool {
	if len(component) == 0 || len(component) > filesystemMaxComponentBytes {
		return false
	}
	switch encoding {
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES:
		return string(component) != "." && string(component) != ".." &&
			bytes.IndexByte(component, 0) < 0 && bytes.IndexByte(component, '/') < 0
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE:
		return validFilesystemWindowsComponent(component)
	case v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_UNSPECIFIED:
		return false
	}
	return false
}

func validFilesystemWindowsComponent(component []byte) bool {
	if len(component)%filesystemUTF16UnitBytes != 0 {
		return false
	}
	last := binary.LittleEndian.Uint16(component[len(component)-filesystemUTF16UnitBytes:])
	if last == '.' || last == ' ' {
		return false
	}
	for offset := 0; offset < len(component); offset += filesystemUTF16UnitBytes {
		unit := binary.LittleEndian.Uint16(component[offset:])
		if unicode.IsControl(rune(unit)) {
			return false
		}
		switch unit {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			return false
		}
	}
	return !filesystemWindowsDeviceComponent(component)
}

func filesystemWindowsDeviceComponent(component []byte) bool {
	end := len(component)
	for offset := 0; offset < len(component); offset += filesystemUTF16UnitBytes {
		if binary.LittleEndian.Uint16(component[offset:]) == '.' {
			end = offset
			break
		}
	}
	for end >= filesystemUTF16UnitBytes && binary.LittleEndian.Uint16(component[end-filesystemUTF16UnitBytes:]) == ' ' {
		end -= filesystemUTF16UnitBytes
	}
	base := component[:end]
	switch len(base) {
	case len("CON") * filesystemUTF16UnitBytes:
		return filesystemWindowsASCIIEqual(base, "CON") || filesystemWindowsASCIIEqual(base, "PRN") ||
			filesystemWindowsASCIIEqual(base, "AUX") || filesystemWindowsASCIIEqual(base, "NUL")
	case len("COM1") * filesystemUTF16UnitBytes:
		prefix := base[:len("COM")*filesystemUTF16UnitBytes]
		last := binary.LittleEndian.Uint16(base[len(base)-filesystemUTF16UnitBytes:])
		deviceDigit := last >= '1' && last <= '9' || last == '¹' || last == '²' || last == '³'
		return (filesystemWindowsASCIIEqual(prefix, "COM") || filesystemWindowsASCIIEqual(prefix, "LPT")) && deviceDigit
	case len("CONIN$") * filesystemUTF16UnitBytes:
		return filesystemWindowsASCIIEqual(base, "CONIN$") || filesystemWindowsASCIIEqual(base, "CLOCK$")
	case len("CONOUT$") * filesystemUTF16UnitBytes:
		return filesystemWindowsASCIIEqual(base, "CONOUT$")
	default:
		return false
	}
}

func filesystemWindowsASCIIEqual(component []byte, expected string) bool {
	if len(component) != len(expected)*filesystemUTF16UnitBytes {
		return false
	}
	for index := range len(expected) {
		unit := binary.LittleEndian.Uint16(component[index*filesystemUTF16UnitBytes:])
		if unit >= 'a' && unit <= 'z' {
			unit -= 'a' - 'A'
		}
		if unit != uint16(expected[index]) {
			return false
		}
	}
	return true
}

func validFilesystemStat(entry *v1.FilesystemEntry, target *v1.FilesystemTarget) bool {
	if !validFilesystemEntry(entry, target.GetPath().GetEncoding(), true, true) ||
		entry.GetMetadataStatus() != v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE || !entry.GetAccessibleName() {
		return false
	}
	components := target.GetPath().GetComponents()
	if len(components) == 0 {
		return len(entry.GetName()) == 0 && entry.GetType() == v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	}
	return bytes.Equal(entry.GetName(), components[len(components)-1])
}

func validFilesystemList(result *v1.FilesystemListResult, request *v1.FilesystemListRequest) bool {
	if result == nil || !validFilesystemOpaque(result.GetNextCursor(), true) ||
		result.GetEndOfDirectory() != (result.GetNextCursor() == "") {
		return false
	}
	limit := request.GetLimit()
	if limit == 0 {
		limit = filesystemDefaultPageEntries
	}
	if len(result.GetEntries()) > int(limit) ||
		result.GetNextCursor() != "" && result.GetNextCursor() == request.GetCursor() {
		return false
	}
	for _, entry := range result.GetEntries() {
		if !validFilesystemEntry(
			entry,
			request.GetTarget().GetPath().GetEncoding(),
			request.GetIncludeMetadata(),
			false,
		) {
			return false
		}
	}
	return true
}

func validFilesystemEntry(
	entry *v1.FilesystemEntry,
	encoding v1.FilesystemNameEncoding,
	metadataRequested, allowRoot bool,
) bool {
	if entry == nil || !utf8.ValidString(entry.GetDisplayName()) || len(entry.GetName()) == 0 && !allowRoot {
		return false
	}
	if encoding == v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE &&
		len(entry.GetName())%filesystemUTF16UnitBytes != 0 {
		return false
	}
	if len(entry.GetName()) != 0 && (entry.GetDisplayName() == "" ||
		entry.GetAccessibleName() && !validFilesystemComponent(encoding, entry.GetName())) {
		return false
	}
	for _, character := range entry.GetDisplayName() {
		if unicode.IsControl(character) {
			return false
		}
	}
	switch entry.GetType() {
	case v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_UNSPECIFIED,
		v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
		v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY,
		v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK,
		v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER,
		v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REPARSE_POINT:
	default:
		return false
	}
	return validFilesystemEntryMetadata(entry, metadataRequested)
}

func validFilesystemEntryMetadata(entry *v1.FilesystemEntry, requested bool) bool {
	if !requested {
		return entry.GetMetadataStatus() == v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_UNSPECIFIED &&
			entry.GetMetadata() == nil
	}
	switch entry.GetMetadataStatus() {
	case v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE:
		return validFilesystemMetadata(entry.GetMetadata())
	case v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_PERMISSION_DENIED,
		v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_GONE,
		v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_UNSUPPORTED,
		v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_FAILED:
		return entry.GetMetadata() == nil
	case v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_UNSPECIFIED:
		return false
	}
	return false
}

func validFilesystemMetadata(metadata *v1.FilesystemMetadata) bool {
	if metadata == nil || len(metadata.GetIdentity()) == 0 ||
		len(metadata.GetRevision()) != filesystemMetadataRevisionBytes {
		return false
	}
	return metadata.GetModified().GetNanos() < filesystemNanosPerSecond &&
		metadata.GetChanged().GetNanos() < filesystemNanosPerSecond &&
		metadata.GetCreated().GetNanos() < filesystemNanosPerSecond
}

func validFilesystemReadRequest(request *v1.FilesystemReadRequest) bool {
	return request != nil && validFilesystemTarget(request.GetTarget()) && request.GetLength() > 0 &&
		request.GetLength() <= filesystemMaxReadBytes && request.GetOffset() <= math.MaxInt64 &&
		uint64(request.GetLength()) <= math.MaxInt64-request.GetOffset() &&
		(len(request.GetExpectedRevision()) == 0 || len(request.GetExpectedRevision()) == filesystemMetadataRevisionBytes)
}

func validFilesystemRead(result *v1.FilesystemReadResult, request *v1.FilesystemReadRequest) bool {
	if result == nil || result.GetOffset() != request.GetOffset() ||
		result.GetRequestedLength() != request.GetLength() ||
		len(result.GetData()) > int(request.GetLength()) ||
		len(result.GetData()) < int(request.GetLength()) && !result.GetEof() ||
		!validFilesystemMetadata(result.GetBefore()) ||
		!validFilesystemMetadata(result.GetAfter()) {
		return false
	}
	if len(request.GetExpectedRevision()) != 0 &&
		!bytes.Equal(request.GetExpectedRevision(), result.GetBefore().GetRevision()) {
		return false
	}
	return result.GetSourceChanged() || bytes.Equal(result.GetBefore().GetRevision(), result.GetAfter().GetRevision())
}
