//go:build darwin

package portable

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strconv"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	darwinMessagePrefixSize     = 4
	darwinMessageTypeOffset     = 3
	darwinSockInfoIN            = 1
	darwinSockInfoTCP           = 2
	darwinSocketFDType          = 2
	darwinPIDListFDs            = 1
	darwinPIDFDSocketInfo       = 3
	darwinDescriptorSlack       = 4096
	darwinFDSize                = int(unsafe.Sizeof(darwinFDInfo{}))
	darwinRemotePortOffset      = 0
	darwinLocalPortOffset       = 4
	darwinSocketGeneration      = 8
	darwinSocketInode           = 8
	darwinSocketIPVersion       = 24
	darwinSocketIPv4Flag        = 1
	darwinSocketIPv6Flag        = 2
	darwinSocketRemoteIPv4      = 44
	darwinSocketLocalIPv4       = 60
	darwinSocketRemoteIPv6      = 32
	darwinSocketLocalIPv6       = 48
	darwinSocketScope           = 76
	darwinSocketTCPState        = 80
	darwinSockaddrPrefixSize    = 2
	darwinSockaddrFamilyOffset  = 1
	darwinSockaddrAlignment     = 4
	darwinSockaddrIPv4Offset    = 4
	darwinSockaddrIPv6Offset    = 8
	darwinLinkAddressOffset     = 8
	darwinLinkNameLengthOffset  = 5
	darwinLinkAddressSizeOffset = 6
	darwinHostMaskByte          = 255
)

func (api *darwinAPI) interfaceCounters(ctx context.Context, includeMedia bool) (map[uint32]interfaceCounters, error) {
	buffer, err := api.readSysctl(
		ctx,
		[]int32{unix.CTL_NET, unix.AF_ROUTE, 0, 0, unix.NET_RT_IFLIST2, 0},
		maxNativeBytes,
	)
	if err != nil {
		return nil, err
	}
	mediaFD := -1
	if includeMedia {
		mediaFD, _ = unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
		if mediaFD >= 0 {
			defer unix.Close(mediaFD)
		}
	}
	result := make(map[uint32]interfaceCounters)
	for offset := 0; offset < len(buffer); {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		if len(buffer)-offset < darwinMessagePrefixSize {
			return nil, errors.New("short native interface message")
		}
		size := int(binary.LittleEndian.Uint16(buffer[offset:]))
		if size < darwinMessagePrefixSize || size > len(buffer)-offset {
			return nil, errors.New("invalid native interface message size")
		}
		if buffer[offset+darwinMessageTypeOffset] == unix.RTM_IFINFO2 {
			if size < int(unsafe.Sizeof(unix.IfMsghdr2{})) {
				return nil, errors.New("short native interface counter record")
			}
			header := (*unix.IfMsghdr2)(unsafe.Pointer(&buffer[offset]))
			counters := interfaceCounters{
				rxBytes: header.Data.Ibytes, txBytes: header.Data.Obytes,
				rxPackets: header.Data.Ipackets, txPackets: header.Data.Opackets,
				rxErrors: header.Data.Ierrors, txErrors: header.Data.Oerrors,
				rxDrops: header.Data.Iqdrops, hasDrops: true,
				txDrops: uint64(uint32(int64(header.Snd_drops) & math.MaxUint32)),
			}
			if mediaFD >= 0 {
				addresses, _ := darwinRouteAddresses(
					buffer[offset+int(unsafe.Sizeof(*header)):offset+size],
					header.Addrs,
				)
				counters.linkState, counters.linkSpeedBits = darwinLinkHealth(mediaFD, header, addresses[unix.RTAX_IFP])
			}
			result[uint32(header.Index)] = counters
		}
		offset += size
	}
	return result, nil
}

// Public sys/proc_info.h layout: proc_fileinfo(24), socket_info(768).
// socket_info's largest protocol union is un_sockinfo (528 bytes).
type darwinSocketInfo struct {
	stat                                      [136]byte
	socket, pcb                               uint64
	socketType, protocol, family              int32
	options, linger, state                    int16
	queueLength, incompleteLength, queueLimit int16
	timeout, socketError                      int16
	oobmark                                   uint32
	receive, send                             [24]byte
	kind                                      int32
	reserved                                  uint32
	protocolInfo                              [528]byte
}

type darwinSocketFDInfo struct {
	file   darwinProcFileInfo
	socket darwinSocketInfo
}
type darwinFDInfo struct {
	fd   int32
	kind uint32
}

