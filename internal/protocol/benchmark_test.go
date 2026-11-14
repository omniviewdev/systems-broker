package protocol //nolint:testpackage // Benchmarks measure private wire framing independently of handshake and transport setup.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type frameBufferWriter struct {
	buffer  []byte
	written int
}

func (w *frameBufferWriter) Write(p []byte) (int, error) {
	n := copy(w.buffer[w.written:], p)
	w.written += n
	if n != len(p) {
		return n, io.ErrShortWrite
	}
	return n, nil
}

func benchmarkFrameEncodeCopy(b *testing.B, f frame, encoded []byte) {
	b.Helper()
	// Copy every encoded byte into fixed storage; this measures memory encoding, not transport throughput.
	destination := frameBufferWriter{buffer: make([]byte, len(encoded))}
	b.ReportAllocs()
	b.SetBytes(int64(len(encoded)))
	for b.Loop() {
		destination.written = 0
		if err := writeFrame(&destination, f, DefaultMaxFrame); err != nil {
			b.Fatal(err)
		}
	}
	if destination.written != len(encoded) || !bytes.Equal(destination.buffer, encoded) {
		b.Fatal("encoded frame differs from wire fixture")
	}
}

func BenchmarkFrame(b *testing.B) {
	for _, size := range []int{128, 4096, 65536, int(DefaultMaxFrame - frameHeader)} {
		f := frame{stream: 1, typ: frameResponse, payload: make([]byte, size)}
		var wire bytes.Buffer
		if err := writeFrame(&wire, f, DefaultMaxFrame); err != nil {
			b.Fatal(err)
		}
		encoded := wire.Bytes()
		b.Run(fmt.Sprintf("decode/%d", size), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(encoded)))
			for b.Loop() {
				if _, err := readFrame(bytes.NewReader(encoded), DefaultMaxFrame); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("encode-copy/%d", size), func(b *testing.B) {
			benchmarkFrameEncodeCopy(b, f, encoded)
		})
	}
}

func benchmarkBatch() *v1.Batch {
	batch := &v1.Batch{Sequence: 1, InstanceId: "benchmark", Kind: v1.EventKind_SNAPSHOT}
	for pid := range 256 {
		metrics := struct {
			rss     uint64
			threads uint32
		}{rss: 4096, threads: 4}
		batch.Records = append(
			batch.Records,
			&v1.Record{Id: strconv.Itoa(pid), Value: &v1.Record_Process{Process: &v1.Process{
				Ref: &v1.ProcessRef{
					HostId:     "host",
					BootId:     "boot",
					Pid:        uint32(pid + 1),
					StartToken: uint64(pid + 100),
				},
				Name:     "process",
				State:    "running",
				RssBytes: &metrics.rss,
				Threads:  &metrics.threads,
			}}},
		)
	}
	return batch
}

func BenchmarkProtobuf(b *testing.B) {
	batch := benchmarkBatch()
	encoded, marshalErr := proto.Marshal(batch)
	if marshalErr != nil {
		b.Fatal(marshalErr)
	}
	b.Run("marshal-reuse", func(b *testing.B) {
		buffer := make([]byte, 0, len(encoded))
		b.ReportAllocs()
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			var err error
			buffer, err = (proto.MarshalOptions{}).MarshalAppend(buffer[:0], batch)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("unmarshal", func(b *testing.B) {
		b.ReportAllocs()
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			var decoded v1.Batch
			if err := (proto.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(encoded, &decoded); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkRoundTrip(b *testing.B) {
	left, right := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	serverDone := make(chan error, 1)
	batch := benchmarkBatch()
	go func() {
		serverDone <- Serve(ctx, right, Options{InstanceID: "benchmark"}, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error { return emit(batch) })
	}()
	client, dialErr := Dial(ctx, left, Options{})
	if dialErr != nil {
		cancel()
		_ = left.Close()
		_ = right.Close()
		b.Fatal(dialErr)
	}
	b.Cleanup(func() { _ = client.Close(); cancel(); _ = right.Close(); <-serverDone })
	request := &v1.Request{Probe: "processes", Limit: 256}
	b.ReportAllocs()
	b.SetBytes(int64(proto.Size(batch)))
	for b.Loop() {
		if _, err := client.Call(ctx, request); err != nil {
			b.Fatal(err)
		}
	}
}
