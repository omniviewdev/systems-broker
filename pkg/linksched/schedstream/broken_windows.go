package schedstream

import "syscall"

// The errors of Windows sockets that Broken knows beside the portable ones. They are the names of
// Windows, not sentinel errors of this package.
//
//nolint:errname // the names of Windows
const (
	wsaENETUNREACH  syscall.Errno = 10051
	wsaECONNABORTED syscall.Errno = 10053
	wsaECONNRESET   syscall.Errno = 10054
	wsaETIMEDOUT    syscall.Errno = 10060
	wsaEHOSTUNREACH syscall.Errno = 10065
)

// brokenErrnos returns the errors of Windows sockets that Broken knows beside the portable ones.
func brokenErrnos() []error {
	return []error{wsaECONNABORTED, wsaECONNRESET, wsaETIMEDOUT, wsaENETUNREACH, wsaEHOSTUNREACH}
}