func darwinSocket(info *darwinSocketInfo) (*v1.Socket, string, bool) {
	if info.kind != darwinSockInfoIN && info.kind != darwinSockInfoTCP {
		return nil, "", false
	}
	protocol := darwinIPSocketProtocol(info)
	if protocol == "" || info.socket == 0 {
		return nil, "", false
	}
	data := info.protocolInfo[:]
	family, local, remote := darwinSocketAddresses(info)
	entry := &v1.Socket{
		OwnershipComplete: false,
		Family:            family,
		Protocol:          protocol,
		LocalAddress:      local.String(),
		RemoteAddress:     remote.String(),
		LocalPort:         uint32(binary.BigEndian.Uint16(data[darwinLocalPortOffset:])),
		RemotePort:        uint32(binary.BigEndian.Uint16(data[darwinRemotePortOffset:])),
		Cookie:            binary.LittleEndian.Uint64(data[darwinSocketGeneration:]),
		Inode:             binary.LittleEndian.Uint64(info.stat[darwinSocketInode:]),
	}
	if protocol == tcpProtocol {
		entry.State = darwinTCPState(binary.LittleEndian.Uint32(data[darwinSocketTCPState:]))
	}
	key := fmt.Sprintf("%x/%d/%s", info.socket, entry.GetCookie(), endpointKey(entry))
	return entry, key, true
}

func darwinIPSocketProtocol(info *darwinSocketInfo) string {
	if info.family != unix.AF_INET && info.family != unix.AF_INET6 {
		return ""
	}
	switch info.protocol {
	case unix.IPPROTO_TCP:
		return tcpProtocol
	case unix.IPPROTO_UDP:
		return udpProtocol
	default:
		return ""
	}
}

func darwinSocketAddresses(info *darwinSocketInfo) (string, netip.Addr, netip.Addr) {
	data := info.protocolInfo[:]
	if info.family == unix.AF_INET ||
		data[darwinSocketIPVersion]&darwinSocketIPv4Flag != 0 &&
			data[darwinSocketIPVersion]&darwinSocketIPv6Flag == 0 {
		return ipv4Family,
			netip.AddrFrom4([net.IPv4len]byte(data[darwinSocketLocalIPv4:])),
			netip.AddrFrom4([net.IPv4len]byte(data[darwinSocketRemoteIPv4:]))
	}
	remote := netip.AddrFrom16([net.IPv6len]byte(data[darwinSocketRemoteIPv6:])).Unmap()
	local := netip.AddrFrom16([net.IPv6len]byte(data[darwinSocketLocalIPv6:])).Unmap()
	// libproc supplies the IPv6 interface scope in in_sockinfo.
	scope := binary.LittleEndian.Uint16(data[darwinSocketScope:])
	if scope == 0 {
		return ipv6Family, local, remote
	}
	localScoped := local.Is6() && local.IsLinkLocalUnicast()
	remoteScoped := remote.Is6() && remote.IsLinkLocalUnicast()
	if !localScoped && !remoteScoped {
		return ipv6Family, local, remote
	}
	zone := strconv.FormatUint(uint64(scope), 10)
	if localScoped {
		local = local.WithZone(zone)
	}
	if remoteScoped {
		remote = remote.WithZone(zone)
	}
	return ipv6Family, local, remote
}

func darwinTCPState(state uint32) string {
	states := [...]string{
		"CLOSED", "LISTEN", "SYN_SENT", "SYN_RECEIVED", "ESTABLISHED", "CLOSE_WAIT",
		"FIN_WAIT_1", "CLOSING", "LAST_ACK", "FIN_WAIT_2", "TIME_WAIT", "RESERVED",
	}
	if state < uint32(len(states)) {
		return states[state]
	}
	return ""
}

func (api *darwinAPI) sockets(
	ctx context.Context,
	identity nativeIdentity,
	_ *v1.Request,
	notes *limitations,
) ([]*v1.Record, error) {
	notes.add(
		"socket coverage includes accessible process TCP/UDP file descriptors only; kernel-only sockets, fileports, and inaccessible processes may be absent",
	)
	notes.add("ownership_complete is false: file descriptor enumeration is non-atomic and cannot prove all owners")
	table, err := api.processTable(ctx)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]*v1.Socket)
	var gaps darwinSocketGaps
	for i := range table {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		if scanErr := api.scanSocketProcess(ctx, &identity, &table[i], entries, &gaps, notes); scanErr != nil {
			return nil, scanErr
		}
	}
	notes.addCount(gaps.denied, " native process descriptor tables were inaccessible")
	notes.addCount(gaps.raced, " native process identities changed or disappeared while mapping sockets")
	notes.addCount(gaps.unavailable, " native socket or process records were unavailable during enumeration")
	records := make([]*v1.Record, 0, len(entries))
	for key, entry := range entries {
		records = append(records, socketRecord(identity, entry, key))
	}
	return records, nil
}

