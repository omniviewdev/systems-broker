//go:build darwin

package filesystem

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	nativeRootFlags      = unixDirectoryFlags
	nativeTraversalFlags = unixDirectoryFlags
	darwinIdentityBytes  = 16
	darwinIdentityInode  = 4
	darwinIdentityGen    = 12
	darwinDeviceByteMask = 0xff
)

func openNativeRoot(path string) (nativeRoot, error) {
	file, err := openPOSIXRootDirectory(path)
	if err != nil {
		return nil, err
	}
	api, err := loadDarwinDirectoryAPI()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}

	root := &posixRoot{
		file: file,
		directoryReader: func(directory *os.File) (posixDirectoryReader, error) {
			return newPOSIXDirectoryReader(api, directory)
		},
		capabilities: nativeCapabilities{
			encoding: nativePOSIXEncoding,
			source:   "darwin/openat-nonblock-fstat",
		},
	}
	switch darwinContentFilesystem(int(file.Fd())) {
	case nil:
		root.capabilities.readSupported = true
		root.capabilities.readReason = "nonblocking opens and held-handle checks do not eliminate hostile device-open races"
	default:
		root.capabilities.readReason = "content reads are unsupported on this root filesystem"
	}
	return root, nil
}

func openNativeRegular(parentFD int, name string, _ *os.File) (*os.File, *v1.FilesystemMetadata, error) {
	var before unix.Stat_t
	if err := unix.Fstatat(parentFD, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, nil, fmt.Errorf("inspect filesystem content name: %w", err)
	}

	if before.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, nil, regularPOSIXRequired()
	}

	if err := darwinContentFilesystem(parentFD); err != nil {
		return nil, nil, err
	}

	// This intentionally supports ordinary APFS without MNT_NODEV, as VS Code
	// does. The precheck is not an atomic regular-only open: hostile privileged
	// device substitution can still invoke a device open before fstat rejects it.
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_NOCTTY
	fd, err := unix.Openat(parentFD, name, flags, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open filesystem content: %w", err)
	}

	var stat unix.Stat_t
	if err = unix.Fstat(fd, &stat); err != nil {
		return nil, nil, fmt.Errorf("inspect filesystem content handle: %w", errors.Join(err, unix.Close(fd)))
	}

	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, nil, errors.Join(regularPOSIXRequired(), unix.Close(fd))
	}

	if stat.Dev != before.Dev || stat.Ino != before.Ino || stat.Gen != before.Gen {
		identityErr := extension.Status(v1.Code_STALE_IDENTITY, "file identity changed while opening content")

		return nil, nil, errors.Join(identityErr, unix.Close(fd))
	}

	if err = darwinContentFilesystem(fd); err != nil {
		return nil, nil, errors.Join(err, unix.Close(fd))
	}

	metadata := nativeMetadataFromStat(&stat)

	return os.NewFile(uintptr(fd), "filesystem-content"), metadata, nil
}

func darwinContentFilesystem(fd int) error {
	var filesystem unix.Statfs_t
	if err := unix.Fstatfs(fd, &filesystem); err != nil {
		return fmt.Errorf("inspect content filesystem: %w", err)
	}

	length := bytes.IndexByte(filesystem.Fstypename[:], 0)
	if length < 0 {
		length = len(filesystem.Fstypename)
	}

	// Network and FUSE implementations remain trusted providers whose calls may
	// block. No nodev flag or stronger device-open guarantee is implied here.
	switch string(filesystem.Fstypename[:length]) {
	case "apfs", "hfs", "msdos", "exfat", "udf", "cd9660", "nfs", "smbfs", "osxfuse", "macfuse", "fusefs":
		return nil
	default:
		return extension.Status(v1.Code_UNSUPPORTED, "content reads are unsupported on this filesystem")
	}
}

func nativeMetadataFromStat(stat *unix.Stat_t) *v1.FilesystemMetadata {
	mode := uint32(stat.Mode) & unixPermissionBits
	uid, gid := stat.Uid, stat.Gid
	links := uint64(stat.Nlink)
	identity := make([]byte, darwinIdentityBytes)
	// Darwin dev_t carries a full 32-bit identity in a signed integer.
	identity[0] = byte(stat.Dev >> 24 & darwinDeviceByteMask)
	identity[1] = byte(stat.Dev >> 16 & darwinDeviceByteMask)
	identity[2] = byte(stat.Dev >> 8 & darwinDeviceByteMask)
	identity[3] = byte(stat.Dev & darwinDeviceByteMask)
	binary.BigEndian.PutUint64(identity[darwinIdentityInode:], stat.Ino)
	binary.BigEndian.PutUint32(identity[darwinIdentityGen:], stat.Gen)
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

	// Filesystems without birth-time support can return the zero sentinel.
	if stat.Btim.Sec != 0 || stat.Btim.Nsec != 0 {
		metadata.Created = posixTimestamp(stat.Btim.Unix())
	}

	return metadata
}
