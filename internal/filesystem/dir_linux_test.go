//go:build linux

//nolint:testpackage // Native directory records and borrowed-descriptor lifetime need private backend access.
package filesystem

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestLinuxDirectoryEntryTypesWithoutMetadata(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	rawName := string([]byte{'f', 0xff, 0xfe, '\n'})
	writePOSIXFixture(t, filepath.Join(path, rawName), nil)
	writePOSIXFixture(t, filepath.Join(path, ".hidden"), nil)
	if err := os.Mkdir(filepath.Join(path, "directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing-target", filepath.Join(path, "symlink")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(path, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := openPOSIXFixture(t, path)
	directory, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, directory) })

	want := map[string]v1.FilesystemEntryType{
		rawName:     v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
		".hidden":   v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
		"directory": v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY,
		"symlink":   v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK,
		"fifo":      v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER,
	}
	entries := drainLinuxDirectoryFixture(t, directory, 2)
	if len(entries) != len(want) {
		t.Fatalf("wrong entry count: got=%d want=%d", len(entries), len(want))
	}
	for _, entry := range entries {
		name := string(entry.GetName())
		entryType, exists := want[name]
		if !exists || entry.GetType() != entryType || entry.GetMetadata() != nil {
			t.Fatalf("missing cheap native type, changed name, or eager metadata: %v", entry)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("missing directory entries: %v", want)
	}
}

func TestLinuxDirectoryContinuationAcrossNativeBatches(t *testing.T) {
	t.Parallel()

	const entryCount = 96
	path := t.TempDir()
	suffix := strings.Repeat("n", 200)
	want := make(map[string]struct{}, entryCount)
	// These records span several 8 KiB getdents64 reads, not just several result pages.
	for index := range entryCount {
		name := fmt.Sprintf("%03d-%s", index, suffix)
		writePOSIXFixture(t, filepath.Join(path, name), nil)
		want[name] = struct{}{}
	}

	root := openPOSIXFixture(t, path)
	first, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, first) })
	second, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, second) })

	const initialBatch = 3
	firstEntries, firstEnd, err := first.Next(initialBatch)
	if err != nil || firstEnd || len(firstEntries) != initialBatch {
		t.Fatalf("first cursor start: entries=%v end=%v err=%v", firstEntries, firstEnd, err)
	}
	secondEntries, secondEnd, err := second.Next(initialBatch)
	if err != nil || secondEnd || len(secondEntries) != initialBatch {
		t.Fatalf("second cursor start: entries=%v end=%v err=%v", secondEntries, secondEnd, err)
	}
	for index := range initialBatch {
		if !bytes.Equal(firstEntries[index].GetName(), secondEntries[index].GetName()) {
			t.Fatal("independent cursors share a native directory offset")
		}
	}

	firstEntries = append(firstEntries, drainLinuxDirectoryFixture(t, first, 7)...)
	secondEntries = append(secondEntries, drainLinuxDirectoryFixture(t, second, 11)...)
	assertLinuxDirectoryContinuation(t, firstEntries, secondEntries, want, entryCount)
}

func assertLinuxDirectoryContinuation(
	t *testing.T,
	firstEntries, secondEntries []*v1.FilesystemEntry,
	want map[string]struct{},
	entryCount int,
) {
	t.Helper()
	if len(firstEntries) != entryCount || len(secondEntries) != entryCount {
		t.Fatalf("continuation lost entries: first=%d second=%d want=%d",
			len(firstEntries), len(secondEntries), entryCount)
	}
	for index, entry := range firstEntries {
		name := string(entry.GetName())
		if _, exists := want[name]; !exists {
			t.Fatalf("duplicate, unexpected, or overwritten name at %d: %q", index, name)
		}
		delete(want, name)
		if entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE ||
			entry.GetMetadata() != nil {
			t.Fatalf("continuation lost cheap type or fetched metadata: %v", entry)
		}
		other := secondEntries[index]
		if !bytes.Equal(entry.GetName(), other.GetName()) || other.GetType() != entry.GetType() ||
			other.GetMetadata() != nil {
			t.Fatalf("native order or independent continuation changed at %d: first=%v second=%v",
				index, entry, other)
		}
	}
}

func TestLinuxDirectoryReaderEmptyEOFAndBorrowedFileLifetime(t *testing.T) {
	t.Parallel()

	file, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, file) })
	reader, err := newPOSIXDirectoryReader(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, reader) })

	for range 2 {
		entries, end, readErr := reader.Next(1)
		if readErr != nil || !end || len(entries) != 0 {
			t.Fatalf("empty directory did not retain EOF: entries=%v end=%v err=%v", entries, end, readErr)
		}
	}
	for range 2 {
		if closeErr := reader.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	if _, statErr := file.Stat(); statErr != nil {
		t.Fatalf("reader closed borrowed directory file: %v", statErr)
	}
	if _, _, readErr := reader.Next(1); !errors.Is(readErr, os.ErrClosed) {
		t.Fatalf("closed reader did not reject iteration: %v", readErr)
	}
}

