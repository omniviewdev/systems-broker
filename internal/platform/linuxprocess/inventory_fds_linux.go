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
	files := result.GetSection() == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
	if files {
		result.Files = make([]*v1.ProcessFile, 0, min(len(numbers), limit))
	}
	var sockets []selectedSocket
	var link, check [maxLinkBytes + 1]byte
	var denied int
	for _, number := range numbers {
		if errErr := s.ctx.Err(); errErr != nil {
			return errErr
		}
		value, readFDLinkErr := s.readFDLink(dirFD, number.name, link[:])
		if readFDLinkErr != nil {
			if errors.Is(readFDLinkErr, errLimit) {
				result.Truncated = true
				break
			}
			if errors.Is(readFDLinkErr, fs.ErrPermission) {
				denied++
			}
			result.Skipped++
			continue
		}
		socket := selectedSocket{number: number}
		if bytes.HasPrefix(value, []byte("socket:[")) {
			socket.inode, readFDLinkErr = procObjectInode(value, "socket")
			if readFDLinkErr == nil {
				socket.protocol, readFDLinkErr = fdSocketProtocol(dirFD, number.name)
			}
			if readFDLinkErr != nil {
				result.Skipped++
				continue
			}
		}
		if files == socket.protocol.internet() {
			continue
		}
		if len(result.GetFiles()) == limit || !files && len(sockets) == limit {
			result.Truncated = true
			break
		}
		if !files {
			sockets = append(sockets, socket)
			continue
		}
		row, readFDLinkErr := s.inventoryFile(target, dirFD, number, value, check[:], socket)
		if errors.Is(readFDLinkErr, errLimit) {
			result.Truncated = true
			break
		}
		if readFDLinkErr != nil {
			result.Skipped++
			continue
		}
		result.Files = append(result.Files, row)
		if socket.protocol == socketUnix {
			socket.file = row
			sockets = append(sockets, socket)
		}
	}
	if denied != 0 && denied == len(numbers) {
		return extension.Status(v1.Code_PERMISSION_DENIED, "selected process descriptor links are not readable")
	}
	if len(sockets) == 0 {
		return nil
	}
	if files {
		s.inventoryUnixPaths(target, dirFD, sockets, check[:])
		return nil
	}
	return s.inventoryConnections(target, dirFD, sockets, check[:], result)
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
	kind, inode, offsetMeaningful, err := fdKind(dir, number.name, link, socket)
	if err != nil {
		return nil, err
	}
	data, err := s.read(target, "fdinfo/"+number.name, inventoryFDInfoBytes)
	// Epoll and similar descriptors can append long detail tables. Their open
	// flags, position, and inode are in the fixed header, not in those tables.
	if err != nil && (!errors.Is(err, errLimit) || len(data) <= inventoryFDInfoBytes) {
		return nil, err
	}
	info, err := parseFDInfo(data)
	if err != nil {
		return nil, err
	}
	if info.inode != 0 && inode != 0 && info.inode != inode {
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
	row := &v1.ProcessFile{Fd: number.id, Kind: kind, Flags: &info.flags, AccessMode: fileAccessMode(info.flags)}
	if len(link) > 0 && link[0] == '/' && utf8.Valid(link) {
		row.Path = new(string(link))
	}
	if offsetMeaningful && info.flags&unix.O_PATH == 0 {
		row.Offset = &info.position
	}
	return row, nil
}

func fdKind(
	dir int,
	name string,
	link []byte,
	socket selectedSocket,
) (string, uint64, bool, error) {
	if socket.inode != 0 {
		if socket.protocol == socketUnix {
			return "unix-socket", socket.inode, false, nil
		}
		return "socket", socket.inode, false, nil
	}
	if bytes.HasPrefix(link, []byte("pipe:[")) {
		inode, inodeErr := procObjectInode(link, "pipe")
		return "pipe", inode, false, inodeErr
	}
	if bytes.HasPrefix(link, []byte("anon_inode:")) {
		return "anon-inode", 0, false, nil
	}
	// stat follows this trusted procfs magic link to the existing descriptor's
	// inode. It never resolves the observed pathname or opens the underlying file.
	var stat unix.Stat_t
	if statErr := unix.Fstatat(dir, name, &stat, 0); statErr != nil {
		return "", 0, false, statErr
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		return "file", stat.Ino, true, nil
	case unix.S_IFDIR:
		return "directory", stat.Ino, true, nil
	case unix.S_IFBLK:
		return "block-device", stat.Ino, true, nil
	case unix.S_IFCHR:
		return "character-device", stat.Ino, true, nil
	case unix.S_IFLNK:
		return "symlink", stat.Ino, false, nil
	case unix.S_IFIFO:
		return "fifo", stat.Ino, false, nil
	case unix.S_IFSOCK:
		return "socket", stat.Ino, false, nil
	default:
		return "unknown", stat.Ino, false, nil
	}
}

type fdInfo struct {
	position int64
	flags    uint32
	inode    uint64
}

func parseFDInfo(data []byte) (fdInfo, error) {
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
		}
		if err != nil {
			return fdInfo{}, errMalformed
		}
		if havePosition && haveFlags && info.inode != 0 {
			break
		}
	}
	if !havePosition || !haveFlags {
		return fdInfo{}, errMalformed
	}
	return info, nil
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
