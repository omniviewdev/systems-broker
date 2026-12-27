package linuxnetwork

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Linux IF_OPER_* operational states from if.h.
const (
	ifOperNotPresent     = 1
	ifOperDown           = 2
	ifOperLowerLayerDown = 3
	ifOperTesting        = 4
	ifOperDormant        = 5
	ifOperUp             = 6
)

const (
	familyIPv4       = 2
	familyIPv6       = 10
	rtmNewLink       = 16
	rtmGetLink       = 18
	rtmNewAddr       = 20
	rtmGetAddr       = 22
	rtmNewRoute      = 24
	rtmGetRoute      = 26
	rtmNewNeighbor   = 28
	rtmGetNeighbor   = 30
	sockDiagByFamily = 20
)

// Linux UAPI sizes and attribute identifiers are fixed across supported architectures.
const (
	nativeU16Size = 2
	nativeU32Size = 4
	nativeU64Size = 8
	nativeU32Bits = 32

	netlinkAlignment    = 4
	attributeHeaderSize = 4
	attributeTypeOffset = 2
	attributeTypeMask   = 0x3fff
	maxHardwareAddrSize = 32
	ipv4PrefixBits      = 32
	ipv6PrefixBits      = 128

	ifInfoSize        = 16
	ifInfoIndexOffset = 4
	ifInfoFlagsOffset = 8
	interfaceFlagUp   = 1
	interfaceNameSize = 16

	iflaAddress          = 1
	iflaIfName           = 3
	iflaMTU              = 4
	iflaLink             = 5
	iflaStats            = 7
	iflaMaster           = 10
	iflaOperState        = 16
	iflaLinkInfo         = 18
	iflaStats64          = 23
	iflaCarrier          = 33
	iflaCarrierChanges   = 35
	iflaLinkNetnsID      = 37
	iflaCarrierUpCount   = 47
	iflaCarrierDownCount = 48

	ifAddrSize        = 8
	ifAddrIndexOffset = 4
	ifaAddress        = 1
	ifaLocal          = 2

	rtMsgSize             = 12
	rtMsgSourceBitsOffset = 2
	rtMsgTableOffset      = 4
	rtNextHopSize         = 8
	rtNextHopFlagsOffset  = 2
	rtNextHopIndexOffset  = 4
	rtaDestination        = 1
	rtaSource             = 2
	rtaOutputInterface    = 4
	rtaGateway            = 5
	rtaPriority           = 6
	rtaPreferredSource    = 7
	rtaMultipath          = 9
	rtaTable              = 15
	rtaVia                = 18
	rtaNexthopID          = 30

	ndMsgSize         = 12
	ndMsgIndexOffset  = 4
	ndMsgStateOffset  = 8
	ndaDestination    = 1
	ndaLinkLayerAddr  = 2
	neighborStateMask = 0x00ff

	inetDiagSize             = 72
	inetDiagSourcePortOffset = 4
	inetDiagDestPortOffset   = 6
	inetDiagSourceAddrOffset = 8
	inetDiagDestAddrOffset   = 24
	inetDiagCookieLowOffset  = 44
	inetDiagCookieHighOffset = 48
	inetDiagInodeOffset      = 68
	tcpClosedState           = 7
)

const (
	linkRxPackets = iota
	linkTxPackets
	linkRxBytes
	linkTxBytes
	linkRxErrors
	linkTxErrors
	linkCounterCount
)

// The drop counters follow the required traffic/error counters in
// rtnl_link_stats and rtnl_link_stats64.
const (
	linkRxDrops = linkCounterCount + iota
	linkTxDrops
	linkMulticast
	linkCollisions
	linkRxLengthErrors
	linkRxOverErrors
	linkRxCRCErrors
	linkRxFrameErrors
	linkRxFIFOErrors
	linkRxMissedErrors
	linkTxAbortedErrors
	linkTxCarrierErrors
	linkTxFIFOErrors
	linkTxHeartbeatErrors
	linkTxWindowErrors
	_ // rx_compressed
	_ // tx_compressed
	linkRxNoHandler
)

var (
	errMalformed = errors.New("malformed native netlink message")
	errFamily    = errors.New("unsupported native address family")
)

func align4(n int) int { return (n + netlinkAlignment - 1) &^ (netlinkAlignment - 1) }

