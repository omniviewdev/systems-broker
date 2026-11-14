package protocol //nolint:testpackage // Wire fixtures exercise private frame validation and partial-I/O adapters.

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

type limitedIO struct {
	io.ReadWriteCloser

	chunk int
}

func (c limitedIO) Read(p []byte) (int, error) {
	return c.ReadWriteCloser.Read(p[:min(len(p), c.chunk)])
}
func (c limitedIO) Write(p []byte) (int, error) {
	return c.ReadWriteCloser.Write(p[:min(len(p), c.chunk)])
}

type chunkReader struct {
	r     io.Reader
	chunk int
}

func (r chunkReader) Read(p []byte) (int, error) { return r.r.Read(p[:min(len(p), r.chunk)]) }

type chunkWriter struct {
	w     io.Writer
	chunk int
}

func (w chunkWriter) Write(p []byte) (int, error) { return w.w.Write(p[:min(len(p), w.chunk)]) }

func rawHeader(n, stream uint32, typ, flags byte) []byte {
	p := make([]byte, 4+frameHeader)
	binary.BigEndian.PutUint32(p[:4], n)
	binary.BigEndian.PutUint32(p[4:8], stream)
	p[8], p[9] = typ, flags
	return p
}

func TestFrameEncoding(t *testing.T) {
	t.Parallel()
	f := frame{stream: 0x01020305, typ: frameRequest, payload: []byte("abc")}
	var b bytes.Buffer
	if err := writeFrame(chunkWriter{&b, 1}, f, DefaultMaxFrame); err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(b.Bytes()); got != "00000009010203050300616263" {
		t.Fatalf("wire bytes: %s", got)
	}
	decoded, err := readFrame(chunkReader{&b, 1}, DefaultMaxFrame)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.stream != f.stream || decoded.typ != f.typ || !bytes.Equal(decoded.payload, f.payload) {
		t.Fatalf("round trip: %#v", decoded)
	}
}

func TestAllFrameTypes(t *testing.T) {
	t.Parallel()
	for typ := frameHello; typ <= frameGoAway; typ++ {
		t.Run(string(rune('A'+typ-1)), func(t *testing.T) {
			t.Parallel()
			f := frame{typ: typ}
			switch typ {
			case frameRequest, frameResponse, frameData, frameEnd, frameCancel, frameWindowUpdate, frameError:
				f.stream = 1
			case frameHello, frameWelcome, framePing, framePong, frameGoAway:
				// Connection controls use stream zero.
			}
			switch typ {
			case frameWindowUpdate, framePing, framePong:
				f.payload = make([]byte, 8)
			case frameHello,
				frameWelcome,
				frameRequest,
				frameResponse,
				frameData,
				frameEnd,
				frameCancel,
				frameError,
				frameGoAway:
				// Only credit and heartbeat frames require an eight-byte payload.
			}
			var b bytes.Buffer
			if err := writeFrame(&b, f, DefaultMaxFrame); err != nil {
				t.Fatal(err)
			}
			got, err := readFrame(&b, DefaultMaxFrame)
			if err != nil {
				t.Fatal(err)
			}
			if got.stream != f.stream || got.typ != typ || got.flags != 0 || !bytes.Equal(got.payload, f.payload) {
				t.Fatalf("wrong frame: %#v", got)
			}
		})
	}
}

