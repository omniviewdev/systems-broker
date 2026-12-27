package policyengine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxprocess"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// Native transport limits.
const (
	maxDirectoryEntries = 4096
	lengthPrefixBytes   = 4
	cephErrorPrefix     = "ERROR: "
	groupWrite          = 0o020
	otherWrite          = 0o002
)

// deniedFilesystems are kernel interfaces a file source never reads, even
// when bind-mounted elsewhere. Kernel data belongs to native core probes.
func deniedFilesystems() []int64 {
	return []int64{
		unix.PROC_SUPER_MAGIC, unix.SYSFS_MAGIC, unix.CGROUP_SUPER_MAGIC, unix.CGROUP2_SUPER_MAGIC,
		unix.DEBUGFS_MAGIC, unix.SECURITYFS_MAGIC, unix.TRACEFS_MAGIC, unix.BPF_FS_MAGIC, unix.DEVPTS_SUPER_MAGIC,
		unix.EFIVARFS_MAGIC, unix.PSTOREFS_MAGIC, unix.SELINUX_MAGIC, unix.BINFMTFS_MAGIC,
		unix.HUGETLBFS_MAGIC, unix.NSFS_MAGIC,
	}
}

// deniedDeviceRoots are mount points whose device numbers a file source never
// reads from; a bind mount keeps its source's device number.
func deniedDeviceRoots() []string {
	return []string{"/proc", "/sys", "/dev", "/dev/shm", "/dev/pts", "/run/credentials"}
}

type native struct {
	mu         sync.Mutex
	stuck      map[string]bool // file paths with a read that has not ended
	deviceOnce sync.Once
	devices    []uint64
	connect    func(ctx context.Context, path string, timeout time.Duration) (*net.UnixConn, error)
	reference  func(ctx context.Context, pid uint32) (*v1.ProcessRef, error)
}

// NativeTransport returns the Linux transport: rooted no-follow discovery,
// file reads checked for type, owner, file system and device, and admin
// socket exchanges checked for socket owner and peer credentials.
func NativeTransport() Transport {
	return &native{connect: dialUnix, reference: linuxprocess.Reference, stuck: map[string]bool{}}
}

func dialUnix(ctx context.Context, path string, timeout time.Duration) (*net.UnixConn, error) {
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("not a unix connection")
	}
	return unixConn, nil
}

func fetchError(code pb.LimitationCode) error { return &policy.FetchError{Code: code} }

func (n *native) deniedDevice(device uint64) bool {
	n.deviceOnce.Do(func() {
		for _, root := range deniedDeviceRoots() {
			if mountedDevice, mounted := mountDevice(root); mounted {
				n.devices = append(n.devices, mountedDevice)
			}
		}
	})
	return slices.Contains(n.devices, device)
}

// mountDevice returns the device of a directory that is its own mount. A
// plain directory, such as /run/credentials on the /run file system, shares
// its parent's device; refusing that device would refuse its parent too.
func mountDevice(root string) (uint64, bool) {
	var stat, parent unix.Stat_t
	if unix.Stat(root, &stat) != nil || unix.Stat(filepath.Dir(root), &parent) != nil {
		return 0, false
	}
	return stat.Dev, root == "/" || stat.Dev != parent.Dev
}

// Endpoint resolves the directory of a path, so two spellings of one socket
// share one cache entry and one serialization slot.
func (n *native) Endpoint(path string) string {
	dir, name := filepath.Split(path)
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return path
	}
	return filepath.Join(canonical, name)
}

// trustedGroups returns root's group and the primary groups of the granted
// owners. Ceph keeps /run/ceph as ceph:ceph 0770, so the daemon's own group
// may write a directory; members of it already act as the daemon.
func trustedGroups(uids []uint32) []uint32 {
	groups := []uint32{0}
	for _, uid := range uids {
		account, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
		if err != nil {
			continue
		}
		if gid, parseErr := strconv.ParseUint(account.Gid, 10, 32); parseErr == nil {
			groups = append(groups, uint32(gid))
		}
	}
	return groups
}

// secureDirectory resolves dir and proves that only root, a granted owner or
// their primary group can change it or any directory above it: every
// symbolic link on the way is root-owned, and every directory is owned by
// root or a granted owner, writable by its group only when that group is
// trusted, and writable by others only when sticky.
func secureDirectory(dir string, uids []uint32) (string, bool) {
	clean := filepath.Clean(dir)
	if !filepath.IsAbs(clean) || policy.DeniedPath(clean) != "" || !linksRootOwned(clean) {
		return "", false
	}
	canonical, err := filepath.EvalSymlinks(clean)
	if err != nil || policy.DeniedPath(canonical) != "" || !ancestorsTrusted(canonical, uids) {
		return "", false
	}
	var fsStat unix.Statfs_t
	if unix.Statfs(canonical, &fsStat) != nil || slices.Contains(deniedFilesystems(), fsType(&fsStat)) {
		return "", false
	}
	return canonical, true
}

