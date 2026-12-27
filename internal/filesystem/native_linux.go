//go:build linux

package filesystem

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	nativeRootFlags      = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	nativeTraversalFlags = nativeRootFlags
	linuxIdentityBytes   = 16
	linuxIdentityInode   = 8

	// Filesystem magic values absent from the pinned x/sys Linux constants.
	linuxHFSMagic     = 0x4244
	linuxHFSPlusMagic = 0x482b
	linuxJFSMagic     = 0x3153464a
	linuxZFSMagic     = 0x2fc12fc1
)

func openNativeRoot(path string) (nativeRoot, error) {
	file, err := openPOSIXRootDirectory(path)
	if err != nil {
		return nil, err
	}

	root := &posixRoot{
		file: file, directoryReader: newPOSIXDirectoryReader,
		capabilities: nativeCapabilities{
			encoding: nativePOSIXEncoding,
			source:   "linux/openat-o_path-procfs",
		},
	}
	root.configureLinuxContent()
	return root, nil
}

func (root *posixRoot) configureLinuxContent() {
	if err := linuxContentFilesystem(int(root.file.Fd())); err != nil {
		root.capabilities.readReason = "content reads are unsupported on this root filesystem"
		return
	}
	promotion, err := openLinuxProcDescriptors()
	if err != nil {
		root.capabilities.readReason = "content reads require an available verified procfs descriptor directory"
		return
	}
	root.promotion = promotion
	root.capabilities.readSupported = true
}

func openNativeRegular(parentFD int, name string, promotion *os.File) (*os.File, *v1.FilesystemMetadata, error) {
	if promotion == nil {
		return nil, nil, extension.Status(v1.Code_UNSUPPORTED, "verified procfs descriptor promotion is unavailable")
	}

	heldFD, heldStat, err := acquireLinuxRegular(parentFD, name)
	if err != nil {
		return nil, nil, err
	}

	fd, stat, promotionErr := promoteLinuxRegular(heldFD, heldStat, promotion)
	closeErr := unix.Close(heldFD)
	if promotionErr != nil {
		return nil, nil, errors.Join(promotionErr, closeErr)
	}

	if closeErr != nil {
		return nil, nil, fmt.Errorf("close held filesystem object: %w", errors.Join(closeErr, unix.Close(fd)))
	}

	metadata := nativeMetadataFromStat(stat)

	return os.NewFile(uintptr(fd), "filesystem-content"), metadata, nil
}

// acquireLinuxRegular cannot invoke a device or FIFO open operation: O_PATH
// acquires only an object reference, including the final link object itself.
func acquireLinuxRegular(parentFD int, name string) (int, *unix.Stat_t, error) {
	fd, err := unix.Openat(parentFD, name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, nil, fmt.Errorf("acquire filesystem object: %w", err)
	}

	var stat unix.Stat_t
	if err = unix.Fstat(fd, &stat); err != nil {
		return -1, nil, fmt.Errorf("inspect acquired filesystem object: %w", errors.Join(err, unix.Close(fd)))
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return -1, nil, errors.Join(regularPOSIXRequired(), unix.Close(fd))
	}

	if err = linuxContentFilesystem(fd); err != nil {
		return -1, nil, errors.Join(err, unix.Close(fd))
	}

	return fd, &stat, nil
}

