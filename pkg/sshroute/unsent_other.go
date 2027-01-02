//go:build !linux && !darwin

package sshroute

import "net"

// boundUnsent does nothing here: the system has no bound of unsent bytes.
func boundUnsent(net.Conn) {}
