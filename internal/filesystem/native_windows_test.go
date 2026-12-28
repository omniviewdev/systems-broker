//go:build windows

//nolint:testpackage // Exercise private native record decoding and held-handle containment.
package filesystem

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestWindowsDirectoryRecordPreservesNativeName(t *testing.T) {
	t.Parallel()
	name := []byte{'a', 0, 0, 0xd8, 'z', 0}
	buffer := windowsTestDirectoryRecord(name)
	binary.LittleEndian.PutUint32(buffer[4:], math.MaxUint32)
	entry, next, err := windowsDirectoryEntry(buffer, 0)
	if err != nil || next != 0 || !bytes.Equal(entry.GetName(), name) {
		t.Fatalf("lossless native record: entry=%v next=%d error=%v", entry, next, err)
	}
	if entry.GetMetadata() != nil ||
		entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE {
		t.Fatalf("native names-only record acquired extra metadata or wrong type: %v", entry)
	}
	buffer[windowsDirectoryHeaderBytes] = 'b'
	if !bytes.Equal(entry.GetName(), name) {
		t.Fatal("returned name aliases reusable native iterator buffer")
	}
}

func TestWindowsDirectoryRecordNextOffset(t *testing.T) {
	t.Parallel()
	const offset = windowsDirectoryAlignment
	const next = windowsDirectoryHeaderBytes + 2*windowsDirectoryAlignment
	firstName := windowsRawName("first")
	secondName := []byte{'x', 0, 0, 0xd8}
	second := windowsTestDirectoryRecord(secondName)
	buffer := make([]byte, offset+next+len(second))
	copy(buffer[offset:], windowsTestDirectoryRecord(firstName))
	binary.LittleEndian.PutUint32(buffer[offset:], next)
	copy(buffer[offset+next:], second)

	entry, nextOffset, err := windowsDirectoryEntry(buffer, offset)
	if err != nil || nextOffset != offset+next || !bytes.Equal(entry.GetName(), firstName) {
		t.Fatalf("linked native record: entry=%v next=%d error=%v", entry, nextOffset, err)
	}
	entry, nextOffset, err = windowsDirectoryEntry(buffer, nextOffset)
	if err != nil || nextOffset != 0 || !bytes.Equal(entry.GetName(), secondName) {
		t.Fatalf("final native record: entry=%v next=%d error=%v", entry, nextOffset, err)
	}
}

func TestWindowsDirectoryRecordRejectsMalformedOffsets(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		offset int
		mutate func([]byte)
	}{
		{name: "negative offset", offset: -1},
		{name: "unaligned offset", offset: 1},
		{name: "past buffer", offset: windowsDirectoryHeaderBytes * 2},
		{name: "empty name", mutate: func(buffer []byte) {
			binary.LittleEndian.PutUint32(buffer[windowsDirectoryNameLengthOffset:], 0)
		}},
		{name: "odd name bytes", mutate: func(buffer []byte) {
			binary.LittleEndian.PutUint32(buffer[windowsDirectoryNameLengthOffset:], 1)
		}},
		{name: "name exceeds buffer", mutate: func(buffer []byte) {
			binary.LittleEndian.PutUint32(buffer[windowsDirectoryNameLengthOffset:], math.MaxUint32-1)
		}},
		{name: "next record overlaps name", mutate: func(buffer []byte) {
			binary.LittleEndian.PutUint32(buffer, windowsDirectoryAlignment)
		}},
		{name: "next record unaligned", mutate: func(buffer []byte) {
			binary.LittleEndian.PutUint32(buffer, windowsDirectoryHeaderBytes+1)
		}},
		{name: "next record outside buffer", mutate: func(buffer []byte) {
			binary.LittleEndian.PutUint32(buffer, math.MaxUint32-(windowsDirectoryAlignment-1))
		}},
		{name: "next record header truncated", mutate: func(buffer []byte) {
			binary.LittleEndian.PutUint32(buffer, windowsDirectoryHeaderBytes+windowsDirectoryAlignment)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			buffer := windowsTestDirectoryRecord(windowsRawName("item"))
			if test.mutate != nil {
				test.mutate(buffer)
			}
			if _, _, err := windowsDirectoryEntry(buffer, test.offset); err == nil {
				t.Fatal("malformed native record accepted")
			}
		})
	}
}

