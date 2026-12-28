package sshroute_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshroute"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

const routeTimeout = 5 * time.Second

type endpoint struct {
	server *sshtest.Server
	host   ssh.Signer
	name   string
}

func newEndpoint(t *testing.T, name string, user ssh.Signer) *endpoint {
	t.Helper()
	host := sshtest.NewSigner(t)
	server := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
	return &endpoint{server: server, host: host, name: name}
}

// knownHosts writes a private trust file with key recorded for e, or an
// empty file when key is nil. sshauth rejects group-writable ancestors, so
// the test directory is made private regardless of the umask.
func (e *endpoint) knownHosts(t *testing.T, key ssh.PublicKey) string {
	t.Helper()
	// Enrollment writes into this directory, so it must be private.
	directory := sshtest.PrivateDir(t)
	var data []byte
	if key != nil {
		data = []byte(knownhosts.Line([]string{e.server.Address()}, key) + "\n")
	}
	path := filepath.Join(directory, "known_hosts")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (e *endpoint) target(knownHosts string) *sshtarget.Target {
	return &sshtarget.Target{
		Name: e.name, Host: "127.0.0.1", Port: e.server.Port(), User: "test", AgentSocket: "none",
		IdentityFiles: []string{}, CertificateFiles: []string{}, KnownHostsFiles: []string{knownHosts},
		IdentitiesOnly: true,
	}
}

func (e *endpoint) hop(t *testing.T, user ssh.Signer, knownHosts string, options ...sshauth.Option) sshroute.Hop {
	t.Helper()
	target := e.target(knownHosts)
	config, closer, err := sshauth.Build(t.Context(), target, nil, append(options, sshauth.WithSigners(user))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	return sshroute.Hop{Target: target, Config: config}
}

func (e *endpoint) trusted(t *testing.T, user ssh.Signer) sshroute.Hop {
	t.Helper()
	return e.hop(t, user, e.knownHosts(t, e.host.PublicKey()))
}

func requireLive(t *testing.T, client *ssh.Client, server *sshtest.Server) {
	t.Helper()
	before := server.GlobalRequests()
	if _, _, err := client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
		t.Fatalf("route client is not usable: %v", err)
	}
	if server.GlobalRequests() != before+1 {
		t.Fatal("route client reached the wrong server")
	}
}

func TestJumpRouteVerifiesEveryHop(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*testing.T){
		"trusted":        trustedJumpRoute,
		"jump-changed":   changedJumpKey,
		"jump-unknown":   unknownJumpKey,
		"target-changed": changedTargetKey,
		"target-pinned":  pinnedTargetKey,
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t)
		})
	}
}

