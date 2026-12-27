//go:build linux

package services

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// errNotUnixSocket reports a system bus dial that did not yield a Unix-domain connection.
var errNotUnixSocket = errors.New("system bus connection is not a Unix-domain socket")

const (
	busHeaderBytes = 16
	busAlignment   = 8
	maxBusFrame    = 8 << 20
	maxBusRead     = 32 << 20
	maxBusWrite    = 8 << 20
	maxAuthRead    = 64 << 10
)

// busTransport validates each fixed D-Bus header before godbus sees its length
// fields. This prevents its protocol-wide 128 MiB allocation limit from being
// the collector's resource bound. No Unix file descriptors are requested.
// Read has one owner (authentication, then godbus's input worker); Write is
// serialized by godbus. The authentication-to-frame handoff is atomic.
type busTransport struct {
	net.Conn

	framed                  atomic.Bool
	persistent              bool
	header                  [busHeaderBytes]byte
	headerPos               int
	remaining               int
	readBytes, writtenBytes int
}

// readFrameHeader reads the fixed header of the next frame, checks its size
// against the byte limits, and records how many bytes of the frame remain.
func (c *busTransport) readFrameHeader() error {
	if _, err := io.ReadFull(c.Conn, c.header[:]); err != nil {
		return err
	}
	var order binary.ByteOrder
	switch c.header[0] {
	case 'l':
		order = binary.LittleEndian
	case 'B':
		order = binary.BigEndian
	default:
		return extension.Status(v1.Code_INTERNAL, "Invalid D-Bus byte order")
	}
	body := uint64(order.Uint32(c.header[4:8]))
	headers := uint64(order.Uint32(c.header[12:16]))
	total := uint64(busHeaderBytes) + ((headers + busAlignment - 1) &^ uint64(busAlignment-1)) + body
	if total > maxBusFrame {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "D-Bus frame or collection byte limit reached")
	}
	frameBytes := int(total)
	if !c.persistent {
		if frameBytes > maxBusRead-c.readBytes {
			return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "D-Bus frame or collection byte limit reached")
		}
		c.readBytes += frameBytes
	}
	c.remaining = frameBytes - busHeaderBytes
	return nil
}

func (c *busTransport) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if !c.framed.Load() {
		if c.readBytes >= maxAuthRead {
			return 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "D-Bus authentication byte limit reached")
		}
		p = p[:min(len(p), maxAuthRead-c.readBytes)]
		n, err := c.Conn.Read(p)
		c.readBytes += n
		return n, err
	}
	if c.headerPos == 0 && c.remaining == 0 {
		if err := c.readFrameHeader(); err != nil {
			return 0, err
		}
	}
	if c.headerPos < busHeaderBytes {
		n := copy(p, c.header[c.headerPos:])
		c.headerPos += n
		if c.headerPos == busHeaderBytes && c.remaining == 0 {
			c.headerPos = 0
		}
		return n, nil
	}
	p = p[:min(len(p), c.remaining)]
	n, err := c.Conn.Read(p)
	c.remaining -= n
	if c.remaining == 0 {
		c.headerPos = 0
	}
	return n, err
}

func (c *busTransport) Write(p []byte) (int, error) {
	if c.persistent {
		if err := c.SetWriteDeadline(time.Now().Add(collectionTimeout)); err != nil {
			return 0, err
		}
	} else if len(p) > maxBusWrite-c.writtenBytes {
		return 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "D-Bus collection write limit reached")
	}
	if bytes.Equal(p, []byte("BEGIN\r\n")) {
		c.framed.Store(true)
	}
	n, err := c.Conn.Write(p)
	if !c.persistent {
		c.writtenBytes += n
	}
	return n, err
}

func connectSystemBus(ctx context.Context) (*dbus.Conn, error) {
	return openServiceBus(ctx, ctx, nil, nil)
}

type serviceBusPeer struct {
	pid uint32
	err error
}