// fsType widens the file system magic, which is int32 on some architectures.
func fsType(stat *unix.Statfs_t) int64 {
	return int64(stat.Type) //nolint:unconvert // int32 on 32-bit architectures
}

// linksRootOwned reports whether every symbolic link on a path is root-owned.
func linksRootOwned(clean string) bool {
	current := "/"
	for part := range strings.SplitSeq(strings.TrimPrefix(clean, "/"), "/") {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		var stat unix.Stat_t
		if unix.Lstat(current, &stat) != nil || (stat.Mode&unix.S_IFMT == unix.S_IFLNK && stat.Uid != 0) {
			return false
		}
	}
	return true
}

// ancestorsTrusted checks a resolved directory and every directory above it.
func ancestorsTrusted(canonical string, uids []uint32) bool {
	groups := sync.OnceValue(func() []uint32 { return trustedGroups(uids) })
	for current := canonical; ; current = filepath.Dir(current) {
		var stat unix.Stat_t
		if unix.Lstat(current, &stat) != nil || !trustedDirectory(&stat, uids, groups) {
			return false
		}
		if current == "/" {
			return true
		}
	}
}

// trustedDirectory reports whether only root, a granted owner or a trusted
// group can change a directory: owned by root or a granted owner, writable
// by its group only when the group is trusted, by others only when sticky.
func trustedDirectory(stat *unix.Stat_t, uids []uint32, groups func() []uint32) bool {
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || (stat.Uid != 0 && !slices.Contains(uids, stat.Uid)) {
		return false
	}
	if stat.Mode&unix.S_ISVTX != 0 {
		return true
	}
	if stat.Mode&otherWrite != 0 {
		return false
	}
	return stat.Mode&groupWrite == 0 || slices.Contains(groups(), stat.Gid)
}

// Discover expands the source's globs over checked directories. Entries that
// are not the expected type, are owned by someone else, or are refused by
// path, carry a Problem. Sockets are connected once to read the peer.
func (n *native) Discover(ctx context.Context, source *policy.Source, uids []uint32) ([]policy.Instance, error) {
	var insecure []string
	readDir := func(dir string) ([]string, error) {
		canonical, ok := secureDirectory(dir, uids)
		if !ok {
			if _, err := os.Lstat(dir); err == nil {
				insecure = append(insecure, strings.TrimSuffix(dir, "/"))
			}
			return nil, fs.ErrPermission
		}
		return listDirectory(canonical)
	}
	paths, _, err := source.Expand(readDir, source.MaxInstances()+1)
	if err != nil {
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_INSTANCE_LIMIT)
	}
	instances := make([]policy.Instance, 0, len(paths)+len(insecure))
	for _, dir := range insecure {
		instances = append(instances, policy.Instance{Path: dir, Problem: pb.LimitationCode_LIMITATION_CODE_DENIED})
	}
	for _, path := range paths {
		if ctx.Err() != nil {
			return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_TIMEOUT)
		}
		instance := policy.Instance{Path: path}
		_, code := inspect(path, source.Kind(), uids)
		switch {
		case code == pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE:
			continue // absent: nothing to report
		case code != pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED:
			instance.Problem = code
		case source.Kind() == pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET:
			instance.Peer, instance.Problem = n.peer(ctx, source, path, uids)
		}
		instances = append(instances, instance)
	}
	return instances, nil
}

func listDirectory(dir string) ([]string, error) {
	handle, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	names, err := handle.Readdirnames(maxDirectoryEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(names) > maxDirectoryEntries {
		return nil, fs.ErrInvalid
	}
	return names, nil
}

// inspect checks one endpoint without following it: a secure directory, a
// path the engine may read, the expected type, and a granted owner. It
// returns the canonical path. UNAVAILABLE means the endpoint does not exist.
func inspect(path string, kind pb.SourceKind, uids []uint32) (string, pb.LimitationCode) {
	dir, name := filepath.Split(path)
	canonicalDir, ok := secureDirectory(dir, uids)
	if !ok {
		return "", pb.LimitationCode_LIMITATION_CODE_DENIED
	}
	canonical := filepath.Join(canonicalDir, name)
	if policy.DeniedPath(canonical) != "" {
		return "", pb.LimitationCode_LIMITATION_CODE_DENIED
	}
	var stat unix.Stat_t
	if err := unix.Lstat(canonical, &stat); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return "", pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
		}
		return "", pb.LimitationCode_LIMITATION_CODE_DENIED
	}
	want := uint32(unix.S_IFREG)
	if kind == pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET {
		want = unix.S_IFSOCK
	}
	if stat.Mode&unix.S_IFMT != want || !slices.Contains(uids, stat.Uid) {
		return "", pb.LimitationCode_LIMITATION_CODE_DENIED
	}
	return canonical, pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED
}