func alignedTail(data []byte, size int) ([]byte, error) {
	step := align4(size)
	if step <= len(data) {
		return data[step:], nil
	}
	if size == len(data) {
		return nil, nil
	}
	return nil, errMalformed
}

func validateAttributePadding(data []byte) error {
	for _, b := range data {
		if b != 0 {
			return errMalformed
		}
	}
	return nil
}

func walkAttributes(data []byte, visit func(uint16, []byte) error) error {
	if len(data) > maxDatagram {
		return errMalformed
	}
	for len(data) != 0 {
		if len(data) < attributeHeaderSize {
			return validateAttributePadding(data)
		}
		n := int(binary.NativeEndian.Uint16(data))
		if n < attributeHeaderSize || n > len(data) {
			return errMalformed
		}
		kind := binary.NativeEndian.Uint16(data[attributeTypeOffset:]) & attributeTypeMask
		if err := visit(kind, data[attributeHeaderSize:n]); err != nil {
			return err
		}
		remaining, err := alignedTail(data, n)
		if err != nil {
			return err
		}
		data = remaining
	}
	return nil
}

func nativeU32(b []byte) (uint32, error) {
	if len(b) != nativeU32Size {
		return 0, errMalformed
	}
	return binary.NativeEndian.Uint32(b), nil
}

func nativeIP(family byte, data []byte) (netip.Addr, error) {
	switch family {
	case familyIPv4:
		if len(data) != net.IPv4len {
			return netip.Addr{}, errMalformed
		}
		return netip.AddrFrom4([net.IPv4len]byte(data)), nil
	case familyIPv6:
		if len(data) != net.IPv6len {
			return netip.Addr{}, errMalformed
		}
		return netip.AddrFrom16([net.IPv6len]byte(data)), nil
	default:
		return netip.Addr{}, errFamily
	}
}

func nativeAddress(family byte, data []byte) (string, error) {
	address, err := nativeIP(family, data)
	if err != nil {
		return "", err
	}
	return address.String(), nil
}

func familyPrefixBits(family byte) (int, error) {
	switch family {
	case familyIPv4:
		return ipv4PrefixBits, nil
	case familyIPv6:
		return ipv6PrefixBits, nil
	default:
		return 0, errFamily
	}
}

func familyName(family byte) string {
	if family == familyIPv4 {
		return "ipv4"
	}
	return "ipv6"
}

func decodeLink(data []byte, namespace string, includeMetadata bool) (*v1.Interface, bool, error) {
	if len(data) < ifInfoSize {
		return nil, false, errMalformed
	}
	index := binary.NativeEndian.Uint32(data[ifInfoIndexOffset:])
	if index == 0 || index > math.MaxInt32 {
		return nil, false, errMalformed
	}
	out := &v1.Interface{
		Index:     index,
		Up:        includeMetadata && binary.NativeEndian.Uint32(data[ifInfoFlagsOffset:])&interfaceFlagUp != 0,
		Namespace: namespace,
	}
	hasStats, err := decodeLinkAttributes(data[ifInfoSize:], out, includeMetadata)
	if err != nil {
		return nil, false, err
	}
	if out.GetName() == "" {
		return nil, false, errMalformed
	}
	out.CountersAvailable = &hasStats
	return out, hasStats, nil
}

// linkAttributes accumulates the attributes of one RTM_NEWLINK message.
type linkAttributes struct {
	out              *v1.Interface
	includeMetadata  bool
	stats32, stats64 []byte
	// link is IFLA_LINK; otherNamespace is set by IFLA_LINK_NETNSID, which makes it a
	// peer index in another namespace.
	link           *uint32
	otherNamespace bool
}

// attribute records one link attribute.
func (l *linkAttributes) attribute(kind uint16, value []byte) error {
	switch kind {
	case iflaIfName:
		name, err := decodeInterfaceName(value)
		if err != nil {
			return err
		}
		l.out.Name = name
	case iflaStats:
		if len(value) >= linkCounterCount*nativeU32Size {
			l.stats32 = value
		}
	case iflaStats64:
		if len(value) >= linkCounterCount*nativeU64Size {
			l.stats64 = value
		}
	default:
		if l.includeMetadata {
			return l.metadataAttribute(kind, value)
		}
	}
	return nil
}

