package tracing

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

var errEvent = errors.New("invalid native lifecycle event ABI")

const (
	decimalBase        = 10
	maxUint64Digits    = 20
	maxRecordIDBytes   = len("connection/") + maxUint64Digits + len("/") + maxUint64Digits
	int32HighByteShift = 24
)

// decodeEvent reads only the fixed-size, versioned ABI. It never retains raw mmap bytes.
func decodeEvent(raw []byte, id string, serial uint64) (*v1.Record, error) {
	if len(raw) != eventSize || binary.LittleEndian.Uint16(raw[0:2]) != eventVersion ||
		binary.LittleEndian.Uint16(raw[2:4]) != eventSize || binary.LittleEndian.Uint32(raw[84:88]) != 0 {
		return nil, errEvent
	}
	monotonic := binary.LittleEndian.Uint64(raw[8:16])
	pid := binary.LittleEndian.Uint32(raw[16:20])
	if monotonic == 0 || pid == 0 {
		return nil, errEvent
	}
	// Assemble signed two's-complement bits without narrowing an unsigned word.
	result := int32(raw[24]) | int32(raw[25])<<8 | int32(raw[26])<<16 | int32(raw[27])<<int32HighByteShift
	var prefix string
	var identity uint64
	var kind string
	var err error
	switch id {
	case processID:
		kind, err = decodeProcessKind(raw, result)
		prefix, identity = "process/", uint64(pid)
	case networkID:
		kind, err = decodeNetworkKind(raw, result)
		prefix, identity = "connection/", binary.LittleEndian.Uint64(raw[88:96])
	default:
		return nil, errEvent
	}
	if err != nil {
		return nil, err
	}
	trace := &v1.Trace{
		Pid:         pid,
		ParentPid:   binary.LittleEndian.Uint32(raw[20:24]),
		MonotonicNs: monotonic,
		Result:      result,
		Name:        decodeComm(raw[68:84]),
	}
	trace.Kind = kind
	if id == networkID {
		decodeEndpoints(raw, trace)
	}
	var buffer [maxRecordIDBytes]byte
	recordID := append(buffer[:0], prefix...)
	recordID = strconv.AppendUint(recordID, identity, decimalBase)
	recordID = append(recordID, '/')
	recordID = strconv.AppendUint(recordID, serial, decimalBase)
	return &v1.Record{Id: string(recordID), Value: &v1.Record_Trace{Trace: trace}}, nil
}

func decodeComm(name []byte) string {
	for i, b := range name {
		if b == 0 {
			name = name[:i]
			break
		}
	}
	if utf8.Valid(name) {
		return string(name)
	}
	return strings.ToValidUTF8(string(name), "\ufffd")
}

func decodeProcessKind(raw []byte, result int32) (string, error) {
	if binary.LittleEndian.Uint16(raw[6:8]) != 0 || binary.LittleEndian.Uint32(raw[28:32]) != 0 ||
		binary.LittleEndian.Uint64(raw[88:96]) != 0 {
		return "", errEvent
	}
	switch binary.LittleEndian.Uint16(raw[4:6]) {
	case processExecKind:
		if result == 0 {
			return "process.exec", nil
		}
	case processExitKind:
		return "process.exit", nil
	case processForkKind:
		if result == 0 {
			return "process.fork", nil
		}
	default:
		return "", errEvent
	}
	return "", errEvent
}

func decodeNetworkKind(raw []byte, result int32) (string, error) {
	family := binary.LittleEndian.Uint16(raw[6:8])
	if binary.LittleEndian.Uint64(raw[88:96]) == 0 ||
		(family != nativeFamilyIPv4 && family != nativeFamilyIPv6) {
		return "", errEvent
	}
	state := binary.LittleEndian.Uint32(raw[28:32])
	switch binary.LittleEndian.Uint16(raw[4:6]) {
	case tcpConnectKind:
		if state == 0 && result == 0 {
			return "tcp.connect", nil
		}
	case tcpConnectErrorKind:
		if state == 0 && result < 0 {
			return "tcp.connect.failure", nil
		}
	case tcpStateKind:
		if kind := tcpStateEventKind(state); kind != "" && result == 0 {
			return kind, nil
		}
	case tcpConnectionErrorKind:
		if state == tcpClose && result < 0 {
			return "tcp.connection.failure", nil
		}
	default:
		return "", errEvent
	}
	return "", errEvent
}

func decodeEndpoints(raw []byte, trace *v1.Trace) {
	trace.LocalPort = uint32(binary.LittleEndian.Uint16(raw[32:34]))
	trace.RemotePort = uint32(binary.LittleEndian.Uint16(raw[34:36]))
	if binary.LittleEndian.Uint16(raw[6:8]) == nativeFamilyIPv4 {
		trace.LocalAddress = netip.AddrFrom4([4]byte(raw[36:40])).String()
		trace.RemoteAddress = netip.AddrFrom4([4]byte(raw[52:56])).String()
	} else {
		trace.LocalAddress = netip.AddrFrom16([16]byte(raw[36:52])).String()
		trace.RemoteAddress = netip.AddrFrom16([16]byte(raw[52:68])).String()
	}
}
