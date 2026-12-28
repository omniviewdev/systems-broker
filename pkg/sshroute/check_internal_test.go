package sshroute

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// fakeDNS answers A and AAAA queries from a table, so that a name can have
// any addresses. It speaks DNS over a stream, as Go's resolver does on a
// connection that is no PacketConn.
type fakeDNS map[string][]netip.Addr

func (f fakeDNS) resolver() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go f.serve(server)
		return client, nil
	}}
}

func (f fakeDNS) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	for {
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		query := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}
		answer := f.answer(query)
		if _, err := conn.Write(
			append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...),
		); err != nil {
			return
		}
	}
}

const (
	dnsHeaderSize = 12
	typeA         = 1
	typeAAAA      = 28
)

// answer is the response to query: the header and question, then the
// addresses of the asked type. A name the table lacks does not exist.
func (f fakeDNS) answer(query []byte) []byte {
	end := dnsHeaderSize
	var labels []string
	for query[end] != 0 {
		n := int(query[end])
		labels = append(labels, string(query[end+1:end+1+n]))
		end += 1 + n
	}
	end += 5 // the root label, type and class
	kind := binary.BigEndian.Uint16(query[end-4:])
	addrs, known := f[strings.ToLower(strings.Join(labels, "."))]
	out := append([]byte(nil), query[:end]...)
	flags := uint16(0x8180) // a response, recursion desired and available
	if !known {
		flags |= 3 // the name does not exist
	}
	binary.BigEndian.PutUint16(out[2:], flags)
	count := 0
	for _, a := range addrs {
		if kind == typeA && a.Is4() || kind == typeAAAA && a.Is6() {
			out = append(out, 0xc0, dnsHeaderSize) // the name of the question
			out = binary.BigEndian.AppendUint16(out, kind)
			out = binary.BigEndian.AppendUint16(out, 1)  // class IN
			out = binary.BigEndian.AppendUint32(out, 60) // TTL
			out = binary.BigEndian.AppendUint16(out, uint16(len(a.AsSlice())))
			out = append(out, a.AsSlice()...)
			count++
		}
	}
	binary.BigEndian.PutUint16(out[4:], 1)
	binary.BigEndian.PutUint16(out[6:], uint16(count))
	binary.BigEndian.PutUint32(out[8:], 0)
	return out
}

// counter is a TCP listener that only counts the connections it gets.
type counter struct {
	listener net.Listener
	accepted atomic.Int32
}

func listenCounter(t *testing.T, address string) (*counter, error) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", address)
	if err != nil {
		return nil, err
	}
	c := &counter{listener: listener}
	done := make(chan struct{})
	t.Cleanup(func() { _ = listener.Close(); <-done })
	go func() {
		defer close(done)
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			c.accepted.Add(1)
			_ = conn.Close()
		}
	}()
	return c, nil
}

func (c *counter) port() uint16 {
	return netip.MustParseAddrPort(c.listener.Addr().String()).Port()
}

// sshServer is an SSH server without client authentication on listener,
// enough for a dial to finish its handshake.
func sshServer(t *testing.T, listener net.Listener, host ssh.Signer) *atomic.Int32 {
	t.Helper()
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(host)
	var accepted atomic.Int32
	var wg sync.WaitGroup
	t.Cleanup(func() { _ = listener.Close(); wg.Wait() })
	wg.Go(func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			wg.Go(func() {
				conn, channels, requests, handshakeErr := ssh.NewServerConn(raw, config)
				if handshakeErr != nil {
					_ = raw.Close()
					return
				}
				go ssh.DiscardRequests(requests)
				for c := range channels {
					_ = c.Reject(ssh.Prohibited, "test")
				}
				_ = conn.Close()
			})
		}
	})
	return &accepted
}