// peer connects once to read the process behind a socket. The peer's user
// must be a granted owner.
func (n *native) peer(ctx context.Context, source *policy.Source, path string, uids []uint32) (
	*v1.ProcessRef, pb.LimitationCode,
) {
	connect, _, _ := source.Timeouts()
	conn, code := n.dial(ctx, path, connect, uids)
	if conn == nil {
		return nil, code
	}
	defer conn.Close()
	ref, code := n.peerReference(ctx, conn, uids)
	return ref, code
}

func (n *native) dial(ctx context.Context, path string, timeout time.Duration, uids []uint32) (
	*net.UnixConn, pb.LimitationCode,
) {
	canonical, code := inspect(path, pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET, uids)
	if code != pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
		return nil, code
	}
	var before unix.Stat_t
	if unix.Lstat(canonical, &before) != nil {
		return nil, pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
	}
	conn, err := n.connect(ctx, canonical, timeout)
	if err != nil {
		return nil, dialCode(err)
	}
	// The path must still be the same socket after connecting; a swap in
	// between needs write access to a directory only root or an owner holds.
	var after unix.Stat_t
	if unix.Lstat(canonical, &after) != nil || after.Dev != before.Dev || after.Ino != before.Ino ||
		after.Mode&unix.S_IFMT != unix.S_IFSOCK {
		_ = conn.Close()
		return nil, pb.LimitationCode_LIMITATION_CODE_DENIED
	}
	return conn, pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED
}

func dialCode(err error) pb.LimitationCode {
	var netErr net.Error
	switch {
	case errors.As(err, &netErr) && netErr.Timeout(), errors.Is(err, context.DeadlineExceeded):
		return pb.LimitationCode_LIMITATION_CODE_TIMEOUT
	case errors.Is(err, syscall.EAGAIN):
		return pb.LimitationCode_LIMITATION_CODE_BUSY
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return pb.LimitationCode_LIMITATION_CODE_DENIED
	default:
		return pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
	}
}

func (n *native) peerReference(ctx context.Context, conn *net.UnixConn, uids []uint32) (
	*v1.ProcessRef, pb.LimitationCode,
) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
	}
	var credentials *unix.Ucred
	var credentialErr error
	if err = raw.Control(func(fd uintptr) {
		credentials, credentialErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil || credentialErr != nil || credentials.Pid <= 0 {
		return nil, pb.LimitationCode_LIMITATION_CODE_DENIED
	}
	if !slices.Contains(uids, credentials.Uid) {
		return nil, pb.LimitationCode_LIMITATION_CODE_DENIED
	}
	ref, err := n.reference(ctx, uint32(credentials.Pid))
	if err != nil {
		return nil, pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
	}
	return ref, pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED
}

// Exchange reads a file or runs one admin socket command.
func (n *native) Exchange(ctx context.Context, request *policy.Request, instance *policy.Instance,
	uids []uint32, limits Limits, reserve func(int64) error,
) ([]byte, error) {
	if request.Source().Kind() == pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET {
		return n.exchangeSocket(ctx, request, instance, uids, limits, reserve)
	}
	return n.readFile(ctx, instance.Path, uids, limits, reserve)
}

type readResult struct {
	data []byte
	err  error
}

// readFile reads a file within the request deadline. A read that does not
// end in time, as on a hung FUSE or NFS mount or pmxcfs, answers TIMEOUT
// and marks the path stuck: no second read starts on it until the first
// one ends.
func (n *native) readFile(ctx context.Context, path string, uids []uint32, limits Limits,
	reserve func(int64) error,
) ([]byte, error) {
	limit := int64(limits.MaxBytes) //nolint:gosec // response caps are at most 8 MiB
	// The stuck mark and the exchange lock name a path alike: by its resolved directory.
	return n.readWith(ctx, n.Endpoint(path), limits, reserve,
		func() ([]byte, error) { return n.readFileNow(path, uids, limit) })
}

func (n *native) readWith(ctx context.Context, path string, limits Limits, reserve func(int64) error,
	read func() ([]byte, error),
) ([]byte, error) {
	limit := int64(limits.MaxBytes) //nolint:gosec // response caps are at most 8 MiB
	n.mu.Lock()
	if n.stuck[path] {
		n.mu.Unlock()
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_TIMEOUT)
	}
	n.mu.Unlock()
	if err := reserve(limit + 1); err != nil {
		return nil, err
	}
	done := make(chan readResult, 1)
	go func() {
		data, err := read()
		done <- readResult{data: data, err: err}
		n.mu.Lock()
		delete(n.stuck, path)
		n.mu.Unlock()
	}()
	timer := time.NewTimer(limits.Request)
	defer timer.Stop()
	select {
	case result := <-done:
		return result.data, result.err
	case <-timer.C:
	case <-ctx.Done():
	}
	n.mu.Lock()
	select {
	case result := <-done:
		n.mu.Unlock()
		return result.data, result.err
	default:
		n.stuck[path] = true
	}
	n.mu.Unlock()
	return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_TIMEOUT)
}

