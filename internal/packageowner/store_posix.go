//go:build darwin || linux

package packageowner

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	storePrivateDirectory = 0o700
	storePrivateFile      = 0o600
	storePaddingBytes     = 4096
	storeLockPoll         = 10 * time.Millisecond
	storeMaxPathBytes     = 4096
)

func storeOpenRoot(path string, create bool) (*os.File, storeObject, bool, error) {
	file, stamp, created, err := storeOpenDirectory(path, create, true)
	if err != nil {
		return nil, storeObject{}, false, err
	}

	return file, storeStampObject(&stamp), created, nil
}

func storeOpenDirectory(path string, create, private bool) (*os.File, unix.Stat_t, bool, error) {
	if err := storeCheckCredentials(); err != nil {
		return nil, unix.Stat_t{}, false, err
	}

	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > storeMaxPathBytes || path == "/" {
		return nil, unix.Stat_t{}, false, errors.New("package owner directory is not a canonical absolute path")
	}

	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, unix.Stat_t{}, false, fmt.Errorf("open package owner filesystem root: %w", err)
	}

	root := os.NewFile(uintptr(fd), "/")
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	return storeWalkDirectory(root, parts, path, create, private)
}

func storeWalkDirectory(
	parent *os.File, parts []string, path string, create, private bool,
) (*os.File, unix.Stat_t, bool, error) {
	created := false
	for index, component := range parts {
		last := index == len(parts)-1
		fd, err := unix.Openat(int(parent.Fd()), component,
			unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if errors.Is(err, unix.ENOENT) && create && last {
			created, err = storeMkdirAt(parent, component)
			if err == nil {
				fd, err = unix.Openat(int(parent.Fd()), component,
					unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
			}
		}

		if err != nil {
			return nil, unix.Stat_t{}, false, errors.Join(
				fmt.Errorf("open package owner directory component: %w", err), parent.Close())
		}

		next := os.NewFile(uintptr(fd), path)
		if err = parent.Close(); err != nil {
			return nil, unix.Stat_t{}, false, errors.Join(err, next.Close())
		}

		parent = next
	}

	var stamp unix.Stat_t
	if err := unix.Fstat(int(parent.Fd()), &stamp); err != nil {
		return nil, stamp, false, errors.Join(err, parent.Close())
	}

	if err := storeValidateDirectory(&stamp, private); err != nil {
		return nil, stamp, false, errors.Join(err, parent.Close())
	}

	return parent, stamp, created, nil
}

func storeMkdirAt(parent *os.File, name string) (bool, error) {
	err := unix.Mkdirat(int(parent.Fd()), name, storePrivateDirectory)
	if errors.Is(err, unix.EEXIST) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("create private package owner directory: %w", err)
	}

	return true, storeSyncDirectory(parent)
}

func storeCheckCredentials() error {
	if unix.Getuid() == 0 || unix.Geteuid() == 0 || unix.Getuid() != unix.Geteuid() ||
		unix.Getgid() != unix.Getegid() {
		return errors.New("package owner requires matching non-root native credentials")
	}

	return nil
}

func storeNativeUID() (uint32, error) {
	uid := int64(unix.Getuid())
	if uid < 0 || uid > math.MaxUint32 {
		return 0, errors.New("package owner native UID exceeds the supported uint32 range")
	}

	return uint32(uid), nil
}

func storeValidateDirectory(stamp *unix.Stat_t, private bool) error {
	uid, err := storeNativeUID()
	if err != nil {
		return err
	}

	if stamp.Mode&unix.S_IFMT != unix.S_IFDIR || stamp.Uid != uid ||
		stamp.Mode&0o022 != 0 {
		return errors.New("package owner directory has unsafe native type, ownership, or permissions")
	}

	if private && stamp.Mode&0o7777 != storePrivateDirectory {
		return errors.New("package owner private directory must have mode 0700")
	}

	return nil
}

func storeCheckRoot(root *os.File, path string, object storeObject) error {
	var stamp unix.Stat_t
	if err := unix.Fstat(int(root.Fd()), &stamp); err != nil {
		return fmt.Errorf("check package owner directory descriptor: %w", err)
	}

	if storeStampObject(&stamp) != object {
		return errors.New("package owner directory descriptor identity changed")
	}

	current, currentObject, _, err := storeOpenRoot(path, false)
	if err != nil {
		return err
	}

	if currentObject != object {
		return errors.Join(errors.New("package owner directory path was replaced"), current.Close())
	}

	return current.Close()
}

func storeValidateName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || len(name) > 255 {
		return errors.New("package owner private filename is invalid")
	}

	return nil
}

