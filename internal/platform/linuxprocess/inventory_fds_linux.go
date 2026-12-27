//go:build linux

package linuxprocess

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	inventoryFDLimit     = 2048
	inventoryFDInfoBytes = 4096
)

type socketProtocol uint8

const (
	socketOther socketProtocol = iota
	socketTCP4
	socketTCP6
	socketUDP4
	socketUDP6
	socketUnix
)

func (p socketProtocol) internet() bool { return p >= socketTCP4 && p <= socketUDP6 }

type selectedSocket struct {
	number   procNumber
	inode    uint64
	protocol socketProtocol
	file     *v1.ProcessFile
}

// fdInventory is the state of one pass over a process descriptor table.
type fdInventory struct {
	target  *os.Root
	dirFD   int
	result  *v1.ProcessInventory
	limit   int
	files   bool
	sockets []selectedSocket
	denied  int
}

func (s *scan) inventoryFDs(target *os.Root, result *v1.ProcessInventory, limit int) error {
	dir, err := target.Open("fd")
	if err != nil {
		return nativeError(s.ctx, err, "open selected process descriptor table")
	}
	defer dir.Close()
	dirFD := int(dir.Fd())
	if err = selectedProcFilesystem(dirFD); err != nil {
		return nativeError(s.ctx, err, "verify selected process descriptor table")
	}
	numbers, truncated, err := procNumbers(s.ctx, dir, inventoryFDLimit)
	if err != nil {
		return nativeError(s.ctx, err, "list selected process descriptors")
	}
	result.Truncated = truncated
	inv := fdInventory{
		target: target, dirFD: dirFD, result: result, limit: limit,
		files: result.GetSection() == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES,
	}
	if inv.files {
		result.Files = make([]*v1.ProcessFile, 0, min(len(numbers), limit))
	}
	var link, check [maxLinkBytes + 1]byte
	for _, number := range numbers {
		if errErr := s.ctx.Err(); errErr != nil {
			return errErr
		}
		if s.inventoryFDEntry(&inv, number, link[:], check[:]) {
			break
		}
	}
	if inv.denied != 0 && inv.denied == len(numbers) {
		return extension.Status(v1.Code_PERMISSION_DENIED, "selected process descriptor links are not readable")
	}
	if len(inv.sockets) == 0 {
		return nil
	}
	if inv.files {
		s.inventoryUnixPaths(target, dirFD, inv.sockets, check[:])
		return nil
	}
	return s.inventoryConnections(target, dirFD, inv.sockets, check[:], result)
}

// inventoryFDEntry classifies one descriptor and records it in the section
// being inventoried. It reports whether the pass must stop.
func (s *scan) inventoryFDEntry(inv *fdInventory, number procNumber, link, check []byte) bool {
	value, err := s.readFDLink(inv.dirFD, number.name, link)
	if err != nil {
		if errors.Is(err, errLimit) {
			inv.result.Truncated = true
			return true
		}
		if errors.Is(err, fs.ErrPermission) {
			inv.denied++
		}
		inv.result.Skipped++
		return false
	}
	socket := selectedSocket{number: number}
	if bytes.HasPrefix(value, []byte("socket:[")) {
		socket.inode, err = procObjectInode(value, "socket")
		if err == nil {
			socket.protocol, err = fdSocketProtocol(inv.dirFD, number.name)
		}
		if err != nil {
			inv.result.Skipped++
			return false
		}
	}
	if inv.files == socket.protocol.internet() {
		return false
	}
	if len(inv.result.GetFiles()) == inv.limit || !inv.files && len(inv.sockets) == inv.limit {
		inv.result.Truncated = true
		return true
	}
	if !inv.files {
		inv.sockets = append(inv.sockets, socket)
		return false
	}
	row, err := s.inventoryFile(inv.target, inv.dirFD, number, value, check, socket)
	if errors.Is(err, errLimit) {
		inv.result.Truncated = true
		return true
	}
	if err != nil {
		inv.result.Skipped++
		return false
	}
	inv.result.Files = append(inv.result.Files, row)
	if socket.protocol == socketUnix {
		socket.file = row
		inv.sockets = append(inv.sockets, socket)
	}
	return false
}

