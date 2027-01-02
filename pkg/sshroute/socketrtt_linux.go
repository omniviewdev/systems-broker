package sshroute

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// socketRTT reads the smoothed round trip that Linux keeps for a TCP socket (tcpi_rtt).
func socketRTT(rc syscall.RawConn) (time.Duration, bool) {
	var rtt uint32
	var gerr error
	err := rc.Control(func(fd uintptr) {
		var ti *unix.TCPInfo
		ti, gerr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
		if ti != nil {
			rtt = ti.Rtt
		}
	})
	if err != nil || gerr != nil || rtt == 0 {
		return 0, false
	}
	return time.Duration(rtt) * time.Microsecond, true
}
