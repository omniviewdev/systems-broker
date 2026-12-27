//go:build linux

package services //nolint:testpackage // Fixtures exercise private D-Bus frame guards and native unitEntry decoding.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type bufferConn struct {
	reader *bytes.Reader
	output bytes.Buffer
}

func (c *bufferConn) Read(p []byte) (int, error)       { return c.reader.Read(p) }
func (c *bufferConn) Write(p []byte) (int, error)      { return c.output.Write(p) }
func (c *bufferConn) Close() error                     { return nil }
func (c *bufferConn) LocalAddr() net.Addr              { return &net.UnixAddr{Name: "fixture", Net: "unix"} }
func (c *bufferConn) RemoteAddr() net.Addr             { return &net.UnixAddr{Name: "fixture", Net: "unix"} }
func (c *bufferConn) SetDeadline(time.Time) error      { return nil }
func (c *bufferConn) SetReadDeadline(time.Time) error  { return nil }
func (c *bufferConn) SetWriteDeadline(time.Time) error { return nil }

func frame(order binary.ByteOrder, body, headers int) []byte {
	result := make([]byte, 16+((headers+7)&^7)+body)
	result[0], result[1], result[3] = 'l', 2, 1
	if order == binary.BigEndian {
		result[0] = 'B'
	}
	order.PutUint32(result[4:8], uint32(body))
	order.PutUint32(result[8:12], 1)
	order.PutUint32(result[12:16], uint32(headers))
	for index := range result[16:] {
		result[16+index] = byte(index)
	}
	return result
}