func trustedJumpRoute(t *testing.T) {
	t.Helper()
	user := sshtest.NewSigner(t)
	jump, target := newEndpoint(t, "jump", user), newEndpoint(t, "target", user)
	conn, err := sshroute.Dial(t.Context(), &sshroute.Route{
		Jumps: []sshroute.Hop{jump.trusted(t, user)}, Target: target.trusted(t, user),
	})
	if err != nil {
		t.Fatal(err)
	}
	requireLive(t, conn.Client(), target.server)
	if jump.server.Forwards() != 1 || jump.server.Authenticated() != 1 || target.server.Authenticated() != 1 {
		t.Fatal("route did not authenticate each hop exactly once")
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
}

func changedJumpKey(t *testing.T) {
	t.Helper()
	user := sshtest.NewSigner(t)
	jump, target := newEndpoint(t, "jump", user), newEndpoint(t, "target", user)
	changed := jump.hop(t, user, jump.knownHosts(t, sshtest.NewSigner(t).PublicKey()))
	_, err := sshroute.Dial(t.Context(), &sshroute.Route{
		Jumps: []sshroute.Hop{changed}, Target: target.trusted(t, user),
	})
	requireRefused(t, err, `jump "jump"`)
	if jump.server.Authenticated() != 0 || target.server.Accepted() != 0 {
		t.Fatal("a changed jump key still carried the route")
	}
}

func unknownJumpKey(t *testing.T) {
	t.Helper()
	user := sshtest.NewSigner(t)
	jump, target := newEndpoint(t, "jump", user), newEndpoint(t, "target", user)
	_, err := sshroute.Dial(t.Context(), &sshroute.Route{
		Jumps: []sshroute.Hop{jump.hop(t, user, jump.knownHosts(t, nil))}, Target: target.trusted(t, user),
	})
	requireUnknown(t, err, jump.host.PublicKey())
	if jump.server.Authenticated() != 0 || jump.server.Forwards() != 0 || target.server.Accepted() != 0 {
		t.Fatal("an unknown jump key still carried the route")
	}
}

func changedTargetKey(t *testing.T) {
	t.Helper()
	user := sshtest.NewSigner(t)
	jump, target := newEndpoint(t, "jump", user), newEndpoint(t, "target", user)
	changed := target.hop(t, user, target.knownHosts(t, sshtest.NewSigner(t).PublicKey()))
	_, err := sshroute.Dial(t.Context(), &sshroute.Route{
		Jumps: []sshroute.Hop{jump.trusted(t, user)}, Target: changed,
	})
	requireRefused(t, err, `target "target"`)
	if target.server.Authenticated() != 0 {
		t.Fatal("a changed target key authenticated")
	}
}

func pinnedTargetKey(t *testing.T) {
	t.Helper()
	user := sshtest.NewSigner(t)
	jump, target := newEndpoint(t, "jump", user), newEndpoint(t, "target", user)
	// Pins replace trust records; the trust file is still read for @revoked
	// entries, and a missing one has none. It lies in a private directory:
	// "/nonexistent" is below the current drive's root on Windows, whose DACL
	// may let other users replace it.
	missing := filepath.Join(sshtest.PrivateDir(t), "known_hosts")
	pinned := target.hop(t, user, missing, sshauth.WithPinnedHostKeys(target.host.PublicKey()))
	conn, err := sshroute.Dial(t.Context(), &sshroute.Route{
		Jumps: []sshroute.Hop{jump.trusted(t, user)}, Target: pinned,
	})
	if err != nil {
		t.Fatal(err)
	}
	requireLive(t, conn.Client(), target.server)
	_ = conn.Close()
	mismatch := target.hop(t, user, missing, sshauth.WithPinnedHostKeys(sshtest.NewSigner(t).PublicKey()))
	_, err = sshroute.Dial(t.Context(), &sshroute.Route{
		Jumps: []sshroute.Hop{jump.trusted(t, user)}, Target: mismatch,
	})
	if !errors.Is(err, sshauth.ErrPinnedHostKeyMismatch) {
		t.Fatalf("pinned key mismatch: %v", err)
	}
	requireRefused(t, err, `target "target"`)
	if target.server.Authenticated() != 1 {
		t.Fatal("a pinned key mismatch authenticated")
	}
}

// TestUnknownTargetEnrollsExactKeyThenConnects shows the full enrollment flow:
// the unknown key stops the route before authentication and carries the
// enrollment record; trusting it and rebuilding the configuration connects.
func TestUnknownTargetEnrollsExactKeyThenConnects(t *testing.T) {
	t.Parallel()
	user := sshtest.NewSigner(t)
	jump, target := newEndpoint(t, "jump", user), newEndpoint(t, "target", user)
	trust := target.knownHosts(t, nil)
	_, err := sshroute.Dial(t.Context(), &sshroute.Route{
		Jumps: []sshroute.Hop{jump.trusted(t, user)}, Target: target.hop(t, user, trust),
	})
	unknown := requireUnknown(t, err, target.host.PublicKey())
	if target.server.Authenticated() != 0 || target.server.Sessions() != 0 {
		t.Fatal("an unknown target key authenticated or opened a session")
	}
	if unknown.KnownHostsPath != trust {
		t.Fatalf("enrollment database = %q, want %q", unknown.KnownHostsPath, trust)
	}
	if err = sshauth.TrustHost(t.Context(), unknown); err != nil {
		t.Fatal(err)
	}
	conn, err := sshroute.Dial(t.Context(), &sshroute.Route{
		Jumps: []sshroute.Hop{jump.trusted(t, user)}, Target: target.hop(t, user, trust),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	requireLive(t, conn.Client(), target.server)
}

func requireUnknown(t *testing.T, err error, key ssh.PublicKey) *sshauth.UnknownHostError {
	t.Helper()
	unknown, ok := errors.AsType[*sshauth.UnknownHostError](err)
	if !ok {
		t.Fatalf("unknown host key did not return enrollment data: %v", err)
	}
	if unknown.Fingerprint != ssh.FingerprintSHA256(key) || unknown.Algorithm != key.Type() {
		t.Fatalf("enrollment data names %s %s", unknown.Algorithm, unknown.Fingerprint)
	}
	return unknown
}

func requireRefused(t *testing.T, err error, hop string) {
	t.Helper()
	if err == nil {
		t.Fatal("untrusted hop connected")
	}
	if _, unknown := errors.AsType[*sshauth.UnknownHostError](err); unknown {
		t.Fatalf("mismatched key must not be enrollable as unknown: %v", err)
	}
	if !strings.Contains(err.Error(), hop) {
		t.Fatalf("hop failure lost route identity %s: %v", hop, err)
	}
}

func TestParentRouteNeverClosesParent(t *testing.T) {
	t.Parallel()
	user := sshtest.NewSigner(t)
	node, guest := newEndpoint(t, "node", user), newEndpoint(t, "guest", user)
	parent, err := sshroute.Dial(t.Context(), &sshroute.Route{Target: node.trusted(t, user)})
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child, err := sshroute.Dial(t.Context(), &sshroute.Route{Parent: parent.Client(), Target: guest.trusted(t, user)})
	if err != nil {
		t.Fatal(err)
	}
	requireLive(t, child.Client(), guest.server)
	if node.server.Forwards() != 1 || node.server.Accepted() != 1 {
		t.Fatal("child route did not use the parent connection")
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	requireLive(t, parent.Client(), node.server)
}

func TestCancellationClosesNativeSocketAndNestedHandshakes(t *testing.T) {
	t.Parallel()
	t.Run("direct-target", func(t *testing.T) {
		t.Parallel()
		cancelStalledRoute(t, false)
	})
	t.Run("target-through-jump", func(t *testing.T) {
		t.Parallel()
		cancelStalledRoute(t, true)
	})
}

func cancelStalledRoute(t *testing.T, through bool) {
	t.Helper()
	user := sshtest.NewSigner(t)
	stall := startStall(t)
	route := &sshroute.Route{Target: stallHop(t, stall, user)}
	var jump *endpoint
	if through {
		jump = newEndpoint(t, "jump", user)
		route.Jumps = []sshroute.Hop{jump.trusted(t, user)}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		conn, err := sshroute.Dial(ctx, route)
		if conn != nil {
			_ = conn.Close()
		}
		result <- err
	}()
	awaitSignal(t, stall.banner, "client SSH version")
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), `target "stalled"`) {
			t.Fatalf("handshake cancellation lost context error or hop: %v", err)
		}
	case <-time.After(routeTimeout):
		t.Fatal("Dial did not unblock after cancellation")
	}
	awaitSignal(t, stall.closed, "owned route closure")
	if jump != nil && jump.server.Forwards() != 1 {
		t.Fatal("route did not reach the stalled target through the jump")
	}
}

type stallServer struct {
	listener net.Listener
	banner   chan struct{}
	closed   chan struct{}
}

// startStall accepts one connection, reads the client version, then never answers.
func startStall(t *testing.T) *stallServer {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stall := &stallServer{listener: listener, banner: make(chan struct{}), closed: make(chan struct{})}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		if _, readErr := reader.ReadString('\n'); readErr != nil {
			return
		}
		close(stall.banner)
		_, _ = reader.WriteTo(io.Discard)
		close(stall.closed)
	}()
	return stall
}