func selectedProcFilesystem(fd int) error {
	var stat unix.Statfs_t
	if err := unix.Fstatfs(fd, &stat); err != nil {
		return err
	}
	if stat.Type != unix.PROC_SUPER_MAGIC {
		return unix.EOPNOTSUPP
	}
	return nil
}

func (s *scan) readFDLink(dir int, name string, buffer []byte) ([]byte, error) {
	if s.remaining <= 0 {
		return nil, errLimit
	}
	n, err := unix.Readlinkat(dir, name, buffer[:min(len(buffer), s.remaining+1)])
	if err != nil {
		return nil, err
	}
	if n == len(buffer) || n > s.remaining {
		return nil, errLimit
	}
	s.remaining -= n
	return buffer[:n], nil
}

func fdSocketProtocol(dir int, name string) (socketProtocol, error) {
	// Linux exposes the kernel protocol name on the socket inode. This follows
	// the procfs descriptor link without opening or duplicating the socket.
	path := "/proc/self/fd/" + strconv.Itoa(dir) + "/" + name
	var buffer [64]byte
	n, err := unix.Getxattr(path, "system.sockprotoname", buffer[:])
	if err != nil {
		return socketOther, err
	}
	switch string(bytes.TrimSuffix(buffer[:n], []byte{0})) {
	case "TCP", "MPTCP":
		return socketTCP4, nil
	case "TCPv6", "MPTCPv6":
		return socketTCP6, nil
	case "UDP":
		return socketUDP4, nil
	case "UDPv6":
		return socketUDP6, nil
	case "UNIX", "UNIX-STREAM":
		return socketUnix, nil
	default:
		return socketOther, nil
	}
}

func (s *scan) inventoryFile(
	target *os.Root, dir int, number procNumber, link, check []byte, socket selectedSocket,
) (*v1.ProcessFile, error) {
	class, err := fdKind(dir, number.name, link, socket)
	if err != nil {
		return nil, err
	}
	data, err := s.read(target, "fdinfo/"+number.name, inventoryFDInfoBytes)
	// Epoll and similar descriptors can append long detail tables. Their open
	// flags, position, and inode are in the fixed header, not in those tables.
	if err != nil && (!errors.Is(err, errLimit) || len(data) <= inventoryFDInfoBytes) {
		return nil, err
	}
	// TUN/TAP descriptors append their attached interface after the header.
	character := class.mode == unix.S_IFCHR
	info, err := parseFDInfo(data, character)
	if err != nil {
		return nil, err
	}
	if info.inode != 0 && class.inode != 0 && info.inode != class.inode {
		return nil, errChanged
	}
	if current, readFDLinkErr := s.readFDLink(
		dir,
		number.name,
		check,
	); readFDLinkErr != nil ||
		!bytes.Equal(current, link) {
		if readFDLinkErr != nil {
			return nil, readFDLinkErr
		}
		return nil, errChanged
	}
	row := &v1.ProcessFile{Fd: number.id, Kind: class.kind, Flags: &info.flags, AccessMode: fileAccessMode(info.flags)}
	if len(link) > 0 && link[0] == '/' && utf8.Valid(link) {
		row.Path = new(string(link))
	}
	if class.offset && info.flags&unix.O_PATH == 0 {
		row.Offset = &info.position
	}
	class.describe(row, link)
	if character && info.tun != "" {
		row.TunInterface = &info.tun
	}
	return row, nil
}

// fdClass is a descriptor's native class. Device numbers come from the stat of
// the descriptor's own inode, never from the observed pathname.
type fdClass struct {
	kind         string
	inode        uint64
	offset, stat bool
	mode         uint32
	dev, rdev    uint64
}

func (c fdClass) describe(row *v1.ProcessFile, link []byte) {
	if c.stat {
		row.FilesystemDeviceMajor, row.FilesystemDeviceMinor = new(unix.Major(c.dev)), new(unix.Minor(c.dev))
		if c.mode == unix.S_IFBLK || c.mode == unix.S_IFCHR {
			row.DeviceMajor, row.DeviceMinor = new(unix.Major(c.rdev)), new(unix.Minor(c.rdev))
		}
	}
	if anon, ok := anonInodeType(link); ok {
		row.AnonInodeType = &anon
	}
}

