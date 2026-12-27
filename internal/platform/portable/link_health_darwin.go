//go:build darwin

package portable

import (
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	darwinMediaValid  = 1          // IFM_AVALID
	darwinMediaActive = 2          // IFM_ACTIVE
	darwinMediaType   = 0xe0       // IFM_NMASK
	darwinMediaEther  = 0x20       // IFM_ETHER
	darwinMediaWiFi   = 0x80       // IFM_IEEE80211
	darwinMediaLoop   = 0x08000000 // IFM_LOOP
)

// net/if.h packs the 64-bit ifmediareq at four-byte alignment. Leave the
// media-list pointer null: the status and active media need no list.
type darwinMediaRequest struct {
	name                          [unix.IFNAMSIZ]byte
	current, mask, status, active uint32
	count                         int32
	list                          [8]byte
}

func darwinLinkHealth(fd int, header *unix.IfMsghdr2, link []byte) (*string, *uint64) {
	if len(link) < darwinLinkAddressOffset || link[darwinSockaddrFamilyOffset] != unix.AF_LINK ||
		binary.LittleEndian.Uint16(link[2:]) != header.Index {
		return nil, nil
	}
	size := int(link[darwinLinkNameLengthOffset])
	if size == 0 || size >= unix.IFNAMSIZ || darwinLinkAddressOffset+size > len(link) {
		return nil, nil
	}
	name := link[darwinLinkAddressOffset : darwinLinkAddressOffset+size]
	if !darwinDetailsBSDName(name) {
		return nil, nil
	}
	var req darwinMediaRequest
	copy(req.name[:], name)
	// ioctl is variadic. On darwin/arm64 a variadic argument goes on the stack, while purego
	// passes every argument of a registered function in registers, so a libSystem binding
	// would hand the kernel a wrong request pointer there. The raw syscall has one fixed
	// register convention on both architectures. x/sys/unix exports no ioctl wrapper for
	// this request type, so keep the syscall until a binding can be verified on a Mac.
	//nolint:staticcheck // SA1019: see the comment above.
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.SIOCGIFMEDIA, uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		return nil, nil
	}
	return darwinReportedLinkHealth(header, req.status, req.active)
}

func darwinReportedLinkHealth(header *unix.IfMsghdr2, status, medium uint32) (*string, *uint64) {
	if status&darwinMediaValid == 0 {
		return nil, nil
	}
	if status&darwinMediaActive == 0 {
		return new("down"), nil
	}
	state := new("up")
	// ifi_baudrate is a driver-reported line rate, not a byte-counter
	// delta. Only advertise it with active Ethernet or Wi-Fi media.
	kind := medium & darwinMediaType
	if header.Data.Type != unix.IFT_ETHER || header.Flags&(unix.IFF_LOOPBACK|unix.IFF_POINTOPOINT) != 0 ||
		medium&darwinMediaLoop != 0 || (kind != darwinMediaEther && kind != darwinMediaWiFi) || header.Data.Baudrate == 0 {
		return state, nil
	}
	return state, new(header.Data.Baudrate)
}
