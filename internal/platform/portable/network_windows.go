//go:build windows

package portable

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	windowsSocketHeaderBytes = 4
	windowsUDP4RowBytes      = 12
	windowsTCP4RowBytes      = 24
	windowsUDP6RowBytes      = 28
	windowsTCP6RowBytes      = 56
	windowsUDP4LocalAddress  = 0
	windowsUDP4LocalPort     = 4
	windowsUDP4PID           = 8
	windowsTCP4State         = 0
	windowsTCP4LocalAddress  = 4
	windowsTCP4LocalPort     = 8
	windowsTCP4RemoteAddress = 12
	windowsTCP4RemotePort    = 16
	windowsTCP4PID           = 20
	windowsIPv6LocalScope    = 16
	windowsIPv6LocalPort     = 20
	windowsUDP6PID           = 24
	windowsTCP6RemoteAddress = 24
	windowsTCP6RemoteScope   = 40
	windowsTCP6RemotePort    = 44
	windowsTCP6State         = 48
	windowsTCP6PID           = 52
	windowsUDPTableOwnerPID  = 1
	windowsTCPTableOwnerAll  = 5
	windowsCompartmentPart   = "/compartment:"
	windowsIPv4Bits          = net.IPv4len * 8
	windowsIPv6Bits          = net.IPv6len * 8
)

func ipv6Address(raw []byte, scope uint32) string {
	value := net.IP(raw).String()
	if scope != 0 && (net.IP(raw).IsLinkLocalUnicast() || net.IP(raw).IsLinkLocalMulticast()) {
		value += "%" + strconv.FormatUint(uint64(scope), 10)
	}
	return value
}

func windowsInterfaceCounters(ctx context.Context) (map[uint32]interfaceCounters, error) {
	if err := windowsNative.interfaceEntry.Find(); err != nil {
		return nil, err
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	if len(interfaces) > maxInterfaces {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native interface count exceeds limit")
	}
	result := make(map[uint32]interfaceCounters, len(interfaces))
	var firstError error
	for i := range interfaces {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		iface := &interfaces[i]
		if iface.Index <= 0 || iface.Index > math.MaxUint32 {
			return nil, errors.New("native interface index exceeds ABI bound")
		}
		row := windows.MibIfRow2{InterfaceIndex: uint32(iface.Index)}
		status, _, _ := windowsNative.interfaceEntry.Call(uintptr(unsafe.Pointer(&row)))
		runtime.KeepAlive(&row)
		if status != 0 {
			if firstError == nil {
				firstError = windows.Errno(status)
			}
			continue
		}
		if row.InNUcastPkts > math.MaxUint64-row.InUcastPkts ||
			row.OutNUcastPkts > math.MaxUint64-row.OutUcastPkts {
			return nil, errors.New("native interface packet counter exceeds bound")
		}
		result[row.InterfaceIndex] = interfaceCounters{rxBytes: row.InOctets, txBytes: row.OutOctets,
			rxPackets: row.InUcastPkts + row.InNUcastPkts, txPackets: row.OutUcastPkts + row.OutNUcastPkts,
			rxErrors: row.InErrors, txErrors: row.OutErrors}
	}
	return result, firstError
}

func windowsIPTable(
	ctx context.Context,
	procedure *windows.LazyProc,
	family uint32,
	tableClass uint32,
) ([]byte, error) {
	if err := procedure.Find(); err != nil {
		return nil, windowsFailure("native IP Helper table", err)
	}
	var needed uint32
	for range windowsSystemReadAttempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var buffer []byte
		var size uint32 // the buffer's size when the call starts; what the system wrote, or needs, after it
		if needed != 0 {
			// A connection may start before the next read: the buffer has a
			// reserve above the size that the system said.
			bufferSize, ok := nativeBufferSize(uint64(needed), maxNativeBytes)
			if !ok {
				return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native IP Helper table exceeds byte limit")
			}
			buffer, size = make([]byte, bufferSize), bufferSize
		}
		status := windowsIPTableCall(procedure, buffer, &size, family, tableClass)
		if status == 0 {
			if uint64(size) > uint64(len(buffer)) {
				return nil, errors.New("native IP Helper returned an invalid length")
			}
			return buffer[:size], nil
		}
		if status != uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil, windowsFailure("native IP Helper table", windows.Errno(status))
		}
		if size == 0 {
			return nil, errors.New("native IP Helper requested an empty buffer")
		}
		needed = size
	}
	return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native IP Helper table changed during four bounded reads")
}