type darwinSocketGaps struct {
	denied, raced, unavailable, descriptors int
}

func (api *darwinAPI) scanSocketProcess(
	ctx context.Context,
	identity *nativeIdentity,
	process *unix.KinfoProc,
	entries map[string]*v1.Socket,
	gaps *darwinSocketGaps,
	notes *limitations,
) error {
	pid := process.Proc.P_pid
	if pid <= 0 {
		return nil
	}
	token, err := darwinToken(process)
	switch err {
	case nil:
		fds, fdErr := api.processFDs(pid, maxSockets-gaps.descriptors, notes)
		if fdErr != nil {
			if _, bounded := errors.AsType[*extension.Error](fdErr); bounded {
				return fdErr
			}
			gaps.denied++
			return nil
		}
		gaps.descriptors += len(fds)
		if len(fds) == 0 {
			return nil
		}
		local, socketErr := api.processSockets(ctx, pid, fds, gaps)
		if socketErr != nil {
			return socketErr
		}
		currentToken, tokenErr := api.processToken(ctx, pid)
		switch {
		case tokenErr == nil && currentToken == token:
			if len(local) > 0 {
				mergeDarwinSocketOwners(entries, local, processRef(*identity, uint32(pid), token))
			}
		default:
			gaps.raced++
		}
	default:
		gaps.unavailable++
	}
	return nil
}

func mergeDarwinSocketOwners(entries, local map[string]*v1.Socket, owner *v1.ProcessRef) {
	for key, entry := range local {
		if prior := entries[key]; prior != nil {
			prior.Owners = append(prior.GetOwners(), owner)
		} else {
			entry.Owners = []*v1.ProcessRef{owner}
			entries[key] = entry
		}
	}
}

func (api *darwinAPI) processFDs(pid int32, remaining int, notes *limitations) ([]darwinFDInfo, error) {
	size, err := api.callBytes(func() int32 { return api.pidinfo(pid, darwinPIDListFDs, 0, nil, 0) })
	if err != nil {
		return nil, err
	}
	if size == 0 {
		return nil, nil
	}
	if size < 0 || size > maxNativeBytes-darwinDescriptorSlack {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native process descriptor list exceeds byte limit")
	}
	count := (int(size) + darwinDescriptorSlack - 1) / darwinFDSize
	if count > remaining {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"native descriptor scan exceeds %d entries",
			maxSockets,
		)
	}
	byteCount := count * darwinFDSize
	if byteCount <= 0 || byteCount > math.MaxInt32 {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native descriptor buffer exceeds ABI size bound")
	}
	fds := make([]darwinFDInfo, count)
	bytes := int32(byteCount)
	read, err := api.callBytes(func() int32 {
		return api.pidinfo(pid, darwinPIDListFDs, 0, unsafe.Pointer(&fds[0]), bytes)
	})
	if err != nil {
		return nil, err
	}
	if read < 0 || read > bytes || read%int32(darwinFDSize) != 0 {
		return nil, extension.Status(v1.Code_INTERNAL, "malformed native descriptor list")
	}
	if read == bytes {
		notes.add(
			"one or more native descriptor lists grew to the bounded read size; socket coverage may be incomplete",
		)
	}
	return fds[:int(read)/darwinFDSize], nil
}

func (api *darwinAPI) processSockets(
	ctx context.Context,
	pid int32,
	fds []darwinFDInfo,
	gaps *darwinSocketGaps,
) (map[string]*v1.Socket, error) {
	var sockets map[string]*v1.Socket
	for i := range fds {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fd := &fds[i]
		if fd.kind != darwinSocketFDType {
			continue
		}
		var info darwinSocketFDInfo
		size := int32(unsafe.Sizeof(info))
		read, err := api.callBytes(func() int32 {
			return api.pidfdinfo(pid, fd.fd, darwinPIDFDSocketInfo, unsafe.Pointer(&info), size)
		})
		if err != nil || read != size {
			gaps.unavailable++
			continue
		}
		entry, key, ok := darwinSocket(&info.socket)
		if !ok {
			continue
		}
		if sockets == nil {
			sockets = make(map[string]*v1.Socket)
		}
		sockets[key] = entry
	}
	return sockets, nil
}

