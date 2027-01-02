package sshroute

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// socketRTT reads the smoothed round trip that macOS keeps for a TCP socket (tcpi_srtt of
// TCP_CONNECTION_INFO, in milliseconds).
func socketRTT(rc syscall.RawConn) (time.Duration, bool) {
	var rtt uint32
	var gerr error
	err := rc.Control(func(fd uintptr) {
		var ci *unix.TCPConnectionInfo
		ci, gerr = unix.GetsockoptTCPConnectionInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_CONNECTION_INFO)
		if ci != nil {
			rtt = ci.Srtt
		}
	})
	if err != nil || gerr != nil || rtt == 0 {
		return 0, false
	}
	return time.Duration(rtt) * time.Millisecond, true
}