// readFramed reads input through a framed bus transport in reads of readSize bytes.
func readFramed(t *testing.T, input []byte, readSize int, persistent bool) []byte {
	t.Helper()
	transport := &busTransport{Conn: &bufferConn{reader: bytes.NewReader(input)}, persistent: persistent}
	transport.framed.Store(true)
	var got bytes.Buffer
	buffer := make([]byte, readSize)
	for {
		n, err := transport.Read(buffer)
		got.Write(buffer[:n])
		if errors.Is(err, io.EOF) {
			return got.Bytes()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestBusFrameGuardPreservesFragmentedFrames(t *testing.T) {
	t.Parallel()
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		for _, readSize := range []int{1, 3, 16, 1024} {
			input := append(frame(order, 37, 11), frame(order, 0, 0)...)
			for _, persistent := range []bool{false, true} {
				if !bytes.Equal(readFramed(t, input, readSize, persistent), input) {
					t.Fatalf("frame changed at read size %d (persistent=%t)", readSize, persistent)
				}
			}
		}
	}
}

func TestBusFrameGuardRejectsBeforeBodyAllocation(t *testing.T) {
	t.Parallel()
	for _, field := range []int{4, 12} {
		header := frame(binary.LittleEndian, 0, 0)
		binary.LittleEndian.PutUint32(header[field:field+4], ^uint32(0))
		transport := &busTransport{Conn: &bufferConn{reader: bytes.NewReader(header)}}
		transport.framed.Store(true)
		_, err := transport.Read(make([]byte, 1))
		var native *extension.Error
		if !errors.As(err, &native) || native.Code != v1.Code_RESOURCE_EXHAUSTED {
			t.Fatalf("oversized frame = %v", err)
		}
	}
	transport := &busTransport{
		Conn:      &bufferConn{reader: bytes.NewReader(frame(binary.LittleEndian, 0, 0))},
		readBytes: maxBusRead - 15,
	}
	transport.framed.Store(true)
	if _, err := transport.Read(make([]byte, 1)); err == nil {
		t.Fatal("collection byte limit ignored")
	}
}

func TestBusAuthAndWriteBudgets(t *testing.T) {
	t.Parallel()
	connection := &bufferConn{reader: bytes.NewReader([]byte("REJECTED EXTERNAL\r\n"))}
	transport := &busTransport{Conn: connection}
	if _, err := transport.Write([]byte("BEGIN\r\n")); err != nil || !transport.framed.Load() {
		t.Fatalf("authentication handoff: %v", err)
	}
	if !bytes.Equal(connection.output.Bytes(), []byte("BEGIN\r\n")) {
		t.Fatal("authentication bytes changed")
	}
	transport.writtenBytes = maxBusWrite
	if _, err := transport.Write([]byte{1}); err == nil {
		t.Fatal("write budget ignored")
	}
	transport.framed.Store(false)
	transport.readBytes = maxAuthRead
	if _, err := transport.Read(make([]byte, 1)); err == nil {
		t.Fatal("authentication read budget ignored")
	}
}

func TestBusErrorsUseSafeStructuredStatus(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		code v1.Code
	}{
		{"org.freedesktop.DBus.Error.AccessDenied", v1.Code_PERMISSION_DENIED},
		{"org.freedesktop.DBus.Error.ServiceUnknown", v1.Code_UNSUPPORTED},
		{"org.freedesktop.DBus.Error.NameHasNoOwner", v1.Code_UNSUPPORTED},
		{"org.freedesktop.systemd1.NoSuchUnit", v1.Code_RESOURCE_GONE},
		{"org.freedesktop.DBus.Error.LimitsExceeded", v1.Code_RESOURCE_EXHAUSTED},
		{"org.freedesktop.DBus.Error.NoReply", v1.Code_DEADLINE_EXCEEDED},
		{"org.freedesktop.DBus.Error.Failed", v1.Code_INTERNAL},
	}
	for _, tc := range cases {
		for _, err := range []error{dbus.Error{Name: tc.name, Body: []any{"private payload"}}, dbus.NewError(tc.name, []any{"private payload"})} {
			got := busError(context.Background(), err, "native query")
			var native *extension.Error
			if !errors.As(got, &native) || native.Code != tc.code ||
				strings.Contains(native.Message, "private payload") {
				t.Fatalf("%s = %v", tc.name, got)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := busError(ctx, errors.New("socket closed"), "native query")
	var native *extension.Error
	if !errors.As(err, &native) || native.Code != v1.Code_CANCELLED {
		t.Fatalf("cancellation = %v", err)
	}
}

func TestUnitConversionMatchesDocumentedSignature(t *testing.T) {
	t.Parallel()
	body := []any{
		[][]any{
			{
				"ssh.service",
				"SSH daemon",
				"loaded",
				"active",
				"running",
				"",
				dbus.ObjectPath("/org/freedesktop/systemd1/unit/ssh_2eservice"),
				uint32(0),
				"",
				dbus.ObjectPath("/"),
			},
		},
	}
	var units []unitEntry
	if err := dbus.Store(body, &units); err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 || !validUnit(&units[0]) || units[0].Name != "ssh.service" || units[0].ActiveState != "active" {
		t.Fatalf("units = %#v", units)
	}
	invalid := units[0]
	invalid.Path = "/other/unit"
	if validUnit(&invalid) {
		t.Fatal("accepted path outside systemd unit tree")
	}
	invalid = units[0]
	invalid.Description = string([]byte{255})
	if validUnit(&invalid) {
		t.Fatal("accepted invalid protobuf string")
	}
}

func FuzzBusHeaderGuard(f *testing.F) {
	f.Add(frame(binary.LittleEndian, 0, 0))
	f.Add([]byte("short"))
	f.Fuzz(func(_ *testing.T, data []byte) {
		transport := &busTransport{Conn: &bufferConn{reader: bytes.NewReader(data)}}
		transport.framed.Store(true)
		buffer := make([]byte, 16)
		for range 4 {
			if _, err := transport.Read(buffer); err != nil {
				return
			}
		}
	})
}

func BenchmarkBusFrameGuard(b *testing.B) {
	input := frame(binary.LittleEndian, 1024, 32)
	buffer := make([]byte, 4096)
	b.ReportAllocs()
	b.SetBytes(int64(len(input)))
	for b.Loop() {
		transport := &busTransport{Conn: &bufferConn{reader: bytes.NewReader(input)}}
		transport.framed.Store(true)
		for {
			if _, err := transport.Read(buffer); err != nil {
				if !errors.Is(err, io.EOF) {
					b.Fatal(err)
				}
				break
			}
		}
	}
}
