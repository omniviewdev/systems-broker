//go:build darwin

//nolint:testpackage // Native directory streams and record validation require private backend access.
package filesystem

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestDarwinDirectoryTypesWithoutMetadata(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	fileName := "file\nλ"
	writePOSIXFixture(t, filepath.Join(path, fileName), []byte("content"))
	if err := os.Mkdir(filepath.Join(path, "directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-target", filepath.Join(path, "symlink")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(path, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}

	want := map[string]v1.FilesystemEntryType{
		fileName:    v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
		"directory": v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY,
		"symlink":   v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK,
		"fifo":      v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER,
	}
	root := openPOSIXFixture(t, path)
	directory, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, directory) })

	entries := readDarwinDirectoryFixture(t, directory, len(want), []int{1})
	for _, entry := range entries {
		name := string(entry.GetName())
		entryType, exists := want[name]
		if !exists || entry.GetType() != entryType {
			t.Fatalf("native entry lost name or cheap type: %v", entry)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("native entries missing: %v", want)
	}
}

func TestDarwinDirectoryContinuesAcrossBatches(t *testing.T) {
	t.Parallel()

	const entryCount = nativeUnixMaxBatch*8 + 1
	path := t.TempDir()
	prefix := strings.Repeat("x", 192)
	want := make(map[string]struct{}, entryCount)
	for index := range entryCount {
		name := fmt.Sprintf("%s-%03d", prefix, index)
		writePOSIXFixture(t, filepath.Join(path, name), nil)
		want[name] = struct{}{}
	}

	root := openPOSIXFixture(t, path)
	directory, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, directory) })

	// Long names cross libc's directory buffer as well as application pages.
	entries := readDarwinDirectoryFixture(t, directory, entryCount, []int{1, 7, nativeUnixMaxBatch})
	for _, entry := range entries {
		name := string(entry.GetName())
		if _, exists := want[name]; !exists ||
			entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE {
			t.Fatalf("continued entry changed name or type: %v", entry)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("continuation omitted %d entries", len(want))
	}
}

func TestDarwinDirectoryReadersHaveIndependentOffsets(t *testing.T) {
	t.Parallel()

	const entryCount = 7
	const firstBatch = 2
	path := t.TempDir()
	for index := range entryCount {
		writePOSIXFixture(t, filepath.Join(path, fmt.Sprintf("entry-%d", index)), nil)
	}
	root := openPOSIXFixture(t, path)
	first, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, first) })
	firstEntries, end, err := first.Next(firstBatch)
	if err != nil || end || len(firstEntries) != firstBatch {
		t.Fatalf("first cursor did not advance: entries=%v end=%v err=%v", firstEntries, end, err)
	}

	// Open the second cursor only after advancing the first one.
	second, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, second) })
	secondEntries, end, err := second.Next(firstBatch)
	if err != nil || end || len(secondEntries) != firstBatch {
		t.Fatalf("second cursor did not start independently: entries=%v end=%v err=%v", secondEntries, end, err)
	}

	firstEntries = append(firstEntries, readDarwinDirectoryFixture(t, first, entryCount-firstBatch, []int{1})...)
	secondEntries = append(secondEntries, readDarwinDirectoryFixture(t, second, entryCount-firstBatch, []int{3})...)
	if !slices.EqualFunc(firstEntries, secondEntries, func(left, right *v1.FilesystemEntry) bool {
		return bytes.Equal(left.GetName(), right.GetName()) && left.GetType() == right.GetType()
	}) {
		t.Fatalf("cursor offsets interfered: first=%v second=%v", firstEntries, secondEntries)
	}
}

