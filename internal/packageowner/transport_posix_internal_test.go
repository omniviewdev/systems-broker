//go:build darwin || linux

package packageowner

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/internal/protocol"
)

func transportTestDirectory(t *testing.T) string {
	t.Helper()
	if _, err := currentNativeUID(); err != nil {
		t.Skip("same non-root real and effective native UID required")
	}
	root := t.TempDir()
	if err := os.Chmod(root, transportPrivateDirectoryMode); err != nil {
		t.Fatal(err)
	}
	return root
}

func transportTestTempBase(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	return base
}

func transportTestListener(t *testing.T) (*net.UnixListener, string, os.FileInfo) {
	t.Helper()
	path := filepath.Join(transportTestDirectory(t), "owner.sock")
	listener, identity, err := listenOwnerSocket(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener, path, identity
}

func transportTestServer(t *testing.T, listener *net.UnixListener, handler protocol.Handler) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- serveOwnerConnections(ctx, listener, handler) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				t.Error(err)
			}
		case <-time.After(time.Second):
			t.Error("owner transport did not stop bounded connections")
		}
	})
	return ctx
}

func transportTestClient(ctx context.Context, t *testing.T, path string) *protocol.Client {
	t.Helper()
	connection, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	client, err := protocol.Dial(ctx, connection, protocol.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func transportDiscoveryRequest() *v1.Request {
	return &v1.Request{
		Probe: "packages.management", Operation: v1.Operation_OPERATION_PACKAGE_MANAGEMENT,
		PackageManagement: &v1.PackageManagementRequest{
			ContractVersion: 1,
			Action:          &v1.PackageManagementRequest_Discover{Discover: &v1.PackageManagementDiscoverRequest{}},
		},
	}
}

func transportDiscoveryResult() *v1.PackageManagementResult {
	return &v1.PackageManagementResult{
		ContractVersion: 1,
		Result: &v1.PackageManagementResult_Discover{Discover: &v1.PackageManagementDiscoverResult{
			Owner: &v1.PackageOwnerIdentity{
				OwnerId: "persistent-owner", StoreEpoch: "persistent-epoch",
				Authentication: v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID,
			},
		}},
	}
}

func TestOwnerPrivateDirectorySecurity(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	root := transportTestDirectory(t)
	private := filepath.Join(root, "private")
	if err := privateDirectory(private, true); err != nil {
		t.Fatal(err)
	}
	if err := privateDirectory(private, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(private, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := privateDirectory(private, true); err == nil {
		t.Fatal("existing permissive directory was accepted or silently repaired")
	}
	info, err := os.Stat(private)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("owner changed existing directory policy: %v %v", info, err)
	}
	link := filepath.Join(root, "link")
	if err = os.Symlink(private, link); err != nil {
		t.Fatal(err)
	}
	if err = privateDirectory(link, true); err == nil {
		t.Fatal("private directory followed a symbolic link")
	}
	if err = privateDirectory(filepath.Join(root, "missing", "nested"), true); err == nil {
		t.Fatal("private directory created unapproved intermediate ancestors")
	}
}

func TestOwnerNativeDirectoryLayout(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	root := transportTestDirectory(t)
	options, err := prepareOwnerOptions(Options{
		StateDirectory: filepath.Join(root, "state"),
		SocketPath:     filepath.Join(root, "ipc", "owner.sock"),
		Prefixes:       []homebrewexec.Config{{Prefix: "/opt/owned-homebrew", AllowQueries: true}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(options.StateDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validation created or accessed final store state: %v", err)
	}
	if err = createOwnerNativeDirectories(options); err == nil {
		t.Fatal("native directories implicitly created the store root")
	}
	// Directory construction is independently tested without enrolling a native
	// prefix or depending on the durable store's metadata representation.
	if err = os.Mkdir(options.StateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = createOwnerNativeDirectories(options); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{options.Prefixes[0].Home, options.Prefixes[0].Cache, options.Prefixes[0].Logs, options.Prefixes[0].Temporary} {
		if !strings.HasPrefix(path, options.StateDirectory+"/native/") {
			t.Fatalf("native directory escaped owner state: %q", path)
		}
		if err = privateDirectory(path, false); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOwnerSocketPathReservesWorkerEndpoint(t *testing.T) {
	t.Parallel()
	if _, err := currentNativeUID(); err != nil {
		t.Skip("non-root native credentials required")
	}
	limit := len(unix.RawSockaddrUnix{}.Path) - 1
	parent := "/" + strings.Repeat("x", limit-transportWorkerNameBytes-2)
	if err := validateSocketPath(parent+"/s", true); err != nil {
		t.Fatal(err)
	}
	if err := validateSocketPath(parent+"x/s", true); err == nil {
		t.Fatal("main socket consumed worker endpoint reserve")
	}
	if err := validateSocketPath(parent+"x/s", false); err != nil {
		t.Fatal("short worker endpoint incorrectly inherited main endpoint reserve")
	}
}

func TestOwnerAuthenticatesBothNativeEndpoints(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	listener, path, _ := transportTestListener(t)
	serverPeer := make(chan struct {
		pid int
		err error
	}, 1)
	go func() {
		connection, err := listener.AcceptUnix()
		if err != nil {
			serverPeer <- struct {
				pid int
				err error
			}{0, err}
			return
		}
		defer func() { _ = connection.Close() }()
		pid, err := authenticatePeer(connection)
		serverPeer <- struct {
			pid int
			err error
		}{pid, err}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	client, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	select {
	case result := <-serverPeer:
		if result.err != nil || result.pid != os.Getpid() {
			t.Fatalf("native peer identity: pid=%d err=%v", result.pid, result.err)
		}
	case <-ctx.Done():
		t.Fatal("native server peer authentication did not finish")
	}
}

func TestOwnerNeverUnlinksLiveOrReplacedSocket(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	listener, path, identity := transportTestListener(t)
	if other, _, err := listenOwnerSocket(t.Context(), path); err == nil {
		_ = other.Close()
		t.Fatal("owner stole a live listener path")
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(identity, current) {
		t.Fatalf("live socket path changed: %v", err)
	}
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = removeOwnedSocket(path, identity); err == nil {
		t.Fatal("cleanup unlinked a replacement object")
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "replacement" {
		t.Fatalf("replacement object lost: %q %v", content, err)
	}
}

func TestOwnerReclaimsOnlyConfirmedStaleSocket(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	listener, path, _ := transportTestListener(t)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	replacement, identity, err := listenOwnerSocket(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err = replacement.Close(); err != nil {
		t.Fatal(err)
	}
	if err = removeOwnedSocket(path, identity); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerDialRejectsPermissiveEndpoint(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	_, path, _ := transportTestListener(t)
	if err := os.Chmod(path, 0o660); err != nil {
		t.Fatal(err)
	}
	if connection, err := Dial(t.Context(), path); err == nil {
		_ = connection.Close()
		t.Fatal("permissive socket accepted")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if connection, err := Dial(t.Context(), path); err == nil {
		_ = connection.Close()
		t.Fatal("permissive socket parent accepted")
	}
}

func TestOwnerUsesFramedPackageOnlyProtocol(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	listener, path, _ := transportTestListener(t)
	var calls atomic.Int32
	handler := ownerRequestHandler(
		func(_ context.Context, request *v1.PackageManagementRequest, budget int) (*v1.PackageManagementResult, error) {
			if request.GetDiscover() == nil || budget <= 0 {
				return nil, errors.New("transport lost typed request or response budget")
			}
			calls.Add(1)
			return transportDiscoveryResult(), nil
		},
	)
	ctx := transportTestServer(t, listener, handler)
	client := transportTestClient(ctx, t, path)
	batch, err := client.Call(ctx, transportDiscoveryRequest())
	if err != nil {
		t.Fatal(err)
	}
	owner := batch.GetPackageManagement().GetDiscover().GetOwner()
	if owner.GetOwnerId() != "persistent-owner" || owner.GetStoreEpoch() != "persistent-epoch" ||
		client.InstanceID() == "" || client.InstanceID() == owner.GetOwnerId() {
		t.Fatal("transport incarnation replaced persistent owner identity")
	}
	second := transportTestClient(ctx, t, path)
	if second.InstanceID() != client.InstanceID() {
		t.Fatal("one listener advertised different welcome incarnations")
	}
	_, err = client.Call(ctx, &v1.Request{Probe: "packages.management", Operation: v1.Operation_LIST})
	var status *protocol.Error
	if !errors.As(err, &status) || status.Code != v1.Code_UNSUPPORTED || calls.Load() != 1 {
		t.Fatalf("non-management operation reached owner service: calls=%d err=%v", calls.Load(), err)
	}
}

func TestOwnerBoundsAcceptedConnections(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	listener, path, _ := transportTestListener(t)
	ctx := transportTestServer(
		t,
		listener,
		ownerRequestHandler(
			func(context.Context, *v1.PackageManagementRequest, int) (*v1.PackageManagementResult, error) {
				return transportDiscoveryResult(), nil
			},
		),
	)
	for range transportMaxConnections {
		transportTestClient(ctx, t, path)
	}
	connection, err := Dial(ctx, path)
	if err != nil {
		return // Immediate close may reject peer authentication before negotiation.
	}
	client, err := protocol.Dial(ctx, connection, protocol.Options{})
	if err == nil {
		_ = client.Close()
		t.Fatal("more than sixteen client connections admitted")
	}
}

func TestOwnerRejectsSocketInsideStore(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	root := transportTestDirectory(t)
	state := filepath.Join(root, "state")
	_, err := prepareOwnerOptions(Options{
		StateDirectory: state, SocketPath: filepath.Join(state, "owner.sock"),
		Prefixes: []homebrewexec.Config{{Prefix: "/opt/owned-homebrew", AllowQueries: true}},
	}, false)
	if err == nil {
		t.Fatal("socket could pollute the durable store namespace")
	}
	if _, err = os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid options initialized the state directory: %v", err)
	}
}
