//go:build windows

package filesystem

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"strings"
	"sync"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicfilesystem "github.com/omniviewdev/systems-broker/pkg/filesystem"
)

const (
	windowsNameEncoding              = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE
	windowsUTF16Bytes                = 2
	windowsNativeBatch               = 32
	windowsDirectoryBufferBytes      = 64 << 10
	windowsDirectoryAlignment        = 8
	windowsDirectoryHeaderBytes      = 88
	windowsDirectoryAttributesOffset = 56
	windowsDirectoryNameLengthOffset = 60
	windowsDirectoryTagOffset        = 68
	windowsBasicInfoBytes            = 40
	windowsStandardInfoBytes         = 24
	windowsIdentityBytes             = 24
	windowsAttributeTagBytes         = 8
	windowsModifiedTimeOffset        = 16
	windowsChangedTimeOffset         = 24
	windowsStandardSizeOffset        = 8
	windowsStandardLinksOffset       = 16
	windowsStandardDirectoryOffset   = 21
	windowsTicksPerSecond            = 10_000_000
	windowsNanosecondsPerTick        = 100
	windowsEpochSeconds              = 11_644_473_600
	windowsMetadataAccess            = windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
	windowsTraverseAccess            = windowsMetadataAccess | windows.FILE_TRAVERSE
	windowsListAccess                = windowsTraverseAccess | windows.FILE_LIST_DIRECTORY
	windowsReadAccess                = windowsMetadataAccess | windows.FILE_READ_DATA
	windowsShareAccess               = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	// NtCreateFile rejects FILE_OPEN_NO_RECALL together with FILE_DIRECTORY_FILE
	// (STATUS_INVALID_PARAMETER). Directory opens omit the latter and check the
	// held handle with windowsVerifyDirectory, so no open can recall data.
	windowsSafeOpenOptions = windows.FILE_OPEN_REPARSE_POINT | windows.FILE_OPEN_NO_RECALL |
		windows.FILE_SYNCHRONOUS_IO_NONALERT
	windowsUnavailableAttributes = windows.FILE_ATTRIBUTE_OFFLINE | windows.FILE_ATTRIBUTE_VIRTUAL |
		windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS
)

type windowsNativeRoot struct {
	mu     sync.RWMutex
	handle windows.Handle
}

type windowsNativeDirectory struct {
	mu       sync.Mutex
	handle   windows.Handle
	buffer   [windowsDirectoryBufferBytes + windowsDirectoryAlignment - 1]byte
	offset   int
	buffered bool
	started  bool
	ended    bool
}

func openNativeRoot(path string) (nativeRoot, error) {
	base, components, err := windowsRootLocation(path)
	if err != nil {
		return nil, err
	}
	name, err := windows.NewNTUnicodeString(base)
	if err != nil {
		return nil, err
	}
	handle, err := windowsCreateFile(0, name, windowsMetadataAccess, 0)
	if err != nil {
		return nil, err
	}
	if handle, err = windowsReopenDirectory(handle, windowsTraverseAccess); err != nil {
		return nil, err
	}
	for _, component := range components {
		next, openErr := windowsOpenDirectoryAt(handle, windowsRawName(component), windowsTraverseAccess)
		closeErr := windows.CloseHandle(handle)
		if openErr != nil {
			return nil, errors.Join(openErr, closeErr)
		}
		if closeErr != nil {
			return nil, errors.Join(closeErr, windows.CloseHandle(next))
		}
		handle = next
	}
	return &windowsNativeRoot{handle: handle}, nil
}

func (root *windowsNativeRoot) Capabilities() nativeCapabilities {
	return nativeCapabilities{
		encoding:      windowsNameEncoding,
		readSupported: true,
		readReason: "Experimental: native Windows filesystem runtime acceptance is pending. " +
			"Reads require regular disk handles without reparse, offline, virtual, or recall-on-data-access attributes. " +
			"FILE_OPEN_NO_RECALL is a filter instruction, not a guarantee against filter I/O or blocking.",
		source: "Windows NT handle-relative filesystem",
	}
}