func (n *native) readFileNow(path string, uids []uint32, limit int64) ([]byte, error) {
	canonical, code := inspect(path, pb.SourceKind_SOURCE_KIND_FILE, uids)
	if code != pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
		return nil, fetchError(code)
	}
	root, err := os.OpenRoot(filepath.Dir(canonical))
	if err != nil {
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_DENIED)
	}
	defer root.Close()
	file, err := root.OpenFile(filepath.Base(canonical), os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_DENIED)
	}
	defer file.Close()
	if code = n.checkOpenFile(file, uids); code != pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
		return nil, fetchError(code)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	switch {
	case err != nil:
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE)
	case int64(len(data)) > limit:
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_TOO_LARGE)
	}
	return data, nil
}

// checkOpenFile proves the opened file is a regular file of a granted owner,
// not on a kernel interface file system and not on the device of /proc,
// /sys or /dev, which catches bind mounts of those trees.
func (n *native) checkOpenFile(file *os.File, uids []uint32) pb.LimitationCode {
	var stat unix.Stat_t
	var fsStat unix.Statfs_t
	fd := int(file.Fd())
	if unix.Fstat(fd, &stat) != nil || unix.Fstatfs(fd, &fsStat) != nil {
		return pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || !slices.Contains(uids, stat.Uid) ||
		slices.Contains(deniedFilesystems(), fsType(&fsStat)) || n.deniedDevice(stat.Dev) {
		return pb.LimitationCode_LIMITATION_CODE_DENIED
	}
	return pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED
}

// exchangeSocket sends the catalog request and reads Ceph's 4-byte
// big-endian length and body (src/pybind/ceph_daemon.py do_sockio). The
// length is checked against the cap before anything is allocated.
func (n *native) exchangeSocket(ctx context.Context, request *policy.Request, instance *policy.Instance,
	uids []uint32, limits Limits, reserve func(int64) error,
) ([]byte, error) {
	connect, timeout, hold := limits.Connect, limits.Request, limits.Hold
	conn, code := n.dial(ctx, instance.Path, connect, uids)
	if conn == nil {
		return nil, fetchError(code)
	}
	defer conn.Close()
	ref, code := n.peerReference(ctx, conn, uids)
	if ref == nil {
		return nil, fetchError(code)
	}
	if instance.Peer != nil && ref.GetStartToken() != instance.Peer.GetStartToken() {
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_PARTIAL)
	}
	deadline := time.Now().Add(min(timeout, hold))
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE)
	}
	if _, err := conn.Write(request.Bytes()); err != nil {
		return nil, fetchError(ioCode(err))
	}
	var prefix [lengthPrefixBytes]byte
	if _, err := io.ReadFull(conn, prefix[:]); err != nil {
		return nil, fetchError(ioCode(err))
	}
	length := binary.BigEndian.Uint32(prefix[:])
	if uint64(length) > limits.MaxBytes {
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_TOO_LARGE)
	}
	if err := reserve(int64(length)); err != nil {
		return nil, err
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(conn, body); err != nil {
		return nil, fetchError(ioCode(err))
	}
	if bytes.HasPrefix(body, []byte(cephErrorPrefix)) {
		return nil, fetchError(pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE)
	}
	return body, nil
}

func ioCode(err error) pb.LimitationCode {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return pb.LimitationCode_LIMITATION_CODE_TIMEOUT
	}
	return pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
}

// SupportedHost reports whether this platform has proven policy sources.
func SupportedHost() bool { return true }