// twoLoopbacks is an SSH server on one loopback address and a counting
// listener on another, both on one port. The refused address comes first
// in the order the dialer tries them: 127.0.0.1 before 127.0.0.2, which
// keep the resolver's order, or ::1 before 127.0.0.1, by RFC 6724.
type twoLoopbacks struct {
	allowed, refused netip.Addr
	port             uint16
	server           *atomic.Int32
	counter          *counter
	host             ssh.Signer
}

func startTwoLoopbacks(t *testing.T) *twoLoopbacks {
	t.Helper()
	allowed, refused := netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("127.0.0.1")
	// A connection to the address that stands for a remote host must come
	// from another address, or the route refuses it as this computer.
	probe, err := listenCounter(t, net.JoinHostPort(allowed.String(), "0"))
	if err != nil {
		t.Skip("this computer has no second loopback address, 127.0.0.2, to stand for a remote host")
	}
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", probe.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	same := addrPortOf(conn.LocalAddr()).Addr() == addrPortOf(conn.RemoteAddr()).Addr()
	_ = conn.Close()
	if same {
		t.Skip("this computer connects to 127.0.0.2 from 127.0.0.2, so it cannot stand for a remote host")
	}
	for range 5 {
		listener, listenErr := (&net.ListenConfig{}).Listen(t.Context(), "tcp", net.JoinHostPort(allowed.String(), "0"))
		if listenErr != nil {
			break
		}
		port := netip.MustParseAddrPort(listener.Addr().String()).Port()
		c, counterErr := listenCounter(t, net.JoinHostPort(refused.String(), strconv.Itoa(int(port))))
		if counterErr != nil {
			_ = listener.Close()
			continue
		}
		host := sshtest.NewSigner(t)
		return &twoLoopbacks{
			allowed: allowed, refused: refused, port: port, counter: c, host: host,
			server: sshServer(t, listener, host),
		}
	}
	t.Fatal("no free port on both loopback addresses")
	return nil
}

func (l *twoLoopbacks) hop(host string, check AddressCheck) Hop {
	return Hop{
		Target:       &sshtarget.Target{Name: "node", Host: host, Port: l.port, User: "test"},
		Config:       &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.FixedHostKey(l.host.PublicKey())},
		CheckAddress: check,
	}
}

// recording refuses the addresses of this computer except allowed, which
// stands for a remote host, and records what it was asked.
type recording struct {
	allowed netip.Addr
	mu      sync.Mutex
	asked   []netip.AddrPort
}

func (r *recording) check(ctx context.Context, address netip.AddrPort) error {
	r.mu.Lock()
	r.asked = append(r.asked, address)
	r.mu.Unlock()
	if address.Addr() == r.allowed {
		return nil
	}
	return RefuseThisComputer(ctx, address)
}

func (r *recording) seen() []netip.AddrPort {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]netip.AddrPort(nil), r.asked...)
}

func settingsWith(resolver *net.Resolver) settings {
	s := testSettings()
	s.resolver = resolver
	return s
}

