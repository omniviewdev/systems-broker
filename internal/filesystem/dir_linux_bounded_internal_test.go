//go:build linux

package filesystem

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLinuxDirectoryBoundedReaderSharesLegacyPagination(t *testing.T) {
	t.Parallel()

	rawName := []byte{'f', 0xff, '\n'}
	records := [][]byte{
		linuxDirectoryRecordFixture(unix.DT_DIR, []byte(".")),
		linuxDirectoryRecordFixture(unix.DT_DIR, []byte("..")),
		linuxDirectoryRecordFixture(unix.DT_REG, rawName),
		linuxDirectoryRecordFixture(unix.DT_DIR, []byte("directory")),
		linuxDirectoryRecordFixture(unix.DT_LNK, []byte("symlink")),
		linuxDirectoryRecordFixture(unix.DT_UNKNOWN, []byte("unknown")),
	}
	legacy := newLinuxBoundedReaderFixture(t, records...)
	bounded := newLinuxBoundedReaderFixture(t, records...)
	nativeBuffer := bounded.pending
	work := newObservationWork(nil)
	var firstName []byte
	for _, limit := range []int{1, 2, 1} {
		want, wantEnd, wantErr := legacy.Next(limit)
		got, gotEnd, gotErr := bounded.NextBounded(t.Context(), limit, work)
		if wantErr != nil || gotErr != nil || wantEnd || gotEnd || len(want) != limit || len(got) != limit {
			t.Fatalf("pagination changed: legacy=%v/%v/%v bounded=%v/%v/%v",
				want, wantEnd, wantErr, got, gotEnd, gotErr)
		}
		for index, entry := range got {
			if !bytes.Equal(entry.GetName(), want[index].GetName()) || entry.GetType() != want[index].GetType() ||
				entry.GetMetadata() != nil {
				t.Fatalf("bounded parser changed native entry: got=%v want=%v", entry, want[index])
			}
		}
		if firstName == nil {
			firstName = got[0].GetName()
		}
	}
	clear(nativeBuffer)
	if !bytes.Equal(firstName, rawName) || work.records != uint32(len(records)) || work.nativeCalls != 0 ||
		work.inspections != 0 {
		t.Fatalf("name ownership or record accounting changed: name=%q records=%d native=%d inspections=%d",
			firstName, work.records, work.nativeCalls, work.inspections)
	}
}

func TestLinuxDirectoryBoundedReaderCountsSkippedAndDuplicateRecords(t *testing.T) {
	t.Parallel()

	reader := newLinuxBoundedReaderFixture(t,
		linuxDirectoryRecordFixture(unix.DT_DIR, []byte(".")),
		linuxDirectoryRecordFixture(unix.DT_DIR, []byte("..")),
		linuxDirectoryRecordFixture(unix.DT_REG, []byte("same")),
		linuxDirectoryRecordFixture(unix.DT_REG, []byte("same")),
		linuxDirectoryRecordFixture(unix.DT_REG, []byte("unread")),
	)
	work := newObservationWork(nil)
	work.limits.MaxRecords = 4
	entries, end, err := reader.NextBounded(t.Context(), 2, work)
	if err != nil || end || len(entries) != 2 || !bytes.Equal(entries[0].GetName(), []byte("same")) ||
		!bytes.Equal(entries[1].GetName(), []byte("same")) || work.records != 4 || work.nativeCalls != 0 {
		t.Fatalf("skipped or duplicate records escaped accounting: entries=%v end=%v err=%v records=%d native=%d",
			entries, end, err, work.records, work.nativeCalls)
	}
	pending := bytes.Clone(reader.pending)
	entries, end, err = reader.NextBounded(t.Context(), 1, work)
	if err == nil || entries != nil || end || work.records != 4 || !bytes.Equal(reader.pending, pending) {
		t.Fatalf("record budget advanced unread data: entries=%v end=%v err=%v records=%d",
			entries, end, err, work.records)
	}
}

func TestLinuxDirectoryBoundedReaderStopsInsideSkippedRecords(t *testing.T) {
	t.Parallel()

	reader := newLinuxBoundedReaderFixture(t,
		linuxDirectoryRecordFixture(unix.DT_DIR, []byte(".")),
		linuxDirectoryRecordFixture(unix.DT_DIR, []byte("..")),
		linuxDirectoryRecordFixture(unix.DT_REG, []byte("unread")),
	)
	work := newObservationWork(nil)
	work.limits.MaxRecords = 1
	entries, end, err := reader.NextBounded(t.Context(), 1, work)
	record, parseErr := parseLinuxDirectoryRecord(reader.pending)
	if err == nil || entries != nil || end || work.records != 1 || work.nativeCalls != 0 || parseErr != nil ||
		!bytes.Equal(record.name, []byte("..")) {
		t.Fatalf("skipped-record loop exceeded budget: entries=%v end=%v err=%v records=%d pending=%q parse=%v",
			entries, end, err, work.records, record.name, parseErr)
	}
}

