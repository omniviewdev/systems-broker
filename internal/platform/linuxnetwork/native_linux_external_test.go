//go:build linux

package linuxnetwork_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

//nolint:paralleltest // Parallel listeners and collectors churn the shared /proc/self/fd snapshot.
func TestLinuxNativeSocketSnapshots(t *testing.T) {
	pid := os.Getpid()
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		t.Fatalf("process ID cannot be represented in a process reference: %d", pid)
	}
	for _, network := range []string{"tcp4", "udp4", "tcp6", "udp6"} {
		t.Run(network, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			port := listenNativeSocket(ctx, t, network)
			p := networkProbe(t, "network.sockets")
			batch, err := p.Collect(ctx, &v1.Request{Filter: &v1.Filter{Port: port, Protocol: network}})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, record := range batch.GetRecords() {
				socket := record.GetSocket()
				if socket.GetLocalPort() != port {
					continue
				}
				found = true
				assertNativeSocket(t, batch.GetMetadata(), socket, network, uint32(pid))
			}
			if !found {
				t.Fatalf("native socket missing on port %d: %v", port, batch.GetMetadata())
			}
		})
	}
}

func TestLinuxNativeRouteSnapshots(t *testing.T) {
	t.Parallel()
	const maxSnapshotRecords = 65536
	for _, kind := range []string{"interfaces", "routes", "neighbors"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			batch, err := networkProbe(t, "network."+kind).Collect(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			metadata := batch.GetMetadata()
			if metadata.GetSource() == "" || !namespaceIdentity(metadata.GetNamespace(), "net") ||
				len(batch.GetRecords()) > maxSnapshotRecords {
				t.Fatalf("invalid native snapshot metadata: %v", batch)
			}
			if kind == "interfaces" && len(batch.GetRecords()) == 0 {
				t.Fatal("Linux must expose at least its loopback interface")
			}
		})
	}
}

func TestLinuxCollectionCancellationAndNamespaceScope(t *testing.T) {
	t.Parallel()
	p := networkProbe(t, "network.sockets")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := p.Collect(ctx, nil)
	assertNetworkCode(t, err, v1.Code_CANCELLED)
	ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = p.Collect(ctx, nil)
	assertNetworkCode(t, err, v1.Code_DEADLINE_EXCEEDED)
	_, err = p.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{Namespace: "net:[1]"}})
	assertNetworkCode(t, err, v1.Code_UNSUPPORTED)
}

func listenNativeSocket(ctx context.Context, t *testing.T, network string) uint32 {
	t.Helper()
	address := "127.0.0.1:0"
	if strings.HasSuffix(network, "6") {
		address = "[::1]:0"
	}
	config := net.ListenConfig{}
	if strings.HasPrefix(network, "tcp") {
		listener, err := config.Listen(ctx, network, address)
		requireNativeBind(t, network, err)
		cleanupNativeSocket(t, listener)
		return nativeSocketPort(t, listener.Addr())
	}
	connection, err := config.ListenPacket(ctx, network, address)
	requireNativeBind(t, network, err)
	cleanupNativeSocket(t, connection)
	return nativeSocketPort(t, connection.LocalAddr())
}

func requireNativeBind(t *testing.T, network string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if strings.HasSuffix(network, "6") &&
		(errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.EPROTONOSUPPORT) || errors.Is(err, unix.EADDRNOTAVAIL)) {
		t.Skipf("kernel lacks usable IPv6 loopback: %v", err)
	}
	t.Fatal(err)
}

func cleanupNativeSocket(t *testing.T, socket io.Closer) {
	t.Helper()
	t.Cleanup(func() {
		if err := socket.Close(); err != nil {
			t.Errorf("close native socket: %v", err)
		}
	})
}

func nativeSocketPort(t *testing.T, address net.Addr) uint32 {
	t.Helper()
	var port int
	switch addr := address.(type) {
	case *net.TCPAddr:
		port = addr.Port
	case *net.UDPAddr:
		port = addr.Port
	default:
		t.Fatalf("unexpected native socket address: %T", address)
	}
	if port <= 0 || port > math.MaxUint16 {
		t.Fatalf("invalid bound socket port: %d", port)
	}
	return uint32(port)
}

func assertNativeSocket(t *testing.T, metadata *v1.Metadata, socket *v1.Socket, network string, pid uint32) {
	t.Helper()
	if socket.GetCookie() == ^uint64(0) || socket.GetNamespace() == "" || socket.GetInode() == 0 ||
		socket.GetProtocol() != network[:3] {
		t.Fatalf("native socket identity: %v", socket)
	}
	if metadata.GetHostId() == "" || metadata.GetBootId() == "" {
		if !metadata.GetPartial() || socket.GetOwnershipComplete() || len(socket.GetOwners()) != 0 {
			t.Fatal("missing identity did not produce honest unknown ownership")
		}
		return
	}
	for _, owner := range socket.GetOwners() {
		if owner.GetPid() == pid && owner.GetStartToken() != 0 && namespaceIdentity(owner.GetNamespace(), "pid") {
			return
		}
	}
	t.Fatalf(
		"live self-owned socket has no stable self reference: socket=%v limitations=%v",
		socket,
		metadata.GetLimitations(),
	)
}

func namespaceIdentity(value, kind string) bool {
	id, ok := strings.CutPrefix(value, kind+":[")
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, "]")
	if !ok {
		return false
	}
	number, err := strconv.ParseUint(id, 10, 64)
	return err == nil && number != 0
}