func (root *windowsNativeRoot) Stat(components [][]byte) (*v1.FilesystemEntry, error) {
	if err := validateNativePath(windowsNameEncoding, components); err != nil {
		return nil, err
	}
	root.mu.RLock()
	defer root.mu.RUnlock()
	if root.handle == windows.InvalidHandle {
		return nil, os.ErrClosed
	}
	if len(components) == 0 {
		return windowsEntry(root.handle, nil)
	}
	handle, err := root.open(components, windowsMetadataAccess, 0)
	if err != nil {
		return nil, err
	}
	entry, statErr := windowsEntry(handle, components[len(components)-1])
	return entry, errors.Join(statErr, windows.CloseHandle(handle))
}

func (root *windowsNativeRoot) OpenDirectory(components [][]byte) (nativeDirectory, error) {
	if err := validateNativePath(windowsNameEncoding, components); err != nil {
		return nil, err
	}
	root.mu.RLock()
	defer root.mu.RUnlock()
	if root.handle == windows.InvalidHandle {
		return nil, os.ErrClosed
	}
	handle, err := root.open(components, windowsMetadataAccess, 0)
	if err != nil {
		return nil, err
	}
	if handle, err = windowsReopenDirectory(handle, windowsListAccess); err != nil {
		return nil, err
	}
	return &windowsNativeDirectory{handle: handle}, nil
}

func (root *windowsNativeRoot) OpenRegular(components [][]byte) (*os.File, *v1.FilesystemMetadata, error) {
	if err := validateNativePath(windowsNameEncoding, components); err != nil {
		return nil, nil, err
	}
	root.mu.RLock()
	defer root.mu.RUnlock()
	if root.handle == windows.InvalidHandle {
		return nil, nil, os.ErrClosed
	}
	if len(components) == 0 {
		return nil, nil, extension.Status(v1.Code_UNSUPPORTED, "filesystem root is not a regular file")
	}
	handle, err := root.open(components, windowsReadAccess, windows.FILE_NON_DIRECTORY_FILE|windows.FILE_RANDOM_ACCESS)
	if err != nil {
		return nil, nil, err
	}
	metadata, err := windowsRegularMetadata(handle)
	if err != nil {
		return nil, nil, errors.Join(err, windows.CloseHandle(handle))
	}
	// The service reads only this verified handle. It never reopens a pathname.
	file := os.NewFile(uintptr(handle), "filesystem content")
	if file == nil {
		return nil, nil, errors.Join(os.ErrInvalid, windows.CloseHandle(handle))
	}
	return file, metadata, nil
}

func (root *windowsNativeRoot) Close() error {
	root.mu.Lock()
	defer root.mu.Unlock()
	if root.handle == windows.InvalidHandle {
		return nil
	}
	handle := root.handle
	root.handle = windows.InvalidHandle
	return windows.CloseHandle(handle)
}

// open requires root.mu. Each intermediate object is a held, checked directory;
// the final open is exactly one native component, never an assembled pathname.
func (root *windowsNativeRoot) open(components [][]byte, access, options uint32) (windows.Handle, error) {
	parent := root.handle
	owned := false
	for index := 0; index+1 < len(components); index++ {
		next, err := windowsOpenDirectoryAt(parent, components[index], windowsTraverseAccess)
		if owned {
			closeErr := windows.CloseHandle(parent)
			if closeErr != nil {
				if err == nil {
					return windows.InvalidHandle, errors.Join(closeErr, windows.CloseHandle(next))
				}
				return windows.InvalidHandle, errors.Join(err, closeErr)
			}
		}
		if err != nil {
			return windows.InvalidHandle, err
		}
		parent, owned = next, true
	}
	// An empty NT name reopens the held root with independent enumeration state.
	var name []byte
	if len(components) != 0 {
		name = components[len(components)-1]
	}
	handle, err := windowsOpenAt(parent, name, access, options)
	if owned {
		if closeErr := windows.CloseHandle(parent); closeErr != nil {
			if err == nil {
				return windows.InvalidHandle, errors.Join(closeErr, windows.CloseHandle(handle))
			}
			return windows.InvalidHandle, errors.Join(err, closeErr)
		}
	}
	return handle, err
}