func storeOpenPrivateAt(parent *os.File, name string, flags int) (*os.File, unix.Stat_t, error) {
	if err := storeValidateName(name); err != nil {
		return nil, unix.Stat_t{}, err
	}

	fd, err := unix.Openat(int(parent.Fd()), name,
		flags|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, storePrivateFile)
	if err != nil {
		return nil, unix.Stat_t{}, fmt.Errorf("open package owner private file %s: %w", name, err)
	}

	file := os.NewFile(uintptr(fd), name)
	var stamp unix.Stat_t
	if err = unix.Fstat(fd, &stamp); err == nil {
		err = storeValidateFile(&stamp)
	}

	if err != nil {
		return nil, stamp, errors.Join(err, file.Close())
	}

	return file, stamp, nil
}

func storeValidateFile(stamp *unix.Stat_t) error {
	uid, err := storeNativeUID()
	if err != nil {
		return err
	}

	if stamp.Mode&unix.S_IFMT != unix.S_IFREG || stamp.Mode&0o7777 != storePrivateFile ||
		stamp.Uid != uid || stamp.Nlink != 1 || stamp.Size < 0 || stamp.Size > storeRecordBytes {
		return errors.New("package owner file has unsafe native type, ownership, links, mode, or size")
	}

	return nil
}

func storeReadAt(parent *os.File, name string) ([]byte, error) {
	file, before, err := storeOpenPrivateAt(parent, name, unix.O_RDONLY)
	if err != nil {
		return nil, err
	}

	content, err := io.ReadAll(io.LimitReader(file, storeRecordBytes+1))
	var after unix.Stat_t
	if err == nil {
		err = unix.Fstat(int(file.Fd()), &after)
	}

	if err == nil && (len(content) != int(before.Size) || !storeSameFile(&before, &after)) {
		err = errors.New("package owner private file changed during read")
	}

	return content, errors.Join(err, file.Close())
}

func storeCreateAt(parent *os.File, name string, content []byte, padded bool) error {
	file, _, err := storeOpenPrivateAt(parent, name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL)
	if err != nil {
		return err
	}

	err = storeWriteFile(file, content, padded)
	return errors.Join(err, file.Close())
}

func storeWriteFile(file *os.File, content []byte, padded bool) error {
	if len(content) > storeRecordBytes {
		return errors.New("package owner private record exceeds 64 KiB")
	}

	if _, err := file.WriteAt(content, 0); err != nil {
		return fmt.Errorf("write package owner private record: %w", err)
	}

	if padded {
		if err := storeWritePadding(file, len(content)); err != nil {
			return err
		}
	}

	return storeSyncFile(file)
}

func storeWritePadding(file *os.File, offset int) error {
	var padding [storePaddingBytes]byte
	for index := range padding {
		padding[index] = ' '
	}

	for offset < storeRecordBytes {
		count := min(len(padding), storeRecordBytes-offset)
		if _, err := file.WriteAt(padding[:count], int64(offset)); err != nil {
			return fmt.Errorf("reserve package owner durable record capacity: %w", err)
		}

		offset += count
	}

	return nil
}

func storeWriteReservedAt(parent *os.File, name string, content []byte) error {
	file, stamp, err := storeOpenPrivateAt(parent, name, unix.O_RDWR)
	if err != nil {
		return err
	}

	if stamp.Size != storeRecordBytes {
		return errors.Join(errors.New("package owner reserved record capacity was lost"), file.Close())
	}

	err = storeWriteFile(file, content, true)
	return errors.Join(err, file.Close())
}

