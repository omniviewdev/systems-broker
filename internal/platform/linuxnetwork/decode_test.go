//nolint:testpackage // Private binary decoders and identity helpers need malformed native payload fixtures.
package linuxnetwork

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"slices"
	"testing"
)

func testU32(value uint32) []byte {
	out := make([]byte, 4)
	binary.NativeEndian.PutUint32(out, value)
	return out
}

func testAttribute(kind uint16, value []byte) []byte {
	out := make([]byte, align4(4+len(value)))
	binary.NativeEndian.PutUint16(out, uint16(4+len(value)))
	binary.NativeEndian.PutUint16(out[2:], kind)
	copy(out[4:], value)
	return out
}

func testPayload(headerSize int, attributes ...[]byte) []byte {
	size := headerSize
	for _, attribute := range attributes {
		size += len(attribute)
	}
	out := make([]byte, size)
	offset := headerSize
	for _, attribute := range attributes {
		offset += copy(out[offset:], attribute)
	}
	return out
}

func testLinkPayload() []byte {
	stats := make([]byte, 64)
	for i := range 8 {
		binary.NativeEndian.PutUint64(stats[i*8:], (1<<40)+uint64(i))
	}
	out := testPayload(16,
		testAttribute(3, []byte("eth0\x00")),
		testAttribute(1, []byte{0, 1, 2, 3, 4, 5}),
		testAttribute(4, testU32(1500)),
		testAttribute(16, []byte{5}),
		testAttribute(23, stats),
	)
	binary.NativeEndian.PutUint32(out[4:], 7)
	binary.NativeEndian.PutUint32(out[8:], 1)
	return out
}

func testSocketPayload(family byte) []byte {
	out := make([]byte, 72)
	out[0], out[1] = family, 10
	binary.BigEndian.PutUint16(out[4:], 443)
	binary.BigEndian.PutUint16(out[6:], 49152)
	if family == familyIPv4 {
		copy(out[8:], []byte{192, 0, 2, 1})
		copy(out[24:], []byte{198, 51, 100, 2})
	} else {
		local := netip.MustParseAddr("2001:db8::1").As16()
		remote := netip.MustParseAddr("2001:db8::2").As16()
		copy(out[8:], local[:])
		copy(out[24:], remote[:])
	}
	binary.NativeEndian.PutUint32(out[44:], 0x11223344)
	binary.NativeEndian.PutUint32(out[48:], 0x01020304)
	binary.NativeEndian.PutUint32(out[68:], 99)
	return out
}

func testRoutePayload() []byte {
	out := testPayload(12,
		testAttribute(1, []byte{192, 0, 2, 0}),
		testAttribute(5, []byte{192, 0, 2, 1}),
		testAttribute(4, testU32(7)),
		testAttribute(6, testU32(20)),
		testAttribute(15, testU32(1000)),
	)
	out[0], out[1], out[4], out[5], out[7] = familyIPv4, 24, 254, 2, 1
	return out
}

func testNeighborPayload() []byte {
	out := testPayload(12,
		testAttribute(1, []byte{192, 0, 2, 1}),
		testAttribute(2, []byte{0, 1, 2, 3, 4, 5}),
	)
	out[0] = familyIPv4
	binary.NativeEndian.PutUint32(out[4:], 7)
	binary.NativeEndian.PutUint16(out[8:], 2)
	return out
}

func testLinkWithoutStats() []byte {
	payload := testPayload(16, testAttribute(3, []byte("lo\x00")))
	binary.NativeEndian.PutUint32(payload[4:], 1)
	return payload
}

func TestDecodeLink64BitCounters(t *testing.T) {
	t.Parallel()
	link, hasStats, err := decodeLink(testLinkPayload(), "net:[42]", true)
	if err != nil {
		t.Fatal(err)
	}
	if !hasStats || link.CountersAvailable == nil || !link.GetCountersAvailable() ||
		link.GetIndex() != 7 || link.GetName() != "eth0" || link.GetMtu() != 1500 || !link.GetUp() ||
		link.GetHardwareAddress() != "00:01:02:03:04:05" ||
		link.GetNamespace() != "net:[42]" {
		t.Fatalf("bad link: %v; statistics present: %t", link, hasStats)
	}
	if link.GetRxPackets() != 1<<40 || link.GetTxPackets() != (1<<40)+1 || link.GetRxBytes() != (1<<40)+2 ||
		link.GetTxBytes() != (1<<40)+3 ||
		link.GetRxErrors() != (1<<40)+4 ||
		link.GetTxErrors() != (1<<40)+5 || link.GetRxDrops() != (1<<40)+6 || link.GetTxDrops() != (1<<40)+7 {
		t.Fatalf("64-bit counters lost: %v", link)
	}
	if link.GetLinkState() != "dormant" || !link.GetUp() {
		t.Fatalf("operational state was replaced by administrative flags: %v", link)
	}
}

