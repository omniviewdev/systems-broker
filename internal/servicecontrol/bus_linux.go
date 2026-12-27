//go:build linux

package servicecontrol

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// errNotUnixSocket reports a system bus dial that did not yield a Unix-domain connection.
var errNotUnixSocket = errors.New("system bus connection is not a Unix-domain socket")

const (
	busHeaderBytes = 16
	busAlignment   = 8
	maxBusFrame    = 64 << 10
	maxBusRead     = 4 << 20
	maxBusWrite    = 64 << 10
	maxAuthRead    = 8 << 10
)

// ownedSocket lets cancellation interrupt authentication and synchronous writes.
// The close error stays owned and is collected by nativeBus.Close.
type ownedSocket struct {
	net.Conn

	once     sync.Once
	closeErr error
}

func (s *ownedSocket) Close() error {
	s.close()
	return s.closeErr
}

func (s *ownedSocket) close() {
	s.once.Do(func() { s.closeErr = s.Conn.Close() })
}

// busTransport rejects oversized headers before godbus allocates message bodies.
// Each connection serves one bounded operation; no descriptors are negotiated.
type busTransport struct {
	*ownedSocket

	framed       atomic.Bool
	header       [busHeaderBytes]byte
	headerPos    int
	remaining    int
	readBytes    int
	writtenBytes int
}

func (c *busTransport) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	if !c.framed.Load() {
		if c.readBytes >= maxAuthRead {
			return 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "system bus authentication byte limit reached")
		}
		count, err := c.ownedSocket.Read(buffer[:min(len(buffer), maxAuthRead-c.readBytes)])
		c.readBytes += count
		return count, err
	}
	if c.headerPos == 0 && c.remaining == 0 {
		if err := c.readHeader(); err != nil {
			return 0, err
		}
	}
	if c.headerPos < busHeaderBytes {
		count := copy(buffer, c.header[c.headerPos:])
		c.headerPos += count
		if c.headerPos == busHeaderBytes && c.remaining == 0 {
			c.headerPos = 0
		}
		return count, nil
	}
	count, err := c.ownedSocket.Read(buffer[:min(len(buffer), c.remaining)])
	c.remaining -= count
	if c.remaining == 0 {
		c.headerPos = 0
	}
	return count, err
}

func (c *busTransport) readHeader() error {
	if _, err := io.ReadFull(c.ownedSocket, c.header[:]); err != nil {
		return err
	}
	var order binary.ByteOrder
	switch c.header[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return extension.Status(v1.Code_TRANSPORT, "system bus returned an invalid frame")
	}
	body := uint64(order.Uint32(c.header[4:8]))
	headers := uint64(order.Uint32(c.header[12:16]))
	total := uint64(busHeaderBytes) + ((headers + busAlignment - 1) &^ uint64(busAlignment-1)) + body
	if total > maxBusFrame || c.readBytes < 0 || c.readBytes > maxBusRead {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "system bus operation byte limit reached")
	}
	frameBytes := int(total)
	if frameBytes > maxBusRead-c.readBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "system bus operation byte limit reached")
	}
	c.readBytes += frameBytes
	c.remaining = frameBytes - busHeaderBytes
	return nil
}

func (c *busTransport) Write(buffer []byte) (int, error) {
	if len(buffer) > maxBusWrite-c.writtenBytes {
		return 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "system bus write byte limit reached")
	}
	if string(buffer) == "BEGIN\r\n" {
		c.framed.Store(true)
	}
	count, err := c.ownedSocket.Write(buffer)
	c.writtenBytes += count
	return count, err
}

type nativeBus struct {
	conn       *dbus.Conn
	socket     *net.UnixConn
	stopCancel func() bool
}

func (b *nativeBus) Close() error {
	b.stopCancel()
	if err := b.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return safeError(err, "close system bus")
	}
	return nil
}

func connectSystemBus(ctx context.Context, signals dbus.SignalHandler) (*nativeBus, error) {
	// Ignore DBUS_* addresses. Never autolaunch or contact an environment-selected bus.
	raw, err := (&net.Dialer{}).DialContext(ctx, "unix", "/run/dbus/system_bus_socket")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil, extension.Status(v1.Code_UNSUPPORTED, "local system bus is unavailable")
		}
		return nil, busError(ctx, err, "connect system bus")
	}
	socket := &ownedSocket{Conn: raw}
	stop := context.AfterFunc(ctx, socket.close)
	if deadline, ok := ctx.Deadline(); ok {
		if err = socket.SetDeadline(deadline); err != nil {
			stop()
			return nil, errors.Join(busError(ctx, err, "bound system bus"), safeCloseSocket(socket))
		}
	}
	conn, err := dbus.NewConn(
		&busTransport{ownedSocket: socket},
		dbus.WithContext(ctx),
		dbus.WithSignalHandler(signals),
	)
	if err != nil {
		stop()
		return nil, errors.Join(busError(ctx, err, "open system bus"), safeCloseSocket(socket))
	}
	unixSocket, isUnix := raw.(*net.UnixConn)
	if !isUnix {
		stop()
		return nil, errors.Join(busError(ctx, errNotUnixSocket, "open system bus"), conn.Close())
	}
	bus := &nativeBus{conn: conn, socket: unixSocket, stopCancel: stop}
	if err = conn.Auth([]dbus.Auth{dbus.AuthExternal(strconv.Itoa(os.Geteuid()))}); err == nil {
		err = conn.Hello()
	}
	if err != nil {
		return nil, errors.Join(busError(ctx, err, "authenticate system bus"), bus.Close())
	}
	return bus, nil
}

func safeCloseSocket(socket *ownedSocket) error {
	if err := socket.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return safeError(err, "close system bus socket")
	}
	return nil
}

func remoteErrorName(err error) string {
	if remote, ok := errors.AsType[dbus.Error](err); ok {
		return remote.Name
	}
	if remote, ok := errors.AsType[*dbus.Error](err); ok {
		return remote.Name
	}
	return ""
}

func busError(ctx context.Context, err error, operation string) error {
	if ctx.Err() != nil {
		return safeError(ctx.Err(), operation)
	}
	if status, ok := errors.AsType[*extension.Error](err); ok {
		return status
	}
	if errors.Is(err, os.ErrPermission) {
		return extension.Status(v1.Code_PERMISSION_DENIED, "%s failed", operation)
	}
	code := v1.Code_TRANSPORT
	switch remoteErrorName(err) {
	case "org.freedesktop.DBus.Error.AccessDenied", "org.freedesktop.DBus.Error.AuthFailed",
		"org.freedesktop.systemd1.AccessDenied", "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired":
		code = v1.Code_PERMISSION_DENIED
	case "org.freedesktop.DBus.Error.ServiceUnknown", "org.freedesktop.DBus.Error.NameHasNoOwner":
		code = v1.Code_UNSUPPORTED
	case "org.freedesktop.systemd1.NoSuchUnit", "org.freedesktop.DBus.Error.UnknownObject":
		code = v1.Code_RESOURCE_GONE
	case "org.freedesktop.DBus.Error.LimitsExceeded", "org.freedesktop.DBus.Error.NoMemory":
		code = v1.Code_RESOURCE_EXHAUSTED
	case "org.freedesktop.DBus.Error.NoReply", "org.freedesktop.DBus.Error.Timeout":
		code = v1.Code_DEADLINE_EXCEEDED
	}
	return extension.Status(code, "%s failed", operation)
}
