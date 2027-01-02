package portable

import (
	"math"
	"testing"
)

// readTable plays the reads of a native table that grows by growth bytes
// between two reads: each read says the size that the table has now, and the
// next buffer is sized by nativeBufferSize. It returns the number of tries.
func readTable(start uint64, growth uint64, limit uint32, attempts int) (int, bool) {
	table := start
	var buffer uint32
	for try := 1; try <= attempts; try++ {
		if uint64(buffer) >= table && buffer != 0 {
			return try, true
		}
		needed := table
		table += growth
		size, ok := nativeBufferSize(needed, limit)
		if !ok {
			return try, false
		}
		buffer = size
	}
	return attempts, false
}

// A table that grows between two reads is read: the buffer of the next try has
// a reserve above what the system said.
func TestNativeBufferHasAReserveAboveWhatTheSystemSaid(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		start, growth uint64
	}{
		"a process starts between two reads":      {start: 1 << 20, growth: 20 << 10},
		"a table of a few bytes":                  {start: 600, growth: 100},
		"a table that grows by a tenth each read": {start: 4 << 20, growth: 400 << 10},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if tries, ok := readTable(tc.start, tc.growth, 32<<20, 4); !ok {
				t.Errorf("not read in %d tries", tries)
			}
		})
	}
}

func TestNativeBufferSizeReserveAndLimit(t *testing.T) {
	t.Parallel()
	const limit = 32 << 20
	for name, tc := range map[string]struct {
		needed uint64
		want   uint32
		ok     bool
	}{
		"small gets at least 64 KiB": {needed: 1000, want: 1000 + 64<<10, ok: true},
		"a big one gets a quarter":   {needed: 8 << 20, want: 10 << 20, ok: true},
		"at the limit exactly":       {needed: limit, want: limit, ok: true},
		"near the limit is cut":      {needed: limit - 1000, want: limit, ok: true},
		"above the limit":            {needed: limit + 1, ok: false},
		"zero":                       {needed: 0, ok: false},
		"above uint32":               {needed: math.MaxUint32 + 1, ok: false},
		"the largest uint32":         {needed: math.MaxUint32, ok: false},
	} {
		got, ok := nativeBufferSize(tc.needed, limit)
		if ok != tc.ok || ok && got != tc.want {
			t.Errorf("%s: nativeBufferSize(%d) = %d, %v; want %d, %v", name, tc.needed, got, ok, tc.want, tc.ok)
		}
	}
	// The limit itself may be the top of uint32: the reserve does not overflow.
	if got, ok := nativeBufferSize(math.MaxUint32-10, math.MaxUint32); !ok || got != math.MaxUint32 {
		t.Errorf("at the top of uint32: %d, %v", got, ok)
	}
}