func TestLinuxDirectoryBoundedReaderChecksContextBeforePendingRecords(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		deadline bool
		want     error
	}{
		{name: "canceled", want: context.Canceled},
		{name: "deadline", deadline: true, want: context.DeadlineExceeded},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			if test.deadline {
				cancel()
				ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			} else {
				cancel()
			}
			defer cancel()
			reader := newLinuxBoundedReaderFixture(t, linuxDirectoryRecordFixture(unix.DT_DIR, []byte(".")))
			pending := bytes.Clone(reader.pending)
			work := newObservationWork(nil)
			entries, end, err := reader.NextBounded(ctx, 1, work)
			if !errors.Is(err, test.want) || entries != nil || end || work.records != 0 || work.nativeCalls != 0 ||
				!bytes.Equal(reader.pending, pending) {
				t.Fatalf("context did not stop pending records: entries=%v end=%v err=%v records=%d native=%d",
					entries, end, err, work.records, work.nativeCalls)
			}
			if _, _, err = reader.NextBounded(ctx, 1, nil); !errors.Is(err, test.want) {
				t.Fatalf("nil work lost context check: %v", err)
			}
		})
	}
}

func TestLinuxDirectoryBoundedReaderCountsInterruptedNativeCalls(t *testing.T) {
	t.Parallel()

	reader := newLinuxBoundedReaderFixture(t)
	work := newObservationWork(nil)
	work.limits.MaxNativeCalls = 3
	record := linuxDirectoryRecordFixture(unix.DT_REG, []byte("entry"))
	calls := 0
	err := reader.refill(t.Context(), work, func(fd int, buffer []byte) (int, error) {
		if fd != int(reader.file.Fd()) {
			t.Fatalf("wrong native descriptor: %d", fd)
		}
		calls++
		if calls < 3 {
			return 0, unix.EINTR
		}
		return copy(buffer, record), nil
	})
	if err != nil || calls != 3 || work.nativeCalls != 3 || !bytes.Equal(reader.pending, record) {
		t.Fatalf("interrupted calls escaped accounting: calls=%d native=%d pending=%x err=%v",
			calls, work.nativeCalls, reader.pending, err)
	}
	entries, end, err := reader.NextBounded(t.Context(), 1, work)
	if err != nil || end || len(entries) != 1 || !bytes.Equal(entries[0].GetName(), []byte("entry")) ||
		work.records != 1 || work.nativeCalls != 3 {
		t.Fatalf("buffered record spent native budget again: entries=%v end=%v err=%v records=%d native=%d",
			entries, end, err, work.records, work.nativeCalls)
	}
}

func TestLinuxDirectoryBoundedReaderStopsInterruptedNativeLoop(t *testing.T) {
	t.Parallel()

	reader := newLinuxBoundedReaderFixture(t)
	work := newObservationWork(nil)
	work.limits.MaxNativeCalls = 3
	calls := 0
	err := reader.refill(t.Context(), work, func(int, []byte) (int, error) {
		calls++
		return 0, unix.EINTR
	})
	if err == nil || errors.Is(err, unix.EINTR) || calls != 3 || work.nativeCalls != 3 || reader.end ||
		len(reader.pending) != 0 || work.records != 0 {
		t.Fatalf("interrupted loop exceeded budget: calls=%d native=%d records=%d end=%v err=%v",
			calls, work.nativeCalls, work.records, reader.end, err)
	}
}

func TestLinuxDirectoryBoundedReaderChecksContextAfterNativeCalls(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		nativeErr error
	}{
		{name: "eof"},
		{name: "interrupted", nativeErr: unix.EINTR},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reader := newLinuxBoundedReaderFixture(t)
			work := newObservationWork(nil)
			calls := 0
			err := reader.refill(ctx, work, func(int, []byte) (int, error) {
				calls++
				cancel()
				return 0, test.nativeErr
			})
			if !errors.Is(err, context.Canceled) || calls != 1 || work.nativeCalls != 1 || reader.end ||
				len(reader.pending) != 0 {
				t.Fatalf("native return ignored cancellation: calls=%d native=%d end=%v err=%v",
					calls, work.nativeCalls, reader.end, err)
			}
		})
	}
}

func TestLinuxDirectoryBoundedReaderEmptyEOF(t *testing.T) {
	t.Parallel()

	reader := newLinuxBoundedReaderFixture(t)
	work := newObservationWork(nil)
	entries, end, err := reader.NextBounded(t.Context(), 1, work)
	if err != nil || !end || len(entries) != 0 || work.records != 2 || work.nativeCalls != 2 {
		t.Fatalf("empty native enumeration lost work: entries=%v end=%v err=%v records=%d native=%d",
			entries, end, err, work.records, work.nativeCalls)
	}
	entries, end, err = reader.NextBounded(t.Context(), 1, work)
	if err != nil || !end || len(entries) != 0 || work.records != 2 || work.nativeCalls != 2 {
		t.Fatalf("retained EOF repeated work: entries=%v end=%v err=%v records=%d native=%d",
			entries, end, err, work.records, work.nativeCalls)
	}
}

func newLinuxBoundedReaderFixture(t *testing.T, records ...[]byte) *linuxDirectoryReader {
	t.Helper()

	file, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, file) })
	reader := &linuxDirectoryReader{
		file:    file,
		buffer:  make([]byte, linuxDirectoryBufferSize),
		pending: bytes.Join(records, nil),
	}
	t.Cleanup(func() { closePOSIXFixture(t, reader) })

	return reader
}
