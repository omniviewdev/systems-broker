//go:build linux || darwin

package filesystem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	nativePOSIXEncoding = v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES
	nativeUnixMaxBatch  = 32
	unixPermissionBits  = 0o7777
	unixNanosPerSecond  = 1_000_000_000
	unixDirectoryFlags  = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW |
		unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY
)

type posixRoot struct {
	mu              sync.RWMutex
	file            *os.File
	promotion       *os.File
	directoryReader func(*os.File) (posixDirectoryReader, error)
	capabilities    nativeCapabilities
}

// posixDirectoryReader retains native entry types without per-child stat calls.
// The caller owns file; a reader closes only its own additional resources.
type posixDirectoryReader interface {
	Next(maxEntries int) ([]*v1.FilesystemEntry, bool, error)
	Close() error
}

// boundedPOSIXDirectoryReader adds finite work without changing unary cursors.
// Native readers charge every record and API attempt inside their own loops.
type boundedPOSIXDirectoryReader interface {
	NextBounded(context.Context, int, *observationWork) ([]*v1.FilesystemEntry, bool, error)
}

type posixDirectory struct {
	mu     sync.Mutex
	file   *os.File
	reader posixDirectoryReader
	end    bool
}

// posixParent owns only traversal descriptors, never the borrowed root descriptor.
type posixParent struct {
	fd    int
	owned bool
}

func (root *posixRoot) Capabilities() nativeCapabilities {
	return root.capabilities
}

func (root *posixRoot) SupportsReconciliation() bool {
	return root.directoryReader != nil
}

func (root *posixRoot) Stat(components [][]byte) (*v1.FilesystemEntry, error) {
	if err := validateNativePath(nativePOSIXEncoding, components); err != nil {
		return nil, err
	}

	root.mu.RLock()
	defer root.mu.RUnlock()

	if root.file == nil {
		return nil, os.ErrClosed
	}

	if len(components) == 0 {
		stat, err := statPOSIXFile(root.file)
		if err != nil {
			return nil, err
		}

		return posixStatEntry(nil, &stat), nil
	}

	parent, err := openPOSIXParent(int(root.file.Fd()), components[:len(components)-1])
	if err != nil {
		return nil, err
	}

	name := components[len(components)-1]
	var stat unix.Stat_t
	statErr := unix.Fstatat(parent.fd, string(name), &stat, unix.AT_SYMLINK_NOFOLLOW)
	if err = errors.Join(statErr, parent.close()); err != nil {
		return nil, fmt.Errorf("inspect filesystem child: %w", err)
	}

	return posixStatEntry(name, &stat), nil
}

func (root *posixRoot) OpenDirectory(components [][]byte) (nativeDirectory, error) {
	if err := validateNativePath(nativePOSIXEncoding, components); err != nil {
		return nil, err
	}

	root.mu.RLock()
	defer root.mu.RUnlock()

	if root.file == nil {
		return nil, os.ErrClosed
	}

	fd, err := openPOSIXAt(int(root.file.Fd()), components, unixDirectoryFlags)
	if err != nil {
		return nil, err
	}

	// Opening "." rather than dup gives every cursor an independent directory offset.
	file := os.NewFile(uintptr(fd), "filesystem-directory")
	reader, err := root.directoryReader(file)
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return &posixDirectory{file: file, reader: reader}, nil
}

func (root *posixRoot) OpenRegular(components [][]byte) (*os.File, *v1.FilesystemMetadata, error) {
	if err := validateNativePath(nativePOSIXEncoding, components); err != nil {
		return nil, nil, err
	}

	root.mu.RLock()
	defer root.mu.RUnlock()

	if root.file == nil {
		return nil, nil, os.ErrClosed
	}

	if !root.capabilities.readSupported {
		return nil, nil, extension.Status(v1.Code_UNSUPPORTED, "%s", root.capabilities.readReason)
	}

	if len(components) == 0 {
		return nil, nil, regularPOSIXRequired()
	}

	parent, err := openPOSIXParent(int(root.file.Fd()), components[:len(components)-1])
	if err != nil {
		return nil, nil, err
	}

	file, metadata, openErr := openNativeRegular(parent.fd, string(components[len(components)-1]), root.promotion)
	closeErr := parent.close()
	if openErr != nil || closeErr != nil {
		if file != nil {
			closeErr = errors.Join(closeErr, file.Close())
		}

		return nil, nil, errors.Join(openErr, closeErr)
	}

	return file, metadata, nil
}

