package portable

import (
	"context"
	"errors"
	"math"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// growingTable is a native table whose size is given for each read: the read
// writes it when the buffer is big enough, and otherwise says its size now.
type growingTable struct {
	sizeAt func(read int) uint64
	reads  int
	// says is what a read that is too small says: the size now (the default),
	// or nothing when silent.
	silent bool
}

func (g *growingTable) read(_ []byte, size uint32) (uint32, bool, error) {
	now := g.sizeAt(g.reads)
	g.reads++
	if uint64(size) >= now {
		return uint32(now), false, nil
	}
	if g.silent {
		return 0, true, nil
	}
	return uint32(now), true, nil
}

func tableOf(first, limit uint32) nativeTable {
	return nativeTable{name: "test table", first: first, limit: limit, attempts: 4, nonEmpty: true}
}

func codeOf(t *testing.T, err error) v1.Code {
	t.Helper()
	var status *extension.Error
	if !errors.As(err, &status) {
		t.Fatalf("not a status: %v", err)
	}
	return status.Code
}

// A table that grows between two reads is read: the real retry loop gives the
// next buffer a reserve above the size that the system said. With the exact
// size the next try is too small again, and four tries end in an error.
func TestReadNativeTableReadsATableThatGrowsBetweenReads(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		start, growth uint64
		first         uint32
	}{
		"a process starts between two reads":      {start: 1 << 20, growth: 20 << 10, first: 64 << 10},
		"a table of a few bytes":                  {start: 600, growth: 100, first: 64},
		"a table that grows by a tenth each read": {start: 4 << 20, growth: 400 << 10, first: 64 << 10},
		"no buffer at first":                      {start: 1 << 20, growth: 30 << 10, first: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := &growingTable{sizeAt: func(read int) uint64 { return tc.start + uint64(read)*tc.growth }}
			buffer, err := readNativeTable(t.Context(), tableOf(tc.first, 32<<20), g.read)
			if err != nil {
				t.Fatalf("after %d reads: %v", g.reads, err)
			}
			if uint64(len(buffer)) != g.sizeAt(g.reads-1) {
				t.Errorf("%d bytes, want the table of the last read, %d", len(buffer), g.sizeAt(g.reads-1))
			}
		})
	}
}

func TestReadNativeTableReadsATableThatShrinks(t *testing.T) {
	t.Parallel()
	g := &growingTable{sizeAt: func(read int) uint64 { return max(2<<20-uint64(read)*(1<<20), 100) }}
	buffer, err := readNativeTable(t.Context(), tableOf(64<<10, 32<<20), g.read)
	if err != nil || uint64(len(buffer)) != g.sizeAt(g.reads-1) {
		t.Errorf("%d bytes, %v after %d reads", len(buffer), err, g.reads)
	}
}

// The limit is the limit: a table of exactly the limit is read, and one byte more
// is refused before any buffer of that size is made.
func TestReadNativeTableHoldsTheLimit(t *testing.T) {
	t.Parallel()
	const limit = 1 << 20
	exact := &growingTable{sizeAt: func(int) uint64 { return limit }}
	if buffer, err := readNativeTable(
		t.Context(),
		tableOf(64<<10, limit),
		exact.read,
	); err != nil ||
		len(buffer) != limit {
		t.Errorf("a table of exactly the limit: %d bytes, %v", len(buffer), err)
	}
	above := &growingTable{sizeAt: func(int) uint64 { return limit + 1 }}
	_, err := readNativeTable(t.Context(), tableOf(64<<10, limit), above.read)
	if code := codeOf(t, err); code != v1.Code_RESOURCE_EXHAUSTED || above.reads != 1 {
		t.Errorf("above the limit: %v after %d reads, %v", code, above.reads, err)
	}
	// A table that keeps growing is given up after its tries, not followed for ever.
	runaway := &growingTable{sizeAt: func(read int) uint64 { return 200 << (10 + uint(read)) }}
	_, err = readNativeTable(t.Context(), tableOf(64<<10, 32<<20), runaway.read)
	if code := codeOf(t, err); code != v1.Code_RESOURCE_EXHAUSTED || runaway.reads > 4 {
		t.Errorf("a runaway table: %v after %d reads, %v", code, runaway.reads, err)
	}
}