func storeReplaceReservedAt(parent *os.File, name, reserve string, content []byte) error {
	if err := storeWriteReservedAt(parent, reserve, content); err != nil {
		return err
	}

	if err := storeSwapAt(parent, reserve, name); err != nil {
		return err
	}

	return storeSyncDirectory(parent)
}

func storeSyncDirectory(directory *os.File) error {
	if err := unix.Fsync(int(directory.Fd())); err != nil {
		return fmt.Errorf("sync package owner directory: %w", err)
	}

	return nil
}

func storeRemoveAt(parent *os.File, name string) error {
	if err := storeValidateName(name); err != nil {
		return err
	}

	if err := unix.Unlinkat(int(parent.Fd()), name, 0); err != nil {
		return fmt.Errorf("remove package owner transaction marker: %w", err)
	}

	return nil
}

func storeRequireAbsent(parent *os.File, name string) error {
	var stamp unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), name, &stamp, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("check package owner transaction marker: %w", err)
	}

	return errors.New("package owner durable transaction marker is present")
}

func storeValidateAt(parent *os.File, name string, reserved bool) error {
	file, stamp, err := storeOpenPrivateAt(parent, name, unix.O_RDONLY)
	if err != nil {
		return err
	}

	if reserved && stamp.Size != storeRecordBytes {
		err = errors.New("package owner reserved file has unexpected size")
	}

	return errors.Join(err, file.Close())
}

func storeNamesAt(parent *os.File, maximum int) ([]string, error) {
	fd, err := unix.Openat(int(parent.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open package owner directory listing: %w", err)
	}

	file := os.NewFile(uintptr(fd), "package-owner-directory")
	names, err := file.Readdirnames(maximum + 1)
	if errors.Is(err, io.EOF) {
		err = nil
	}

	if len(names) > maximum {
		err = errors.New("package owner private directory exceeds bounded layout")
	}

	return names, errors.Join(err, file.Close())
}

func storeLockAt(parent *os.File, name string, wait time.Duration) (*os.File, error) {
	file, _, err := storeOpenPrivateAt(parent, name, unix.O_RDWR)
	if err != nil {
		return nil, err
	}

	if err = storeFlock(file, wait); err != nil {
		return nil, errors.Join(err, file.Close())
	}

	return file, nil
}

func storeFlock(file *os.File, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return nil
		}

		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) && !errors.Is(err, unix.EINTR) {
			return fmt.Errorf("lock package owner permanent file: %w", err)
		}

		if wait <= 0 || !time.Now().Before(deadline) {
			return &storeLockBusyError{cause: err}
		}

		time.Sleep(min(storeLockPoll, time.Until(deadline)))
	}
}

func storeEnsureReservedAt(parent *os.File, name string) error {
	file, stamp, err := storeOpenPrivateAt(parent, name, unix.O_RDWR)
	if errors.Is(err, os.ErrNotExist) {
		return storeCreateAt(parent, name, nil, true)
	}

	if err != nil {
		return err
	}

	if stamp.Size != storeRecordBytes {
		err = storeWriteFile(file, nil, true)
	}

	return errors.Join(err, file.Close())
}

func storeEnsureJobLockAt(parent *os.File, name string, create bool) error {
	err := storeValidateAt(parent, name, false)
	if errors.Is(err, os.ErrNotExist) && create {
		return storeCreateAt(parent, name, nil, false)
	}

	return err
}

func storeExistsAt(parent *os.File, name string) (bool, error) {
	if err := storeValidateName(name); err != nil {
		return false, err
	}

	var stamp unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), name, &stamp, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	return err == nil, err
}

func storeMoveAt(parent *os.File, source, destination string) error {
	if err := storeValidateName(source); err != nil {
		return err
	}

	if err := storeValidateName(destination); err != nil {
		return err
	}

	if err := unix.Renameat(int(parent.Fd()), source, int(parent.Fd()), destination); err != nil {
		return fmt.Errorf("rename private package owner state: %w", err)
	}

	return nil
}

func (s *store) rootPath() string {
	return s.directory
}