func stallHop(t *testing.T, stall *stallServer, user ssh.Signer) sshroute.Hop {
	t.Helper()
	address, ok := stall.listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("stall listener has no TCP address")
	}
	target := &sshtarget.Target{Name: "stalled", Host: "127.0.0.1", Port: uint16(address.Port), User: "test"}
	config := &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)},
		HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return errors.New("never reached") },
	}
	return sshroute.Hop{Target: target, Config: config}
}

func awaitSignal(t *testing.T, signal <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(routeTimeout):
		t.Fatalf("timed out waiting for %s", description)
	}
}

func TestDialRejectsInvalidRoutes(t *testing.T) {
	t.Parallel()
	valid := sshroute.Hop{
		Target: &sshtarget.Target{Host: "127.0.0.1", Port: 1, User: "test"},
		Config: &ssh.ClientConfig{HostKeyCallback: ssh.FixedHostKey(sshtest.NewSigner(t).PublicKey())},
	}
	routes := map[string]*sshroute.Route{
		"nil":          nil,
		"no-target":    {},
		"no-callback":  {Target: sshroute.Hop{Target: valid.Target, Config: &ssh.ClientConfig{}}},
		"no-port":      {Target: sshroute.Hop{Target: &sshtarget.Target{Host: "127.0.0.1"}, Config: valid.Config}},
		"too-many-hop": {Jumps: []sshroute.Hop{valid, valid, valid, valid, valid}, Target: valid},
		"unresolved-jump": {Target: sshroute.Hop{
			Target: &sshtarget.Target{Host: "127.0.0.1", Port: 1, User: "test", ProxyJump: []string{"bastion"}},
			Config: valid.Config,
		}},
	}
	for name, route := range routes {
		if _, err := sshroute.Dial(t.Context(), route); err == nil {
			t.Fatalf("%s route accepted", name)
		}
	}
}

