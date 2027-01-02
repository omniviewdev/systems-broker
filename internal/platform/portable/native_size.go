package portable

import (
	"context"
	"math"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	// nativeReserveMin and nativeReserveDivisor size the reserve above what the
	// system said: a quarter of it, at least 64 KiB.
	nativeReserveMin     = 64 << 10
	nativeReserveDivisor = 4
	// nativeDoubling is the growth of a buffer when the system says no size.
	nativeDoubling = 2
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

// nativeRead is one read of a native table into buffer, whose size is size.
// It returns the bytes that the system wrote, or (tooSmall true) the size that
// it says the table needs, which is zero when it says none. An error ends the read.
type nativeRead func(buffer []byte, size uint32) (n uint32, tooSmall bool, err error)

// nativeTable describes a table that readNativeTable reads.
type nativeTable struct {
	name string
	// first is the size of the first buffer; zero reads with no buffer, to be
	// told the size.
	first    uint32
	limit    uint32
	attempts int
	// nonEmpty makes a read that wrote nothing an internal error.
	nonEmpty bool
}

// readNativeTable reads a native table that can grow between two reads. Each
// try that is too small gets a buffer with a reserve above the size that the
// system said (nativeBufferSize); when it said no larger size, the buffer
// doubles, at most to the limit. The number of tries and the bytes are bounded.
func readNativeTable(ctx context.Context, table nativeTable, read nativeRead) ([]byte, error) {
	size := table.first
	for range table.attempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var buffer []byte
		if size != 0 {
			buffer = make([]byte, size)
		}
		n, tooSmall, err := read(buffer, size)
		if err != nil {
			return nil, err
		}
		if !tooSmall {
			return table.written(buffer, n)
		}
		if size, err = table.nextSize(size, n); err != nil {
			return nil, err
		}
	}
	return nil, extension.Status(
		v1.Code_RESOURCE_EXHAUSTED, "%s changed during %d bounded reads", table.name, table.attempts,
	)
}

// written checks what the system wrote into buffer, n bytes.
func (t nativeTable) written(buffer []byte, n uint32) ([]byte, error) {
	if uint64(n) > uint64(len(buffer)) {
		return nil, extension.Status(v1.Code_INTERNAL, "%s has an invalid length", t.name)
	}
	if n == 0 && t.nonEmpty {
		return nil, extension.Status(v1.Code_INTERNAL, "%s is empty", t.name)
	}
	return buffer[:n], nil
}

// nextSize is the size of the buffer after a read of size bytes that was too
// small and said that the table needs n.
func (t nativeTable) nextSize(size, n uint32) (uint32, error) {
	if n > size {
		if next, ok := nativeBufferSize(uint64(n), t.limit); ok {
			return next, nil
		}
		return 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "%s exceeds %d bytes", t.name, t.limit)
	}
	// No larger size was said: double, but no more than the limit.
	switch {
	case size == 0:
		return 0, extension.Status(v1.Code_INTERNAL, "%s asked for an empty buffer", t.name)
	case size >= t.limit:
		return 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "%s exceeds %d bytes", t.name, t.limit)
	case size > t.limit/nativeDoubling:
		return t.limit, nil
	default:
		return size * nativeDoubling, nil
	}
}
