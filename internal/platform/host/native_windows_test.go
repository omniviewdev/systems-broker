//go:build windows

//nolint:testpackage // Tests exercise private Windows pagefile parsing and native ABI layout.
package host

import (
	"encoding/binary"
	"math"
	"reflect"
	"testing"
)

func pagefileEntry(next, pages, used uint32) []byte {
	buf := make([]byte, 32)
	binary.LittleEndian.PutUint32(buf[0:4], next)
	binary.LittleEndian.PutUint32(buf[4:8], pages)
	binary.LittleEndian.PutUint32(buf[8:12], used)
	return buf
}

func TestPagefilesPreserveNativePageUnits(t *testing.T) {
	t.Parallel()
	buf := append(pagefileEntry(32, 1000, 250), pagefileEntry(0, 500, 100)...)
	total, free, err := parsePagefiles(buf, 4096)
	if err != nil || total != 1500*4096 || free != 1150*4096 {
		t.Fatalf("%d %d %v", total, free, err)
	}
}

func TestPagefilesRejectMalformedOffsetsAndOverflow(t *testing.T) {
	t.Parallel()
	for _, buf := range [][]byte{nil, make([]byte, 15), pagefileEntry(0, 10, 11), pagefileEntry(1, 10, 0), pagefileEntry(64, 10, 0), pagefileEntry(32, 10, 0)} {
		if _, _, err := parsePagefiles(buf, 4096); err == nil {
			t.Fatalf("accepted malformed pagefile buffer %v", buf)
		}
	}
	if _, _, err := parsePagefiles(pagefileEntry(0, 2, 1), math.MaxUint64); err == nil {
		t.Fatal("byte count overflow accepted")
	}
	if _, _, err := parsePagefiles(pagefileEntry(0, 2, 1), 0); err == nil {
		t.Fatal("zero page size accepted")
	}
}

func TestSplitNativeMultiString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		buf  []uint16
		want []string
	}{
		{nil, nil}, {[]uint16{0}, nil}, {[]uint16{'C', ':', '\\', 0, 0, 'x'}, []string{`C:\`}}, {[]uint16{'a', 0, 'b', 0, 0}, []string{"a", "b"}},
	} {
		if got := splitUTF16(tc.buf); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%v -> %v; want %v", tc.buf, got, tc.want)
		}
	}
}

func FuzzPagefileOffsets(f *testing.F) {
	f.Add(pagefileEntry(0, 10, 5))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		total, free, err := parsePagefiles(data, 4096)
		if err == nil && free > total {
			t.Fatal("free pagefile bytes exceed total")
		}
	})
}

func BenchmarkPagefileConversion(b *testing.B) {
	buf := append(pagefileEntry(32, 1000, 250), pagefileEntry(0, 500, 100)...)
	b.ReportAllocs()
	for range b.N {
		if _, _, err := parsePagefiles(buf, 4096); err != nil {
			b.Fatal(err)
		}
	}
}