func (directory *windowsNativeDirectory) Next(maxEntries int) ([]*v1.FilesystemEntry, bool, error) {
	if maxEntries <= 0 || maxEntries > windowsNativeBatch {
		return nil, false, os.ErrInvalid
	}
	directory.mu.Lock()
	defer directory.mu.Unlock()
	if directory.handle == windows.InvalidHandle {
		return nil, false, os.ErrClosed
	}
	entries := make([]*v1.FilesystemEntry, 0, maxEntries)
	for len(entries) < maxEntries && !directory.ended {
		if !directory.buffered {
			if err := directory.refill(); err != nil {
				return nil, false, err
			}
			if directory.ended {
				break
			}
		}
		entry, next, err := windowsDirectoryEntry(directory.bytes(), directory.offset)
		if err != nil {
			return nil, false, err
		}
		directory.offset = next
		directory.buffered = next != 0
		if windowsDotName(entry.GetName()) {
			continue
		}
		entries = append(entries, entry)
	}
	return entries, directory.ended, nil
}

func (directory *windowsNativeDirectory) StatChild(name []byte) (*v1.FilesystemEntry, error) {
	if err := validateNativePath(windowsNameEncoding, [][]byte{name}); err != nil {
		return nil, err
	}
	directory.mu.Lock()
	defer directory.mu.Unlock()
	if directory.handle == windows.InvalidHandle {
		return nil, os.ErrClosed
	}
	handle, err := windowsOpenAt(directory.handle, name, windowsMetadataAccess, 0)
	if err != nil {
		return nil, err
	}
	entry, statErr := windowsEntry(handle, name)
	return entry, errors.Join(statErr, windows.CloseHandle(handle))
}

func (directory *windowsNativeDirectory) Close() error {
	directory.mu.Lock()
	defer directory.mu.Unlock()
	if directory.handle == windows.InvalidHandle {
		return nil
	}
	handle := directory.handle
	directory.handle = windows.InvalidHandle
	directory.buffered = false
	return windows.CloseHandle(handle)
}

func (directory *windowsNativeDirectory) bytes() []byte {
	// Align explicitly rather than depending on Go struct-field alignment.
	address := uintptr(unsafe.Pointer(&directory.buffer[0]))
	start := (windowsDirectoryAlignment - address%windowsDirectoryAlignment) % windowsDirectoryAlignment
	return directory.buffer[start : start+windowsDirectoryBufferBytes]
}

func (directory *windowsNativeDirectory) refill() error {
	class := uint32(windows.FileIdExtdDirectoryInfo)
	if !directory.started {
		class = windows.FileIdExtdDirectoryRestartInfo
	}
	buffer := directory.bytes()
	// This API returns no byte count. Clear stale data before validating its
	// offset-linked records against the fixed buffer supplied to the kernel.
	clear(buffer)
	err := windows.GetFileInformationByHandleEx(directory.handle, class, &buffer[0], windowsDirectoryBufferBytes)
	if errors.Is(err, windows.ERROR_NO_MORE_FILES) ||
		!directory.started && errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		// MS-FSA 2.1.5.6.3 permits NO_SUCH_FILE for an empty root scan.
		directory.ended = true
		return nil
	}
	if err != nil {
		return windowsInformationError(err)
	}
	directory.started = true
	directory.offset = 0
	directory.buffered = true
	return nil
}

// windowsDirectoryEntry decodes FILE_ID_EXTD_DIR_INFO without a Go ABI cast.
// FileName starts at byte 88; FileIndex is deliberately never used as a cursor.
// NextEntryOffset == 0 ends this native buffer, not the directory iteration.
// https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_id_extd_dir_info
func windowsDirectoryEntry(buffer []byte, offset int) (*v1.FilesystemEntry, int, error) {
	if offset < 0 || offset%windowsDirectoryAlignment != 0 ||
		offset > len(buffer)-windowsDirectoryHeaderBytes {
		return nil, 0, extension.Status(v1.Code_INTERNAL, "invalid native directory record offset")
	}
	record := buffer[offset:]
	next := int64(binary.LittleEndian.Uint32(record))
	nameLength := int64(binary.LittleEndian.Uint32(record[windowsDirectoryNameLengthOffset:]))
	minimum := windowsDirectoryHeaderBytes + nameLength
	if nameLength == 0 || nameLength%windowsUTF16Bytes != 0 || minimum > int64(len(record)) {
		return nil, 0, extension.Status(v1.Code_INTERNAL, "invalid native directory name length")
	}
	if next != 0 && (next%windowsDirectoryAlignment != 0 || next < minimum ||
		next > int64(len(record)-windowsDirectoryHeaderBytes)) {
		return nil, 0, extension.Status(v1.Code_INTERNAL, "invalid native directory next-record offset")
	}
	attributes := binary.LittleEndian.Uint32(record[windowsDirectoryAttributesOffset:])
	tag := binary.LittleEndian.Uint32(record[windowsDirectoryTagOffset:])
	entry := &v1.FilesystemEntry{
		Name: bytes.Clone(record[windowsDirectoryHeaderBytes:minimum]),
		Type: windowsEntryType(attributes, tag),
	}
	if next == 0 {
		return entry, 0, nil
	}
	return entry, offset + int(next), nil
}

