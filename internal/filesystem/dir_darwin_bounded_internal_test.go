//go:build darwin

package filesystem

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestDarwinDirectoryBoundedChargesSkippedRecordsAndRetries(t *testing.T) {
	t.Parallel()

	calls := 0
	names := []string{".", "..", "child"}
	reader := newDarwinBoundedReader(t, func(entry *unix.Dirent, result *uintptr) uint32 {
		calls++
		if calls == 1 {
			return uint32(unix.EINTR)
		}
		if calls <= len(names)+1 {
			setDarwinBoundedEntry(entry, result, names[calls-2])
		}
		return 0
	})
	work := newDarwinBoundedWork(16, 16)
	entries, end, err := reader.NextBounded(t.Context(), 1, work)
	if err != nil || end || len(entries) != 1 || string(entries[0].GetName()) != "child" {
		t.Fatalf("bounded batch = %v, %v, %v", entries, end, err)
	}
	if calls != 4 || work.nativeCalls != 4 || work.records != 3 || work.inspections != 0 {
		t.Fatalf("skipped records or retry escaped accounting: calls=%d work=%+v", calls, work)
	}
	for range 2 {
		entries, end, err = reader.NextBounded(t.Context(), 1, work)
		if err != nil || !end || len(entries) != 0 {
			t.Fatalf("bounded end = %v, %v, %v", entries, end, err)
		}
	}
	if calls != 5 || work.nativeCalls != 5 || work.records != 3 {
		t.Fatalf("EOF accounting changed: calls=%d work=%+v", calls, work)
	}
}

func TestDarwinDirectoryBoundedSharesLegacyParserAndCursor(t *testing.T) {
	t.Parallel()

	calls := 0
	names := []string{".", "..", "first", string([]byte{'x', 0xff, '\n'})}
	reader := newDarwinBoundedReader(t, func(entry *unix.Dirent, result *uintptr) uint32 {
		calls++
		if calls <= len(names) {
			setDarwinBoundedEntry(entry, result, names[calls-1])
		}
		return 0
	})
	if entries, end, err := reader.Next(0); err != nil || end || len(entries) != 0 || calls != 0 {
		t.Fatalf("legacy zero-sized batch changed: %v, %v, %v, calls=%d", entries, end, err, calls)
	}
	entries, end, err := reader.Next(1)
	if err != nil || end || len(entries) != 1 || string(entries[0].GetName()) != "first" {
		t.Fatalf("legacy batch = %v, %v, %v", entries, end, err)
	}
	work := newDarwinBoundedWork(16, 16)
	entries, end, err = reader.NextBounded(t.Context(), 1, work)
	if err != nil || end || len(entries) != 1 || !bytes.Equal(entries[0].GetName(), []byte(names[3])) ||
		entries[0].GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE ||
		entries[0].GetMetadata() != nil {
		t.Fatalf("bounded parser changed native name or projection: %v, %v, %v", entries, end, err)
	}
	reader.entry.Name[0] = 'y'
	if !bytes.Equal(entries[0].GetName(), []byte(names[3])) || work.records != 1 || work.nativeCalls != 1 {
		t.Fatalf("bounded output borrowed native storage or counted legacy work: %v, work=%+v", entries, work)
	}
	if entries, end, err = reader.Next(1); err != nil || !end || len(entries) != 0 || calls != 5 {
		t.Fatalf("legacy EOF after bounded batch = %v, %v, %v, calls=%d", entries, end, err, calls)
	}
}

func TestDarwinDirectoryBoundedRecordLimitStopsSkippedEntries(t *testing.T) {
	t.Parallel()

	calls := 0
	reader := newDarwinBoundedReader(t, func(entry *unix.Dirent, result *uintptr) uint32 {
		calls++
		setDarwinBoundedEntry(entry, result, ".")
		return 0
	})
	work := newDarwinBoundedWork(2, 16)
	entries, end, err := reader.NextBounded(t.Context(), 1, work)
	if err == nil || end || entries != nil || work.records != 2 || calls != 3 || work.nativeCalls != 3 {
		t.Fatalf("record limit did not stop skipped entries: %v, %v, %v, calls=%d work=%+v",
			entries, end, err, calls, work)
	}
	if err = reader.Close(); err != nil {
		t.Fatalf("record exhaustion blocked cleanup: %v", err)
	}
}

func TestDarwinDirectoryBoundedNativeLimitStopsInterrupts(t *testing.T) {
	t.Parallel()

	calls := 0
	reader := newDarwinBoundedReader(t, func(*unix.Dirent, *uintptr) uint32 {
		calls++
		return uint32(unix.EINTR)
	})
	work := newDarwinBoundedWork(16, 2)
	entries, end, err := reader.NextBounded(t.Context(), 1, work)
	if err == nil || end || entries != nil || calls != 2 || work.nativeCalls != 2 || work.records != 0 {
		t.Fatalf("native limit did not stop EINTR: %v, %v, %v, calls=%d work=%+v",
			entries, end, err, calls, work)
	}
	if err = reader.Close(); err != nil {
		t.Fatalf("native exhaustion blocked cleanup: %v", err)
	}
	if _, _, err = reader.NextBounded(t.Context(), 1, work); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closed bounded reader remained usable: %v", err)
	}
}