func (root *posixRoot) Close() error {
	root.mu.Lock()
	defer root.mu.Unlock()

	if root.file == nil {
		return nil
	}

	err := root.file.Close()
	root.file = nil
	if root.promotion != nil {
		err = errors.Join(err, root.promotion.Close())
		root.promotion = nil
	}

	if err != nil {
		return fmt.Errorf("close filesystem root: %w", err)
	}

	return nil
}

func (directory *posixDirectory) Next(maxEntries int) ([]*v1.FilesystemEntry, bool, error) {
	if maxEntries <= 0 || maxEntries > nativeUnixMaxBatch {
		return nil, false, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid native directory batch size")
	}

	directory.mu.Lock()
	defer directory.mu.Unlock()

	if directory.file == nil {
		return nil, false, os.ErrClosed
	}

	if directory.end {
		return nil, true, nil
	}

	entries, end, err := directory.reader.Next(maxEntries)
	if err != nil {
		return nil, false, fmt.Errorf("enumerate filesystem directory: %w", err)
	}
	directory.end = end
	return entries, end, nil
}

func (directory *posixDirectory) NextBounded(
	ctx context.Context,
	maxEntries int,
	work *observationWork,
) ([]*v1.FilesystemEntry, bool, error) {
	if maxEntries <= 0 || maxEntries > nativeUnixMaxBatch {
		return nil, false, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid native directory batch size")
	}
	if err := work.check(ctx); err != nil {
		return nil, false, err
	}

	directory.mu.Lock()
	defer directory.mu.Unlock()
	if directory.file == nil {
		return nil, false, os.ErrClosed
	}
	if directory.end {
		return nil, true, nil
	}
	reader, ok := directory.reader.(boundedPOSIXDirectoryReader)
	if !ok {
		return nil, false, extension.Status(
			v1.Code_UNSUPPORTED,
			"filesystem directory reader cannot bound reconciliation work",
		)
	}
	entries, end, err := reader.NextBounded(ctx, maxEntries, work)
	if err != nil {
		return nil, false, fmt.Errorf("enumerate held filesystem directory: %w", err)
	}
	if checkErr := work.check(ctx); checkErr != nil {
		return nil, false, checkErr
	}
	directory.end = end
	return entries, end, nil
}

func (directory *posixDirectory) StatChild(name []byte) (*v1.FilesystemEntry, error) {
	return directory.statChild(context.Background(), name, nil)
}

func (directory *posixDirectory) StatChildBounded(
	ctx context.Context,
	name []byte,
	work *observationWork,
) (*v1.FilesystemEntry, error) {
	return directory.statChild(ctx, name, work)
}

func (directory *posixDirectory) statChild(
	ctx context.Context,
	name []byte,
	work *observationWork,
) (*v1.FilesystemEntry, error) {
	if err := validateNativePath(nativePOSIXEncoding, [][]byte{name}); err != nil {
		return nil, err
	}
	if err := work.inspection(ctx); err != nil {
		return nil, err
	}

	directory.mu.Lock()
	defer directory.mu.Unlock()
	if directory.file == nil {
		return nil, os.ErrClosed
	}

	var stat unix.Stat_t
	for {
		if err := work.nativeCall(ctx); err != nil {
			return nil, err
		}
		err := unix.Fstatat(int(directory.file.Fd()), string(name), &stat, unix.AT_SYMLINK_NOFOLLOW)
		runtime.KeepAlive(directory.file)
		if checkErr := work.check(ctx); checkErr != nil {
			return nil, checkErr
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect held filesystem directory child: %w", err)
		}
		return posixStatEntry(name, &stat), nil
	}
}

