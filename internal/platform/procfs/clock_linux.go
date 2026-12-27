//go:build linux

// Package procfs provides shared helpers for native Linux procfs collectors.
package procfs

import (
	"errors"
	"math"

	"golang.org/x/sys/unix"
)

// ClockTicks reports Linux's userspace accounting frequency (USER_HZ).
func ClockTicks() (uint64, error) {
	const atClktck = 17 // AT_CLKTCK from Linux UAPI linux/auxvec.h.
	aux, err := unix.Auxv()
	if err != nil {
		return 0, err
	}
	for _, entry := range aux {
		if entry[0] == atClktck && entry[1] != 0 && uint64(entry[1]) <= math.MaxUint32 {
			return uint64(entry[1]), nil
		}
	}
	return 0, errors.New("ELF AT_CLKTCK unavailable")
}
