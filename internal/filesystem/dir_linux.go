//go:build linux

package filesystem

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	linuxDirectoryBufferSize = 8 * 1024
	// ReadDirent uses getdents64, whose record layout is fixed across Linux architectures.
	linuxDirentReclenOffset = 16
	linuxDirentTypeOffset   = 18
	linuxDirentNameOffset   = 19
	linuxDirentAlignment    = 8
)

type linuxDirectoryReader struct {
	file    *os.File
	buffer  []byte
	pending []byte
	end     bool
}

type linuxDirectoryRecord struct {
	name      []byte
	entryType v1.FilesystemEntryType
	length    int
}

func newPOSIXDirectoryReader(file *os.File) (posixDirectoryReader, error) {
	return &linuxDirectoryReader{file: file, buffer: make([]byte, linuxDirectoryBufferSize)}, nil
}

func (reader *linuxDirectoryReader) Next(maxEntries int) ([]*v1.FilesystemEntry, bool, error) {
	return reader.NextBounded(context.Background(), maxEntries, nil)
}

func (reader *linuxDirectoryReader) NextBounded(
	ctx context.Context,
	maxEntries int,
	work *observationWork,
) ([]*v1.FilesystemEntry, bool, error) {
	if reader.file == nil {
		return nil, false, os.ErrClosed
	}
	if err := work.check(ctx); err != nil {
		return nil, false, err
	}
	if reader.end {
		return nil, true, nil
	}

	entries := make([]*v1.FilesystemEntry, 0, maxEntries)
	for len(entries) < maxEntries && !reader.end {
		if len(reader.pending) == 0 {
			if err := reader.refill(ctx, work, unix.ReadDirent); err != nil {
				return nil, false, err
			}
			if reader.end {
				break
			}
		}
		if err := work.record(ctx); err != nil {
			return nil, false, err
		}

		record, err := parseLinuxDirectoryRecord(reader.pending)
		if err != nil {
			return nil, false, err
		}
		reader.pending = reader.pending[record.length:]
		if bytes.Equal(record.name, []byte(".")) || bytes.Equal(record.name, []byte("..")) {
			continue
		}

		entries = append(entries, &v1.FilesystemEntry{
			Name: bytes.Clone(record.name),
			Type: record.entryType,
		})
	}

	return entries, reader.end, nil
}

func (reader *linuxDirectoryReader) Close() error {
	reader.file = nil
	reader.buffer = nil
	reader.pending = nil
	reader.end = true

	return nil
}

func (reader *linuxDirectoryReader) refill(
	ctx context.Context,
	work *observationWork,
	readDirent func(int, []byte) (int, error),
) error {
	for {
		if err := work.nativeCall(ctx); err != nil {
			return err
		}
		count, err := readDirent(int(reader.file.Fd()), reader.buffer)
		runtime.KeepAlive(reader.file)
		if checkErr := work.check(ctx); checkErr != nil {
			return checkErr
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read filesystem directory: %w", err)
		}
		if count < 0 || count > len(reader.buffer) {
			return errors.New("invalid native directory batch length")
		}

		reader.pending = reader.buffer[:count]
		reader.end = count == 0

		return nil
	}
}

// parseLinuxDirectoryRecord returns a name that borrows data until the next native read.
func parseLinuxDirectoryRecord(data []byte) (linuxDirectoryRecord, error) {
	if len(data) <= linuxDirentNameOffset {
		return linuxDirectoryRecord{}, errors.New("truncated native directory record header")
	}

	length := int(binary.NativeEndian.Uint16(data[linuxDirentReclenOffset:linuxDirentTypeOffset]))
	if length <= linuxDirentNameOffset || length > len(data) || length%linuxDirentAlignment != 0 {
		return linuxDirectoryRecord{}, errors.New("invalid native directory record length")
	}

	nameField := data[linuxDirentNameOffset:length]
	nameEnd := bytes.IndexByte(nameField, 0)
	if nameEnd <= 0 {
		return linuxDirectoryRecord{}, errors.New("invalid native directory record name")
	}
	name := nameField[:nameEnd]
	if bytes.IndexByte(name, '/') >= 0 {
		return linuxDirectoryRecord{}, errors.New("invalid native directory record name")
	}

	return linuxDirectoryRecord{
		name:      name,
		entryType: linuxDirectoryEntryType(data[linuxDirentTypeOffset]),
		length:    length,
	}, nil
}

func linuxDirectoryEntryType(nativeType byte) v1.FilesystemEntryType {
	switch nativeType {
	case unix.DT_REG:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE
	case unix.DT_DIR:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	case unix.DT_LNK:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK
	case unix.DT_FIFO, unix.DT_SOCK, unix.DT_CHR, unix.DT_BLK, unix.DT_WHT:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER
	default:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_UNSPECIFIED
	}
}
