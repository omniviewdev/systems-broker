package packagecatalog

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const (
	cursorVersion = 1
	decimalRadix  = 10
)

type cursorClaims struct {
	Version    int    `json:"v"`
	Generation string `json:"g"`
	Query      string `json:"q"`
	Offset     int    `json:"o"`
	ExpiresAt  int64  `json:"e"`
}

func (s *Service) makeCursor(query *normalizedQuery, generation string, offset int, expires int64) (string, error) {
	claims := cursorClaims{
		Version:    cursorVersion,
		Generation: generation,
		Query:      queryDigest(query),
		Offset:     offset,
		ExpiresAt:  expires,
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", ErrCursor
	}
	mac := hmac.New(sha256.New, []byte(s.secret))
	_, _ = mac.Write(payload)
	cursor := base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(cursor) > maxCursorBytes {
		return "", ErrCursor
	}
	return cursor, nil
}

func (s *Service) readCursor(cursor string, query *normalizedQuery, current *cachedSource) (cursorClaims, error) {
	encoded, signature, found := strings.Cut(cursor, ".")
	if !found || len(cursor) > maxCursorBytes {
		return cursorClaims{}, ErrCursor
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return cursorClaims{}, ErrCursor
	}
	provided, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || len(provided) != sha256.Size {
		return cursorClaims{}, ErrCursor
	}
	mac := hmac.New(sha256.New, []byte(s.secret))
	_, _ = mac.Write(payload)
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return cursorClaims{}, ErrCursor
	}
	claims := cursorClaims{}
	if err = json.Unmarshal(payload, &claims); err != nil {
		return cursorClaims{}, ErrCursor
	}
	if claims.Version != cursorVersion || claims.ExpiresAt <= time.Now().Unix() ||
		claims.Query != queryDigest(query) || claims.Offset < 0 || claims.Offset > maxRecords {
		return cursorClaims{}, ErrCursor
	}
	if claims.Generation != current.generation {
		return cursorClaims{}, ErrStaleCursor
	}
	if claims.Offset > len(current.entries) {
		return cursorClaims{}, ErrCursor
	}
	return claims, nil
}

func queryDigest(query *normalizedQuery) string {
	capacity := len(query.text) + len(query.authority) + len(query.session) + maxNameBytes
	binding := make([]byte, 0, capacity)
	for _, value := range []string{string(query.kind), string(query.match), query.text, query.authority, query.session} {
		binding = binary.AppendUvarint(binding, uint64(len(value)))
		binding = append(binding, value...)
	}
	binding = strconv.AppendInt(binding, int64(query.limit), decimalRadix)
	binding = append(binding, ':')
	binding = strconv.AppendInt(binding, int64(query.budget), decimalRadix)
	digest := sha256.Sum256(binding)
	return hex.EncodeToString(digest[:])
}