// metadataAttribute records the attributes that are only decoded when
// metadata was requested.
func (l *linkAttributes) metadataAttribute(kind uint16, value []byte) error {
	switch kind {
	case iflaAddress:
		if len(value) > maxHardwareAddrSize {
			return errMalformed
		}
		l.out.HardwareAddress = net.HardwareAddr(value).String()
	case iflaMTU:
		var err error
		l.out.Mtu, err = nativeU32(value)
		return err
	case iflaOperState:
		if len(value) == 1 {
			l.out.LinkState = decodeLinkState(value[0])
		}
	default:
		l.relationAttribute(kind, value)
	}
	return nil
}

// relationAttribute records carrier history and the links this one relates to.
// A value with the wrong size stays absent instead of failing the dump.
func (l *linkAttributes) relationAttribute(kind uint16, value []byte) {
	switch kind {
	case iflaCarrier:
		if len(value) == 1 {
			l.out.Carrier = new(value[0] != 0)
		}
	case iflaCarrierChanges:
		l.out.CarrierChanges = optionalU32(value)
	case iflaCarrierUpCount:
		l.out.CarrierUpCount = optionalU32(value)
	case iflaCarrierDownCount:
		l.out.CarrierDownCount = optionalU32(value)
	case iflaMaster:
		if master := optionalU32(value); master != nil && *master != 0 {
			l.out.MasterIndex = master
		}
	case iflaLink:
		l.link = optionalU32(value)
	case iflaLinkNetnsID:
		l.otherNamespace = true
	case iflaLinkInfo:
		decodeLinkInfo(l.out, value)
	}
}

func optionalU32(value []byte) *uint32 {
	n, err := nativeU32(value)
	if err != nil {
		return nil
	}
	return &n
}

func decodeLinkAttributes(data []byte, out *v1.Interface, includeMetadata bool) (bool, error) {
	l := linkAttributes{out: out, includeMetadata: includeMetadata}
	if decodeErr := walkAttributes(data, l.attribute); decodeErr != nil {
		return false, decodeErr
	}
	if l.stats64 != nil {
		decodeLinkStats(out, l.stats64, nativeU64Size)
	} else if l.stats32 != nil {
		decodeLinkStats(out, l.stats32, nativeU32Size)
	}
	// IFLA_LINK equal to the own index means no lower link (physical devices).
	if l.link != nil && *l.link != 0 && *l.link != out.GetIndex() && !l.otherNamespace {
		out.ParentIndex = l.link
	}
	return l.stats64 != nil || l.stats32 != nil, nil
}

func decodeLinkStats(out *v1.Interface, stats []byte, width int) {
	count := func(index int) uint64 {
		field := stats[index*width:]
		if width == nativeU64Size {
			return binary.NativeEndian.Uint64(field)
		}
		return uint64(binary.NativeEndian.Uint32(field))
	}
	out.RxPackets, out.TxPackets = count(linkRxPackets), count(linkTxPackets)
	out.RxBytes, out.TxBytes = count(linkRxBytes), count(linkTxBytes)
	out.RxErrors, out.TxErrors = new(count(linkRxErrors)), new(count(linkTxErrors))
	if len(stats) >= (linkRxDrops+1)*width {
		out.RxDrops = new(count(linkRxDrops))
	}
	if len(stats) >= (linkTxDrops+1)*width {
		out.TxDrops = new(count(linkTxDrops))
	}
	if len(stats) >= (linkTxWindowErrors+1)*width {
		errorCounters := &v1.InterfaceErrorCounters{
			Multicast:         count(linkMulticast),
			Collisions:        count(linkCollisions),
			RxLengthErrors:    count(linkRxLengthErrors),
			RxOverErrors:      count(linkRxOverErrors),
			RxCrcErrors:       count(linkRxCRCErrors),
			RxFrameErrors:     count(linkRxFrameErrors),
			RxFifoErrors:      count(linkRxFIFOErrors),
			RxMissedErrors:    count(linkRxMissedErrors),
			TxAbortedErrors:   count(linkTxAbortedErrors),
			TxCarrierErrors:   count(linkTxCarrierErrors),
			TxFifoErrors:      count(linkTxFIFOErrors),
			TxHeartbeatErrors: count(linkTxHeartbeatErrors),
			TxWindowErrors:    count(linkTxWindowErrors),
		}
		if len(stats) >= (linkRxNoHandler+1)*width {
			errorCounters.RxNohandler = new(count(linkRxNoHandler))
		}
		out.Errors = errorCounters
	}
}

