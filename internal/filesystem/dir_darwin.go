//go:build darwin

package filesystem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	darwinDirentNameOffset = int(unsafe.Offsetof(unix.Dirent{}.Name))
	darwinDirentBytes      = int(unsafe.Sizeof(unix.Dirent{}))
)

// Darwin's 64-bit dirent layout is shared by amd64 and arm64, but Intel libc
// requires explicit $INODE64 symbols; purego lookup bypasses Go's linker rewrite.
// Keep one DIR* for the cursor: x/sys Getdirentries instead reopens and skips
// all previous entries on every call, making paged enumeration quadratic.
type darwinDirectoryReader struct {
	api       *darwinDirectoryAPI
	directory uintptr
	entry     unix.Dirent
	result    uintptr
	end       bool
}

type darwinDirectoryAPI struct {
	fdopendir func(int32) uintptr
	readdir   func(uintptr, *unix.Dirent, *uintptr) uint32
	closedir  func(uintptr) int32
}

func newPOSIXDirectoryReader(api *darwinDirectoryAPI, file *os.File) (posixDirectoryReader, error) {
	// Each cursor already owns an independently opened directory file. Dup is
	// only an ownership transfer to libc; it does not create cursor independence.
	fd, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	runtime.KeepAlive(file)
	if err != nil {
		return nil, err
	}

	if fd < 0 || fd > math.MaxInt32 {
		return nil, errors.Join(errors.New("native directory descriptor exceeds C int"), unix.Close(fd))
	}
	directory := api.fdopendir(int32(fd))
	if directory == 0 {
		// fdopendir takes ownership only on success. Do not read errno after a
		// purego call: the goroutine may have moved to another native thread.
		return nil, errors.Join(errors.New("native fdopendir failed"), unix.Close(fd))
	}

	return &darwinDirectoryReader{api: api, directory: directory}, nil
}

func (reader *darwinDirectoryReader) Next(maxEntries int) ([]*v1.FilesystemEntry, bool, error) {
	return reader.NextBounded(context.Background(), maxEntries, nil)
}

func (reader *darwinDirectoryReader) NextBounded(
	ctx context.Context,
	maxEntries int,
	work *observationWork,
) ([]*v1.FilesystemEntry, bool, error) {
	if reader.directory == 0 {
		return nil, false, os.ErrClosed
	}
	if err := work.check(ctx); err != nil {
		return nil, false, err
	}
	if reader.end {
		return nil, true, nil
	}

	entries := make([]*v1.FilesystemEntry, 0, maxEntries)
	for len(entries) < maxEntries {
		if err := reader.readEntry(ctx, work); err != nil {
			return nil, false, err
		}
		if reader.end {
			return entries, true, nil
		}

		entry, present, err := darwinDirectoryEntry(&reader.entry)
		if err != nil {
			return nil, false, err
		}
		if present {
			entries = append(entries, entry)
		}
	}

	return entries, false, nil
}

func (reader *darwinDirectoryReader) readEntry(ctx context.Context, work *observationWork) error {
	for {
		if err := work.nativeCall(ctx); err != nil {
			return err
		}
		reader.result = 0
		// readdir_r returns a nonnegative error number directly, not through
		// errno. Its uint32 result preserves that C int without a signed cast.
		status := reader.api.readdir(reader.directory, &reader.entry, &reader.result)
		if status == uint32(unix.EINTR) {
			continue
		}
		if status != 0 {
			return unix.Errno(status)
		}
		if reader.result == 0 {
			if err := work.check(ctx); err != nil {
				return err
			}
			reader.end = true
			return nil
		}
		if err := work.record(ctx); err != nil {
			return err
		}
		if reader.result != uintptr(unsafe.Pointer(&reader.entry)) {
			return errors.New("native directory entry returned an invalid address")
		}
		return nil
	}
}

func (reader *darwinDirectoryReader) Close() error {
	if reader.directory == 0 {
		return nil
	}

	var closeErr error
	if status := reader.api.closedir(reader.directory); status != 0 {
		closeErr = fmt.Errorf("native closedir returned status %d", status)
	}
	reader.directory = 0
	reader.api = nil
	return closeErr
}

func loadDarwinDirectoryAPI() (*darwinDirectoryAPI, error) {
	handle, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}

	api := &darwinDirectoryAPI{}
	suffix := ""
	if runtime.GOARCH == "amd64" {
		suffix = "$INODE64"
	}
	for _, binding := range []struct {
		name   string
		target any
	}{
		{"fdopendir" + suffix, &api.fdopendir},
		{"readdir_r" + suffix, &api.readdir},
		{"closedir", &api.closedir},
	} {
		address, symbolErr := purego.Dlsym(handle, binding.name)
		if symbolErr != nil {
			return nil, errors.Join(
				fmt.Errorf("native directory symbol %s: %w", binding.name, symbolErr),
				purego.Dlclose(handle),
			)
		}
		purego.RegisterFunc(binding.target, address)
	}

	return api, nil
}

func darwinDirectoryEntry(entry *unix.Dirent) (*v1.FilesystemEntry, bool, error) {
	nameLen, recordLen := int(entry.Namlen), int(entry.Reclen)
	if nameLen == 0 || nameLen >= len(entry.Name) || recordLen > darwinDirentBytes ||
		recordLen < darwinDirentNameOffset+nameLen+1 {
		return nil, false, errors.New("malformed native directory entry length")
	}

	// Darwin's dirent contains a fixed 1024-byte name array. Validate both
	// native lengths before slicing, including space for the terminating NUL.
	name := unsafe.Slice((*byte)(unsafe.Pointer(&entry.Name[0])), nameLen+1)
	if name[nameLen] != 0 || bytes.IndexByte(name[:nameLen], 0) >= 0 || bytes.IndexByte(name[:nameLen], '/') >= 0 {
		return nil, false, errors.New("malformed native directory entry name")
	}
	name = name[:nameLen]
	if string(name) == "." || string(name) == ".." {
		return nil, false, nil
	}

	return &v1.FilesystemEntry{Name: bytes.Clone(name), Type: darwinDirectoryType(entry.Type)}, true, nil
}

func darwinDirectoryType(nativeType uint8) v1.FilesystemEntryType {
	switch nativeType {
	case unix.DT_UNKNOWN:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_UNSPECIFIED
	case unix.DT_REG:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE
	case unix.DT_DIR:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	case unix.DT_LNK:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK
	default:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER
	}
}