// A system that says no larger size gets a buffer of twice the size, at most the
// limit, and a table of up to the limit is read.
func TestReadNativeTableDoublesWhenNoSizeIsSaid(t *testing.T) {
	t.Parallel()
	const limit = 32 << 20
	g := &growingTable{sizeAt: func(int) uint64 { return 20 << 20 }, silent: true}
	buffer, err := readNativeTable(t.Context(), tableOf(8<<20, limit), g.read)
	if err != nil || len(buffer) != 20<<20 {
		t.Errorf("a silent system: %d bytes, %v after %d reads", len(buffer), err, g.reads)
	}
	// Doubling stops at the limit: a table of exactly the limit is read, and
	// one above it is refused, in the same number of tries.
	exact := &growingTable{sizeAt: func(int) uint64 { return limit }, silent: true}
	if buffer, err = readNativeTable(
		t.Context(),
		tableOf(24<<20, limit),
		exact.read,
	); err != nil ||
		len(buffer) != limit {
		t.Errorf("a silent system, a table of the limit: %d bytes, %v", len(buffer), err)
	}
	above := &growingTable{sizeAt: func(int) uint64 { return limit + 1 }, silent: true}
	_, err = readNativeTable(t.Context(), tableOf(24<<20, limit), above.read)
	if code := codeOf(t, err); code != v1.Code_RESOURCE_EXHAUSTED || above.reads != 2 {
		t.Errorf("a silent system, above the limit: %v after %d reads, %v", code, above.reads, err)
	}
}

func TestReadNativeTableStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	g := &growingTable{sizeAt: func(int) uint64 { return 100 }}
	if _, err := readNativeTable(
		ctx,
		tableOf(1<<10, 1<<20),
		g.read,
	); !errors.Is(err, context.Canceled) ||
		g.reads != 0 {
		t.Errorf("%v after %d reads", err, g.reads)
	}
}

// A process table of no bytes on success is no list: it is an internal error,
// and a table that may be empty is returned empty. A length above the buffer is
// invalid.
func TestReadNativeTableChecksWhatTheSystemWrote(t *testing.T) {
	t.Parallel()
	empty := func([]byte, uint32) (uint32, bool, error) { return 0, false, nil }
	_, err := readNativeTable(t.Context(), tableOf(1<<10, 1<<20), empty)
	if code := codeOf(t, err); code != v1.Code_INTERNAL {
		t.Errorf("an empty process table: %v, %v", code, err)
	}
	mayBeEmpty := tableOf(1<<10, 1<<20)
	mayBeEmpty.nonEmpty = false
	if buffer, emptyErr := readNativeTable(t.Context(), mayBeEmpty, empty); emptyErr != nil || len(buffer) != 0 {
		t.Errorf("a table that may be empty: %d bytes, %v", len(buffer), emptyErr)
	}
	tooLong := func(_ []byte, size uint32) (uint32, bool, error) { return size + 1, false, nil }
	_, err = readNativeTable(t.Context(), tableOf(1<<10, 1<<20), tooLong)
	if code := codeOf(t, err); code != v1.Code_INTERNAL {
		t.Errorf("a length above the buffer: %v, %v", code, err)
	}
	failing := func([]byte, uint32) (uint32, bool, error) { return 0, false, errors.New("native failure") }
	if _, err = readNativeTable(
		t.Context(),
		tableOf(1<<10, 1<<20),
		failing,
	); err == nil ||
		err.Error() != "native failure" {
		t.Errorf("a failure of the system: %v", err)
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