func darwinRouteAddresses(data []byte, mask int32) ([unix.RTAX_MAX][]byte, error) {
	var addresses [unix.RTAX_MAX][]byte
	offset := 0
	for index := range unix.RTAX_MAX {
		if mask&(1<<index) == 0 {
			continue
		}
		if len(data)-offset < darwinSockaddrPrefixSize {
			return addresses, errors.New("truncated native route address")
		}
		size := int(data[offset])
		aligned := (size + darwinSockaddrAlignment - 1) &^ (darwinSockaddrAlignment - 1)
		if aligned == 0 {
			aligned = darwinSockaddrAlignment
		}
		if aligned > len(data)-offset || size == 1 {
			return addresses, errors.New("invalid native route address size")
		}
		addresses[index] = data[offset : offset+max(size, darwinSockaddrPrefixSize)]
		offset += aligned
	}
	return addresses, nil
}

func darwinIP(raw []byte, family int) (net.IP, error) {
	size, offset := net.IPv4len, darwinSockaddrIPv4Offset
	if family == unix.AF_INET6 {
		size, offset = net.IPv6len, darwinSockaddrIPv6Offset
	}
	if len(raw) > darwinSockaddrPrefixSize && len(raw) < offset {
		return nil, errors.New("short native IP address")
	}
	if len(raw) >= offset+size {
		return net.IP(raw[offset : offset+size]), nil
	}
	ip := make(net.IP, size)
	if len(raw) > darwinSockaddrPrefixSize {
		copy(ip, raw[offset:])
	}
	return ip, nil
}

func (api *darwinAPI) routes(
	ctx context.Context,
	identity nativeIdentity,
	neighbors bool,
	notes *limitations,
) ([]*v1.Record, error) {
	buffer, err := api.readSysctl(ctx, []int32{unix.CTL_NET, unix.AF_ROUTE, 0, 0, unix.NET_RT_DUMP, 0}, maxNativeBytes)
	if err != nil {
		return nil, darwinFailure("native routing table", err)
	}
	var records []*v1.Record
	for offset := 0; offset < len(buffer); {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		header, data, headerErr := darwinRouteMessage(buffer[offset:])
		if headerErr != nil {
			return nil, headerErr
		}
		offset += int(header.Msglen)
		if neighbors != (header.Flags&unix.RTF_LLINFO != 0) {
			continue
		}
		addresses, addressErr := darwinRouteAddresses(data, header.Addrs)
		if addressErr != nil {
			return nil, extension.Status(v1.Code_INTERNAL, "%v", addressErr)
		}
		records, err = appendDarwinRoutingRecord(records, &identity, header, &addresses, neighbors, notes)
		if err != nil {
			return nil, err
		}
		if len(records) > maxSockets {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native routing table exceeds record limit")
		}
	}
	if neighbors {
		notes.add("Darwin routing neighbor entries expose presence, not a complete reachability-state machine")
	} else {
		notes.add("Darwin routing API does not expose policy table or route-priority fields in this snapshot")
	}
	return records, nil
}

func darwinRouteMessage(buffer []byte) (*unix.RtMsghdr, []byte, error) {
	const headerSize = int(unsafe.Sizeof(unix.RtMsghdr{}))
	if len(buffer) < headerSize {
		return nil, nil, extension.Status(v1.Code_INTERNAL, "short native route header")
	}
	header := (*unix.RtMsghdr)(unsafe.Pointer(&buffer[0]))
	size := int(header.Msglen)
	if size < headerSize || size > len(buffer) {
		return nil, nil, extension.Status(v1.Code_INTERNAL, "invalid native route message length")
	}
	if header.Version != unix.RTM_VERSION {
		return nil, nil, extension.Status(v1.Code_INCOMPATIBLE_VERSION, "native routing message version is unsupported")
	}
	return header, buffer[headerSize:size], nil
}

