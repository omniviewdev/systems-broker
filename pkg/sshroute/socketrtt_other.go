//go:build !linux && !darwin

package sshroute

import (
	"syscall"
	"time"
)

// socketRTT knows nothing here: the system keeps no round trip that it gives out.
func socketRTT(syscall.RawConn) (time.Duration, bool) { return 0, false }
