package sshaccess

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// Winsock reports its own error numbers, which syscall.ECONNREFUSED and the
// other POSIX names do not match on Windows.

func connectionRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, windows.WSAECONNREFUSED)
}

func unreachable(err error) bool {
	return errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, windows.WSAEHOSTUNREACH) || errors.Is(err, windows.WSAENETUNREACH)
}
