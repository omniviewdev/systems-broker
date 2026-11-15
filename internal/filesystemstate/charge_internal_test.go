package filesystemstate

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestEntryBytesCountsOwnedPresentationAndNativeSortKeyBounds(t *testing.T) {
	t.Parallel()
	encoding := v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES
	for _, test := range []struct {
		name     string
		native   []byte
		display  string
		keyBytes int
	}{
		{"digit-runs", []byte("file12a000b3"), `"file12a000b3"`, len("file12a000b3") + 3*naturalKeyRunBytes},
		{"fold-width", []byte("KK"), `"KK"`, len("KK")},
		{"invalid-native", []byte{0xff}, `"\xff1"`, len(`"\xff1"`) + naturalKeyRunBytes},
		{"display-is-not-sort-input", []byte("x"), strings.Repeat("d", 700), len("x")},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			entry := &v1.FilesystemEntry{Name: test.native, DisplayName: test.display}
			want := entryBaseBytes + 2*proto.Size(entry) + len(test.native) + test.keyBytes
			if got := EntryBytes(entry, encoding); got != want {
				t.Fatalf("entry charge %d, want %d", got, want)
			}
		})
	}
}

func TestStateBytesChargesMapCapacityIndexAndEmptyOwnership(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ count, capacity int }{
		{0, 0}, {1, 8}, {8, 8}, {9, 16}, {16, 16}, {17, 32}, {2048, 2048}, {2049, 4096},
	} {
		if got := Capacity(test.count); got != test.capacity {
			t.Fatalf("capacity(%d) = %d, want %d", test.count, got, test.capacity)
		}
	}
	if MapBytes(0) != mapBaseBytes || IndexBytes(1) != indexBytes ||
		StateBytes(3, 16, 100) != mapBaseBytes+16*mapRecordBytes+3*indexBytes+100 {
		t.Fatal("state charge omitted retained capacity, index, entries, or empty map ownership")
	}
}

func TestFitsStageSeparatesVerifiedRemovalWorkFromUpsertState(t *testing.T) {
	t.Parallel()
	const count = 1024
	const entryBytes = count * 187
	const limit = 512 << 10
	if StateBytes(count, Capacity(count), entryBytes) > limit ||
		StateBytes(count, Capacity(2*count), entryBytes) <= limit ||
		!FitsStage(count, 2*count, count, entryBytes, limit) {
		t.Fatal("valid replacement charged verified removal keys against candidate membership")
	}
	if FitsStage(1, 1, 1, 100, StateBytes(1, Capacity(1), 100)-1) {
		t.Fatal("work allowance raised the upsert state ceiling")
	}
	if FitsStage(1, 2048, 1, 128, 4096) {
		t.Fatal("combined mutation map exceeded the independently reserved work allowance")
	}
	if FitsStage(0, 0, 0, 0, mapBaseBytes-1) || !FitsStage(0, 0, 0, 0, mapBaseBytes) {
		t.Fatal("empty stage omitted map ownership")
	}
}