func decodeLinkState(state byte) *string {
	// Values are Linux IF_OPER_* in if.h, not administrative IFF_UP.
	switch state {
	case ifOperNotPresent:
		return new("notPresent")
	case ifOperDown:
		return new("down")
	case ifOperLowerLayerDown:
		return new("lowerLayerDown")
	case ifOperTesting:
		return new("testing")
	case ifOperDormant:
		return new("dormant")
	case ifOperUp:
		return new("up")
	default:
		return nil
	}
}

func decodeInterfaceName(value []byte) (string, error) {
	if len(value) <= 1 || len(value) > interfaceNameSize || value[len(value)-1] != 0 {
		return "", errMalformed
	}
	name := value[:len(value)-1]
	if !utf8.Valid(name) || bytes.IndexByte(name, 0) >= 0 {
		return "", errMalformed
	}
	return string(name), nil
}

func decodeAddress(data []byte) (uint32, string, error) {
	if len(data) < ifAddrSize {
		return 0, "", errMalformed
	}
	family, bits := data[0], int(data[1])
	maxBits, err := familyPrefixBits(family)
	if err != nil {
		return 0, "", err
	}
	if bits > maxBits {
		return 0, "", errMalformed
	}
	index := binary.NativeEndian.Uint32(data[ifAddrIndexOffset:])
	if index == 0 {
		return 0, "", errMalformed
	}
	var address, local []byte
	err = walkAttributes(data[ifAddrSize:], func(kind uint16, value []byte) error {
		switch kind {
		case ifaAddress:
			address = value
		case ifaLocal:
			local = value
		}
		return nil
	})
	if err != nil {
		return 0, "", err
	}
	if local != nil {
		address = local
	}
	addr, err := nativeIP(family, address)
	if err != nil {
		return 0, "", err
	}
	return index, netip.PrefixFrom(addr, bits).String(), nil
}

type routeDecode struct {
	records   []*v1.Record
	nexthopID uint32
}

type routeAttributes struct {
	destination []byte
	source      []byte
	preferred   []byte
	via         []byte
	multipath   []byte
	nexthopID   uint32
}

func decodeRouteAttributes(data []byte, family byte, out *v1.Route) (routeAttributes, error) {
	var attributes routeAttributes
	decodeErr := walkAttributes(data, func(kind uint16, value []byte) error {
		var err error
		switch kind {
		case rtaDestination:
			attributes.destination = value
		case rtaSource:
			attributes.source = value
			_, err = nativeIP(family, value)
		case rtaOutputInterface:
			out.InterfaceIndex, err = nativeU32(value)
		case rtaGateway:
			out.Gateway, err = nativeAddress(family, value)
		case rtaPriority:
			out.Priority, err = nativeU32(value)
		case rtaPreferredSource:
			attributes.preferred = value
			_, err = nativeIP(family, value)
		case rtaMultipath:
			attributes.multipath = value
		case rtaTable:
			out.Table, err = nativeU32(value)
		case rtaVia:
			attributes.via = value
		case rtaNexthopID:
			attributes.nexthopID, err = nativeU32(value)
			if err == nil && attributes.nexthopID == 0 {
				return errMalformed
			}
		}
		return err
	})
	return attributes, decodeErr
}

func decodeRouteDestination(family byte, bits int, destination []byte) (string, error) {
	var address netip.Addr
	if destination == nil {
		if bits != 0 {
			return "", errMalformed
		}
		address = netip.IPv6Unspecified()
		if family == familyIPv4 {
			address = netip.IPv4Unspecified()
		}
	} else {
		var err error
		address, err = nativeIP(family, destination)
		if err != nil {
			return "", err
		}
	}
	return netip.PrefixFrom(address, bits).Masked().String(), nil
}