func TestNestedJumpRoutesCannotEvadeHopBoundOrCycleCheck(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		text string
		want string
	}{
		{
			name: "nested-five-hop-route",
			text: "Host first\n ProxyJump second\nHost second\n ProxyJump third\n" +
				"Host third\n ProxyJump fourth\nHost fourth\n ProxyJump fifth\nHost fifth\n HostName 127.0.0.1\n",
			want: "at most 4 total hops",
		},
		{
			name: "nested-cycle",
			text: "Host first\n ProxyJump second\nHost second\n ProxyJump first\n",
			want: "configuration cycle",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "ssh_config")
			if err := os.WriteFile(path, []byte(test.text), 0o600); err != nil {
				t.Fatal(err)
			}
			hops, err := sshroute.ResolveJumps(t.Context(), path, []string{"first"})
			if hops != nil || err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("unsafe nested route: hops=%v error=%v", hops, err)
			}
		})
	}
}

func TestResolveJumpsOrdersNestedHops(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "ssh_config")
	text := "Host first\n HostName first.example\n ProxyJump second\nHost second\n HostName second.example\n" +
		"Host third\n HostName third.example\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	hops, err := sshroute.ResolveJumps(t.Context(), path, []string{"first", "third"})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(hops))
	for _, hop := range hops {
		names = append(names, hop.Host)
	}
	if strings.Join(names, ",") != "second.example,first.example,third.example" {
		t.Fatalf("hop order = %v", names)
	}
}

func TestRefusedAuthenticationExplainsAnExpiredCertificate(t *testing.T) {
	t.Parallel()
	user := sshtest.NewSigner(t)
	node := newEndpoint(t, "node", sshtest.NewSigner(t))
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	certificate := &ssh.Certificate{
		Key:             user.PublicKey(),
		CertType:        ssh.UserCert,
		ValidPrincipals: []string{"test"},
		ValidAfter: uint64(
			time.Now().Add(-2 * time.Hour).Unix(),
		),
		ValidBefore: uint64(time.Now().Add(-time.Hour).Unix()),
	}
	if err := certificate.SignCert(rand.Reader, sshtest.NewSigner(t)); err != nil {
		t.Fatal(err)
	}
	certificatePath := filepath.Join(directory, "id-cert.pub")
	if err := os.WriteFile(certificatePath, ssh.MarshalAuthorizedKey(certificate), 0o600); err != nil {
		t.Fatal(err)
	}
	target := node.target(node.knownHosts(t, node.host.PublicKey()))
	target.CertificateFiles = []string{certificatePath}
	config, credentials, err := sshauth.Build(t.Context(), target, nil, sshauth.WithSigners(user))
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.Close()
	_, err = sshroute.Dial(t.Context(), &sshroute.Route{
		Target: sshroute.Hop{Target: target, Config: config, Credentials: credentials},
	})
	if err == nil || !strings.Contains(err.Error(), "expired") || !strings.Contains(err.Error(), certificatePath) {
		t.Fatalf("refused authentication without the certificate hint: %v", err)
	}
}