type windowsSocketRow struct {
	socket *v1.Socket
	pid    uint32
}

func parseWindowsSocketTable(ctx context.Context, buffer []byte, family uint32, tcp bool) ([]windowsSocketRow, error) {
	return appendWindowsSocketTable(ctx, nil, buffer, family, tcp)
}

func windowsIPTableCall(
	procedure *windows.LazyProc,
	buffer []byte,
	size *uint32,
	family uint32,
	tableClass uint32,
) uintptr {
	if len(buffer) == 0 {
		status, _, _ := procedure.Call(0, uintptr(unsafe.Pointer(size)), 0, uintptr(family), uintptr(tableClass), 0)
		runtime.KeepAlive(size)
		return status
	}
	status, _, _ := procedure.Call(
		uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(size)), 0, uintptr(family), uintptr(tableClass), 0,
	)
	runtime.KeepAlive(buffer)
	runtime.KeepAlive(size)
	return status
}

func windowsSocketRowSize(family uint32, tcp bool) (int, error) {
	switch family {
	case windows.AF_INET:
		if tcp {
			return windowsTCP4RowBytes, nil
		}
		return windowsUDP4RowBytes, nil
	case windows.AF_INET6:
		if tcp {
			return windowsTCP6RowBytes, nil
		}
		return windowsUDP6RowBytes, nil
	default:
		return 0, errors.New("unsupported native socket table family")
	}
}

func appendWindowsSocketTable(
	ctx context.Context,
	rows []windowsSocketRow,
	buffer []byte,
	family uint32,
	tcp bool,
) ([]windowsSocketRow, error) {
	if len(buffer) < windowsSocketHeaderBytes {
		return nil, errors.New("short native socket table header")
	}
	rowSize, err := windowsSocketRowSize(family, tcp)
	if err != nil {
		return nil, err
	}
	count := binary.LittleEndian.Uint32(buffer)
	if count > maxSockets {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native socket count exceeds limit")
	}
	if int(count) > (len(buffer)-windowsSocketHeaderBytes)/rowSize {
		return nil, errors.New("native socket table count exceeds bounded buffer")
	}
	if int(count) > maxSockets-len(rows) {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native socket count exceeds limit")
	}
	start := len(rows)
	rows = slices.Grow(rows, int(count))
	rows = rows[:start+int(count)]
	for index := range int(count) {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		offset := windowsSocketHeaderBytes + index*rowSize
		row := buffer[offset : offset+rowSize]
		if family == windows.AF_INET6 {
			rows[start+index] = mapWindowsIPv6Socket(row, tcp)
		} else {
			rows[start+index] = mapWindowsIPv4Socket(row, tcp)
		}
	}
	return rows, nil
}