func TestDarwinDirectoryReaderClosureOwnership(t *testing.T) {
	t.Parallel()
	path := t.TempDir()
	writePOSIXFixture(t, filepath.Join(path, "child"), nil)
	caller, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if caller != nil {
			closePOSIXFixture(t, caller)
		}
	})

	reader := openDarwinDirectoryReaderFixture(t, caller)
	ownedFD := darwinDirectoryDescriptorFixture(t, reader)
	if ownedFD == caller.Fd() {
		t.Fatal("native stream took caller's descriptor instead of a duplicate")
	}
	var identity unix.Stat_t
	if err = unix.Fstat(int(ownedFD), &identity); err != nil {
		t.Fatal(err)
	}
	if err = reader.Close(); err != nil {
		t.Fatal(err)
	}
	assertDarwinDescriptorReleased(t, ownedFD, &identity)
	if _, err = caller.Stat(); err != nil {
		t.Fatalf("reader closed caller's file: %v", err)
	}
	if err = reader.Close(); err != nil {
		t.Fatalf("second reader close failed: %v", err)
	}
	if _, _, err = reader.Next(1); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closed reader remained usable: %v", err)
	}

	closePOSIXFixture(t, caller)
	caller, err = os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	reader = openDarwinDirectoryReaderFixture(t, caller)
	if err = caller.Close(); err != nil {
		t.Fatal(err)
	}
	caller = nil
	entries := readDarwinDirectoryFixture(t, reader, 1, []int{1})
	if string(entries[0].GetName()) != "child" {
		t.Fatalf("caller close changed native stream: %v", entries)
	}
}

func TestDarwinDirectoryReaderConstructorKeepsCallerOnFailure(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "file")
	writePOSIXFixture(t, path, nil)
	caller, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, caller) })

	reader, err := newDarwinDirectoryReaderFixture(t, caller)
	if reader != nil {
		closePOSIXFixture(t, reader)
		t.Fatal("constructor accepted a regular file")
	}
	if err == nil {
		t.Fatal("constructor omitted native directory failure")
	}
	if _, err = caller.Stat(); err != nil {
		t.Fatalf("failed constructor closed caller's file: %v", err)
	}
}

func TestDarwinDirectoryEntryKeepsUnknownTypeAndRawBytes(t *testing.T) {
	t.Parallel()

	// A zero inode must not suppress an otherwise valid native name.
	native := unix.Dirent{
		Reclen: uint16(darwinDirentBytes),
		Namlen: 3,
		Type:   unix.DT_UNKNOWN,
		Name:   [1024]int8{'x', -1, '\n'},
	}
	entry, present, err := darwinDirectoryEntry(&native)
	if err != nil || !present {
		t.Fatalf("valid native directory entry omitted: %v", err)
	}
	native.Name[0] = 'y'
	if !bytes.Equal(entry.GetName(), []byte{'x', 0xff, '\n'}) || entry.GetMetadata() != nil ||
		entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_UNSPECIFIED {
		t.Fatalf("unknown native entry was changed, omitted, or eagerly resolved: %v", entry)
	}
}

func TestDarwinDirectoryEntryRejectsMalformedRecords(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(*unix.Dirent)
	}{
		{"empty name", func(entry *unix.Dirent) { entry.Namlen = 0 }},
		{"oversized name", func(entry *unix.Dirent) { entry.Namlen = uint16(len(entry.Name)) }},
		{"short header", func(entry *unix.Dirent) { entry.Reclen = uint16(darwinDirentNameOffset) }},
		{"record cuts name", func(entry *unix.Dirent) { entry.Reclen = uint16(darwinDirentNameOffset + 1) }},
		{"oversized record", func(entry *unix.Dirent) { entry.Reclen = uint16(darwinDirentBytes + 1) }},
		{"missing terminator", func(entry *unix.Dirent) { entry.Name[1] = 'y' }},
		{"embedded NUL", func(entry *unix.Dirent) {
			entry.Namlen = 3
			entry.Name[2] = 'y'
		}},
		{"slash", func(entry *unix.Dirent) { entry.Name[0] = '/' }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			native := unix.Dirent{Reclen: uint16(darwinDirentBytes), Namlen: 1, Name: [1024]int8{'x'}}
			test.change(&native)
			if entry, present, err := darwinDirectoryEntry(&native); err == nil || entry != nil || present {
				t.Fatalf("malformed native record accepted: entry=%v err=%v", entry, err)
			}
		})
	}
}

