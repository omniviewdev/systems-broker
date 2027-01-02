package portable

import "math"

const (
	// nativeReserveMin and nativeReserveDivisor size the reserve above what the
	// system said: a quarter of it, at least 64 KiB.
	nativeReserveMin     = 64 << 10
	nativeReserveDivisor = 4
)

// nativeBufferSize is the size of the next buffer for a native table that the
// system said needs `needed` bytes, within limit. The table may grow between
// two reads (a process, a thread or a connection starts), and a buffer of
// exactly the size that was said is too small again; so the buffer has a
// reserve: a quarter of the size, at least 64 KiB, and never more than limit.
// A table that needs exactly limit is still read. ok is false when needed is
// zero or above limit.
func nativeBufferSize(needed uint64, limit uint32) (uint32, bool) {
	if needed == 0 || needed > uint64(limit) {
		return 0, false
	}
	reserve := max(needed/nativeReserveDivisor, nativeReserveMin)
	return uint32(min(needed+reserve, uint64(limit), math.MaxUint32)), true
}