func decodeRoute(data []byte, namespace string) (routeDecode, error) {
	var result routeDecode
	if len(data) < rtMsgSize {
		return result, errMalformed
	}
	family, bits := data[0], int(data[1])
	maxBits, err := familyPrefixBits(family)
	if err != nil {
		return result, err
	}
	if bits > maxBits || int(data[rtMsgSourceBitsOffset]) > maxBits {
		return result, errMalformed
	}
	out := &v1.Route{Family: familyName(family), Namespace: namespace, Table: uint32(data[rtMsgTableOffset])}
	attributes, err := decodeRouteAttributes(data[rtMsgSize:], family, out)
	if err != nil {
		return result, err
	}
	result.nexthopID = attributes.nexthopID
	if data[rtMsgSourceBitsOffset] != 0 && attributes.source == nil {
		return result, errMalformed
	}
	out.Destination, err = decodeRouteDestination(family, bits, attributes.destination)
	if err != nil {
		return result, err
	}
	if attributes.via != nil {
		out.Gateway, err = decodeVia(attributes.via)
		if err != nil {
			return result, err
		}
	}
	base := namespace + "/" + hex.EncodeToString(
		data[:rtMsgSize],
	) + "/" + hex.EncodeToString(
		attributes.source,
	) + "/" + hex.EncodeToString(
		attributes.preferred,
	) + "/" + strconv.FormatUint(
		uint64(result.nexthopID),
		10,
	)
	if attributes.multipath == nil {
		result.records = []*v1.Record{newRouteRecord(base, out, "")}
		return result, nil
	}
	result.records, err = decodeMultipathRoutes(attributes.multipath, family, base, out)
	if err != nil {
		return routeDecode{}, err
	}
	return result, nil
}

func newRouteRecord(base string, route *v1.Route, extra string) *v1.Record {
	identity := fmt.Sprintf(
		"%s/%s/%s/%d/%d/%d/%s",
		base,
		route.GetDestination(),
		route.GetGateway(),
		route.GetInterfaceIndex(),
		route.GetTable(),
		route.GetPriority(),
		extra,
	)
	return &v1.Record{Id: stableID("route", identity), Value: &v1.Record_Route{Route: route}}
}

func decodeMultipathRoutes(data []byte, family byte, base string, original *v1.Route) ([]*v1.Record, error) {
	if len(data) == 0 {
		return nil, errMalformed
	}
	var records []*v1.Record
	for len(data) != 0 {
		next, size, err := decodeRouteNexthop(data, family, original)
		if err != nil {
			return nil, err
		}
		extra := hex.EncodeToString(data[rtNextHopFlagsOffset:rtNextHopIndexOffset])
		records = append(records, newRouteRecord(base, next, extra))
		remaining, err := alignedTail(data, size)
		if err != nil {
			return nil, err
		}
		data = remaining
	}
	return records, nil
}

func decodeRouteNexthop(data []byte, family byte, original *v1.Route) (*v1.Route, int, error) {
	if len(data) < rtNextHopSize {
		return nil, 0, errMalformed
	}
	size := int(binary.NativeEndian.Uint16(data))
	if size < rtNextHopSize || size > len(data) {
		return nil, 0, errMalformed
	}
	index := binary.NativeEndian.Uint32(data[rtNextHopIndexOffset:])
	if index > math.MaxInt32 {
		return nil, 0, errMalformed
	}
	next := &v1.Route{
		Destination:    original.GetDestination(),
		Gateway:        original.GetGateway(),
		InterfaceIndex: index,
		Table:          original.GetTable(),
		Priority:       original.GetPriority(),
		Family:         original.GetFamily(),
		Namespace:      original.GetNamespace(),
	}
	decodeErr := walkAttributes(data[rtNextHopSize:size], func(kind uint16, value []byte) error {
		var err error
		switch kind {
		case rtaGateway:
			next.Gateway, err = nativeAddress(family, value)
		case rtaVia:
			next.Gateway, err = decodeVia(value)
		}
		return err
	})
	if decodeErr != nil {
		return nil, 0, decodeErr
	}
	return next, size, nil
}

func decodeVia(data []byte) (string, error) {
	if len(data) < nativeU16Size {
		return "", errMalformed
	}
	family := binary.NativeEndian.Uint16(data)
	if family != familyIPv4 && family != familyIPv6 {
		return "", errFamily
	}
	return nativeAddress(byte(family), data[nativeU16Size:])
}

func decodeNeighbor(data []byte, namespace string) (*v1.Neighbor, error) {
	if len(data) < ndMsgSize {
		return nil, errMalformed
	}
	family := data[0]
	if family != familyIPv4 && family != familyIPv6 {
		return nil, errFamily
	}
	index := binary.NativeEndian.Uint32(data[ndMsgIndexOffset:])
	if index == 0 || index > math.MaxInt32 {
		return nil, errMalformed
	}
	out := &v1.Neighbor{
		InterfaceIndex: index,
		Namespace:      namespace,
		State:          neighborState(binary.NativeEndian.Uint16(data[ndMsgStateOffset:])),
	}
	decodeErr := walkAttributes(data[ndMsgSize:], func(kind uint16, value []byte) error {
		switch kind {
		case ndaDestination:
			var err error
			out.Address, err = nativeAddress(family, value)
			return err
		case ndaLinkLayerAddr:
			if len(value) > maxHardwareAddrSize {
				return errMalformed
			}
			out.HardwareAddress = net.HardwareAddr(value).String()
		}
		return nil
	})
	if decodeErr != nil {
		return nil, decodeErr
	}
	if out.GetAddress() == "" {
		return nil, errMalformed
	}
	return out, nil
}

