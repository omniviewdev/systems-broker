//go:build linux

package linuxprocess

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxnetwork"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Columns of a /proc/net socket table row and its hex width per byte.
const (
	procNetLocalColumn = 1
	procNetPeerColumn  = 2
	procNetStateColumn = 3
	procNetInodeColumn = 9
	hexDigitsPerByte   = 2
)

const (
	selectedSocketBytes = 4 << 20
	socketLineBytes     = 1024
	unixNameTime        = 150 * time.Millisecond
)

// socketTableCount sizes per-protocol arrays; the protocol values are small consecutive integers.
const socketTableCount = int(socketUnix) + 1

type socketTable struct {
	name, family, transport string
}

// socketTableFor names the /proc/net table that lists sockets of an internet protocol.
func socketTableFor(protocol socketProtocol) socketTable {
	switch protocol {
	case socketTCP4:
		return socketTable{"net/tcp", "ipv4", "tcp"}
	case socketTCP6:
		return socketTable{"net/tcp6", "ipv6", "tcp"}
	case socketUDP4:
		return socketTable{"net/udp", "ipv4", "udp"}
	case socketUDP6:
		return socketTable{"net/udp6", "ipv6", "udp"}
	case socketOther, socketUnix:
	}
	return socketTable{}
}

type socketObservation struct {
	local, peer netip.AddrPort
	state       uint8
}

func (s *scan) inventoryConnections(
	target *os.Root, dir int, sockets []selectedSocket, check []byte, result *v1.ProcessInventory,
) error {
	namespace, err := s.networkNamespace(target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return extension.Status(v1.Code_UNSUPPORTED, "selected process network namespace unavailable")
		}
		return nativeError(s.ctx, err, "read selected process network namespace")
	}
	// Procfs exposes socket tables for this task's network namespace. Join
	// only the selected process's observed descriptor inodes, never all PIDs.
	tables, err := s.readSelectedSocketTables(target, sockets, result)
	if err != nil {
		return err
	}
	result.Connections = make([]*v1.ProcessConnection, 0, len(sockets))
	for _, socket := range sockets {
		if errErr := s.ctx.Err(); errErr != nil {
			return errErr
		}
		observation := tables[socket.protocol][socket.inode]
		if !observation.local.IsValid() || !s.sameSocket(dir, socket, check) {
			// Inherited foreign-namespace sockets, unbound sockets, and
			// descriptors that closed during sampling may not have a join.
			result.Skipped++
			continue
		}
		result.Connections = append(result.Connections, connectionRow(socket, observation))
	}
	current, err := s.networkNamespace(target)
	if err != nil || current != namespace {
		// A namespace change invalidates every join but does not end the
		// selected process lifetime.
		// Rows are capped at processinventory.MaxRows, so the count always fits.
		if skipped := len(result.GetConnections()); skipped <= processinventory.MaxRows {
			result.Skipped += uint32(skipped)
		}
		result.Connections = nil
	}
	return nil
}

// readSelectedSocketTables fills the observation of each selected socket from
// the socket tables of the selected process's network namespace.
func (s *scan) readSelectedSocketTables(
	target *os.Root, sockets []selectedSocket, result *v1.ProcessInventory,
) ([socketTableCount]map[uint64]socketObservation, error) {
	var tables [socketTableCount]map[uint64]socketObservation
	for _, socket := range sockets {
		if tables[socket.protocol] == nil {
			tables[socket.protocol] = make(map[uint64]socketObservation)
		}
		tables[socket.protocol][socket.inode] = socketObservation{}
	}
	reader := bufio.NewReaderSize(nil, socketLineBytes)
	remaining := int64(selectedSocketBytes)
	var readTable bool
	for protocol, wanted := range tables {
		if len(wanted) == 0 {
			continue
		}
		readSocketTableErr := readSocketTable(s.ctx, target, socketProtocol(protocol), wanted, reader, &remaining)
		switch {
		case readSocketTableErr == nil:
			readTable = true
		case errors.Is(readSocketTableErr, errLimit):
			readTable, result.Truncated = true, true
		case errors.Is(readSocketTableErr, fs.ErrNotExist):
			// A protocol table can be absent when the native facility is disabled.
		default:
			return tables, nativeError(s.ctx, readSocketTableErr, "read selected network namespace socket table")
		}
	}
	if !readTable {
		return tables, extension.Status(v1.Code_UNSUPPORTED, "selected network namespace socket tables unavailable")
	}
	return tables, nil
}

func connectionRow(socket selectedSocket, observation socketObservation) *v1.ProcessConnection {
	table := socketTableFor(socket.protocol)
	row := &v1.ProcessConnection{Fd: socket.number.id, Family: table.family, Protocol: table.transport,
		LocalAddress: new(observation.local.Addr().String()), LocalPort: new(uint32(observation.local.Port())),
		State: new(linuxnetwork.SocketState(table.transport, observation.state))}
	if observation.peer.Port() != 0 {
		row.RemoteAddress = new(observation.peer.Addr().String())
		row.RemotePort = new(uint32(observation.peer.Port()))
	}
	return row
}

func (s *scan) networkNamespace(target *os.Root) (string, error) {
	namespace, err := s.link(target, "ns/net")
	if err != nil {
		return "", err
	}
	if _, err = procObjectInode([]byte(namespace), "net"); err != nil {
		return "", err
	}
	return namespace, nil
}

func (s *scan) sameSocket(dir int, socket selectedSocket, check []byte) bool {
	link, err := s.readFDLink(dir, socket.number.name, check)
	if err != nil {
		return false
	}
	inode, err := procObjectInode(link, "socket")
	return err == nil && inode == socket.inode
}