func TestDarwinDirectoryEntrySuppressesOnlyDotNames(t *testing.T) {
	t.Parallel()

	for _, native := range []unix.Dirent{
		{Reclen: uint16(darwinDirentBytes), Namlen: 1, Name: [1024]int8{'.'}},
		{Reclen: uint16(darwinDirentBytes), Namlen: 2, Name: [1024]int8{'.', '.'}},
	} {
		if entry, present, err := darwinDirectoryEntry(&native); err != nil || entry != nil || present {
			t.Fatalf("dot entry not suppressed: entry=%v err=%v", entry, err)
		}
	}
	for _, nativeType := range []uint8{unix.DT_FIFO, unix.DT_CHR, unix.DT_BLK, unix.DT_SOCK, unix.DT_WHT} {
		native := unix.Dirent{Reclen: uint16(darwinDirentBytes), Namlen: 1, Type: nativeType, Name: [1024]int8{'.'}}
		native.Name[0] = 'x'
		entry, present, err := darwinDirectoryEntry(&native)
		if err != nil || !present || entry == nil ||
			entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER {
			t.Fatalf("native special type %d omitted: entry=%v err=%v", nativeType, entry, err)
		}
	}
}

func readDarwinDirectoryFixture(
	t *testing.T,
	reader posixDirectoryReader,
	expectedCount int,
	batches []int,
) []*v1.FilesystemEntry {
	t.Helper()

	entries := make([]*v1.FilesystemEntry, 0, expectedCount)
	seen := make(map[string]struct{}, expectedCount)
	for call := 0; call <= expectedCount; call++ {
		maxEntries := batches[call%len(batches)]
		batch, end, err := reader.Next(maxEntries)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) > maxEntries || len(entries)+len(batch) > expectedCount {
			t.Fatalf(
				"native batch exceeded bound: batch=%d max=%d total=%d",
				len(batch),
				maxEntries,
				len(entries)+len(batch),
			)
		}
		for _, entry := range batch {
			rememberDarwinDirectoryEntry(t, entry, seen)
		}
		entries = append(entries, batch...)
		if end {
			if len(entries) != expectedCount {
				t.Fatalf("native EOF omitted entries: got=%d want=%d", len(entries), expectedCount)
			}
			batch, end, err = reader.Next(1)
			if err != nil || !end || len(batch) != 0 {
				t.Fatalf("native EOF was not stable: entries=%v end=%v err=%v", batch, end, err)
			}
			return entries
		}
	}

	t.Fatal("native directory never reached EOF")
	return nil
}

func openDarwinDirectoryReaderFixture(t *testing.T, caller *os.File) *darwinDirectoryReader {
	t.Helper()

	reader, err := newDarwinDirectoryReaderFixture(t, caller)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, reader) })
	native, ok := reader.(*darwinDirectoryReader)
	if !ok {
		t.Fatalf("unexpected native directory reader %T", reader)
	}
	return native
}

func darwinDirectoryDescriptorFixture(t *testing.T, reader *darwinDirectoryReader) uintptr {
	t.Helper()

	address, err := purego.Dlsym(purego.RTLD_DEFAULT, "dirfd")
	if err != nil {
		t.Fatal(err)
	}
	var dirfd func(uintptr) int32
	purego.RegisterFunc(&dirfd, address)
	fd := dirfd(reader.directory)
	if fd < 0 {
		t.Fatalf("native directory has no owned descriptor: %d", fd)
	}
	return uintptr(fd)
}

func newDarwinDirectoryReaderFixture(t *testing.T, caller *os.File) (posixDirectoryReader, error) {
	t.Helper()
	api, err := loadDarwinDirectoryAPI()
	if err != nil {
		t.Fatal(err)
	}
	return newPOSIXDirectoryReader(api, caller)
}

func rememberDarwinDirectoryEntry(t *testing.T, entry *v1.FilesystemEntry, seen map[string]struct{}) {
	t.Helper()
	name := string(entry.GetName())
	if entry == nil || name == "." || name == ".." || entry.GetMetadata() != nil {
		t.Fatalf("native batch returned dot, nil, or eager metadata: %v", entry)
	}
	if _, exists := seen[name]; exists {
		t.Fatalf("native continuation repeated %q", name)
	}
	seen[name] = struct{}{}
}

func assertDarwinDescriptorReleased(t *testing.T, descriptor uintptr, held *unix.Stat_t) {
	t.Helper()
	var current unix.Stat_t
	err := unix.Fstat(int(descriptor), &current)
	switch {
	case errors.Is(err, unix.EBADF):
		return
	case err != nil:
		t.Fatal(err)
	case current.Dev == held.Dev && current.Ino == held.Ino:
		t.Fatal("closedir retained its owned directory descriptor")
	}
}
