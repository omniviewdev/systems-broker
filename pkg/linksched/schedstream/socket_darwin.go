package schedstream

import (
	"time"

	"golang.org/x/sys/unix"
)

// info reads TCP_CONNECTION_INFO: the smoothed round trip in milliseconds and the packets sent.
// macOS gives no delivery rate, so a stream on macOS reports no throughput of its own.
func (s *socket) info() (sockInfo, bool) {
	var ci *unix.TCPConnectionInfo
	var gerr error
	err := s.rc.Control(func(fd uintptr) {
		ci, gerr = unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
	})
	if err != nil || gerr != nil || ci == nil {
		return sockInfo{acked: -1}, false
	}
	return sockInfo{
		rtt: time.Duration(ci.Srtt) * time.Millisecond, acked: -1,
		segsOut: int64(ci.Txpackets), //nolint:gosec // a packet count far below 2^63
	}, true
}

func (s *socket) bound() error { return setLowat(s.rc, unix.TCP_NOTSENT_LOWAT) }