func openServiceBus(ctx, setup context.Context, signals dbus.SignalHandler, peer *serviceBusPeer) (*dbus.Conn, error) {
	// Ignore DBUS_* environment variables: telemetry must not autolaunch a bus
	// process or send account/service queries to an environment-selected host.
	socket, err := (&net.Dialer{}).DialContext(setup, "unix", "/run/dbus/system_bus_socket")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
			return nil, extension.Status(
				v1.Code_UNSUPPORTED,
				"Local system bus is unavailable; systemd service collection requires /run/dbus/system_bus_socket",
			)
		}
		return nil, busError(setup, err, "connect local system bus")
	}
	if peer != nil {
		unixSocket, isUnix := socket.(*net.UnixConn)
		if !isUnix {
			_ = socket.Close()
			return nil, busError(setup, errNotUnixSocket, "connect local system bus")
		}
		peer.pid, peer.err = SystemdBusPeerPID(unixSocket)
	}
	stop := context.AfterFunc(setup, func() { _ = socket.Close() })
	defer stop()
	if deadline, ok := setup.Deadline(); ok {
		if deadlineErr := socket.SetDeadline(deadline); deadlineErr != nil {
			return nil, closeBusOnError(setup, socket, deadlineErr, "set system bus deadline")
		}
	}
	options := []dbus.ConnOption{dbus.WithContext(ctx)}
	if signals != nil {
		options = append(options, dbus.WithSignalHandler(signals))
	}
	conn, err := dbus.NewConn(&busTransport{Conn: socket, persistent: signals != nil}, options...)
	if err != nil {
		return nil, closeBusOnError(setup, socket, err, "open local system bus")
	}
	if authErr := conn.Auth([]dbus.Auth{dbus.AuthExternal(strconv.Itoa(os.Geteuid()))}); authErr != nil {
		return nil, closeBusOnError(setup, conn, authErr, "authenticate local system bus")
	}
	if helloErr := conn.Hello(); helloErr != nil {
		return nil, closeBusOnError(setup, conn, helloErr, "register local system bus client")
	}
	if signals != nil {
		if !stop() {
			return nil, closeBusOnError(setup, conn, setup.Err(), "register local system bus client")
		}
		if setDeadlineErr := socket.SetDeadline(time.Time{}); setDeadlineErr != nil {
			return nil, closeBusOnError(setup, conn, setDeadlineErr, "clear system bus setup deadline")
		}
	}
	return conn, nil
}

// SystemdBusPeerPID returns the local kernel's PID for the system bus peer.
// Its PID namespace still needs independent verification against procfs.
func SystemdBusPeerPID(socket *net.UnixConn) (uint32, error) {
	control, err := socket.SyscallConn()
	if err != nil {
		return 0, err
	}
	var credentials *unix.Ucred
	var nativeErr error
	err = control.Control(func(fd uintptr) {
		credentials, nativeErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if err != nil {
		return 0, err
	}
	if nativeErr != nil {
		return 0, nativeErr
	}
	if credentials.Pid <= 0 {
		return 0, extension.Status(v1.Code_UNSUPPORTED, "system bus peer is outside the collector's PID namespace")
	}
	return uint32(credentials.Pid), nil
}

func closeBusOnError(ctx context.Context, closer io.Closer, err error, operation string) error {
	failure := busError(ctx, err, operation)
	if closeErr := closer.Close(); closeErr != nil {
		return errors.Join(failure, nativeError(closeErr, "close local system bus"))
	}
	return failure
}

func busError(ctx context.Context, err error, operation string) error {
	if ctx.Err() != nil {
		return nativeError(ctx.Err(), operation)
	}
	if native, ok := errors.AsType[*extension.Error](err); ok {
		return native
	}
	remote, remoteOK := errors.AsType[dbus.Error](err)
	if remotePointer, ok := errors.AsType[*dbus.Error](err); ok {
		remote = *remotePointer
		remoteOK = true
	}
	if remoteOK {
		switch remote.Name {
		case "org.freedesktop.DBus.Error.AccessDenied",
			"org.freedesktop.DBus.Error.AuthFailed",
			"org.freedesktop.systemd1.AccessDenied":
			return extension.Status(v1.Code_PERMISSION_DENIED, "%s: %s", operation, remote.Name)
		case "org.freedesktop.DBus.Error.ServiceUnknown", "org.freedesktop.DBus.Error.NameHasNoOwner":
			return extension.Status(
				v1.Code_UNSUPPORTED,
				"systemd is unavailable on the local system bus: %s",
				remote.Name,
			)
		case "org.freedesktop.systemd1.NoSuchUnit", "org.freedesktop.DBus.Error.UnknownObject":
			return extension.Status(v1.Code_RESOURCE_GONE, "%s: %s", operation, remote.Name)
		case "org.freedesktop.DBus.Error.LimitsExceeded", "org.freedesktop.DBus.Error.NoMemory":
			return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "%s: %s", operation, remote.Name)
		case "org.freedesktop.DBus.Error.NoReply", "org.freedesktop.DBus.Error.Timeout":
			return extension.Status(v1.Code_DEADLINE_EXCEEDED, "%s: %s", operation, remote.Name)
		}
		return extension.Status(v1.Code_INTERNAL, "%s: %s", operation, remote.Name)
	}
	return nativeError(err, operation)
}