func TestLinuxDirectoryRecordNativeTypes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		nativeType byte
		want       v1.FilesystemEntryType
	}{
		{"file", unix.DT_REG, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE},
		{"directory", unix.DT_DIR, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY},
		{"symlink", unix.DT_LNK, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK},
		{"fifo", unix.DT_FIFO, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER},
		{"socket", unix.DT_SOCK, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER},
		{"character-device", unix.DT_CHR, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER},
		{"block-device", unix.DT_BLK, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER},
		{"whiteout", unix.DT_WHT, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER},
		{"unknown", unix.DT_UNKNOWN, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_UNSPECIFIED},
		{"unrecognized", 0xff, v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_UNSPECIFIED},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			name := []byte{'n', 0xff, '\n'}
			data := linuxDirectoryRecordFixture(test.nativeType, name)
			record, err := parseLinuxDirectoryRecord(data)
			if err != nil || record.entryType != test.want || !bytes.Equal(record.name, name) ||
				record.length != len(data) {
				t.Fatalf("native record changed name or type: record=%+v err=%v", record, err)
			}
		})
	}
}

func TestLinuxDirectoryRecordRejectsMalformedInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{"short-header", func(data []byte) []byte { return data[:linuxDirentNameOffset] }},
		{"truncated-record", func(data []byte) []byte { return data[:len(data)-1] }},
		{"zero-length", func(data []byte) []byte {
			binary.NativeEndian.PutUint16(data[linuxDirentReclenOffset:linuxDirentTypeOffset], 0)
			return data
		}},
		{"short-length", func(data []byte) []byte {
			binary.NativeEndian.PutUint16(data[linuxDirentReclenOffset:linuxDirentTypeOffset], linuxDirentNameOffset-1)
			return data
		}},
		{"oversized-length", func(data []byte) []byte {
			binary.NativeEndian.PutUint16(data[linuxDirentReclenOffset:linuxDirentTypeOffset],
				uint16(len(data)+linuxDirentAlignment))
			return data
		}},
		{"unaligned-length", func(data []byte) []byte {
			binary.NativeEndian.PutUint16(data[linuxDirentReclenOffset:linuxDirentTypeOffset], uint16(len(data)-1))
			return data
		}},
		{"unterminated-name", func(data []byte) []byte {
			for index := linuxDirentNameOffset; index < len(data); index++ {
				data[index] = 'n'
			}
			return data
		}},
		{"empty-name", func(data []byte) []byte {
			data[linuxDirentNameOffset] = 0
			return data
		}},
		{"path-separator", func(data []byte) []byte {
			data[linuxDirentNameOffset] = '/'
			return data
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			data := test.mutate(linuxDirectoryRecordFixture(unix.DT_REG, []byte("name")))
			if record, err := parseLinuxDirectoryRecord(data); err == nil {
				t.Fatalf("malformed native record accepted: %+v", record)
			}
		})
	}
}

func drainLinuxDirectoryFixture(t *testing.T, directory nativeDirectory, maxEntries int) []*v1.FilesystemEntry {
	t.Helper()

	const maxPages = 256
	var entries []*v1.FilesystemEntry
	for range maxPages {
		batch, end, err := directory.Next(maxEntries)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) > maxEntries || len(batch) == 0 && !end {
			t.Fatalf("invalid directory progress: count=%d max=%d end=%v", len(batch), maxEntries, end)
		}
		entries = append(entries, batch...)
		if end {
			again, againEnd, againErr := directory.Next(maxEntries)
			if againErr != nil || !againEnd || len(again) != 0 {
				t.Fatalf("directory EOF was not retained: entries=%v end=%v err=%v", again, againEnd, againErr)
			}
			return entries
		}
	}

	t.Fatal("directory did not reach EOF within bounded fixture pages")
	return nil
}

func linuxDirectoryRecordFixture(nativeType byte, name []byte) []byte {
	length := (linuxDirentNameOffset + len(name) + 1 + linuxDirentAlignment - 1) &^ (linuxDirentAlignment - 1)
	data := make([]byte, length)
	binary.NativeEndian.PutUint16(data[linuxDirentReclenOffset:linuxDirentTypeOffset], uint16(length))
	data[linuxDirentTypeOffset] = nativeType
	copy(data[linuxDirentNameOffset:], name)

	return data
}
