package schedstream

import (
	"encoding/binary"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// info reads TCP_INFO: the smoothed round trip, the bytes acknowledged, the delivery rate, the
// data segments sent, and whether the connection was idle longer than its timeout. The
// flag tcpi_delivery_rate_app_limited sits in a byte that the struct of x/sys leaves as padding:
// the byte after tcpi_options holds the window scales, the next one the flag in its first bit.
func (s *socket) info() (sockInfo, bool) {
	var ti *unix.TCPInfo
	var gerr error
	err := s.rc.Control(func(fd uintptr) {
		ti, gerr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
	})
	if err != nil || gerr != nil || ti == nil {
		return sockInfo{acked: -1}, false
	}
	flags := (*[8]byte)(unsafe.Pointer(ti))[7]
	return sockInfo{
		rtt:        time.Duration(ti.Rtt) * time.Microsecond,
		acked:      int64(ti.Bytes_acked), //nolint:gosec // a byte count far below 2^63
		rate:       float64(ti.Delivery_rate),
		appLimited: flags&appLimitedBit() != 0,
		segsOut:    int64(ti.Data_segs_out),
		// tcpi_last_data_sent is in ms, tcpi_rto in µs
		idle: time.Duration(ti.Last_data_sent)*time.Millisecond > time.Duration(ti.Rto)*time.Microsecond,
	}, true
}

// The first bit field of a byte: the low bit on a little-endian system, the high one on a
// big-endian system.
const (
	firstBitLittle byte = 1
	firstBitBig    byte = 0x80
)

// appLimitedBit returns the bit of tcpi_delivery_rate_app_limited in its byte.
func appLimitedBit() byte {
	var b [2]byte
	binary.NativeEndian.PutUint16(b[:], 1)
	if b[0] == 1 {
		return firstBitLittle
	}
	return firstBitBig
}

func (s *socket) bound() error { return setLowat(s.rc, unix.TCP_NOTSENT_LOWAT) }