func mapWindowsIPv4Socket(row []byte, tcp bool) windowsSocketRow {
	entry := &v1.Socket{Protocol: udpProtocol, Family: ipv4Family, OwnershipComplete: false}
	if !tcp {
		entry.LocalAddress = net.IP(row[windowsUDP4LocalAddress : windowsUDP4LocalAddress+net.IPv4len]).String()
		entry.LocalPort = uint32(binary.BigEndian.Uint16(row[windowsUDP4LocalPort:]))
		return windowsSocketRow{socket: entry, pid: binary.LittleEndian.Uint32(row[windowsUDP4PID:])}
	}
	entry.Protocol = tcpProtocol
	entry.State = windowsTCPState(binary.LittleEndian.Uint32(row[windowsTCP4State:]))
	entry.LocalAddress = net.IP(row[windowsTCP4LocalAddress : windowsTCP4LocalAddress+net.IPv4len]).String()
	entry.RemoteAddress = net.IP(row[windowsTCP4RemoteAddress : windowsTCP4RemoteAddress+net.IPv4len]).String()
	entry.LocalPort = uint32(binary.BigEndian.Uint16(row[windowsTCP4LocalPort:]))
	entry.RemotePort = uint32(binary.BigEndian.Uint16(row[windowsTCP4RemotePort:]))
	return windowsSocketRow{socket: entry, pid: binary.LittleEndian.Uint32(row[windowsTCP4PID:])}
}

func mapWindowsIPv6Socket(row []byte, tcp bool) windowsSocketRow {
	entry := &v1.Socket{Protocol: udpProtocol, Family: ipv6Family, OwnershipComplete: false}
	entry.LocalAddress = ipv6Address(row[:net.IPv6len], binary.LittleEndian.Uint32(row[windowsIPv6LocalScope:]))
	entry.LocalPort = uint32(binary.BigEndian.Uint16(row[windowsIPv6LocalPort:]))
	if !tcp {
		return windowsSocketRow{socket: entry, pid: binary.LittleEndian.Uint32(row[windowsUDP6PID:])}
	}
	entry.Protocol = tcpProtocol
	entry.RemoteAddress = ipv6Address(
		row[windowsTCP6RemoteAddress:windowsTCP6RemoteAddress+net.IPv6len],
		binary.LittleEndian.Uint32(row[windowsTCP6RemoteScope:]),
	)
	entry.RemotePort = uint32(binary.BigEndian.Uint16(row[windowsTCP6RemotePort:]))
	entry.State = windowsTCPState(binary.LittleEndian.Uint32(row[windowsTCP6State:]))
	return windowsSocketRow{socket: entry, pid: binary.LittleEndian.Uint32(row[windowsTCP6PID:])}
}

func windowsTCPState(state uint32) string {
	states := [...]string{
		"", "CLOSED", "LISTEN", "SYN_SENT", "SYN_RECEIVED", "ESTABLISHED", "FIN_WAIT_1",
		"FIN_WAIT_2", "CLOSE_WAIT", "CLOSING", "LAST_ACK", "TIME_WAIT", "DELETE_TCB",
	}
	if state < uint32(len(states)) {
		return states[state]
	}
	return ""
}

func windowsProcessRefs(ctx context.Context, identity nativeIdentity) (map[uint32]*v1.ProcessRef, error) {
	buffer, err := windowsQuerySystem(ctx, windows.SystemProcessInformation)
	if err != nil {
		return nil, err
	}
	refs := make(map[uint32]*v1.ProcessRef)
	var count int
	for offset := 0; offset < len(buffer); {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		info, next, recordErr := windowsProcessRecord(buffer, offset)
		if recordErr != nil {
			return nil, recordErr
		}
		offset = next
		count++
		if count > maxProcesses {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native ownership process count exceeds limit")
		}
		if info.UniqueProcessID != 0 && info.UniqueProcessID <= math.MaxUint32 && info.CreateTime > 0 {
			refs[uint32(info.UniqueProcessID)] = processRef(
				identity,
				uint32(info.UniqueProcessID),
				uint64(info.CreateTime),
			)
		}
	}
	return refs, nil
}