func appendDarwinRoutingRecord(
	records []*v1.Record,
	identity *nativeIdentity,
	header *unix.RtMsghdr,
	addresses *[unix.RTAX_MAX][]byte,
	neighbors bool,
	notes *limitations,
) ([]*v1.Record, error) {
	destination := addresses[unix.RTAX_DST]
	if len(destination) < darwinSockaddrPrefixSize {
		notes.add("native routing records without destinations were omitted")
		return records, nil
	}
	family := int(destination[darwinSockaddrFamilyOffset])
	if family != unix.AF_INET && family != unix.AF_INET6 {
		return records, nil
	}
	ip, err := darwinIP(destination, family)
	if err != nil {
		return nil, err
	}
	if neighbors {
		return appendDarwinNeighbor(records, identity, header, ip, addresses[unix.RTAX_GATEWAY], notes)
	}
	return appendDarwinRoute(records, identity, header, addresses, ip, notes)
}

func appendDarwinNeighbor(
	records []*v1.Record,
	identity *nativeIdentity,
	header *unix.RtMsghdr,
	ip net.IP,
	gateway []byte,
	notes *limitations,
) ([]*v1.Record, error) {
	if len(gateway) < darwinLinkAddressOffset || gateway[darwinSockaddrFamilyOffset] != unix.AF_LINK {
		notes.add("native neighbor entry lacks a link-layer address record")
		return records, nil
	}
	nameLength, addressLength := int(gateway[darwinLinkNameLengthOffset]), int(gateway[darwinLinkAddressSizeOffset])
	start := darwinLinkAddressOffset + nameLength
	if start+addressLength > len(gateway) {
		return nil, extension.Status(v1.Code_INTERNAL, "invalid native neighbor hardware address")
	}
	state := darwinNeighborState(header.Flags, addressLength)
	entry := &v1.Neighbor{
		Address:         ip.String(),
		HardwareAddress: net.HardwareAddr(gateway[start : start+addressLength]).String(),
		InterfaceIndex:  uint32(header.Index),
		State:           state,
		Namespace:       identity.namespace,
	}
	record := &v1.Record{
		Id: resourceid.Hash("neighbor", identity.host, identity.boot, identity.namespace,
			strconv.Itoa(int(header.Index)), entry.GetAddress()),
		Value: &v1.Record_Neighbor{Neighbor: entry},
	}
	return append(records, record), nil
}

func darwinNeighborState(flags int32, addressLength int) string {
	switch {
	case flags&unix.RTF_REJECT != 0:
		return "failed"
	case flags&unix.RTF_STATIC != 0:
		return "permanent"
	case addressLength == 0:
		return "incomplete"
	default:
		return "present"
	}
}

func appendDarwinRoute(
	records []*v1.Record,
	identity *nativeIdentity,
	header *unix.RtMsghdr,
	addresses *[unix.RTAX_MAX][]byte,
	ip net.IP,
	notes *limitations,
) ([]*v1.Record, error) {
	family := int(addresses[unix.RTAX_DST][darwinSockaddrFamilyOffset])
	mask := addresses[unix.RTAX_NETMASK]
	maskIP, err := darwinIP(mask, family)
	if err != nil {
		return nil, err
	}
	if len(mask) == 0 && header.Flags&unix.RTF_HOST != 0 {
		for i := range maskIP {
			maskIP[i] = darwinHostMaskByte
		}
	}
	_, bits := net.IPMask(maskIP).Size()
	if bits == 0 {
		notes.add("native route with noncontiguous mask was omitted")
		return records, nil
	}
	prefix := (&net.IPNet{IP: ip.Mask(net.IPMask(maskIP)), Mask: net.IPMask(maskIP)}).String()
	entry := &v1.Route{
		Destination:    prefix,
		InterfaceIndex: uint32(header.Index),
		Namespace:      identity.namespace,
		Family:         ipv4Family,
	}
	if family == unix.AF_INET6 {
		entry.Family = ipv6Family
	}
	gateway := addresses[unix.RTAX_GATEWAY]
	if len(gateway) >= darwinSockaddrPrefixSize &&
		(gateway[darwinSockaddrFamilyOffset] == unix.AF_INET || gateway[darwinSockaddrFamilyOffset] == unix.AF_INET6) {
		gatewayIP, gatewayErr := darwinIP(gateway, int(gateway[darwinSockaddrFamilyOffset]))
		if gatewayErr != nil {
			return nil, gatewayErr
		}
		entry.Gateway = gatewayIP.String()
	}
	record := &v1.Record{
		Id: resourceid.Hash("route", identity.host, identity.boot, identity.namespace,
			entry.GetDestination(), entry.GetGateway(), strconv.Itoa(int(header.Index)),
			strconv.FormatInt(int64(header.Flags), 10)),
		Value: &v1.Record_Route{Route: entry},
	}
	return append(records, record), nil
}
