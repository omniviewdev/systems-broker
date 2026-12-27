//go:build darwin

package portable

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	// PROX_FDTYPE_* values from sys/proc_info.h. Socket type is shared.
	darwinFDAppleTalkType = 0
	darwinFDVnodeType     = 1
	darwinFDPshmType      = 3
	darwinFDPsemType      = 4
	darwinFDKqueueType    = 5
	darwinFDPipeType      = 6
	darwinFDFSEventsType  = 7
	darwinFDNetPolicyType = 9
	darwinFDChannelType   = 10
	darwinFDNexusType     = 11
)

const (
	// PROC_PIDFD* flavors and their sizes on Darwin's 64-bit ABIs.
	darwinPIDFDVnodePath   = 2
	darwinPIDFDPsemInfo    = 4
	darwinPIDFDPshmInfo    = 5
	darwinPIDFDPipeInfo    = 6
	darwinPIDFDKqueueInfo  = 7
	darwinPIDFDChannelInfo = 10
	darwinPsemFDInfoSize   = 1184
	darwinPshmFDInfoSize   = 1192
	darwinPipeFDInfoSize   = 184
	darwinKqueueFDInfoSize = 168
	darwinChannelInfoSize  = 56
	darwinProcPathMax      = 1024
	darwinSockInfoUnix     = 3
	darwinUnixLocalAddress = 16 // un_sockinfo after the two opaque handles.
	darwinFileRead         = 1  // FREAD and FWRITE, not O_RDONLY/O_WRONLY/O_RDWR.
	darwinFileWrite        = 2
)

// Public sys/proc_info.h proc_fileinfo, the header of these fd-info flavors.
type darwinProcFileInfo struct {
	flags  uint32
	_      uint32 // fi_status
	offset int64
	kind   int32
	_      uint32 // fi_guardflags
}

// Public vnode_fdinfowithpath. The 152-byte vnode_info follows proc_fileinfo.
// This buffer also fits the shorter proc_pidfdinfo file flavors.
type darwinVnodeFDPathInfo struct {
	file darwinProcFileInfo
	_    uint32 // vst_dev
	mode uint16 // vst_mode
	_    [146]byte
	path [darwinProcPathMax]byte
}

func (api *darwinAPI) inventoryFiles(
	ctx context.Context, pid int32, fds []darwinFDInfo, limit int, result *v1.ProcessInventory,
) error {
	var info darwinVnodeFDPathInfo
	var socket darwinSocketFDInfo
	result.Files = make([]*v1.ProcessFile, 0, min(len(fds), limit))
	for _, fd := range fds {
		if err := ctx.Err(); err != nil {
			return err
		}
		if fd.fd < 0 {
			// A negative number is not a descriptor and has no unsigned form.
			result.Skipped++
			continue
		}
		if fd.kind == darwinSocketFDType {
			ok, err := inventoryFDReadOK(result, api.inventorySocket(pid, fd, &socket))
			switch {
			case err != nil:
				return err
			case !ok || darwinIPSocketProtocol(&socket.socket) != "":
				continue
			}
		}
		if len(result.GetFiles()) == limit {
			result.Truncated = true
			break
		}
		if fd.kind == darwinSocketFDType {
			result.Files = append(result.GetFiles(), darwinInventorySocketFile(fd.fd, &socket))
			continue
		}
		row, err := api.inventoryFile(pid, fd, &info)
		ok, err := inventoryFDReadOK(result, err)
		switch {
		case err != nil:
			return err
		case ok:
			result.Files = append(result.GetFiles(), row)
		}
	}
	return nil
}

func (api *darwinAPI) inventoryConnections(
	ctx context.Context, pid int32, fds []darwinFDInfo, limit int, result *v1.ProcessInventory,
) error {
	var info darwinSocketFDInfo
	for _, fd := range fds {
		if err := ctx.Err(); err != nil {
			return err
		}
		if fd.kind != darwinSocketFDType {
			continue
		}
		if fd.fd < 0 {
			result.Skipped++
			continue
		}
		ok, err := inventoryFDReadOK(result, api.inventorySocket(pid, fd, &info))
		switch {
		case err != nil:
			return err
		case !ok:
			continue
		}
		protocol := darwinIPSocketProtocol(&info.socket)
		if protocol == "" {
			continue
		}
		if len(result.GetConnections()) == limit {
			result.Truncated = true
			break
		}
		row := darwinInventoryConnection(fd.fd, &info.socket, protocol)
		result.Connections = append(result.GetConnections(), row)
	}
	return nil
}

func inventoryFDReadOK(result *v1.ProcessInventory, err error) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.ESRCH):
		return false, darwinFailure("process descriptor information", err)
	default:
		// Close/reuse, per-FD permission failures, and short reads do not
		// invalidate other rows. A list permission failure fails the request.
		result.Skipped++
		return false, nil
	}
}

func (api *darwinAPI) inventoryFDInfo(
	pid int32, fd darwinFDInfo, flavor int32, info *darwinProcFileInfo, size int32,
) error {
	read, err := api.callBytes(func() int32 {
		return api.pidfdinfo(pid, fd.fd, flavor, unsafe.Pointer(info), size)
	})
	if err != nil {
		return err
	}
	if read != size || int64(info.kind) != int64(fd.kind) {
		return unix.EIO
	}
	return nil
}

func (api *darwinAPI) inventorySocket(pid int32, fd darwinFDInfo, info *darwinSocketFDInfo) error {
	return api.inventoryFDInfo(pid, fd, darwinPIDFDSocketInfo, &info.file, int32(unsafe.Sizeof(*info)))
}