func neighborState(state uint16) string {
	if state == 0 {
		return "NONE"
	}
	states := [...]string{"INCOMPLETE", "REACHABLE", "STALE", "DELAY", "PROBE", "FAILED", "NOARP", "PERMANENT"}
	values := make([]string, 0, len(states)+1)
	for i, name := range states {
		if state&(1<<i) != 0 {
			values = append(values, name)
		}
	}
	if unknown := state &^ neighborStateMask; unknown != 0 {
		values = append(values, fmt.Sprintf("0x%x", unknown))
	}
	return strings.Join(values, "|")
}

func decodeSocketIdentity(data []byte) (byte, uint64, uint64, error) {
	if len(data) < inetDiagSize || len(data) > maxDatagram {
		return 0, 0, 0, errMalformed
	}
	family := data[0]
	if family != familyIPv4 && family != familyIPv6 {
		return 0, 0, 0, errFamily
	}
	if err := walkAttributes(data[inetDiagSize:], func(uint16, []byte) error { return nil }); err != nil {
		return 0, 0, 0, err
	}
	// inet_diag_sockid stores cookie words in native order, unlike its ports.
	cookie := uint64(binary.NativeEndian.Uint32(data[inetDiagCookieLowOffset:])) |
		uint64(binary.NativeEndian.Uint32(data[inetDiagCookieHighOffset:]))<<nativeU32Bits
	return family, cookie, uint64(binary.NativeEndian.Uint32(data[inetDiagInodeOffset:])), nil
}

func decodeSocket(data []byte, protocol, namespace string) (*v1.Socket, error) {
	family, cookie, inode, err := decodeSocketIdentity(data)
	if err != nil {
		return nil, err
	}
	length := net.IPv6len
	if family == familyIPv4 {
		length = net.IPv4len
	}
	local, err := nativeAddress(family, data[inetDiagSourceAddrOffset:inetDiagSourceAddrOffset+length])
	if err != nil {
		return nil, err
	}
	remote, err := nativeAddress(family, data[inetDiagDestAddrOffset:inetDiagDestAddrOffset+length])
	if err != nil {
		return nil, err
	}
	out := &v1.Socket{
		Protocol:      protocol,
		Family:        familyName(family),
		LocalAddress:  local,
		LocalPort:     uint32(binary.BigEndian.Uint16(data[inetDiagSourcePortOffset:])),
		RemoteAddress: remote,
		RemotePort:    uint32(binary.BigEndian.Uint16(data[inetDiagDestPortOffset:])),
		State:         SocketState(protocol, data[1]),
		Inode:         inode,
		Namespace:     namespace,
		Cookie:        cookie,
	}
	return out, nil
}

// SocketState labels the native Linux TCP or UDP socket state.
func SocketState(protocol string, state byte) string {
	if protocol == socketProtocolUDP && state == tcpClosedState {
		return "UNCONN"
	}
	states := [...]string{
		"UNKNOWN",
		"ESTABLISHED",
		"SYN_SENT",
		"SYN_RECV",
		"FIN_WAIT1",
		"FIN_WAIT2",
		"TIME_WAIT",
		"CLOSE",
		"CLOSE_WAIT",
		"LAST_ACK",
		"LISTEN",
		"CLOSING",
		"NEW_SYN_RECV",
		"BOUND_INACTIVE",
	}
	if int(state) < len(states) {
		return states[state]
	}
	return "STATE_" + strconv.Itoa(int(state))
}

func socketID(s *v1.Socket) string {
	return s.GetNamespace() + "/socket/" + strconv.FormatUint(s.GetCookie(), 16)
}

func stableID(kind, identity string) string {
	digest := sha256.Sum256([]byte(identity))
	return kind + "/" + hex.EncodeToString(digest[:16])
}