func (directory *posixDirectory) Close() error {
	directory.mu.Lock()
	defer directory.mu.Unlock()

	if directory.file == nil {
		return nil
	}

	err := errors.Join(directory.reader.Close(), directory.file.Close())
	directory.file = nil
	directory.reader = nil
	if err != nil {
		return fmt.Errorf("close filesystem directory: %w", err)
	}

	return nil
}

func (parent posixParent) close() error {
	if !parent.owned {
		return nil
	}

	if err := unix.Close(parent.fd); err != nil {
		return fmt.Errorf("close filesystem traversal descriptor: %w", err)
	}

	return nil
}

func openPOSIXRootDirectory(path string) (*os.File, error) {
	if !filepath.IsAbs(path) {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem root must be an absolute directory")
	}

	// The trusted configured path may resolve configured ancestors. O_DIRECTORY
	// rejects a substituted FIFO before an ordinary open can wait for a peer.
	fd, err := unix.Open(path, nativeRootFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("open configured filesystem directory: %w", err)
	}

	return os.NewFile(uintptr(fd), "filesystem-root"), nil
}

func openPOSIXParent(rootFD int, components [][]byte) (posixParent, error) {
	parent := posixParent{fd: rootFD}
	for _, component := range components {
		fd, err := unix.Openat(parent.fd, string(component), nativeTraversalFlags, 0)
		closeErr := parent.close()
		if err != nil {
			return posixParent{}, fmt.Errorf("open filesystem parent: %w", errors.Join(err, closeErr))
		}

		if closeErr != nil {
			return posixParent{}, errors.Join(closeErr, unix.Close(fd))
		}

		parent = posixParent{fd: fd, owned: true}
	}

	return parent, nil
}

func openPOSIXAt(rootFD int, components [][]byte, flags int) (int, error) {
	leaf := "."
	parentComponents := components
	if len(components) > 0 {
		leaf = string(components[len(components)-1])
		parentComponents = components[:len(components)-1]
	}

	parent, err := openPOSIXParent(rootFD, parentComponents)
	if err != nil {
		return -1, err
	}

	fd, openErr := unix.Openat(parent.fd, leaf, flags, 0)
	closeErr := parent.close()
	if openErr != nil {
		return -1, fmt.Errorf("open filesystem directory: %w", errors.Join(openErr, closeErr))
	}

	if closeErr != nil {
		return -1, errors.Join(closeErr, unix.Close(fd))
	}

	return fd, nil
}

func nativeFileMetadata(file *os.File) (*v1.FilesystemMetadata, error) {
	stat, err := statPOSIXFile(file)
	if err != nil {
		return nil, err
	}

	return nativeMetadataFromStat(&stat), nil
}

func statPOSIXFile(file *os.File) (unix.Stat_t, error) {
	var stat unix.Stat_t
	if file == nil {
		return stat, os.ErrInvalid
	}

	err := unix.Fstat(int(file.Fd()), &stat)
	runtime.KeepAlive(file)
	if err != nil {
		return stat, fmt.Errorf("inspect filesystem handle: %w", err)
	}

	return stat, nil
}

func posixStatEntry(name []byte, stat *unix.Stat_t) *v1.FilesystemEntry {
	return &v1.FilesystemEntry{
		Name:           bytes.Clone(name),
		Type:           posixEntryType(uint64(stat.Mode)),
		Metadata:       nativeMetadataFromStat(stat),
		MetadataStatus: v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE,
	}
}

func posixEntryType(mode uint64) v1.FilesystemEntryType {
	switch mode & unix.S_IFMT {
	case unix.S_IFREG:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE
	case unix.S_IFDIR:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY
	case unix.S_IFLNK:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK
	default:
		return v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_OTHER
	}
}

func posixTimestamp(seconds, nanos int64) *v1.FilesystemTimestamp {
	if nanos < 0 || nanos >= unixNanosPerSecond {
		return nil
	}

	return &v1.FilesystemTimestamp{Seconds: seconds, Nanos: uint32(nanos)}
}

func regularPOSIXRequired() error {
	return extension.Status(v1.Code_UNSUPPORTED, "content reads require a regular file without symbolic links")
}