func (api *darwinAPI) inventoryFile(pid int32, fd darwinFDInfo, info *darwinVnodeFDPathInfo) (*v1.ProcessFile, error) {
	kind, flavor, size := darwinInventoryFileFlavor(fd.kind)
	if flavor == 0 {
		return &v1.ProcessFile{Fd: darwinUnsigned(fd.fd), Kind: kind}, nil
	}
	if err := api.inventoryFDInfo(pid, fd, flavor, &info.file, size); err != nil {
		return nil, err
	}
	if fd.kind != darwinFDVnodeType {
		return darwinInventoryFile(fd.fd, kind, info.file.flags), nil
	}
	row := darwinInventoryFile(fd.fd, darwinInventoryVnodeKind(info.mode), info.file.flags)
	if info.path[0] == '/' {
		row.Path = darwinInventoryPath(info.path[:])
	}
	switch info.mode & unix.S_IFMT {
	case unix.S_IFREG, unix.S_IFDIR, unix.S_IFBLK, unix.S_IFCHR:
		offset := info.file.offset
		if offset >= 0 {
			row.Offset = &offset
		}
	}
	return row, nil
}

func darwinInventoryFileFlavor(kind uint32) (string, int32, int32) {
	switch kind {
	case darwinFDAppleTalkType:
		return "appletalk", 0, 0
	case darwinFDVnodeType:
		return "vnode", darwinPIDFDVnodePath, int32(unsafe.Sizeof(darwinVnodeFDPathInfo{}))
	case darwinFDPshmType:
		return "shared-memory", darwinPIDFDPshmInfo, darwinPshmFDInfoSize
	case darwinFDPsemType:
		return "semaphore", darwinPIDFDPsemInfo, darwinPsemFDInfoSize
	case darwinFDKqueueType:
		return "kqueue", darwinPIDFDKqueueInfo, darwinKqueueFDInfoSize
	case darwinFDPipeType:
		return "pipe", darwinPIDFDPipeInfo, darwinPipeFDInfoSize
	case darwinFDFSEventsType:
		return "fsevents", 0, 0
	case darwinFDNetPolicyType:
		return "network-policy", 0, 0
	case darwinFDChannelType:
		return "channel", darwinPIDFDChannelInfo, darwinChannelInfoSize
	case darwinFDNexusType:
		return "nexus", 0, 0
	default:
		return "unknown", 0, 0
	}
}

func darwinInventoryVnodeKind(mode uint16) string {
	switch mode & unix.S_IFMT {
	case unix.S_IFREG:
		return "file"
	case unix.S_IFDIR:
		return "directory"
	case unix.S_IFBLK:
		return "block-device"
	case unix.S_IFCHR:
		return "character-device"
	case unix.S_IFLNK:
		return "symlink"
	case unix.S_IFIFO:
		return "fifo"
	case unix.S_IFSOCK:
		return "socket"
	default:
		return "vnode"
	}
}

func darwinInventoryFile(fd int32, kind string, flags uint32) *v1.ProcessFile {
	row := &v1.ProcessFile{Fd: darwinUnsigned(fd), Kind: kind, Flags: &flags}
	if flags&unix.O_EVTONLY != 0 {
		return row
	}
	switch flags & (darwinFileRead | darwinFileWrite) {
	case darwinFileRead:
		row.AccessMode = v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_ONLY
	case darwinFileWrite:
		row.AccessMode = v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_WRITE_ONLY
	case darwinFileRead | darwinFileWrite:
		row.AccessMode = v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_WRITE
	}
	return row
}

func darwinInventorySocketFile(fd int32, info *darwinSocketFDInfo) *v1.ProcessFile {
	if info.socket.family != unix.AF_UNIX {
		return darwinInventoryFile(fd, "socket", info.file.flags)
	}
	row := darwinInventoryFile(fd, "unix-socket", info.file.flags)
	if info.socket.kind != darwinSockInfoUnix {
		return row
	}
	raw := info.socket.protocolInfo[darwinUnixLocalAddress : darwinUnixLocalAddress+unix.SizeofSockaddrUnix]
	length := int(raw[0])
	if length >= darwinSockaddrPrefixSize && length <= len(raw) && raw[1] == unix.AF_UNIX {
		row.Path = darwinInventoryPath(raw[darwinSockaddrPrefixSize:length])
	}
	return row
}

func darwinInventoryPath(raw []byte) *string {
	if end := bytes.IndexByte(raw, 0); end >= 0 {
		raw = raw[:end]
	}
	if len(raw) == 0 || !utf8.Valid(raw) {
		return nil
	}
	path := string(raw)
	return &path
}

func darwinInventoryConnection(fd int32, info *darwinSocketInfo, protocol string) *v1.ProcessConnection {
	row := &v1.ProcessConnection{Fd: darwinUnsigned(fd), Protocol: protocol}
	if info.kind != darwinSockInfoIN && info.kind != darwinSockInfoTCP {
		// A detached protocol control block can leave only the socket header.
		row.Family = ipv4Family
		if info.family == unix.AF_INET6 {
			row.Family = ipv6Family
		}
		return row
	}
	family, local, remote := darwinSocketAddresses(info)
	row.Family = family
	data := info.protocolInfo[:]
	localAddress := local.String()
	localPort := uint32(binary.BigEndian.Uint16(data[darwinLocalPortOffset:]))
	row.LocalAddress, row.LocalPort = &localAddress, &localPort
	if remotePort := uint32(binary.BigEndian.Uint16(data[darwinRemotePortOffset:])); remotePort != 0 {
		remoteAddress := remote.String()
		row.RemoteAddress, row.RemotePort = &remoteAddress, &remotePort
	}
	if protocol == tcpProtocol && info.kind == darwinSockInfoTCP {
		if state := darwinTCPState(binary.LittleEndian.Uint32(data[darwinSocketTCPState:])); state != "" {
			row.State = &state
		}
	}
	return row
}