func TestWindowsRootNamespaceValidation(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"", "C:relative", `\rooted`, `\\.\pipe\broker`, `\??\C:\root`,
		`\\?\GLOBALROOT\Device\NamedPipe\broker`, `\\server\pipe\broker`,
		`\\server\IPC$\broker`, `\\?\UNC\server\PIPE\broker`,
		`\\?\relative`, `C:\root\file:stream`, `\\?\Volume{not-a-guid}\root`,
		`\\server\pipe.\broker`, `\\server\IPC$ \broker`, `\\.\share\broker`,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			if _, _, err := windowsRootLocation(path); err == nil {
				t.Fatal("unsafe or nonabsolute startup namespace accepted")
			}
		})
	}
	for _, test := range []struct {
		path       string
		base       string
		components []string
	}{
		{path: `c:\MixedCase\leaf`, base: `\??\c:\`, components: []string{"MixedCase", "leaf"}},
		{path: `C:\`, base: `\??\C:\`},
		{path: `\\?\C:\MixedCase`, base: `\??\C:\`, components: []string{"MixedCase"}},
		{path: `C:\root\..\outside`, base: `\??\C:\`, components: []string{"outside"}},
		{path: `C:\root\.\leaf`, base: `\??\C:\`, components: []string{"root", "leaf"}},
		{path: `C:\root\..`, base: `\??\C:\`},
		{path: `C:\..\leaf`, base: `\??\C:\`, components: []string{"leaf"}},
		{
			path:       `\\?\Volume{01234567-89ab-cdef-0123-456789abcdef}\leaf`,
			base:       `\??\Volume{01234567-89ab-cdef-0123-456789abcdef}\`,
			components: []string{"leaf"},
		},
		{path: `\\server\share\leaf`, base: `\??\UNC\server\share\`, components: []string{"leaf"}},
		{path: `\\?\UNC\server\share\`, base: `\??\UNC\server\share\`},
	} {
		t.Run(test.path, func(t *testing.T) {
			t.Parallel()
			base, components, err := windowsRootLocation(test.path)
			if err != nil || base != test.base || !reflect.DeepEqual(components, test.components) {
				t.Fatalf("startup path changed: base=%q components=%q error=%v", base, components, err)
			}
		})
	}
}

func TestWindowsOpenAtRejectsMalformedNameLengths(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		length int
	}{
		{name: "odd", length: 1},
		{name: "near uint16 limit", length: math.MaxUint16 - 1},
		{name: "exceeds uint16", length: math.MaxUint16 + 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handle, err := windowsOpenAt(windows.InvalidHandle, make([]byte, test.length), windowsMetadataAccess, 0)
			if handle != windows.InvalidHandle || !errors.Is(err, os.ErrInvalid) {
				t.Fatalf("malformed native name length accepted: handle=%v error=%v", handle, err)
			}
		})
	}
}

func TestWindowsOptionalInformationRejectsEmptyBuffer(t *testing.T) {
	t.Parallel()
	available, err := windowsOptionalInformation(windows.InvalidHandle, windows.FileIdInfo, nil)
	if available || !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("empty native information buffer accepted: available=%t error=%v", available, err)
	}
}

func TestWindowsTimestampsKeepSecondsAndFractions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		ticks   uint64
		seconds int64
		nanos   uint32
	}{
		{name: "before unix epoch", ticks: windowsEpochSeconds*windowsTicksPerSecond - 1,
			seconds: -1, nanos: 999_999_900},
		{name: "unix epoch", ticks: windowsEpochSeconds * windowsTicksPerSecond},
		{name: "beyond UnixNano range", ticks: (windowsEpochSeconds+16_725_225_600)*windowsTicksPerSecond + 1_234_567,
			seconds: 16_725_225_600, nanos: 123_456_700},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stamp := windowsTimestamp(test.ticks)
			if stamp == nil || stamp.GetSeconds() != test.seconds || stamp.GetNanos() != test.nanos {
				t.Fatalf("timestamp lost range or precision: %v", stamp)
			}
		})
	}
	if windowsTimestamp(0) != nil || windowsTimestamp(math.MaxUint64) != nil {
		t.Fatal("unavailable native timestamps became asserted timestamps")
	}
}

func TestWindowsNativeLosslessPagesAndRead(t *testing.T) {
	t.Parallel()
	root := windowsTestRoot(t, t.TempDir())
	name := []byte{'x', 0, 0, 0xd8, 'y', 0}
	fixture := windowsTestCreateFile(t, root.handle, name, "native bytes")
	windowsTestCreateFile(t, root.handle, windowsRawName("second"), "second")
	windowsTestCreateFile(t, root.handle, windowsRawName("third"), "third")
	entry, err := root.Stat([][]byte{name})
	if err != nil || !bytes.Equal(entry.GetName(), name) {
		t.Fatalf("stat changed unpaired surrogate name: entry=%v error=%v", entry, err)
	}
	file, metadata, err := root.OpenRegular([][]byte{name})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	data := make([]byte, len("native bytes")+1)
	count, err := file.ReadAt(data, 0)
	if !errors.Is(err, io.EOF) || string(data[:count]) != "native bytes" {
		t.Fatalf("wrong held regular-file range: data=%q error=%v", data[:count], err)
	}
	identity := windowsInformationBuffer(windowsIdentityBytes)
	err = windows.GetFileInformationByHandleEx(windows.Handle(fixture.Fd()), windows.FileIdInfo,
		&identity[0], uint32(len(identity)))
	switch {
	case windowsUnsupportedInformation(err):
		if len(metadata.GetIdentity()) != 0 {
			t.Fatal("unavailable full-width identity was invented")
		}
	case err != nil || !bytes.Equal(metadata.GetIdentity(), identity):
		t.Fatalf("full 64-bit volume and 128-bit file ID not retained: metadata=%x native=%x error=%v",
			metadata.GetIdentity(), identity, err)
	}
	if metadata.UnixMode != nil || metadata.Uid != nil || metadata.Gid != nil {
		t.Fatal("Windows metadata invented POSIX ownership or permissions")
	}
	first, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	second, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	seen, ended := windowsTestDirectoryNames(t, first)
	if !ended || len(seen) != 3 || !seen[string(name)] {
		t.Fatalf("native iterator lost names or failed to reach native EOF: count=%d ended=%t", len(seen), ended)
	}
	entries, _, err := second.Next(1)
	if err != nil || len(entries) != 1 {
		t.Fatalf("independent iterator shared exhausted file position: entries=%v error=%v", entries, err)
	}
}

func windowsTestDirectoryNames(t *testing.T, directory nativeDirectory) (map[string]bool, bool) {
	t.Helper()
	seen := make(map[string]bool)
	ended := false
	for range 8 {
		entries, end, nextErr := directory.Next(1)
		if nextErr != nil || len(entries) > 1 {
			t.Fatalf("bounded native page: entries=%v error=%v", entries, nextErr)
		}
		for _, item := range entries {
			key := string(item.GetName())
			if seen[key] || item.GetMetadata() != nil {
				t.Fatal("native page repeated an entry or eagerly acquired metadata")
			}
			seen[key] = true
		}
		if end {
			ended = true
			break
		}
	}
	return seen, ended
}

func TestWindowsNativeMetadataTimesStayDistinct(t *testing.T) {
	t.Parallel()
	root := windowsTestRoot(t, t.TempDir())
	file := windowsTestCreateFile(t, root.handle, windowsRawName("times"), "content")
	basic := windowsInformationBuffer(windowsBasicInfoBytes)
	creation := uint64((windowsEpochSeconds+100)*windowsTicksPerSecond + 1_234_567)
	modified := uint64((windowsEpochSeconds+200)*windowsTicksPerSecond + 2_345_678)
	changed := uint64((windowsEpochSeconds+300)*windowsTicksPerSecond + 3_456_789)
	binary.LittleEndian.PutUint64(basic, creation)
	binary.LittleEndian.PutUint64(basic[16:], modified)
	binary.LittleEndian.PutUint64(basic[24:], changed)
	handle := windows.Handle(file.Fd())
	if err := windows.SetFileInformationByHandle(handle, windows.FileBasicInfo,
		&basic[0], uint32(len(basic))); err != nil {
		t.Fatal(err)
	}
	// Compare the actual native observation, including filesystem granularity.
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo,
		&basic[0], uint32(len(basic))); err != nil {
		t.Fatal(err)
	}
	metadata, err := nativeFileMetadata(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		stamp *v1.FilesystemTimestamp
		ticks uint64
	}{
		{name: "created", stamp: metadata.GetCreated(), ticks: binary.LittleEndian.Uint64(basic)},
		{name: "modified", stamp: metadata.GetModified(), ticks: binary.LittleEndian.Uint64(basic[16:])},
		{name: "changed", stamp: metadata.GetChanged(), ticks: binary.LittleEndian.Uint64(basic[24:])},
	} {
		if !reflect.DeepEqual(test.stamp, windowsTimestamp(test.ticks)) {
			t.Fatalf("%s time changed meaning or precision: %v", test.name, test.stamp)
		}
	}
}

func TestWindowsNativeHeldRootDoesNotRetarget(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	original := filepath.Join(parent, "granted")
	moved := filepath.Join(parent, "moved")
	if err := os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(original, "item"), []byte("held object"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := windowsTestRoot(t, original)
	directory, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = directory.Close() })
	if err = os.Rename(original, moved); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(original, "item"), []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, _, err := root.OpenRegular([][]byte{windowsRawName("item")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	buffer := make([]byte, len("held object"))
	if _, err = file.ReadAt(buffer, 0); err != nil || string(buffer) != "held object" {
		t.Fatalf("root followed replacement startup path: data=%q error=%v", buffer, err)
	}
	if err = root.Close(); err != nil {
		t.Fatal(err)
	}
	entry, err := directory.StatChild(windowsRawName("item"))
	if err != nil || entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE {
		t.Fatalf("retained directory lost its own held parent: entry=%v error=%v", entry, err)
	}
}

func TestWindowsNativeReparseDoesNotEscape(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(inside, "link")); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) || errors.Is(err, os.ErrPermission) {
			t.Skipf("native symlink fixture needs developer mode or symlink privilege: %v", err)
		}
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(inside, "filelink")); err != nil {
		t.Fatal(err)
	}
	root := windowsTestRoot(t, inside)
	link := [][]byte{windowsRawName("link")}
	entry, err := root.Stat(link)
	if err != nil || entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK {
		t.Fatalf("final symlink stat did not inspect link object: entry=%v error=%v", entry, err)
	}
	if file, _, openErr := root.OpenRegular([][]byte{windowsRawName("filelink")}); openErr == nil {
		_ = file.Close()
		t.Fatal("content read followed final file reparse point")
	}
	if directory, openErr := root.OpenDirectory(link); openErr == nil {
		_ = directory.Close()
		t.Fatal("directory reparse point traversed")
	}
	escape := [][]byte{windowsRawName("link"), windowsRawName("secret")}
	if file, _, openErr := root.OpenRegular(escape); openErr == nil {
		_ = file.Close()
		t.Fatal("content read escaped through intermediate reparse point")
	}
	if _, statErr := root.Stat(escape); statErr == nil {
		t.Fatal("metadata stat escaped through intermediate reparse point")
	}
	if granted, openErr := openNativeRoot(filepath.Join(inside, "link")); openErr == nil {
		_ = granted.Close()
		t.Fatal("startup root traversed final reparse point")
	}
}

func TestWindowsNativeCaseSensitiveDirectory(t *testing.T) {
	t.Parallel()
	root := windowsTestRoot(t, t.TempDir())
	// NT has no "." component: an empty name reopens the held directory itself.
	handle, err := windowsOpenAt(root.handle, nil, windowsListAccess|windows.FILE_WRITE_ATTRIBUTES, 0)
	if err != nil {
		t.Fatal(err)
	}
	// FILE_CASE_SENSITIVE_INFORMATION is a ULONG: the buffer needs 4-byte alignment.
	flags := windowsInformationBuffer(4)
	binary.LittleEndian.PutUint32(flags, windows.FILE_CS_FLAG_CASE_SENSITIVE_DIR)
	err = windows.SetFileInformationByHandle(handle, windows.FileCaseSensitiveInfo, &flags[0], uint32(len(flags)))
	closeErr := windows.CloseHandle(handle)
	if windowsUnsupportedInformation(err) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Skipf("filesystem cannot create native case-sensitive fixture: %v", err)
	}
	if err = errors.Join(err, closeErr); err != nil {
		t.Fatal(err)
	}
	windowsTestCreateFile(t, root.handle, windowsRawName("Case"), "upper")
	windowsTestCreateFile(t, root.handle, windowsRawName("case"), "lower")
	for _, test := range []struct {
		name    string
		content string
	}{
		{name: "Case", content: "upper"},
		{name: "case", content: "lower"},
	} {
		file, _, openErr := root.OpenRegular([][]byte{windowsRawName(test.name)})
		if openErr != nil {
			t.Fatal(openErr)
		}
		buffer := make([]byte, len(test.content))
		_, readErr := file.ReadAt(buffer, 0)
		if err = errors.Join(readErr, file.Close()); err != nil || string(buffer) != test.content {
			t.Fatalf("native case distinction collapsed: name=%q data=%q error=%v", test.name, buffer, err)
		}
	}
	if _, err = root.Stat([][]byte{windowsRawName("CASE")}); err == nil {
		t.Fatal("case-sensitive directory lookup folded native name")
	}
}

func TestWindowsNativeOfflineReadRejected(t *testing.T) {
	t.Parallel()
	path := t.TempDir()
	name := "offline"
	fullPath := filepath.Join(path, name)
	if err := os.WriteFile(fullPath, []byte("local fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	pointer, err := windows.UTF16PtrFromString(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetFileAttributes(pointer, windows.FILE_ATTRIBUTE_OFFLINE); err != nil {
		t.Fatal(err)
	}
	root := windowsTestRoot(t, path)
	if file, _, openErr := root.OpenRegular([][]byte{windowsRawName(name)}); openErr == nil {
		_ = file.Close()
		t.Fatal("offline disk file admitted for content read")
	}
	if _, err = root.Stat([][]byte{windowsRawName(name)}); err != nil {
		t.Fatalf("offline restriction incorrectly hid metadata: %v", err)
	}
}

func windowsTestDirectoryRecord(name []byte) []byte {
	buffer := make([]byte, windowsDirectoryHeaderBytes+len(name))
	binary.LittleEndian.PutUint32(buffer[windowsDirectoryNameLengthOffset:], uint32(len(name)))
	copy(buffer[windowsDirectoryHeaderBytes:], name)
	return buffer
}

func windowsTestRoot(t *testing.T, path string) *windowsNativeRoot {
	t.Helper()
	native, err := openNativeRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, ok := native.(*windowsNativeRoot)
	if !ok {
		_ = native.Close()
		t.Fatal("unexpected native backend")
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func windowsTestCreateFile(t *testing.T, parent windows.Handle, rawName []byte, contents string) *os.File {
	t.Helper()
	units := make([]uint16, len(rawName)/windowsUTF16Bytes)
	for index := range units {
		units[index] = binary.LittleEndian.Uint16(rawName[index*windowsUTF16Bytes:])
	}
	name := windows.NTUnicodeString{
		Length: uint16(len(rawName)), MaximumLength: uint16(len(rawName)), Buffer: &units[0],
	}
	attributes := windows.OBJECT_ATTRIBUTES{
		RootDirectory: parent, ObjectName: &name, Attributes: windows.OBJ_CASE_INSENSITIVE,
	}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	var status windows.IO_STATUS_BLOCK
	var handle windows.Handle
	err := windows.NtCreateFile(
		&handle,
		windows.FILE_WRITE_DATA|windows.FILE_READ_ATTRIBUTES|windows.FILE_WRITE_ATTRIBUTES|windows.DELETE|windows.SYNCHRONIZE,
		&attributes,
		&status,
		nil,
		windows.FILE_ATTRIBUTE_NORMAL,
		windowsShareAccess,
		windows.FILE_CREATE,
		windowsSafeOpenOptions|windows.FILE_NON_DIRECTORY_FILE,
		0,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(handle), "native test fixture")
	if file == nil {
		_ = windows.CloseHandle(handle)
		t.Fatal("native fixture handle rejected")
	}
	t.Cleanup(func() {
		// Delete through the held handle, without converting an unpaired surrogate.
		disposition := [1]byte{1}
		deleteErr := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo,
			&disposition[0], uint32(len(disposition)))
		if cleanupErr := errors.Join(deleteErr, file.Close()); cleanupErr != nil {
			t.Errorf("native fixture cleanup failed: %v", cleanupErr)
		}
	})
	if _, err = file.WriteString(contents); err != nil {
		t.Fatal(err)
	}
	return file
}