func TestDecodeLinkMissingStatisticsStayExplicit(t *testing.T) {
	t.Parallel()
	missing, present, missingErr := decodeLink(testLinkWithoutStats(), "net:[42]", true)
	if missingErr != nil || present || missing.CountersAvailable == nil || missing.GetCountersAvailable() ||
		missing.GetName() != "lo" || missing.RxErrors != nil || missing.TxErrors != nil ||
		missing.RxDrops != nil || missing.TxDrops != nil || missing.LinkState != nil {
		t.Fatalf("missing statistics must remain explicit: %v %t %v", missing, present, missingErr)
	}
}

func TestDecodeLinkTruncatedOptionalCounters(t *testing.T) {
	t.Parallel()
	truncated := append(testLinkWithoutStats(), testAttribute(23, []byte{1})...)
	missing, present, missingErr := decodeLink(truncated, "net:[42]", true)
	if missingErr != nil || present || missing.CountersAvailable == nil || missing.GetCountersAvailable() {
		t.Fatalf("malformed optional counters removed the interface or looked measured: %v %v", missing, missingErr)
	}
}

func TestDecodeLinkIdleCountersAreMeasuredZero(t *testing.T) {
	t.Parallel()
	idle := append(testLinkWithoutStats(), testAttribute(23, make([]byte, 48))...)
	zero, present, idleErr := decodeLink(idle, "net:[42]", true)
	if idleErr != nil || !present || !zero.GetCountersAvailable() || zero.GetRxBytes() != 0 ||
		zero.RxErrors == nil || zero.TxErrors == nil || zero.RxDrops != nil || zero.TxDrops != nil {
		t.Fatalf("idle interface counters mistaken for unavailable: %v %v", zero, idleErr)
	}
}

func TestDecodeLink32BitStatistics(t *testing.T) {
	t.Parallel()
	stats := make([]byte, 32)
	binary.NativeEndian.PutUint32(stats, 4294967295)
	binary.NativeEndian.PutUint32(stats[28:], 123)
	withStats := append(testLinkWithoutStats(), testAttribute(7, stats)...)
	legacy, legacyPresent, legacyErr := decodeLink(withStats, "net:[42]", true)
	if legacyErr != nil || !legacyPresent || legacy.GetRxPackets() != 4294967295 ||
		legacy.RxDrops == nil || legacy.GetRxDrops() != 0 || legacy.GetTxDrops() != 123 {
		t.Fatalf("32-bit statistics: %v %t %v", legacy, legacyPresent, legacyErr)
	}
}

func TestDecodeCounterOnlyLinkIgnoresOptionalMetadata(t *testing.T) {
	t.Parallel()
	payload := append(testLinkPayload(), testAttribute(iflaMTU, []byte{1})...)
	link, measured, err := decodeLink(payload, "net:[42]", false)
	if err != nil || !measured || link.GetRxBytes() == 0 || link.GetName() == "" {
		t.Fatalf("a malformed optional MTU interrupted traffic counters: %v, %v", link, err)
	}
	if link.GetMtu() != 0 || link.GetUp() || link.LinkState != nil || link.GetHardwareAddress() != "" {
		t.Fatal("counter-only link decoded metadata")
	}
}

func TestDecodeAddresses(t *testing.T) {
	t.Parallel()
	data := testPayload(8,
		testAttribute(1, []byte{192, 0, 2, 254}),
		testAttribute(2, []byte{192, 0, 2, 1}),
	)
	data[0], data[1] = familyIPv4, 24
	binary.NativeEndian.PutUint32(data[4:], 7)
	index, address, err := decodeAddress(data)
	if err != nil || index != 7 || address != "192.0.2.1/24" {
		t.Fatalf("local point-to-point address not preferred: %d %s %v", index, address, err)
	}
	v6 := netip.MustParseAddr("2001:db8::42").As16()
	data = testPayload(8, testAttribute(1, v6[:]))
	data[0], data[1] = familyIPv6, 64
	binary.NativeEndian.PutUint32(data[4:], 7)
	_, ipv6Address, ipv6Err := decodeAddress(data)
	if ipv6Err != nil || ipv6Address != "2001:db8::42/64" {
		t.Fatalf("IPv6 address: %s %v", ipv6Address, ipv6Err)
	}
	data[1] = 129
	if _, _, prefixErr := decodeAddress(data); !errors.Is(prefixErr, errMalformed) {
		t.Fatalf("invalid prefix accepted: %v", prefixErr)
	}
}