func promoteLinuxRegular(heldFD int, heldStat *unix.Stat_t, promotion *os.File) (int, *unix.Stat_t, error) {
	// This is the only intentional content-path symlink traversal. The decimal
	// name belongs to a held, verified procfs FD directory, not a user pathname.
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY
	fd, err := unix.Openat(int(promotion.Fd()), strconv.Itoa(heldFD), flags, 0)
	runtime.KeepAlive(promotion)
	if err != nil {
		return -1, nil, fmt.Errorf("promote held filesystem object: %w", err)
	}

	var stat unix.Stat_t
	if err = unix.Fstat(fd, &stat); err != nil {
		return -1, nil, fmt.Errorf("inspect promoted filesystem object: %w", errors.Join(err, unix.Close(fd)))
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Dev != heldStat.Dev || stat.Ino != heldStat.Ino {
		identityErr := extension.Status(
			v1.Code_STALE_IDENTITY,
			"held file identity changed during descriptor promotion",
		)

		return -1, nil, errors.Join(identityErr, unix.Close(fd))
	}

	if err = linuxContentFilesystem(fd); err != nil {
		return -1, nil, errors.Join(err, unix.Close(fd))
	}

	return fd, &stat, nil
}

func openLinuxProcDescriptors() (*os.File, error) {
	procFD, err := openLinuxProcDirectory(unix.AT_FDCWD, "/proc", nativeRootFlags)
	if err != nil {
		return nil, err
	}

	// The verified procfs kernel provides "self". Following this one trusted
	// link also works when procfs and the caller use different PID namespaces.
	processFD, processErr := openLinuxProcDirectory(procFD, "self", nativeRootFlags&^unix.O_NOFOLLOW)
	closeErr := unix.Close(procFD)
	if processErr != nil {
		return nil, errors.Join(processErr, closeErr)
	}

	if closeErr != nil {
		return nil, errors.Join(closeErr, unix.Close(processFD))
	}

	fd, descriptorErr := openLinuxProcDirectory(processFD, "fd", nativeRootFlags)
	closeErr = unix.Close(processFD)
	if descriptorErr != nil {
		return nil, errors.Join(descriptorErr, closeErr)
	}

	if closeErr != nil {
		return nil, errors.Join(closeErr, unix.Close(fd))
	}

	if err = verifyLinuxDescriptorNamespace(fd); err != nil {
		return nil, errors.Join(err, unix.Close(fd))
	}

	return os.NewFile(uintptr(fd), "filesystem-proc-descriptors"), nil
}

func openLinuxProcDirectory(parentFD int, name string, flags int) (int, error) {
	fd, err := unix.Openat(parentFD, name, flags, 0)
	if err != nil {
		return -1, fmt.Errorf("open procfs descriptor namespace: %w", err)
	}

	if err = verifyLinuxProcFilesystem(fd); err != nil {
		return -1, errors.Join(err, unix.Close(fd))
	}

	return fd, nil
}

func verifyLinuxProcFilesystem(fd int) error {
	var filesystem unix.Statfs_t
	if err := unix.Fstatfs(fd, &filesystem); err != nil {
		return fmt.Errorf("inspect procfs descriptor namespace: %w", err)
	}

	if filesystem.Type != unix.PROC_SUPER_MAGIC {
		return extension.Status(v1.Code_UNSUPPORTED, "descriptor promotion requires verified procfs backing")
	}

	return nil
}

func verifyLinuxDescriptorNamespace(fd int) error {
	var held, link unix.Stat_t
	if err := unix.Fstat(fd, &held); err != nil {
		return fmt.Errorf("inspect held procfs descriptor directory: %w", err)
	}

	name := strconv.Itoa(fd)
	if err := unix.Fstatat(fd, name, &link, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("inspect procfs descriptor self-reference: %w", err)
	}

	if link.Mode&unix.S_IFMT != unix.S_IFLNK {
		return extension.Status(v1.Code_UNSUPPORTED, "procfs descriptor self-reference is not a link")
	}

	reflectedFD, err := unix.Openat(fd, name, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("verify procfs descriptor self-reference: %w", err)
	}

	var reflected unix.Stat_t
	statErr := unix.Fstat(reflectedFD, &reflected)
	if err = errors.Join(statErr, unix.Close(reflectedFD)); err != nil {
		return fmt.Errorf("inspect procfs descriptor self-reference: %w", err)
	}

	if held.Dev != reflected.Dev || held.Ino != reflected.Ino || reflected.Mode&unix.S_IFMT != unix.S_IFDIR {
		return extension.Status(v1.Code_UNSUPPORTED, "procfs descriptor namespace does not identify the held directory")
	}

	return nil
}

func linuxContentFilesystem(fd int) error {
	var filesystem unix.Statfs_t
	if err := unix.Fstatfs(fd, &filesystem); err != nil {
		return fmt.Errorf("inspect content filesystem: %w", err)
	}

	// Supported 64-bit Linux kernels expose known 32-bit magic values exactly.
	// Reject wider or negative unknown values instead of aliasing their low bits.
	if filesystem.Type < 0 || filesystem.Type > math.MaxUint32 {
		return extension.Status(v1.Code_UNSUPPORTED, "content reads are unsupported on this filesystem")
	}
	kind := uint32(filesystem.Type)
	if !linuxDataFilesystem(kind) {
		return extension.Status(v1.Code_UNSUPPORTED, "content reads are unsupported on this filesystem")
	}

	return nil
}

func linuxDataFilesystem(kind uint32) bool {
	// Network/FUSE providers remain trusted filesystem code. Their native calls
	// may block; this list promises neither interruptibility nor immutable data.
	switch kind {
	case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC,
		unix.OVERLAYFS_SUPER_MAGIC, unix.TMPFS_MAGIC, unix.RAMFS_MAGIC, unix.F2FS_SUPER_MAGIC,
		unix.EROFS_SUPER_MAGIC_V1, unix.SQUASHFS_MAGIC, unix.MSDOS_SUPER_MAGIC, unix.EXFAT_SUPER_MAGIC,
		unix.ISOFS_SUPER_MAGIC, unix.UDF_SUPER_MAGIC, unix.NILFS_SUPER_MAGIC, unix.REISERFS_SUPER_MAGIC,
		linuxHFSMagic, linuxHFSPlusMagic, linuxJFSMagic, linuxZFSMagic,
		unix.NFS_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, unix.SMB_SUPER_MAGIC,
		unix.FUSE_SUPER_MAGIC:
		return true
	default:
		return false
	}
}

func nativeMetadataFromStat(stat *unix.Stat_t) *v1.FilesystemMetadata {
	mode := stat.Mode & unixPermissionBits
	uid, gid := stat.Uid, stat.Gid
	links := widenUnsigned(stat.Nlink)
	identity := make([]byte, linuxIdentityBytes)
	binary.BigEndian.PutUint64(identity, stat.Dev)
	binary.BigEndian.PutUint64(identity[linuxIdentityInode:], stat.Ino)
	metadata := &v1.FilesystemMetadata{
		UnixMode: &mode,
		Uid:      &uid,
		Gid:      &gid,
		Links:    &links,
		Modified: posixTimestamp(stat.Mtim.Unix()),
		Changed:  posixTimestamp(stat.Ctim.Unix()),
		Identity: identity,
	}
	if stat.Size >= 0 {
		size := uint64(stat.Size)
		metadata.Size = &size
	}

	return metadata
}

// widenUnsigned makes the link-count width independent of the target architecture.
func widenUnsigned[T ~uint32 | ~uint64](value T) uint64 { return uint64(value) }