func windowsDotName(name []byte) bool {
	return len(name) == windowsUTF16Bytes && name[0] == '.' && name[1] == 0 ||
		len(name) == windowsUTF16Bytes*2 && name[0] == '.' && name[1] == 0 && name[2] == '.' && name[3] == 0
}

// windowsRootLocation accepts absolute drive, UNC and volume-GUID directories.
// Arbitrary device, pipe, NT-object and drive-relative namespaces cannot select
// an initial object. Startup paths are authority, not request components: native
// dot components remain allowed, but every directory open still avoids reparsing.
func windowsRootLocation(path string) (string, []string, error) {
	if path == "" || len(path) > publicfilesystem.MaxRootPathBytes || !utf8.ValidString(path) ||
		strings.IndexByte(path, 0) >= 0 {
		return "", nil, os.ErrInvalid
	}
	path = strings.ReplaceAll(path, "/", `\`)
	extended := strings.HasPrefix(path, `\\?\`)
	if len(path) >= len(`\\?\UNC\`) && strings.EqualFold(path[:len(`\\?\UNC\`)], `\\?\UNC\`) {
		path = `\\` + path[len(`\\?\UNC\`):]
	} else if strings.HasPrefix(path, `\\?\`) {
		path = path[len(`\\?\`):]
	}
	base, tail, err := windowsRootBase(path, extended)
	if err != nil {
		return "", nil, err
	}
	if strings.Trim(tail, `\`) == "" {
		return base, nil, nil
	}
	parts := strings.Split(tail, `\`)
	components := parts[:0]
	for _, component := range parts {
		switch component {
		case "", ".":
			continue
		case "..":
			if len(components) != 0 {
				components = components[:len(components)-1]
			}
			continue
		}
		if strings.ContainsAny(component, `:<>"|?*`) {
			return "", nil, os.ErrInvalid
		}
		components = append(components, component)
	}
	if len(components) == 0 {
		return base, nil, nil
	}
	return base, components, nil
}

