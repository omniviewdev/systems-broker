//go:build linux

package linuxnetwork

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	netlinkTypeOffset     = 4
	netlinkFlagsOffset    = 6
	netlinkSequenceOffset = 8
	netlinkPollInterval   = 50 * time.Millisecond
)

var (
	errRecordLimit     = errors.New("native scan reached the 65536-message limit")
	errByteLimit       = errors.New("native scan reached the 64 MiB byte limit")
	errDumpInterrupted = errors.New("kernel interrupted the netlink dump; resynchronization is required")
	errTruncated       = errors.New("netlink datagram exceeded the 256 KiB receive bound")
)

type netlinkSession struct {
	ctx      context.Context
	protocol int
	fd       int
	sequence uint32
	buffer   []byte
	bytes    int
	messages int
}

func newNetlinkSession(ctx context.Context, protocol int) *netlinkSession {
	return &netlinkSession{ctx: ctx, protocol: protocol, fd: -1, buffer: make([]byte, maxDatagram)}
}

func (s *netlinkSession) close() error {
	if s.fd < 0 {
		return nil
	}
	fd := s.fd
	s.fd = -1
	return unix.Close(fd)
}

func (s *netlinkSession) open() error {
	if s.fd >= 0 {
		return nil
	}
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, s.protocol)
	if err != nil {
		return err
	}
	if bindErr := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); bindErr != nil {
		return errors.Join(bindErr, unix.Close(fd))
	}
	s.fd = fd
	return nil
}

func (s *netlinkSession) wait(events int16) error {
	if s.fd < 0 || s.fd > math.MaxInt32 {
		return unix.EBADF
	}
	poll := [1]unix.PollFd{{Fd: int32(s.fd), Events: events}}
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		timeout, err := netlinkPollTimeout(s.ctx)
		if err != nil {
			return err
		}
		n, err := unix.Poll(poll[:], timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if poll[0].Revents&unix.POLLNVAL != 0 {
			return unix.EBADF
		}
		if poll[0].Revents&(events|unix.POLLERR|unix.POLLHUP) != 0 {
			return nil
		}
	}
}

func netlinkPollTimeout(ctx context.Context) (int, error) {
	wait := netlinkPollInterval
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return 0, context.DeadlineExceeded
		}
		if remaining < wait {
			wait = remaining
		}
	}
	return int((wait + time.Millisecond - 1) / time.Millisecond), nil
}

func (s *netlinkSession) dump(kind uint16, payload []byte, visit func(uint16, []byte) error) error {
	err := s.dumpSnapshot(kind, payload, visit)
	// A failed dump may leave multipart replies queued. Reopen before the next
	// request instead of mixing replies from distinct snapshots.
	if err != nil {
		if closeErr := s.close(); closeErr != nil {
			return errors.Join(err, closeErr)
		}
	}
	return err
}

func (s *netlinkSession) dumpSnapshot(kind uint16, payload []byte, visit func(uint16, []byte) error) error {
	request, err := s.prepareDump(kind, payload)
	if err != nil {
		return err
	}
	if err = s.send(request); err != nil {
		return err
	}
	return s.receiveDump(visit)
}

func (s *netlinkSession) prepareDump(kind uint16, payload []byte) ([]byte, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if s.messages >= maxRecords {
		return nil, errRecordLimit
	}
	if s.bytes >= maxNativeBytes {
		return nil, errByteLimit
	}
	requestSize := uint64(len(payload)) + uint64(unix.NLMSG_HDRLEN)
	if requestSize > uint64(maxDatagram) {
		return nil, errMalformed
	}
	if err := s.open(); err != nil {
		return nil, err
	}
	s.sequence++
	size := uint32(requestSize)
	request := make([]byte, size)
	binary.NativeEndian.PutUint32(request, size)
	binary.NativeEndian.PutUint16(request[netlinkTypeOffset:], kind)
	binary.NativeEndian.PutUint16(request[netlinkFlagsOffset:], unix.NLM_F_REQUEST|unix.NLM_F_DUMP)
	binary.NativeEndian.PutUint32(request[netlinkSequenceOffset:], s.sequence)
	copy(request[unix.NLMSG_HDRLEN:], payload)
	return request, nil
}

func (s *netlinkSession) send(request []byte) error {
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		err := unix.Sendto(s.fd, request, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK})
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.EAGAIN):
			if waitErr := s.wait(unix.POLLOUT); waitErr != nil {
				return waitErr
			}
		default:
			return err
		}
	}
}

func (s *netlinkSession) receiveDatagram() ([]byte, error) {
	for {
		if err := s.wait(unix.POLLIN); err != nil {
			return nil, err
		}
		n, _, flags, from, err := unix.Recvmsg(s.fd, s.buffer, nil, unix.MSG_DONTWAIT)
		if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if flags&unix.MSG_TRUNC != 0 {
			return nil, errTruncated
		}
		if n <= 0 || n > len(s.buffer) {
			return nil, errMalformed
		}
		peer, ok := from.(*unix.SockaddrNetlink)
		if !ok || peer.Pid != 0 {
			return nil, errMalformed
		}
		s.bytes += n
		if s.bytes > maxNativeBytes {
			return nil, errByteLimit
		}
		return s.buffer[:n], nil
	}
}

