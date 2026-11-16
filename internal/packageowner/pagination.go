package packageowner

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (s *service) makePageCursor(
	scope string,
	generation uint64,
	offset uint32,
	query string,
	pageSize uint32,
) string {
	var cursor [ownerCursorPayloadBytes + sha256.Size]byte
	cursor[0] = ownerCursorVersion
	binary.BigEndian.PutUint64(cursor[ownerCursorGenerationStart:ownerCursorGenerationEnd], generation)
	binary.BigEndian.PutUint32(cursor[ownerCursorGenerationEnd:ownerCursorPayloadBytes], offset)
	copy(cursor[ownerCursorPayloadBytes:], s.pageMAC(scope, query, pageSize, cursor[:ownerCursorPayloadBytes]))
	return base64.RawURLEncoding.EncodeToString(cursor[:])
}

func (s *service) readPageCursor(
	token, scope string,
	generation uint64,
	query string,
	pageSize uint32,
) (uint32, error) {
	if token == "" {
		return 0, nil
	}
	if len(token) != base64.RawURLEncoding.EncodedLen(ownerCursorPayloadBytes+sha256.Size) {
		return 0, extension.Status(v1.Code_INVALID_ARGUMENT, "package management cursor is malformed")
	}
	var cursor [ownerCursorPayloadBytes + sha256.Size]byte
	length, err := base64.RawURLEncoding.Decode(cursor[:], []byte(token))
	if err != nil || length != len(cursor) || cursor[0] != ownerCursorVersion ||
		binary.BigEndian.Uint64(cursor[ownerCursorGenerationStart:ownerCursorGenerationEnd]) != generation ||
		!hmac.Equal(
			cursor[ownerCursorPayloadBytes:],
			s.pageMAC(scope, query, pageSize, cursor[:ownerCursorPayloadBytes]),
		) {
		return 0, extension.Status(
			v1.Code_STALE_IDENTITY,
			"package management cursor does not match its owner, snapshot generation, literal query, or page size",
		)
	}
	return binary.BigEndian.Uint32(cursor[ownerCursorGenerationEnd:ownerCursorPayloadBytes]), nil
}

func (s *service) pageMAC(scope, query string, pageSize uint32, payload []byte) []byte {
	mac := hmac.New(sha256.New, s.pageSecret[:])
	_, _ = mac.Write([]byte("systems-packageowner-page-v2\x00"))
	for _, value := range []string{scope, query} {
		var length [ownerCursorLengthBytes]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		_, _ = mac.Write(length[:])
		_, _ = mac.Write([]byte(value))
	}
	var size [ownerCursorPageSizeBytes]byte
	binary.BigEndian.PutUint32(size[:], pageSize)
	_, _ = mac.Write(size[:])
	_, _ = mac.Write(payload)
	return mac.Sum(nil)
}