func TestMalformedFrames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		wire    []byte
		maximum uint32
	}{
		{"short-length", rawHeader(5, 1, byte(frameRequest), 0), DefaultMaxFrame},
		{"oversized", rawHeader(DefaultMaxFrame+1, 1, byte(frameRequest), 0), DefaultMaxFrame},
		{"hard-limit", rawHeader(HardMaxFrame+1, 1, byte(frameRequest), 0), HardMaxFrame},
		{"unknown-type", rawHeader(6, 1, 255, 0), DefaultMaxFrame},
		{"flags", rawHeader(6, 1, byte(frameRequest), 1), DefaultMaxFrame},
		{"even-stream", rawHeader(6, 2, byte(frameRequest), 0), DefaultMaxFrame},
		{"request-control-stream", rawHeader(6, 0, byte(frameRequest), 0), DefaultMaxFrame},
		{"ping-operation-stream", rawHeader(14, 1, byte(framePing), 0), DefaultMaxFrame},
		{"nonempty-end", rawHeader(7, 1, byte(frameEnd), 0), DefaultMaxFrame},
		{"nonempty-cancel", rawHeader(7, 1, byte(frameCancel), 0), DefaultMaxFrame},
		{"short-credit", rawHeader(13, 1, byte(frameWindowUpdate), 0), DefaultMaxFrame},
		{"long-pong", rawHeader(15, 0, byte(framePong), 0), DefaultMaxFrame},
		{"large-error", rawHeader(handshakeMax+1, 1, byte(frameError), 0), DefaultMaxFrame},
		{"truncated-prefix", []byte{0, 0, 0}, DefaultMaxFrame},
		{"truncated-header", []byte{0, 0, 0, 6, 0}, DefaultMaxFrame},
		{"truncated-payload", rawHeader(7, 1, byte(frameRequest), 0), DefaultMaxFrame},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := readFrame(bytes.NewReader(tc.wire), tc.maximum); err == nil {
				t.Fatal("accepted invalid frame")
			}
		})
	}
}

func TestOversizeRejectedBeforeHeaderOrAllocation(t *testing.T) {
	t.Parallel()
	r := bytes.NewReader(rawHeader(HardMaxFrame+1, 1, byte(frameRequest), 0))
	if _, err := readFrame(r, HardMaxFrame); err == nil {
		t.Fatal("accepted oversized frame")
	}
	if r.Len() != int(frameHeader) {
		t.Fatalf("read beyond length prefix: %d bytes remain", r.Len())
	}
}

func TestMinimumFrameAndTruncation(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	if err := writeFrame(&b, frame{stream: 1, typ: frameEnd}, frameHeader); err != nil {
		t.Fatal(err)
	}
	if _, err := readFrame(&b, frameHeader); err != nil {
		t.Fatal(err)
	}
	if _, err := readFrame(bytes.NewReader(nil), frameHeader); !errors.Is(err, io.EOF) {
		t.Fatalf("empty input: %v", err)
	}
	for n := 1; n < 4+int(frameHeader); n++ {
		p := rawHeader(frameHeader, 1, byte(frameEnd), 0)
		if _, err := readFrame(bytes.NewReader(p[:n]), frameHeader); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncation %d: %v", n, err)
		}
	}
}

type brokenWriter struct {
	n   int
	err error
}

func (w brokenWriter) Write([]byte) (int, error) { return w.n, w.err }

func TestWriteFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		w    io.Writer
		want error
	}{
		{brokenWriter{0, nil}, io.ErrNoProgress},
		{brokenWriter{-1, nil}, io.ErrShortWrite},
		{brokenWriter{100, nil}, io.ErrShortWrite},
		{brokenWriter{0, io.ErrClosedPipe}, io.ErrClosedPipe},
	} {
		if err := writeFrame(tc.w, frame{stream: 1, typ: frameEnd}, frameHeader); !errors.Is(err, tc.want) {
			t.Fatalf("write: %v, want %v", err, tc.want)
		}
	}
	if err := writeFrame(io.Discard, frame{stream: 1, typ: frameRequest, payload: []byte{1}}, frameHeader); err == nil {
		t.Fatal("wrote oversized payload")
	}
}

func FuzzDecodeFrame(f *testing.F) {
	f.Add(rawHeader(6, 1, byte(frameEnd), 0))
	f.Add(rawHeader(14, 1, byte(frameWindowUpdate), 0))
	f.Add(rawHeader(HardMaxFrame+1, 1, byte(frameRequest), 0))
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, input []byte) {
		decoded, err := readFrame(bytes.NewReader(input), handshakeMax)
		if err != nil {
			return
		}
		if uint32(len(decoded.payload))+frameHeader > handshakeMax {
			t.Fatal("decoder exceeded allocation bound")
		}
		var b bytes.Buffer
		if writeErr := writeFrame(&b, decoded, handshakeMax); writeErr != nil {
			t.Fatal(writeErr)
		}
		again, err := readFrame(&b, handshakeMax)
		if err != nil || decoded.stream != again.stream || decoded.typ != again.typ || decoded.flags != again.flags ||
			!bytes.Equal(decoded.payload, again.payload) {
			t.Fatalf("noncanonical decoder round trip: %v", err)
		}
	})
}