func TestDecodeRoutesDefaultMultipathAndVia(t *testing.T) {
	t.Parallel()
	decoded, err := decodeRoute(testRoutePayload(), "net:[42]")
	if err != nil || len(decoded.records) != 1 {
		t.Fatalf("route decode: %v %v", decoded, err)
	}
	route := decoded.records[0].GetRoute()
	if route.GetDestination() != "192.0.2.0/24" || route.GetGateway() != "192.0.2.1" ||
		route.GetInterfaceIndex() != 7 || route.GetTable() != 1000 || route.GetPriority() != 20 ||
		route.GetFamily() != "ipv4" {
		t.Fatalf("route fields: %v", route)
	}
	otherNamespace, namespaceErr := decodeRoute(testRoutePayload(), "net:[43]")
	if namespaceErr != nil || len(otherNamespace.records) != 1 ||
		decoded.records[0].GetId() == otherNamespace.records[0].GetId() {
		t.Fatalf("identical routes crossed namespace identities: %v %v", otherNamespace, namespaceErr)
	}
	base := make([]byte, 12)
	base[0], base[4], base[7] = familyIPv6, 254, 1
	decoded, err = decodeRoute(base, "net:[42]")
	if err != nil || len(decoded.records) != 1 || decoded.records[0].GetRoute().GetDestination() != "::/0" {
		t.Fatalf("default IPv6 route: %v %v", decoded, err)
	}
	base[0] = familyIPv4
	paths := make([]byte, 0, 32)
	for _, index := range []uint32{7, 8} {
		path := testPayload(8, testAttribute(5, []byte{192, 0, 2, byte(index)}))
		binary.NativeEndian.PutUint32(path[4:], index)
		binary.NativeEndian.PutUint16(path, uint16(len(path)))
		paths = append(paths, path...)
	}
	multipath := testPayload(0, base, testAttribute(9, paths))
	decoded, err = decodeRoute(multipath, "net:[42]")
	if err != nil || len(decoded.records) != 2 || decoded.records[0].GetId() == decoded.records[1].GetId() ||
		decoded.records[1].GetRoute().GetInterfaceIndex() != 8 {
		t.Fatalf("multipath route: %v %v", decoded, err)
	}
	via := make([]byte, 18)
	binary.NativeEndian.PutUint16(via, familyIPv6)
	gateway := netip.MustParseAddr("2001:db8::1").As16()
	copy(via[2:], gateway[:])
	withVia := testPayload(0, base, testAttribute(18, via))
	decoded, err = decodeRoute(withVia, "net:[42]")
	if err != nil || len(decoded.records) != 1 ||
		decoded.records[0].GetRoute().GetGateway() != "2001:db8::1" {
		t.Fatalf("cross-family RTA_VIA: %v %v", decoded, err)
	}
	withNexthop := testPayload(0, base, testAttribute(30, testU32(55)))
	decoded, err = decodeRoute(withNexthop, "net:[42]")
	if err != nil || decoded.nexthopID != 55 {
		t.Fatalf("external nexthop must be explicit: %v %v", decoded, err)
	}
	emptyMultipath := testPayload(0, base, testAttribute(9, nil))
	if _, multipathErr := decodeRoute(emptyMultipath, "net:[42]"); !errors.Is(multipathErr, errMalformed) {
		t.Fatalf("empty multipath silently discarded: %v", multipathErr)
	}
}

func TestDecodeNeighbors(t *testing.T) {
	t.Parallel()
	neighbor, err := decodeNeighbor(testNeighborPayload(), "net:[42]")
	if err != nil || neighbor.GetAddress() != "192.0.2.1" || neighbor.GetState() != "REACHABLE" ||
		neighbor.GetInterfaceIndex() != 7 || neighbor.GetHardwareAddress() != "00:01:02:03:04:05" {
		t.Fatalf("neighbor: %v %v", neighbor, err)
	}
	if got := neighborState(2 | 4 | 0x100); got != "REACHABLE|STALE|0x100" {
		t.Fatalf("unknown neighbor state flags lost: %s", got)
	}
}