// A name with a loopback and a remote address reaches only the remote one:
// the check sees the address that is really dialled, after resolution.
func TestNameWithLoopbackAndRemoteAddressesReachesOnlyTheRemoteOne(t *testing.T) {
	t.Parallel()
	l := startTwoLoopbacks(t)
	dns := fakeDNS{"mixed.example.test": {l.refused, l.allowed}}
	r := &recording{allowed: l.allowed}
	conn, err := dial(t.Context(), &Route{Target: l.hop("mixed.example.test", r.check)}, settingsWith(dns.resolver()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = conn.Close()
	if got := l.counter.accepted.Load(); got != 0 {
		t.Errorf("the refused address got %d connections", got)
	}
	if got := l.server.Load(); got != 1 {
		t.Errorf("the allowed address got %d connections", got)
	}
	seen := r.seen()
	// The allowed address is checked twice: before and after the connect.
	if len(seen) != 3 || seen[0].Addr() != l.refused || seen[1].Addr() != l.allowed || seen[2] != seen[1] ||
		seen[0].Port() != l.port {
		t.Errorf("checked %v: the refused address must be tried first, and both with the port", seen)
	}
}

// An address that only reaches this computer is refused before any TCP
// connection, in every spelling, and the error names the host and the
// address and is no network failure.
func TestLoopbackOnlyIsRefusedWithoutAConnection(t *testing.T) {
	t.Parallel()
	c, err := listenCounter(t, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dns := fakeDNS{"here.example.test": {netip.MustParseAddr("127.0.0.1")}}
	host := sshtest.NewSigner(t)
	for _, name := range []string{"127.0.0.1", "here.example.test", "::ffff:127.0.0.1"} {
		target := &sshtarget.Target{Name: "node", Host: name, Port: c.port(), User: "test"}
		hop := Hop{
			Target:       target,
			Config:       &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.FixedHostKey(host.PublicKey())},
			CheckAddress: RefuseThisComputer,
		}
		_, dialErr := dial(t.Context(), &Route{Target: hop}, settingsWith(dns.resolver()))
		refused, ok := errors.AsType[*AddressRefusedError](dialErr)
		if !ok || len(refused.Dialled) != 0 || len(refused.Refused) != 1 ||
			refused.Refused[0].Address.Addr().Unmap() != netip.MustParseAddr("127.0.0.1") {
			t.Fatalf("%s: dial = %v", name, dialErr)
		}
		if local, isLocal := errors.AsType[*ThisComputerError](
			dialErr,
		); !isLocal ||
			!strings.Contains(local.Reason, "loopback") {
			t.Errorf("%s: the refusal is not the check's own: %v", name, dialErr)
		}
		if _, isNet := errors.AsType[net.Error](dialErr); isNet {
			t.Errorf("%s: a refusal reads as a network failure: %v", name, dialErr)
		}
		if !strings.Contains(dialErr.Error(), target.Address()) || !strings.Contains(dialErr.Error(), "127.0.0.1") {
			t.Errorf("%s: the error names neither host nor address: %v", name, dialErr)
		}
		if refused.Refused[0].Connected || !strings.Contains(dialErr.Error(), "no connection was opened") {
			t.Errorf("%s: the error does not say that no connection was opened: %v", name, dialErr)
		}
	}
	if got := c.accepted.Load(); got != 0 {
		t.Fatalf("the refused address got %d connections", got)
	}
}

// When the address the check allows comes first and does not answer, and a
// later one is refused, the error names both, with the dialer's failure of
// the allowed one.
func TestUnreachableFirstAndRefusedRestSaysBoth(t *testing.T) {
	t.Parallel()
	l := startTwoLoopbacks(t)
	dns := fakeDNS{"mixed.example.test": {l.allowed, l.refused}}
	r := &recording{allowed: l.allowed}
	free, err := listenCounter(t, net.JoinHostPort(l.allowed.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	port := free.port()
	_ = free.listener.Close()
	hop := l.hop("mixed.example.test", r.check)
	hop.Target.Port = port
	_, err = dial(t.Context(), &Route{Target: hop}, settingsWith(dns.resolver()))
	refused, ok := errors.AsType[*AddressRefusedError](err)
	if !ok || len(refused.Dialled) != 1 || refused.Dialled[0].Addr() != l.allowed || len(refused.Refused) != 1 ||
		refused.Refused[0].Address.Addr() != l.refused {
		t.Fatalf("dial = %v", err)
	}
	if _, dialled := errors.AsType[*net.OpError](err); !dialled {
		t.Errorf("the failure of the allowed address is lost: %v", err)
	}
}

// When the check refuses the first address and the address it allows does
// not answer, the error says both: it is a failure of the network.
func TestRefusedFirstAndUnreachableRestSaysBoth(t *testing.T) {
	t.Parallel()
	l := startTwoLoopbacks(t)
	dns := fakeDNS{"mixed.example.test": {l.refused, l.allowed}}
	r := &recording{allowed: l.allowed}
	// Nobody listens on the port that is dialled: a port that was free a
	// moment ago.
	free, err := listenCounter(t, net.JoinHostPort(l.allowed.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	port := free.port()
	_ = free.listener.Close()
	hop := l.hop("mixed.example.test", r.check)
	hop.Target.Port = port
	_, err = dial(t.Context(), &Route{Target: hop}, settingsWith(dns.resolver()))
	refused, ok := errors.AsType[*AddressRefusedError](err)
	if !ok || len(refused.Dialled) != 1 || refused.Dialled[0].Addr() != l.allowed || len(refused.Refused) != 1 {
		t.Fatalf("dial = %v", err)
	}
	if !strings.Contains(err.Error(), "failed") {
		t.Errorf("the error does not say that the allowed address failed: %v", err)
	}
}

// A hop that a jump host dials is never checked: the jump resolves it.
func TestTheCheckNeverRunsBehindAJump(t *testing.T) {
	t.Parallel()
	jumpKey, targetKey, user := sshtest.NewSigner(t), sshtest.NewSigner(t), sshtest.NewSigner(t)
	jump := sshtest.Start(t, &sshtest.Options{HostKey: jumpKey, ClientKey: user.PublicKey(), User: "test"})
	target := sshtest.Start(t, &sshtest.Options{HostKey: targetKey, ClientKey: user.PublicKey(), User: "test"})
	var calls atomic.Int32
	never := func(context.Context, netip.AddrPort) error {
		calls.Add(1)
		return errors.New("checked")
	}
	hop := func(server *sshtest.Server, key ssh.Signer, check AddressCheck) Hop {
		return Hop{
			Target: &sshtarget.Target{Name: "hop", Host: "127.0.0.1", Port: server.Port(), User: "test"},
			Config: &ssh.ClientConfig{
				User:            "test",
				Auth:            []ssh.AuthMethod{ssh.PublicKeys(user)},
				HostKeyCallback: ssh.FixedHostKey(key.PublicKey()),
			},
			CheckAddress: check,
		}
	}
	conn, err := dial(
		t.Context(),
		&Route{Jumps: []Hop{hop(jump, jumpKey, nil)}, Target: hop(target, targetKey, never)},
		testSettings(),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_ = conn.Close()
	if calls.Load() != 0 {
		t.Fatalf("the check ran %d times for a hop behind a jump", calls.Load())
	}
}

// A cancel while the check runs ends the dial with the cancel, not with a
// refusal, and opens no connection.
func TestCancelDuringTheCheck(t *testing.T) {
	t.Parallel()
	c, err := listenCounter(t, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	var once sync.Once
	blocking := func(ctx context.Context, _ netip.AddrPort) error {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return ctx.Err()
	}
	host := sshtest.NewSigner(t)
	hop := Hop{
		Target:       &sshtarget.Target{Name: "node", Host: "127.0.0.1", Port: c.port(), User: "test"},
		Config:       &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.FixedHostKey(host.PublicKey())},
		CheckAddress: blocking,
	}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		_, dialErr := dial(ctx, &Route{Target: hop}, testSettings())
		result <- dialErr
	}()
	select {
	case <-started:
	case err = <-result:
		t.Fatalf("the dial ended without asking the check: %v", err)
	case <-time.After(testWait):
		t.Fatal("the check was not asked")
	}
	cancel()
	select {
	case err = <-result:
	case <-time.After(testWait):
		t.Fatal("the dial did not end with its context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("dial = %v, want the cancel", err)
	}
	if _, refused := errors.AsType[*AddressRefusedError](err); refused {
		t.Errorf("a cancel reads as a refusal: %v", err)
	}
	if got := c.accepted.Load(); got != 0 {
		t.Errorf("%d connections", got)
	}
}

// Dials that run at once each keep their own record of the check.
func TestConcurrentDialsKeepTheirOwnRefusals(t *testing.T) {
	t.Parallel()
	l := startTwoLoopbacks(t)
	dns := fakeDNS{"mixed.example.test": {l.refused, l.allowed}, "here.example.test": {l.refused}}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			name := "here.example.test"
			if i%2 == 0 {
				name = "mixed.example.test"
			}
			r := &recording{allowed: l.allowed}
			conn, err := dial(t.Context(), &Route{Target: l.hop(name, r.check)}, settingsWith(dns.resolver()))
			if name == "mixed.example.test" {
				if err != nil {
					t.Errorf("%s: %v", name, err)
					return
				}
				_ = conn.Close()
				return
			}
			refused, ok := errors.AsType[*AddressRefusedError](err)
			if !ok || len(refused.Refused) != 1 || len(refused.Dialled) != 0 {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	wg.Wait()
	if got := l.counter.accepted.Load(); got != 0 {
		t.Errorf("the refused address got %d connections", got)
	}
}

// The error of a failed dial names the refusals whenever there are any, with
// the failure of the dialled addresses when the dialer reported it; a dial
// that its caller ended keeps the caller's error, and the time limit of the
// route is the failure of the dialled addresses.
func TestFailureNamesEveryRefusal(t *testing.T) {
	t.Parallel()
	loopback, remote := netip.MustParseAddrPort("127.0.0.1:22"), netip.MustParseAddrPort("192.0.2.10:22")
	refusedErr := &refusal{err: errors.New("refused")}
	network := errors.New("connection refused")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	limited, stop := context.WithCancelCause(t.Context())
	stop(ErrDialTimeout)
	for _, c := range []struct {
		name     string
		ctx      context.Context
		refused  bool
		dialled  bool
		first    error
		isRefuse bool
		cause    error
	}{
		{"first refused, none dialled", t.Context(), true, false, refusedErr, true, nil},
		{"first refused, another dialled", t.Context(), true, true, refusedErr, true, nil},
		{"first failed before the check, the rest refused", t.Context(), true, false, network, true, nil},
		{"first dialled and failed, a later one refused", t.Context(), true, true, network, true, network},
		{"nothing refused", t.Context(), false, true, network, false, network},
		{"canceled", canceled, true, true, refusedErr, false, refusedErr},
		{"time limit", limited, true, true, network, true, ErrDialTimeout},
	} {
		g := &addressGuard{address: "node.example.test:22"}
		if c.refused {
			g.refused = []RefusedAddress{{Address: loopback, Err: refusedErr.err}}
		}
		if c.dialled {
			g.dialled = []netip.AddrPort{remote}
		}
		err := dialFailure(c.ctx, g, c.first)
		refused, got := errors.AsType[*AddressRefusedError](err)
		if got != c.isRefuse {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		switch {
		case got && !errors.Is(refused.Err, c.cause):
			t.Errorf("%s: the failure of the dialled addresses is %v, want %v", c.name, refused.Err, c.cause)
		case !got && !errors.Is(err, c.cause):
			t.Errorf("%s: %v, want %v", c.name, err, c.cause)
		}
	}
}

func TestRefuseThisComputer(t *testing.T) {
	t.Parallel()
	// fe80::99 is on eth0, index 2; eth1, index 3, has fe80::98.
	own := func(zone string) (ownAddresses, error) {
		switch zone {
		case "eth0", "2":
			return ownAddresses{addrs: []netip.Addr{netip.MustParseAddr("fe80::99")}}, nil
		case "eth1", "3":
			return ownAddresses{addrs: []netip.Addr{netip.MustParseAddr("fe80::98")}}, nil
		case "":
			return ownAddresses{addrs: []netip.Addr{
				netip.MustParseAddr("192.0.2.99"), netip.MustParseAddr("2001:db8::99"),
				netip.MustParseAddr("fe80::99"), netip.MustParseAddr("fe80::98"),
			}}, nil
		}
		return ownAddresses{}, errNoInterface
	}
	for address, want := range map[string]string{
		"127.0.0.1": "loopback", "127.1.2.3": "loopback", "[::1]": "loopback", "[::ffff:127.0.0.1]": "loopback",
		"0.0.0.0": "unspecified", "[::]": "unspecified", "[::ffff:0.0.0.0]": "unspecified",
		"192.0.2.99": "interface", "[::ffff:192.0.2.99]": "interface", "[2001:db8::99]": "interface",
		"[fe80::99%eth0]": "interface", "[fe80::99%2]": "interface", "[fe80::99]": "interface",
		"[fe80::99%eth1]": "", "[fe80::99%3]": "",
		"192.0.2.10": "", "[2001:db8::10]": "", "10.0.0.5": "", "[fe80::10%eth0]": "",
	} {
		err := refuseThisComputer(netip.MustParseAddrPort(address+":22"), own)
		local, ok := errors.AsType[*ThisComputerError](err)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s refused: %v", address, err)
		case want != "" && (!ok || !strings.Contains(local.Reason, want) || !strings.Contains(err.Error(), "this computer")):
			t.Errorf("%s: %v, want %q", address, err, want)
		}
	}
	broken := func(string) (ownAddresses, error) { return ownAddresses{}, errors.New("no interfaces") }
	if err := refuseThisComputer(
		netip.MustParseAddrPort("192.0.2.10:22"),
		broken,
	); !errors.Is(
		err,
		ErrOwnAddressesUnknown,
	) {
		t.Errorf("the interfaces could not be read: %v", err)
	}
	if err := RefuseThisComputer(context.Background(), netip.MustParseAddrPort("127.0.0.1:22")); err == nil {
		t.Error("RefuseThisComputer allows a loopback address")
	}
}

// Every address of this computer's interfaces is refused, a link-local one
// with its interface's name or index as zone.
func TestRefuseThisComputerOnItsOwnInterfaces(t *testing.T) {
	t.Parallel()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		addrs, addrsErr := iface.Addrs()
		if addrsErr != nil {
			t.Fatal(addrsErr)
		}
		for _, a := range addrs {
			prefix, parseErr := netip.ParsePrefix(a.String())
			if parseErr != nil {
				continue
			}
			mine := prefix.Addr()
			forms := []netip.Addr{mine}
			if zoned(mine) {
				forms = []netip.Addr{mine.WithZone(iface.Name), mine.WithZone(strconv.Itoa(iface.Index))}
			}
			for _, f := range forms {
				if RefuseThisComputer(context.Background(), netip.AddrPortFrom(f, 22)) == nil {
					t.Errorf("an own address is allowed: %s", f)
				}
			}
		}
	}
}

// hostKeyCalls is a host-key callback that counts the keys it was offered.
func hostKeyCalls() (ssh.HostKeyCallback, *atomic.Int32) {
	var calls atomic.Int32
	return func(string, net.Addr, ssh.PublicKey) error {
		calls.Add(1)
		return nil
	}, &calls
}

func allowAll(context.Context, netip.AddrPort) error { return nil }

// A connection whose local and remote addresses are the same reaches this
// computer, whatever the check said before the connect: it is closed before
// the SSH handshake, so no host key is offered.
func TestAConnectionToItselfIsClosedBeforeTheHandshake(t *testing.T) {
	t.Parallel()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := sshServer(t, listener, sshtest.NewSigner(t))
	port := netip.MustParseAddrPort(listener.Addr().String()).Port()
	callback, offered := hostKeyCalls()
	hop := Hop{
		Target:       &sshtarget.Target{Name: "node", Host: "127.0.0.1", Port: port, User: "test"},
		Config:       &ssh.ClientConfig{User: "test", HostKeyCallback: callback},
		CheckAddress: allowAll,
	}
	conn, err := dial(t.Context(), &Route{Target: hop}, testSettings())
	if err == nil {
		_ = conn.Close()
	}
	refused, ok := errors.AsType[*AddressRefusedError](err)
	if !ok || len(refused.Dialled) != 0 || len(refused.Refused) != 1 ||
		refused.Refused[0].Address != netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port) {
		t.Fatalf("dial = %v", err)
	}
	if local, isLocal := errors.AsType[*ThisComputerError](
		err,
	); !isLocal ||
		!strings.Contains(local.Reason, "same address") {
		t.Errorf("the refusal does not say why: %v", err)
	}
	if !refused.Refused[0].Connected || !strings.Contains(err.Error(), "closed before the SSH handshake") ||
		strings.Contains(err.Error(), "no connection was opened") {
		t.Errorf("the error does not say that a connection was opened and closed: %v", err)
	}
	if offered.Load() != 0 {
		t.Fatalf("a host key was offered %d times", offered.Load())
	}
	_ = accepted
}

// The check runs once more on the address the connection reached, before
// the SSH handshake: an address that became this computer's after the
// first check is closed before any host key is offered.
func TestTheCheckRunsAgainAfterTheConnect(t *testing.T) {
	t.Parallel()
	l := startTwoLoopbacks(t)
	var calls atomic.Int32
	changing := func(_ context.Context, address netip.AddrPort) error {
		if calls.Add(1) == 1 {
			return nil
		}
		return &ThisComputerError{
			Address: address.Addr(),
			Reason:  "is an address of a network interface of this computer",
		}
	}
	callback, offered := hostKeyCalls()
	hop := l.hop(l.allowed.String(), changing)
	hop.Config.HostKeyCallback = callback
	conn, err := dial(t.Context(), &Route{Target: hop}, testSettings())
	if err == nil {
		_ = conn.Close()
	}
	refused, ok := errors.AsType[*AddressRefusedError](err)
	if !ok || len(refused.Dialled) != 0 || len(refused.Refused) != 1 || refused.Refused[0].Address.Addr() != l.allowed {
		t.Fatalf("dial = %v", err)
	}
	if calls.Load() != 2 || offered.Load() != 0 {
		t.Fatalf("%d checks, %d host keys offered", calls.Load(), offered.Load())
	}
}

// An IPv6 zone that names no interface of this computer is refused in
// those words, not as addresses that could not be read.
func TestUnknownZoneIsRefusedInTrueWords(t *testing.T) {
	t.Parallel()
	err := RefuseThisComputer(context.Background(), netip.MustParseAddrPort("[fe80::1%nosuch-zone]:22"))
	zone, ok := errors.AsType[*ZoneError](err)
	if !ok || errors.Is(err, ErrOwnAddressesUnknown) || zone.Address.Zone() != "nosuch-zone" ||
		!strings.Contains(err.Error(), "zone nosuch-zone names no interface of this computer") {
		t.Fatalf("RefuseThisComputer = %v", err)
	}
}

// An address in the range of an address of a loopback interface is
// delivered to this computer, as an AnyIP range on lo is.
func TestRangeOfTheLoopbackInterfaceIsRefused(t *testing.T) {
	t.Parallel()
	own := func(string) (ownAddresses, error) {
		return ownAddresses{loopback: []netip.Prefix{
			netip.MustParsePrefix("10.99.0.1/16"), netip.MustParsePrefix("2001:db8::1/64"),
		}}, nil
	}
	// Linux makes only the address itself of an IPv6 range on lo local.
	if err := refuseThisComputer(netip.MustParseAddrPort("[2001:db8::5]:22"), own); err != nil {
		t.Fatalf("2001:db8::5: %v", err)
	}
	err := refuseThisComputer(netip.MustParseAddrPort("10.99.0.5:22"), own)
	if local, ok := errors.AsType[*ThisComputerError](err); !ok || !strings.Contains(local.Reason, "10.99.0.0/16") {
		t.Fatalf("10.99.0.5: %v", err)
	}
	if err = refuseThisComputer(netip.MustParseAddrPort("10.98.0.5:22"), own); err != nil {
		t.Fatalf("10.98.0.5: %v", err)
	}
}
