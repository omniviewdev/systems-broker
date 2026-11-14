package filesystem

import (
	"crypto/sha256"
	"encoding/binary"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	metadataRevisionVersion     = 1
	metadataRevisionHeaderBytes = 72
)

const (
	metadataHasSize byte = 1 << iota
	metadataHasUnixMode
	metadataHasUID
	metadataHasGID
	metadataHasLinks
	metadataHasModified
	metadataHasChanged
	metadataHasCreated
)

// finalizeMetadata hashes metadata observations only, not file content or an existing revision.
// Presence and full native identities matter; timestamps never pass through UnixNano.
func finalizeMetadata(metadata *v1.FilesystemMetadata) {
	if metadata == nil {
		return
	}
	var storage [metadataRevisionHeaderBytes]byte
	encoded := append(storage[:0], metadataRevisionVersion, metadataPresence(metadata))
	encoded = binary.LittleEndian.AppendUint64(encoded, metadata.GetSize())
	encoded = binary.LittleEndian.AppendUint32(encoded, metadata.GetUnixMode())
	encoded = binary.LittleEndian.AppendUint32(encoded, metadata.GetUid())
	encoded = binary.LittleEndian.AppendUint32(encoded, metadata.GetGid())
	encoded = binary.LittleEndian.AppendUint64(encoded, metadata.GetLinks())
	encoded = appendRevisionTimestamp(encoded, metadata.GetModified())
	encoded = appendRevisionTimestamp(encoded, metadata.GetChanged())
	encoded = appendRevisionTimestamp(encoded, metadata.GetCreated())

	digest := sha256.New()
	digest.Write(encoded)
	digest.Write(metadata.GetIdentity())
	// Always own the output: a previous revision may alias native identity storage.
	metadata.Revision = digest.Sum(nil)
}

func metadataPresence(metadata *v1.FilesystemMetadata) byte {
	var present byte
	if metadata.Size != nil {
		present |= metadataHasSize
	}
	if metadata.UnixMode != nil {
		present |= metadataHasUnixMode
	}
	if metadata.Uid != nil {
		present |= metadataHasUID
	}
	if metadata.Gid != nil {
		present |= metadataHasGID
	}
	if metadata.Links != nil {
		present |= metadataHasLinks
	}
	if metadata.GetModified() != nil {
		present |= metadataHasModified
	}
	if metadata.GetChanged() != nil {
		present |= metadataHasChanged
	}
	if metadata.GetCreated() != nil {
		present |= metadataHasCreated
	}
	return present
}

func appendRevisionTimestamp(encoded []byte, timestamp *v1.FilesystemTimestamp) []byte {
	encoded = binary.AppendVarint(encoded, timestamp.GetSeconds())
	return binary.LittleEndian.AppendUint32(encoded, timestamp.GetNanos())
}