func (s *netlinkSession) receiveDump(visit func(uint16, []byte) error) error {
	boundedVisit := func(messageType uint16, body []byte) error {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		s.messages++
		if s.messages > maxRecords {
			return errRecordLimit
		}
		return visit(messageType, body)
	}
	interrupted := false
	for {
		data, err := s.receiveDatagram()
		if err != nil {
			return err
		}
		done, dumpInterrupted, parseErr := parseDatagram(data, s.sequence, boundedVisit)
		interrupted = interrupted || dumpInterrupted
		if parseErr != nil {
			return parseErr
		}
		if done {
			if interrupted {
				return errDumpInterrupted
			}
			return nil
		}
	}
}

func parseDatagram(data []byte, sequence uint32, visit func(uint16, []byte) error) (bool, bool, error) {
	if len(data) > maxDatagram {
		return false, false, errTruncated
	}
	done, interrupted := false, false
	for len(data) != 0 {
		if len(data) < unix.NLMSG_HDRLEN {
			return false, interrupted, errMalformed
		}
		size := binary.NativeEndian.Uint32(data)
		if size < unix.NLMSG_HDRLEN || size > maxDatagram || uint64(size) > uint64(len(data)) ||
			binary.NativeEndian.Uint32(data[netlinkSequenceOffset:]) != sequence {
			return false, interrupted, errMalformed
		}
		kind := binary.NativeEndian.Uint16(data[netlinkTypeOffset:])
		if binary.NativeEndian.Uint16(data[netlinkFlagsOffset:])&unix.NLM_F_DUMP_INTR != 0 {
			interrupted = true
		}
		messageDone, err := parseNetlinkMessage(kind, data[unix.NLMSG_HDRLEN:int(size)], done, visit)
		if err != nil {
			return false, interrupted, err
		}
		done = messageDone
		remaining, err := alignedTail(data, int(size))
		if err != nil {
			return false, interrupted, err
		}
		data = remaining
	}
	return done, interrupted, nil
}

func parseNetlinkMessage(
	kind uint16,
	body []byte,
	done bool,
	visit func(uint16, []byte) error,
) (bool, error) {
	switch kind {
	case unix.NLMSG_NOOP:
		return done, nil
	case unix.NLMSG_ERROR:
		return done, decodeNetlinkStatus(body)
	case unix.NLMSG_DONE:
		if len(body) != 0 {
			if err := decodeNetlinkStatus(body); err != nil {
				return false, err
			}
		}
		return true, nil
	case unix.NLMSG_OVERRUN:
		return false, unix.ENOBUFS
	default:
		if done {
			return false, errMalformed
		}
		return false, visit(kind, body)
	}
}

func decodeNetlinkStatus(body []byte) error {
	if len(body) < nativeU32Size {
		return errMalformed
	}
	code := binary.NativeEndian.Uint32(body)
	if code == 0 {
		return nil
	}
	if code <= math.MaxInt32 {
		return errMalformed
	}
	// nlmsgerr.error stores a negative int32 in native two's-complement form.
	return syscall.Errno(^code + 1)
}

func nativeError(err error, operation string) error {
	if err == nil {
		return nil
	}
	return extension.Status(nativeErrorCode(err), "%s: %s", operation, err)
}

func nativeErrorCode(err error) v1.Code {
	switch {
	case errors.Is(err, context.Canceled):
		return v1.Code_CANCELLED
	case errors.Is(err, context.DeadlineExceeded):
		return v1.Code_DEADLINE_EXCEEDED
	case errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
		return v1.Code_PERMISSION_DENIED
	case errors.Is(err, errFamily),
		errors.Is(err, unix.EAFNOSUPPORT),
		errors.Is(err, unix.EPROTONOSUPPORT),
		errors.Is(err, unix.EOPNOTSUPP),
		errors.Is(err, unix.ENOPROTOOPT),
		errors.Is(err, unix.ENOSYS):
		return v1.Code_UNSUPPORTED
	case errors.Is(err, unix.ENOMEM),
		errors.Is(err, unix.EMFILE),
		errors.Is(err, unix.ENFILE),
		errors.Is(err, errRecordLimit),
		errors.Is(err, errByteLimit),
		errors.Is(err, errNexthopLimit):
		return v1.Code_RESOURCE_EXHAUSTED
	case errors.Is(err, errDumpInterrupted), errors.Is(err, errTruncated), errors.Is(err, unix.ENOBUFS):
		return v1.Code_DATA_GAP
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ESRCH):
		return v1.Code_RESOURCE_GONE
	}
	return v1.Code_INTERNAL
}

func dumpIssue(operation string, err error) string {
	return fmt.Sprintf("%s: %s: %s", nativeErrorCode(err).String(), operation, err)
}
