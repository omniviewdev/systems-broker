package packagecatalog

import (
	"context"
	"io"
	"unicode/utf8"
)

const (
	maxStringBytes        = 16 << 10
	maxEncodedStringBytes = 6 * maxStringBytes
	maxNumberBytes        = 64
	maxKeyBytes           = 128
	maxObjectFields       = 512
	maxArrayValues        = 4096
	maxJSONDepth          = 32
)

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(destination []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(destination)
}

type budgetReader struct {
	reader    io.Reader
	remaining int64
}

func (r *budgetReader) Read(destination []byte) (int, error) {
	if len(destination) == 0 {
		return 0, nil
	}
	if int64(len(destination)) > r.remaining+1 {
		destination = destination[:r.remaining+1]
	}
	count, err := r.reader.Read(destination)
	if int64(count) > r.remaining {
		return 0, ErrLimit
	}
	r.remaining -= int64(count)
	return count, err
}

// tokenGuard bounds encoded tokens before encoding/json can allocate them.
// Decoded string, container, projection, and record limits are checked separately.
// UTF-8 is checked here because encoding/json would silently replace invalid bytes.
// Outside strings it collapses whitespace after source hashing, preventing the
// standard decoder from retaining an arbitrarily long leading whitespace run.
type tokenGuard struct {
	reader        io.Reader
	pending       [utf8.UTFMax]byte
	pendingCount  int
	stringBytes   int
	primitiveSize int
	inString      bool
	escaped       bool
	whitespace    bool
}

func (r *tokenGuard) Read(destination []byte) (int, error) {
	if len(destination) == 0 {
		return 0, nil
	}
	for {
		count, err := r.reader.Read(destination)
		written, guardError := r.compact(destination[:count])
		if guardError != nil {
			return 0, guardError
		}
		if err == io.EOF && r.pendingCount != 0 {
			return 0, ErrSource
		}
		if written != 0 || err != nil {
			return written, err
		}
		if count == 0 {
			return 0, io.ErrNoProgress
		}
	}
}

func (r *tokenGuard) compact(data []byte) (int, error) {
	written := 0
	for _, character := range data {
		outside := !r.inString
		if err := r.accept(character); err != nil {
			return 0, err
		}
		space := outside && (character == ' ' || character == '\t' || character == '\r' || character == '\n')
		if space && r.whitespace {
			continue
		}
		r.whitespace = space
		data[written] = character
		written++
	}
	return written, nil
}

func (r *tokenGuard) accept(character byte) error {
	if character >= utf8.RuneSelf || r.pendingCount != 0 {
		if err := r.acceptUTF8(character); err != nil {
			return err
		}
	}
	if r.inString {
		return r.acceptString(character)
	}
	switch character {
	case '"':
		r.inString = true
		r.stringBytes = 0
		r.primitiveSize = 0
	case '[', ']', '{', '}', ',', ':', ' ', '\t', '\r', '\n':
		r.primitiveSize = 0
	default:
		r.primitiveSize++
		if r.primitiveSize > maxNumberBytes {
			return ErrLimit
		}
	}
	return nil
}

func (r *tokenGuard) acceptString(character byte) error {
	if !r.escaped && character == '"' {
		r.inString = false
		return nil
	}
	r.stringBytes++
	if r.stringBytes > maxEncodedStringBytes {
		return ErrLimit
	}
	if r.escaped {
		r.escaped = false
	} else if character == '\\' {
		r.escaped = true
	}
	return nil
}

func (r *tokenGuard) acceptUTF8(character byte) error {
	r.pending[r.pendingCount] = character
	r.pendingCount++
	pending := r.pending[:r.pendingCount]
	if !utf8.FullRune(pending) {
		return nil
	}
	decoded, width := utf8.DecodeRune(pending)
	if decoded == utf8.RuneError && width == 1 {
		return ErrSource
	}
	r.pendingCount = 0
	return nil
}