func TestDarwinDirectoryBoundedCancellationStopsInternalLoops(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		dot  bool
		work bool
	}{
		{name: "interrupted"},
		{name: "dot", dot: true},
		{name: "bounded-interrupted", work: true},
		{name: "bounded-dot", dot: true, work: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			calls := 0
			reader := newDarwinBoundedReader(t, func(entry *unix.Dirent, result *uintptr) uint32 {
				calls++
				cancel()
				if test.dot {
					setDarwinBoundedEntry(entry, result, ".")
					return 0
				}
				return uint32(unix.EINTR)
			})
			var work *observationWork
			if test.work {
				work = newDarwinBoundedWork(16, 16)
			}
			entries, end, err := reader.NextBounded(ctx, 1, work)
			if !errors.Is(err, context.Canceled) || end || entries != nil || calls != 1 {
				t.Fatalf("cancellation escaped native loop: %v, %v, %v, calls=%d", entries, end, err, calls)
			}
			if work != nil && work.nativeCalls != 1 {
				t.Fatalf("cancelled native attempt was not charged: %+v", work)
			}
			if err = reader.Close(); err != nil {
				t.Fatalf("cancellation blocked cleanup: %v", err)
			}
		})
	}
}

func TestDarwinDirectoryBoundedExpiredContextRejectsCachedEnd(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		end  bool
	}{
		{name: "open"},
		{name: "end", end: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithDeadline(t.Context(), time.Time{})
			t.Cleanup(cancel)
			calls := 0
			reader := newDarwinBoundedReader(t, func(*unix.Dirent, *uintptr) uint32 {
				calls++
				return 0
			})
			reader.end = test.end
			work := newDarwinBoundedWork(16, 16)
			entries, end, err := reader.NextBounded(ctx, 1, work)
			if !errors.Is(err, context.DeadlineExceeded) || end || entries != nil || calls != 0 ||
				work.nativeCalls != 0 || work.records != 0 {
				t.Fatalf("expired context escaped check: %v, %v, %v, calls=%d work=%+v",
					entries, end, err, calls, work)
			}
		})
	}
}

func TestDarwinDirectoryBoundedElapsedLimitStopsInternalLoops(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name   string
		status uint32
		dot    bool
	}{
		{name: "interrupted", status: uint32(unix.EINTR)},
		{name: "dot", dot: true},
		{name: "end"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			work := newDarwinBoundedWork(16, 16)
			calls := 0
			reader := newDarwinBoundedReader(t, func(entry *unix.Dirent, result *uintptr) uint32 {
				calls++
				work.deadline = time.Time{}
				if test.dot {
					setDarwinBoundedEntry(entry, result, ".")
				}
				return test.status
			})
			entries, end, err := reader.NextBounded(t.Context(), 1, work)
			if err == nil || end || entries != nil || calls != 1 || work.nativeCalls != 1 || work.records != 0 {
				t.Fatalf("elapsed limit escaped native loop: %v, %v, %v, calls=%d work=%+v",
					entries, end, err, calls, work)
			}
		})
	}
}

func TestDarwinDirectoryBoundedChargesFailedNativeRecords(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name    string
		status  uint32
		invalid bool
		records uint32
	}{
		{name: "native-error", status: uint32(unix.EIO)},
		{name: "invalid-address", invalid: true, records: 1},
		{name: "malformed-record", records: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			reader := newDarwinBoundedReader(t, func(entry *unix.Dirent, result *uintptr) uint32 {
				calls++
				if test.status != 0 {
					return test.status
				}
				*result = uintptr(unsafe.Pointer(entry))
				if test.invalid {
					*result = 1
				}
				return 0
			})
			work := newDarwinBoundedWork(16, 16)
			entries, end, err := reader.NextBounded(t.Context(), 1, work)
			if err == nil || end || entries != nil || calls != 1 ||
				work.nativeCalls != 1 || work.records != test.records {
				t.Fatalf("failed record escaped accounting: %v, %v, %v, calls=%d work=%+v",
					entries, end, err, calls, work)
			}
			if test.status != 0 && !errors.Is(err, unix.EIO) {
				t.Fatalf("native error identity changed: %v", err)
			}
		})
	}
}

func newDarwinBoundedReader(t *testing.T, readdir func(*unix.Dirent, *uintptr) uint32) *darwinDirectoryReader {
	t.Helper()

	closes := 0
	reader := &darwinDirectoryReader{
		directory: 1,
		api: &darwinDirectoryAPI{
			readdir: func(_ uintptr, entry *unix.Dirent, result *uintptr) uint32 {
				return readdir(entry, result)
			},
			closedir: func(uintptr) int32 {
				closes++
				return 0
			},
		},
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Errorf("reader cleanup failed: %v", err)
		}
		if closes != 1 {
			t.Errorf("reader cleanup closed native stream %d times", closes)
		}
	})
	return reader
}

func newDarwinBoundedWork(maxRecords, maxNativeCalls uint32) *observationWork {
	return newObservationWork(&v1.FilesystemReconciliationLimits{
		MaxEntries:     2048,
		MaxStateBytes:  512 << 10,
		MaxRecords:     maxRecords,
		MaxInspections: 4096,
		MaxNativeCalls: maxNativeCalls,
		MaxElapsedMs:   2000,
		MaxPasses:      2,
	})
}

func setDarwinBoundedEntry(entry *unix.Dirent, result *uintptr, name string) {
	*entry = unix.Dirent{
		Reclen: uint16(darwinDirentBytes),
		Namlen: uint16(len(name)),
		Type:   unix.DT_REG,
	}
	for index := range len(name) {
		entry.Name[index] = int8(name[index])
	}
	*result = uintptr(unsafe.Pointer(entry))
}
