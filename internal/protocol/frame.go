// Package protocol implements the version 1 transport-independent broker wire protocol.
package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	DefaultMaxFrame  uint32 = 1 << 20
	HardMaxFrame     uint32 = 8 << 20
	frameHeader      uint32 = 6
	handshakeMax     uint32 = 4096
	controlWordSize         = 8
	maxStreams              = 32
	maxQueuedFrames         = 8
	maxPendingBytes         = 8 << 20
	controlReserve          = 64 << 10
	maxDataPending          = maxPendingBytes - controlReserve
	maxControlFrames        = 64
)

type frameType byte

const (
	frameHello frameType = iota + 1
	frameWelcome
	frameRequest
	frameResponse
	frameData
	frameEnd
	frameCancel
	frameWindowUpdate
	framePing
	framePong
	frameError
	frameGoAway
)

type frame struct {
	stream  uint32
	typ     frameType
	flags   byte
	payload []byte
}

// FrameError denotes an invalid frame or an illegal wire state transition.
type FrameError struct{ Reason string }

func (e *FrameError) Error() string { return "broker protocol: " + e.Reason }

func invalid(format string, args ...any) error {
	return &FrameError{Reason: fmt.Sprintf(format, args...)}
}

func validateHeader(stream uint32, typ frameType, flags byte, payloadSize uint32) error {
	if flags != 0 {
		return invalid("unsupported flags %#x", flags)
	}
	if typ < frameHello || typ > frameGoAway {
		return invalid("unknown frame type %d", typ)
	}
	switch typ {
	case frameHello, frameWelcome, framePing, framePong, frameGoAway:
		if stream != 0 {
			return invalid("control frame on stream %d", stream)
		}
	case frameError:
		if stream != 0 && stream&1 == 0 {
			return invalid("even stream identifier")
		}
	case frameRequest, frameResponse, frameData, frameEnd, frameCancel, frameWindowUpdate:
		if stream == 0 || stream&1 == 0 {
			return invalid("invalid operation stream identifier")
		}
	}
	switch typ {
	case frameEnd, frameCancel:
		if payloadSize != 0 {
			return invalid("nonempty terminal frame")
		}
	case frameWindowUpdate, framePing, framePong:
		if payloadSize != controlWordSize {
			return invalid("invalid fixed payload length")
		}
	case frameHello, frameWelcome, frameError, frameGoAway:
		if payloadSize > handshakeMax-frameHeader {
			return invalid("oversized control payload")
		}
	case frameRequest, frameResponse, frameData:
		// Protobuf payloads have no additional fixed-size constraint.
	}
	return nil
}

func readFrame(r io.Reader, maximum uint32) (frame, error) {
	var h [10]byte
	if _, err := io.ReadFull(r, h[:4]); err != nil {
		return frame{}, err
	}
	n := binary.BigEndian.Uint32(h[:4])
	if n < frameHeader {
		return frame{}, invalid("frame length %d is below 6", n)
	}
	if n > maximum || n > HardMaxFrame {
		return frame{}, invalid("frame length %d exceeds limit", n)
	}
	if _, err := io.ReadFull(r, h[4:]); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return frame{}, err
	}
	f := frame{stream: binary.BigEndian.Uint32(h[4:8]), typ: frameType(h[8]), flags: h[9]}
	if err := validateHeader(f.stream, f.typ, f.flags, n-frameHeader); err != nil {
		return frame{}, err
	}
	if n == frameHeader {
		return f, nil
	}
	f.payload = make([]byte, int(n-frameHeader))
	if _, err := io.ReadFull(r, f.payload); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return frame{}, err
	}
	return f, nil
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) != 0 {
		n, err := w.Write(p)
		if n < 0 || n > len(p) {
			return io.ErrShortWrite
		}
		p = p[n:]
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
	}
	return nil
}

func writeFrame(w io.Writer, f frame, maximum uint32) error {
	payloadSize := len(f.payload)
	if maximum < frameHeader || maximum > HardMaxFrame || payloadSize > int(HardMaxFrame-frameHeader) {
		return invalid("outbound frame exceeds limit")
	}
	length := uint32(payloadSize)
	if length > maximum-frameHeader {
		return invalid("outbound frame exceeds limit")
	}
	if err := validateHeader(f.stream, f.typ, f.flags, length); err != nil {
		return err
	}
	var h [10]byte
	binary.BigEndian.PutUint32(h[:4], length+frameHeader)
	binary.BigEndian.PutUint32(h[4:8], f.stream)
	h[8], h[9] = byte(f.typ), f.flags
	if err := writeFull(w, h[:]); err != nil {
		return err
	}
	return writeFull(w, f.payload)
}
