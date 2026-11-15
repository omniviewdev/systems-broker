// Package filesystemstate defines conservative reconciliation ownership charges.
// It contains no native collection, presentation ordering, or mutable state.
package filesystemstate

import (
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// WorkBytes bounds transient reconciliation work beyond each retained state.
const WorkBytes = 256 << 10

const (
	mapBaseBytes         = 64
	mapRecordBytes       = 192
	indexBytes           = 64
	entryBaseBytes       = 128
	minimumMapCapacity   = 8
	naturalKeyRunBytes   = 9
	fallbackKeyBaseBytes = 8
	fallbackKeyExpansion = 6
)

// EntryBytes covers protobuf ownership, raw names, display strings, name keys,
// and a conservative precomputed natural comparison key. Simple folding chooses
// the minimum rune in its fold cycle, so it cannot increase UTF-8 width. Each
// ASCII digit run adds at most nine bytes to the source's natural key length.
func EntryBytes(entry *v1.FilesystemEntry, encoding v1.FilesystemNameEncoding) int {
	name, display := entry.GetName(), entry.GetDisplayName()
	var keyBytes int
	switch {
	case encoding == v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_POSIX_BYTES && utf8.Valid(name):
		keyBytes = len(name)
		inDigits := false
		for _, value := range name {
			digit := value >= '0' && value <= '9'
			if digit && !inDigits {
				keyBytes += naturalKeyRunBytes
			}
			inDigits = digit
		}
	case encoding == v1.FilesystemNameEncoding_FILESYSTEM_NAME_ENCODING_WINDOWS_UTF16LE:
		// No Windows reconciliation backend exists. Keep shared validation
		// conservative for decoded UTF-16 and escaped invalid-name keys.
		keyBytes = fallbackKeyBaseBytes + fallbackKeyExpansion*(len(name)+len(display))
	default:
		keyBytes = len(display)
		inDigits := false
		for index := range len(display) {
			value := display[index]
			digit := value >= '0' && value <= '9'
			if digit && !inDigits {
				keyBytes += naturalKeyRunBytes
			}
			inDigits = digit
		}
	}
	return entryBaseBytes + 2*proto.Size(entry) + len(name) + keyBytes
}

// Capacity charges power-of-two map ownership, including minimum buckets and
// growth space. Callers retain the high-water capacity of reused committed maps.
func Capacity(count int) int {
	if count <= 0 {
		return 0
	}
	capacity := minimumMapCapacity
	for capacity < count {
		capacity *= 2
	}
	return capacity
}

// MapBytes includes map headers, capacity, keys, values, and growth ownership.
func MapBytes(capacity int) int { return mapBaseBytes + mapRecordBytes*capacity }

// IndexBytes includes the owned ordered index and its entry references.
func IndexBytes(count int) int { return indexBytes * count }

// StateBytes charges either retained membership or a staged mutation map with
// its complete resulting index. Entry charges are summed by the caller.
func StateBytes(count, capacity, entryBytes int) int {
	return MapBytes(capacity) + IndexBytes(count) + entryBytes
}

// FitsStage charges upsert membership and the resulting index against the state
// limit. Verified removals share the mutation map; any extra map ownership must
// fit the separately reserved transient work allowance.
func FitsStage(upserts, mutations, indexCount, entryBytes, limit int) bool {
	return StateBytes(indexCount, Capacity(upserts), entryBytes) <= limit &&
		StateBytes(indexCount, Capacity(mutations), entryBytes) <= limit+WorkBytes
}
