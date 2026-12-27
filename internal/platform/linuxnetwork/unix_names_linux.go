//go:build linux

package linuxnetwork

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const unixNameBufferBytes = 256 // Receive buffer for one sock_diag reply datagram.

const (
	unixDiagRequestBytes = 24
	unixDiagReplyBytes   = 16
	unixDiagName         = 0
	unixDiagShowName     = 1
	unixDiagNameBytes    = 108
)

// ReadUnixSocketNames reads exact socket inodes in the caller's network
// namespace. Only resolved, representable names replace entries in wanted.
// The caller supplies a bounded set of inodes from verified descriptors.
func ReadUnixSocketNames(ctx context.Context, wanted map[uint64]string) {
	s := &netlinkSession{ctx: ctx, protocol: unix.NETLINK_SOCK_DIAG, fd: -1, buffer: make([]byte, unixNameBufferBytes)}
	defer s.close()
	for inode := range wanted {
		if inode == 0 || inode > math.MaxUint32 {
			continue
		}
		name, err := s.readUnixSocketName(uint32(inode))
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return
		}
		wanted[inode] = name
	}
}

func (s *netlinkSession) readUnixSocketName(inode uint32) (string, error) {
	var req [unixDiagRequestBytes]byte
	req[0] = unix.AF_UNIX
	binary.NativeEndian.PutUint32(req[8:], inode)
	binary.NativeEndian.PutUint32(req[12:], unixDiagShowName)
	// Same-namespace exact inode request; neither a dump nor a broad FD scan.
	binary.NativeEndian.PutUint32(req[16:], math.MaxUint32)
	binary.NativeEndian.PutUint32(req[20:], math.MaxUint32)
	request, err := s.prepareDump(sockDiagByFamily, req[:])
	if err != nil {
		return "", err
	}
	binary.NativeEndian.PutUint16(request[netlinkFlagsOffset:], unix.NLM_F_REQUEST)
	if err = s.send(request); err != nil {
		return "", err
	}
	data, err := s.receiveDatagram()
	if err != nil {
		return "", err
	}
	var name string
	var seen bool
	_, interrupted, err := parseDatagram(data, s.sequence, func(kind uint16, body []byte) error {
		if seen || kind != sockDiagByFamily || len(body) < unixDiagReplyBytes || body[0] != unix.AF_UNIX ||
			binary.NativeEndian.Uint32(body[4:]) != inode {
			return errMalformed
		}
		seen = true
		return walkAttributes(body[unixDiagReplyBytes:], func(attr uint16, value []byte) error {
			if attr == unixDiagName {
				name = unixSocketDisplayName(value)
			}
			return nil
		})
	})
	if err != nil {
		return "", err
	}
	if !seen || interrupted {
		return "", errMalformed
	}
	return name, nil
}

func unixSocketDisplayName(raw []byte) string {
	if len(raw) == 0 || len(raw) > unixDiagNameBytes+1 {
		return ""
	}
	if raw[0] == 0 {
		if bytes.IndexByte(raw[1:], 0) < 0 && utf8.Valid(raw[1:]) {
			return "@" + string(raw[1:])
		}
		return ""
	}
	raw = bytes.TrimSuffix(raw, []byte{0})
	if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
		return ""
	}
	return string(raw)
}