func windowsSockets(ctx context.Context, identity nativeIdentity, notes *limitations) ([]*v1.Record, error) {
	ownerIdentity := identity
	ownerIdentity.namespace, _, _ = strings.Cut(identity.namespace, windowsCompartmentPart)
	before := windowsSocketOwners(ctx, &ownerIdentity, "before", notes)
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	rows, err := windowsSocketRows(ctx, notes)
	if err != nil {
		return nil, err
	}
	after := windowsSocketOwners(ctx, &ownerIdentity, "after", notes)
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextErr
	}
	records := make([]*v1.Record, 0, len(rows))
	occurrences := make(map[string]int, len(rows))
	for i := range rows {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		row := &rows[i]
		initial, final := before[row.pid], after[row.pid]
		if initial != nil && final != nil && initial.GetStartToken() == final.GetStartToken() {
			row.socket.Owners = []*v1.ProcessRef{initial}
		} else {
			notes.add("one or more owning PIDs could not be resolved to an unchanged native creation identity")
		}
		key := endpointKey(row.socket) + "/pid:" + strconv.FormatUint(uint64(row.pid), 10)
		occurrence := occurrences[key]
		occurrences[key]++
		records = append(records, socketRecord(identity, row.socket, key+"/occurrence:"+strconv.Itoa(occurrence)))
	}
	notes.add(
		"IP Helper exposes one owning PID per row, not all shared or duplicated handles; ownership_complete is false",
	)
	notes.add(
		"IP Helper exposes no socket lifetime cookie; endpoint/PID/occurrence IDs cannot distinguish socket reuse between samples",
	)
	return records, nil
}

func windowsSocketOwners(
	ctx context.Context,
	identity *nativeIdentity,
	phase string,
	notes *limitations,
) map[uint32]*v1.ProcessRef {
	refs, err := windowsProcessRefs(ctx, *identity)
	if err == nil {
		return refs
	}
	notes.add("native process identities unavailable " + phase + " socket snapshot; ownership is unknown")
	return nil
}

func windowsSocketRows(ctx context.Context, notes *limitations) ([]windowsSocketRow, error) {
	tables := [...]struct {
		family uint32
		tcp    bool
	}{{windows.AF_INET, true}, {windows.AF_INET6, true}, {windows.AF_INET, false}, {windows.AF_INET6, false}}
	var rows []windowsSocketRow
	var firstError error
	successes := 0
	for _, table := range tables {
		procedure, class, protocol := windowsNative.udpTable, uint32(windowsUDPTableOwnerPID), udpProtocol
		if table.tcp {
			procedure, class, protocol = windowsNative.tcpTable, windowsTCPTableOwnerAll, tcpProtocol
		}
		buffer, tableErr := windowsIPTable(ctx, procedure, table.family, class)
		if tableErr != nil {
			if contextErr := ctx.Err(); contextErr != nil {
				return nil, contextErr
			}
			if firstError == nil {
				firstError = tableErr
			}
			notes.add(fmt.Sprintf("native %s family %d table unavailable: %v", protocol, table.family, tableErr))
			continue
		}
		var mapErr error
		rows, mapErr = appendWindowsSocketTable(ctx, rows, buffer, table.family, table.tcp)
		if mapErr != nil {
			return nil, windowsFailure("native socket table", mapErr)
		}
		successes++
	}
	if successes == 0 {
		return nil, firstError
	}
	return rows, nil
}

func windowsRoutes(ctx context.Context, identity nativeIdentity) ([]*v1.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := windowsNative.forwardTable.Find(); err != nil {
		return nil, windowsFailure("GetIpForwardTable2", err)
	}
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_UNSPEC, &table); err != nil {
		return nil, windowsFailure("GetIpForwardTable2", err)
	}
	if table == nil {
		return nil, extension.Status(v1.Code_INTERNAL, "native route table is nil")
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	if table.NumEntries > maxSockets {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native route count exceeds limit")
	}
	rows := table.Rows()
	records := make([]*v1.Record, 0, len(rows))
	for i := range rows {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		record, mapErr := mapWindowsRoute(&identity, &rows[i])
		if mapErr != nil {
			return nil, mapErr
		}
		records = append(records, record)
	}
	return records, nil
}

