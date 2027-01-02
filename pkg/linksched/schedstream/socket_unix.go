//go:build linux || darwin

package schedstream

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// setLowat sets TCP_NOTSENT_LOWAT (opt, whose number differs between the systems) to UnsentBytes.
func setLowat(rc syscall.RawConn, opt int) error {
	var serr error
	err := rc.Control(func(fd uintptr) {
		serr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, opt, UnsentBytes)
	})
	if err != nil {
		return err
	}
	return serr
}