func readSocketTable(
	ctx context.Context, target *os.Root, protocol socketProtocol, wanted map[uint64]socketObservation,
	reader *bufio.Reader, remaining *int64,
) error {
	if *remaining <= 0 {
		return errLimit
	}
	file, err := target.OpenFile(socketTableFor(protocol).name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	budget := *remaining
	bounded := &io.LimitedReader{R: file, N: budget + 1}
	defer func() { *remaining = bounded.N - 1 }()
	reader.Reset(bounded)
	if _, err = reader.ReadSlice('\n'); err != nil {
		if errors.Is(err, bufio.ErrBufferFull) || bounded.N == 0 {
			return errLimit
		}
		return errMalformed
	}
	left := len(wanted)
	for left != 0 {
		if errErr := ctx.Err(); errErr != nil {
			return errErr
		}
		line, readSliceErr := reader.ReadSlice('\n')
		if readSliceErr != nil {
			return socketTableReadEnd(line, readSliceErr, bounded.N)
		}
		matched, matchErr := matchSocketLine(line, protocol, wanted)
		if matchErr != nil {
			return matchErr
		}
		if matched {
			left--
		}
	}
	return nil
}

// socketTableReadEnd maps a failed table line read to the table result: nil at
// a clean end of file, errLimit at the byte budget, otherwise the read error.
func socketTableReadEnd(line []byte, err error, budgetLeft int64) error {
	switch {
	case errors.Is(err, bufio.ErrBufferFull), budgetLeft == 0:
		return errLimit
	case errors.Is(err, io.EOF) && len(line) == 0:
		return nil
	default:
		return err
	}
}

// matchSocketLine decodes a socket table line into wanted when its inode is
// selected and not yet observed. It reports whether it recorded an observation.
func matchSocketLine(line []byte, protocol socketProtocol, wanted map[uint64]socketObservation) (bool, error) {
	inode, fields, err := socketTableFields(line)
	if err != nil {
		return false, err
	}
	previous, ok := wanted[inode]
	if !ok || previous.local.IsValid() {
		return false, nil
	}
	observation, err := decodeSocketObservation(fields, protocol == socketTCP6 || protocol == socketUDP6)
	if err != nil {
		return false, err
	}
	wanted[inode] = observation
	return true, nil
}

func socketTableFields(line []byte) (uint64, [3][]byte, error) {
	// sl, local_address, rem_address, st, tx_queue:rx_queue, tr:tm->when,
	// retrnsmt, uid, timeout, inode. Do not parse or return socket pointers.
	var out [3][]byte
	index := 0
	for field := range bytes.FieldsSeq(line) {
		switch index {
		case procNetLocalColumn, procNetPeerColumn, procNetStateColumn:
			out[index-procNetLocalColumn] = field
		case procNetInodeColumn:
			inode, err := decimal(field)
			return inode, out, err
		}
		index++
	}
	return 0, out, errMalformed
}

func decodeSocketObservation(fields [3][]byte, ipv6 bool) (socketObservation, error) {
	local, err := decodeProcEndpoint(fields[0], ipv6)
	if err != nil {
		return socketObservation{}, err
	}
	peer, err := decodeProcEndpoint(fields[1], ipv6)
	if err != nil {
		return socketObservation{}, err
	}
	state, err := strconv.ParseUint(string(fields[2]), 16, 8)
	if err != nil || len(fields[2]) != 2 {
		return socketObservation{}, errMalformed
	}
	return socketObservation{local: local, peer: peer, state: uint8(state)}, nil
}

func decodeProcEndpoint(raw []byte, ipv6 bool) (netip.AddrPort, error) {
	var address [16]byte
	size := 4
	if ipv6 {
		size = 16
	}
	hexSize := size * hexDigitsPerByte
	if len(raw) != hexSize+5 || raw[hexSize] != ':' {
		return netip.AddrPort{}, errMalformed
	}
	for offset := 0; offset < size; offset += 4 {
		word, err := strconv.ParseUint(string(raw[offset*2:offset*2+8]), 16, 32)
		if err != nil {
			return netip.AddrPort{}, errMalformed
		}
		// Linux formats each address word in native order, for both families.
		binary.NativeEndian.PutUint32(address[offset:], uint32(word))
	}
	port, err := strconv.ParseUint(string(raw[hexSize+1:]), 16, 16)
	if err != nil {
		return netip.AddrPort{}, errMalformed
	}
	if ipv6 {
		return netip.AddrPortFrom(netip.AddrFrom16(address), uint16(port)), nil
	}
	return netip.AddrPortFrom(netip.AddrFrom4([4]byte(address[:4])), uint16(port)), nil
}

func (s *scan) inventoryUnixPaths(
	target *os.Root, dir int, sockets []selectedSocket, check []byte,
) {
	// The proc Unix table does not escape line breaks in socket names. A binary
	// inode query is unambiguous, but only available in the broker's network
	// namespace. On other namespaces the verified Unix descriptor has no path.
	local, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return
	}
	namespace, err := s.networkNamespace(target)
	if err != nil || namespace != local {
		return
	}
	wanted := make(map[uint64]string, len(sockets))
	for _, socket := range sockets {
		wanted[socket.inode] = ""
	}
	ctx, cancel := context.WithTimeout(s.ctx, unixNameTime)
	defer cancel()
	linuxnetwork.ReadUnixSocketNames(ctx, wanted)
	current, err := s.networkNamespace(target)
	if err != nil || current != namespace {
		return
	}
	for _, socket := range sockets {
		if path := wanted[socket.inode]; path != "" && s.sameSocket(dir, socket, check) {
			socket.file.Path = &path
		}
	}
}