// anonInodeType extracts the class of "anon_inode:[eventfd]" or "anon_inode:kvm-vm".
func anonInodeType(link []byte) (string, bool) {
	name, ok := bytes.CutPrefix(link, []byte("anon_inode:"))
	if !ok {
		return "", false
	}
	if inner, bracketed := bytes.CutPrefix(name, []byte{'['}); bracketed {
		name, ok = bytes.CutSuffix(inner, []byte{']'})
	}
	if !ok || !printableName(name, processinventory.MaxAnonInodeTypeBytes) {
		return "", false
	}
	return string(name), true
}

func printableName(name []byte, limit int) bool {
	if len(name) == 0 || len(name) > limit {
		return false
	}
	for _, c := range name {
		if c <= ' ' || c >= 0x7f {
			return false
		}
	}
	return true
}

func fdKind(dir int, name string, link []byte, socket selectedSocket) (fdClass, error) {
	if socket.inode != 0 {
		if socket.protocol == socketUnix {
			return fdClass{kind: "unix-socket", inode: socket.inode}, nil
		}
		return fdClass{kind: "socket", inode: socket.inode}, nil
	}
	if bytes.HasPrefix(link, []byte("pipe:[")) {
		inode, err := procObjectInode(link, "pipe")
		return fdClass{kind: "pipe", inode: inode}, err
	}
	if bytes.HasPrefix(link, []byte("anon_inode:")) {
		return fdClass{kind: "anon-inode"}, nil
	}
	// stat follows this trusted procfs magic link to the existing descriptor's
	// inode. It never resolves the observed pathname or opens the underlying file.
	var stat unix.Stat_t
	if err := unix.Fstatat(dir, name, &stat, 0); err != nil {
		return fdClass{}, err
	}
	class := fdClass{inode: stat.Ino, stat: true, mode: stat.Mode & unix.S_IFMT, dev: stat.Dev, rdev: stat.Rdev}
	switch class.mode {
	case unix.S_IFREG:
		class.kind, class.offset = "file", true
	case unix.S_IFDIR:
		class.kind, class.offset = "directory", true
	case unix.S_IFBLK:
		class.kind, class.offset = "block-device", true
	case unix.S_IFCHR:
		class.kind, class.offset = "character-device", true
	case unix.S_IFLNK:
		class.kind = "symlink"
	case unix.S_IFIFO:
		class.kind = "fifo"
	case unix.S_IFSOCK:
		class.kind = "socket"
	default:
		class.kind = "unknown"
	}
	return class, nil
}

type fdInfo struct {
	position int64
	flags    uint32
	inode    uint64
	tun      string
}

// parseFDInfo reads the fixed fdinfo header. With wantInterface it also reads the
// "iff" line that Linux appends for a TUN/TAP descriptor attached to an interface.
func parseFDInfo(data []byte, wantInterface bool) (fdInfo, error) {
	var info fdInfo
	var havePosition, haveFlags bool
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		key, value, ok := bytes.Cut(line, []byte{':'})
		if !ok {
			continue
		}
		value = bytes.TrimSpace(value)
		var err error
		switch string(key) {
		case "pos":
			info.position, err = strconv.ParseInt(string(value), 10, 64)
			havePosition = true
		case "flags":
			var flags uint64
			flags, err = strconv.ParseUint(string(value), 8, 32)
			info.flags, haveFlags = uint32(flags), true
		case "ino":
			info.inode, err = decimal(value)
		case "iff":
			if wantInterface && info.tun == "" && validInterfaceName(value) {
				info.tun = string(value)
			}
		}
		if err != nil {
			return fdInfo{}, errMalformed
		}
		if havePosition && haveFlags && info.inode != 0 && (!wantInterface || info.tun != "") {
			break
		}
	}
	if !havePosition || !haveFlags {
		return fdInfo{}, errMalformed
	}
	return info, nil
}

func validInterfaceName(name []byte) bool {
	return printableName(name, processinventory.MaxTunInterfaceBytes) && bytes.IndexByte(name, '/') < 0 &&
		string(name) != "." && string(name) != ".."
}

func fileAccessMode(flags uint32) v1.ProcessFileAccessMode {
	if flags&unix.O_PATH == 0 {
		switch flags & unix.O_ACCMODE {
		case unix.O_RDONLY:
			return v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_ONLY
		case unix.O_WRONLY:
			return v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_WRITE_ONLY
		case unix.O_RDWR:
			return v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_WRITE
		}
	}
	return v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_UNSPECIFIED
}