func windowsRootBase(path string, extended bool) (string, string, error) {
	const drivePrefixBytes = 3
	if len(path) >= drivePrefixBytes && path[1] == ':' && path[2] == '\\' &&
		(path[0] >= 'A' && path[0] <= 'Z' || path[0] >= 'a' && path[0] <= 'z') {
		return `\??\` + path[:drivePrefixBytes], path[drivePrefixBytes:], nil
	}
	const volumePrefix = "Volume"
	const volumeNameBytes = len(volumePrefix) + len("{00000000-0000-0000-0000-000000000000}")
	if extended && len(path) > volumeNameBytes && path[volumeNameBytes] == '\\' &&
		strings.EqualFold(path[:len(volumePrefix)], volumePrefix) {
		if path[len(volumePrefix)] != '{' || path[volumeNameBytes-1] != '}' {
			return "", "", os.ErrInvalid
		}
		if _, err := windows.GUIDFromString(path[len(volumePrefix):volumeNameBytes]); err != nil {
			return "", "", os.ErrInvalid
		}
		return `\??\` + path[:volumeNameBytes+1], path[volumeNameBytes+1:], nil
	}
	if !strings.HasPrefix(path, `\\`) {
		return "", "", os.ErrInvalid
	}
	parts := strings.SplitN(path[len(`\\`):], `\`, drivePrefixBytes)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" ||
		strings.ContainsAny(parts[0]+parts[1], `:<>"|?*`) ||
		parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." ||
		strings.EqualFold(parts[1], "pipe") || strings.EqualFold(parts[1], "IPC$") {
		return "", "", os.ErrInvalid
	}
	for _, part := range parts[:2] {
		if strings.TrimRight(part, " .") != part {
			return "", "", os.ErrInvalid
		}
	}
	tail := ""
	if len(parts) == drivePrefixBytes {
		tail = parts[2]
	}
	return `\??\UNC\` + parts[0] + `\` + parts[1] + `\`, tail, nil
}

func windowsRawName(name string) []byte {
	units, err := windows.UTF16FromString(name)
	if err != nil {
		return nil
	}
	raw := make([]byte, (len(units)-1)*windowsUTF16Bytes)
	for index, unit := range units[:len(units)-1] {
		binary.LittleEndian.PutUint16(raw[index*windowsUTF16Bytes:], unit)
	}
	return raw
}

func windowsOpenDirectoryAt(parent windows.Handle, name []byte, access uint32) (windows.Handle, error) {
	handle, err := windowsOpenAt(parent, name, windowsMetadataAccess, 0)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windowsReopenDirectory(handle, access)
}

// windowsReopenDirectory takes ownership of a handle opened with metadata
// access only, so that a plain file is never opened with data rights. It
// verifies a directory, then reopens the held object with an empty name and the
// needed access. The metadata handle is closed on every path.
func windowsReopenDirectory(metadata windows.Handle, access uint32) (windows.Handle, error) {
	if err := windowsVerifyDirectory(metadata); err != nil {
		return windows.InvalidHandle, errors.Join(err, windows.CloseHandle(metadata))
	}
	handle, err := windowsCreateFile(metadata, &windows.NTUnicodeString{}, access, 0)
	closeErr := windows.CloseHandle(metadata)
	if err != nil {
		return windows.InvalidHandle, errors.Join(err, closeErr)
	}
	if closeErr != nil {
		return windows.InvalidHandle, errors.Join(closeErr, windows.CloseHandle(handle))
	}
	return handle, nil
}

func windowsOpenAt(parent windows.Handle, rawName []byte, access, options uint32) (windows.Handle, error) {
	// Do not decode through runes or strings: unpaired UTF-16 surrogates are names.
	nameLength := len(rawName)
	if nameLength == 0 {
		return windowsCreateFile(parent, &windows.NTUnicodeString{}, access, options)
	}
	if nameLength%windowsUTF16Bytes != 0 || nameLength > math.MaxUint16-windowsUTF16Bytes {
		return windows.InvalidHandle, os.ErrInvalid
	}
	units := make([]uint16, nameLength/windowsUTF16Bytes)
	for index := range units {
		units[index] = binary.LittleEndian.Uint16(rawName[index*windowsUTF16Bytes:])
	}
	name := windows.NTUnicodeString{
		Length:        uint16(nameLength),
		MaximumLength: uint16(nameLength),
		Buffer:        &units[0],
	}
	return windowsCreateFile(parent, &name, access, options)
}

func windowsCreateFile(
	parent windows.Handle,
	name *windows.NTUnicodeString,
	access, options uint32,
) (windows.Handle, error) {
	attributes := windows.OBJECT_ATTRIBUTES{
		RootDirectory: parent,
		ObjectName:    name,
		// NTFS's per-directory case-sensitive flag overrides this ordinary
		// Windows lookup mode. Never case-fold the native component itself.
		Attributes: windows.OBJ_CASE_INSENSITIVE,
	}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	var status windows.IO_STATUS_BLOCK
	handle := windows.InvalidHandle
	// No backup intent or privilege adjustment: ordinary ACLs remain in force.
	err := windows.NtCreateFile(&handle, access, &attributes, &status, nil, 0,
		windowsShareAccess, windows.FILE_OPEN, windowsSafeOpenOptions|options, 0, 0)
	if err != nil {
		if handle != windows.InvalidHandle && handle != 0 {
			err = errors.Join(err, windows.CloseHandle(handle))
		}
		if native, ok := errors.AsType[windows.NTStatus](err); ok {
			return windows.InvalidHandle, native.Errno()
		}
		return windows.InvalidHandle, err
	}
	return handle, nil
}

func windowsVerifyDirectory(handle windows.Handle) error {
	attributes, _, err := windowsObjectAttributes(handle)
	if err != nil {
		return err
	}
	if attributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return extension.Status(v1.Code_UNSUPPORTED, "native object is not a directory")
	}
	return windowsVerifyOnline(attributes)
}

func windowsVerifyOnline(attributes uint32) error {
	// RECALL_ON_OPEN is meaningful only during enumeration; the same bit is EA
	// in handle attributes. Do not misclassify ordinary extended-attribute files.
	// Unmarked third-party filter behavior cannot be inferred from these flags.
	if attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return extension.Status(v1.Code_UNSUPPORTED, "reparse points cannot be traversed or read")
	}
	if attributes&windowsUnavailableAttributes != 0 {
		return extension.Status(v1.Code_UNSUPPORTED, "offline, virtual, or recall-required objects are not supported")
	}
	return nil
}

func windowsObjectAttributes(handle windows.Handle) (uint32, uint32, error) {
	kind, err := windows.GetFileType(handle)
	if err != nil {
		return 0, 0, err
	}
	if kind != windows.FILE_TYPE_DISK {
		return 0, 0, extension.Status(v1.Code_UNSUPPORTED, "native object is not a disk file")
	}
	buffer := windowsInformationBuffer(windowsAttributeTagBytes)
	if err = windows.GetFileInformationByHandleEx(handle, windows.FileAttributeTagInfo,
		&buffer[0], windowsAttributeTagBytes); err != nil {
		return 0, 0, windowsInformationError(err)
	}
	attributes := binary.LittleEndian.Uint32(buffer)
	if attributes&windows.FILE_ATTRIBUTE_DEVICE != 0 {
		return 0, 0, extension.Status(v1.Code_UNSUPPORTED, "native device objects are not supported")
	}
	return attributes, binary.LittleEndian.Uint32(buffer[windowsAttributeTagBytes/2:]), nil
}

func windowsEntry(handle windows.Handle, name []byte) (*v1.FilesystemEntry, error) {
	attributes, tag, err := windowsObjectAttributes(handle)
	if err != nil {
		return nil, err
	}
	metadata, err := windowsMetadata(handle, attributes)
	if err != nil {
		return nil, err
	}
	entry := &v1.FilesystemEntry{
		Name:           bytes.Clone(name),
		Type:           windowsEntryType(attributes, tag),
		Metadata:       metadata,
		MetadataStatus: v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE,
	}
	return entry, nil
}

func windowsEntryType(attributes, tag uint32) v1.FilesystemEntryType {
	switch {
	case attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
		if tag == windows.IO_REPARSE_TAG_SYMLINK {
			return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK
		}
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REPARSE_POINT
	case attributes&windows.FILE_ATTRIBUTE_DEVICE != 0:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER
	case attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	default:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE
	}
}

func nativeFileMetadata(file *os.File) (*v1.FilesystemMetadata, error) {
	connection, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	var metadata *v1.FilesystemMetadata
	var metadataErr error
	err = connection.Control(func(handle uintptr) {
		metadata, metadataErr = windowsRegularMetadata(windows.Handle(handle))
	})
	return metadata, errors.Join(err, metadataErr)
}

func windowsRegularMetadata(handle windows.Handle) (*v1.FilesystemMetadata, error) {
	attributes, _, err := windowsObjectAttributes(handle)
	if err != nil {
		return nil, err
	}
	if err = windowsVerifyOnline(attributes); err != nil {
		return nil, err
	}
	if attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "native object is not a regular file")
	}
	standard := windowsInformationBuffer(windowsStandardInfoBytes)
	if err = windows.GetFileInformationByHandleEx(handle, windows.FileStandardInfo,
		&standard[0], windowsStandardInfoBytes); err != nil {
		return nil, windowsInformationError(err)
	}
	if standard[windowsStandardDirectoryOffset] != 0 ||
		binary.LittleEndian.Uint64(standard[windowsStandardSizeOffset:]) > math.MaxInt64 {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "native object is not an ordinary disk file")
	}
	return windowsMetadataWithStandard(handle, attributes, standard)
}

func windowsMetadata(handle windows.Handle, attributes uint32) (*v1.FilesystemMetadata, error) {
	standard := windowsInformationBuffer(windowsStandardInfoBytes)
	available, err := windowsOptionalInformation(handle, windows.FileStandardInfo, standard)
	if err != nil {
		return nil, err
	}
	if !available {
		return windowsMetadataWithStandard(handle, attributes, nil)
	}
	return windowsMetadataWithStandard(handle, attributes, standard)
}

// Byte decoding follows FILE_BASIC_INFO, FILE_STANDARD_INFO and FILE_ID_INFO.
// Identity retains the complete 64-bit volume serial and 128-bit file ID. There
// is deliberately no fallback to GetFileInformationByHandle's truncated IDs.
// https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_id_info
func windowsMetadataWithStandard(
	handle windows.Handle,
	attributes uint32,
	standard []byte,
) (*v1.FilesystemMetadata, error) {
	metadata := &v1.FilesystemMetadata{}
	if standard != nil {
		links := uint64(binary.LittleEndian.Uint32(standard[windowsStandardLinksOffset:]))
		metadata.Links = &links
		size := binary.LittleEndian.Uint64(standard[windowsStandardSizeOffset:])
		if attributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) == 0 &&
			size <= math.MaxInt64 {
			metadata.Size = &size
		}
	}
	basic := windowsInformationBuffer(windowsBasicInfoBytes)
	available, err := windowsOptionalInformation(handle, windows.FileBasicInfo, basic)
	if err != nil {
		return nil, err
	}
	if available {
		metadata.Created = windowsTimestamp(binary.LittleEndian.Uint64(basic))
		metadata.Modified = windowsTimestamp(binary.LittleEndian.Uint64(basic[windowsModifiedTimeOffset:]))
		metadata.Changed = windowsTimestamp(binary.LittleEndian.Uint64(basic[windowsChangedTimeOffset:]))
	}
	identity := windowsInformationBuffer(windowsIdentityBytes)
	available, err = windowsOptionalInformation(handle, windows.FileIdInfo, identity)
	if err != nil {
		return nil, err
	}
	if available {
		metadata.Identity = identity
	}
	return metadata, nil
}

func windowsTimestamp(ticks uint64) *v1.FilesystemTimestamp {
	// Zero/negative native timestamp sentinels do not assert a birth in 1601.
	if ticks == 0 || ticks > math.MaxInt64 {
		return nil
	}
	return &v1.FilesystemTimestamp{
		Seconds: int64(ticks/windowsTicksPerSecond) - windowsEpochSeconds,
		Nanos:   uint32(ticks%windowsTicksPerSecond) * windowsNanosecondsPerTick,
	}
}

// windowsInformationBuffer returns length zeroed bytes at an 8-byte boundary.
// The I/O manager probes NtQueryInformationFile and NtSetInformationFile
// buffers for the alignment of their class (8 bytes for the LARGE_INTEGER
// fields of FILE_BASIC_INFO, FILE_STANDARD_INFO and FILE_ID_INFO) and fails a
// misaligned one with STATUS_DATATYPE_MISALIGNMENT, which Win32 reports as
// ERROR_NOACCESS. A Go byte array has an alignment of one, so these buffers
// are backed by uint64 words.
// https://learn.microsoft.com/en-us/windows-hardware/drivers/kernel/data-alignment
func windowsInformationBuffer(length int) []byte {
	const wordBytes = 8
	words := make([]uint64, (length+wordBytes-1)/wordBytes)
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(words))), length)
}

func windowsOptionalInformation(handle windows.Handle, class uint32, buffer []byte) (bool, error) {
	length := uint64(len(buffer))
	if length == 0 || length > math.MaxUint32 {
		return false, os.ErrInvalid
	}
	err := windows.GetFileInformationByHandleEx(handle, class, &buffer[0], uint32(length))
	if windowsUnsupportedInformation(err) {
		return false, nil
	}
	return err == nil, err
}

func windowsUnsupportedInformation(err error) bool {
	return errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.ERROR_INVALID_PARAMETER) ||
		errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_CALL_NOT_IMPLEMENTED)
}

func windowsInformationError(err error) error {
	if windowsUnsupportedInformation(err) {
		return extension.Status(v1.Code_UNSUPPORTED, "required native filesystem information is unavailable")
	}
	return err
}