func TestDecodeSocketPortsFamiliesAndCookie(t *testing.T) {
	t.Parallel()
	for _, family := range []byte{familyIPv4, familyIPv6} {
		data := testSocketPayload(family)
		socket, err := decodeSocket(data, "tcp", "net:[42]")
		if err != nil || socket.GetCookie() != 0x0102030411223344 || socket.GetInode() != 99 ||
			socket.GetLocalPort() != 443 || socket.GetRemotePort() != 49152 ||
			socket.GetState() != "LISTEN" || socket.GetOwnershipComplete() {
			t.Fatalf("socket: %v %v", socket, err)
		}
		if family == familyIPv6 && socket.GetLocalAddress() != "2001:db8::1" ||
			family == familyIPv4 && socket.GetLocalAddress() != "192.0.2.1" {
			t.Fatalf("address endian error: %v", socket)
		}
		data[1] = 7
		udp, err := decodeSocket(data, "udp", "net:[42]")
		if err != nil || udp.GetState() != "UNCONN" {
			t.Fatalf("UDP state: %v %v", udp, err)
		}
		_, cookie, inode, err := decodeSocketIdentity(data)
		if err != nil || cookie != socket.GetCookie() || inode != socket.GetInode() {
			t.Fatalf("identity-only decoder diverged: %x %d %v", cookie, inode, err)
		}
	}
	if got := SocketState("tcp", 255); got != "STATE_255" {
		t.Fatalf("unknown state hidden: %s", got)
	}
}

func TestSocketIdentityUsesLifetimeAndNamespace(t *testing.T) {
	t.Parallel()
	data := testSocketPayload(familyIPv4)
	first, err := decodeSocket(data, "tcp", "net:[42]")
	if err != nil {
		t.Fatal(err)
	}
	otherNamespace, err := decodeSocket(data, "tcp", "net:[43]")
	if err != nil {
		t.Fatal(err)
	}
	binary.NativeEndian.PutUint32(data[44:], 2)
	reused, err := decodeSocket(data, "tcp", "net:[42]")
	if err != nil {
		t.Fatal(err)
	}
	if socketID(first) == socketID(reused) || socketID(first) == socketID(otherNamespace) {
		t.Fatal("socket identity collapsed a namespace or cookie lifetime")
	}
}

func TestMalformedNativeMessages(t *testing.T) {
	t.Parallel()
	for _, data := range [][]byte{nil, {0}, {4, 0, 1}, {3, 0, 1, 0}, {255, 255, 0, 0}} {
		if _, _, err := decodeLink(data, "net:[42]", true); err == nil {
			t.Fatalf("link accepted malformed data: %x", data)
		}
		if _, _, err := decodeAddress(data); err == nil {
			t.Fatalf("address accepted malformed data: %x", data)
		}
		if _, err := decodeRoute(data, "net:[42]"); err == nil {
			t.Fatalf("route accepted malformed data: %x", data)
		}
		if _, err := decodeNeighbor(data, "net:[42]"); err == nil {
			t.Fatalf("neighbor accepted malformed data: %x", data)
		}
		if _, err := decodeSocket(data, "tcp", "net:[42]"); err == nil {
			t.Fatalf("socket accepted malformed data: %x", data)
		}
	}
	badTail := append(testSocketPayload(familyIPv4), []byte{0, 0, 0, 0}...)
	if _, err := decodeSocket(badTail, "tcp", "net:[42]"); !errors.Is(err, errMalformed) {
		t.Fatalf("bad diagnostic attributes accepted: %v", err)
	}
	large := make([]byte, maxDatagram+1)
	if err := walkAttributes(large, func(uint16, []byte) error { return nil }); err == nil {
		t.Fatal("oversized attributes accepted")
	}
}

func FuzzNativeDecoders(f *testing.F) {
	for _, seed := range [][]byte{
		testLinkPayload(), testRoutePayload(), testNeighborPayload(),
		testSocketPayload(familyIPv4), testSocketPayload(familyIPv6), {0, 0, 0, 0},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _, _ = decodeLink(data, "net:[42]", true)
		_, _, _ = decodeAddress(data)
		_, _ = decodeRoute(data, "net:[42]")
		_, _ = decodeNeighbor(data, "net:[42]")
		_, _ = decodeSocket(data, "tcp", "net:[42]")
		_, _, _, _ = decodeSocketIdentity(data)
	})
}