func mapWindowsRoute(identity *nativeIdentity, row *windows.MibIpForwardRow2) (*v1.Record, error) {
	address, family, err := windowsEndpointAddress(&row.DestinationPrefix.Prefix)
	if err != nil {
		return nil, err
	}
	gateway, _, err := windowsEndpointAddress(&row.NextHop)
	if err != nil {
		return nil, err
	}
	unscoped, _, _ := strings.Cut(address, "%")
	ip := net.ParseIP(unscoped)
	bits := windowsIPv6Bits
	if family == ipv4Family {
		ip, bits = ip.To4(), windowsIPv4Bits
	}
	if ip == nil || int(row.DestinationPrefix.PrefixLength) > bits {
		return nil, extension.Status(v1.Code_INTERNAL, "invalid native route prefix")
	}
	mask := net.CIDRMask(int(row.DestinationPrefix.PrefixLength), bits)
	prefix := (&net.IPNet{IP: ip.Mask(mask), Mask: mask}).String()
	entry := &v1.Route{
		Destination: prefix, Gateway: gateway, InterfaceIndex: row.InterfaceIndex,
		Priority: row.Metric, Family: family, Namespace: identity.namespace,
	}
	return &v1.Record{
		Id: resourceid.Hash("route", identity.host, identity.boot, identity.namespace,
			entry.GetDestination(), gateway, strconv.FormatUint(uint64(row.InterfaceIndex), 10),
			strconv.FormatUint(uint64(row.Metric), 10)),
		Value: &v1.Record_Route{Route: entry},
	}, nil
}

// MIB_IPNET_ROW2 from netioapi.h. Address is the 28-byte SOCKADDR_INET union.
type windowsNeighborRow struct {
	address        windows.RawSockaddrInet
	index          uint32
	luid           uint64
	physical       [32]byte
	physicalLength uint32
	state          uint32
	flags          byte
	reserved       [3]byte
	reachability   uint32
}

type windowsNeighborTable struct {
	count uint32
	rows  [1]windowsNeighborRow
}

func windowsNeighbors(ctx context.Context, identity nativeIdentity) ([]*v1.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := windowsNative.neighborTable.Find(); err != nil {
		return nil, windowsFailure("GetIpNetTable2", err)
	}
	var table *windowsNeighborTable
	status, _, _ := windowsNative.neighborTable.Call(windows.AF_UNSPEC, uintptr(unsafe.Pointer(&table)))
	runtime.KeepAlive(&table)
	if status != 0 {
		return nil, windowsFailure("GetIpNetTable2", windows.Errno(status))
	}
	if table == nil {
		return nil, extension.Status(v1.Code_INTERNAL, "native neighbor table is nil")
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	if table.count > maxSockets {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native neighbor count exceeds limit")
	}
	records := make([]*v1.Record, 0, table.count)
	states := [...]string{"unreachable", "incomplete", "probe", "delay", "stale", "reachable", "permanent"}
	rows := unsafe.Slice(&table.rows[0], table.count)
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := &rows[i]
		if row.physicalLength > uint32(len(row.physical)) {
			return nil, extension.Status(v1.Code_INTERNAL, "invalid native neighbor hardware address length")
		}
		address, _, err := windowsEndpointAddress(&row.address)
		if err != nil {
			return nil, err
		}
		entry := &v1.Neighbor{
			Address:        address,
			InterfaceIndex: row.index,
			HardwareAddress: net.HardwareAddr(row.physical[:row.physicalLength]).
				String(),
			Namespace: identity.namespace,
		}
		if row.state < uint32(len(states)) {
			entry.State = states[row.state]
		}
		records = append(
			records,
			&v1.Record{
				Id: resourceid.Hash(
					"neighbor",
					identity.host,
					identity.boot,
					identity.namespace,
					strconv.FormatUint(uint64(row.index), 10),
					address,
				),
				Value: &v1.Record_Neighbor{Neighbor: entry},
			},
		)
	}
	return records, nil
}
