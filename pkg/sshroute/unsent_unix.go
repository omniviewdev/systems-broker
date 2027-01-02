//go:build linux || darwin

package sshroute

import (
	"net"

	"golang.org/x/sys/unix"
)

// unsentBytes bounds what the operating system keeps unsent on the connection to the first hop
// (TCP_NOTSENT_LOWAT). A bulk transfer over SSH, such as the upload of the broker, then leaves at
// most this much in the local socket when it gives way to other work: the request of a person
// does not wait behind megabytes of a send buffer. The bytes in flight are not bounded, so a wide
// link keeps its speed.
const unsentBytes = 64 << 10

// boundUnsent sets the bound on c. A failure leaves the connection as it is.
func boundUnsent(c net.Conn) {
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return
	}
	rc, err := tc.SyscallConn()
	if err != nil {
		return
	}
	_ = rc.Control(func(fd uintptr) {
		_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT, unsentBytes)
	})
}