func BenchmarkDecodeSocket(b *testing.B) {
	data := testSocketPayload(familyIPv6)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		if _, err := decodeSocket(data, "tcp", "net:[42]"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeSocketIdentity(b *testing.B) {
	data := testSocketPayload(familyIPv6)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, _, err := decodeSocketIdentity(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeLink(b *testing.B) {
	data := testLinkPayload()
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := decodeLink(data, "net:[42]", true); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeRoute(b *testing.B) {
	data := testRoutePayload()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := decodeRoute(data, "net:[42]"); err != nil {
			b.Fatal(err)
		}
	}
}

func TestDecodeLinkErrorClassesAndRelations(t *testing.T) {
	t.Parallel()
	stats := make([]byte, 24*8)
	for i := range 24 {
		binary.NativeEndian.PutUint64(stats[i*8:], uint64(100+i))
	}
	vlanID := make([]byte, 2)
	binary.NativeEndian.PutUint16(vlanID, 42)
	payload := testPayload(16,
		testAttribute(iflaIfName, []byte("vlan42\x00")),
		testAttribute(iflaStats64, stats),
		testAttribute(iflaCarrier, []byte{0}),
		testAttribute(iflaCarrierChanges, testU32(5)),
		testAttribute(iflaLink, testU32(3)),
		testAttribute(iflaMaster, testU32(0)),
		testAttribute(iflaLinkInfo, slices.Concat(
			testAttribute(iflaInfoKind, []byte("vlan\x00")),
			testAttribute(iflaInfoData, slices.Concat(
				testAttribute(iflaVLANID, vlanID), testAttribute(iflaVLANProtocol, []byte{0x88, 0xa8}))))),
	)
	binary.NativeEndian.PutUint32(payload[4:], 9)
	link, _, err := decodeLink(payload, "net:[42]", true)
	if err != nil {
		t.Fatal(err)
	}
	errs := link.GetErrors()
	if errs.GetMulticast() != 108 || errs.GetRxCrcErrors() != 112 || errs.GetTxCarrierErrors() != 117 ||
		errs.GetTxWindowErrors() != 120 || errs.GetRxNohandler() != 123 {
		t.Fatalf("stats64 error classes out of order: %v", errs)
	}
	if link.Carrier == nil || link.GetCarrier() || link.GetCarrierChanges() != 5 || link.GetParentIndex() != 3 ||
		link.MasterIndex != nil || link.GetVlan().GetId() != 42 || link.GetVlan().GetProtocol() != "802.1ad" {
		t.Fatalf("carrier, parent, master or VLAN: %v", link)
	}
	counters, _, err := decodeLink(payload, "net:[42]", false)
	if err != nil || counters.GetErrors() == nil || counters.Carrier != nil || counters.GetVlan() != nil {
		t.Fatalf("counter-only reads keep error counters and skip relations: %v %v", counters, err)
	}
}

func TestDecodeLinkMalformedRelationsStayAbsent(t *testing.T) {
	t.Parallel()
	for _, attribute := range [][]byte{
		testAttribute(iflaCarrier, []byte{1, 1}),
		testAttribute(iflaCarrierChanges, []byte{1}),
		testAttribute(iflaLinkInfo, []byte{0xff, 0xff, 1, 0, 9}),
		testAttribute(iflaLinkInfo, testAttribute(iflaInfoKind, []byte("Bond Mode\x00"))),
	} {
		payload := slices.Concat(testLinkPayload(), attribute)
		link, _, err := decodeLink(payload, "net:[42]", true)
		if err != nil {
			t.Fatalf("a malformed optional attribute failed the link: %v", err)
		}
		if link.Carrier != nil || link.CarrierChanges != nil || link.LinkKind != nil || link.GetBond() != nil {
			t.Fatalf("malformed relation produced a value: %v", link)
		}
	}
	bond := slices.Concat(testLinkPayload(), testAttribute(iflaLinkInfo, slices.Concat(
		testAttribute(iflaInfoKind, []byte("bond\x00")), testAttribute(iflaInfoData, []byte{0xff, 0, 1, 0}))))
	if link, _, err := decodeLink(
		bond,
		"net:[42]",
		true,
	); err != nil || link.GetLinkKind() != "bond" ||
		link.GetBond() != nil {
		t.Fatalf("malformed bond data must drop only the bond detail: %v %v", link, err)
	}
	// IFLA_LINK equal to the own index, or in another namespace, is no parent.
	for _, attributes := range [][]byte{
		testAttribute(iflaLink, testU32(7)),
		slices.Concat(testAttribute(iflaLink, testU32(2)), testAttribute(iflaLinkNetnsID, testU32(0))),
	} {
		link, _, err := decodeLink(slices.Concat(testLinkPayload(), attributes), "net:[42]", true)
		if err != nil || link.ParentIndex != nil {
			t.Fatalf("parent index: %v %v", link, err)
		}
	}
}
