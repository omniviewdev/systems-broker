//go:build darwin || linux

package packageowner

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	transportDirectoryFlags       = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY
	transportPrivateDirectoryMode = 0o700
)

func currentNativeUID() (uint32, error) {
	uid, effective := os.Getuid(), os.Geteuid()
	if uid <= 0 || effective <= 0 || uid != effective {
		return 0, extension.Status(
			v1.Code_POLICY_DENIED,
			"package owner requires the same non-root real and effective UID",
		)
	}
	nativeUID := uint64(uid)
	if nativeUID > math.MaxUint32 {
		return 0, extension.Status(v1.Code_UNSUPPORTED, "native UID exceeds the supported credential range")
	}
	return uint32(nativeUID), nil
}

func validateSocketPath(path string, reserveWorker bool) error {
	if _, err := currentNativeUID(); err != nil {
		return err
	}
	if err := validateTransportPath(path); err != nil {
		return err
	}
	limit := len(unix.RawSockaddrUnix{}.Path) - 1
	if !transportWorkerPathFits(path, limit, reserveWorker) {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package owner socket path exceeds native limit or leaves no room for its worker socket",
		)
	}
	return nil
}

// privateDirectory creates only the final named directory. Every component is
// opened without following links. Existing private directories are never chmodded.
func privateDirectory(path string, create bool) (err error) {
	uid, err := currentNativeUID()
	if err != nil {
		return err
	}
	if err = validateTransportPath(path); err != nil {
		return err
	}
	fd, err := unix.Open("/", transportDirectoryFlags, 0)
	if err != nil {
		return fmt.Errorf("open package owner directory root: %w", err)
	}
	defer func() { err = errors.Join(err, unix.Close(fd)) }()
	components := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for index, name := range components {
		next, openErr := openTransportDirectory(fd, name, uid, index == len(components)-1, create)
		if openErr != nil {
			return openErr
		}
		previous := fd
		fd = next
		if closeErr := unix.Close(previous); closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func openTransportDirectory(parent int, name string, uid uint32, last, create bool) (int, error) {
	next, err := unix.Openat(parent, name, transportDirectoryFlags, 0)
	if errors.Is(err, unix.ENOENT) && create && last {
		if mkdirErr := unix.Mkdirat(
			parent,
			name,
			transportPrivateDirectoryMode,
		); mkdirErr != nil &&
			!errors.Is(mkdirErr, unix.EEXIST) {
			return -1, fmt.Errorf("create private package owner directory: %w", mkdirErr)
		}
		next, err = unix.Openat(parent, name, transportDirectoryFlags, 0)
	}
	if err != nil {
		return -1, fmt.Errorf("open canonical package owner directory: %w", err)
	}
	var stamp unix.Stat_t
	if err = unix.Fstat(next, &stamp); err == nil {
		err = validateTransportDirectory(&stamp, uid, last)
	}
	if err != nil {
		return -1, errors.Join(err, unix.Close(next))
	}
	return next, nil
}

func validateTransportDirectory(stamp *unix.Stat_t, uid uint32, last bool) error {
	mode := uint32(stamp.Mode)
	if mode&unix.S_IFMT != unix.S_IFDIR || mode&0o6000 != 0 {
		return extension.Status(v1.Code_POLICY_DENIED, "package owner path is not a plain native directory")
	}
	if last {
		if stamp.Uid != uid || mode&0o7777 != transportPrivateDirectoryMode {
			return extension.Status(
				v1.Code_POLICY_DENIED,
				"package owner directory must be owned by the native UID with mode 0700",
			)
		}
		return nil
	}
	if stamp.Uid != 0 && stamp.Uid != uid || mode&0o022 != 0 && (stamp.Uid != 0 || mode&unix.S_ISVTX == 0) {
		return extension.Status(v1.Code_POLICY_DENIED, "package owner directory has an unsafe ancestor")
	}
	return nil
}

func validateSocketFile(path string) (os.FileInfo, error) {
	uid, err := currentNativeUID()
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect package owner socket: %w", err)
	}
	stamp, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stamp.Uid != uid || info.Mode()&os.ModeSocket == 0 ||
		info.Mode().Perm() != 0o600 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return nil, extension.Status(
			v1.Code_POLICY_DENIED,
			"package owner endpoint must be a native-UID-owned 0600 Unix socket",
		)
	}
	return info, nil
}

// authenticatePeer returns a kernel peer PID only after authenticating its UID.
// PID presence alone is not a worker creation identity or continuity proof.
func authenticatePeer(connection *net.UnixConn) (int, error) {
	uid, err := currentNativeUID()
	if err != nil {
		return 0, err
	}
	if connection == nil {
		return 0, extension.Status(v1.Code_INVALID_ARGUMENT, "native Unix peer connection is required")
	}
	raw, err := connection.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("open package owner peer credentials: %w", err)
	}
	var peerUID uint32
	var pid int
	var credentialErr error
	if err = raw.Control(
		func(fd uintptr) { peerUID, pid, credentialErr = nativePeerCredentials(int(fd)) },
	); err != nil {
		return 0, fmt.Errorf("read package owner peer credentials: %w", err)
	}
	if credentialErr != nil {
		return 0, fmt.Errorf("authenticate package owner peer: %w", credentialErr)
	}
	if peerUID != uid || peerUID == 0 || pid <= 0 {
		return 0, extension.Status(
			v1.Code_PERMISSION_DENIED,
			"package owner peer does not have the same non-root native UID",
		)
	}
	return pid, nil
}
